package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const minimalConfig = `
server:
  mcp_socket: /run/hermets-gatekeeper/mcp.sock
  mcp_socket_mode: "0660"
  socket_group: hermets
  allowed_uids: [2001]
  proxy_listen: 127.0.0.1:18080
  ca_cert_file: /etc/hermets-gatekeeper/ca.crt
  ca_key_file: /etc/hermets-gatekeeper/ca.key
  state_dir: /var/lib/hermets-gatekeeper
  log_level: info
discord:
  enabled: false
  channel_id: "123"
  allowed_user_ids: ["456"]
  request_timeout: 5m
  default_ttl: 1h
  max_ttl: 24h
policy:
  allowed_ports: [80, 443]
  persistent_allow_domains: ["persistent.example.com"]
credentials:
  - name: persistent-mcp
    hosts: ["mcp.example.com"]
    secret_file: /etc/hermets-gatekeeper/secrets/persistent-mcp.token
firewall:
  enabled: true
  agent_uid: 2001
  table_family: inet
  table_name: hermets
  nft_binary: /usr/sbin/nft
  tailscale_cidrs: ["100.64.0.0/10", "fd7a:115c:a1e0::/48"]
  dns_servers: ["100.100.100.100", "1.1.1.1"]
`

func TestLoadDefaultsAndCredentialDefaults(t *testing.T) {
	cfg, err := Load(writeConfig(t, minimalConfig))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Credentials[0].Header != "Authorization" {
		t.Fatalf("header default = %q", cfg.Credentials[0].Header)
	}
	if cfg.Credentials[0].Placeholder != DefaultPlaceholder {
		t.Fatalf("placeholder default = %q", cfg.Credentials[0].Placeholder)
	}
	if cfg.Credentials[0].Prefix == nil || *cfg.Credentials[0].Prefix != "Bearer " {
		t.Fatalf("prefix default = %v", cfg.Credentials[0].Prefix)
	}
	if cfg.Server.ProxyListen != "127.0.0.1:18080" {
		t.Fatalf("proxy listen = %q", cfg.Server.ProxyListen)
	}
}

func TestLoadAllowsEmptyCredentialPrefix(t *testing.T) {
	body := strings.Replace(minimalConfig,
		"    secret_file: /etc/hermets-gatekeeper/secrets/persistent-mcp.token",
		"    prefix: \"\"\n    secret_file: /etc/hermets-gatekeeper/secrets/persistent-mcp.token", 1)
	cfg, err := Load(writeConfig(t, body))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Credentials[0].Prefix == nil || *cfg.Credentials[0].Prefix != "" {
		t.Fatalf("explicit empty prefix was not preserved: %v", cfg.Credentials[0].Prefix)
	}
}

func TestLoadRejectsUnsafeSettings(t *testing.T) {
	cases := map[string]string{
		"unknown field":        strings.Replace(minimalConfig, "log_level: info", "log_level: info\n  bogus: true", 1),
		"public proxy":         strings.Replace(minimalConfig, "127.0.0.1:18080", "0.0.0.0:18080", 1),
		"world socket":         strings.Replace(minimalConfig, `mcp_socket_mode: "0660"`, `mcp_socket_mode: "0666"`, 1),
		"bad port":             strings.Replace(minimalConfig, "[80, 443]", "[80, 70000]", 1),
		"zero agent":           strings.Replace(minimalConfig, "agent_uid: 2001", "agent_uid: 0", 1),
		"empty approvers":      strings.Replace(minimalConfig, `allowed_user_ids: ["456"]`, `allowed_user_ids: []`, 1),
		"bad discord endpoint": strings.Replace(minimalConfig, "discord:\n", "discord:\n  endpoint: ftp://discord.example.test\n", 1),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(writeConfig(t, body)); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestLoadAllowsSelfHostedDiscordEndpoint(t *testing.T) {
	body := strings.Replace(minimalConfig, "discord:\n", "discord:\n  endpoint: https://discord.example.test/\n  api_version: \"10\"\n", 1)
	cfg, err := Load(writeConfig(t, body))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Discord.Endpoint != "https://discord.example.test/" {
		t.Fatalf("discord endpoint = %q", cfg.Discord.Endpoint)
	}
	if cfg.Discord.APIVersion != "10" {
		t.Fatalf("discord api_version = %q", cfg.Discord.APIVersion)
	}
}

func TestReadSecretFile(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "secret")
	if err := os.WriteFile(good, []byte(" token-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadSecretFile(good)
	if err != nil {
		t.Fatal(err)
	}
	if got != "token-value" {
		t.Fatalf("secret = %q", got)
	}
	bad := filepath.Join(dir, "bad")
	if err := os.WriteFile(bad, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSecretFile(bad); err == nil {
		t.Fatal("world-readable secret should be rejected")
	}
}
