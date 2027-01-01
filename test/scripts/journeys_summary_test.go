package scripts

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/creack/pty"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

// TestJourneysSummary drives devtool journeys-summary over recorded
// test2json streams of the harness-journey suite: the streams are the ones
// `gotestsum --jsonfile` (or `go test -json`) writes, and the reports are what
// the msb workflow appends to the job summary and uploads as its HTML artifact.
// The cells are the suite's subtests, TestHarnessJourneys/<journey>/<harness>,
// so the fixtures carry the runner's own scenario, step and failure lines.
func TestJourneysSummary(t *testing.T) {
	t.Parallel()
	fixtures := filepath.Join(repositoryRoot(t), "test", "scripts", "testdata", "journeys-summary")
	// The child process opens its stream, which the test cache cannot see, so
	// each fixture is read here: a changed stream must invalidate this package's
	// cached result.
	fixture := func(name string) string {
		path := filepath.Join(fixtures, name)
		if _, err := os.ReadFile(path); err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		return path
	}

	t.Run("renders per journey, with the failing step and the skip reason", func(t *testing.T) {
		t.Parallel()

		result := RunDevtool(t, fixtures, nil, "journeys-summary", "--markdown", fixture("suite.jsonl"))

		assertStatus(t, result, 0)
		if result.Stdout != suiteReport {
			t.Errorf("report:\n%s\nwant:\n%s", result.Stdout, suiteReport)
		}
	})

	t.Run("marks a stream with no package verdict as interrupted", func(t *testing.T) {
		t.Parallel()

		result := RunDevtool(t, fixtures, nil, "journeys-summary", "--markdown", fixture("interrupted.jsonl"))

		assertStatus(t, result, 0)
		if result.Stdout != interruptedReport {
			t.Errorf("report:\n%s\nwant:\n%s", result.Stdout, interruptedReport)
		}
	})

	t.Run("reports a failed build instead of cells", func(t *testing.T) {
		t.Parallel()

		result := RunDevtool(t, fixtures, nil, "journeys-summary", "--markdown", fixture("build-failure.jsonl"))

		assertStatus(t, result, 0)
		if result.Stdout != buildFailureReport {
			t.Errorf("report:\n%s\nwant:\n%s", result.Stdout, buildFailureReport)
		}
	})

	t.Run("keeps a setup failure that no cell explains", func(t *testing.T) {
		t.Parallel()

		result := RunDevtool(t, fixtures, nil, "journeys-summary", "--markdown", fixture("suite-setup-failure.jsonl"))

		assertStatus(t, result, 0)
		if result.Stdout != setupFailureReport {
			t.Errorf("report:\n%s\nwant:\n%s", result.Stdout, setupFailureReport)
		}
	})

	t.Run("warns for a timed-out run whose cells have no verdict", func(t *testing.T) {
		t.Parallel()

		result := RunDevtool(t, fixtures, nil, "journeys-summary", "--markdown", fixture("suite-timeout.jsonl"))

		assertStatus(t, result, 0)
		if result.Stdout != suiteTimeoutReport {
			t.Errorf("report:\n%s\nwant:\n%s", result.Stdout, suiteTimeoutReport)
		}
	})

	t.Run("keeps a failing sibling test out of the cells", func(t *testing.T) {
		t.Parallel()

		result := RunDevtool(
			t,
			fixtures,
			nil,
			"journeys-summary",
			"--markdown",
			fixture("package-sibling-failure.jsonl"),
		)

		assertStatus(t, result, 0)
		if result.Stdout != packageSiblingFailureReport {
			t.Errorf("report:\n%s\nwant:\n%s", result.Stdout, packageSiblingFailureReport)
		}
	})

	t.Run("warns when the package failed but every cell passed", func(t *testing.T) {
		t.Parallel()

		result := RunDevtool(t, fixtures, nil, "journeys-summary", "--markdown", fixture("suite-cleanup-kill.jsonl"))

		assertStatus(t, result, 0)
		if result.Stdout != suiteCleanupKillReport {
			t.Errorf("report:\n%s\nwant:\n%s", result.Stdout, suiteCleanupKillReport)
		}
	})

	t.Run("keeps a package failure that has no suite verdict", func(t *testing.T) {
		t.Parallel()

		result := RunDevtool(t, fixtures, nil, "journeys-summary", "--markdown", fixture("suite-killed.jsonl"))

		assertStatus(t, result, 0)
		if result.Stdout != suiteKilledReport {
			t.Errorf("report:\n%s\nwant:\n%s", result.Stdout, suiteKilledReport)
		}
	})

	t.Run("renders a single selected cell from a recorded run", func(t *testing.T) {
		t.Parallel()

		result := RunDevtool(t, fixtures, nil, "journeys-summary", "--markdown", fixture("single-cell-run.jsonl"))

		assertStatus(t, result, 0)
		if result.Stdout != singleCellReport {
			t.Errorf("report:\n%s\nwant:\n%s", result.Stdout, singleCellReport)
		}
	})

	t.Run("reads the stream from stdin", func(t *testing.T) {
		t.Parallel()

		// The child's stdin is empty, so this also pins an empty stream's report.
		result := RunDevtool(t, fixtures, nil, "journeys-summary", "--markdown")

		assertStatus(t, result, 0)
		if result.Stdout != emptyReport {
			t.Errorf("report:\n%s\nwant:\n%s", result.Stdout, emptyReport)
		}
	})

	t.Run("fails on an unreadable stream", func(t *testing.T) {
		t.Parallel()

		result := RunDevtool(t, fixtures, nil, "journeys-summary", "missing.jsonl")

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "cannot read the stream")
	})

	t.Run("rejects an unknown flag and a second stream", func(t *testing.T) {
		t.Parallel()

		unknownFlag := RunDevtool(t, fixtures, nil, "journeys-summary", "--nope", "suite.jsonl")
		twoStreams := RunDevtool(t, fixtures, nil, "journeys-summary", "suite.jsonl", "interrupted.jsonl")
		htmlWithoutPath := RunDevtool(t, fixtures, nil, "journeys-summary", "--html")

		for name, result := range map[string]ScriptResult{
			"unknown flag":     unknownFlag,
			"two streams":      twoStreams,
			"html without arg": htmlWithoutPath,
		} {
			assertStatus(t, result, 2)
			assertContains(t, name+": stderr", result.Stderr, "usage:")
		}
	})

	t.Run("writes the self-contained HTML report", func(t *testing.T) {
		t.Parallel()

		reportPath := filepath.Join(t.TempDir(), "journeys-report.html")
		result := RunDevtool(t, fixtures, nil, "journeys-summary", "--html", reportPath, fixture("suite.jsonl"))

		assertStatus(t, result, 0)
		report, err := os.ReadFile(reportPath)
		if err != nil {
			t.Fatalf("read %s: %v", reportPath, err)
		}
		html := string(report)
		for _, want := range []string{
			"<!DOCTYPE html>",
			"<h2>uc1-learn-by-using</h2>",
			`<td class="result bad">❌ failed</td>`,
			"<details>",
			"6 cells: 2 passed, 2 failed, 2 skipped - 18m 13s",
			"set AGENTS_SANDBOX_JOURNEYS_SECRET_SPIKE=1 to run it: the host-gateway HTTPS route",
			"Rendered from the suite's test2json stream by devtool journeys-summary.",
		} {
			assertContains(t, "report", html, want)
		}
		// One file has to stand alone at an artifact URL: a linked stylesheet or
		// a script would be dropped there.
		for _, unwanted := range []string{"<script", "<link", "src="} {
			assertNotContains(t, "report", html, unwanted)
		}
		if !strings.HasSuffix(html, "</html>\n") {
			t.Errorf("report does not end with </html>: %q", html[len(html)-40:])
		}
	})

	t.Run("carries an outside note into both outputs", func(t *testing.T) {
		t.Parallel()

		const note = "attempt 2 wrote no stream (the suite did not start): this report is attempt 1, not the last attempt of the run."
		reportPath := filepath.Join(t.TempDir(), "journeys-report.html")
		result := RunDevtool(
			t,
			fixtures,
			nil,
			"journeys-summary",
			"--markdown",
			"--note",
			note,
			"--html",
			reportPath,
			fixture("single-cell-run.jsonl"),
		)

		assertStatus(t, result, 0)
		assertContains(t, "markdown", result.Stdout, "> ⚠️ "+note)
		report, err := os.ReadFile(reportPath)
		if err != nil {
			t.Fatalf("read %s: %v", reportPath, err)
		}
		assertContains(t, "html", string(report), `<p class="note">⚠️ `+note+`</p>`)
	})

	t.Run("writes the suite failure into the HTML report", func(t *testing.T) {
		t.Parallel()

		reportPath := filepath.Join(t.TempDir(), "journeys-report.html")
		result := RunDevtool(
			t,
			fixtures,
			nil,
			"journeys-summary",
			"--html",
			reportPath,
			fixture("suite-setup-failure.jsonl"),
		)

		assertStatus(t, result, 0)
		report, err := os.ReadFile(reportPath)
		if err != nil {
			t.Fatalf("read %s: %v", reportPath, err)
		}
		assertContains(t, "report", string(report), "The run failed outside the cells")
		assertContains(t, "report", string(report), "after suite-start sweep: sandboxes remain:")
	})

	t.Run("escapes the HTML failure body", func(t *testing.T) {
		t.Parallel()

		stream := filepath.Join(t.TempDir(), "stream.jsonl")
		events := []string{
			`{"Action":"run","Package":"journeys","Test":"TestHarnessJourneys/uc1/opencode2"}`,
			`{"Action":"output","Package":"journeys","Test":"TestHarnessJourneys/uc1/opencode2","Output":"    runner.go:78: journey \"uc1\": Then the reply shows: the stub sent <b> & \"quotes\"\n","OutputType":"error"}`,
			`{"Action":"fail","Package":"journeys","Test":"TestHarnessJourneys/uc1/opencode2","Elapsed":1}`,
			`{"Action":"fail","Package":"journeys","Elapsed":1}`,
		}
		if err := os.WriteFile(stream, []byte(strings.Join(events, "\n")+"\n"), 0o600); err != nil {
			t.Fatalf("write %s: %v", stream, err)
		}
		reportPath := filepath.Join(t.TempDir(), "journeys-report.html")

		result := RunDevtool(t, filepath.Dir(stream), nil, "journeys-summary", "--html", reportPath, stream)

		assertStatus(t, result, 0)
		report, err := os.ReadFile(reportPath)
		if err != nil {
			t.Fatalf("read %s: %v", reportPath, err)
		}
		assertContains(t, "report", string(report), "the stub sent &lt;b&gt; &amp; &quot;quotes&quot;")
		assertNotContains(t, "report", string(report), "<b>")
	})

	t.Run("non-terminal stdout gets the compact summary", func(t *testing.T) {
		t.Parallel()

		for _, testCase := range []struct {
			name     string
			fixture  string
			expected string
		}{
			{
				name:    "suite",
				fixture: "suite.jsonl",
				expected: "journeys: 6 cells: 2 passed, 2 failed, 2 skipped in 18m 13s\n" +
					"journeys: fail harness-login/codex: Then the authorization link reaches the fake browser\n" +
					"journeys: fail uc1-learn-by-using/oh-my-pi: Then the learned scope holds the key\n",
			},
			{
				name:    "single cell",
				fixture: "single-cell-run.jsonl",
				expected: "journeys: 1 cell: 1 passed, 0 failed, 0 skipped in 34s\n" +
					"journeys: build opencode2 image for project opencode2 in 21.133s\n",
			},
			{
				name:    "interrupted",
				fixture: "interrupted.jsonl",
				expected: "journeys: 5 cells: 2 passed, 1 failed, 1 skipped, 1 no result\n" +
					"journeys: warning: the suite did not report a complete result\n" +
					"journeys: no result harness-login/opencode2\n" +
					"journeys: fail uc1-learn-by-using/oh-my-pi: Then the learned scope holds the key\n",
			},
			{
				name:    "build failure",
				fixture: "build-failure.jsonl",
				expected: "journeys: no journey cell ran\n" +
					"journeys: the suite did not build:\n" +
					"# github.com/inoio/agents-sandbox/test/msb/journeys [journeys.test]\n" +
					"./runner.go:96:2: undefined: sessionTailOnExit\n",
			},
			{
				name:    "setup failure",
				fixture: "suite-setup-failure.jsonl",
				expected: "journeys: no journey cell ran\n" +
					"journeys: the run failed outside the cells\n",
			},
			{
				name:    "timeout",
				fixture: "suite-timeout.jsonl",
				expected: "journeys: 1 cell: 0 passed, 0 failed, 0 skipped, 1 no result in 1h 0m\n" +
					"journeys: warning: the suite did not report a complete result\n" +
					"journeys: no result core-session/opencode2\n",
			},
			{
				name:    "package sibling failure",
				fixture: "package-sibling-failure.jsonl",
				expected: "journeys: 1 cell: 1 passed, 0 failed, 0 skipped in 5s\n" +
					"journeys: the run failed outside the cells\n",
			},
			{
				name:    "cleanup kill",
				fixture: "suite-cleanup-kill.jsonl",
				expected: "journeys: 1 cell: 1 passed, 0 failed, 0 skipped in 1m 1s\n" +
					"journeys: warning: the suite did not report a complete result\n",
			},
			{
				name:    "suite killed",
				fixture: "suite-killed.jsonl",
				expected: "journeys: no journey cell ran\n" +
					"journeys: warning: the suite did not report a complete result\n" +
					"journeys: the run failed outside the cells\n",
			},
		} {
			t.Run(testCase.name, func(t *testing.T) {
				t.Parallel()
				result := RunDevtool(t, fixtures, nil, "journeys-summary", fixture(testCase.fixture))

				assertStatus(t, result, 0)
				if result.Stdout != testCase.expected {
					t.Errorf("summary:\n%s\nwant:\n%s", result.Stdout, testCase.expected)
				}
			})
		}
	})

	t.Run("summary carries the note warning", func(t *testing.T) {
		t.Parallel()
		const note = "attempt 2 wrote no stream."
		result := RunDevtool(t, fixtures, nil, "journeys-summary", "--note", note, fixture("single-cell-run.jsonl"))

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "journeys: warning: "+note+"\n")
	})

	t.Run("terminal stdout gets the full markdown report by default", func(t *testing.T) {
		t.Parallel()
		stdout, status := runJourneysSummaryTTY(t, fixtures, fixture("suite.jsonl"))

		if status != 0 {
			t.Fatalf("status = %d, want 0", status)
		}
		if stdout != suiteReport {
			t.Errorf("report:\n%s\nwant:\n%s", stdout, suiteReport)
		}
	})

	t.Run("help names the command", func(t *testing.T) {
		t.Parallel()
		commandHelp := RunDevtool(t, fixtures, nil, "journeys-summary", "--help")
		assertStatus(t, commandHelp, 0)
		assertContains(t, "stdout", commandHelp.Stdout, "devtool journeys-summary")
		assertContains(t, "stdout", commandHelp.Stdout, "Usage:")
		if commandHelp.Stderr != "" {
			t.Errorf("stderr = %q, want empty", commandHelp.Stderr)
		}
		rootHelp := RunDevtool(t, fixtures, nil, "--help")
		assertStatus(t, rootHelp, 0)
		assertContains(t, "stdout", rootHelp.Stdout, "journeys-summary")
	})

	t.Run("malformed stream is an operational error", func(t *testing.T) {
		t.Parallel()
		stream := filepath.Join(t.TempDir(), "malformed.jsonl")
		if err := os.WriteFile(stream, []byte("not json\n"), 0o600); err != nil {
			t.Fatalf("write %s: %v", stream, err)
		}
		result := RunDevtool(t, filepath.Dir(stream), nil, "journeys-summary", stream)
		if result.Status == 0 {
			t.Fatalf("status = 0, want non-zero")
		}
		assertContains(t, "stderr", result.Stderr, "line 1")
		assertNotContains(t, "stderr", result.Stderr, "usage:")
	})
}

