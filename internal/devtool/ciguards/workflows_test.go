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
		{
			name:  "marked line before pipe",
			block: "          echo hi | cat # pipe-guard: ok: example\n          echo hi | grep -q hi\n",
			want:  []string{"          echo hi | grep -q hi"},
		},
		{
			name:  "comment line before pipe",
			block: "          # a | b\n          echo hi | grep -q hi\n",
			want:  []string{"          echo hi | grep -q hi"},
		},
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
	if got := joinContinuations("\\\n"); got != " " {
		t.Fatalf("joinContinuations single-character continuation = %q, want a single space", got)
	}
}

func TestDeclaredEvents(t *testing.T) {
	t.Parallel()
	content := "on:\n  push:\njobs:\n  schedule:\n    runs-on: ubuntu-latest\n"
	if got := declaredEvents(content); !slices.Equal(got, []string{"push"}) {
		t.Fatalf("declaredEvents = %q, want [push]", got)
	}
}

func TestTopLevelOnBlock(t *testing.T) {
	t.Parallel()
	content := "on:\n  push:\n    branches: [main]\njobs:\n  build:\n    runs-on: ubuntu-latest\n"
	want := "on:\n  push:\n    branches: [main]"
	if got := topLevelOnBlock(content); got != want {
		t.Fatalf("topLevelOnBlock = %q, want %q", got, want)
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

func TestTypesBlockBoundaries(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "types outside pull_request are ignored",
			content: "on:\n  push:\n    types: [opened]\n",
			want:    "",
		},
		{
			name:    "sibling trigger ends pull_request without leaking its types",
			content: "on:\n  pull_request:\n  push:\n    types: [opened]\n",
			want:    "",
		},
		{
			name:    "sibling trigger ends pull_request and scanning resumes for a later pull_request",
			content: "on:\n  pull_request:\n  push:\n  pull_request:\n    types: [opened]\n",
			want:    "    types: [opened]",
		},
		{
			name:    "sibling trigger after a types block returns at the block boundary",
			content: "on:\n  pull_request:\n    types:\n      - opened\n  schedule:\n      - cron: x\n",
			want:    "    types:\n      - opened",
		},
		{
			name:    "sibling key at the types indent returns before later list items",
			content: "on:\n  pull_request:\n    types:\n      - opened\n    branches:\n      - sneaky\n",
			want:    "    types:\n      - opened",
		},
		{
			name:    "types block at end of content is returned",
			content: "on:\n  pull_request:\n    types:\n      - opened\n",
			want:    "    types:\n      - opened",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := typesBlock(tc.content); got != tc.want {
				t.Fatalf("typesBlock = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCheckWorkflowTimeoutsSkipsNonYAMLFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	workflows := filepath.Join(root, ".github", "workflows")
	if err := os.MkdirAll(workflows, 0o750); err != nil {
		t.Fatalf("create workflows dir: %v", err)
	}
	if err := os.WriteFile(
		filepath.Join(workflows, "notes.txt"),
		[]byte(ciGuardsUntimedWorkflowContent),
		0o600,
	); err != nil {
		t.Fatalf("write notes: %v", err)
	}
	c := &checker{root: root, violations: nil}
	c.checkWorkflowTimeouts()
	if len(c.violations) != 0 {
		t.Fatalf("violations = %q, want none", c.violations)
	}
}

func TestCheckWorkflowTimeoutsContinuesPastNonYAMLFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	workflows := filepath.Join(root, ".github", "workflows")
	if err := os.MkdirAll(workflows, 0o750); err != nil {
		t.Fatalf("create workflows dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workflows, "a-notes.txt"), []byte("not a workflow\n"), 0o600); err != nil {
		t.Fatalf("write notes: %v", err)
	}
	if err := os.WriteFile(
		filepath.Join(workflows, "b-pages.yml"),
		[]byte(ciGuardsUntimedWorkflowContent),
		0o600,
	); err != nil {
		t.Fatalf("write workflow: %v", err)
	}
	c := &checker{root: root, violations: nil}
	c.checkWorkflowTimeouts()
	want := "b-pages.yml: 'build' is missing a job-level timeout-minutes"
	if len(c.violations) != 1 || c.violations[0] != want {
		t.Fatalf("violations = %q, want [%q]", c.violations, want)
	}
}

func TestCheckWorkflowTimeoutsContinuesPastNonRegularFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	workflows := filepath.Join(root, ".github", "workflows")
	if err := os.MkdirAll(workflows, 0o750); err != nil {
		t.Fatalf("create workflows dir: %v", err)
	}
	if err := syscall.Mkfifo(filepath.Join(workflows, "a-fifo.yml"), 0o600); err != nil {
		t.Fatalf("Mkfifo: %v", err)
	}
	if err := os.WriteFile(
		filepath.Join(workflows, "b-pages.yml"),
		[]byte(ciGuardsUntimedWorkflowContent),
		0o600,
	); err != nil {
		t.Fatalf("write workflow: %v", err)
	}
	c := &checker{root: root, violations: nil}
	c.checkWorkflowTimeouts()
	want := "b-pages.yml: 'build' is missing a job-level timeout-minutes"
	if len(c.violations) != 1 || c.violations[0] != want {
		t.Fatalf("violations = %q, want [%q]", c.violations, want)
	}
}

func TestCheckWorkflowReadErrorContinuesToLaterFiles(t *testing.T) {
	root := t.TempDir()
	workflows := filepath.Join(root, ".github", "workflows")
	if err := os.MkdirAll(workflows, 0o750); err != nil {
		t.Fatalf("create workflows dir: %v", err)
	}
	for _, name := range []string{"a.yml", "b.yml"} {
		if err := os.WriteFile(
			filepath.Join(workflows, name),
			[]byte("on:\n  workflow_dispatch:\n"),
			0o600,
		); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	previous := readWorkflowFile
	readWorkflowFile = func(string) ([]byte, error) {
		return nil, errors.New("permission denied")
	}
	t.Cleanup(func() { readWorkflowFile = previous })
	c := &checker{root: root, violations: nil}
	c.checkWorkflowTimeouts()
	want := []string{
		"a.yml: cannot read workflow file: permission denied",
		"b.yml: cannot read workflow file: permission denied",
	}
	if !slices.Equal(c.violations, want) {
		t.Fatalf("violations = %q, want %q", c.violations, want)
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

func TestMappingChildKeysSkipsNonMappingLine(t *testing.T) {
	t.Parallel()
	block := "on:\n  push:\n\n  - not-a-key\n  schedule:\n"
	want := []string{"push", "schedule"}
	if got := mappingChildKeys(block); !slices.Equal(got, want) {
		t.Fatalf("mappingChildKeys = %q, want %q", got, want)
	}
}

func TestParensWrapWhole(t *testing.T) {
	t.Parallel()
	cases := []struct {
		expression string
		want       bool
	}{
		{expression: "((a) && (b))", want: true},
		{expression: "(a) || b", want: false},
		{expression: ")", want: false},
		{expression: "(a", want: false},
		{expression: "a", want: true},
		{expression: "()", want: true},
	}
	for _, tc := range cases {
		if got := parensWrapWhole(tc.expression); got != tc.want {
			t.Errorf("parensWrapWhole(%q) = %v, want %v", tc.expression, got, tc.want)
		}
	}
}

func TestIfHasClauseConjunct(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		expression string
		clause     string
		want       bool
	}{
		{name: "plain conjunct", expression: "a && b", clause: "b", want: true},
		{name: "single ampersand stays in the section", expression: "a & b && c", clause: "c", want: true},
		{name: "top-level disjunction rejects", expression: "a || b", clause: "a", want: false},
		{name: "nested disjunction stays in the section", expression: "(a || b) && c", clause: "c", want: true},
		{name: "wrapped conjunct is unwrapped", expression: "(clause) && b", clause: "clause", want: true},
		{name: "nested wrapping is unwrapped", expression: "((clause))", clause: "clause", want: true},
		{name: "quoted operators stay in the section", expression: "'a && b' && clause", clause: "clause", want: true},
		{
			name:       "double-quoted operators stay in the section",
			expression: `"a || b" && clause`,
			clause:     "clause",
			want:       true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ifHasClauseConjunct(tc.expression, tc.clause); got != tc.want {
				t.Fatalf("ifHasClauseConjunct(%q, %q) = %v, want %v", tc.expression, tc.clause, got, tc.want)
			}
		})
	}
}

func TestCheckTriggersAndNightlyFuzzMissingWorkflowDispatch(t *testing.T) {
	t.Parallel()
	f := newCIGuardsFixture(t)
	f.replace(".github/workflows/fuzz.yml", "  workflow_dispatch:\n", "")
	c := checker{root: f.root, violations: nil}
	c.checkTriggersAndNightly()
	want := []string{"fuzz.yml: missing a workflow_dispatch trigger"}
	if !slices.Equal(c.violations, want) {
		t.Fatalf("violations = %q, want %q", c.violations, want)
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
	following := "on:\n  push:\n    branches: [main, 'release/*']\n  pull_request:\n    branches: [not-push]\n"
	if got := pushBranches(following); got != "    branches: [main, 'release/*']" {
		t.Fatalf("pushBranches followed by sibling trigger = %q", got)
	}
	listItems := "on:\n  push:\n    branches:\n      - main\n      - 'release/*'\n    tags:\n      - v1\n"
	if got := pushBranches(listItems); got != "    branches:\n      - main\n      - 'release/*'" {
		t.Fatalf("pushBranches list items after branches = %q", got)
	}
}

func TestActiveLoginStepIfs(t *testing.T) {
	t.Parallel()
	simple := `    steps:
      - name: login
        if: ${{ a || b }}
        run: echo x | docker login ghcr.io -u x --password-stdin
`
	if got := activeLoginStepIfs(simple); !slices.Equal(got, []string{"${{ a || b }}"}) {
		t.Fatalf("activeLoginStepIfs(simple) = %q", got)
	}
	inline := `    steps:
      - run: echo x | docker login ghcr.io -u x --password-stdin
`
	if got := activeLoginStepIfs(inline); !slices.Equal(got, []string{""}) {
		t.Fatalf("activeLoginStepIfs(inline) = %q", got)
	}
	blockScalar := `    steps:
      - name: login
        if: >-
          github.event_name != 'pull_request' ||
          github.event.pull_request.head.repo.full_name == github.repository
        run: echo x | docker login ghcr.io -u x --password-stdin
`
	got := activeLoginStepIfs(blockScalar)
	if len(got) != 1 ||
		normalizeIfExpression("if: "+got[0]) !=
			"github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository" {
		t.Fatalf("activeLoginStepIfs(blockScalar) = %q", got)
	}
	abortedScalar := `    steps:
      - name: login
        if: >-
        run: echo x | docker login ghcr.io -u x --password-stdin
`
	if got := activeLoginStepIfs(abortedScalar); !slices.Equal(got, []string{""}) {
		t.Fatalf("activeLoginStepIfs(abortedScalar) = %q", got)
	}
	withFollowingKey := `    steps:
      - name: login
        if: ok
        run: echo x | docker login ghcr.io -u x --password-stdin
    outputs:
      foo: bar
`
	if got := activeLoginStepIfs(withFollowingKey); !slices.Equal(got, []string{"ok"}) {
		t.Fatalf("activeLoginStepIfs(withFollowingKey) = %q", got)
	}
}

func TestCodeQLMatrixBlockStopsAtNextJobKey(t *testing.T) {
	t.Parallel()
	block := "    strategy:\n      matrix:\n        include: x\n    permissions:\n      actions: read\n"
	want := "      matrix:\n        include: x"
	if got := codeqlMatrixBlock(block); got != want {
		t.Fatalf("codeqlMatrixBlock = %q, want %q", got, want)
	}
}
