package firewall

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

const capNetAdmin = 12

type Config struct {
	AgentUID       uint32
	TableFamily    string
	TableName      string
	TailscaleCIDRs []string
	DNSServers     []string
}

type Applier interface {
	Apply(ctx context.Context, rules string) error
}

type NFTApplier struct {
	Binary string
}

func (a NFTApplier) Apply(ctx context.Context, rules string) error {
	if a.Binary == "" {
		return fmt.Errorf("nft binary is not configured")
	}
	cmd := exec.CommandContext(ctx, a.Binary, "-f", "-")
	cmd.Stdin = strings.NewReader(rules)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if os.Geteuid() != 0 {
		cmd.SysProcAttr = &syscall.SysProcAttr{AmbientCaps: []uintptr{capNetAdmin}}
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("apply nftables rules: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

var identRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func Render(cfg Config) (string, error) {
	if cfg.AgentUID == 0 {
		return "", fmt.Errorf("agent UID must be non-zero")
	}
	switch cfg.TableFamily {
	case "inet", "ip", "ip6":
	default:
		return "", fmt.Errorf("unsupported table family %q", cfg.TableFamily)
	}
	if !identRe.MatchString(cfg.TableName) {
		return "", fmt.Errorf("invalid table name %q", cfg.TableName)
	}
	var v4, v6 []string
	appendCIDR := func(raw string) error {
		_, network, err := net.ParseCIDR(raw)
		if err != nil {
			return err
		}
		if network.IP.To4() != nil {
			v4 = append(v4, network.String())
		} else {
			v6 = append(v6, network.String())
		}
		return nil
	}
	if err := appendCIDR("127.0.0.0/8"); err != nil {
		return "", err
	}
	if err := appendCIDR("::1/128"); err != nil {
		return "", err
	}
	for _, cidr := range cfg.TailscaleCIDRs {
		if err := appendCIDR(cidr); err != nil {
			return "", fmt.Errorf("invalid tailscale CIDR %q: %w", cidr, err)
		}
	}
	v4 = dedupe(v4)
	v6 = dedupe(v6)

	var b strings.Builder
	fmt.Fprintf(&b, "# Managed by hermets-gatekeeper. Do not edit manually.\n")
	fmt.Fprintf(&b, "add table %s %s\n", cfg.TableFamily, cfg.TableName)
	fmt.Fprintf(&b, "delete table %s %s\n", cfg.TableFamily, cfg.TableName)
	fmt.Fprintf(&b, "table %s %s {\n", cfg.TableFamily, cfg.TableName)
	b.WriteString("  chain output {\n")
	b.WriteString("    type filter hook output priority filter; policy accept;\n")
	uid := strconv.FormatUint(uint64(cfg.AgentUID), 10)
	emitV4 := cfg.TableFamily != "ip6"
	emitV6 := cfg.TableFamily != "ip"
	if emitV4 && len(v4) > 0 {
		fmt.Fprintf(&b, "    meta skuid %s ip daddr { %s } accept\n", uid, strings.Join(v4, ", "))
	}
	if emitV6 && len(v6) > 0 {
		fmt.Fprintf(&b, "    meta skuid %s ip6 daddr { %s } accept\n", uid, strings.Join(v6, ", "))
	}
	seenDNS := make(map[string]struct{})
	for _, raw := range cfg.DNSServers {
		ip := net.ParseIP(raw)
		if ip == nil {
			return "", fmt.Errorf("invalid DNS server IP %q", raw)
		}
		canonical := ip.String()
		if _, ok := seenDNS[canonical]; ok {
			continue
		}
		seenDNS[canonical] = struct{}{}
		family := "ip"
		if ip.To4() == nil {
			family = "ip6"
		}
		if (family == "ip" && !emitV4) || (family == "ip6" && !emitV6) {
			continue
		}
		fmt.Fprintf(&b, "    meta skuid %s %s daddr %s udp dport 53 accept\n", uid, family, canonical)
		fmt.Fprintf(&b, "    meta skuid %s %s daddr %s tcp dport 53 accept\n", uid, family, canonical)
	}
	fmt.Fprintf(&b, "    meta skuid %s counter drop\n", uid)
	b.WriteString("  }\n")
	b.WriteString("}\n")
	return b.String(), nil
}

func dedupe(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, v := range in {
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}
