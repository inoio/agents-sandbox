package coderabbit

import (
	"context"
	"errors"
	"testing"
)

func TestStackDepth(t *testing.T) {
	openBases := map[string]string{
		"one":    "main",
		"two":    "one",
		"three":  "two",
		"four":   "three",
		"loopA":  "loopB",
		"loopB":  "loopA",
		"orphan": "missing",
	}
	cases := []struct {
		name string
		base string
		want int
	}{
		{name: "main", base: "main", want: 0},
		{name: "release", base: "release/1.2", want: 0},
		{name: "one level", base: "one", want: 1},
		{name: "two levels", base: "two", want: 2},
		{name: "capped at three", base: "four", want: 3},
		{name: "missing base", base: "missing", want: 3},
		{name: "orphan chain", base: "orphan", want: 3},
		{name: "cycle", base: "loopA", want: 3},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := stackDepth(testCase.base, openBases); got != testCase.want {
				t.Fatalf("stackDepth(%q) = %d, want %d", testCase.base, got, testCase.want)
			}
		})
	}
}

func TestScoreBuckets(t *testing.T) {
	stackCases := map[int]int{0: 0, 1: -2, 2: -4, 3: -6, 9: -6}
	for depth, want := range stackCases {
		if got := stackScore(depth); got != want {
			t.Errorf("stackScore(%d) = %d, want %d", depth, got, want)
		}
	}
	if got := functionalScore(false); got != 0 {
		t.Errorf("functionalScore(false) = %d, want 0", got)
	}
	if got := functionalScore(true); got != 4 {
		t.Errorf("functionalScore(true) = %d, want 4", got)
	}
	if got := semanticScore(false); got != -3 {
		t.Errorf("semanticScore(false) = %d, want -3", got)
	}
	if got := semanticScore(true); got != 3 {
		t.Errorf("semanticScore(true) = %d, want 3", got)
	}
	diffCases := map[int]int{0: 0, 1: 1, 4: 1, 5: 2, 19: 2, 20: 3, 99: 3, 100: 4}
	for lines, want := range diffCases {
		if got := diffSizeScore(lines); got != want {
			t.Errorf("diffSizeScore(%d) = %d, want %d", lines, got, want)
		}
	}
	score := sweepScore{stack: -2, functional: 4, semantic: 3, diff: 2}
	if got := score.total(); got != 7 {
		t.Errorf("total() = %d, want 7", got)
	}
	want := "stack -2, functional +4, semantic +3, diff +2"
	if got := score.breakdown(); got != want {
		t.Errorf("breakdown() = %q, want %q", got, want)
	}
}

func TestFunctionalPaths(t *testing.T) {
	testPaths := []string{
		"internal/devtool/coderabbit/sweep_test.go",
		"test/helper.go",
		"tests/helper.go",
		"internal/testdata/fixture.json",
		"web/foo.test.ts",
		"web/foo.spec.ts",
	}
	for _, path := range testPaths {
		if !isTestPath(path) {
			t.Errorf("isTestPath(%q) = false, want true", path)
		}
	}
	if isTestPath("internal/devtool/coderabbit/sweep.go") {
		t.Error("isTestPath(production file) = true, want false")
	}
	got := functionalPaths([]string{
		"internal/devtool/coderabbit/sweep_test.go",
		"internal/devtool/coderabbit/sweep.go",
		"docs/guide.md",
	})
	want := []string{"internal/devtool/coderabbit/sweep.go", "docs/guide.md"}
	if len(got) != len(want) {
		t.Fatalf("functionalPaths() = %q, want %q", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("functionalPaths() = %q, want %q", got, want)
		}
	}
}

func TestCompareContributionChangedSince(t *testing.T) {
	file := func(fingerprint string, lines int) sweepFileContribution {
		return sweepFileContribution{fingerprint: fingerprint, lines: lines}
	}
	contribution := func(files map[string]sweepFileContribution) sweepContribution {
		total := 0
		for _, entry := range files {
			total += entry.lines
		}
		return sweepContribution{files: files, totalLines: total}
	}

	t.Run("identical contribution is unchanged", func(t *testing.T) {
		previous := contribution(map[string]sweepFileContribution{"a.go": file("fp1", 10)})
		current := contribution(map[string]sweepFileContribution{"a.go": file("fp1", 10)})
		lines, semantic := current.changedSince(previous)
		if lines != 0 || semantic {
			t.Fatalf("changedSince() = %d/%v, want 0/false", lines, semantic)
		}
	})

	t.Run("changed file counts its current lines", func(t *testing.T) {
		previous := contribution(map[string]sweepFileContribution{"a.go": file("fp1", 10)})
		current := contribution(map[string]sweepFileContribution{"a.go": file("fp2", 7)})
		lines, semantic := current.changedSince(previous)
		if lines != 7 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 7/true", lines, semantic)
		}
	})

	t.Run("added file counts its lines", func(t *testing.T) {
		previous := contribution(map[string]sweepFileContribution{"a.go": file("fp1", 10)})
		current := contribution(map[string]sweepFileContribution{
			"a.go": file("fp1", 10),
			"b.go": file("fp3", 4),
		})
		lines, semantic := current.changedSince(previous)
		if lines != 4 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 4/true", lines, semantic)
		}
	})

	t.Run("removed file is semantic with zero added lines", func(t *testing.T) {
		previous := contribution(map[string]sweepFileContribution{
			"a.go": file("fp1", 10),
			"b.go": file("fp3", 4),
		})
		current := contribution(map[string]sweepFileContribution{"a.go": file("fp1", 10)})
		lines, semantic := current.changedSince(previous)
		if lines != 0 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 0/true", lines, semantic)
		}
	})
}

type compareFakeRunner struct {
	calls []string
	out   string
	err   error
}

func (f *compareFakeRunner) Run(_ context.Context, args ...string) (string, error) {
	f.calls = append(f.calls, args...)
	return f.out, f.err
}

func TestCompareContributionAPI(t *testing.T) {
	runner := &compareFakeRunner{
		out: `{"files":[
			{"filename":"a.go","status":"modified","additions":3,"deletions":2,"patch":"@@ -1 +1 @@"},
			{"filename":"b.go","status":"added","additions":5,"deletions":0,"patch":"@@ -0,0 +1,5 @@"}
		]}`,
	}
	contribution, err := compareContribution(context.Background(), runner, "main", "head")
	if err != nil {
		t.Fatalf("compareContribution() error = %v", err)
	}
	if len(runner.calls) != 2 || runner.calls[0] != "api" ||
		runner.calls[1] != "repos/{owner}/{repo}/compare/main...head" {
		t.Fatalf("compareContribution() calls = %q", runner.calls)
	}
	if contribution.totalLines != 10 {
		t.Fatalf("totalLines = %d, want 10", contribution.totalLines)
	}
	if contribution.files["a.go"].lines != 5 || contribution.files["b.go"].lines != 5 {
		t.Fatalf("files = %#v, want lines 5 for each", contribution.files)
	}
	if contribution.files["a.go"].fingerprint == contribution.files["b.go"].fingerprint {
		t.Fatal("distinct files should have distinct fingerprints")
	}

	failing := &compareFakeRunner{err: errors.New("compare failed")}
	if _, err := compareContribution(context.Background(), failing, "main", "head"); err == nil {
		t.Fatal("compareContribution() error = nil, want runner failure")
	}
	malformed := &compareFakeRunner{out: "not json"}
	if _, err := compareContribution(context.Background(), malformed, "main", "head"); err == nil {
		t.Fatal("compareContribution() error = nil, want malformed JSON failure")
	}
}
