package auth

import (
	"errors"
	"fmt"
	"net"
	"strings"
)

const (
	MaxDomainPatternLength = 253
	DefaultPlaceholder     = "Bearer HERMETS_REPLACE_THIS"
)

func HostOnly(hostport string) string {
	hostport = strings.TrimSpace(hostport)
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		return NormalizeHost(host)
	}
	if strings.HasPrefix(hostport, "[") && strings.HasSuffix(hostport, "]") {
		hostport = hostport[1 : len(hostport)-1]
	}
	return NormalizeHost(hostport)
}

func NormalizeHost(host string) string {
	host = strings.TrimSpace(host)
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	if ip := net.ParseIP(host); ip != nil {
		return strings.ToLower(ip.String())
	}
	return strings.TrimSuffix(strings.ToLower(host), ".")
}

func NormalizeDomainPattern(pattern string) (string, error) {
	p := strings.TrimSpace(strings.ToLower(pattern))
	p = strings.TrimSuffix(p, ".")
	if p == "" {
		return "", errors.New("empty domain pattern")
	}
	if ip := net.ParseIP(strings.Trim(p, "[]")); ip != nil {
		return strings.ToLower(ip.String()), nil
	}
	if strings.ContainsAny(p, "/:\\?#@ \t\r\n") {
		return "", fmt.Errorf("invalid domain pattern %q", pattern)
	}
	if p == "*" {
		return "", errors.New("wildcard-only domain pattern is not allowed")
	}
	if strings.HasPrefix(p, "*.") {
		base := p[2:]
		if err := validateHostname(base, true); err != nil {
			return "", fmt.Errorf("invalid wildcard domain %q: %w", pattern, err)
		}
		if len(p) > MaxDomainPatternLength {
			return "", fmt.Errorf("domain pattern too long: %q", pattern)
		}
		return p, nil
	}
	if strings.Contains(p, "*") {
		return "", fmt.Errorf("invalid wildcard domain pattern %q", pattern)
	}
	if err := validateHostname(p, false); err != nil {
		return "", fmt.Errorf("invalid domain %q: %w", pattern, err)
	}
	if len(p) > MaxDomainPatternLength {
		return "", fmt.Errorf("domain pattern too long: %q", pattern)
	}
	return p, nil
}

func validateHostname(h string, rejectIP bool) error {
	if h == "" {
		return errors.New("empty host")
	}
	if ip := net.ParseIP(h); ip != nil {
		if rejectIP {
			return errors.New("IP address cannot be used with wildcard")
		}
		return nil
	}
	if len(h) > 253 {
		return errors.New("hostname too long")
	}
	if strings.HasPrefix(h, ".") || strings.HasSuffix(h, ".") || strings.Contains(h, "..") {
		return errors.New("empty label")
	}
	for _, label := range strings.Split(h, ".") {
		if len(label) == 0 || len(label) > 63 {
			return errors.New("label length out of range")
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return errors.New("label starts or ends with hyphen")
		}
		for _, r := range label {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
				continue
			}
			return fmt.Errorf("invalid character %q", r)
		}
	}
	return nil
}

func MatchDomain(pattern, host string) bool {
	p := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(pattern)), ".")
	h := HostOnly(host)
	if p == "" || h == "" {
		return false
	}
	if strings.HasPrefix(p, "*.") {
		base := p[2:]
		return strings.HasSuffix(h, "."+base)
	}
	return h == strings.TrimSuffix(p, ".")
}

func ValidateDomains(domains []string) error {
	if len(domains) == 0 {
		return errors.New("at least one domain is required")
	}
	if len(domains) > 20 {
		return errors.New("too many domains (max 20)")
	}
	seen := make(map[string]struct{}, len(domains))
	for _, d := range domains {
		n, err := NormalizeDomainPattern(d)
		if err != nil {
			return err
		}
		if _, ok := seen[n]; ok {
			return fmt.Errorf("duplicate domain %q", d)
		}
		seen[n] = struct{}{}
	}
	return nil
}
