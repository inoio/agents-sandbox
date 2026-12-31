package scripts

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

// checkStubSource is the fixture `make` scripts/check.sh invokes: it records the
// target's start/end order markers when STUB_ORDER is set (sleeping so an
// overlapping pool is observable), waits while the control file
// $STUB_DIR/wait-<target> exists (so a test can hold a target running until the
// runner reports something), burns at least 1.5 s of its own CPU time
// when STUB_CPU is set (so the runner's whole-second CPU capture reads at
// least 1 however loaded the host is, rather than a flat 0),
// prints a stdout and a stderr marker, and exits non-zero when the control file
// $STUB_DIR/fail-<target> exists. Anything before the target name is a flag; the
// last argument is the target.
const checkStubSource = `#!/usr/bin/env bash
set -euo pipefail
target=""
for arg in "$@"; do target="$arg"; done
if [[ "${STUB_ORDER:-0}" == 1 ]]; then
  printf 'start %s\n' "$target" >>"$STUB_DIR/order"
  sleep 0.3
fi
if [[ -f "$STUB_DIR/wait-$target" ]]; then
  while [[ -f "$STUB_DIR/wait-$target" ]]; do sleep 0.05; done
fi
if [[ "${STUB_CPU:-0}" == 1 ]]; then
  # Burn until this shell's own CPU time (user+system, from the times builtin,
  # printed as 0m1.234s with the locale's decimal separator) reaches 1.5 s, so
  # the runner's whole-second figure reads at least 1 however loaded the host
  # is: 1.5 s leaves headroom over its rounding and over a comma-separated
  # figure that awk truncates. A wall-clock bound keeps a stalled host from
  # hanging. Each measurement runs in this shell, never in $(...), whose
  # subshell would report its own, freshly zeroed times.
  burn_cpu() {
    local burned=0 limit=$((SECONDS + 60)) i user sys
    add_ms() { local m=${1%%m*} r=${1#*m}; r=${r%s}; r=${r/,/.}; burned=$((burned + 10#$m * 60000 + 10#${r%.*} * 1000 + 10#${r#*.})); }
    while ((burned < 1500 && SECONDS < limit)); do
      for ((i = 0; i < 200000; i++)); do :; done
      times >"$STUB_DIR/times.$target"
      read -r user sys <"$STUB_DIR/times.$target"
      burned=0
      add_ms "$user"
      add_ms "$sys"
    done
  }
  burn_cpu
fi
if [[ -n "${STUB_LINES:-}" ]]; then
  i=1
  while [[ "$i" -le "$STUB_LINES" ]]; do
    printf 'line %s %s\n' "$i" "$target"
    i=$((i + 1))
  done
fi
printf 'stdout %s\n' "$target"
printf 'stderr %s\n' "$target" >&2
status=0
if [[ -f "$STUB_DIR/fail-$target" ]]; then status=1; fi
if [[ "${STUB_ORDER:-0}" == 1 ]]; then
  printf 'end %s\n' "$target" >>"$STUB_DIR/order"
fi
exit "$status"
`

// checkHarness drives scripts/check.sh with a stub `make` on PATH: the stub
// records each target's output and, when asked, its start/end ordering.
type checkHarness struct {
	t         *testing.T
	dir       string
	stub      string
	orderPath string
}

// newCheckHarness writes the stub make into a fresh temp dir.
func newCheckHarness(t *testing.T) *checkHarness {
	t.Helper()
	dir := t.TempDir()
	stub := filepath.Join(dir, "make")
	testutil.WriteExecutable(t, stub, []byte(checkStubSource))
	return &checkHarness{t: t, dir: dir, stub: stub, orderPath: filepath.Join(dir, "order")}
}

// checkRun controls one check.sh invocation. heavy is the space-separated
// CHECK_HEAVY_TARGETS; jobs, serial, verbose, progress, cpu and order overlay
// the runner's environment, each defaulting to the bash harness's default.
type checkRun struct {
	heavy         string
	jobs          string
	serial        string
	verbose       string
	progress      string
	cpu           string
	order         string
	keepGoing     string
	lines         string
	checkDetail   string
	checkLogLines string
}

// checkRun drives check.sh with the targets and environment, returning its
// captured result.
func (h *checkHarness) run(run checkRun, targets ...string) ScriptResult {
	h.t.Helper()
	return RunScript(h.t, h.dir, h.environment(run), repositoryScript(h.t, "check.sh"), targets...)
}

