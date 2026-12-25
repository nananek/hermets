package mcp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/user"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nananek/hermets/internal/auth"
)

const (
	latestProtocolVersion = "2025-06-18"
	maxMessageBytes       = 4 * 1024 * 1024
)

var supportedProtocolVersions = map[string]struct{}{
	"2024-11-05": {},
	"2025-03-26": {},
	"2025-06-18": {},
}

type CredentialRoute struct {
	Name        string   `json:"name"`
	Hosts       []string `json:"hosts"`
	Header      string   `json:"header"`
	Placeholder string   `json:"placeholder"`
	ProxyURL    string   `json:"proxy_url,omitempty"`
}

type Options struct {
	AllowedUIDs     []uint32
	Routes          []CredentialRoute
	ProxyURL        string
	Version         string
	Logger          *slog.Logger
	TailscaleStatus func() any
}

type Server struct {
	manager         *auth.Manager
	broker          *auth.Broker
	allowedUIDs     map[uint32]struct{}
	routes          []CredentialRoute
	proxyURL        string
	version         string
	logger          *slog.Logger
	tools           []toolDefinition
	tailscaleStatus func() any
}

func New(manager *auth.Manager, broker *auth.Broker, opts Options) (*Server, error) {
	if manager == nil {
		return nil, errors.New("authorization manager is required")
	}
	if broker == nil {
		return nil, errors.New("approval broker is required")
	}
	if len(opts.AllowedUIDs) == 0 {
		return nil, errors.New("at least one allowed UID is required")
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	version := opts.Version
	if version == "" {
		version = "dev"
	}
	allowed := make(map[uint32]struct{}, len(opts.AllowedUIDs))
	for _, uid := range opts.AllowedUIDs {
		allowed[uid] = struct{}{}
	}
	routes := make([]CredentialRoute, len(opts.Routes))
	copy(routes, opts.Routes)
	for i := range routes {
		if routes[i].ProxyURL == "" {
			routes[i].ProxyURL = opts.ProxyURL
		}
	}
	s := &Server{
		manager:         manager,
		broker:          broker,
		allowedUIDs:     allowed,
		routes:          routes,
		proxyURL:        opts.ProxyURL,
		version:         version,
		logger:          logger,
		tailscaleStatus: opts.TailscaleStatus,
	}
	s.tools = s.buildTools()
	return s, nil
}

func Listen(socketPath string, mode os.FileMode, group string) (net.Listener, error) {
	if info, err := os.Lstat(socketPath); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("refusing to remove non-socket path %s", socketPath)
		}
		if err := os.Remove(socketPath); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, err
	}
	if group != "" {
		g, err := user.LookupGroup(group)
		if err != nil {
			ln.Close()
			return nil, fmt.Errorf("lookup socket group %q: %w", group, err)
		}
		gid, err := strconv.Atoi(g.Gid)
		if err != nil {
			ln.Close()
			return nil, err
		}
		if err := os.Chown(socketPath, -1, gid); err != nil {
			ln.Close()
			return nil, err
		}
	}
	if err := os.Chmod(socketPath, mode); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go s.handleConn(ctx, conn)
	}
}

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	uid, err := checkPeerUID(conn, s.allowedUIDs)
	if err != nil {
		s.logger.Warn("rejected MCP connection", "error", err)
		return
	}
	sessionID := randomSessionID()
	s.logger.Debug("MCP connection accepted", "uid", uid, "session_id", sessionID)
	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 0, 64*1024), maxMessageBytes)
	encoder := json.NewEncoder(conn)
	var writeMu sync.Mutex
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		resp := s.handleMessage(ctx, sessionID, line)
		if resp == nil {
			continue
		}
		writeMu.Lock()
		err := encoder.Encode(resp)
		writeMu.Unlock()
		if err != nil {
			s.logger.Debug("MCP write failed", "error", err)
			return
		}
	}
	if err := scanner.Err(); err != nil {
		s.logger.Debug("MCP read failed", "error", err)
	}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func (s *Server) handleMessage(ctx context.Context, sessionID string, raw []byte) *rpcResponse {
	var req rpcRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return errorResponse(json.RawMessage("null"), -32700, "parse error", nil)
	}
	isNotification := len(req.ID) == 0 || string(req.ID) == "null"
	if req.JSONRPC != "2.0" || req.Method == "" {
		if isNotification {
			return nil
		}
		return errorResponse(req.ID, -32600, "invalid request", nil)
	}
	if req.Method == "notifications/initialized" || strings.HasPrefix(req.Method, "notifications/") {
		return nil
	}
	if isNotification {
		return nil
	}
	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if len(req.Params) > 0 {
			_ = json.Unmarshal(req.Params, &params)
		}
		version := latestProtocolVersion
		if _, ok := supportedProtocolVersions[params.ProtocolVersion]; ok {
			version = params.ProtocolVersion
		}
		return resultResponse(req.ID, map[string]any{
			"protocolVersion": version,
			"capabilities": map[string]any{
				"tools": map[string]any{"listChanged": false},
			},
			"serverInfo": map[string]any{
				"name":    "hermets-gatekeeper",
				"version": s.version,
			},
		})
	case "ping":
		return resultResponse(req.ID, map[string]any{})
	case "tools/list":
		return resultResponse(req.ID, map[string]any{"tools": s.tools})
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.Name == "" {
			return errorResponse(req.ID, -32602, "invalid params", nil)
		}
		result, rpcErr := s.callTool(ctx, sessionID, params.Name, params.Arguments)
		if rpcErr != nil {
			return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: rpcErr}
		}
		return resultResponse(req.ID, result)
	default:
		return errorResponse(req.ID, -32601, "method not found", nil)
	}
}

