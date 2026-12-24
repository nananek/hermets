package proxy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nananek/hermets/internal/auth"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func startTestProxy(t *testing.T, manager *auth.Manager, ca *CA, cfg Config) (string, func()) {
	t.Helper()
	srv, err := NewServer(cfg, manager, ca, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(ctx, ln)
	}()
	return ln.Addr().String(), func() {
		cancel()
		_ = ln.Close()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
}

func TestCAMITMInjectsBearerAndHidesSecretFromClient(t *testing.T) {
	caDir := t.TempDir()
	certPath := filepath.Join(caDir, "ca.crt")
	keyPath := filepath.Join(caDir, "ca.key")
	if err := GenerateCA(certPath, keyPath); err != nil {
		t.Fatal(err)
	}
	if err := GenerateCA(certPath, keyPath); err != nil {
		t.Fatalf("GenerateCA should be idempotent: %v", err)
	}
	ca, err := LoadCA(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}

	var gotAuth atomic.Value
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "upstream-ok")
	}))
	upstream.StartTLS()
	defer upstream.Close()
	upstreamPort := upstream.Listener.Addr().(*net.TCPAddr).Port

	upstreamPool := x509.NewCertPool()
	upstreamPool.AddCert(upstream.Certificate())
	transport := &http.Transport{
		Proxy:             nil,
		ForceAttemptHTTP2: false,
		TLSNextProto:      map[string]func(string, *tls.Conn) http.RoundTripper{},
		TLSClientConfig:   &tls.Config{RootCAs: upstreamPool},
	}

	manager, err := auth.NewManager([]string{"127.0.0.1"}, "")
	if err != nil {
		t.Fatal(err)
	}
	proxyAddr, stop := startTestProxy(t, manager, ca, Config{
		AllowedPorts:      []int{upstreamPort},
		UpstreamTransport: transport,
		Credentials: []Credential{{
			Name:        "persistent-mcp",
			Hosts:       []string{"127.0.0.1"},
			Header:      "Authorization",
			Placeholder: "Bearer HERMETS_REPLACE_THIS",
			Prefix:      "Bearer ",
			Secret:      "real-secret-token",
		}},
	})
	defer stop()

	clientPool := x509.NewCertPool()
	clientPool.AppendCertsFromPEM(ca.CertPEM())
	proxyURL, _ := url.Parse("http://" + proxyAddr)
	client := &http.Client{Transport: &http.Transport{
		Proxy:             http.ProxyURL(proxyURL),
		ForceAttemptHTTP2: false,
		TLSNextProto:      map[string]func(string, *tls.Conn) http.RoundTripper{},
		TLSClientConfig:   &tls.Config{RootCAs: clientPool},
	}}
	req, err := http.NewRequest(http.MethodGet, upstream.URL+"/mcp", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer HERMETS_REPLACE_THIS")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != "upstream-ok" {
		t.Fatalf("status=%d body=%q", resp.StatusCode, body)
	}
	if got := gotAuth.Load(); got != "Bearer real-secret-token" {
		t.Fatalf("upstream Authorization = %v", got)
	}
}

func TestProxyTunnelsAllowedHostWithoutMITM(t *testing.T) {
	var gotAuth atomic.Value
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth.Store(r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, "tunnel-ok")
	}))
	upstream.StartTLS()
	defer upstream.Close()
	upstreamPort := upstream.Listener.Addr().(*net.TCPAddr).Port

	manager, err := auth.NewManager([]string{"127.0.0.1"}, "")
	if err != nil {
		t.Fatal(err)
	}
	proxyAddr, stop := startTestProxy(t, manager, nil, Config{AllowedPorts: []int{upstreamPort}})
	defer stop()

	pool := x509.NewCertPool()
	pool.AddCert(upstream.Certificate())
	proxyURL, _ := url.Parse("http://" + proxyAddr)
	client := &http.Client{Transport: &http.Transport{
		Proxy:             http.ProxyURL(proxyURL),
		ForceAttemptHTTP2: false,
		TLSNextProto:      map[string]func(string, *tls.Conn) http.RoundTripper{},
		TLSClientConfig:   &tls.Config{RootCAs: pool},
	}}
	req, _ := http.NewRequest(http.MethodGet, upstream.URL+"/", nil)
	req.Header.Set("Authorization", "Bearer client-chosen")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "tunnel-ok" {
		t.Fatalf("body = %q", body)
	}
	if got := gotAuth.Load(); got != "Bearer client-chosen" {
		t.Fatalf("upstream Authorization = %v", got)
	}
}

func TestProxyDeniesUnapprovedHostAndPort(t *testing.T) {
	manager, err := auth.NewManager([]string{"allowed.example.com"}, "")
	if err != nil {
		t.Fatal(err)
	}
	proxyAddr, stop := startTestProxy(t, manager, nil, Config{AllowedPorts: []int{80}})
	defer stop()

	proxyURL, _ := url.Parse("http://" + proxyAddr)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}

	for _, rawURL := range []string{
		"http://denied.example.com/",
		"http://allowed.example.com:8080/",
	} {
		resp, err := client.Get(rawURL)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s status = %d, want 403", rawURL, resp.StatusCode)
		}
	}
}

func TestProxyPlainHTTPInjectionAndUnresolvedPlaceholder(t *testing.T) {
	var gotAuth atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth.Store(r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, "plain-ok")
	}))
	defer upstream.Close()
	upstreamPort := upstream.Listener.Addr().(*net.TCPAddr).Port

	manager, err := auth.NewManager([]string{"127.0.0.1"}, "")
	if err != nil {
		t.Fatal(err)
	}
	proxyAddr, stop := startTestProxy(t, manager, nil, Config{
		AllowedPorts: []int{upstreamPort},
		Credentials: []Credential{{
			Name:        "plain",
			Hosts:       []string{"127.0.0.1"},
			Header:      "Authorization",
			Placeholder: "Bearer HERMETS_REPLACE_THIS",
			Prefix:      "Bearer ",
			Secret:      "plain-secret",
		}},
	})
	defer stop()

	proxyURL, _ := url.Parse("http://" + proxyAddr)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
	req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/", upstreamPort), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer HERMETS_REPLACE_THIS")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "plain-ok" {
		t.Fatalf("body = %q", body)
	}
	if got := gotAuth.Load(); got != "Bearer plain-secret" {
		t.Fatalf("upstream Authorization = %v", got)
	}

	// A placeholder sent to a host without a credential route must not pass through.
	manager2, err := auth.NewManager([]string{"127.0.0.1"}, "")
	if err != nil {
		t.Fatal(err)
	}
	proxyAddr2, stop2 := startTestProxy(t, manager2, nil, Config{AllowedPorts: []int{upstreamPort}})
	defer stop2()
	proxyURL2, _ := url.Parse("http://" + proxyAddr2)
	client2 := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL2)}}
	req2, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/", upstreamPort), nil)
	req2.Header.Set("Authorization", "Bearer HERMETS_REPLACE_THIS")
	resp2, err := client2.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", resp2.StatusCode)
	}
	if strings.Contains(resp2.Header.Get("X-Secret"), "plain-secret") {
		t.Fatal("secret leaked in response")
	}
}
