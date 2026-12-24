package tailnet

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestHTTPSRedirectHandler(t *testing.T) {
	tests := []struct {
		name       string
		listen     string
		host       string
		uri        string
		wantTarget string
	}{
		{name: "default https port", listen: ":443", host: "hermets-gatekeeper:80", uri: "/status?x=1", wantTarget: "https://hermets-gatekeeper/status?x=1"},
		{name: "custom https port", listen: ":8443", host: "hermets-gatekeeper.tail.ts.net", uri: "/", wantTarget: "https://hermets-gatekeeper.tail.ts.net:8443/"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://"+tc.host+tc.uri, nil)
			req.Host = tc.host
			rec := httptest.NewRecorder()
			httpsRedirectHandler(tc.listen).ServeHTTP(rec, req)
			if rec.Code != http.StatusMovedPermanently {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusMovedPermanently)
			}
			if got := rec.Header().Get("Location"); got != tc.wantTarget {
				t.Fatalf("Location = %q, want %q", got, tc.wantTarget)
			}
		})
	}
}

func TestDisabledNode(t *testing.T) {
	statusFile := filepath.Join(t.TempDir(), "tailscale-status.json")
	n, err := Start(context.Background(), Config{Enabled: false, StatusFile: statusFile}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n.Server() != nil {
		t.Fatal("disabled node should not create a tsnet server")
	}
	if st := n.Status(); st.Enabled || st.State != "disabled" {
		t.Fatalf("unexpected status: %+v", st)
	}
	if _, err := os.Stat(statusFile); err != nil {
		t.Fatalf("status file was not written: %v", err)
	}
	if _, err := n.DialContext(context.Background(), "tcp", "example.com:443"); err == nil {
		t.Fatal("disabled node DialContext should fail")
	}
	if err := n.Close(); err != nil {
		t.Fatal(err)
	}
}
