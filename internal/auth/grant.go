package auth

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

type Grant struct {
	ID         string     `json:"id"`
	Domains    []string   `json:"domains"`
	Reason     string     `json:"reason,omitempty"`
	SessionID  string     `json:"session_id,omitempty"`
	ApproverID string     `json:"approver_id,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	Persistent bool       `json:"persistent,omitempty"`
}

func (g Grant) Active(now time.Time) bool {
	if g.Persistent || g.ExpiresAt == nil {
		return true
	}
	return now.Before(*g.ExpiresAt)
}

func (g Grant) MatchesHost(host string) bool {
	for _, d := range g.Domains {
		if MatchDomain(d, host) {
			return true
		}
	}
	return false
}

type persistedGrants struct {
	Version int     `json:"version"`
	Grants  []Grant `json:"grants"`
}

type Manager struct {
	mu          sync.RWMutex
	grants      map[string]Grant
	static      []string
	persistPath string
	now         func() time.Time
}

func NewManager(staticDomains []string, persistPath string) (*Manager, error) {
	normalized := make([]string, 0, len(staticDomains))
	for _, d := range staticDomains {
		n, err := NormalizeDomainPattern(d)
		if err != nil {
			return nil, err
		}
		normalized = append(normalized, n)
	}
	m := &Manager{
		grants:      make(map[string]Grant),
		static:      normalized,
		persistPath: persistPath,
		now:         time.Now,
	}
	if err := m.load(); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *Manager) load() error {
	if m.persistPath == "" {
		return nil
	}
	data, err := os.ReadFile(m.persistPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read grant state: %w", err)
	}
	var state persistedGrants
	if err := json.Unmarshal(data, &state); err != nil {
		return fmt.Errorf("decode grant state: %w", err)
	}
	now := m.now()
	for _, g := range state.Grants {
		if g.ID == "" || len(g.Domains) == 0 {
			continue
		}
		if !g.Active(now) {
			continue
		}
		m.grants[g.ID] = g
	}
	return nil
}

func (m *Manager) saveLocked() error {
	if m.persistPath == "" {
		return nil
	}
	list := make([]Grant, 0, len(m.grants))
	now := m.now()
	for _, g := range m.grants {
		if g.Active(now) {
			list = append(list, g)
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].CreatedAt.Before(list[j].CreatedAt) })
	data, err := json.MarshalIndent(persistedGrants{Version: 1, Grants: list}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(m.persistPath), 0o750); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(m.persistPath), ".grants-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, m.persistPath)
}

func (m *Manager) Allowed(host string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	h := HostOnly(host)
	if h == "" {
		return false
	}
	for _, d := range m.static {
		if MatchDomain(d, h) {
			return true
		}
	}
	now := m.now()
	for _, g := range m.grants {
		if g.Active(now) && g.MatchesHost(h) {
			return true
		}
	}
	return false
}

func (m *Manager) Add(g Grant) (Grant, error) {
	if err := ValidateDomains(g.Domains); err != nil {
		return Grant{}, err
	}
	domains := make([]string, 0, len(g.Domains))
	for _, d := range g.Domains {
		n, _ := NormalizeDomainPattern(d)
		domains = append(domains, n)
	}
	g.Domains = domains
	if g.ID == "" {
		id, err := randomID("g-")
		if err != nil {
			return Grant{}, err
		}
		g.ID = id
	}
	if g.CreatedAt.IsZero() {
		g.CreatedAt = m.now()
	}
	if g.Persistent {
		g.ExpiresAt = nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.grants[g.ID] = g
	if err := m.saveLocked(); err != nil {
		delete(m.grants, g.ID)
		return Grant{}, err
	}
	return g, nil
}

func (m *Manager) Revoke(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.grants[id]; !ok {
		return false
	}
	delete(m.grants, id)
	_ = m.saveLocked()
	return true
}

func (m *Manager) List() []Grant {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	changed := false
	list := make([]Grant, 0, len(m.grants))
	for id, g := range m.grants {
		if !g.Active(now) {
			delete(m.grants, id)
			changed = true
			continue
		}
		list = append(list, g)
	}
	if changed {
		_ = m.saveLocked()
	}
	sort.Slice(list, func(i, j int) bool { return list[i].CreatedAt.Before(list[j].CreatedAt) })
	return list
}

func (m *Manager) StaticDomains() []string {
	out := make([]string, len(m.static))
	copy(out, m.static)
	return out
}

func randomID(prefix string) (string, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(b), nil
}
