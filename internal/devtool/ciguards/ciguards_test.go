package ciguards

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestAlternationParts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		body string
		want []string
	}{
		{
			body: `^(docs/|\.agents/)|\.md$|^\.gitignore$`,
			want: []string{`^(docs/|\.agents/)`, `\.md$`, `^\.gitignore$`},
		},
		{body: `docs/|\.operator-shared/|Formula/`, want: []string{"docs/", `\.operator-shared/`, "Formula/"}},
		{body: `a`, want: []string{"a"}},
	}
	for _, tc := range cases {
		if got := alternationParts(tc.body); !slices.Equal(got, tc.want) {
			t.Errorf("alternationParts(%q) = %q, want %q", tc.body, got, tc.want)
		}
	}
}

func TestDirPrefixGlobs(t *testing.T) {
	t.Parallel()
	got := dirPrefixGlobs(`docs/|\.operator-shared/|Formula/`)
	want := []string{"docs/**", ".operator-shared/**", "Formula/**"}
	if !slices.Equal(got, want) {
		t.Fatalf("dirPrefixGlobs = %q, want %q", got, want)
	}
}

func TestRawConstant(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "rules.go")
	content := "package classify\nconst (\n\tPattern = `abc` + x\n)\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write rules: %v", err)
	}
	if got, ok := rawConstant(path, "Pattern"); !ok || got != "abc" {
		t.Fatalf("rawConstant = %q, %v; want abc, true", got, ok)
	}
	if _, ok := rawConstant(path, "Missing"); ok {
		t.Fatal("rawConstant(missing) succeeded")
	}
	bad := filepath.Join(dir, "bad.go")
	if err := os.WriteFile(bad, []byte("const Pattern = \"abc\"\n"), 0o600); err != nil {
		t.Fatalf("write bad: %v", err)
	}
	if _, ok := rawConstant(bad, "Pattern"); ok {
		t.Fatal("rawConstant accepted a non-raw literal")
	}
}

func TestGlobsFromPathsIgnore(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "workflow.yml")
	content := "on:\n  push:\n    paths-ignore:\n      - 'docs/**'\n      - '.gitignore'\n  pull_request:\n    paths-ignore:\n      - '**.md'\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write workflow: %v", err)
	}
	want := []string{"docs/**", ".gitignore", "--block--", "**.md"}
	if got := globsFromPathsIgnore(path); !slices.Equal(got, want) {
		t.Fatalf("globsFromPathsIgnore = %q, want %q", got, want)
	}
}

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

func TestWorkflowJobs(t *testing.T) {
	t.Parallel()
	content := "on:\n  push:\n\njobs:\n  lint:\n    needs: [changes]\n# comment\n    timeout-minutes: 5\n  test:\n    runs-on: ubuntu-latest\n"
	jobs := parseWorkflowJobs(content)
	if !slices.Equal(jobs.names(), []string{"lint", "test"}) {
		t.Fatalf("job names = %q", jobs.names())
	}
	if got := jobs.block("lint"); got != "    needs: [changes]\n# comment\n    timeout-minutes: 5\n" {
		t.Fatalf("lint block = %q", got)
	}
	if got := jobs.block("missing"); got != "" {
		t.Fatalf("missing block = %q, want empty", got)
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

func TestEarlyExitReaderPipePattern(t *testing.T) {
	t.Parallel()
	matches := []string{
		"ls | head -1",
		"ls |head",
		"git diff | grep -q foo",
		"git diff | grep -m1 foo",
		"git diff | grep -E -q foo",
		"git diff | LC_ALL=C grep -vqE foo",
		"git diff | command grep -q foo",
	}
	for _, line := range matches {
		if !earlyExitReaderPipePattern.MatchString(line) {
			t.Errorf("line %q did not match the early-exit pipe pattern", line)
		}
	}
	nonMatches := []string{
		"ls | headless -1",
		"ls |myhead -1",
		"git diff | grep -c foo",
		"git diff || grep -q foo",
		"grep -q foo /tmp/list",
	}
	for _, line := range nonMatches {
		if earlyExitReaderPipePattern.MatchString(line) {
			t.Errorf("line %q unexpectedly matched the early-exit pipe pattern", line)
		}
	}
}
