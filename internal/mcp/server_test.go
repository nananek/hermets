package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nananek/hermets/internal/auth"
)

type testNotifier struct {
	mu       sync.Mutex
	requests chan auth.Request
	resolved chan auth.Decision
}

func newTestNotifier() *testNotifier {
	return &testNotifier{
		requests: make(chan auth.Request, 4),
		resolved: make(chan auth.Decision, 4),
	}
}

func (n *testNotifier) Publish(_ context.Context, req auth.Request) (auth.MessageRef, error) {
	n.requests <- req
	return auth.MessageRef{ChannelID: "test", MessageID: req.ID}, nil
}

func (n *testNotifier) Resolve(_ context.Context, _ auth.MessageRef, dec auth.Decision) error {
	n.resolved <- dec
	return nil
}

func (n *testNotifier) Close() error { return nil }

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func TestMCPServerApprovalFlowOverUnixSocket(t *testing.T) {
	notifier := newTestNotifier()
	manager, err := auth.NewManager([]string{"persistent.example.com"}, "")
	if err != nil {
		t.Fatal(err)
	}
	broker, err := auth.NewBroker(auth.BrokerConfig{
		ApproverIDs:    []string{"approver-1"},
		RequestTimeout: 3 * time.Second,
		DefaultTTL:     time.Minute,
		MaxTTL:         time.Hour,
	}, notifier)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(manager, broker, Options{
		AllowedUIDs: []uint32{uint32(os.Getuid())},
		ProxyURL:    "http://127.0.0.1:18080",
		Version:     "test",
		Routes: []CredentialRoute{{
			Name:        "example",
			Hosts:       []string{"mcp.example.com"},
			Header:      "Authorization",
			Placeholder: auth.DefaultPlaceholder,
		}},
		TailscaleStatus: func() any {
			return map[string]any{"enabled": true, "state": "Running"}
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	socketPath := filepath.Join(os.TempDir(), fmt.Sprintf("hermets-mcp-test-%d.sock", time.Now().UnixNano()))
	ln, err := Listen(socketPath, 0o600, "")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(socketPath)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Serve(ctx, ln) }()

	conn, err := net.Dial("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	reader := bufio.NewScanner(conn)
	writer := json.NewEncoder(conn)

	read := func() rpcMessage {
		t.Helper()
		if !reader.Scan() {
			t.Fatalf("scan failed: %v", reader.Err())
		}
		var msg rpcMessage
		if err := json.Unmarshal(reader.Bytes(), &msg); err != nil {
			t.Fatal(err)
		}
		if msg.Error != nil {
			t.Fatalf("rpc error: %+v", msg.Error)
		}
		return msg
	}
	send := func(v any) {
		t.Helper()
		if err := writer.Encode(v); err != nil {
			t.Fatal(err)
		}
	}

	send(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params":  map[string]any{"protocolVersion": "2025-06-18"},
	})
	initResp := read()
	var initResult map[string]any
	if err := json.Unmarshal(initResp.Result, &initResult); err != nil {
		t.Fatal(err)
	}
	if initResult["protocolVersion"] != "2025-06-18" {
		t.Fatalf("unexpected protocol version: %v", initResult["protocolVersion"])
	}

	send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	send(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	toolsResp := read()
	var toolsResult struct {
		Tools []toolDefinition `json:"tools"`
	}
	if err := json.Unmarshal(toolsResp.Result, &toolsResult); err != nil {
		t.Fatal(err)
	}
	if len(toolsResult.Tools) != 5 {
		t.Fatalf("got %d tools, want 5", len(toolsResult.Tools))
	}

	send(map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "request_network_access",
			"arguments": map[string]any{
				"domains":     []string{"api.example.com"},
				"reason":      "unit test",
				"ttl_seconds": 120,
			},
		},
	})
	var req auth.Request
	select {
	case req = <-notifier.requests:
	case <-time.After(time.Second):
		t.Fatal("approval request was not published")
	}
	if req.Domains[0] != "api.example.com" {
		t.Fatalf("unexpected request: %+v", req)
	}
	dec, err := broker.Decide(req.ID, "approver-1", true, false)
	if err != nil {
		t.Fatal(err)
	}
	if !dec.Approved {
		t.Fatal("decision should be approved")
	}
	callResp := read()
	var callResult toolResult
	if err := json.Unmarshal(callResp.Result, &callResult); err != nil {
		t.Fatal(err)
	}
	if callResult.IsError {
		t.Fatalf("tool returned error: %+v", callResult.Content)
	}
	structured, ok := callResult.StructuredContent.(map[string]any)
	if !ok || structured["approved"] != true {
		t.Fatalf("unexpected structured content: %#v", callResult.StructuredContent)
	}
	if !manager.Allowed("api.example.com") {
		t.Fatal("approved grant was not stored")
	}

	send(map[string]any{
		"jsonrpc": "2.0",
		"id":      4,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "list_credential_routes",
			"arguments": map[string]any{},
		},
	})
	routesResp := read()
	var routesResult toolResult
	if err := json.Unmarshal(routesResp.Result, &routesResult); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(routesResult.StructuredContent)
	if len(body) == 0 || !json.Valid(body) {
		t.Fatalf("invalid routes result: %s", body)
	}
	if string(body) == "" {
		t.Fatal("empty routes result")
	}

	send(map[string]any{
		"jsonrpc": "2.0",
		"id":      5,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "get_tailscale_status",
			"arguments": map[string]any{},
		},
	})
	tsResp := read()
	var tsResult toolResult
	if err := json.Unmarshal(tsResp.Result, &tsResult); err != nil {
		t.Fatal(err)
	}
	if tsResult.IsError {
		t.Fatalf("tailscale status returned error: %+v", tsResult.Content)
	}
	tsBody, _ := json.Marshal(tsResult.StructuredContent)
	if !strings.Contains(string(tsBody), `"state":"Running"`) {
		t.Fatalf("unexpected tailscale status: %s", tsBody)
	}
}

