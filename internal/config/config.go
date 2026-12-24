package config

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/nananek/hermets/internal/auth"
)

type Duration time.Duration

func (d *Duration) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode {
		return fmt.Errorf("duration must be a string")
	}
	v, err := time.ParseDuration(node.Value)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", node.Value, err)
	}
	*d = Duration(v)
	return nil
}

func (d Duration) Std() time.Duration { return time.Duration(d) }

type Config struct {
	Server      ServerConfig       `yaml:"server"`
	Tailscale   TailscaleConfig    `yaml:"tailscale"`
	Discord     DiscordConfig      `yaml:"discord"`
	Policy      PolicyConfig       `yaml:"policy"`
	Credentials []CredentialConfig `yaml:"credentials"`
	Firewall    FirewallConfig     `yaml:"firewall"`
}

type ServerConfig struct {
	MCPSocket     string   `yaml:"mcp_socket"`
	MCPSocketMode string   `yaml:"mcp_socket_mode"`
	SocketGroup   string   `yaml:"socket_group"`
	AllowedUIDs   []uint32 `yaml:"allowed_uids"`
	ProxyListen   string   `yaml:"proxy_listen"`
	CACertFile    string   `yaml:"ca_cert_file"`
	CAKeyFile     string   `yaml:"ca_key_file"`
	StateDir      string   `yaml:"state_dir"`
	LogLevel      string   `yaml:"log_level"`
}

type TailscaleConfig struct {
	Enabled          bool   `yaml:"enabled"`
	Hostname         string `yaml:"hostname"`
	StateDir         string `yaml:"state_dir"`
	StatusFile       string `yaml:"status_file"`
	AuthKeyFile      string `yaml:"auth_key_file"`
	ControlURL       string `yaml:"control_url"`
	ListenAddr       string `yaml:"listen_addr"`
	HTTPSListenAddr  string `yaml:"https_listen_addr"`
	HTTPRedirectAddr string `yaml:"http_redirect_addr"`
	ProxyEgress      bool   `yaml:"proxy_egress"`
}

type DiscordConfig struct {
	Enabled                 bool     `yaml:"enabled"`
	Endpoint                string   `yaml:"endpoint"`
	APIVersion              string   `yaml:"api_version"`
	TokenFile               string   `yaml:"token_file"`
	ChannelID               string   `yaml:"channel_id"`
	AllowedUserIDs          []string `yaml:"allowed_user_ids"`
	RequestTimeout          Duration `yaml:"request_timeout"`
	DefaultTTL              Duration `yaml:"default_ttl"`
	MaxTTL                  Duration `yaml:"max_ttl"`
	AllowPersistentApproval bool     `yaml:"allow_persistent_approval"`
}

type PolicyConfig struct {
	AllowedPorts           []int    `yaml:"allowed_ports"`
	PersistentAllowDomains []string `yaml:"persistent_allow_domains"`
}

type CredentialConfig struct {
	Name        string   `yaml:"name"`
	Hosts       []string `yaml:"hosts"`
	Header      string   `yaml:"header"`
	Placeholder string   `yaml:"placeholder"`
	Prefix      *string  `yaml:"prefix"`
	SecretFile  string   `yaml:"secret_file"`
}

type FirewallConfig struct {
	Enabled        bool     `yaml:"enabled"`
	AgentUID       uint32   `yaml:"agent_uid"`
	TableFamily    string   `yaml:"table_family"`
	TableName      string   `yaml:"table_name"`
	NFTBinary      string   `yaml:"nft_binary"`
	TailscaleCIDRs []string `yaml:"tailscale_cidrs"`
	DNSServers     []string `yaml:"dns_servers"`
}

const DefaultPlaceholder = auth.DefaultPlaceholder

