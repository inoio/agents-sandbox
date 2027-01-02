package ciguards

import (
	"errors"
	"slices"
	"testing"
)

func TestSplitLines(t *testing.T) {
	t.Parallel()
	if got := splitLines(""); got != nil {
		t.Fatalf("splitLines(\"\") = %#v, want nil", got)
	}
	if got := splitLines("first\nsecond\n"); !slices.Equal(got, []string{"first", "second"}) {
		t.Fatalf("splitLines trailing newline = %q", got)
	}
	if got := splitLines("first\nsecond"); !slices.Equal(got, []string{"first", "second"}) {
		t.Fatalf("splitLines unterminated = %q", got)
	}
}

func TestReadText(t *testing.T) {
	previous := readTextFile
	t.Cleanup(func() { readTextFile = previous })
	readTextFile = func(string) ([]byte, error) { return []byte("content"), nil }
	if got := readText("ignored"); got != "content" {
		t.Fatalf("readText = %q, want content", got)
	}
	readTextFile = func(string) ([]byte, error) { return []byte("partial"), errors.New("read failed") }
	if got := readText("ignored"); got != "" {
		t.Fatalf("readText on error = %q, want empty", got)
	}
}

func TestFirstNonSpaceIndex(t *testing.T) {
	t.Parallel()
	cases := []struct {
		line string
		want int
	}{
		{line: "  x", want: 2},
		{line: "\tx", want: 1},
		{line: "", want: -1},
		{line: "   ", want: -1},
	}
	for _, tc := range cases {
		if got := firstNonSpaceIndex(tc.line); got != tc.want {
			t.Errorf("firstNonSpaceIndex(%q) = %d, want %d", tc.line, got, tc.want)
		}
	}
}

func TestWorkflowJobs(t *testing.T) {
	t.Parallel()
	content := "on:\n  push:\n\njobs:\n  lint:\n    needs: [changes]\n# comment\n    timeout-minutes: 5\n  test:\n    runs-on: ubuntu-latest\npermissions:\n  contents: read\n"
	jobs := parseWorkflowJobs(content)
	if !slices.Equal(jobs.names(), []string{"lint", "test"}) {
		t.Fatalf("job names = %q", jobs.names())
	}
	if got := jobs.block("lint"); got != "    needs: [changes]\n# comment\n    timeout-minutes: 5\n" {
		t.Fatalf("lint block = %q", got)
	}
	if got := jobs.block("test"); got != "    runs-on: ubuntu-latest\n" {
		t.Fatalf("test block = %q", got)
	}
	if got := jobs.block("missing"); got != "" {
		t.Fatalf("missing block = %q, want empty", got)
	}
}