// environment is the harness's environment for one check.sh invocation.
func (h *checkHarness) environment(run checkRun) map[string]string {
	return map[string]string{
		"MAKE":                h.stub,
		"CHECK_HEAVY_TARGETS": run.heavy,
		"STUB_DIR":            h.dir,
		"JOBS":                checkDefaultString(run.jobs, "2"),
		"SERIAL":              checkDefaultString(run.serial, "0"),
		"VERBOSE":             checkDefaultString(run.verbose, "0"),
		"CHECK_PROGRESS":      run.progress,
		"STUB_CPU":            run.cpu,
		"STUB_ORDER":          checkDefaultString(run.order, "0"),
		"KEEP_GOING":          run.keepGoing,
		"STUB_LINES":          run.lines,
		"CHECK_DETAIL":        run.checkDetail,
		"CHECK_LOG_LINES":     run.checkLogLines,
		"TMPDIR":              h.dir,
	}
}

// checkStreamTimeout bounds a streamed check.sh run so a regression that misses
// an expected output line fails instead of holding a gated target forever.
const checkStreamTimeout = 30 * time.Second

// runStreamed runs check.sh like run, passing each stdout line to onLine as it
// is emitted so a case can release a gated target once the runner has reported
// the line it was waiting for. It kills the whole command process group if it
// times out or fails while reading, and always reaps the command.
func (h *checkHarness) runStreamed(run checkRun, onLine func(string), targets ...string) ScriptResult {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), checkStreamTimeout)
	defer cancel()
	cmd := scriptCommandContext(ctx, h.t, h.dir, h.environment(run), repositoryScript(h.t, "check.sh"), targets...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	killGroup := func() error {
		if cmd.Process == nil {
			return nil
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) //testenv:allow the case kills the group it started
		if err != nil && !errors.Is(err, syscall.ESRCH) {
			return err
		}
		return nil
	}
	cmd.Cancel = killGroup
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		h.t.Fatalf("open check.sh stdout pipe: %v", err)
	}
	var stdout, stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		h.t.Fatalf("start check.sh: %v", err)
	}
	waited := false
	defer func() {
		if waited {
			return
		}
		if err := killGroup(); err != nil {
			h.t.Errorf("kill check.sh: %v", err)
		}
		_ = cmd.Wait()
	}()
	scanner := bufio.NewScanner(stdoutPipe)
	for scanner.Scan() {
		line := scanner.Text()
		stdout.WriteString(line)
		stdout.WriteString("\n")
		onLine(line)
	}
	scanErr := scanner.Err()
	waitErr := cmd.Wait()
	waited = true
	if ctx.Err() != nil {
		h.t.Fatalf(
			"check.sh timed out after %s\nstdout:\n%s\nstderr:\n%s",
			checkStreamTimeout,
			stdout.String(),
			stderr.String(),
		)
	}
	if scanErr != nil {
		h.t.Fatalf("read check.sh stdout: %v\nstderr:\n%s", scanErr, stderr.String())
	}
	result := ScriptResult{Stdout: stdout.String(), Stderr: stderr.String()}
	if exitErr, ok := errors.AsType[*exec.ExitError](waitErr); ok {
		result.Status = exitErr.ExitCode()
		return result
	}
	if waitErr != nil {
		h.t.Fatalf("run check.sh: %v", waitErr)
	}
	return result
}

// checkDefaultString returns value, or fallback when value is empty.
func checkDefaultString(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// failTarget drops the stub make's failure control file for a target, so the
// next run's target exits non-zero.
func (h *checkHarness) failTarget(target string) {
	h.t.Helper()
	h.clearOrder()
	if err := os.WriteFile(filepath.Join(h.dir, "fail-"+target), nil, 0o600); err != nil {
		h.t.Fatalf("touch fail-%s: %v", target, err)
	}
}

// gateTarget creates the stub's wait file for a target, holding it after its
// start marker until releaseTarget removes the file. Cleanup removes the gate so
// a failed case cannot leave the stub waiting.
func (h *checkHarness) gateTarget(target string) {
	h.t.Helper()
	path := filepath.Join(h.dir, "wait-"+target)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		h.t.Fatalf("create wait gate for %s: %v", target, err)
	}
	h.t.Cleanup(func() {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			h.t.Errorf("remove wait gate for %s: %v", target, err)
		}
	})
}

