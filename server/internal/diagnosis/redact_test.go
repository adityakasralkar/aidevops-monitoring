package diagnosis

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRedactHidesSecrets(t *testing.T) {
	tests := []struct {
		name, in, secret string
	}{
		{"project key", "bad key aidv_live_AbC123xyz", "aidv_live_AbC123xyz"},
		{"jwt", "token eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NSJ9.c2lnbmF0dXJlXw", "eyJhbGciOiJIUzI1NiJ9"},
		{"bearer", "Authorization: Bearer abcdef123456789", "abcdef123456789"},
		{"uri password", "dial mongodb://app:s3cretPass@db:27017/x failed", "s3cretPass"},
		{"aws key", "using AKIAABCDEFGHIJKLMNOP", "AKIAABCDEFGHIJKLMNOP"},
		{"password pair", `login failed password="hunter22"`, "hunter22"},
		{"api key pair", "api_key=sk-live-999", "sk-live-999"},
		{"pem", "-----BEGIN RSA PRIVATE KEY-----\nMIIabc\n-----END RSA PRIVATE KEY-----", "MIIabc"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Redact(tt.in)
			if strings.Contains(got, tt.secret) {
				t.Errorf("Redact(%q) = %q, still contains the secret", tt.in, got)
			}
			if !strings.Contains(got, hidden) {
				t.Errorf("Redact(%q) = %q, want %s in it", tt.in, got, hidden)
			}
		})
	}
}

func TestRedactKeepsNormalText(t *testing.T) {
	in := "pg: connection pool exhausted after 30s (max 10)"
	if got := Redact(in); got != in {
		t.Errorf("Redact changed normal text: %q", got)
	}
}

func TestRedactAttributes(t *testing.T) {
	got := RedactAttributes(map[string]any{
		"db.password": "x1",
		"http.url":    "https://u:pw123@api.example.com",
		"retries":     3,
	})
	if got["db.password"] != hidden {
		t.Errorf("db.password = %v, want hidden", got["db.password"])
	}
	if s, _ := got["http.url"].(string); strings.Contains(s, "pw123") {
		t.Errorf("http.url = %q, still has the password", s)
	}
	if got["retries"] != 3 {
		t.Errorf("retries = %v, want 3 unchanged", got["retries"])
	}
}

func TestCutIsRuneSafe(t *testing.T) {
	// "é" is 2 bytes; a limit of 3 bytes must not split the second one.
	got := cut("ééééé", 3)
	if got != "é …[cut]" || !utf8.ValidString(got) {
		t.Errorf("cut = %q, want %q", got, "é …[cut]")
	}
	if cut("short", 10) != "short" {
		t.Error("cut changed a short string")
	}
}