// runJourneysSummaryTTY runs devtool journeys-summary with stdout attached to a
// pty, so the command's terminal check sees a TTY rather than a pipe.
func runJourneysSummaryTTY(t *testing.T, dir string, args ...string) (string, int) {
	t.Helper()
	trackDevtoolInputs(t, repositoryRoot(t))
	master, slave, err := pty.Open()
	if err != nil {
		t.Skipf("no pty available: %v", err)
	}
	defer func() { _ = master.Close() }()
	cmd := exec.CommandContext(
		context.Background(),
		devtoolBinary(t),
		append([]string{"journeys-summary"}, args...)...,
	)
	cmd.Dir = dir
	cmd.Env = withRaceExitSleepDisabled(
		overlayEnvironment(testutil.GitIsolationEnvironment(os.Environ()), isolatedConfigOverlay(nil)),
	) //testenv:allow devtool runs against the same isolated environment as RunDevtool
	cmd.Stdout = slave
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		_ = slave.Close()
		t.Fatalf("start devtool journeys-summary: %v", err)
	}
	_ = slave.Close()
	out, readErr := io.ReadAll(master)
	waitErr := cmd.Wait()
	if readErr != nil && !errors.Is(readErr, syscall.EIO) {
		t.Fatalf("read pty: %v (stderr: %s)", readErr, stderr.String())
	}
	status := 0
	if cmd.ProcessState != nil {
		status = cmd.ProcessState.ExitCode()
	}
	if waitErr != nil && status == 0 {
		t.Fatalf("wait devtool journeys-summary: %v (stderr: %s)", waitErr, stderr.String())
	}
	return strings.ReplaceAll(string(out), "\r\n", "\n"), status
}