// releaseTarget removes the stub's wait file for a target, letting it finish.
func (h *checkHarness) releaseTarget(target string) {
	h.t.Helper()
	if err := os.Remove(filepath.Join(h.dir, "wait-"+target)); err != nil {
		h.t.Fatalf("release wait gate for %s: %v", target, err)
	}
}

// clearFailures removes every failure control file.
func (h *checkHarness) clearFailures() {
	h.t.Helper()
	matches, err := filepath.Glob(filepath.Join(h.dir, "fail-*"))
	if err != nil {
		h.t.Fatalf("glob fail files: %v", err)
	}
	for _, path := range matches {
		if err := os.Remove(path); err != nil {
			h.t.Fatalf("remove %s: %v", path, err)
		}
	}
}

// clearOrder truncates the stub's start/end marker log.
func (h *checkHarness) clearOrder() {
	h.t.Helper()
	if err := os.WriteFile(h.orderPath, nil, 0o600); err != nil {
		h.t.Fatalf("clear order log: %v", err)
	}
}

// startsBeforeFirstEnd counts `start` markers seen before the first `end` in the
// order log: a width of 1 means the targets ran one at a time.
func (h *checkHarness) startsBeforeFirstEnd() int {
	starts := 0
	for line := range strings.SplitSeq(readText(h.t, h.orderPath), "\n") {
		switch {
		case strings.HasPrefix(line, "end "):
			return starts
		case strings.HasPrefix(line, "start "):
			starts++
		}
	}
	return starts
}

// checkLineOf returns the 1-based line number of the first line containing
// needle, or 0 when absent.
func checkLineOf(haystack, needle string) int {
	for i, line := range strings.Split(haystack, "\n") {
		if strings.Contains(line, needle) {
			return i + 1
		}
	}
	return 0
}

