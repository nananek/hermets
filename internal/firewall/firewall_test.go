package firewall

import (
	"strings"
	"testing"
)

func TestRenderRules(t *testing.T) {
	rules, err := Render(Config{
		AgentUID:       2001,
		TableFamily:    "inet",
		TableName:      "hermets",
		TailscaleCIDRs: []string{"100.64.0.0/10", "fd7a:115c:a1e0::/48"},
		DNSServers:     []string{"100.100.100.100", "1.1.1.1", "2606:4700:4700::1111"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"add table inet hermets",
		"delete table inet hermets",
		"meta skuid 2001 ip daddr { 127.0.0.0/8, 100.64.0.0/10 } accept",
		"meta skuid 2001 ip6 daddr { ::1/128, fd7a:115c:a1e0::/48 } accept",
		"meta skuid 2001 ip daddr 1.1.1.1 udp dport 53 accept",
		"meta skuid 2001 ip6 daddr 2606:4700:4700::1111 tcp dport 53 accept",
		"meta skuid 2001 counter drop",
	} {
		if !strings.Contains(rules, want) {
			t.Errorf("rules missing %q:\n%s", want, rules)
		}
	}
}

func TestRenderRejectsInvalidConfig(t *testing.T) {
	bad := []Config{
		{AgentUID: 0, TableFamily: "inet", TableName: "hermets"},
		{AgentUID: 1, TableFamily: "bad", TableName: "hermets"},
		{AgentUID: 1, TableFamily: "inet", TableName: "bad name"},
		{AgentUID: 1, TableFamily: "inet", TableName: "hermets", TailscaleCIDRs: []string{"not-a-cidr"}},
		{AgentUID: 1, TableFamily: "inet", TableName: "hermets", DNSServers: []string{"not-an-ip"}},
	}
	for _, cfg := range bad {
		if _, err := Render(cfg); err == nil {
			t.Errorf("Render(%+v) expected error", cfg)
		}
	}
}
