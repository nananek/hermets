package tailnet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tsnet"
)

type Config struct {
	Enabled     bool
	Hostname    string
	StateDir    string
	AuthKeyFile string
	StatusFile  string
	ControlURL  string
	ListenAddr  string
	ProxyEgress bool
	Console     http.Handler
}

type Status struct {
	Enabled      bool      `json:"enabled"`
	Hostname     string    `json:"hostname,omitempty"`
	State        string    `json:"state,omitempty"`
	TailscaleIPs []string  `json:"tailscale_ips,omitempty"`
	AuthURL      string    `json:"auth_url,omitempty"`
	Error        string    `json:"error,omitempty"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type Node struct {
	srv     *tsnet.Server
	httpSrv *http.Server
	ln      net.Listener
	once    sync.Once

	cfg    Config
	logger *slog.Logger

	statusMu sync.RWMutex
	status   Status
}

func Start(ctx context.Context, cfg Config, status func() map[string]any, logger *slog.Logger) (*Node, error) {
	if logger == nil {
		logger = slog.Default()
	}
	node := &Node{cfg: cfg, logger: logger}
	if !cfg.Enabled {
		node.setStatus(Status{Enabled: false, Hostname: cfg.Hostname, State: "disabled"}, true)
		return node, nil
	}
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return nil, fmt.Errorf("create tsnet state dir: %w", err)
	}
	authKey := ""
	if cfg.AuthKeyFile != "" {
		info, statErr := os.Lstat(cfg.AuthKeyFile)
		if statErr == nil {
			if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
				return nil, fmt.Errorf("tsnet auth key %s must be a regular file with mode 0600", cfg.AuthKeyFile)
			}
			data, err := os.ReadFile(cfg.AuthKeyFile)
			if err != nil {
				return nil, fmt.Errorf("read tsnet auth key: %w", err)
			}
			authKey = strings.TrimSpace(string(data))
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return nil, fmt.Errorf("stat tsnet auth key: %w", statErr)
		}
	}
	if authKey == "" {
		logger.Info("tsnet auth key is not configured; interactive URL login will be used", "hostname", cfg.Hostname)
	}
	srv := &tsnet.Server{
		Hostname:   cfg.Hostname,
		AuthKey:    authKey,
		Dir:        cfg.StateDir,
		ControlURL: cfg.ControlURL,
		UserLogf: func(format string, args ...any) {
			logger.Info("tsnet", "message", fmt.Sprintf(format, args...))
		},
		Logf: func(format string, args ...any) {
			logger.Debug("tsnet", "message", fmt.Sprintf(format, args...))
		},
	}
	node.srv = srv
	node.setStatus(Status{
		Enabled:  true,
		Hostname: cfg.Hostname,
		State:    "Starting",
	}, true)

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}` + "\n"))
	})
	mux.HandleFunc("/status", func(w http.ResponseWriter, _ *http.Request) {
		payload := map[string]any{
			"node":      cfg.Hostname,
			"ok":        true,
			"tailscale": node.PublicStatus(),
		}
		if status != nil {
			for k, v := range status() {
				payload[k] = v
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(payload)
	})
	if cfg.Console != nil {
		mux.Handle("/", cfg.Console)
	}
	ln, err := srv.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		_ = srv.Close()
		node.setError(fmt.Errorf("start tsnet listener: %w", err))
		return nil, fmt.Errorf("start tsnet listener: %w", err)
	}
	httpSrv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	node.httpSrv = httpSrv
	node.ln = ln
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Warn("tsnet status server stopped", "error", err)
		}
	}()
	go node.watchIPNBus(ctx)
	go func() {
		<-ctx.Done()
		_ = node.Close()
	}()
	return node, nil
}

func (n *Node) watchIPNBus(ctx context.Context) {
	lc, err := n.srv.LocalClient()
	if err != nil {
		n.setError(fmt.Errorf("tsnet local client: %w", err))
		return
	}
	watcher, err := lc.WatchIPNBus(ctx, ipn.NotifyInitialState)
	if err != nil {
		n.setError(fmt.Errorf("tsnet watch status: %w", err))
		return
	}
	defer watcher.Close()
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-ctx.Done():
			_ = watcher.Close()
		case <-stop:
		}
	}()
	for {
		notify, err := watcher.Next()
		if err != nil {
			if ctx.Err() == nil {
				n.logger.Warn("tsnet status watch stopped", "error", err)
				n.setError(err)
			}
			return
		}
		n.handleNotify(ctx, lc, notify)
	}
}

