package ciguards

import (
	"slices"
	"testing"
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