func resultResponse(id json.RawMessage, result any) *rpcResponse {
	return &rpcResponse{JSONRPC: "2.0", ID: id, Result: result}
}

func errorResponse(id json.RawMessage, code int, message string, data any) *rpcResponse {
	return &rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &rpcError{Code: code, Message: message, Data: data},
	}
}

type toolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func (s *Server) buildTools() []toolDefinition {
	return []toolDefinition{
		{
			Name:        "request_network_access",
			Description: "Request Discord approval for outbound access to the given domains. Waits for an approver and registers a time-limited or persistent grant on approval. Returns status approved, denied, or question. If status is question, read the question, update reason (and domains if needed), and call request_network_access again.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"domains": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"minItems":    1,
						"maxItems":    20,
						"description": "Exact hostnames, IP addresses, or wildcard patterns such as *.example.com.",
					},
					"reason": map[string]any{
						"type":        "string",
						"description": "Why the access is needed. Shown to the Discord approver.",
					},
					"ttl_seconds": map[string]any{
						"type":        "integer",
						"minimum":     1,
						"description": "Requested grant lifetime in seconds. Clamped to the server maximum.",
					},
					"persistent": map[string]any{
						"type":        "boolean",
						"description": "Request an approval that survives restarts. Only available when enabled by policy.",
					},
					"session_id": map[string]any{
						"type":        "string",
						"description": "Optional caller session identifier for audit and per-session grants.",
					},
				},
				"required":             []string{"domains", "reason"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "list_network_access",
			Description: "List currently active network grants and the configured persistent allowlist.",
			InputSchema: map[string]any{
				"type":                 "object",
				"properties":           map[string]any{},
				"additionalProperties": false,
			},
		},
		{
			Name:        "revoke_network_access",
			Description: "Revoke one of the active network grants previously approved for this agent.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"grant_id": map[string]any{"type": "string"},
				},
				"required":             []string{"grant_id"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "list_credential_routes",
			Description: "List persistent HTTP endpoints whose placeholder Authorization header is rewritten by the gatekeeper proxy. Secret values are never returned.",
			InputSchema: map[string]any{
				"type":                 "object",
				"properties":           map[string]any{},
				"additionalProperties": false,
			},
		},
		{
			Name:        "get_tailscale_status",
			Description: "Return the embedded tsnet node status (state, hostname, Tailscale IPs). The login URL is only available in the gatekeeper status file and logs.",
			InputSchema: map[string]any{
				"type":                 "object",
				"properties":           map[string]any{},
				"additionalProperties": false,
			},
		},
	}
}

type toolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolResult struct {
	Content           []toolContent `json:"content"`
	StructuredContent any           `json:"structuredContent,omitempty"`
	IsError           bool          `json:"isError,omitempty"`
}

