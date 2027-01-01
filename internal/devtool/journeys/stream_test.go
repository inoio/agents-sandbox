package journeys

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

type failingReader struct {
	failed bool
}

func (reader *failingReader) Read([]byte) (int, error) {
	if !reader.failed {
		reader.failed = true
		return 0, errors.New("read failed")
	}
	return 0, io.EOF
}

func parseStream(t *testing.T, lines ...string) Report {
	t.Helper()
	report, err := Parse(strings.NewReader(strings.Join(lines, "\n") + "\n"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return report
}

func TestParseCells(t *testing.T) {
	t.Parallel()
	report := parseStream(t, []string{
		`{"Action":"run","Test":"TestHarnessJourneys/alpha/opencode2"}`,
		`{"Action":"output","Test":"TestHarnessJourneys/alpha/opencode2","Output":"    runner.go:12: journey \"alpha\": first line: detail one\n"}`,
		`{"Action":"fail","Test":"TestHarnessJourneys/alpha/opencode2","Elapsed":1.5}`,
		`{"Action":"run","Test":"TestHarnessJourneys/beta/codex"}`,
		`{"Action":"output","Test":"TestHarnessJourneys/beta/codex","Output":"    runner.go:20: journey \"beta\": skipped: because: colons\n"}`,
		`{"Action":"skip","Test":"TestHarnessJourneys/beta/codex","Elapsed":0.25}`,
		`{"Action":"run","Test":"TestHarnessJourneys/alpha/opencode2"}`,
		`{"Action":"output","Test":"TestHarnessJourneys/alpha/opencode2","Output":"    runner.go:13: journey \"alpha\": second: detail two\n"}`,
		`{"Action":"pass","Test":"TestHarnessJourneys/alpha/opencode2","Elapsed":2}`,
		`{"Action":"run","Test":"TestHarnessJourneys/gamma/claude-code"}`,
		`{"Action":"output","Package":"pkg","Output":"    other.go:1: journey \"gamma\": not this test\n"}`,
	}...)

	if len(report.Cells) != 3 {
		t.Fatalf("cells = %d, want 3: %+v", len(report.Cells), report.Cells)
	}
	if report.Cells[0].Journey != "alpha" || report.Cells[0].Harness != "opencode2" {
		t.Fatalf("cell 0 = %+v", report.Cells[0])
	}
	if report.Cells[0].Action != "pass" {
		t.Errorf("last verdict wins: action = %q, want pass", report.Cells[0].Action)
	}
	if report.Cells[0].Duration != "2s" {
		t.Errorf("duration = %q, want 2s", report.Cells[0].Duration)
	}
	if report.Cells[0].Detail != "second: detail two" {
		t.Errorf("detail = %q, want %q", report.Cells[0].Detail, "second: detail two")
	}
	if report.Cells[0].Step != "second: detail two" {
		t.Errorf("non-failure step = %q, want detail", report.Cells[0].Step)
	}
	if report.Cells[1].Journey != "beta" || report.Cells[1].Action != "skip" {
		t.Errorf("cell 1 = %+v", report.Cells[1])
	}
	if report.Cells[1].Detail != "skipped: because: colons" {
		t.Errorf("skip detail = %q", report.Cells[1].Detail)
	}
	if report.Cells[1].Step != "skipped: because: colons" {
		t.Errorf("skip step = %q, want detail", report.Cells[1].Step)
	}
	if report.Cells[2].Journey != "gamma" || report.Cells[2].Action != "pending" {
		t.Errorf("pending cell = %+v", report.Cells[2])
	}
	if report.Cells[2].Detail != "" || report.Cells[2].Duration != "-" {
		t.Errorf("pending detail/duration = %q/%q", report.Cells[2].Detail, report.Cells[2].Duration)
	}

	// Failure step is the text before the first ": "; colons in the rest stay in detail.
	failure := parseStream(t, []string{
		`{"Action":"output","Test":"TestHarnessJourneys/a/b","Output":"    runner.go:1: journey \"a\": Then it works: error: more\n"}`,
		`{"Action":"fail","Test":"TestHarnessJourneys/a/b","Elapsed":1}`,
	}...)
	if failure.Cells[0].Step != "Then it works" {
		t.Errorf("failure step = %q, want %q", failure.Cells[0].Step, "Then it works")
	}
	if failure.Cells[0].Detail != "Then it works: error: more" {
		t.Errorf("failure detail = %q", failure.Cells[0].Detail)
	}
}

func TestParseSortsCellsByJourneyAndHarness(t *testing.T) {
	t.Parallel()
	report := parseStream(t, []string{
		`{"Action":"pass","Test":"TestHarnessJourneys/zeta/opencode2","Elapsed":1}`,
		`{"Action":"pass","Test":"TestHarnessJourneys/alpha/pi","Elapsed":1}`,
		`{"Action":"pass","Test":"TestHarnessJourneys/zeta/codex","Elapsed":1}`,
		`{"Action":"pass","Test":"TestHarnessJourneys/alpha/codex","Elapsed":1}`,
	}...)

	var names []string
	for _, cell := range report.Cells {
		names = append(names, cell.Journey+"/"+cell.Harness)
	}
	want := []string{"alpha/codex", "alpha/pi", "zeta/codex", "zeta/opencode2"}
	if diff := cmp.Diff(want, names); diff != "" {
		t.Errorf("cell order mismatch (-want +got):\n%s", diff)
	}
}

func TestParsePrefersTheLoggedCellDuration(t *testing.T) {
	t.Parallel()
	report := parseStream(t, []string{
		`{"Action":"run","Test":"TestHarnessJourneys/a/preferred"}`,
		`{"Action":"output","Test":"TestHarnessJourneys/a/preferred","Output":"    runner.go:12: journey cell duration: 3.5s\n"}`,
		`{"Action":"pass","Test":"TestHarnessJourneys/a/preferred","Elapsed":120}`,
		`{"Action":"run","Test":"TestHarnessJourneys/a/fallback"}`,
		`{"Action":"output","Test":"TestHarnessJourneys/a/fallback","Output":"    runner.go:12: journey cell duration: bogus\n"}`,
		`{"Action":"pass","Test":"TestHarnessJourneys/a/fallback","Elapsed":2}`,
		`{"Action":"run","Test":"TestHarnessJourneys/a/latest"}`,
		`{"Action":"output","Test":"TestHarnessJourneys/a/latest","Output":"    runner.go:12: journey cell duration: 1s\n"}`,
		`{"Action":"output","Test":"TestHarnessJourneys/a/latest","Output":"    runner.go:13: journey cell duration: 750ms\n"}`,
		`{"Action":"pass","Test":"TestHarnessJourneys/a/latest","Elapsed":999}`,
		`{"Action":"run","Test":"TestHarnessJourneys/a/pending"}`,
		`{"Action":"output","Test":"TestHarnessJourneys/a/pending","Output":"    runner.go:12: journey cell duration: 1s\n"}`,
	}...)

	var durations []string
	for _, cell := range report.Cells {
		durations = append(durations, cell.Duration)
	}
	if diff := cmp.Diff([]string{"2s", "750ms", "-", "4s"}, durations); diff != "" {
		t.Errorf("durations mismatch (-want +got):\n%s", diff)
	}
}

// TestCellElapsedUsesTheLastUsableOutputLine pins the backward scan: only
// output events supply the duration, a line without the marker or one that
// does not parse is skipped, and the verdict's elapsed time is the fallback
// when nothing parses.
func TestCellElapsedUsesTheLastUsableOutputLine(t *testing.T) {
	t.Parallel()
	elapsed := 5.0
	verdict := event{Action: actionPass, Elapsed: &elapsed}
	events := []event{
		{Action: actionOutput, Output: "    runner.go:12: journey cell duration: 3s\n"},
		{Action: actionOutput, Output: "    runner.go:13: journey cell duration: bogus\n"},
		{Action: actionOutput, Output: "    runner.go:14: an ordinary line\n"},
		{Action: actionPass, Output: "    runner.go:15: journey cell duration: 99s\n"},
	}
	got := cellElapsed(events, verdict)
	if got == nil || *got != 3 {
		t.Errorf("cellElapsed = %v, want 3s from the last output line that parses", got)
	}
}

func TestParseBuildTimings(t *testing.T) {
	t.Parallel()
	report := parseStream(t, []string{
		`{"Action":"output","Test":"TestHarnessJourneys","Output":"    launcher.go:259: prebuilt codex image for project codex in 1m2s\n"}`,
		`{"Action":"output","Test":"TestHarnessJourneys","Output":"    launcher.go:259: prebuilt opencode2 image for project opencode2-selected in 21.133s\n"}`,
		`{"Action":"output","Test":"TestHarnessJourneys","Output":"    launcher.go:259: prebuilt opencode2 image for project opencode2 in 5s\n"}`,
		`{"Action":"output","Test":"TestHarnessJourneys/a/b","Output":"    launcher.go:259: prebuilt cell image for project ignored in 5s\n"}`,
		`{"Action":"output","Test":"TestHarnessJourneys","Output":"    journeys_msb_test.go:88: first journey cell started 2m3s after suite start\n"}`,
		`{"Action":"pass","Test":"TestHarnessJourneys/a/b","Elapsed":1}`,
	}...)

	wantBuilds := []Build{
		{Agent: "codex", Project: "codex", Duration: "1m2s"},
		{Agent: "opencode2", Project: "opencode2", Duration: "5s"},
		{Agent: "opencode2", Project: "opencode2-selected", Duration: "21.133s"},
	}
	if diff := cmp.Diff(wantBuilds, report.Builds); diff != "" {
		t.Errorf("builds mismatch (-want +got):\n%s", diff)
	}
	if report.FirstCell != "2m3s" {
		t.Errorf("FirstCell = %q, want 2m3s", report.FirstCell)
	}
}

// TestParseIgnoresTimingsOnNonOutputEvents pins the timing collector to output
// events: a run or verdict event on the suite root carries no timing even when
// its output quotes a timing line.
func TestParseIgnoresTimingsOnNonOutputEvents(t *testing.T) {
	t.Parallel()
	report := parseStream(t, []string{
		`{"Action":"run","Test":"TestHarnessJourneys","Output":"prebuilt ghost image for project nowhere in 9s\n"}`,
		`{"Action":"pass","Test":"TestHarnessJourneys","Output":"first journey cell started 9s after suite start\n"}`,
		`{"Action":"output","Test":"TestHarnessJourneys","Output":"prebuilt codex image for project codex in 1m2s\n"}`,
		`{"Action":"output","Test":"TestHarnessJourneys","Output":"first journey cell started 2m3s after suite start\n"}`,
	}...)
	wantBuilds := []Build{{Agent: "codex", Project: "codex", Duration: "1m2s"}}
	if diff := cmp.Diff(wantBuilds, report.Builds); diff != "" {
		t.Errorf("builds mismatch (-want +got):\n%s", diff)
	}
	if report.FirstCell != "2m3s" {
		t.Errorf("FirstCell = %q, want 2m3s", report.FirstCell)
	}
}

// TestParseSortsBuildsByAgentThenProject pins both sort keys: the agent decides
// first even when the project order disagrees, and equal agents tiebreak by
// project.
func TestParseSortsBuildsByAgentThenProject(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		lines []string
		want  []Build
	}{
		{
			name: "agent order beats project order",
			lines: []string{
				`{"Action":"output","Test":"TestHarnessJourneys","Output":"prebuilt zed image for project aaa in 1s\n"}`,
				`{"Action":"output","Test":"TestHarnessJourneys","Output":"prebuilt alpha image for project zzz in 2s\n"}`,
			},
			want: []Build{
				{Agent: "alpha", Project: "zzz", Duration: "2s"},
				{Agent: "zed", Project: "aaa", Duration: "1s"},
			},
		},
		{
			name: "equal agents tiebreak by project",
			lines: []string{
				`{"Action":"output","Test":"TestHarnessJourneys","Output":"prebuilt alpha image for project zzz in 2s\n"}`,
				`{"Action":"output","Test":"TestHarnessJourneys","Output":"prebuilt alpha image for project aaa in 1s\n"}`,
			},
			want: []Build{
				{Agent: "alpha", Project: "aaa", Duration: "1s"},
				{Agent: "alpha", Project: "zzz", Duration: "2s"},
			},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			report := parseStream(t, testCase.lines...)
			if diff := cmp.Diff(testCase.want, report.Builds); diff != "" {
				t.Errorf("builds mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestParseReadError(t *testing.T) {
	t.Parallel()
	_, err := Parse(&failingReader{})
	if err == nil {
		t.Fatal("expected read error")
	}
	if !strings.Contains(err.Error(), "read stream: read failed") {
		t.Errorf("error = %q", err.Error())
	}
}

func TestParseSkipsBlankLinesAndRejectsNonCellRoots(t *testing.T) {
	t.Parallel()
	report := parseStream(t, []string{
		"",
		"   ",
		`{"Action":"pass","Test":"OtherRoot/a/b","Elapsed":1}`,
		`{"Action":"pass","Test":"TestHarnessJourneys/a/b","Elapsed":1}`,
		`{"Action":"pass","Elapsed":2}`,
	}...)
	if len(report.Cells) != 1 || report.Cells[0].Journey != "a" || report.Cells[0].Harness != "b" {
		t.Fatalf("cells = %+v, want only the TestHarnessJourneys cell", report.Cells)
	}
}

func TestParseBodySelection(t *testing.T) {
	t.Parallel()
	// Error outputs win over log outputs and strip the Go file/line prefix.
	withError := parseStream(t, []string{
		`{"Action":"output","Test":"TestHarnessJourneys/a/b","Output":"log line\n"}`,
		`{"Action":"output","Test":"TestHarnessJourneys/a/b","Output":"    runner.go:78: error line\n","OutputType":"error"}`,
		`{"Action":"output","Test":"TestHarnessJourneys/a/b","Output":"    continued.go:9: more\n","OutputType":"error-continue"}`,
		`{"Action":"pass","Test":"TestHarnessJourneys/a/b","Elapsed":1}`,
	}...)
	if withError.Cells[0].Body != "error line\nmore\n" {
		t.Errorf("body = %q", withError.Cells[0].Body)
	}
	// Without error outputs, take the last 12 log outputs (prefix stripped).
	lines := []string{}
	for index := range 14 {
		lines = append(
			lines,
			`{"Action":"output","Test":"TestHarnessJourneys/a/b","Output":"    runner.go:`+string(
				rune('0'+index%10),
			)+`: line `+string(
				rune('a'+index),
			)+`\n"}`,
		)
	}
	lines = append(lines, `{"Action":"pass","Test":"TestHarnessJourneys/a/b","Elapsed":1}`)
	lastLog := parseStream(t, lines...)
	if want := "line c\nline d\nline e\nline f\nline g\nline h\nline i\nline j\nline k\nline l\nline m\nline n\n"; lastLog.Cells[0].Body != want {
		t.Errorf("last-12 body = %q, want %q", lastLog.Cells[0].Body, want)
	}

	// Exactly one over the cap: only the last 12 of 13 log lines remain.
	boundaryLines := []string{}
	for index := range 13 {
		boundaryLines = append(
			boundaryLines,
			`{"Action":"output","Test":"TestHarnessJourneys/a/b","Output":"    runner.go:1: line `+
				string(rune('a'+index))+`\n"}`,
		)
	}
	boundaryLines = append(boundaryLines, `{"Action":"pass","Test":"TestHarnessJourneys/a/b","Elapsed":1}`)
	boundaryLog := parseStream(t, boundaryLines...)
	if want := "line b\nline c\nline d\nline e\nline f\nline g\nline h\nline i\nline j\nline k\nline l\nline m\n"; boundaryLog.Cells[0].Body != want {
		t.Errorf("13-line body = %q, want %q", boundaryLog.Cells[0].Body, want)
	}
}

func TestParseBodyOnlyLogOutputs(t *testing.T) {
	t.Parallel()
	outputType := "other"
	if got := body([]event{{Action: "output", Output: "ignored\n", OutputType: &outputType}}); got != "" {
		t.Errorf("non-log output body = %q, want empty", got)
	}
}

func TestParseDetailIgnoresNonOutputEvents(t *testing.T) {
	t.Parallel()
	report := parseStream(t, []string{
		`{"Action":"output","Test":"TestHarnessJourneys/a/b","Output":"    runner.go:1: journey \"a\": real\n"}`,
		`{"Action":"run","Test":"TestHarnessJourneys/a/b","Output":"journey \"a\": bogus\n"}`,
		`{"Action":"pass","Test":"TestHarnessJourneys/a/b","Elapsed":1}`,
	}...)
	if report.Cells[0].Detail != "real" {
		t.Errorf("detail = %q, want real", report.Cells[0].Detail)
	}
}

func TestParsePackageVerdictAtFirstEvent(t *testing.T) {
	t.Parallel()
	report := parseStream(t, `{"Action":"pass","Elapsed":1}`)
	if report.Incomplete {
		t.Error("a package verdict at index 0 is still a package verdict")
	}
	if report.Suite.Action != "pass" {
		t.Errorf("suite action = %q, want pass", report.Suite.Action)
	}
}

func TestParseSuiteVerdictAtFirstEvent(t *testing.T) {
	t.Parallel()
	suiteOnly := parseStream(t, `{"Action":"pass","Test":"TestHarnessJourneys","Elapsed":5}`)
	if suiteOnly.Suite.Action != "pass" {
		t.Errorf("suite action = %q, want pass", suiteOnly.Suite.Action)
	}
	if suiteOnly.Wall == nil || *suiteOnly.Wall != 5 {
		t.Errorf("wall = %v, want 5 from the suite pass", suiteOnly.Wall)
	}

	suiteFirst := parseStream(t, []string{
		`{"Action":"fail","Test":"TestHarnessJourneys","Elapsed":2}`,
		`{"Action":"fail","Elapsed":3}`,
	}...)
	if suiteFirst.Incomplete {
		t.Error("a suite verdict at index 0 explains the package failure")
	}
}

func TestParseWallFromPackageAfterRootWithoutElapsed(t *testing.T) {
	t.Parallel()
	report := parseStream(t, []string{
		`{"Action":"pass","Test":"TestHarnessJourneys"}`,
		`{"Action":"pass","Elapsed":3}`,
	}...)
	if report.Wall == nil || *report.Wall != 3 {
		t.Errorf("wall = %v, want 3 from the package verdict", report.Wall)
	}
}

func TestParseNoWallWhenPackageHasNoElapsed(t *testing.T) {
	t.Parallel()
	report := parseStream(t, `{"Action":"pass"}`)
	if report.Wall != nil || report.WallText != "-" {
		t.Errorf("wall = %v (%q), want nil/-", report.Wall, report.WallText)
	}
}

func TestParseIgnoresInitialSentinelInWall(t *testing.T) {
	t.Parallel()
	report := parseStream(t, []string{
		`{"Action":"output","Output":"first","Elapsed":99}`,
		`{"Action":"fail","Elapsed":5}`,
	}...)
	if report.Wall == nil || *report.Wall != 5 {
		t.Errorf("wall = %v, want 5 from the package verdict", report.Wall)
	}
}

func TestParseVerdictsAndWall(t *testing.T) {
	t.Parallel()
	report := parseStream(t, []string{
		`{"Action":"build-output","ImportPath":"pkg","Output":"build one\n"}`,
		`{"Action":"build-output","ImportPath":"pkg","Output":"build two\n"}`,
		`{"Action":"output","Package":"pkg","Output":"    pkg.go:1: package output\n","OutputType":"log"}`,
		`{"Action":"output","Test":"TestHarnessJourneys","Output":"    suite.go:2: suite output\n","OutputType":"log"}`,
		`{"Action":"run","Test":"TestHarnessJourneys/a/b"}`,
		`{"Action":"pass","Test":"TestHarnessJourneys/a/b","Elapsed":1}`,
		`{"Action":"pass","Test":"TestHarnessJourneys","Elapsed":5}`,
		`{"Action":"pass","Elapsed":6}`,
		`{"Action":"fail","Test":"TestHarnessJourneys","Elapsed":7}`,
	}...)
	if len(report.BuildOutput) != 2 || report.BuildOutput[0] != "build one\n" ||
		report.BuildOutput[1] != "build two\n" {
		t.Errorf("build output = %q", report.BuildOutput)
	}
	if report.Suite.Action != "pass" {
		t.Errorf("suite action = %q, want package pass", report.Suite.Action)
	}
	if report.Suite.Body != "package output\nsuite output\n" {
		t.Errorf("suite body = %q", report.Suite.Body)
	}
	if report.Wall == nil || *report.Wall != 7 || report.WallText != "7s" {
		t.Errorf("wall = %v (%q), want 7s from root fail", report.Wall, report.WallText)
	}
	if report.Incomplete {
		t.Errorf("report unexpectedly incomplete")
	}

	// Suite action falls back to the suite verdict, then none; wall falls back to package.
	fallback := parseStream(t, []string{
		`{"Action":"skip","Test":"TestHarnessJourneys"}`,
		`{"Action":"skip","Test":"TestHarnessJourneys"}`,
	}...)
	if fallback.Suite.Action != "skip" {
		t.Errorf("suite action fallback = %q, want skip", fallback.Suite.Action)
	}
	if fallback.Wall != nil {
		t.Errorf("suite skip is not a wall source: wall = %v", fallback.Wall)
	}
	packageOnly := parseStream(t, `{"Action":"fail","Elapsed":3}`)
	if packageOnly.Wall == nil || *packageOnly.Wall != 3 {
		t.Errorf("wall fallback = %v, want 3", packageOnly.Wall)
	}
	if packageOnly.Suite.Action != "fail" {
		t.Errorf("suite action = %q, want fail", packageOnly.Suite.Action)
	}
	none := parseStream(t, `{"Action":"start"}`)
	if none.Suite.Action != "none" {
		t.Errorf("suite action = %q, want none", none.Suite.Action)
	}
	if none.Wall != nil || none.WallText != "-" {
		t.Errorf("wall = %v (%q), want nil/-", none.Wall, none.WallText)
	}
	if !none.Incomplete {
		t.Errorf("no package verdict must be incomplete")
	}
}

func TestParseIncomplete(t *testing.T) {
	t.Parallel()
	pending := parseStream(t, []string{
		`{"Action":"run","Test":"TestHarnessJourneys/a/b"}`,
		`{"Action":"pass","Elapsed":1}`,
	}...)
	if !pending.Incomplete {
		t.Errorf("pending cell must be incomplete")
	}
	packageFailNoSuite := parseStream(t, []string{
		`{"Action":"fail","Test":"TestHarnessJourneys/a/b","Elapsed":1}`,
		`{"Action":"fail","Elapsed":2}`,
	}...)
	if !packageFailNoSuite.Incomplete {
		t.Errorf("package fail with no suite verdict must be incomplete")
	}
	packageFailWithSuite := parseStream(t, []string{
		`{"Action":"fail","Test":"TestHarnessJourneys/a/b","Elapsed":1}`,
		`{"Action":"fail","Test":"TestHarnessJourneys","Elapsed":2}`,
		`{"Action":"fail","Elapsed":3}`,
	}...)
	if packageFailWithSuite.Incomplete {
		t.Errorf("package fail with suite fail is complete")
	}
	buildFailure := parseStream(t, []string{
		`{"Action":"build-output","Output":"does not compile\n"}`,
		`{"Action":"fail","Elapsed":0}`,
	}...)
	if buildFailure.Incomplete {
		t.Errorf("build failure explains itself, not incomplete")
	}
}

func TestParseMalformedLine(t *testing.T) {
	t.Parallel()
	_, err := Parse(strings.NewReader("{\"Action\":\"start\"}\nnot json\n"))
	if err == nil {
		t.Fatal("expected error for malformed JSON line")
	}
	if !strings.Contains(err.Error(), "line 2:") || !strings.Contains(err.Error(), "not json") {
		t.Errorf("error = %q, want line number and content", err.Error())
	}

	decoded, ok, decodeErr := decodeLine("not json", 1)
	if decodeErr == nil {
		t.Fatal("expected decode error")
	}
	if ok || decoded != (event{}) {
		t.Errorf("decodeLine = (%+v, %v), want zero event and false", decoded, ok)
	}
	if _, ok := errors.AsType[*json.SyntaxError](decodeErr); !ok {
		t.Errorf("decode error = %v, want wrapped *json.SyntaxError", decodeErr)
	}
}

func TestParseMalformedLineTruncatesContext(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		length  int
		context string
	}{
		{"at limit", 200, strings.Repeat("x", 200)},
		{"over limit", 201, strings.Repeat("x", 200) + "..."},
	}
	for _, testCase := range cases {
		_, err := Parse(strings.NewReader(strings.Repeat("x", testCase.length)))
		if err == nil {
			t.Fatalf("%s: expected parse error", testCase.name)
		}
		wantSuffix := ": " + testCase.context
		if !strings.HasSuffix(err.Error(), wantSuffix) {
			t.Errorf("%s: error = %q, want suffix %q", testCase.name, err.Error(), wantSuffix)
		}
	}
}

func TestParseLongLine(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 70*1024)
	report := parseStream(t, []string{
		`{"Action":"output","Test":"TestHarnessJourneys/a/b","Output":"` + long + `\n"}`,
		`{"Action":"pass","Test":"TestHarnessJourneys/a/b","Elapsed":1}`,
		`{"Action":"pass","Elapsed":1}`,
	}...)
	if len(report.Cells) != 1 || len(report.Cells[0].Body) != len(long)+1 {
		t.Fatalf("long line body length = %d, want %d", len(report.Cells[0].Body), len(long)+1)
	}
}

func TestParseSkipsSiblingTests(t *testing.T) {
	t.Parallel()
	report := parseStream(t, []string{
		`{"Action":"output","Test":"TestSibling","Output":"sibling failure\n","OutputType":"error"}`,
		`{"Action":"fail","Test":"TestSibling","Elapsed":1}`,
		`{"Action":"output","Test":"TestHarnessJourneys/a","Output":"journey-level\n","OutputType":"error"}`,
		`{"Action":"fail","Test":"TestHarnessJourneys/a","Elapsed":1}`,
		`{"Action":"pass","Test":"TestHarnessJourneys/a/b","Elapsed":1}`,
		`{"Action":"fail","Elapsed":2}`,
	}...)
	if len(report.Cells) != 1 || report.Cells[0].Journey != "a" || report.Cells[0].Harness != "b" {
		t.Fatalf("cells = %+v", report.Cells)
	}
	if !strings.Contains(report.Suite.Body, "sibling failure\n") ||
		!strings.Contains(report.Suite.Body, "journey-level\n") {
		t.Errorf("suite body = %q, want sibling and journey-level outputs", report.Suite.Body)
	}
}

func TestFormatDuration(t *testing.T) {
	t.Parallel()
	pointer := func(value float64) *float64 { return &value }
	cases := []struct {
		value *float64
		want  string
	}{
		{nil, "-"},
		{pointer(0), "0ms"},
		{pointer(0.0004), "0ms"},
		{pointer(0.0005), "1ms"},
		{pointer(0.9994), "999ms"},
		{pointer(0.9995), "1000ms"},
		{pointer(1), "1s"},
		{pointer(1.5), "2s"},
		{pointer(59.4), "59s"},
		{pointer(59.5), "60s"},
		{pointer(60), "1m 0s"},
		{pointer(61.2), "1m 1s"},
		{pointer(113), "1m 53s"},
		{pointer(3599.4), "59m 59s"},
		{pointer(3600), "1h 0m"},
		{pointer(3600.2), "1h 0m"},
		{pointer(3659), "1h 0m"},
		{pointer(7199), "1h 59m"},
		{pointer(7260), "2h 1m"},
	}
	for _, testCase := range cases {
		if got := formatDuration(testCase.value); got != testCase.want {
			t.Errorf("formatDuration(%v) = %q, want %q", testCase.value, got, testCase.want)
		}
	}
	if math.Round(0.5) != 1 {
		t.Fatal("math.Round sanity")
	}
}
