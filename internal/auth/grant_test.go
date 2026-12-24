package auth

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestManagerStaticAndGrants(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	path := filepath.Join(t.TempDir(), "grants.json")
	m, err := NewManager([]string{"persistent.example.com"}, path)
	if err != nil {
		t.Fatal(err)
	}
	m.now = func() time.Time { return now }

	if !m.Allowed("persistent.example.com") {
		t.Fatal("static domain should be allowed")
	}
	if m.Allowed("other.example.com") {
		t.Fatal("other domain should be denied")
	}

	exp := now.Add(10 * time.Minute)
	if _, err := m.Add(Grant{ID: "g1", Domains: []string{"*.example.org"}, ExpiresAt: &exp}); err != nil {
		t.Fatal(err)
	}
	if !m.Allowed("mcp.example.org") {
		t.Fatal("wildcard grant should allow subdomain")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("state file not written: %v", err)
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("state file mode = %o, want 600", info.Mode().Perm())
	}

	m2, err := NewManager(nil, path)
	if err != nil {
		t.Fatal(err)
	}
	m2.now = func() time.Time { return now.Add(time.Minute) }
	if !m2.Allowed("mcp.example.org") {
		t.Fatal("grant should be restored from state")
	}

	m2.now = func() time.Time { return now.Add(11 * time.Minute) }
	if m2.Allowed("mcp.example.org") {
		t.Fatal("expired grant should be denied")
	}
	if got := len(m2.List()); got != 0 {
		t.Fatalf("expired grants should be pruned, got %d", got)
	}
}

func TestManagerRevokeAndPersistent(t *testing.T) {
	m, err := NewManager(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	g, err := m.Add(Grant{Domains: []string{"api.example.net"}, Persistent: true})
	if err != nil {
		t.Fatal(err)
	}
	if g.ExpiresAt != nil || g.ID == "" {
		t.Fatalf("unexpected grant: %+v", g)
	}
	if !m.Allowed("api.example.net") {
		t.Fatal("persistent grant should allow host")
	}
	if !m.Revoke(g.ID) {
		t.Fatal("revoke should report true")
	}
	if m.Allowed("api.example.net") {
		t.Fatal("revoked grant should not allow host")
	}
}
