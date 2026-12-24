package proxy

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nananek/hermets/internal/auth"
)

type Credential struct {
	Name        string
	Hosts       []string
	Header      string
	Placeholder string
	Prefix      string
	Secret      string
}

type Config struct {
	AllowedPorts      []int
	Credentials       []Credential
	UpstreamTransport http.RoundTripper
	EgressDial        func(ctx context.Context, network, addr string) (net.Conn, error)
}

type Server struct {
	manager     *auth.Manager
	ca          *CA
	logger      *slog.Logger
	ports       map[int]struct{}
	credentials []Credential
	transport   http.RoundTripper
}

func NewServer(cfg Config, manager *auth.Manager, ca *CA, logger *slog.Logger) (*Server, error) {
	if manager == nil {
		return nil, errors.New("authorization manager is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	ports := make(map[int]struct{}, len(cfg.AllowedPorts))
	for _, p := range cfg.AllowedPorts {
		if p < 1 || p > 65535 {
			return nil, fmt.Errorf("invalid allowed port %d", p)
		}
		ports[p] = struct{}{}
	}
	if len(ports) == 0 {
		return nil, errors.New("at least one allowed port is required")
	}
	creds := make([]Credential, 0, len(cfg.Credentials))
	for i := range cfg.Credentials {
		c := cfg.Credentials[i]
		if c.Name == "" {
			return nil, fmt.Errorf("credential %d is missing name", i)
		}
		if len(c.Hosts) == 0 {
			return nil, fmt.Errorf("credential %s is missing hosts", c.Name)
		}
		if c.Header == "" {
			c.Header = "Authorization"
		}
		if c.Placeholder == "" {
			c.Placeholder = auth.DefaultPlaceholder
		}
		if c.Prefix == "" {
			c.Prefix = "Bearer "
		}
		if c.Secret == "" {
			return nil, fmt.Errorf("credential %s has an empty secret", c.Name)
		}
		if strings.ContainsAny(c.Secret+c.Prefix+c.Placeholder, "\r\n") {
			return nil, fmt.Errorf("credential %s contains a newline", c.Name)
		}
		creds = append(creds, c)
	}
	transport := cfg.UpstreamTransport
	if transport == nil {
		transport = defaultTransport(cfg.EgressDial)
	}
	return &Server{
		manager:     manager,
		ca:          ca,
		logger:      logger,
		ports:       ports,
		credentials: creds,
		transport:   transport,
	}, nil
}

func defaultTransport(dial func(ctx context.Context, network, addr string) (net.Conn, error)) *http.Transport {
	t := &http.Transport{
		Proxy:                 nil,
		ForceAttemptHTTP2:     false,
		TLSNextProto:          map[string]func(string, *tls.Conn) http.RoundTripper{},
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
	}
	if dial != nil {
		t.DialContext = dial
	}
	return t
}

func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 30 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	err := srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		s.handleConnect(w, r)
		return
	}
	s.handlePlainProxy(w, r)
}

func (s *Server) handlePlainProxy(w http.ResponseWriter, r *http.Request) {
	scheme := "http"
	authority := r.Host
	if r.URL != nil && r.URL.Host != "" {
		authority = r.URL.Host
		if r.URL.Scheme != "" {
			scheme = strings.ToLower(r.URL.Scheme)
		}
	}
	if scheme != "http" && scheme != "https" {
		http.Error(w, "unsupported proxy scheme", http.StatusBadRequest)
		return
	}
	defaultPort := "80"
	if scheme == "https" {
		defaultPort = "443"
	}
	host, port, err := splitAuthority(authority, defaultPort)
	if err != nil {
		http.Error(w, "invalid target authority", http.StatusBadRequest)
		return
	}
	if !s.portAllowed(port) {
		http.Error(w, "target port is not allowed", http.StatusForbidden)
		return
	}
	if !s.manager.Allowed(host) {
		s.logger.Info("proxy request denied", "host", host, "port", port)
		http.Error(w, fmt.Sprintf("network access to %s is not authorized; call the hermets-gatekeeper request_network_access MCP tool", host), http.StatusForbidden)
		return
	}
	if err := s.rewriteCredentials(r, host); err != nil {
		s.logger.Warn("credential rewrite rejected", "host", host, "error", err)
		http.Error(w, "credential placeholder cannot be rewritten for this host", http.StatusBadGateway)
		return
	}
	s.forward(w, r, scheme, host, net.JoinHostPort(host, port))
}