// TestCheck ports every case of the bash harness scripts/test-check.sh,
// asserting the same exit codes, summary lines, failure-log ordering, and
// JOBS/SERIAL/VERBOSE scheduling behavior. The harness never runs git, so the
// ambient-config poison run is not meaningful: it exercises nothing a poisoned
// git config could reach.
func TestCheck(t *testing.T) {
	t.Parallel()
	t.Run("all pass", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		result := h.run(checkRun{heavy: "alpha"}, "alpha", "beta")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "PASS alpha")
		assertContains(t, "stdout", result.Stdout, "PASS beta")
		assertNotContains(t, "stdout", result.Stdout, "stdout alpha")
		assertNotContains(t, "stdout", result.Stdout, "--- FAIL")
	})

	t.Run("failing light target", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		h.failTarget("beta")
		result := h.run(checkRun{heavy: "alpha"}, "alpha", "beta")

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "FAIL beta")
		assertContains(t, "stdout", result.Stdout, "--- FAIL beta ---")
		assertContains(t, "stdout", result.Stdout, "stderr beta")
		betaBanner := checkLineOf(result.Stdout, "--- FAIL beta ---")
		alphaPass := checkLineOf(result.Stdout, "PASS alpha")
		if betaBanner == 0 || alphaPass == 0 || alphaPass >= betaBanner {
			t.Errorf(
				"failure log follows the PASS lines: pass=%d banner=%d\nstdout:\n%s",
				alphaPass,
				betaBanner,
				result.Stdout,
			)
		}
	})

	t.Run("failing heavy target", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		h.failTarget("alpha")
		result := h.run(checkRun{heavy: "alpha"}, "alpha", "beta")

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "FAIL alpha")
		assertContains(t, "stdout", result.Stdout, "--- FAIL alpha ---")
	})

	t.Run("fail-fast skips pending targets after a failure", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		h.failTarget("alpha")
		result := h.run(checkRun{heavy: "alpha beta gamma", order: "1"}, "alpha", "beta", "gamma")

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "FAIL alpha")
		assertContains(t, "stdout", result.Stdout, "SKIP beta")
		assertContains(t, "stdout", result.Stdout, "SKIP gamma")
		assertContains(t, "stdout", result.Stdout, "check: 1 of 3 targets in ")
		assertNotContains(t, "stdout", result.Stdout, "PASS beta")
		assertNotContains(t, "stdout", result.Stdout, "PASS gamma")
		order := readText(t, h.orderPath)
		assertContains(t, "order", order, "start alpha")
		assertNotContains(t, "order", order, "start beta")
		assertNotContains(t, "order", order, "start gamma")
	})

	t.Run("fail-fast lets already-running targets finish", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		h.failTarget("beta")
		h.gateTarget("alpha")
		released := false
		result := h.runStreamed(
			checkRun{heavy: "alpha", jobs: "1", order: "1"},
			func(line string) {
				if !released && strings.Contains(line, "FAIL beta") {
					h.releaseTarget("alpha")
					released = true
				}
			},
			"alpha",
			"beta",
			"gamma",
		)
		if !released {
			t.Fatalf("runner never reported FAIL beta:\n%s", result.Stdout)
		}

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "PASS alpha")
		assertContains(t, "stdout", result.Stdout, "FAIL beta")
		assertContains(t, "stdout", result.Stdout, "SKIP gamma")
		assertContains(t, "stdout", result.Stdout, "check: 2 of 3 targets in ")
		betaFail := checkLineOf(result.Stdout, "FAIL beta")
		alphaPass := checkLineOf(result.Stdout, "PASS alpha")
		if betaFail == 0 || alphaPass == 0 || alphaPass <= betaFail {
			t.Errorf(
				"alpha did not pass after beta failed: fail=%d pass=%d\nstdout:\n%s",
				betaFail,
				alphaPass,
				result.Stdout,
			)
		}
		order := readText(t, h.orderPath)
		assertContains(t, "order", order, "start alpha")
		assertContains(t, "order", order, "start beta")
		assertNotContains(t, "order", order, "start gamma")
		endBeta := checkLineOf(order, "end beta")
		endAlpha := checkLineOf(order, "end alpha")
		if endBeta == 0 || endAlpha == 0 || endAlpha <= endBeta {
			t.Errorf(
				"alpha ended before beta: end beta=%d end alpha=%d\norder:\n%s",
				endBeta,
				endAlpha,
				order,
			)
		}
	})

	t.Run("KEEP_GOING runs remaining targets after a failure", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		h.failTarget("alpha")
		result := h.run(
			checkRun{heavy: "alpha beta", keepGoing: "1"},
			"alpha",
			"beta",
		)

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "FAIL alpha")
		assertContains(t, "stdout", result.Stdout, "PASS beta")
		assertContains(t, "stdout", result.Stdout, "check: 2 targets in ")
		assertNotContains(t, "stdout", result.Stdout, "SKIP ")
	})

	t.Run("unknown heavy target", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		result := h.run(checkRun{heavy: "gamma"}, "alpha", "beta")

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "gamma")
	})

	t.Run("help", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		result := RunScript(t, h.dir, nil, repositoryScript(t, "check.sh"), "--help")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "Usage")
	})

	t.Run("light targets overlap", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		h.clearFailures()
		h.clearOrder()
		result := h.run(checkRun{heavy: "", jobs: "2", serial: "0", verbose: "0", order: "1"}, "alpha", "beta")

		assertStatus(t, result, 0)
		if got := h.startsBeforeFirstEnd(); got != 2 {
			t.Errorf("light targets overlap: starts before first end = %d, want 2", got)
		}
	})

	t.Run("heavy targets run one at a time", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		h.clearFailures()
		h.clearOrder()
		result := h.run(
			checkRun{heavy: "alpha beta", jobs: "2", serial: "0", verbose: "0", order: "1"},
			"alpha",
			"beta",
		)

		assertStatus(t, result, 0)
		if got := h.startsBeforeFirstEnd(); got != 1 {
			t.Errorf("heavy targets run one at a time: starts before first end = %d, want 1", got)
		}
	})

	t.Run("SERIAL runs one at a time", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		h.clearFailures()
		h.clearOrder()
		result := h.run(checkRun{heavy: "", jobs: "2", serial: "1", verbose: "0", order: "1"}, "alpha", "beta")

		assertStatus(t, result, 0)
		if got := h.startsBeforeFirstEnd(); got != 1 {
			t.Errorf("SERIAL runs one at a time: starts before first end = %d, want 1", got)
		}
	})

	t.Run("VERBOSE streams without status lines", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		h.clearFailures()
		h.clearOrder()
		result := h.run(checkRun{heavy: "", jobs: "2", serial: "0", verbose: "1", order: "1"}, "alpha")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "stdout alpha")
		assertNotContains(t, "stdout", result.Stdout, "PASS ")
	})

	t.Run("total time line reports the target count", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		result := h.run(checkRun{heavy: "alpha"}, "alpha", "beta")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "check: 2 targets in ")
	})

	t.Run("total time line is singular for one target", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		result := h.run(checkRun{heavy: "alpha"}, "alpha")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "check: 1 target in ")
	})

	t.Run("progress is off without a terminal", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		result := h.run(checkRun{heavy: "alpha", jobs: "2", order: "1"}, "alpha", "beta")

		assertStatus(t, result, 0)
		assertNotContains(t, "stdout", result.Stdout, "\x1b[")
		assertNotContains(t, "stdout", result.Stdout, "heavy alpha")
		assertNotContains(t, "stdout", result.Stdout, "light beta")
	})

	t.Run("progress separates heavy and light targets", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		result := h.run(checkRun{heavy: "alpha", jobs: "2", order: "1", progress: "1"}, "alpha", "beta")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "\x1b[")
		assertContains(t, "stdout", result.Stdout, "heavy alpha")
		assertContains(t, "stdout", result.Stdout, "light beta")
		assertContains(t, "stdout", result.Stdout, "check: 2 targets in ")
	})

	t.Run("CHECK_PROGRESS cannot force the line under VERBOSE", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		result := h.run(checkRun{heavy: "alpha", jobs: "2", verbose: "1", progress: "1"}, "alpha", "beta")

		assertStatus(t, result, 0)
		assertNotContains(t, "stdout", result.Stdout, "\x1b[")
		assertNotContains(t, "stdout", result.Stdout, "heavy alpha")
		assertNotContains(t, "stdout", result.Stdout, "light beta")
	})

	t.Run("check-selected filters the heavy set", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		got := h.runSelected(checkRunSelectedCase{
			targets: "docs-linkcheck shellcheck",
			mode:    "branch",
			base:    "origin/main",
			heavy:   "validate-fmt lint test compile-all",
		})
		want := "heavy=[] mode=[branch] base=[origin/main] args=[docs-linkcheck shellcheck changelog-presence]"
		if got != want {
			t.Errorf("check-selected wiring = %q, want %q", got, want)
		}
	})

	t.Run("check-selected keeps a selected heavy target", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		got := h.runSelected(checkRunSelectedCase{
			targets: "validate-fmt docs-linkcheck",
			mode:    "local",
			base:    "",
			heavy:   "validate-fmt lint test compile-all",
		})
		want := "heavy=[validate-fmt] mode=[local] base=[] args=[validate-fmt docs-linkcheck changelog-presence]"
		if got != want {
			t.Errorf("check-selected keeps a selected heavy target = %q, want %q", got, want)
		}
	})

	t.Run("check-selected keeps the changed-scope heavy targets", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		got := h.runSelected(checkRunSelectedCase{
			targets: "validate-fmt lint-changed test-changed compile-changed docs-linkcheck",
			mode:    "branch",
			base:    "origin/main",
			heavy:   "validate-fmt lint test compile-all",
		})
		want := "heavy=[validate-fmt lint-changed test-changed compile-changed] mode=[branch] base=[origin/main] args=[validate-fmt lint-changed test-changed compile-changed docs-linkcheck changelog-presence]"
		if got != want {
			t.Errorf("check-selected changed-scope wiring = %q, want %q", got, want)
		}
	})
}

