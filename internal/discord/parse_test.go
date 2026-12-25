package discord

import "testing"

func TestParseCustomID(t *testing.T) {
	tests := []struct {
		id        string
		action    string
		requestID string
		ok        bool
	}{
		{"hermets:approve:req-123", "approve", "req-123", true},
		{"hermets:deny:req-123", "deny", "req-123", true},
		{"hermets:persist:req-123", "persist", "req-123", true},
		{"hermets:question:req-123", "question", "req-123", true},
		{"hermets:approve:", "", "", false},
		{"other:approve:req-123", "", "", false},
		{"hermets:approve", "", "", false},
		{"hermets:unknown:req-1", "", "", false},
	}
	for _, tc := range tests {
		action, reqID, ok := parseCustomID(tc.id)
		if action != tc.action || reqID != tc.requestID || ok != tc.ok {
			t.Errorf("parseCustomID(%q) = (%q, %q, %v), want (%q, %q, %v)", tc.id, action, reqID, ok, tc.action, tc.requestID, tc.ok)
		}
	}
}