func (s *Server) handleConnect(w http.ResponseWriter, r *http.Request) {
	host, port, err := splitAuthority(r.Host, "443")
	if err != nil {
		http.Error(w, "invalid CONNECT authority", http.StatusBadRequest)
		return
	}
	if !s.portAllowed(port) {
		http.Error(w, "target port is not allowed", http.StatusForbidden)
		return
	}
	if !s.manager.Allowed(host) {
		s.logger.Info("proxy CONNECT denied", "host", host, "port", port)
		http.Error(w, fmt.Sprintf("network access to %s is not authorized; call the hermets-gatekeeper request_network_access MCP tool", host), http.StatusForbidden)
		return
	}
	if !s.needsMITM(host) {
		s.tunnel(w, r, net.JoinHostPort(host, port), host, port)
		return
	}
	if s.ca == nil {
		http.Error(w, "MITM CA is not configured", http.StatusInternalServerError)
		return
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijacking not supported", http.StatusInternalServerError)
		return
	}
	clientConn, _, err := hijacker.Hijack()
	if err != nil {
		return
	}
	if _, err := io.WriteString(clientConn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		clientConn.Close()
		return
	}
	tlsConn := tls.Server(clientConn, &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			name := hello.ServerName
			if name == "" {
				name = host
			}
			return s.ca.TLSCertificate(name)
		},
	})
	handshakeCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := tlsConn.HandshakeContext(handshakeCtx); err != nil {
		s.logger.Warn("MITM TLS handshake failed", "host", host, "error", err)
		tlsConn.Close()
		return
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !s.manager.Allowed(host) {
			http.Error(w, fmt.Sprintf("network access to %s is not authorized", host), http.StatusForbidden)
			return
		}
		if err := s.rewriteCredentials(req, host); err != nil {
			s.logger.Warn("credential rewrite rejected", "host", host, "error", err)
			http.Error(w, "credential placeholder cannot be rewritten for this host", http.StatusBadGateway)
			return
		}
		s.forward(w, req, "https", host, net.JoinHostPort(host, port))
	})
	ln := newSingleConnListener(tlsConn)
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 30 * time.Second,
	}
	_ = srv.Serve(ln)
}

func (s *Server) tunnel(w http.ResponseWriter, r *http.Request, target, host, port string) {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	upstream, err := dialer.DialContext(r.Context(), "tcp", target)
	if err != nil {
		s.logger.Warn("proxy tunnel dial failed", "host", host, "port", port, "error", err)
		http.Error(w, "upstream connection failed", http.StatusBadGateway)
		return
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		upstream.Close()
		http.Error(w, "hijacking not supported", http.StatusInternalServerError)
		return
	}
	clientConn, clientRW, err := hijacker.Hijack()
	if err != nil {
		upstream.Close()
		return
	}
	if _, err := clientRW.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		clientConn.Close()
		upstream.Close()
		return
	}
	if err := clientRW.Flush(); err != nil {
		clientConn.Close()
		upstream.Close()
		return
	}
	s.logger.Debug("proxy tunnel established", "host", host, "port", port)
	go func() {
		_, _ = io.Copy(upstream, clientConn)
		_ = upstream.Close()
	}()
	_, _ = io.Copy(clientConn, upstream)
	_ = clientConn.Close()
	_ = upstream.Close()
}

func (s *Server) forward(w http.ResponseWriter, r *http.Request, scheme, host, target string) {
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = scheme
			pr.Out.URL.Host = target
			if pr.Out.Host == "" {
				pr.Out.Host = host
			}
			pr.Out.Header.Del("Proxy-Connection")
			pr.Out.Header.Del("Proxy-Authorization")
		},
		Transport:     s.transport,
		FlushInterval: 100 * time.Millisecond,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			s.logger.Warn("upstream request failed", "host", host, "error", err)
			http.Error(w, "upstream request failed", http.StatusBadGateway)
		},
	}
	rp.ServeHTTP(w, r)
}