// TestCheckOutput covers the summary-line detail knob and the failing-log cap.
func TestCheckOutput(t *testing.T) {
	t.Parallel()
	t.Run("PASS line carries only the target and runtime", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		result := h.run(checkRun{heavy: "alpha"}, "alpha", "beta")

		assertStatus(t, result, 0)
		heavy := regexp.MustCompile(`(?m)^PASS alpha \d+s$`)
		light := regexp.MustCompile(`(?m)^PASS beta \d+s$`)
		if !heavy.MatchString(result.Stdout) || !light.MatchString(result.Stdout) {
			t.Errorf("PASS lines lack the plain target and runtime form:\n%s", result.Stdout)
		}
		assertNotContains(t, "stdout", result.Stdout, "(cpu ")
		assertNotContains(t, "stdout", result.Stdout, "[heavy]")
		assertNotContains(t, "stdout", result.Stdout, "[light]")
	})

	t.Run("CHECK_DETAIL restores cpu time and lane on PASS lines", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		result := h.run(checkRun{heavy: "alpha", checkDetail: "1"}, "alpha", "beta")

		assertStatus(t, result, 0)
		heavy := regexp.MustCompile(`(?m)^PASS alpha \d+s \(cpu \d+s\) \[heavy\]$`)
		light := regexp.MustCompile(`(?m)^PASS beta \d+s \(cpu \d+s\) \[light\]$`)
		if !heavy.MatchString(result.Stdout) || !light.MatchString(result.Stdout) {
			t.Errorf("PASS lines lack a cpu time or lane under CHECK_DETAIL:\n%s", result.Stdout)
		}
	})

	t.Run("FAIL lines keep cpu time and lane", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		h.failTarget("beta")
		result := h.run(checkRun{heavy: "", jobs: "2"}, "beta")

		assertStatus(t, result, 1)
		if !regexp.MustCompile(`(?m)^FAIL beta \d+s \(cpu \d+s\) \[light\]$`).MatchString(result.Stdout) {
			t.Errorf("FAIL line lacks cpu time or lane:\n%s", result.Stdout)
		}
	})

	t.Run("per-target line reports the target's cpu time under CHECK_DETAIL", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		result := h.run(checkRun{heavy: "alpha", cpu: "1", checkDetail: "1"}, "alpha")

		assertStatus(t, result, 0)
		match := regexp.MustCompile(`(?m)^PASS alpha \d+s \(cpu (\d+)s\) \[heavy\]$`).FindStringSubmatch(result.Stdout)
		if match == nil {
			t.Fatalf("no PASS line carrying a cpu time:\n%s", result.Stdout)
		}
		cpu, err := strconv.Atoi(match[1])
		if err != nil {
			t.Fatalf("parse cpu seconds %q: %v", match[1], err)
		}
		if cpu < 1 {
			t.Errorf("cpu = %ds, want >= 1 for a target that burns CPU", cpu)
		}
	})

	t.Run("failure log over CHECK_LOG_LINES is elided head and tail", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		h.failTarget("beta")
		result := h.run(checkRun{heavy: "", jobs: "2", lines: "6", checkLogLines: "4"}, "beta")

		assertStatus(t, result, 1)
		for _, line := range []string{"line 1 beta", "line 2 beta", "stdout beta", "stderr beta"} {
			assertContains(t, "stdout", result.Stdout, line+"\n")
		}
		assertNotContains(t, "stdout", result.Stdout, "line 3 beta")
		match := regexp.MustCompile(`(?m)^\.\.\. 4 lines omitted; full log: (.+) \.\.\.$`).
			FindStringSubmatch(result.Stdout)
		if match == nil {
			t.Fatalf("no elision marker with a full log path:\n%s", result.Stdout)
		}
		kept, err := os.ReadFile(match[1])
		if err != nil {
			t.Fatalf("read kept full log %s: %v", match[1], err)
		}
		for _, line := range []string{"line 1 beta", "line 3 beta", "line 6 beta", "stderr beta"} {
			assertContains(t, "full log", string(kept), line+"\n")
		}
		// The runner keeps the temp dir so the printed full-log path survives.
		if dirs, err := filepath.Glob(filepath.Join(h.dir, "check.*")); err != nil || len(dirs) == 0 {
			t.Errorf("elided run did not keep its temp dir (dirs=%v err=%v)", dirs, err)
		}
	})

	t.Run("failure log at the limit prints whole and removes the temp dir", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		h.failTarget("beta")
		result := h.run(checkRun{heavy: "", jobs: "2", lines: "6", checkLogLines: "8"}, "beta")

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "line 6 beta")
		assertNotContains(t, "stdout", result.Stdout, "lines omitted")
		if dirs, err := filepath.Glob(filepath.Join(h.dir, "check.*")); err != nil || len(dirs) != 0 {
			t.Errorf("unelided run left its temp dir (dirs=%v err=%v)", dirs, err)
		}
	})

	t.Run("CHECK_LOG_LINES=0 disables truncation", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		h.failTarget("beta")
		result := h.run(checkRun{heavy: "", jobs: "2", lines: "250", checkLogLines: "0"}, "beta")

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "line 250 beta")
		assertNotContains(t, "stdout", result.Stdout, "lines omitted")
	})

	t.Run("CHECK_LOG_LINES=00 disables truncation", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		h.failTarget("beta")
		result := h.run(checkRun{heavy: "", jobs: "2", lines: "250", checkLogLines: "00"}, "beta")

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "line 250 beta")
		assertNotContains(t, "stdout", result.Stdout, "lines omitted")
	})

	t.Run("CHECK_LOG_LINES=08 is read as decimal", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		h.failTarget("beta")
		// Ten stub lines plus stdout+stderr make 12 lines, so a cap of 8
		// elides 4.
		result := h.run(checkRun{heavy: "", jobs: "2", lines: "10", checkLogLines: "08"}, "beta")

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "... 4 lines omitted; full log: ")
	})

	t.Run("failure log defaults to 200 lines", func(t *testing.T) {
		t.Parallel()
		h := newCheckHarness(t)
		h.failTarget("beta")
		// Six stub lines plus the stub's stdout+stderr markers make 208 lines.
		result := h.run(checkRun{heavy: "", jobs: "2", lines: "206"}, "beta")

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "... 8 lines omitted; full log: ")
	})

	t.Run("CHECK_LOG_LINES rejects a non-integer or negative value", func(t *testing.T) {
		t.Parallel()
		for _, value := range []string{"-1", "many"} {
			h := newCheckHarness(t)
			result := h.run(checkRun{heavy: "", jobs: "2", checkLogLines: value}, "alpha")

			assertStatus(t, result, 2)
			assertContains(t, "stderr", result.Stderr, "check: CHECK_LOG_LINES must be a non-negative integer")
		}
	})
}