func TestPeerUIDRejectsUnexpectedUID(t *testing.T) {
	ln, err := net.Listen("unix", filepath.Join(os.TempDir(), fmt.Sprintf("hermets-peer-test-%d.sock", time.Now().UnixNano())))
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(ln.(*net.UnixListener).Addr().String())
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, _ := ln.Accept()
		accepted <- c
	}()
	client, err := net.Dial("unix", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	serverConn := <-accepted
	defer serverConn.Close()
	wrong := map[uint32]struct{}{uint32(os.Getuid()) + 9999: {}}
	if _, err := checkPeerUID(serverConn, wrong); err == nil {
		t.Fatal("unexpected peer UID should be rejected")
	}
}

func TestToolRequestNetworkQuestionThenRetry(t *testing.T) {
	notifier := newTestNotifier()
	manager, err := auth.NewManager(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	broker, err := auth.NewBroker(auth.BrokerConfig{
		ApproverIDs:    []string{"approver-1"},
		RequestTimeout: 2 * time.Second,
		DefaultTTL:     time.Minute,
		MaxTTL:         time.Hour,
	}, notifier)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(manager, broker, Options{
		AllowedUIDs: []uint32{uint32(os.Getuid())},
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}

	firstArgs := json.RawMessage(`{"domains":["api.example.com"],"reason":"need API"}`)
	firstCh := make(chan toolResult, 1)
	go func() {
		firstCh <- srv.toolRequestNetwork(context.Background(), "sess-1", firstArgs)
	}()
	var firstReq auth.Request
	select {
	case firstReq = <-notifier.requests:
	case <-time.After(time.Second):
		t.Fatal("first request was not published")
	}
	if _, err := broker.Question(firstReq.ID, "approver-1", "Which endpoint?"); err != nil {
		t.Fatal(err)
	}
	first := <-firstCh
	if first.IsError {
		t.Fatalf("question returned tool error: %+v", first.Content)
	}
	firstStructured, ok := first.StructuredContent.(map[string]any)
	if !ok {
		t.Fatalf("unexpected structured content: %#v", first.StructuredContent)
	}
	if firstStructured["approved"] != false || firstStructured["status"] != "question" || firstStructured["question"] != "Which endpoint?" {
		t.Fatalf("unexpected question result: %#v", firstStructured)
	}
	if _, exists := firstStructured["grant_id"]; exists {
		t.Fatalf("question must not create a grant: %#v", firstStructured)
	}

	secondArgs := json.RawMessage(`{"domains":["api.example.com"],"reason":"need API; answer: v2 endpoint"}`)
	secondCh := make(chan toolResult, 1)
	go func() {
		secondCh <- srv.toolRequestNetwork(context.Background(), "sess-1", secondArgs)
	}()
	var secondReq auth.Request
	select {
	case secondReq = <-notifier.requests:
	case <-time.After(time.Second):
		t.Fatal("retry request was not published")
	}
	if secondReq.ID == firstReq.ID {
		t.Fatal("retry must create a new request")
	}
	if secondReq.Reason != "need API; answer: v2 endpoint" {
		t.Fatalf("unexpected retry reason: %q", secondReq.Reason)
	}
	if _, err := broker.Decide(secondReq.ID, "approver-1", true, false); err != nil {
		t.Fatal(err)
	}
	second := <-secondCh
	secondStructured, ok := second.StructuredContent.(map[string]any)
	if !ok || secondStructured["approved"] != true || secondStructured["status"] != "approved" {
		t.Fatalf("unexpected retry result: %#v", second.StructuredContent)
	}
	if !manager.Allowed("api.example.com") {
		t.Fatal("approved retry grant was not stored")
	}
}

func TestToolRequestNetworkCanBeApprovedPersistently(t *testing.T) {
	notifier := newTestNotifier()
	manager, err := auth.NewManager(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	broker, err := auth.NewBroker(auth.BrokerConfig{
		ApproverIDs:     []string{"approver-1"},
		RequestTimeout:  2 * time.Second,
		DefaultTTL:      time.Minute,
		MaxTTL:          time.Hour,
		AllowPersistent: true,
	}, notifier)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(manager, broker, Options{
		AllowedUIDs: []uint32{uint32(os.Getuid())},
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}

	args := json.RawMessage(`{"domains":["api.example.com"],"reason":"need API"}`)
	resultCh := make(chan toolResult, 1)
	go func() {
		resultCh <- srv.toolRequestNetwork(context.Background(), "sess-1", args)
	}()
	var req auth.Request
	select {
	case req = <-notifier.requests:
	case <-time.After(time.Second):
		t.Fatal("request was not published")
	}
	if req.Persistent {
		t.Fatal("request did not ask for persistent approval")
	}
	if _, err := broker.DecideConfirmed(req.ID, "approver-1", true, true); err != nil {
		t.Fatal(err)
	}
	result := <-resultCh
	if result.IsError {
		t.Fatalf("tool returned error: %+v", result.Content)
	}
	structured, ok := result.StructuredContent.(map[string]any)
	if !ok || structured["approved"] != true || structured["persistent"] != true || structured["status"] != "approved" {
		t.Fatalf("unexpected structured content: %#v", result.StructuredContent)
	}
	grants := manager.List()
	if len(grants) != 1 || !grants[0].Persistent || grants[0].ExpiresAt != nil {
		t.Fatalf("unexpected stored grants: %+v", grants)
	}
}
