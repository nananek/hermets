package tailnet

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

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