func Default() Config {
	return Config{
		Server: ServerConfig{
			MCPSocket:     "/run/hermets-gatekeeper/mcp.sock",
			MCPSocketMode: "0660",
			SocketGroup:   "hermets",
			ProxyListen:   "127.0.0.1:18080",
			CACertFile:    "/etc/hermets-gatekeeper/ca.crt",
			CAKeyFile:     "/etc/hermets-gatekeeper/ca.key",
			StateDir:      "/var/lib/hermets-gatekeeper",
			LogLevel:      "info",
		},
		Tailscale: TailscaleConfig{
			Enabled:    true,
			Hostname:   "hermets-gatekeeper",
			StateDir:   "/var/lib/hermets-gatekeeper/tsnet",
			StatusFile: "/var/lib/hermets-gatekeeper/tailscale-status.json",
			ListenAddr: ":8080",
		},
		Discord: DiscordConfig{
			Enabled:        true,
			APIVersion:     "9",
			RequestTimeout: Duration(5 * time.Minute),
			DefaultTTL:     Duration(time.Hour),
			MaxTTL:         Duration(24 * time.Hour),
		},
		Policy: PolicyConfig{
			AllowedPorts: []int{80, 443},
		},
		Firewall: FirewallConfig{
			Enabled:        true,
			TableFamily:    "inet",
			TableName:      "hermets",
			NFTBinary:      "/usr/sbin/nft",
			TailscaleCIDRs: []string{"100.64.0.0/10", "fd7a:115c:a1e0::/48"},
			DNSServers:     []string{"100.100.100.100", "1.1.1.1"},
		},
	}
}

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	cfg := Default()
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("decode config: %w", err)
	}
	for i := range cfg.Credentials {
		c := &cfg.Credentials[i]
		if c.Header == "" {
			c.Header = "Authorization"
		}
		if c.Placeholder == "" {
			c.Placeholder = DefaultPlaceholder
		}
		if c.Prefix == nil {
			prefix := "Bearer "
			c.Prefix = &prefix
		}
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (c *Config) SocketMode() (os.FileMode, error) {
	v, err := strconv.ParseUint(c.Server.MCPSocketMode, 8, 32)
	if err != nil {
		return 0, fmt.Errorf("invalid mcp_socket_mode %q", c.Server.MCPSocketMode)
	}
	return os.FileMode(v), nil
}

func (c *Config) Validate() error {
	s := c.Server
	if !filepath.IsAbs(s.MCPSocket) {
		return errors.New("server.mcp_socket must be an absolute path")
	}
	mode, err := c.SocketMode()
	if err != nil {
		return err
	}
	if mode.Perm()&0o007 != 0 {
		return errors.New("server.mcp_socket_mode must not grant world permissions")
	}
	if len(s.AllowedUIDs) == 0 {
		return errors.New("server.allowed_uids must not be empty")
	}
	if err := validateLoopbackListen(s.ProxyListen); err != nil {
		return fmt.Errorf("server.proxy_listen: %w", err)
	}
	switch s.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("server.log_level must be debug, info, warn or error")
	}
	if s.StateDir == "" {
		return errors.New("server.state_dir is required")
	}
	if len(c.Credentials) > 0 {
		if s.CACertFile == "" || s.CAKeyFile == "" {
			return errors.New("server.ca_cert_file and server.ca_key_file are required when credentials are configured")
		}
	}
	if err := validateTailscale(c.Tailscale); err != nil {
		return err
	}
	if err := validateDiscord(c.Discord); err != nil {
		return err
	}
	if err := validatePolicy(c.Policy); err != nil {
		return err
	}
	if err := validateCredentials(c.Credentials); err != nil {
		return err
	}
	if err := validateFirewall(c.Firewall); err != nil {
		return err
	}
	return nil
}

var (
	credNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	headerRe   = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
	tableRe    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

func validateLoopbackListen(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if host != "localhost" {
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return errors.New("proxy must listen on a loopback address")
		}
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 1 || p > 65535 {
		return errors.New("invalid proxy port")
	}
	return nil
}

func validateTailscale(t TailscaleConfig) error {
	if !t.Enabled {
		return nil
	}
	if t.Hostname == "" {
		return errors.New("tailscale.hostname is required when enabled")
	}
	if t.StateDir == "" {
		return errors.New("tailscale.state_dir is required when enabled")
	}
	if t.StatusFile != "" && !filepath.IsAbs(t.StatusFile) {
		return errors.New("tailscale.status_file must be an absolute path")
	}
	if t.ListenAddr != "" {
		if _, _, err := net.SplitHostPort(t.ListenAddr); err != nil {
			return fmt.Errorf("tailscale.listen_addr: %w", err)
		}
	}
	if t.HTTPSListenAddr != "" {
		if _, _, err := net.SplitHostPort(t.HTTPSListenAddr); err != nil {
			return fmt.Errorf("tailscale.https_listen_addr: %w", err)
		}
	}
	if t.HTTPRedirectAddr != "" {
		if _, _, err := net.SplitHostPort(t.HTTPRedirectAddr); err != nil {
			return fmt.Errorf("tailscale.http_redirect_addr: %w", err)
		}
	}
	return nil
}

func validateDiscord(d DiscordConfig) error {
	if len(d.AllowedUserIDs) == 0 {
		return errors.New("discord.allowed_user_ids must not be empty")
	}
	seen := make(map[string]struct{}, len(d.AllowedUserIDs))
	for _, id := range d.AllowedUserIDs {
		if strings.TrimSpace(id) == "" {
			return errors.New("discord.allowed_user_ids contains empty value")
		}
		if _, ok := seen[id]; ok {
			return fmt.Errorf("duplicate discord.allowed_user_ids entry %q", id)
		}
		seen[id] = struct{}{}
	}
	if d.RequestTimeout <= 0 || d.DefaultTTL <= 0 || d.MaxTTL <= 0 {
		return errors.New("discord timeouts and TTLs must be positive")
	}
	if d.DefaultTTL > d.MaxTTL {
		return errors.New("discord.default_ttl must not exceed discord.max_ttl")
	}
	if d.Enabled {
		if d.TokenFile == "" {
			return errors.New("discord.token_file is required when discord is enabled")
		}
		if d.ChannelID == "" {
			return errors.New("discord.channel_id is required when discord is enabled")
		}
	}
	if d.Endpoint != "" {
		u, err := url.Parse(d.Endpoint)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("discord.endpoint must be an http(s) base URL without query or fragment")
		}
	}
	if d.APIVersion == "" || !regexp.MustCompile(`^[0-9]+$`).MatchString(d.APIVersion) {
		return errors.New("discord.api_version must be a numeric API version such as 10")
	}
	return nil
}