// suiteReport is the markdown for suite.jsonl: a complete stream with a pass, a
// failed check, a skip, and the opt-in journey whose skip reason carries a colon
// (so the whole reason has to survive into the detail column).
const suiteReport = `## Harness journeys

**6 cells: 2 passed, 2 failed, 2 skipped** in 18m 13s


### core-session

| Harness | Result | Duration | Detail |
| --- | --- | --- | --- |
| claude-code | ⏭️ skipped | 250ms | learn mode on this harness waits for the product |
| opencode2 | ✅ passed | 12m 2s |  |

### harness-login

| Harness | Result | Duration | Detail |
| --- | --- | --- | --- |
| codex | ❌ failed | 46s | Then the authorization link reaches the fake browser |

### secret-substitution-spike

| Harness | Result | Duration | Detail |
| --- | --- | --- | --- |
| opencode2 | ⏭️ skipped | 350ms | set AGENTS_SANDBOX_JOURNEYS_SECRET_SPIKE=1 to run it: the host-gateway HTTPS route completes turns but delivers the unchanged secret placeholder; see #794 |

### uc1-learn-by-using

| Harness | Result | Duration | Detail |
| --- | --- | --- | --- |
| oh-my-pi | ❌ failed | 3m 22s | Then the learned scope holds the key |
| opencode2 | ✅ passed | 2m 3s |  |

### Failures


<details>
<summary><b>harness-login / codex</b> - Then the authorization link reaches the fake browser</summary>

~~~~
journey "harness-login": Then the authorization link reaches the fake browser: the opener recorded no link
    launcher session 1 of 1 (active) output:
    no xdg-open on PATH
~~~~

</details>

<details>
<summary><b>uc1-learn-by-using / oh-my-pi</b> - Then the learned scope holds the key</summary>

~~~~
journey "uc1-learn-by-using": Then the learned scope holds the key: the scope has no placeholder
    launcher session 2 of 2 (active) output:
    2026-12-12 02:10:11 WARN learn: no managed config layer
    stub-reply-1 shown
~~~~

</details>
`

