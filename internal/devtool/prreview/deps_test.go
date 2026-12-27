package prreview

import (
	"testing"
)

func TestDefaultDepsAndWithDefaults(t *testing.T) {
	t.Setenv("DEVTOOL_REPO_ROOT", "/trusted/checkout")
	defaults := DefaultDeps()
	if defaults.GH == nil || defaults.Git == nil || defaults.Clock == nil ||
		defaults.Sleeper == nil || defaults.RepoRoot != "/trusted/checkout" {
		t.Fatalf("DefaultDeps = %+v", defaults)
	}
	zero := (Deps{}).withDefaults()
	if zero.GH == nil || zero.Git == nil || zero.Clock == nil || zero.Sleeper == nil {
		t.Fatalf("withDefaults(Deps{}) = %+v", zero)
	}
	if zero.RepoRoot != "/trusted/checkout" {
		t.Fatalf("withDefaults(Deps{}) RepoRoot = %q, want the environment value", zero.RepoRoot)
	}
	explicitRoot := (Deps{RepoRoot: "/explicit/checkout"}).withDefaults()
	if explicitRoot.RepoRoot != "/explicit/checkout" {
		t.Fatalf("withDefaults explicit RepoRoot = %q, want it preserved", explicitRoot.RepoRoot)
	}
	partialGH := (Deps{GH: defaults.GH, Git: defaults.Git}).withDefaults()
	if partialGH.Clock == nil || partialGH.Sleeper == nil {
		t.Fatalf("withDefaults(partial GH/Git) = %+v", partialGH)
	}
	partialClock := (Deps{Clock: defaults.Clock, Sleeper: defaults.Sleeper}).withDefaults()
	if partialClock.GH == nil || partialClock.Git == nil {
		t.Fatalf("withDefaults(partial Clock/Sleeper) = %+v", partialClock)
	}
}
