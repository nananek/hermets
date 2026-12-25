package auth

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type fakeNotifier struct {
	mu       sync.Mutex
	requests []Request
	resolved []Decision
	pubErr   error
}

func (f *fakeNotifier) Publish(_ context.Context, req Request) (MessageRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pubErr != nil {
		return MessageRef{}, f.pubErr
	}
	f.requests = append(f.requests, req)
	return MessageRef{ChannelID: "chan", MessageID: req.ID}, nil
}

func (f *fakeNotifier) Resolve(_ context.Context, _ MessageRef, dec Decision) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resolved = append(f.resolved, dec)
	return nil
}

func (f *fakeNotifier) Close() error { return nil }

func newTestBroker(t *testing.T, n Notifier) *Broker {
	t.Helper()
	b, err := NewBroker(BrokerConfig{
		ApproverIDs:    []string{"user-1"},
		RequestTimeout: 500 * time.Millisecond,
		DefaultTTL:     30 * time.Minute,
		MaxTTL:         time.Hour,
	}, n)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBrokerApprove(t *testing.T) {
	now := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	n := &fakeNotifier{}
	b := newTestBroker(t, n)
	b.now = func() time.Time { return now }
	b.allowPersistent = true

	done := make(chan Decision, 1)
	errCh := make(chan error, 1)
	go func() {
		dec, err := b.Request(context.Background(), Request{
			Domains: []string{"API.Example.com"},
			Reason:  "MCP server access",
			TTL:     2 * time.Hour,
		})
		if err != nil {
			errCh <- err
			return
		}
		done <- dec
	}()

	var reqID string
	for i := 0; i < 100; i++ {
		n.mu.Lock()
		if len(n.requests) == 1 {
			reqID = n.requests[0].ID
			n.mu.Unlock()
			break
		}
		n.mu.Unlock()
		time.Sleep(2 * time.Millisecond)
	}
	if reqID == "" {
		t.Fatal("request was not published")
	}
	if _, err := b.Decide(reqID, "intruder", true, false); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("unauthorized decide error = %v", err)
	}
	dec, err := b.Decide(reqID, "user-1", true, false)
	if err != nil {
		t.Fatal(err)
	}
	if !dec.Approved || dec.Persistent {
		t.Fatalf("unexpected decision: %+v", dec)
	}
	if dec.TTL != time.Hour {
		t.Fatalf("TTL should be clamped to max, got %v", dec.TTL)
	}

	select {
	case err := <-errCh:
		t.Fatal(err)
	case got := <-done:
		if !got.Approved || got.Request.Domains[0] != "api.example.com" {
			t.Fatalf("unexpected response decision: %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("Request did not return")
	}
	if _, err := b.Decide(reqID, "user-1", false, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("duplicate decide error = %v", err)
	}
}

func TestBrokerDenyAndTimeout(t *testing.T) {
	n := &fakeNotifier{}
	b := newTestBroker(t, n)
	b.requestTimeout = 30 * time.Millisecond

	if _, err := b.Request(context.Background(), Request{Domains: []string{"example.com"}, Reason: "x", Persistent: true}); !errors.Is(err, ErrPersistentDisabled) {
		t.Fatalf("persistent error = %v", err)
	}

	_, err := b.Request(context.Background(), Request{Domains: []string{"example.com"}, Reason: "x"})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("timeout error = %v", err)
	}
	if len(n.resolved) != 1 || n.resolved[0].Reason != "timeout" {
		t.Fatalf("timeout resolution not recorded: %+v", n.resolved)
	}
	if b.PendingCount() != 0 {
		t.Fatalf("pending request leaked: %d", b.PendingCount())
	}
}

func TestBrokerRejectsInvalid(t *testing.T) {
	b := newTestBroker(t, &fakeNotifier{})
	bad := []Request{
		{Domains: nil, Reason: "x"},
		{Domains: []string{"example.com"}, Reason: ""},
		{Domains: []string{"https://example.com"}, Reason: "x"},
	}
	for _, req := range bad {
		if _, err := b.Request(context.Background(), req); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("Request(%+v) error = %v, want ErrInvalidRequest", req, err)
		}
	}
}