// singleCellReport is the markdown for single-cell-run.jsonl: a recorded run of
// one selected cell, which is also the only form with a singular count.
const singleCellReport = `## Harness journeys

**1 cell: 1 passed, 0 failed, 0 skipped** in 34s


### Build timings

| Harness | Project | Duration |
| --- | --- | --- |
| opencode2 | opencode2 | 21.133s |


### uc1-learn-by-using

| Harness | Result | Duration | Detail |
| --- | --- | --- | --- |
| opencode2 | ✅ passed | 9s |  |
`

// interruptedReport is the markdown for interrupted.jsonl: the stream ends
// mid-journey, so the suite has no verdict and the last cell none either.
const interruptedReport = `## Harness journeys

**5 cells: 2 passed, 1 failed, 1 skipped, 1 with no result**


> ⚠️ The suite did not report a complete result (an interrupted or timed-out run), so the report may be missing what came after.


### core-session

| Harness | Result | Duration | Detail |
| --- | --- | --- | --- |
| claude-code | ⏭️ skipped | 250ms | learn mode on this harness waits for the product |
| opencode2 | ✅ passed | 12m 2s |  |

### harness-login

| Harness | Result | Duration | Detail |
| --- | --- | --- | --- |
| opencode2 | ⚠️ no result | - |  |

### uc1-learn-by-using

| Harness | Result | Duration | Detail |
| --- | --- | --- | --- |
| oh-my-pi | ❌ failed | 3m 22s | Then the learned scope holds the key |
| opencode2 | ✅ passed | 2m 3s |  |

### Failures


<details>
<summary><b>harness-login / opencode2</b> - ⚠️ no result</summary>

~~~~
Scenario: harness-login (opencode2)
  Given the fake host opener is first on PATH
~~~~

</details>

<details>
<summary><b>uc1-learn-by-using / oh-my-pi</b> - Then the learned scope holds the key</summary>

~~~~
journey "uc1-learn-by-using": Then the learned scope holds the key: the scope has no placeholder
    launcher session 2 of 2 (active) output:
    2026-12-12 02:10:11 WARN learn: no managed config layer
    stub-reply-1 shown
~~~~

</details>
`

