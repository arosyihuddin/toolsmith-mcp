package oauthresource

import (
	"net/http/httptest"
	"testing"
)

func TestResolveUsesConfiguredPublicURLAndTrustsForwardedHostOnlyFromLoopback(t *testing.T) {
	const publicURL = "https://toolsmith-dev.arosyihuddin.com"
	tests := []struct {
		name       string
		remoteAddr string
		forwarded  string
		want       string
	}{
		{"trusted proxy matching public host", "127.0.0.1:43122", "toolsmith-dev.arosyihuddin.com", publicURL + "/mcp"},
		{"untrusted forwarded host is ignored", "198.51.100.10:43122", "attacker.example", publicURL + "/mcp"},
		{"trusted mismatched host is rejected", "127.0.0.1:43122", "attacker.example", ""},
		{"no forwarded host uses public URL", "127.0.0.1:43122", "", publicURL + "/mcp"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "http://127.0.0.1:48765/mcp", nil)
			r.RemoteAddr = tt.remoteAddr
			if tt.forwarded != "" {
				r.Header.Set("X-Forwarded-Host", tt.forwarded)
			}
			r.Header.Set("X-Forwarded-Proto", "https")
			if got := Resolve(r, publicURL, "/mcp"); got != tt.want {
				t.Fatalf("Resolve()=%q, want %q", got, tt.want)
			}
		})
	}
}

func TestResolveRejectsInvalidPublicURL(t *testing.T) {
	r := httptest.NewRequest("POST", "http://127.0.0.1:48765/mcp", nil)
	for _, value := range []string{"http://toolsmith.example", "https://user@toolsmith.example", "https://toolsmith.example/mcp", "https://toolsmith.example?x=1"} {
		if got := Resolve(r, value, "/mcp"); got != "" {
			t.Errorf("Resolve(%q)=%q, want empty", value, got)
		}
	}
}
