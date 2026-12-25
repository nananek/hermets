package auth

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	maxPendingRequests = 32
	MaxReasonLength    = 1000
	MaxQuestionLength  = 1000
)

var (
	ErrTimeout            = errors.New("approval request timed out")
	ErrUnauthorized       = errors.New("actor is not an allowed approver")
	ErrNotFound           = errors.New("approval request not found")
	ErrPersistentDisabled = errors.New("persistent approval is disabled")
	ErrInvalidRequest     = errors.New("invalid approval request")
	ErrTooManyRequests    = errors.New("too many pending approval requests")
)

type Request struct {
	ID           string        `json:"id"`
	Kind         string        `json:"kind"`
	Domains      []string      `json:"domains,omitempty"`
	Reason       string        `json:"reason"`
	SessionID    string        `json:"session_id,omitempty"`
	RequestedTTL time.Duration `json:"requested_ttl"`
	TTL          time.Duration `json:"ttl"`
	Persistent   bool          `json:"persistent"`
	CreatedAt    time.Time     `json:"created_at"`
}

type Decision struct {
	RequestID  string        `json:"request_id"`
	Request    Request       `json:"request"`
	Approved   bool          `json:"approved"`
	Persistent bool          `json:"persistent"`
	TTL        time.Duration `json:"ttl"`
	ApproverID string        `json:"approver_id,omitempty"`
	Reason     string        `json:"reason,omitempty"`
	Question   string        `json:"question,omitempty"`
	DecidedAt  time.Time     `json:"decided_at"`
}

type MessageRef struct {
	ChannelID string
	MessageID string
}

type Notifier interface {
	Publish(ctx context.Context, req Request) (MessageRef, error)
	Resolve(ctx context.Context, ref MessageRef, dec Decision) error
	Close() error
}

type BrokerConfig struct {
	ApproverIDs     []string
	RequestTimeout  time.Duration
	DefaultTTL      time.Duration
	MaxTTL          time.Duration
	AllowPersistent bool
}

type pendingState int

const (
	pendingPublishing pendingState = iota
	pendingActive
)

type pendingRequest struct {
	req   Request
	ref   MessageRef
	ch    chan Decision
	state pendingState
}

type Broker struct {
	mu              sync.Mutex
	pending         map[string]*pendingRequest
	notifier        Notifier
	approvers       map[string]struct{}
	requestTimeout  time.Duration
	defaultTTL      time.Duration
	maxTTL          time.Duration
	allowPersistent bool
	now             func() time.Time
}

func NewBroker(cfg BrokerConfig, notifier Notifier) (*Broker, error) {
	if notifier == nil {
		return nil, errors.New("notifier is required")
	}
	if len(cfg.ApproverIDs) == 0 {
		return nil, errors.New("at least one approver ID is required")
	}
	if cfg.RequestTimeout <= 0 {
		return nil, errors.New("request timeout must be positive")
	}
	if cfg.DefaultTTL <= 0 || cfg.MaxTTL <= 0 {
		return nil, errors.New("default TTL and max TTL must be positive")
	}
	if cfg.DefaultTTL > cfg.MaxTTL {
		return nil, errors.New("default TTL must not exceed max TTL")
	}
	approvers := make(map[string]struct{}, len(cfg.ApproverIDs))
	for _, id := range cfg.ApproverIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil, errors.New("approver ID must not be empty")
		}
		approvers[id] = struct{}{}
	}
	return &Broker{
		pending:         make(map[string]*pendingRequest),
		notifier:        notifier,
		approvers:       approvers,
		requestTimeout:  cfg.RequestTimeout,
		defaultTTL:      cfg.DefaultTTL,
		maxTTL:          cfg.MaxTTL,
		allowPersistent: cfg.AllowPersistent,
		now:             time.Now,
	}, nil
}

