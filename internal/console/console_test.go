package console

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nananek/hermets/internal/auth"
)

type fakeNotifier struct{}

func (fakeNotifier) Publish(context.Context, auth.Request) (auth.MessageRef, error) {
	return auth.MessageRef{ChannelID: "c", MessageID: "m"}, nil
}
func (fakeNotifier) Resolve(context.Context, auth.MessageRef, auth.Decision) error { return nil }
func (fakeNotifier) Close() error                                                  { return nil }

func newTestConsole(t *testing.T) (http.Handler, *auth.Manager) {
	t.Helper()
	manager, err := auth.NewManager([]string{"persistent.example.com"}, "")
	if err != nil {
		t.Fatal(err)
	}
	broker, err := auth.NewBroker(auth.BrokerConfig{
		ApproverIDs:    []string{"user-1"},
		RequestTimeout: time.Second,
		DefaultTTL:     time.Minute,
		MaxTTL:         time.Hour,
	}, fakeNotifier{})
	if err != nil {
		t.Fatal(err)
	}
	handler := New(Options{
		Version:  "test",
		Node:     "hermets-gatekeeper",
		ProxyURL: "http://127.0.0.1:18080",
		Routes: []map[string]any{
			{"name": "example", "hosts": []string{"mcp.example.com"}, "header": "Authorization", "placeholder": "Bearer HERMETS_REPLACE_THIS"},
		},
		Manager: manager,
		Broker:  broker,
		TailscaleStatus: func() any {
			return map[string]any{"enabled": true, "state": "Running"}
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	return handler, manager
}

func TestConsoleIndexAndAPI(t *testing.T) {
	handler, manager := newTestConsole(t)
	exp := time.Now().Add(time.Hour)
	grant, err := manager.Add(auth.Grant{Domains: []string{"api.example.com"}, Reason: "test", ExpiresAt: &exp})
	if err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("index status = %d", rec.Code)
	}
	if rec.Header().Get("Content-Security-Policy") == "" {
		t.Fatal("missing CSP header")
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("hermets gatekeeper")) {
		t.Fatal("index should contain console title")
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("api status = %d", rec.Code)
	}
	var snap snapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Version != "test" || snap.Node != "hermets-gatekeeper" || len(snap.Grants) != 1 {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	if len(snap.PersistentAllowDomains) != 1 || snap.PersistentAllowDomains[0] != "persistent.example.com" {
		t.Fatalf("unexpected persistent domains: %+v", snap.PersistentAllowDomains)
	}
	if snap.PendingCount != 0 || snap.Routes == nil {
		t.Fatalf("unexpected snapshot fields: %+v", snap)
	}

	body, _ := json.Marshal(map[string]string{"grant_id": grant.ID})
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/grants/revoke", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke status = %d body=%s", rec.Code, rec.Body.String())
	}
	if manager.Allowed("api.example.com") {
		t.Fatal("grant should be revoked")
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/missing", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing path status = %d", rec.Code)
	}
}
