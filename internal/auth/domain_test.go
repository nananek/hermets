package auth

import "testing"

func TestMatchDomain(t *testing.T) {
	tests := []struct {
		pattern string
		host    string
		want    bool
	}{
		{"api.example.com", "api.example.com", true},
		{"api.example.com", "API.Example.COM.", true},
		{"api.example.com", "api.example.com:443", true},
		{"api.example.com", "evil-api.example.com", false},
		{"*.example.com", "mcp.example.com", true},
		{"*.example.com", "a.b.example.com", true},
		{"*.example.com", "example.com", false},
		{"*.example.com", "notexample.com", false},
		{"127.0.0.1", "127.0.0.1:8443", true},
		{"", "example.com", false},
	}
	for _, tc := range tests {
		if got := MatchDomain(tc.pattern, tc.host); got != tc.want {
			t.Errorf("MatchDomain(%q, %q) = %v, want %v", tc.pattern, tc.host, got, tc.want)
		}
	}
}

func TestNormalizeDomainPattern(t *testing.T) {
	valid := []string{"example.com", "*.example.com", "127.0.0.1", "::1"}
	for _, d := range valid {
		if _, err := NormalizeDomainPattern(d); err != nil {
			t.Errorf("NormalizeDomainPattern(%q) unexpected error: %v", d, err)
		}
	}
	invalid := []string{"", "*", "*.", "exa*mple.com", "https://example.com", "example.com/path", "example..com", "-bad.example.com"}
	for _, d := range invalid {
		if _, err := NormalizeDomainPattern(d); err == nil {
			t.Errorf("NormalizeDomainPattern(%q) expected error", d)
		}
	}
}

func TestHostOnly(t *testing.T) {
	cases := map[string]string{
		"API.Example.com:443": "api.example.com",
		"[::1]:8443":          "::1",
		"127.0.0.1:80":        "127.0.0.1",
		"example.com":         "example.com",
		"example.com.":        "example.com",
	}
	for in, want := range cases {
		if got := HostOnly(in); got != want {
			t.Errorf("HostOnly(%q) = %q, want %q", in, got, want)
		}
	}
}