// buildFailureReport is the markdown for build-failure.jsonl: the suite binary
// never ran, so the compiler output is the whole report.
const buildFailureReport = `## Harness journeys

**No journey cell ran**


The suite did not build:

~~~~
# github.com/inoio/agents-sandbox/test/msb/journeys [journeys.test]
./runner.go:96:2: undefined: sessionTailOnExit
~~~~

`

// setupFailureReport is the markdown for suite-setup-failure.jsonl: the suite
// failed before any cell started, so its own diagnostic is the report.
const setupFailureReport = `## Harness journeys

**No journey cell ran**


### The run failed outside the cells

<details>
<summary>The package or the suite reported the failure, not a journey cell</summary>

~~~~
after suite-start sweep: sandboxes remain:
    opencode2-1a2b3c
~~~~

</details>
`

// suiteTimeoutReport is the markdown for suite-timeout.jsonl: `go test -timeout`
// kills the running cell, so the package fails while the cell and the suite root
// have no verdict at all — the case that used to render without any warning.
const suiteTimeoutReport = `## Harness journeys

**1 cell: 0 passed, 0 failed, 0 skipped, 1 with no result** in 1h 0m


> ⚠️ The suite did not report a complete result (an interrupted or timed-out run), so the report may be missing what came after.


### core-session

| Harness | Result | Duration | Detail |
| --- | --- | --- | --- |
| opencode2 | ⚠️ no result | - |  |

### Failures


<details>
<summary><b>core-session / opencode2</b> - ⚠️ no result</summary>

~~~~
Scenario: core-session (opencode2)
  Given the launcher env file is seeded
Given the launcher env file is seeded (1.2s)
panic: test timed out after 60m0s
running tests:
	TestHarnessJourneys (60m0s)
	TestHarnessJourneys/core-session (59m58s)
~~~~

</details>
`