// checkRunSelectedCase is one make check-selected invocation's inputs.
type checkRunSelectedCase struct {
	targets string
	mode    string
	base    string
	heavy   string
}

// runSelected runs `make check-selected` with a stub CHECK_RUNNER, so the
// Makefile's heavy-set filtering and MODE/BASE forwarding are exercised without
// running a real target, and returns the stub runner's recorded line.
func (h *checkHarness) runSelected(c checkRunSelectedCase) string {
	h.t.Helper()
	record := filepath.Join(h.dir, "selected")
	if err := os.WriteFile(record, nil, 0o600); err != nil {
		h.t.Fatalf("clear selected record: %v", err)
	}
	runner := h.writeSelectedRunner(record)

	args := []string{
		"-s", "-C", repositoryRoot(h.t), "check-selected",
		"TARGETS=" + c.targets,
		"MODE=" + c.mode,
		"CHECK_RUNNER=" + runner,
		"CHECK_HEAVY_TARGETS=" + c.heavy,
	}
	if c.base != "" {
		args = append(args, "BASE="+c.base)
	}
	if out, err := checkRunMake(h.t, args...); err != nil {
		h.t.Fatalf("make check-selected: %v\n%s", err, out)
	}
	return strings.TrimRight(readText(h.t, record), "\n")
}