func waitPublished(t *testing.T, n *fakeNotifier) Request {
	t.Helper()
	for i := 0; i < 200; i++ {
		n.mu.Lock()
		if len(n.requests) > 0 {
			req := n.requests[len(n.requests)-1]
			n.mu.Unlock()
			return req
		}
		n.mu.Unlock()
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("request was not published")
	return Request{}
}

func TestBrokerQuestion(t *testing.T) {
	now := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	n := &fakeNotifier{}
	b := newTestBroker(t, n)
	b.now = func() time.Time { return now }

	done := make(chan Decision, 1)
	errCh := make(chan error, 1)
	go func() {
		dec, err := b.Request(context.Background(), Request{
			Domains: []string{"api.example.com"},
			Reason:  "initial reason",
		})
		if err != nil {
			errCh <- err
			return
		}
		done <- dec
	}()

	req := waitPublished(t, n)
	if _, err := b.Question(req.ID, "intruder", "why?"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("unauthorized question error = %v", err)
	}
	if _, err := b.Question(req.ID, "user-1", "  "); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("empty question error = %v", err)
	}
	dec, err := b.Question(req.ID, "user-1", "  Which endpoint?  ")
	if err != nil {
		t.Fatal(err)
	}
	if dec.Approved || dec.Question != "Which endpoint?" || dec.ApproverID != "user-1" {
		t.Fatalf("unexpected question decision: %+v", dec)
	}
	select {
	case err := <-errCh:
		t.Fatal(err)
	case got := <-done:
		if got.Approved || got.Question != "Which endpoint?" {
			t.Fatalf("unexpected response decision: %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("Request did not return after question")
	}
	if b.PendingCount() != 0 {
		t.Fatalf("pending request leaked: %d", b.PendingCount())
	}
	if _, err := b.Question(req.ID, "user-1", "again"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("duplicate question error = %v", err)
	}
	if _, err := b.Decide(req.ID, "user-1", true, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("decide after question error = %v", err)
	}
}

func TestBrokerPersistentDecisionRequiresConfirmationForNonPersistentRequest(t *testing.T) {
	n := &fakeNotifier{}
	b := newTestBroker(t, n)
	b.allowPersistent = true

	done := make(chan Decision, 1)
	go func() {
		dec, _ := b.Request(context.Background(), Request{
			Domains: []string{"api.example.com"},
			Reason:  "no persistent flag",
		})
		done <- dec
	}()
	req := waitPublished(t, n)
	if req.Persistent {
		t.Fatal("request should not have persistent flag")
	}
	dec, err := b.Decide(req.ID, "user-1", true, true)
	if err != nil {
		t.Fatal(err)
	}
	if dec.Approved || dec.Persistent || dec.TTL != 0 {
		t.Fatalf("unconfirmed persistent decision should not be granted: %+v", dec)
	}
	select {
	case got := <-done:
		if got.Approved || got.Persistent {
			t.Fatalf("unexpected response decision: %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("Request did not return")
	}
}

func TestBrokerPersistentConfirmedGrant(t *testing.T) {
	n := &fakeNotifier{}
	b := newTestBroker(t, n)
	b.allowPersistent = true

	done := make(chan Decision, 1)
	go func() {
		dec, _ := b.Request(context.Background(), Request{
			Domains: []string{"api.example.com"},
			Reason:  "no persistent flag",
		})
		done <- dec
	}()
	req := waitPublished(t, n)
	dec, err := b.DecideConfirmed(req.ID, "user-1", true, true)
	if err != nil {
		t.Fatal(err)
	}
	if !dec.Approved || !dec.Persistent || dec.TTL != 0 {
		t.Fatalf("unexpected confirmed persistent decision: %+v", dec)
	}
	select {
	case got := <-done:
		if !got.Approved || !got.Persistent {
			t.Fatalf("unexpected response decision: %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("Request did not return")
	}
}

type blockingErrNotifier struct {
	published chan Request
	release   chan struct{}
}

func (n *blockingErrNotifier) Publish(_ context.Context, req Request) (MessageRef, error) {
	n.published <- req
	<-n.release
	return MessageRef{}, errors.New("publish failed")
}

func (n *blockingErrNotifier) Resolve(context.Context, MessageRef, Decision) error { return nil }
func (n *blockingErrNotifier) Close() error                                        { return nil }

func TestBrokerQuestionRejectedWhilePublishing(t *testing.T) {
	n := &blockingErrNotifier{published: make(chan Request, 1), release: make(chan struct{})}
	b := newTestBroker(t, n)

	errCh := make(chan error, 1)
	go func() {
		_, err := b.Request(context.Background(), Request{
			Domains: []string{"api.example.com"},
			Reason:  "need API",
		})
		errCh <- err
	}()
	req := <-n.published
	if _, err := b.Question(req.ID, "user-1", "Which endpoint?"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("question during publish error = %v, want ErrNotFound", err)
	}
	close(n.release)
	if err := <-errCh; err == nil {
		t.Fatal("Request should fail when Publish fails")
	}
	if b.PendingCount() != 0 {
		t.Fatalf("pending request leaked: %d", b.PendingCount())
	}
}

func TestBrokerPersistentDisabledKeepsRequestPending(t *testing.T) {
	n := &fakeNotifier{}
	b := newTestBroker(t, n)

	done := make(chan Decision, 1)
	go func() {
		dec, _ := b.Request(context.Background(), Request{
			Domains: []string{"api.example.com"},
			Reason:  "normal request",
		})
		done <- dec
	}()
	req := waitPublished(t, n)
	if _, err := b.Decide(req.ID, "user-1", true, true); !errors.Is(err, ErrPersistentDisabled) {
		t.Fatalf("persistent error = %v", err)
	}
	if b.PendingCount() != 1 {
		t.Fatalf("request should remain pending, got %d", b.PendingCount())
	}
	if _, err := b.Decide(req.ID, "user-1", true, false); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if !got.Approved || got.Persistent {
			t.Fatalf("unexpected response decision: %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("Request did not return")
	}
}