func validatePolicy(p PolicyConfig) error {
	if len(p.AllowedPorts) == 0 {
		return errors.New("policy.allowed_ports must not be empty")
	}
	seen := make(map[int]struct{}, len(p.AllowedPorts))
	for _, port := range p.AllowedPorts {
		if port < 1 || port > 65535 {
			return fmt.Errorf("policy.allowed_ports contains invalid port %d", port)
		}
		if _, ok := seen[port]; ok {
			return fmt.Errorf("policy.allowed_ports contains duplicate port %d", port)
		}
		seen[port] = struct{}{}
	}
	for _, d := range p.PersistentAllowDomains {
		if _, err := auth.NormalizeDomainPattern(d); err != nil {
			return fmt.Errorf("policy.persistent_allow_domains: %w", err)
		}
	}
	return nil
}

func validateCredentials(creds []CredentialConfig) error {
	names := make(map[string]struct{}, len(creds))
	type route struct{ host, header string }
	routes := make(map[route]struct{})
	for i := range creds {
		c := &creds[i]
		if !credNameRe.MatchString(c.Name) {
			return fmt.Errorf("credentials[%d].name %q is invalid", i, c.Name)
		}
		if _, ok := names[c.Name]; ok {
			return fmt.Errorf("duplicate credential name %q", c.Name)
		}
		names[c.Name] = struct{}{}
		if len(c.Hosts) == 0 {
			return fmt.Errorf("credentials[%d].hosts must not be empty", i)
		}
		if c.Header == "" || !headerRe.MatchString(c.Header) {
			return fmt.Errorf("credentials[%d].header is invalid", i)
		}
		for _, h := range c.Hosts {
			n, err := auth.NormalizeDomainPattern(h)
			if err != nil {
				return fmt.Errorf("credentials[%d].hosts: %w", i, err)
			}
			r := route{host: n, header: strings.ToLower(c.Header)}
			if _, ok := routes[r]; ok {
				return fmt.Errorf("duplicate credential route for %s %s", n, c.Header)
			}
			routes[r] = struct{}{}
		}
		if c.Placeholder == "" || strings.ContainsAny(c.Placeholder, "\r\n") {
			return fmt.Errorf("credentials[%d].placeholder is invalid", i)
		}
		if c.Prefix != nil && strings.ContainsAny(*c.Prefix, "\r\n") {
			return fmt.Errorf("credentials[%d].prefix is invalid", i)
		}
		if !filepath.IsAbs(c.SecretFile) {
			return fmt.Errorf("credentials[%d].secret_file must be an absolute path", i)
		}
	}
	return nil
}

func validateFirewall(f FirewallConfig) error {
	if !f.Enabled {
		return nil
	}
	if f.AgentUID == 0 {
		return errors.New("firewall.agent_uid must be non-zero when firewall is enabled")
	}
	switch f.TableFamily {
	case "inet", "ip", "ip6":
	default:
		return errors.New("firewall.table_family must be inet, ip or ip6")
	}
	if !tableRe.MatchString(f.TableName) {
		return errors.New("firewall.table_name is invalid")
	}
	if f.NFTBinary == "" {
		return errors.New("firewall.nft_binary is required")
	}
	for _, cidr := range f.TailscaleCIDRs {
		if _, _, err := net.ParseCIDR(cidr); err != nil {
			return fmt.Errorf("firewall.tailscale_cidrs: %w", err)
		}
	}
	for _, dns := range f.DNSServers {
		if net.ParseIP(dns) == nil {
			return fmt.Errorf("firewall.dns_servers contains invalid IP %q", dns)
		}
	}
	return nil
}

func ReadSecretFile(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("secret file %s is not a regular file", path)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("secret file %s has overly permissive mode %o", path, info.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	secret := strings.TrimSpace(string(data))
	if secret == "" {
		return "", fmt.Errorf("secret file %s is empty", path)
	}
	return secret, nil
}
