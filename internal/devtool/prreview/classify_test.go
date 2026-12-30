package prreview

import (
	"context"
	"testing"
)

func TestClassifyChanges(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		paths []string
		want  bool
	}{
		{name: "empty list", paths: nil, want: false},
		{name: "docs only", paths: []string{"docs/guide.md"}, want: false},
		{name: "markdown only", paths: []string{"README.md"}, want: false},
		{
			name: "inert directories",
			paths: []string{
				".operator-shared/specs/x.md",
				".agents/skills/a.yaml",
				"opencode.jsonc",
				".coderabbit.yaml",
			},
			want: false,
		},
		{name: "code", paths: []string{"internal/thing.go"}, want: true},
		{name: "mixed docs and code", paths: []string{"docs/guide.md", "internal/thing.go"}, want: true},
		{name: "harness path", paths: []string{"internal/agent/opencode2.go"}, want: true},
		{name: "harness exclusion is still code", paths: []string{"internal/sandbox/state/state.go"}, want: true},
		{name: "interior blank line is code", paths: []string{"README.md", "", "README.md"}, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ClassifyChanges(context.Background(), Deps{}, tc.paths)
			if err != nil {
				t.Fatalf("ClassifyChanges: %v", err)
			}
			if got != tc.want {
				t.Fatalf("ClassifyChanges(%v) = %t, want %t", tc.paths, got, tc.want)
			}
		})
	}
}

func TestClassifyChangesIgnoresRepositoryRoot(t *testing.T) {
	t.Parallel()
	got, err := ClassifyChanges(
		context.Background(),
		Deps{RepoRoot: ""},
		[]string{"docs/guide.md"},
	)
	if err != nil {
		t.Fatalf("ClassifyChanges with empty RepoRoot: %v", err)
	}
	if got {
		t.Fatal("hasCode = true for docs-only paths, want false")
	}
}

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