func (b *Broker) Request(ctx context.Context, req Request) (Decision, error) {
	req.Reason = strings.TrimSpace(req.Reason)
	if req.Kind == "" {
		req.Kind = "network"
	}
	if err := ValidateDomains(req.Domains); err != nil {
		return Decision{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if req.Reason == "" {
		return Decision{}, fmt.Errorf("%w: reason is required", ErrInvalidRequest)
	}
	req.Reason = truncateRunes(req.Reason, MaxReasonLength)
	req.SessionID = truncateRunes(req.SessionID, 128)
	domains := make([]string, 0, len(req.Domains))
	for _, d := range req.Domains {
		n, _ := NormalizeDomainPattern(d)
		domains = append(domains, n)
	}
	req.Domains = domains
	req.RequestedTTL = req.TTL
	if req.RequestedTTL <= 0 {
		req.RequestedTTL = b.defaultTTL
	}
	if req.RequestedTTL > b.maxTTL {
		req.RequestedTTL = b.maxTTL
	}
	req.TTL = req.RequestedTTL
	if req.Persistent && !b.allowPersistent {
		return Decision{}, ErrPersistentDisabled
	}
	id, err := randomID("req-")
	if err != nil {
		return Decision{}, err
	}
	req.ID = id
	req.CreatedAt = b.now()

	p := &pendingRequest{req: req, ch: make(chan Decision, 1), state: pendingPublishing}
	b.mu.Lock()
	if len(b.pending) >= maxPendingRequests {
		b.mu.Unlock()
		return Decision{}, ErrTooManyRequests
	}
	b.pending[req.ID] = p
	b.mu.Unlock()

	waitCtx, cancel := context.WithTimeout(ctx, b.requestTimeout)
	defer cancel()
	ref, err := b.notifier.Publish(waitCtx, req)
	if err != nil {
		b.removePendingIf(req.ID, p)
		return Decision{}, fmt.Errorf("publish approval request: %w", err)
	}
	if !b.activatePending(req.ID, p, ref) {
		return Decision{}, ErrNotFound
	}

	select {
	case dec := <-p.ch:
		return dec, nil
	case <-waitCtx.Done():
		if dec, decided := b.takeDecisionOrCancel(req.ID, p); decided {
			return dec, nil
		}
		dec := Decision{
			RequestID: req.ID,
			Request:   req,
			Approved:  false,
			Reason:    "timeout",
			DecidedAt: b.now(),
		}
		resolveCtx, resolveCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = b.notifier.Resolve(resolveCtx, ref, dec)
		resolveCancel()
		if errors.Is(waitCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			return Decision{}, ErrTimeout
		}
		return Decision{}, waitCtx.Err()
	}
}

func (b *Broker) activatePending(id string, p *pendingRequest, ref MessageRef) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	cur, ok := b.pending[id]
	if !ok || cur != p {
		return false
	}
	p.ref = ref
	p.state = pendingActive
	return true
}

func (b *Broker) removePendingIf(id string, p *pendingRequest) {
	b.mu.Lock()
	if cur, ok := b.pending[id]; ok && cur == p {
		delete(b.pending, id)
	}
	b.mu.Unlock()
}

// takeDecisionOrCancel atomically either removes the pending request for a
// timeout/cancellation or observes that an approver already decided it.
func (b *Broker) takeDecisionOrCancel(id string, p *pendingRequest) (Decision, bool) {
	b.mu.Lock()
	if cur, ok := b.pending[id]; ok && cur == p {
		delete(b.pending, id)
		b.mu.Unlock()
		return Decision{}, false
	}
	b.mu.Unlock()
	dec := <-p.ch
	return dec, true
}

func (b *Broker) Decide(id, actorID string, approved, persistent bool) (Decision, error) {
	return b.decide(id, actorID, approved, persistent, false)
}

// DecideConfirmed is Decide after an explicit extra confirmation, required to
// grant persistent access to a request that did not ask for it.
func (b *Broker) DecideConfirmed(id, actorID string, approved, persistent bool) (Decision, error) {
	return b.decide(id, actorID, approved, persistent, true)
}

func (b *Broker) decide(id, actorID string, approved, persistent, confirmed bool) (Decision, error) {
	if _, ok := b.approvers[actorID]; !ok {
		return Decision{}, ErrUnauthorized
	}
	b.mu.Lock()
	p, ok := b.pending[id]
	if !ok || p.state != pendingActive {
		b.mu.Unlock()
		return Decision{}, ErrNotFound
	}
	if persistent && !b.allowPersistent {
		b.mu.Unlock()
		return Decision{}, ErrPersistentDisabled
	}
	if approved && persistent && !p.req.Persistent && !confirmed {
		delete(b.pending, id)
		dec := Decision{
			RequestID:  id,
			Request:    p.req,
			Approved:   false,
			Persistent: false,
			ApproverID: actorID,
			Reason:     "persistent approval requires explicit confirmation",
			DecidedAt:  b.now(),
		}
		p.ch <- dec
		b.mu.Unlock()
		return dec, nil
	}
	delete(b.pending, id)

	dec := Decision{
		RequestID:  id,
		Request:    p.req,
		Approved:   approved,
		Persistent: approved && persistent,
		ApproverID: actorID,
		DecidedAt:  b.now(),
	}
	if approved {
		if persistent {
			dec.Persistent = true
			dec.TTL = 0
		} else {
			dec.TTL = p.req.TTL
		}
	}
	p.ch <- dec
	b.mu.Unlock()
	return dec, nil
}

// Question closes a pending request without approving or denying it and
// returns the approver's question to the requester.
func (b *Broker) Question(id, actorID, question string) (Decision, error) {
	if _, ok := b.approvers[actorID]; !ok {
		return Decision{}, ErrUnauthorized
	}
	question = strings.TrimSpace(question)
	if question == "" {
		return Decision{}, fmt.Errorf("%w: question is required", ErrInvalidRequest)
	}
	question = truncateRunes(question, MaxQuestionLength)
	b.mu.Lock()
	p, ok := b.pending[id]
	if !ok || p.state != pendingActive {
		b.mu.Unlock()
		return Decision{}, ErrNotFound
	}
	delete(b.pending, id)

	dec := Decision{
		RequestID:  id,
		Request:    p.req,
		Approved:   false,
		Question:   question,
		ApproverID: actorID,
		DecidedAt:  b.now(),
	}
	p.ch <- dec
	b.mu.Unlock()
	return dec, nil
}

func (b *Broker) PendingCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.pending)
}

func (b *Broker) Pending() []Request {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]Request, 0, len(b.pending))
	for _, p := range b.pending {
		out = append(out, p.req)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}
