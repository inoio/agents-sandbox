package coderabbit

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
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
	stackCases := map[int]int{-5: 0, -1: 0, 0: 0, 1: -2, 2: -4, 3: -6, 9: -6}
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
		"testdata/fixture.json",
		"internal/component/test/helper.go",
		"internal/component/tests/helper.go",
		"internal/component/testdata/fixture.json",
		"internal/testdata/fixture.json",
		"web/foo.test.ts",
		"web/foo.spec.ts",
	}
	for _, path := range testPaths {
		if !isTestPath(path) {
			t.Errorf("isTestPath(%q) = false, want true", path)
		}
	}
	productionPaths := []string{
		"internal/devtool/coderabbit/sweep.go",
		"internal/contest/file.go",
		"dir.test./file.go",
		"main.go",
	}
	for _, path := range productionPaths {
		if isTestPath(path) {
			t.Errorf("isTestPath(%q) = true, want false", path)
		}
	}
	got := functionalPaths([]string{
		"internal/devtool/coderabbit/sweep_test.go",
		"internal/component/tests/helper.go",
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

func TestOrderedLineDifference(t *testing.T) {
	numberedLines := func(prefix string, count int) []string {
		result := make([]string, count)
		for index := range result {
			result[index] = prefix + strconv.Itoa(index)
		}
		return result
	}

	if got := orderedLineDifference(numberedLines("+old", 1001), numberedLines("+new", 1000)); got != 0 {
		t.Fatalf("orderedLineDifference() = %d, want 0 above the cell cap", got)
	}
	if got := orderedLineDifference(numberedLines("+same", 1000), numberedLines("+same", 1000)); got != 0 {
		t.Fatalf("orderedLineDifference() = %d, want 0 for identical lines at the cell cap", got)
	}
	if got := orderedLineDifference(numberedLines("+old", 101), numberedLines("+new", 9901)); got != 0 {
		t.Fatalf("orderedLineDifference() = %d, want 0 one cell above the cap", got)
	}
}

func TestCompareContributionChangedSince(t *testing.T) {
	file := func(fingerprint string, lines int, changed ...string) sweepFileContribution {
		return sweepFileContribution{fingerprint: fingerprint, lines: lines, changed: changed}
	}
	numberedLines := func(prefix string, count int) []string {
		result := make([]string, count)
		for index := range result {
			result[index] = prefix + strconv.Itoa(index)
		}
		return result
	}
	contribution := func(files map[string]sweepFileContribution) sweepContribution {
		total := 0
		for _, entry := range files {
			total += entry.lines
		}
		return sweepContribution{files: files, totalLines: total}
	}

	t.Run("identical contribution is unchanged", func(t *testing.T) {
		changed := numberedLines("+line", 10)
		previous := contribution(map[string]sweepFileContribution{"a.go": file("fp1", 10, changed...)})
		current := contribution(map[string]sweepFileContribution{"a.go": file("fp1", 10, changed...)})
		lines, semantic := current.changedSince(previous)
		if lines != 0 || semantic {
			t.Fatalf("changedSince() = %d/%v, want 0/false", lines, semantic)
		}
	})

	t.Run("shrunk file counts only reverted lines", func(t *testing.T) {
		previousLines := numberedLines("+line", 10)
		previous := contribution(map[string]sweepFileContribution{
			"a.go": file("fp1", 10, previousLines...),
		})
		current := contribution(map[string]sweepFileContribution{
			"a.go": file("fp2", 7, previousLines[:7]...),
		})
		lines, semantic := current.changedSince(previous)
		if lines != 3 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 3/true", lines, semantic)
		}
	})

	t.Run("grown file counts only added lines", func(t *testing.T) {
		shared := numberedLines("+line", 7)
		previous := contribution(map[string]sweepFileContribution{"a.go": file("fp1", 7, shared...)})
		current := contribution(map[string]sweepFileContribution{
			"a.go": file("fp2", 10, append(append([]string{}, shared...), numberedLines("+new", 3)...)...),
		})
		lines, semantic := current.changedSince(previous)
		if lines != 3 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 3/true", lines, semantic)
		}
	})

	t.Run("rewritten file counts replaced lines despite unchanged line count", func(t *testing.T) {
		previous := contribution(map[string]sweepFileContribution{
			"a.go": file("fp1", 100, numberedLines("+old", 100)...),
		})
		current := contribution(map[string]sweepFileContribution{
			"a.go": file("fp2", 100, numberedLines("+new", 100)...),
		})
		lines, semantic := current.changedSince(previous)
		if lines != 200 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 200/true", lines, semantic)
		}
	})

	t.Run("partial rewrite counts only differing changed lines", func(t *testing.T) {
		previous := contribution(map[string]sweepFileContribution{
			"a.go": file("fp1", 3, "+keep", "-old", "+before"),
		})
		current := contribution(map[string]sweepFileContribution{
			"a.go": file("fp2", 3, "+keep", "-old", "+after"),
		})
		lines, semantic := current.changedSince(previous)
		if lines != 2 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 2/true", lines, semantic)
		}
	})

	t.Run("reordered changed lines count as changed", func(t *testing.T) {
		previous := contribution(map[string]sweepFileContribution{
			"a.go": file("fp1", 2, "+a", "+b"),
		})
		current := contribution(map[string]sweepFileContribution{
			"a.go": file("fp2", 2, "+b", "+a"),
		})
		lines, semantic := current.changedSince(previous)
		if lines != 2 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 2/true", lines, semantic)
		}
	})

	t.Run("duplicate changed lines use per-line counts", func(t *testing.T) {
		previous := contribution(map[string]sweepFileContribution{
			"a.go": file("fp1", 3, "+same", "+same", "+old"),
		})
		current := contribution(map[string]sweepFileContribution{
			"a.go": file("fp2", 2, "+same", "+new"),
		})
		lines, semantic := current.changedSince(previous)
		if lines != 3 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 3/true", lines, semantic)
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

	t.Run("added file with empty fingerprint counts its lines", func(t *testing.T) {
		previous := contribution(map[string]sweepFileContribution{"a.go": file("fp1", 10)})
		current := contribution(map[string]sweepFileContribution{
			"a.go": file("fp1", 10),
			"b.go": file("", 4),
		})
		lines, semantic := current.changedSince(previous)
		if lines != 4 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 4/true", lines, semantic)
		}
	})

	t.Run("removed file counts reverted lines", func(t *testing.T) {
		previous := contribution(map[string]sweepFileContribution{
			"a.go": file("fp1", 10),
			"b.go": file("fp3", 4),
		})
		current := contribution(map[string]sweepFileContribution{"a.go": file("fp1", 10)})
		lines, semantic := current.changedSince(previous)
		if lines != 4 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 4/true", lines, semantic)
		}
	})

	t.Run("multiple changed files sum their deltas", func(t *testing.T) {
		previous := contribution(map[string]sweepFileContribution{
			"a.go": file("fp1", 10, numberedLines("+a", 10)...),
			"b.go": file("fp1", 5, numberedLines("+b", 5)...),
		})
		current := contribution(map[string]sweepFileContribution{
			"a.go": file("fp2", 13, numberedLines("+a", 13)...),
			"b.go": file("fp2", 8, numberedLines("+b", 8)...),
		})
		lines, semantic := current.changedSince(previous)
		if lines != 6 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 6/true", lines, semantic)
		}
	})

	t.Run("multiple added files sum their lines", func(t *testing.T) {
		previous := contribution(map[string]sweepFileContribution{})
		current := contribution(map[string]sweepFileContribution{
			"b.go": file("fp3", 3),
			"c.go": file("fp4", 3),
		})
		lines, semantic := current.changedSince(previous)
		if lines != 6 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 6/true", lines, semantic)
		}
	})

	t.Run("multiple removed files sum their lines", func(t *testing.T) {
		previous := contribution(map[string]sweepFileContribution{
			"b.go": file("fp3", 3),
			"c.go": file("fp4", 3),
		})
		current := contribution(map[string]sweepFileContribution{})
		lines, semantic := current.changedSince(previous)
		if lines != 6 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 6/true", lines, semantic)
		}
	})
}

