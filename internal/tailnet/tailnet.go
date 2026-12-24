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
	"strings"
	"sync"
	"time"

	"tailscale.com/tsnet"
)

type Config struct {
	Enabled     bool
	Hostname    string
	StateDir    string
	AuthKeyFile string
	ControlURL  string
	ListenAddr  string
	ProxyEgress bool
}

type Node struct {
	srv     *tsnet.Server
	httpSrv *http.Server
	ln      net.Listener
	once    sync.Once
}

func Start(ctx context.Context, cfg Config, status func() map[string]any, logger *slog.Logger) (*Node, error) {
	if !cfg.Enabled {
		return &Node{}, nil
	}
	if logger == nil {
		logger = slog.Default()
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
	srv := &tsnet.Server{
		Hostname:   cfg.Hostname,
		AuthKey:    authKey,
		Dir:        cfg.StateDir,
		ControlURL: cfg.ControlURL,
		Logf: func(format string, args ...any) {
			logger.Debug("tsnet", "message", fmt.Sprintf(format, args...))
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}` + "\n"))
	})
	mux.HandleFunc("/status", func(w http.ResponseWriter, _ *http.Request) {
		payload := map[string]any{
			"node": cfg.Hostname,
			"ok":   true,
		}
		if status != nil {
			for k, v := range status() {
				payload[k] = v
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(payload)
	})
	ln, err := srv.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		_ = srv.Close()
		return nil, fmt.Errorf("start tsnet listener: %w", err)
	}
	httpSrv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	node := &Node{srv: srv, httpSrv: httpSrv, ln: ln}
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Warn("tsnet status server stopped", "error", err)
		}
	}()
	go func() {
		<-ctx.Done()
		_ = node.Close()
	}()
	return node, nil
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
