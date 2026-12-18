package agent_test

import (
	"slices"
	"testing"

	"github.com/inoio/agents-sandbox/internal/agent"
)

func TestLookupDefaultIsOpenCode2(t *testing.T) {
	a, ok := agent.Lookup("")
	if !ok {
		t.Fatal("Lookup(\"\") returned not-ok")
	}
	if a.Name() != agent.DefaultAgentName {
		t.Errorf("Lookup(\"\") name = %q, want %q", a.Name(), agent.DefaultAgentName)
	}
}

func TestLookupUnknown(t *testing.T) {
	if _, ok := agent.Lookup("bogus"); ok {
		t.Error("Lookup(\"bogus\") = ok, want not-ok")
	}
}

func TestOpencodeV1IsRemoved(t *testing.T) {
	if _, ok := agent.Lookup("opencode"); ok {
		t.Error("Lookup(\"opencode\") = ok, want removed")
	}
	if slices.Contains(agent.Names(), "opencode") || slices.Contains(agent.AdvertisedNames(), "opencode") {
		t.Errorf("Names/AdvertisedNames still list opencode: %v / %v", agent.Names(), agent.AdvertisedNames())
	}
	for _, name := range agent.Names() {
		a, _ := agent.Lookup(name)
		if _, deprecated := a.(agent.Deprecated); deprecated {
			t.Errorf("%s still implements Deprecated; no built-in profile is deprecated now", name)
		}
	}
}

// TestExperimentalAgentSet pins the tested agents: only opencode2, pi,
// claude-code and codex are stable, and every other registered profile,
// including one added later, is experimental.
func TestExperimentalAgentSet(t *testing.T) {
	stable := map[string]bool{
		"opencode2": true, "pi": true, "claude-code": true, "codex": true,
	}
	for name := range stable {
		if _, ok := agent.Lookup(name); !ok {
			t.Errorf("stable agent %q is not registered", name)
		}
	}
	for _, name := range agent.Names() {
		a, _ := agent.Lookup(name)
		if got, want := a.Experimental(), !stable[name]; got != want {
			t.Errorf("agent %q Experimental() = %v, want %v", name, got, want)
		}
	}
}