func (s *Server) rewriteCredentials(r *http.Request, host string) error {
	headers := make(map[string]struct{})
	for _, cred := range s.credentials {
		if s.bestCredential(host, cred.Header) == nil {
			continue
		}
		canonical := http.CanonicalHeaderKey(cred.Header)
		headers[canonical] = struct{}{}
	}
	for header := range headers {
		values := r.Header.Values(header)
		if len(values) == 0 {
			continue
		}
		cred := s.bestCredential(host, header)
		if cred == nil {
			continue
		}
		rewritten := false
		for _, v := range values {
			if strings.TrimSpace(v) == cred.Placeholder {
				rewritten = true
			}
		}
		if rewritten {
			r.Header.Set(header, cred.Prefix+cred.Secret)
			s.logger.Debug("credential injected", "host", host, "credential", cred.Name, "header", header)
		}
	}
	placeholders := map[string]struct{}{auth.DefaultPlaceholder: {}}
	for _, cred := range s.credentials {
		placeholders[cred.Placeholder] = struct{}{}
	}
	for _, vals := range r.Header {
		for _, v := range vals {
			if _, ok := placeholders[strings.TrimSpace(v)]; ok {
				return errors.New("unresolved credential placeholder")
			}
		}
	}
	return nil
}

func (s *Server) bestCredential(host, header string) *Credential {
	var best *Credential
	bestScore := 0
	bestLen := 0
	for i := range s.credentials {
		cred := &s.credentials[i]
		if !strings.EqualFold(cred.Header, header) {
			continue
		}
		for _, pattern := range cred.Hosts {
			if !auth.MatchDomain(pattern, host) {
				continue
			}
			score := 1
			if !strings.HasPrefix(pattern, "*.") {
				score = 2
			}
			if score > bestScore || (score == bestScore && len(pattern) > bestLen) {
				best = cred
				bestScore = score
				bestLen = len(pattern)
			}
		}
	}
	return best
}

func (s *Server) needsMITM(host string) bool {
	for i := range s.credentials {
		for _, pattern := range s.credentials[i].Hosts {
			if auth.MatchDomain(pattern, host) {
				return true
			}
		}
	}
	return false
}

func (s *Server) portAllowed(port string) bool {
	p, err := strconv.Atoi(port)
	if err != nil {
		return false
	}
	_, ok := s.ports[p]
	return ok
}

func splitAuthority(authority, defaultPort string) (string, string, error) {
	authority = strings.TrimSpace(authority)
	if authority == "" {
		return "", "", errors.New("empty authority")
	}
	if h, p, err := net.SplitHostPort(authority); err == nil {
		host := auth.NormalizeHost(h)
		if host == "" || p == "" {
			return "", "", errors.New("empty host or port")
		}
		if _, err := strconv.Atoi(p); err != nil {
			return "", "", errors.New("non-numeric port")
		}
		return host, p, nil
	}
	host := auth.NormalizeHost(strings.Trim(authority, "[]"))
	if host == "" {
		return "", "", errors.New("empty host")
	}
	return host, defaultPort, nil
}

type singleConnListener struct {
	conn     net.Conn
	mu       sync.Mutex
	accepted bool
	done     chan struct{}
}

func newSingleConnListener(conn net.Conn) *singleConnListener {
	return &singleConnListener{conn: conn, done: make(chan struct{})}
}

func (l *singleConnListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	if !l.accepted {
		l.accepted = true
		conn := &trackedConn{Conn: l.conn, done: l.done}
		l.mu.Unlock()
		return conn, nil
	}
	l.mu.Unlock()
	<-l.done
	return nil, net.ErrClosed
}

func (l *singleConnListener) Close() error { return nil }

func (l *singleConnListener) Addr() net.Addr { return l.conn.LocalAddr() }

type trackedConn struct {
	net.Conn
	once sync.Once
	done chan struct{}
}

func (c *trackedConn) Close() error {
	c.once.Do(func() { close(c.done) })
	return c.Conn.Close()
}
