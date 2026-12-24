package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/nananek/hermets/internal/auth"
	"github.com/nananek/hermets/internal/config"
	"github.com/nananek/hermets/internal/console"
	"github.com/nananek/hermets/internal/discord"
	"github.com/nananek/hermets/internal/firewall"
	"github.com/nananek/hermets/internal/mcp"
	"github.com/nananek/hermets/internal/proxy"
	"github.com/nananek/hermets/internal/tailnet"
)

var version = "dev"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "run":
		err = cmdRun(os.Args[2:])
	case "gen-ca":
		err = cmdGenCA(os.Args[2:])
	case "print-firewall":
		err = cmdPrintFirewall(os.Args[2:])
	case "check-config":
		err = cmdCheckConfig(os.Args[2:])
	case "ts-status":
		err = cmdTsStatus(os.Args[2:])
	case "version", "--version", "-version":
		fmt.Println(version)
	case "help", "--help", "-h":
		usage()
	default:
		usage()
		err = fmt.Errorf("unknown subcommand %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `hermets-gatekeeper %s

Usage:
  hermets-gatekeeper run --config PATH
  hermets-gatekeeper gen-ca --cert PATH --key PATH
  hermets-gatekeeper print-firewall --config PATH
  hermets-gatekeeper check-config --config PATH
  hermets-gatekeeper ts-status --config PATH
  hermets-gatekeeper version
`, version)
}

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	configPath := fs.String("config", "/etc/hermets-gatekeeper/config.yaml", "path to config file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	logger := newLogger(cfg.Server.LogLevel)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return run(ctx, cfg, logger)
}

func cmdGenCA(args []string) error {
	fs := flag.NewFlagSet("gen-ca", flag.ContinueOnError)
	certPath := fs.String("cert", "", "CA certificate output path")
	keyPath := fs.String("key", "", "CA private key output path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *certPath == "" || *keyPath == "" {
		return errors.New("--cert and --key are required")
	}
	if err := proxy.GenerateCA(*certPath, *keyPath); err != nil {
		return err
	}
	return nil
}

func cmdPrintFirewall(args []string) error {
	fs := flag.NewFlagSet("print-firewall", flag.ContinueOnError)
	configPath := fs.String("config", "/etc/hermets-gatekeeper/config.yaml", "path to config file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	rules, err := firewall.Render(firewallConfig(cfg))
	if err != nil {
		return err
	}
	fmt.Print(rules)
	return nil
}

func cmdCheckConfig(args []string) error {
	fs := flag.NewFlagSet("check-config", flag.ContinueOnError)
	configPath := fs.String("config", "/etc/hermets-gatekeeper/config.yaml", "path to config file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	if err := validateRuntimeFiles(cfg); err != nil {
		return err
	}
	fmt.Println("configuration OK")
	return nil
}

func cmdTsStatus(args []string) error {
	fs := flag.NewFlagSet("ts-status", flag.ContinueOnError)
	configPath := fs.String("config", "/etc/hermets-gatekeeper/config.yaml", "path to config file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	path := tailscaleStatusFile(cfg)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && !cfg.Tailscale.Enabled {
			fmt.Println(`{"enabled":false}`)
			return nil
		}
		return fmt.Errorf("read tailscale status: %w", err)
	}
	if len(data) > 0 && data[len(data)-1] != '\n' {
		data = append(data, '\n')
	}
	_, err = os.Stdout.Write(data)
	return err
}

func tailscaleStatusFile(cfg *config.Config) string {
	if cfg.Tailscale.StatusFile != "" {
		return cfg.Tailscale.StatusFile
	}
	return filepath.Join(cfg.Server.StateDir, "tailscale-status.json")
}

func validateRuntimeFiles(cfg *config.Config) error {
	for _, cred := range cfg.Credentials {
		if _, err := config.ReadSecretFile(cred.SecretFile); err != nil {
			return fmt.Errorf("credential %s: %w", cred.Name, err)
		}
	}
	if cfg.Discord.Enabled {
		if _, err := config.ReadSecretFile(cfg.Discord.TokenFile); err != nil {
			return fmt.Errorf("discord token: %w", err)
		}
	}
	if len(cfg.Credentials) > 0 {
		if _, err := proxy.LoadCA(cfg.Server.CACertFile, cfg.Server.CAKeyFile); err != nil {
			return err
		}
	}
	return nil
}

func newLogger(level string) *slog.Logger {
	var lvl slog.Level
	switch level {
	case "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))
}

type unavailableNotifier struct{ err error }

func (n unavailableNotifier) Publish(context.Context, auth.Request) (auth.MessageRef, error) {
	return auth.MessageRef{}, n.err
}
func (n unavailableNotifier) Resolve(context.Context, auth.MessageRef, auth.Decision) error {
	return nil
}
func (n unavailableNotifier) Close() error { return nil }

func run(ctx context.Context, cfg *config.Config, logger *slog.Logger) error {
	if err := os.MkdirAll(cfg.Server.StateDir, 0o750); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}
	statePath := filepath.Join(cfg.Server.StateDir, "grants.json")
	manager, err := auth.NewManager(cfg.Policy.PersistentAllowDomains, statePath)
	if err != nil {
		return err
	}

	var credentials []proxy.Credential
	var routes []mcp.CredentialRoute
	proxyURL := "http://" + cfg.Server.ProxyListen
	for _, c := range cfg.Credentials {
		secret, err := config.ReadSecretFile(c.SecretFile)
		if err != nil {
			return fmt.Errorf("credential %s: %w", c.Name, err)
		}
		prefix := "Bearer "
		if c.Prefix != nil {
			prefix = *c.Prefix
		}
		credentials = append(credentials, proxy.Credential{
			Name:        c.Name,
			Hosts:       c.Hosts,
			Header:      c.Header,
			Placeholder: c.Placeholder,
			Prefix:      prefix,
			Secret:      secret,
		})
		routes = append(routes, mcp.CredentialRoute{
			Name:        c.Name,
			Hosts:       c.Hosts,
			Header:      c.Header,
			Placeholder: c.Placeholder,
			ProxyURL:    proxyURL,
		})
	}

	var ca *proxy.CA
	if len(cfg.Credentials) > 0 {
		ca, err = proxy.LoadCA(cfg.Server.CACertFile, cfg.Server.CAKeyFile)
		if err != nil {
			return err
		}
	}

	var notifier auth.Notifier
	var bot *discord.Bot
	if cfg.Discord.Enabled {
		token, err := config.ReadSecretFile(cfg.Discord.TokenFile)
		if err != nil {
			return fmt.Errorf("discord token: %w", err)
		}
		bot, err = discord.NewBot(discord.Config{
			Token:          token,
			Endpoint:       cfg.Discord.Endpoint,
			APIVersion:     cfg.Discord.APIVersion,
			ChannelID:      cfg.Discord.ChannelID,
			AllowedUserIDs: cfg.Discord.AllowedUserIDs,
		}, logger)
		if err != nil {
			return err
		}
		notifier = bot
	} else {
		notifier = unavailableNotifier{err: errors.New("discord approvals are disabled")}
	}

	broker, err := auth.NewBroker(auth.BrokerConfig{
		ApproverIDs:     cfg.Discord.AllowedUserIDs,
		RequestTimeout:  cfg.Discord.RequestTimeout.Std(),
		DefaultTTL:      cfg.Discord.DefaultTTL.Std(),
		MaxTTL:          cfg.Discord.MaxTTL.Std(),
		AllowPersistent: cfg.Discord.AllowPersistentApproval,
	}, notifier)
	if err != nil {
		return err
	}
	if bot != nil {
		bot.SetDecider(broker)
	}

	if cfg.Firewall.Enabled {
		rules, err := firewall.Render(firewallConfig(cfg))
		if err != nil {
			return err
		}
		if err := (firewall.NFTApplier{Binary: cfg.Firewall.NFTBinary}).Apply(ctx, rules); err != nil {
			return err
		}
		logger.Info("agent egress firewall applied", "agent_uid", cfg.Firewall.AgentUID)
	}

	var node *tailnet.Node
	consoleHandler := console.New(console.Options{
		Version:  version,
		Node:     cfg.Tailscale.Hostname,
		ProxyURL: proxyURL,
		Routes:   routes,
		Manager:  manager,
		Broker:   broker,
		Logger:   logger,
		TailscaleStatus: func() any {
			if node == nil {
				return map[string]any{"enabled": false}
			}
			return node.PublicStatus()
		},
	})
	node, err = tailnet.Start(ctx, tailnet.Config{
		Enabled:          cfg.Tailscale.Enabled,
		Hostname:         cfg.Tailscale.Hostname,
		StateDir:         cfg.Tailscale.StateDir,
		StatusFile:       tailscaleStatusFile(cfg),
		AuthKeyFile:      cfg.Tailscale.AuthKeyFile,
		ControlURL:       cfg.Tailscale.ControlURL,
		ListenAddr:       cfg.Tailscale.ListenAddr,
		HTTPSListenAddr:  cfg.Tailscale.HTTPSListenAddr,
		HTTPRedirectAddr: cfg.Tailscale.HTTPRedirectAddr,
		ProxyEgress:      cfg.Tailscale.ProxyEgress,
		Console:          consoleHandler,
	}, func() map[string]any {
		return map[string]any{
			"version":          version,
			"active_grants":    len(manager.List()),
			"pending_requests": broker.PendingCount(),
		}
	}, logger)
	if err != nil {
		if bot != nil {
			_ = bot.Close()
		}
		return err
	}
	defer node.Close()

	var egressDial func(context.Context, string, string) (net.Conn, error)
	if cfg.Tailscale.Enabled && cfg.Tailscale.ProxyEgress {
		egressDial = node.DialContext
	}
	proxyServer, err := proxy.NewServer(proxy.Config{
		AllowedPorts: cfg.Policy.AllowedPorts,
		Credentials:  credentials,
		EgressDial:   egressDial,
	}, manager, ca, logger)
	if err != nil {
		if bot != nil {
			_ = bot.Close()
		}
		return err
	}
	mcpServer, err := mcp.New(manager, broker, mcp.Options{
		AllowedUIDs: cfg.Server.AllowedUIDs,
		Routes:      routes,
		ProxyURL:    proxyURL,
		Version:     version,
		Logger:      logger,
		TailscaleStatus: func() any {
			return node.PublicStatus()
		},
	})
	if err != nil {
		if bot != nil {
			_ = bot.Close()
		}
		return err
	}

	proxyLn, err := net.Listen("tcp", cfg.Server.ProxyListen)
	if err != nil {
		if bot != nil {
			_ = bot.Close()
		}
		return fmt.Errorf("listen proxy: %w", err)
	}
	defer proxyLn.Close()
	socketMode, err := cfg.SocketMode()
	if err != nil {
		if bot != nil {
			_ = bot.Close()
		}
		return err
	}
	mcpLn, err := mcp.Listen(cfg.Server.MCPSocket, socketMode, cfg.Server.SocketGroup)
	if err != nil {
		if bot != nil {
			_ = bot.Close()
		}
		return fmt.Errorf("listen MCP socket: %w", err)
	}
	defer func() {
		_ = mcpLn.Close()
		_ = os.Remove(cfg.Server.MCPSocket)
	}()

	if bot != nil {
		if err := bot.Start(ctx); err != nil {
			return fmt.Errorf("start discord bot: %w", err)
		}
		logger.Info("discord approver connected")
	}

	errCh := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		errCh <- proxyServer.Serve(ctx, proxyLn)
	}()
	go func() {
		defer wg.Done()
		errCh <- mcpServer.Serve(ctx, mcpLn)
	}()
	logger.Info("hermets-gatekeeper started", "version", version, "proxy", cfg.Server.ProxyListen, "mcp_socket", cfg.Server.MCPSocket)

	select {
	case <-ctx.Done():
		logger.Info("shutting down")
	case err := <-errCh:
		if err != nil {
			logger.Error("server stopped", "error", err)
			if bot != nil {
				_ = bot.Close()
			}
			return err
		}
	}
	if bot != nil {
		_ = bot.Close()
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		logger.Warn("graceful shutdown timed out")
	}
	return nil
}

func firewallConfig(cfg *config.Config) firewall.Config {
	return firewall.Config{
		AgentUID:       cfg.Firewall.AgentUID,
		TableFamily:    cfg.Firewall.TableFamily,
		TableName:      cfg.Firewall.TableName,
		TailscaleCIDRs: cfg.Firewall.TailscaleCIDRs,
		DNSServers:     cfg.Firewall.DNSServers,
	}
}
