package main

import (
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/testutil/mocks"
)

func TestMain(m *testing.M) {
	mocks.InitFailFastMocks(m)
}

func TestValidateSource(t *testing.T) {
	accepted := map[string]string{
		"default https feed": "https://models.dev/api.json",
		"plain https":        "https://example.test/api.json",
		"loopback localhost": "http://localhost:8765/api.json",
		"loopback IPv4":      "http://127.0.0.1:8765/api.json",
		"loopback IPv6":      "http://[::1]:8765/api.json",
	}
	for name, raw := range accepted {
		t.Run(name, func(t *testing.T) {
			if err := validateSource(raw); err != nil {
				t.Errorf("validateSource(%q) error = %v, want nil", raw, err)
			}
		})
	}

	refused := map[string]string{
		"remote plaintext": "http://mirror.example.test/api.json",
		"public IPv4":      "http://203.0.113.5/api.json",
		"non-HTTP scheme":  "file:///tmp/api.json",
		"missing scheme":   "models.dev/api.json",
		"unparseable":      "https://models dev/api.json",
		"control byte":     "https://models.dev/api.json\n",
	}
	for name, raw := range refused {
		t.Run(name, func(t *testing.T) {
			err := validateSource(raw)
			if err == nil {
				t.Fatalf("validateSource(%q) error = nil, want a refusal", raw)
			}
			if !strings.Contains(err.Error(), "-source") {
				t.Errorf("validateSource(%q) error = %q, want it to name the flag", raw, err)
			}
			if strings.Contains(err.Error(), "mirror.example.test") || strings.Contains(err.Error(), "203.0.113.5") {
				t.Errorf("validateSource(%q) error = %q, want it to omit the URL's host", raw, err)
			}
		})
	}
}
