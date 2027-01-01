package ciguards

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"
)

func TestChangesPipes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		block string
		want  []string
	}{
		{name: "clean", block: "    steps:\n        run: |\n          echo hi\n"},
		{name: "logical or", block: "          echo hi || true\n"},
		{name: "comment", block: "          # a | b\n"},
		{name: "marked", block: "          echo hi | cat # pipe-guard: ok: example\n"},
		{name: "block scalar", block: "        run: |-\n          echo hi\n"},
		{name: "pipe", block: "          echo hi | grep -q hi\n", want: []string{"          echo hi | grep -q hi"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := changesPipes(tc.block); !slices.Equal(got, tc.want) {
				t.Fatalf("changesPipes = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestJoinContinuations(t *testing.T) {
	t.Parallel()
	got := joinContinuations("git diff \\\n|| true\necho ok\n")
	want := "git diff  || true\necho ok"
	if got != want {
		t.Fatalf("joinContinuations = %q, want %q", got, want)
	}
	if got := joinContinuations("git diff \\\n"); got != "git diff  " {
		t.Fatalf("joinContinuations trailing continuation = %q", got)
	}
}

func TestPresenceCode(t *testing.T) {
	t.Parallel()
	code := "      - name: merge\n        if: github.event_name == 'merge_group'\n" +
		"      - name: pr\n        if: github.event_name == 'pull_request'\n" +
		"        run: echo ok\n" +
		"      - name: other\n        run: echo no\n"
	got := presenceCode(code)
	want := "      - name: pr\n        if: github.event_name == 'pull_request'\n        run: echo ok\n"
	if got != want {
		t.Fatalf("presenceCode = %q, want %q", got, want)
	}
}

func TestTypesBlock(t *testing.T) {
	t.Parallel()
	content := "on:\n  pull_request:\n    # comment\n    types: [opened, labeled]\n  merge_group:\n"
	block := typesBlock(content)
	if block != "    types: [opened, labeled]" {
		t.Fatalf("typesBlock = %q", block)
	}
	blockContent := "on:\n  pull_request:\n    types:\n      - opened\n      - labeled\n  merge_group:\n"
	block = typesBlock(blockContent)
	if want := "    types:\n      - opened\n      - labeled"; block != want {
		t.Fatalf("typesBlock block sequence = %q, want %q", block, want)
	}
}

func TestWorkflowMissingTimeouts(t *testing.T) {
	t.Parallel()
	content := "on:\n  push:\njobs:\n  untimed:\n    runs-on: ubuntu-latest\n  timed:\n    timeout-minutes: 5\n  reusable:\n    uses: ./.github/workflows/other.yml\n"
	got := workflowMissingTimeouts(content)
	if !slices.Equal(got, []string{"untimed"}) {
		t.Fatalf("workflowMissingTimeouts = %q, want [untimed]", got)
	}
}

// TestCheckWorkflowReadError pins the unreadable workflow file branch.
func TestCheckWorkflowReadError(t *testing.T) {
	root := t.TempDir()
	workflow := filepath.Join(root, ".github", "workflows", "pages.yml")
	if err := os.MkdirAll(filepath.Dir(workflow), 0o750); err != nil {
		t.Fatalf("create workflows dir: %v", err)
	}
	if err := os.WriteFile(workflow, []byte("on:\n  workflow_dispatch:\n"), 0o600); err != nil {
		t.Fatalf("write workflow: %v", err)
	}
	previous := readWorkflowFile
	readWorkflowFile = func(string) ([]byte, error) {
		return nil, errors.New("permission denied")
	}
	t.Cleanup(func() { readWorkflowFile = previous })
	c := &checker{root: root, violations: nil}
	c.checkWorkflowTimeouts()
	want := "pages.yml: cannot read workflow file: permission denied"
	if len(c.violations) != 1 || c.violations[0] != want {
		t.Fatalf("violations = %q, want [%q]", c.violations, want)
	}
}

// TestCheckWorkflowTimeoutsSkipsNonRegularFile proves a .yml FIFO without a
// writer is skipped instead of blocking on read.
func TestCheckWorkflowTimeoutsSkipsNonRegularFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	workflows := filepath.Join(root, ".github", "workflows")
	if err := os.MkdirAll(workflows, 0o750); err != nil {
		t.Fatalf("create workflows dir: %v", err)
	}
	if err := syscall.Mkfifo(filepath.Join(workflows, "pages.yml"), 0o600); err != nil {
		t.Fatalf("Mkfifo: %v", err)
	}
	done := make(chan []string, 1)
	go func() {
		c := &checker{root: root, violations: nil}
		c.checkWorkflowTimeouts()
		done <- c.violations
	}()
	select {
	case violations := <-done:
		if len(violations) != 0 {
			t.Fatalf("violations = %q, want none", violations)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("checkWorkflowTimeouts blocked on a non-regular workflow file")
	}
}

// TestCheckWorkflowTimeoutsFollowsSymlink proves a symlink to a regular
// workflow file is still checked.
func TestCheckWorkflowTimeoutsFollowsSymlink(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	workflows := filepath.Join(root, ".github", "workflows")
	if err := os.MkdirAll(workflows, 0o750); err != nil {
		t.Fatalf("create workflows dir: %v", err)
	}
	target := filepath.Join(t.TempDir(), "pages-target.yml")
	content := "on:\n  workflow_dispatch:\n\njobs:\n  build:\n    runs-on: ubuntu-latest\n"
	if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
		t.Fatalf("write target workflow: %v", err)
	}
	if err := os.Symlink(target, filepath.Join(workflows, "pages.yml")); err != nil {
		t.Fatalf("symlink workflow: %v", err)
	}
	c := &checker{root: root, violations: nil}
	c.checkWorkflowTimeouts()
	want := "pages.yml: 'build' is missing a job-level timeout-minutes"
	if len(c.violations) != 1 || c.violations[0] != want {
		t.Fatalf("violations = %q, want [%q]", c.violations, want)
	}
}

func TestPushBranches(t *testing.T) {
	t.Parallel()
	flow := "on:\n  push:\n    branches: [main, 'release/*']  # comment\n"
	if got := pushBranches(flow); got != "    branches: [main, 'release/*']" {
		t.Fatalf("pushBranches flow = %q", got)
	}
	block := "on:\n  push:\n    branches:\n      - main\n      - 'release/*'\n    tags: [v*]\n"
	if got := pushBranches(block); got != "    branches:\n      - main\n      - 'release/*'" {
		t.Fatalf("pushBranches block = %q", got)
	}
}
