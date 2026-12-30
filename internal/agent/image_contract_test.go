package agent

import "testing"

// expectedBinaryNames pins each profile's provenance binary, so a profile
// cannot silently derive or change its binary.
var expectedBinaryNames = map[string]string{
	"claude-code":  "claude",
	"codex":        "codex",
	"goose":        "goose",
	"grok-build":   "grok",
	"hermes":       "hermes",
	"kimi-code":    "kimi",
	"mistral-vibe": "vibe",
	"oh-my-pi":     "omp",
	"opencode2":    "opencode2",
	"pi":           "pi",
	"qwen-code":    "qwen",
}

// TestRegisteredAgentsHaveBinaryNames guards image provenance: every profile
// names its binary explicitly rather than deriving it from a version probe.
func TestRegisteredAgentsHaveBinaryNames(t *testing.T) {
	for _, name := range Names() {
		t.Run(name, func(t *testing.T) {
			want, ok := expectedBinaryNames[name]
			if !ok {
				t.Fatalf("agent %q is missing from expectedBinaryNames", name)
			}
			a, _ := Lookup(name)
			if got := a.ImageSpec().BinaryName; got != want {
				t.Errorf("agent %q ImageSpec.BinaryName = %q, want %q", name, got, want)
			}
		})
	}
	for name := range expectedBinaryNames {
		if _, ok := Lookup(name); !ok {
			t.Errorf("expectedBinaryNames lists unregistered agent %q", name)
		}
	}
}