func (s *Server) callTool(ctx context.Context, sessionID, name string, args json.RawMessage) (toolResult, *rpcError) {
	switch name {
	case "request_network_access":
		return s.toolRequestNetwork(ctx, sessionID, args), nil
	case "list_network_access":
		return s.toolListNetwork(), nil
	case "revoke_network_access":
		return s.toolRevokeNetwork(args), nil
	case "list_credential_routes":
		return s.toolListCredentialRoutes(), nil
	case "get_tailscale_status":
		return s.toolGetTailscaleStatus(), nil
	default:
		return toolResult{}, &rpcError{Code: -32602, Message: fmt.Sprintf("unknown tool %q", name)}
	}
}

func (s *Server) toolRequestNetwork(ctx context.Context, sessionID string, raw json.RawMessage) toolResult {
	var args struct {
		Domains    []string `json:"domains"`
		Reason     string   `json:"reason"`
		TTLSeconds int      `json:"ttl_seconds"`
		Persistent bool     `json:"persistent"`
		SessionID  string   `json:"session_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errorTool("invalid arguments: " + err.Error())
	}
	if args.SessionID != "" {
		sessionID = args.SessionID
	}
	req := auth.Request{
		Kind:       "network",
		Domains:    args.Domains,
		Reason:     args.Reason,
		SessionID:  sessionID,
		Persistent: args.Persistent,
	}
	if args.TTLSeconds > 0 {
		req.TTL = time.Duration(args.TTLSeconds) * time.Second
	}
	dec, err := s.broker.Request(ctx, req)
	if err != nil {
		return errorTool(fmt.Sprintf("approval request failed: %v", err))
	}
	status := "denied"
	if dec.Approved {
		status = "approved"
	} else if dec.Question != "" {
		status = "question"
	}
	result := map[string]any{
		"request_id": dec.RequestID,
		"approved":   dec.Approved,
		"status":     status,
		"domains":    dec.Request.Domains,
	}
	if dec.Question != "" {
		result["question"] = dec.Question
		result["approver_id"] = dec.ApproverID
	}
	if dec.Approved {
		grant := auth.Grant{
			Domains:    dec.Request.Domains,
			Reason:     dec.Request.Reason,
			SessionID:  dec.Request.SessionID,
			ApproverID: dec.ApproverID,
			CreatedAt:  dec.DecidedAt,
			Persistent: dec.Persistent,
		}
		if !dec.Persistent {
			expires := dec.DecidedAt.Add(dec.TTL)
			grant.ExpiresAt = &expires
		}
		saved, err := s.manager.Add(grant)
		if err != nil {
			return errorTool("failed to store grant: " + err.Error())
		}
		result["grant_id"] = saved.ID
		result["persistent"] = saved.Persistent
		result["expires_at"] = saved.ExpiresAt
		result["approver_id"] = dec.ApproverID
	}
	return okTool(result)
}

func (s *Server) toolListNetwork() toolResult {
	return okTool(map[string]any{
		"persistent_allow_domains": s.manager.StaticDomains(),
		"grants":                   s.manager.List(),
	})
}

func (s *Server) toolRevokeNetwork(raw json.RawMessage) toolResult {
	var args struct {
		GrantID string `json:"grant_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || strings.TrimSpace(args.GrantID) == "" {
		return errorTool("grant_id is required")
	}
	revoked := s.manager.Revoke(args.GrantID)
	return okTool(map[string]any{"grant_id": args.GrantID, "revoked": revoked})
}

func (s *Server) toolListCredentialRoutes() toolResult {
	return okTool(map[string]any{
		"proxy_url": s.proxyURL,
		"routes":    s.routes,
	})
}

func (s *Server) toolGetTailscaleStatus() toolResult {
	var status any = map[string]any{"enabled": false}
	if s.tailscaleStatus != nil {
		status = s.tailscaleStatus()
	}
	return okTool(map[string]any{"tailscale": status})
}

func okTool(structured any) toolResult {
	text, _ := json.MarshalIndent(structured, "", "  ")
	return toolResult{
		Content:           []toolContent{{Type: "text", Text: string(text)}},
		StructuredContent: structured,
	}
}

func errorTool(message string) toolResult {
	return toolResult{
		Content: []toolContent{{Type: "text", Text: message}},
		IsError: true,
	}
}

func randomSessionID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "sess-fallback"
	}
	return "sess-" + hex.EncodeToString(b)
}
