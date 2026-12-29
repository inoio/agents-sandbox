package runtime

import (
	"testing"

	"github.com/google/go-cmp/cmp"
)

// TestWithoutReuseHomeDropsTheReuseVariable pins the child-environment rule: a
// child process a test spawns must not inherit the reuse-home variable, or its
// TestMain re-enters the parent's exclusive reuse lock and blocks forever.
func TestWithoutReuseHomeDropsTheReuseVariable(t *testing.T) {
	env := []string{
		"PATH=/usr/bin",
		reuseRuntimeHomeEnv + "=/tmp/asb-reuse/msb",
		"HOME=/home/dev",
	}

	got := WithoutReuseHome(env)
	want := []string{"PATH=/usr/bin", "HOME=/home/dev"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("WithoutReuseHome() = %v, want %v (-want +got):\n%s", got, want, diff)
	}
}

// TestWithoutReuseHomeKeepsUnrelatedEntries pins that only the exact variable is
// dropped: a different key sharing the prefix, and an entry with no '=', stay.
func TestWithoutReuseHomeKeepsUnrelatedEntries(t *testing.T) {
	env := []string{
		"NO_EQUALS",
		reuseRuntimeHomeEnv + "_OTHER=keep",
		"MSB_HOME=/tmp/asb-reuse/msb",
	}

	got := WithoutReuseHome(env)
	if diff := cmp.Diff(env, got); diff != "" {
		t.Errorf("WithoutReuseHome() = %v, want %v unchanged (-want +got):\n%s", got, env, diff)
	}
}
