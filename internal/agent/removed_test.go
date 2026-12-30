package agent_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/agent"
)

func TestRemovedOpencodeProfile(t *testing.T) {
	got, ok := agent.RemovedProfileFor("opencode")
	if !ok || got != (agent.RemovedProfile{Replacement: "opencode2", Removed: "0.9.0"}) {
		t.Errorf("RemovedProfileFor(opencode) = %+v, %v; want {opencode2 0.9.0}, true", got, ok)
	}
	if _, ok := agent.RemovedProfileFor("pi"); ok {
		t.Error("RemovedProfileFor(pi) = ok, want false")
	}
}

func TestSelectionErrorNamesRemovedReplacement(t *testing.T) {
	err := agent.SelectionError("opencode")
	if err == nil || !strings.Contains(err.Error(), `agent "opencode" was removed in 0.9.0; use "opencode2" instead`) {
		t.Errorf("SelectionError(opencode) = %v", err)
	}
	err = agent.SelectionError("bogus")
	if err == nil || !strings.Contains(err.Error(), `unknown agent "bogus": must be one of `) ||
		!strings.Contains(err.Error(), strings.Join(agent.AdvertisedNames(), ", ")) {
		t.Errorf("SelectionError(bogus) = %v, want unknown with advertised names", err)
	}
}

func TestLifecycleNames(t *testing.T) {
	names := agent.LifecycleNames()
	if !slices.IsSorted(names) {
		t.Errorf("LifecycleNames() = %v, want sorted", names)
	}
	for _, name := range agent.Names() {
		if !slices.Contains(names, name) {
			t.Errorf("LifecycleNames() missing registered profile %q: %v", name, names)
		}
	}
	if !slices.Contains(names, "opencode") {
		t.Errorf("LifecycleNames() missing removed profile opencode: %v", names)
	}
	for i := 1; i < len(names); i++ {
		if names[i] == names[i-1] {
			t.Errorf("LifecycleNames() has duplicate %q: %v", names[i], names)
		}
	}
}

func TestResolveLifecycleName(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		wantErr  bool
	}{
		{"", agent.DefaultAgentName, false},
		{"pi", "pi", false},
		{"opencode", "opencode", false},
		{"bogus", "", true},
	} {
		got, err := agent.ResolveLifecycleName(tc.in)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("ResolveLifecycleName(%q) = %q, %v; want %q, err=%v", tc.in, got, err, tc.want, tc.wantErr)
		}
	}
	if slices.Contains(agent.AdvertisedNames(), "opencode") {
		t.Error("AdvertisedNames must not include removed opencode")
	}
}