func TestCompareContributionChangedSinceRenames(t *testing.T) {
	file := func(fingerprint string, lines int, changed ...string) sweepFileContribution {
		return sweepFileContribution{fingerprint: fingerprint, lines: lines, changed: changed}
	}
	contribution := func(files map[string]sweepFileContribution) sweepContribution {
		total := 0
		for _, entry := range files {
			total += entry.lines
		}
		return sweepContribution{files: files, totalLines: total}
	}
	numberedLines := func(prefix string, count int) []string {
		result := make([]string, count)
		for index := range result {
			result[index] = prefix + strconv.Itoa(index)
		}
		return result
	}

	t.Run("pure rename matches previous entry by rename source", func(t *testing.T) {
		changedLines := numberedLines("+line", 60)
		previous := contribution(map[string]sweepFileContribution{
			"a.go": file("fp1", 60, changedLines...),
		})
		current := contribution(map[string]sweepFileContribution{
			"b.go": {
				fingerprint:      "fp2",
				lines:            60,
				changed:          changedLines,
				previousFilename: "a.go",
			},
		})
		lines, semantic := current.changedSince(previous)
		if lines != 0 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 0/true", lines, semantic)
		}
	})

	t.Run("renamed file counts only lines changed since previous entry", func(t *testing.T) {
		shared := numberedLines("+line", 59)
		previous := contribution(map[string]sweepFileContribution{
			"a.go": file("fp1", 60, append(append([]string{}, shared...), "+old")...),
		})
		current := contribution(map[string]sweepFileContribution{
			"b.go": {
				fingerprint:      "fp2",
				lines:            60,
				changed:          append(append([]string{}, shared...), "+new"),
				previousFilename: "a.go",
			},
		})
		lines, semantic := current.changedSince(previous)
		if lines != 2 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 2/true", lines, semantic)
		}
	})

	t.Run("rename source still present is not consumed twice", func(t *testing.T) {
		previous := contribution(map[string]sweepFileContribution{
			"a.go": file("fp1", 5),
		})
		current := contribution(map[string]sweepFileContribution{
			"a.go": file("fp1", 5),
			"b.go": {fingerprint: "fp2", lines: 4, previousFilename: "a.go"},
		})
		lines, semantic := current.changedSince(previous)
		if lines != 4 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 4/true", lines, semantic)
		}
	})

	t.Run("chained rename matches previous entry by stored rename source", func(t *testing.T) {
		shared := numberedLines("+line", 59)
		previous := contribution(map[string]sweepFileContribution{
			"b.go": {
				fingerprint:      "fp1",
				lines:            60,
				changed:          append(append([]string{}, shared...), "+old"),
				previousFilename: "a.go",
			},
		})
		current := contribution(map[string]sweepFileContribution{
			"c.go": {
				fingerprint:      "fp2",
				lines:            60,
				changed:          append(append([]string{}, shared...), "+new"),
				previousFilename: "a.go",
			},
		})
		lines, semantic := current.changedSince(previous)
		if lines != 2 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 2/true", lines, semantic)
		}
	})

	t.Run("chained rename without content change is semantic", func(t *testing.T) {
		renamedFrom := func(filename, previous string) sweepContribution {
			return compareContributionPayload(
				t,
				`{"files":[{"filename":"`+filename+`","previous_filename":"`+previous+
					`","status":"renamed","additions":1,"deletions":1,"patch":"@@ -1 +1 @@\n-old\n+new","sha":"sha1"}]}`,
			)
		}
		previous := renamedFrom("b.go", "a.go")
		current := renamedFrom("c.go", "a.go")
		if previous.files["b.go"].fingerprint != current.files["c.go"].fingerprint {
			t.Fatal("identical chained rename content should share a fingerprint")
		}
		lines, semantic := current.changedSince(previous)
		if lines != 0 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 0/true", lines, semantic)
		}
	})

	t.Run("chained rename skips consumed sorted rename source", func(t *testing.T) {
		previous := contribution(map[string]sweepFileContribution{
			"b.go": {fingerprint: "fpB", lines: 2, previousFilename: "a.go"},
			"d.go": {fingerprint: "fpD", lines: 4, previousFilename: "a.go"},
		})
		current := contribution(map[string]sweepFileContribution{
			"b.go": {fingerprint: "fpB", lines: 2, previousFilename: "a.go"},
			"c.go": {fingerprint: "fpD", lines: 4, previousFilename: "a.go"},
		})
		lines, semantic := current.changedSince(previous)
		if lines != 0 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 0/true", lines, semantic)
		}
	})

	t.Run("existing filename is not replaced by rename source", func(t *testing.T) {
		previous := contribution(map[string]sweepFileContribution{
			"a.go": file("fpA", 3),
			"b.go": file("fpB", 5),
		})
		current := contribution(map[string]sweepFileContribution{
			"b.go": {fingerprint: "fpB", lines: 5, previousFilename: "a.go"},
		})
		lines, semantic := current.changedSince(previous)
		if lines != 3 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 3/true", lines, semantic)
		}
	})

	t.Run("added file without rename source does not match stored file", func(t *testing.T) {
		previous := contribution(map[string]sweepFileContribution{
			"a.go": file("fp", 5, "+same"),
		})
		current := contribution(map[string]sweepFileContribution{
			"b.go": file("fp", 5, "+same"),
		})
		lines, semantic := current.changedSince(previous)
		if lines != 10 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 10/true", lines, semantic)
		}
	})

	t.Run("rename source present in current stays consumed", func(t *testing.T) {
		previous := contribution(map[string]sweepFileContribution{
			"a.go": file("fpA", 2),
			"z.go": file("fpZ", 4),
		})
		current := contribution(map[string]sweepFileContribution{
			"a.go": file("fpA", 2),
			"m.go": {fingerprint: "fpZ", lines: 4, previousFilename: "z.go"},
			"z.go": file("fpZ", 4),
		})
		lines, semantic := current.changedSince(previous)
		if lines != 4 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 4/true", lines, semantic)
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

func TestCompareContributionChangedSinceLineCounts(t *testing.T) {
	file := func(fingerprint string, lines int, changed ...string) sweepFileContribution {
		return sweepFileContribution{fingerprint: fingerprint, lines: lines, changed: changed}
	}
	contribution := func(files map[string]sweepFileContribution) sweepContribution {
		return sweepContribution{files: files}
	}
	numberedLines := func(prefix string, count int) []string {
		result := make([]string, count)
		for index := range result {
			result[index] = prefix + strconv.Itoa(index)
		}
		return result
	}

	t.Run("current duplicate beyond the previous count only matches once", func(t *testing.T) {
		previous := contribution(map[string]sweepFileContribution{
			"a.go": file("fp1", 1, "+same"),
		})
		current := contribution(map[string]sweepFileContribution{
			"a.go": file("fp2", 2, "+same", "+same"),
		})
		lines, semantic := current.changedSince(previous)
		if lines != 1 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 1/true", lines, semantic)
		}
	})

	t.Run("patchless changed file falls back to its reported lines", func(t *testing.T) {
		previous := contribution(map[string]sweepFileContribution{
			"a.go": file("fp1", 120),
		})
		current := contribution(map[string]sweepFileContribution{
			"a.go": file("fp2", 120),
		})
		lines, semantic := current.changedSince(previous)
		if lines != 120 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 120/true", lines, semantic)
		}
	})

	t.Run("one patchless side uses its reported lines", func(t *testing.T) {
		previous := contribution(map[string]sweepFileContribution{
			"a.go": file("fp1", 2, "-old", "+new"),
		})
		current := contribution(map[string]sweepFileContribution{
			"a.go": file("fp2", 120),
		})
		lines, semantic := current.changedSince(previous)
		if lines != 120 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 120/true", lines, semantic)
		}
	})

	t.Run("previous patchless side uses the larger reported lines", func(t *testing.T) {
		previous := contribution(map[string]sweepFileContribution{
			"a.go": file("fp1", 120),
		})
		current := contribution(map[string]sweepFileContribution{
			"a.go": file("fp2", 10, "+new"),
		})
		lines, semantic := current.changedSince(previous)
		if lines != 120 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 120/true", lines, semantic)
		}
	})

	t.Run("line difference over the cell cap contributes zero for that file", func(t *testing.T) {
		previous := contribution(map[string]sweepFileContribution{
			"a.go": file("fp1", 1001, numberedLines("+old", 1001)...),
		})
		current := contribution(map[string]sweepFileContribution{
			"a.go": file("fp2", 1001, numberedLines("+new", 1001)...),
		})
		lines, semantic := current.changedSince(previous)
		if lines != 0 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 0/true", lines, semantic)
		}
	})

	t.Run("over-cap file contributes zero while other files still count", func(t *testing.T) {
		previous := contribution(map[string]sweepFileContribution{
			"a.go": file("fp1", 1001, numberedLines("+old", 1001)...),
			"b.go": file("fpB1", 1, "+old"),
		})
		current := contribution(map[string]sweepFileContribution{
			"a.go": file("fp2", 1001, numberedLines("+new", 1001)...),
			"b.go": file("fpB2", 1, "+new"),
		})
		lines, semantic := current.changedSince(previous)
		if lines != 2 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 2/true", lines, semantic)
		}
	})

	t.Run("line difference at the cell cap computes exact LCS", func(t *testing.T) {
		shared := numberedLines("+line", 1000)
		previous := make([]string, len(shared))
		copy(previous, shared)
		current := make([]string, len(shared))
		for index := range current {
			current[index] = "+changed" + strconv.Itoa(index)
		}
		copy(current[:900], previous[:900])
		previousContribution := contribution(map[string]sweepFileContribution{
			"a.go": file("fp1", 1000, previous...),
		})
		currentContribution := contribution(map[string]sweepFileContribution{
			"a.go": file("fp2", 1000, current...),
		})
		lines, semantic := currentContribution.changedSince(previousContribution)
		if lines != 200 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 200/true", lines, semantic)
		}
	})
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

	runnerError := errors.New("compare failed")
	failing := &compareFakeRunner{err: runnerError}
	if _, err := compareContribution(context.Background(), failing, "main", "head"); !errors.Is(err, runnerError) {
		t.Fatalf("compareContribution() error = %v, want runner failure", err)
	}
	malformed := &compareFakeRunner{out: "not json"}
	if _, err := compareContribution(context.Background(), malformed, "main", "head"); err == nil {
		t.Fatal("compareContribution() error = nil, want malformed JSON failure")
	}
}