// packageSiblingFailureReport is the markdown for package-sibling-failure.jsonl:
// the target ran the whole package (no JOURNEY/HARNESS), so a sibling test failed
// while every journey cell passed — the sibling carries the diagnostic.
const packageSiblingFailureReport = `## Harness journeys

**1 cell: 1 passed, 0 failed, 0 skipped** in 5s


### The run failed outside the cells

<details>
<summary>The package or the suite reported the failure, not a journey cell</summary>

~~~~
JOURNEYS.md is stale; regenerate it: go test -run TestJourneyCatalogueIsCurrent -args -update-catalogue
~~~~

</details>

### core-session

| Harness | Result | Duration | Detail |
| --- | --- | --- | --- |
| opencode2 | ✅ passed | 5s |  |
`

// suiteCleanupKillReport is the markdown for suite-cleanup-kill.jsonl: every
// cell passed and the package failed while the suite never reported its own
// verdict (a kill during the root test's cleanup), so the run is incomplete even
// though no cell explains it.
const suiteCleanupKillReport = `## Harness journeys

**1 cell: 1 passed, 0 failed, 0 skipped** in 1m 1s


> ⚠️ The suite did not report a complete result (an interrupted or timed-out run), so the report may be missing what came after.


### core-session

| Harness | Result | Duration | Detail |
| --- | --- | --- | --- |
| opencode2 | ✅ passed | 1m 0s |  |
`

// suiteKilledReport is the markdown for suite-killed.jsonl: the test binary was
// killed before any subtest reported, so only the package's own verdict and
// output explain the run.
const suiteKilledReport = `## Harness journeys

**No journey cell ran**


> ⚠️ The suite did not report a complete result (an interrupted or timed-out run), so the report may be missing what came after.


### The run failed outside the cells

<details>
<summary>The package or the suite reported the failure, not a journey cell</summary>

~~~~
signal: killed
~~~~

</details>
`

// emptyReport is the markdown for a stream with no events at all.
const emptyReport = `## Harness journeys

**No journey cell ran**


> ⚠️ The suite did not report a complete result (an interrupted or timed-out run), so the report may be missing what came after.

`