// writeSelectedRunner writes the stub CHECK_RUNNER that records the environment
// make's check-selected target composed, returning its path.
func (h *checkHarness) writeSelectedRunner(record string) string {
	h.t.Helper()
	source := "#!/usr/bin/env bash\n" +
		"set -euo pipefail\n" +
		"printf 'heavy=[%s] mode=[%s] base=[%s] args=[%s]\\n' " +
		"\"${CHECK_HEAVY_TARGETS:-}\" \"${MODE:-}\" \"${BASE:-}\" \"$*\" >\"" + record + "\"\n" +
		"exit 0\n"
	runner := filepath.Join(h.dir, "selected-runner")
	testutil.WriteExecutable(h.t, runner, []byte(source))
	return runner
}

// runMake runs make with args, clearing MAKEFLAGS the way the runner does so a
// parent make cannot leak a jobserver into the read, and returns its combined
// output.
func checkRunMake(tb testing.TB, args ...string) ([]byte, error) {
	tb.Helper()
	return checkRunMakeWithEnv(tb, nil, args...)
}

func checkRunMakeWithEnv(tb testing.TB, extraEnv map[string]string, args ...string) ([]byte, error) {
	tb.Helper()
	// The helper forwards the parent environment to make, minus MAKEFLAGS.
	environ := overlayEnvironment(
		os.Environ(),
		extraEnv,
	) //testenv:allow make needs the caller's PATH and toolchain selection
	env := make([]string, 0, len(environ)+1)
	for _, entry := range environ {
		if !strings.HasPrefix(entry, "MAKEFLAGS=") {
			env = append(env, entry)
		}
	}
	env = append(env, "MAKEFLAGS=")
	command := exec.Command("make", args...)
	command.Env = env
	return command.CombinedOutput()
}