func compareContributionPayload(t *testing.T, payload string) sweepContribution {
	t.Helper()
	contribution, err := compareContribution(
		context.Background(),
		&compareFakeRunner{out: payload},
		"main",
		"head",
	)
	if err != nil {
		t.Fatalf("compareContribution() error = %v", err)
	}
	return contribution
}

func TestCompareContributionFingerprint(t *testing.T) {
	filePayload := func(status, patch, sha string) string {
		data, err := json.Marshal(map[string]any{
			"files": []any{map[string]any{
				"filename":  "a.go",
				"status":    status,
				"additions": 1,
				"deletions": 1,
				"patch":     patch,
				"sha":       sha,
			}},
		})
		if err != nil {
			t.Fatalf("marshal payload: %v", err)
		}
		return string(data)
	}

	t.Run("shifted hunk offsets share a fingerprint", func(t *testing.T) {
		first := compareContributionPayload(
			t,
			filePayload("modified", "@@ -10,3 +10,3 @@\n-old\n+new", "sha1"),
		)
		shifted := compareContributionPayload(
			t,
			filePayload("modified", "@@ -20,3 +20,3 @@\n-old\n+new", "sha1"),
		)
		if first.files["a.go"].fingerprint != shifted.files["a.go"].fingerprint {
			t.Fatalf(
				"fingerprints differ across hunk offsets: %q vs %q",
				first.files["a.go"].fingerprint,
				shifted.files["a.go"].fingerprint,
			)
		}
		lines, semantic := shifted.changedSince(first)
		if lines != 0 || semantic {
			t.Fatalf("changedSince() = %d/%v, want 0/false", lines, semantic)
		}
	})

	t.Run("changed context does not change the fingerprint", func(t *testing.T) {
		first := compareContributionPayload(
			t,
			filePayload(
				"modified",
				"diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -10,4 +10,4 @@\n context one\n-old\n+new\n context two",
				"sha1",
			),
		)
		contextChanged := compareContributionPayload(
			t,
			filePayload(
				"modified",
				"diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -40,4 +40,4 @@ func renamed()\n different context\n-old\n+new\n other context",
				"sha1",
			),
		)
		if first.files["a.go"].fingerprint != contextChanged.files["a.go"].fingerprint {
			t.Fatalf(
				"fingerprints differ across context changes: %q vs %q",
				first.files["a.go"].fingerprint,
				contextChanged.files["a.go"].fingerprint,
			)
		}
		lines, semantic := contextChanged.changedSince(first)
		if lines != 0 || semantic {
			t.Fatalf("changedSince() = %d/%v, want 0/false", lines, semantic)
		}
	})

	t.Run("changed added content changes the fingerprint", func(t *testing.T) {
		first := compareContributionPayload(
			t,
			filePayload("modified", "@@ -10,3 +10,3 @@\n-old\n+new", "sha1"),
		)
		changed := compareContributionPayload(
			t,
			filePayload("modified", "@@ -10,3 +10,3 @@\n-old\n+other", "sha1"),
		)
		if first.files["a.go"].fingerprint == changed.files["a.go"].fingerprint {
			t.Fatal("fingerprints should differ when added content changes")
		}
		lines, semantic := changed.changedSince(first)
		if lines != 2 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 2/true", lines, semantic)
		}
	})

	t.Run("changed deleted content changes the fingerprint", func(t *testing.T) {
		first := compareContributionPayload(
			t,
			filePayload("modified", "@@ -10,3 +10,3 @@\n-old\n+new", "sha1"),
		)
		changed := compareContributionPayload(
			t,
			filePayload("modified", "@@ -10,3 +10,3 @@\n-older\n+new", "sha1"),
		)
		if first.files["a.go"].fingerprint == changed.files["a.go"].fingerprint {
			t.Fatal("fingerprints should differ when deleted content changes")
		}
		lines, semantic := changed.changedSince(first)
		if lines != 2 || !semantic {
			t.Fatalf("changedSince() = %d/%v, want 2/true", lines, semantic)
		}
	})

	t.Run("pre-hunk patch headers are ignored", func(t *testing.T) {
		withHeaders := compareContributionPayload(
			t,
			filePayload(
				"modified",
				"diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -10,3 +10,3 @@\n-old\n+new",
				"sha1",
			),
		)
		withoutHeaders := compareContributionPayload(
			t,
			filePayload("modified", "@@ -10,3 +10,3 @@\n-old\n+new", "sha1"),
		)
		if withHeaders.files["a.go"].fingerprint != withoutHeaders.files["a.go"].fingerprint {
			t.Fatal("pre-hunk patch headers should not change the fingerprint")
		}
		lines, semantic := withHeaders.changedSince(withoutHeaders)
		if lines != 0 || semantic {
			t.Fatalf("changedSince() = %d/%v, want 0/false", lines, semantic)
		}
	})

	t.Run("hunk lines that look like file headers remain content", func(t *testing.T) {
		first := compareContributionPayload(
			t,
			filePayload("modified", "@@ -10,3 +10,3 @@\n---deleted\n+++added", "sha1"),
		)
		changed := compareContributionPayload(
			t,
			filePayload("modified", "@@ -10,3 +10,3 @@\n---deleted\n+++other", "sha1"),
		)
		if first.files["a.go"].fingerprint == changed.files["a.go"].fingerprint {
			t.Fatal("hunk lines beginning with --- and +++ should remain content")
		}
	})

	t.Run("changed status changes the fingerprint", func(t *testing.T) {
		first := compareContributionPayload(
			t,
			filePayload("modified", "@@ -10,3 +10,3 @@\n-old\n+new", "sha1"),
		)
		changed := compareContributionPayload(
			t,
			filePayload("added", "@@ -10,3 +10,3 @@\n-old\n+new", "sha1"),
		)
		if first.files["a.go"].fingerprint == changed.files["a.go"].fingerprint {
			t.Fatal("fingerprints should differ when status changes")
		}
	})

	t.Run("binary files without patch keep status in the fingerprint", func(t *testing.T) {
		modified := compareContributionPayload(t, filePayload("modified", "", "sha1"))
		added := compareContributionPayload(t, filePayload("added", "", "sha1"))
		if modified.files["a.go"].fingerprint == added.files["a.go"].fingerprint {
			t.Fatal("binary file status should remain part of the fingerprint")
		}
	})

	t.Run("binary files without patch compare blob SHA", func(t *testing.T) {
		first := compareContributionPayload(t, filePayload("modified", "", "sha1"))
		same := compareContributionPayload(t, filePayload("modified", "", "sha1"))
		changed := compareContributionPayload(t, filePayload("modified", "", "sha2"))
		if first.files["a.go"].fingerprint != same.files["a.go"].fingerprint {
			t.Fatal("identical binary blobs should share a fingerprint")
		}
		if first.files["a.go"].fingerprint == changed.files["a.go"].fingerprint {
			t.Fatal("different binary blob SHAs should differ in fingerprint")
		}
	})

	t.Run("patch present ignores blob SHA", func(t *testing.T) {
		first := compareContributionPayload(
			t,
			filePayload("modified", "@@ -1 +1 @@\n-old\n+new", "sha1"),
		)
		changed := compareContributionPayload(
			t,
			filePayload("modified", "@@ -1 +1 @@\n-old\n+new", "sha2"),
		)
		if first.files["a.go"].fingerprint != changed.files["a.go"].fingerprint {
			t.Fatal("text patch fingerprint should not include the blob SHA")
		}
	})

	t.Run("rename source is part of the fingerprint", func(t *testing.T) {
		renamedFrom := func(previous string) sweepContribution {
			return compareContributionPayload(
				t,
				`{"files":[{"filename":"dest.go","previous_filename":"`+previous+
					`","status":"renamed","additions":0,"deletions":0,"patch":"","sha":"sha1"}]}`,
			)
		}
		fromA := renamedFrom("a.go")
		fromB := renamedFrom("b.go")
		if fromA.files["dest.go"].fingerprint == fromB.files["dest.go"].fingerprint {
			t.Fatal("rename fingerprints should differ when the source file changes")
		}
	})
}