func (n *Node) handleNotify(ctx context.Context, lc *local.Client, notify ipn.Notify) {
	n.statusMu.RLock()
	st := n.status
	n.statusMu.RUnlock()

	changed := false
	if notify.ErrMessage != nil {
		st.Error = *notify.ErrMessage
		changed = true
	}
	if notify.State != nil {
		st.State = notify.State.String()
		st.Error = ""
		changed = true
	}
	if notify.BrowseToURL != nil {
		st.AuthURL = *notify.BrowseToURL
		n.logger.Info("tailscale login required", "hostname", n.cfg.Hostname, "url", st.AuthURL)
		changed = true
	}
	if notify.LoginFinished != nil {
		n.logger.Info("tailscale login finished", "hostname", n.cfg.Hostname)
	}
	if notify.State != nil && *notify.State == ipn.Running {
		if tail, err := lc.Status(ctx); err == nil {
			applyTailscaleStatus(&st, tail)
			st.Error = ""
			n.logger.Info("tailscale node running", "hostname", n.cfg.Hostname, "ips", st.TailscaleIPs)
			changed = true
		} else {
			st.Error = err.Error()
			changed = true
		}
	}
	if notify.LoginFinished != nil || notify.SelfChange != nil {
		if tail, err := lc.Status(ctx); err == nil {
			applyTailscaleStatus(&st, tail)
			changed = true
		}
	}
	if changed {
		n.setStatus(st, true)
	}
}

func applyTailscaleStatus(st *Status, tail *ipnstate.Status) {
	if tail == nil {
		return
	}
	if tail.BackendState != "" {
		st.State = tail.BackendState
	}
	st.AuthURL = tail.AuthURL
	ips := make([]string, 0, len(tail.TailscaleIPs))
	for _, ip := range tail.TailscaleIPs {
		ips = append(ips, ip.String())
	}
	st.TailscaleIPs = ips
}

func (n *Node) setError(err error) {
	if err == nil {
		return
	}
	n.statusMu.RLock()
	st := n.status
	n.statusMu.RUnlock()
	st.Error = err.Error()
	n.setStatus(st, true)
}

func (n *Node) setStatus(st Status, write bool) {
	st.UpdatedAt = time.Now().UTC()
	n.statusMu.Lock()
	n.status = st
	n.statusMu.Unlock()
	if write {
		n.writeStatusFile(st)
	}
}

func (n *Node) writeStatusFile(st Status) {
	if n.cfg.StatusFile == "" {
		return
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		n.logger.Warn("encode tailscale status", "error", err)
		return
	}
	data = append(data, '\n')
	dir := filepath.Dir(n.cfg.StatusFile)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		n.logger.Warn("create tailscale status dir", "error", err)
		return
	}
	tmp, err := os.CreateTemp(dir, ".tailscale-status-*.tmp")
	if err != nil {
		n.logger.Warn("write tailscale status", "error", err)
		return
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		n.logger.Warn("write tailscale status", "error", err)
		return
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		n.logger.Warn("write tailscale status", "error", err)
		return
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		n.logger.Warn("write tailscale status", "error", err)
		return
	}
	if err := tmp.Close(); err != nil {
		n.logger.Warn("write tailscale status", "error", err)
		return
	}
	if err := os.Rename(tmpName, n.cfg.StatusFile); err != nil {
		n.logger.Warn("replace tailscale status", "error", err)
	}
}

func (n *Node) Status() Status {
	if n == nil {
		return Status{Enabled: false}
	}
	n.statusMu.RLock()
	defer n.statusMu.RUnlock()
	st := n.status
	if len(n.status.TailscaleIPs) > 0 {
		st.TailscaleIPs = append([]string(nil), n.status.TailscaleIPs...)
	}
	return st
}

func (n *Node) PublicStatus() Status {
	st := n.Status()
	st.AuthURL = ""
	return st
}

func (n *Node) Server() *tsnet.Server {
	if n == nil {
		return nil
	}
	return n.srv
}

func (n *Node) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if n == nil || n.srv == nil {
		return nil, errors.New("tsnet is not enabled")
	}
	return n.srv.Dial(ctx, network, addr)
}

func (n *Node) Close() error {
	if n == nil || n.srv == nil {
		return nil
	}
	var err error
	n.once.Do(func() {
		if n.httpSrv != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = n.httpSrv.Shutdown(ctx)
			cancel()
		}
		if n.ln != nil {
			_ = n.ln.Close()
		}
		err = n.srv.Close()
	})
	return err
}
