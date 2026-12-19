package scripts

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestWaitForChecks drives scripts/wait-for-checks.sh: the bounded wait for a
// pull request's checks, which re-runs `gh pr checks --watch` after a watch that
// dies mid-flight and reads the checks once after every watch to reach the
// verdict itself.
func TestWaitForChecks(t *testing.T) {
	t.Parallel()

	const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	t.Run("passes on the first watch", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeWatch(1, 0, "everything is green\n")
		h.writeRead(1, `[{"name":"test","bucket":"pass"}]`)

		result := h.run("42", head)

		assertStatus(t, result, 0)
		assertNotContains(t, "stdout", result.Stdout, "everything is green")
		assertContains(t, "stdout", result.Stdout, "checks: all pass")
		assertContains(t, "stdout", result.Stdout, "at "+head)
		if got := h.watches(); got != 1 {
			t.Errorf("watch ran %d times, want 1", got)
		}
	})

	t.Run("retries a watch that reports pending checks", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeWatch(1, 8, "still running\n")
		h.writeRead(1, `[{"name":"test","bucket":"pending"}]`)
		h.writeWatch(2, 0, "all done\n")
		h.writeRead(2, `[{"name":"test","bucket":"pass"}]`)

		result := h.run("42", head, "--interval", "1")

		assertStatus(t, result, 0)
		assertContains(t, "stderr", result.Stderr, "attempt 1/5 did not settle (checks pending)")
		if got := h.watches(); got != 2 {
			t.Errorf("watch ran %d times, want 2", got)
		}
	})

	t.Run("waits --interval before retrying", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeWatch(1, 8, "still running\n")
		h.writeRead(1, `[{"name":"test","bucket":"pending"}]`)
		h.writeWatch(2, 0, "all done\n")
		h.writeRead(2, `[{"name":"test","bucket":"pass"}]`)

		started := time.Now()
		result := h.run("42", head, "--interval", "1")
		elapsed := time.Since(started)

		assertStatus(t, result, 0)
		if elapsed < 900*time.Millisecond {
			t.Errorf("retry started after %s, want at least the 1s interval", elapsed)
		}
	})

	t.Run("watch stderr diagnostics still pass through", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeWatch(1, 0, "everything is green\n")
		h.writeWatchError(1, "Post https://api.github.com/graphql: EOF\n")
		h.writeRead(1, `[{"name":"test","bucket":"pass"}]`)

		result := h.run("42", head)

		assertStatus(t, result, 0)
		assertContains(t, "stderr", result.Stderr, "Post https://api.github.com/graphql: EOF")
	})

	t.Run("a failed check ends the wait without another watch", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeWatch(1, 1, "test\tfail\n")
		h.writeRead(1, `[{"name":"test","bucket":"fail"}]`)

		result := h.run("42", head)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "a check failed")
		if got := h.watches(); got != 1 {
			t.Errorf("watch ran %d times, want 1 (a red read is not retried)", got)
		}
	})

	t.Run("a watch that died after the checks passed ends as a pass", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeWatch(1, 1, "Post https://api.github.com/graphql: EOF\n")
		h.writeRead(1, `[{"name":"test","bucket":"pass"}]`)

		result := h.run("42", head)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "checks: all pass")
		if got := h.watches(); got != 1 {
			t.Errorf("watch ran %d times, want 1", got)
		}
	})

	t.Run("a failed read retries the watch", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeWatch(1, 1, "network down\n")
		h.writeReadFailing(1, "HTTP 500: Internal Server Error\n")
		h.writeWatch(2, 0, "all done\n")
		h.writeRead(2, `[{"name":"test","bucket":"pass"}]`)

		result := h.run("42", head, "--interval", "1")

		assertStatus(t, result, 0)
		assertContains(t, "stderr", result.Stderr, "attempt 1/5 did not settle (checks error)")
		if got := h.watches(); got != 2 {
			t.Errorf("watch ran %d times, want 2", got)
		}
	})

	t.Run("gives up after the last attempt", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		for attempt := 1; attempt <= 5; attempt++ {
			h.writeWatch(attempt, 8, "still running\n")
			h.writeRead(attempt, `[{"name":"test","bucket":"pending"}]`)
		}

		result := h.runWithFakeSleep("42", head, "--interval", "1")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "gave up after 5 attempts")
		assertNotContains(t, "stderr", result.Stderr, "attempt 5/5 did not settle")
		if got := strings.Count(result.Stderr, "retrying"); got != 4 {
			t.Errorf("retrying messages = %d, want 4 (none after the final attempt)", got)
		}
		if got := h.watches(); got != 5 {
			t.Errorf("watch ran %d times, want 5", got)
		}
		if got := h.fakeSleeps(); !slices.Equal(got, []string{"1", "1", "1", "1"}) {
			t.Errorf("sleep calls = %v, want one 1s delay between each of the 5 attempts and none after the last", got)
		}
	})

	t.Run("treats a canceled check as red", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeWatch(1, 1, "test\tcancel\n")
		h.writeRead(1, `[{"name":"test","bucket":"cancel"}]`)

		result := h.run("42", head)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "a check failed")
		if got := h.watches(); got != 1 {
			t.Errorf("watch ran %d times, want 1 (a canceled read is not retried)", got)
		}
	})

	t.Run("an advisory failure does not fail the required checks", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeWatch(1, 1, "codecov/patch\tfail\n")
		h.writeRead(1, `[{"name":"lint","bucket":"pass"},{"name":"codecov/patch","bucket":"fail"}]`)
		h.writeRequiredRead(1, `[{"name":"lint","bucket":"pass"}]`)

		result := h.run("42", head)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "checks: required checks pass at "+head)
		assertContains(t, "stdout", result.Stdout, "advisory: codecov/patch=fail")
		assertNotContains(t, "stderr", result.Stderr, "a check failed")
		if got := h.watches(); got != 1 {
			t.Errorf("watch ran %d times, want 1", got)
		}
	})

	t.Run("a canceled advisory check is ignored", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeWatch(1, 1, "publish\tcancel\n")
		h.writeRead(1, `[{"name":"lint","bucket":"pass"},{"name":"publish","bucket":"cancel"}]`)
		h.writeRequiredRead(1, `[{"name":"lint","bucket":"pass"}]`)

		result := h.run("42", head)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "checks: required checks pass at "+head)
		assertContains(t, "stdout", result.Stdout, "advisory: publish=cancel")
	})

	t.Run("a canceled required check still fails", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeWatch(1, 1, "lint\tcancel\n")
		h.writeRead(1, `[{"name":"lint","bucket":"cancel"}]`)
		h.writeRequiredRead(1, `[{"name":"lint","bucket":"cancel"}]`)

		result := h.run("42", head)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "a check failed at "+head+": lint")
	})

	t.Run("a superseded canceled run is ignored in favor of the newer check", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeRead(1, `[
			{"name":"lint","bucket":"cancel","startedAt":"2026-12-17T18:00:00Z"},
			{"name":"lint","bucket":"pass","startedAt":"2026-12-17T19:00:00Z"}
		]`)
		h.writeRequiredRead(1, `[
			{"name":"lint","bucket":"cancel","startedAt":"2026-12-17T18:00:00Z"},
			{"name":"lint","bucket":"pass","startedAt":"2026-12-17T19:00:00Z"}
		]`)
		h.writeWatch(1, 0, "green\n")

		result := h.run("42", head)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "checks: all pass at "+head)
	})

	t.Run("a queued replacement with no startedAt supersedes a canceled run", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeRead(1, `[
			{"name":"lint","bucket":"cancel","startedAt":"2026-12-17T18:00:00Z"},
			{"name":"lint","bucket":"pending","startedAt":""}
		]`)
		h.writeRequiredRead(1, `[
			{"name":"lint","bucket":"cancel","startedAt":"2026-12-17T18:00:00Z"},
			{"name":"lint","bucket":"pending","startedAt":""}
		]`)
		h.writeWatch(1, 8, "still running\n")
		h.writeWatch(2, 0, "done\n")
		h.writeRead(2, `[{"name":"lint","bucket":"pass"}]`)
		h.writeRequiredRead(2, `[{"name":"lint","bucket":"pass"}]`)

		result := h.run("42", head, "--interval", "1")

		assertStatus(t, result, 0)
		assertContains(t, "stderr", result.Stderr, "attempt 1/5 did not settle (checks pending)")
		if got := h.watches(); got != 2 {
			t.Errorf("watch ran %d times, want 2", got)
		}
	})

	t.Run("waits for a pending advisory check before reporting pass", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeWatch(1, 8, "still running\n")
		h.writeRead(1, `[{"name":"lint","bucket":"pass"},{"name":"mutation (changed lines)","bucket":"pending"}]`)
		h.writeRequiredRead(1, `[{"name":"lint","bucket":"pass"}]`)
		h.writeWatch(2, 0, "done\n")
		h.writeRead(2, `[{"name":"lint","bucket":"pass"},{"name":"mutation (changed lines)","bucket":"pass"}]`)
		h.writeRequiredRead(2, `[{"name":"lint","bucket":"pass"}]`)

		result := h.run("42", head, "--interval", "1")

		assertStatus(t, result, 0)
		assertContains(t, "stderr", result.Stderr, "attempt 1/5 did not settle (checks pending)")
		if got := h.watches(); got != 2 {
			t.Errorf("watch ran %d times, want 2", got)
		}
	})

	t.Run("a required check turning pending during the read retries", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeWatch(1, 8, "still running\n")
		h.writeRead(1, `[{"name":"lint","bucket":"pass"}]`)
		h.writeRequiredRead(1, `[{"name":"lint","bucket":"pending"}]`)
		h.writeWatch(2, 0, "done\n")
		h.writeRead(2, `[{"name":"lint","bucket":"pass"}]`)
		h.writeRequiredRead(2, `[{"name":"lint","bucket":"pass"}]`)

		result := h.run("42", head, "--interval", "1")

		assertStatus(t, result, 0)
		assertContains(t, "stderr", result.Stderr, "attempt 1/5 did not settle (checks pending)")
		if got := h.watches(); got != 2 {
			t.Errorf("watch ran %d times, want 2", got)
		}
	})

	t.Run("required mode watches and reads only required checks", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeWatch(1, 0, "green\n")
		h.writeRead(1, `[{"name":"codecov/patch","bucket":"fail"}]`)
		h.writeRequiredRead(1, `[{"name":"lint","bucket":"pass"}]`)

		result := h.run("42", head, "--required")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "checks: required checks pass at "+head)
		assertContains(t, "argv", h.argv(), "pr checks 42 --watch --interval 30 --required")
		assertContains(t, "argv", h.argv(), "pr checks 42 --required --json name,bucket,startedAt")
		assertNotContains(t, "argv", h.argv(), "pr checks 42 --json name,bucket,startedAt")
		assertNotContains(t, "stdout", result.Stdout, "advisory:")
	})

	t.Run("does not trust a successful watch when the read is red", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeWatch(1, 0, "everything is green\n")
		h.writeRead(1, `[{"name":"test","bucket":"cancel"}]`)

		result := h.run("42", head)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "a check failed")
	})

	t.Run("a fail bucket wins over a pending one", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeWatch(1, 8, "still running\n")
		h.writeRead(1, `[{"name":"slow","bucket":"pending"},{"name":"test","bucket":"fail"}]`)

		result := h.run("42", head)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "a check failed")
		if got := h.watches(); got != 1 {
			t.Errorf("watch ran %d times, want 1", got)
		}
	})

	t.Run("a skipping bucket counts as pass", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeWatch(1, 1, "watch dropped\n")
		h.writeRead(1, `[{"name":"lint","bucket":"pass"},{"name":"docs","bucket":"skipping"}]`)

		result := h.run("42", head)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "checks: all pass")
		if got := h.watches(); got != 1 {
			t.Errorf("watch ran %d times, want 1", got)
		}
	})

	t.Run("an empty read is an error that retries", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeWatch(1, 8, "still running\n")
		h.writeRead(1, `[]`)
		h.writeWatch(2, 0, "all done\n")
		h.writeRead(2, `[{"name":"test","bucket":"pass"}]`)

		result := h.run("42", head, "--interval", "1")

		assertStatus(t, result, 0)
		assertContains(t, "stderr", result.Stderr, "attempt 1/5 did not settle (checks error)")
		if got := h.watches(); got != 2 {
			t.Errorf("watch ran %d times, want 2", got)
		}
	})

	t.Run("invalid JSON is an error that retries", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeWatch(1, 8, "still running\n")
		h.writeRead(1, `not json`)
		h.writeWatch(2, 0, "all done\n")
		h.writeRead(2, `[{"name":"test","bucket":"pass"}]`)

		result := h.run("42", head, "--interval", "1")

		assertStatus(t, result, 0)
		assertContains(t, "stderr", result.Stderr, "attempt 1/5 did not settle (checks error)")
		if got := h.watches(); got != 2 {
			t.Errorf("watch ran %d times, want 2", got)
		}
	})

	t.Run("an unrecognized bucket is an error that retries", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeWatch(1, 8, "still running\n")
		h.writeRead(1, `[{"name":"test","bucket":"weird"}]`)
		h.writeWatch(2, 0, "all done\n")
		h.writeRead(2, `[{"name":"test","bucket":"pass"}]`)

		result := h.run("42", head, "--interval", "1")

		assertStatus(t, result, 0)
		assertContains(t, "stderr", result.Stderr, "attempt 1/5 did not settle (checks error)")
		if got := h.watches(); got != 2 {
			t.Errorf("watch ran %d times, want 2", got)
		}
	})

	t.Run("stops when the PR head moves during the wait", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeHead(1, head)
		h.writeHead(2, "2222222222222222222222222222222222222222")
		h.writeWatch(1, 0, "everything is green\n")
		h.writeRead(1, `[{"name":"test","bucket":"pass"}]`)

		result := h.run("42", head)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr,
			"head moved from "+head+" to 2222222222222222222222222222222222222222")
		assertNotContains(t, "stdout", result.Stdout, "checks: all pass")
	})

	t.Run("refuses a head that does not match the requested commit", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeHead(1, "2222222222222222222222222222222222222222")
		h.writeWatch(1, 0, "everything is green\n")
		h.writeRead(1, `[{"name":"test","bucket":"pass"}]`)

		result := h.run("42", head)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr,
			"head is 2222222222222222222222222222222222222222, not "+head)
		assertNotContains(t, "stdout", result.Stdout, "checks: all pass")
		if got := h.watches(); got != 0 {
			t.Errorf("watch ran %d times for a different head, want 0", got)
		}
	})

	t.Run("fails when the head cannot be read", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeHead(1, "")

		result := h.run("42", head)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "could not read the head of PR #42")
		if got := h.watches(); got != 0 {
			t.Errorf("watch ran %d times without a head, want 0", got)
		}
	})

	t.Run("fails when the head read after the watch is empty", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeHead(1, head)
		h.writeHead(2, "")
		h.writeWatch(1, 0, "everything is green\n")
		h.writeRead(1, `[{"name":"test","bucket":"pass"}]`)

		result := h.run("42", head)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "could not read the head of PR #42 after the watch")
		assertNotContains(t, "stdout", result.Stdout, "checks: all pass")
	})

	t.Run("times out between attempts", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeWatch(1, 8, "still running\n")
		h.writeWatchDelay(1, 1100)
		h.writeRead(1, `[{"name":"test","bucket":"pending"}]`)

		result := h.run("42", head, "--timeout", "1")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "timed out after 1s")
		if got := h.watches(); got != 1 {
			t.Errorf("watch ran %d times, want 1", got)
		}
	})

	t.Run("reports a timeout during the final attempt instead of giving up", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		for attempt := 1; attempt <= 5; attempt++ {
			h.writeWatch(attempt, 8, "still running\n")
			h.writeRead(attempt, `[{"name":"test","bucket":"pending"}]`)
		}
		h.writeWatchDelay(5, 1100)

		result := h.runWithFakeSleep("42", head, "--timeout", "1", "--interval", "1")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "timed out after 1s")
		assertNotContains(t, "stderr", result.Stderr, "gave up after")
	})

	t.Run("uses the requested interval", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeWatch(1, 0, "green\n")
		h.writeRead(1, `[{"name":"test","bucket":"pass"}]`)

		result := h.run("42", head, "--interval", "7")

		assertStatus(t, result, 0)
		assertContains(t, "argv", h.argv(), "--interval 7")
	})

	t.Run("usage errors", func(t *testing.T) {
		t.Parallel()
		cases := map[string][]string{
			"no pull request":  {},
			"no head":          {"42"},
			"bad pull request": {"zero", head},
			"bad head":         {"42", "abc123"},
			"unknown option":   {"42", head, "--fast"},
			"missing timeout":  {"42", head, "--timeout"},
			"bad timeout":      {"42", head, "--timeout", "soon"},
			"bad interval":     {"42", head, "--interval", "0"},
			"extra argument":   {"42", head, "extra"},
		}
		for name, args := range cases {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				h := newWaitForChecksHarness(t)

				result := h.run(args...)

				assertStatus(t, result, 2)
				assertContains(t, "stderr", result.Stderr, "wait-for-checks:")
				if got := h.watches(); got != 0 {
					t.Errorf("watch ran %d times on a usage error, want 0", got)
				}
			})
		}
	})
}

// waitForChecksHarness drives the waiter with a fake gh whose answers come from
// numbered fixture files under WAIT_FOR_CHECKS_DIR.
type waitForChecksHarness struct {
	t            *testing.T
	workDir      string
	dataDir      string
	argvPath     string
	sleepLogPath string
}

func newWaitForChecksHarness(t *testing.T) *waitForChecksHarness {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		t.Fatalf("create data dir: %v", err)
	}
	return &waitForChecksHarness{
		t:            t,
		workDir:      root,
		dataDir:      dataDir,
		argvPath:     filepath.Join(root, "argv.txt"),
		sleepLogPath: filepath.Join(root, "sleep.log"),
	}
}

func (h *waitForChecksHarness) run(args ...string) ScriptResult {
	h.t.Helper()
	_ = os.Remove(h.argvPath)
	return RunScript(h.t, h.workDir, map[string]string{
		"WAIT_FOR_CHECKS_FAKE_GH": "1",
		"WAIT_FOR_CHECKS_DIR":     h.dataDir,
		"GH_ARGV":                 h.argvPath,
		"PATH":                    BinDir(h.t, "gh") + string(os.PathListSeparator) + envOption("PATH"),
	}, repositoryScript(h.t, "wait-for-checks.sh"), args...)
}

// runWithFakeSleep runs the waiter with a fake sleep on PATH that records its
// arguments instead of waiting, so a test can assert how many inter-attempt
// delays the waiter asked for without spending them in wall time.
func (h *waitForChecksHarness) runWithFakeSleep(args ...string) ScriptResult {
	h.t.Helper()
	_ = os.Remove(h.argvPath)
	_ = os.Remove(h.sleepLogPath)
	return RunScript(h.t, h.workDir, map[string]string{
		"WAIT_FOR_CHECKS_FAKE_GH":   "1",
		"WAIT_FOR_CHECKS_DIR":       h.dataDir,
		"GH_ARGV":                   h.argvPath,
		"WAIT_FOR_CHECKS_SLEEP_LOG": h.sleepLogPath,
		"PATH": BinDir(h.t, "gh") + string(os.PathListSeparator) +
			BinDir(h.t, "sleep") + string(os.PathListSeparator) + envOption("PATH"),
	}, repositoryScript(h.t, "wait-for-checks.sh"), args...)
}

// fakeSleeps returns the arguments of each fake sleep call, one per call.
func (h *waitForChecksHarness) fakeSleeps() []string {
	h.t.Helper()
	data, err := os.ReadFile(h.sleepLogPath)
	if err != nil {
		return nil
	}
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "\n")
}

// waitForChecksFakeSleep records a sleep call's arguments to the log its test
// named, so the waiter's retry delays are observable without wall time.
func waitForChecksFakeSleep(args []string) (string, string, int) {
	logPath := envOption("WAIT_FOR_CHECKS_SLEEP_LOG")
	if logPath != "" {
		file, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return "", "fake sleep: open log: " + err.Error() + "\n", 1
		}
		_, _ = file.WriteString(strings.Join(args, " ") + "\n")
		_ = file.Close()
	}
	return "", "", 0
}

// writeWatch writes the exit status and output of the nth --watch call.
func (h *waitForChecksHarness) writeWatch(attempt, status int, output string) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.dataDir, "watch-"+itoa(attempt)+".status"), itoa(status)+"\n")
	writeDoc(h.t, filepath.Join(h.dataDir, "watch-"+itoa(attempt)+".out"), output)
}

// writeWatchError writes the stderr of the nth --watch call.
func (h *waitForChecksHarness) writeWatchError(attempt int, output string) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.dataDir, "watch-"+itoa(attempt)+".err"), output)
}

// writeWatchDelay makes the nth --watch call take delayMillis before it returns,
// so a test can cross the waiter's between-attempts timeout without a real
// stalled gh.
func (h *waitForChecksHarness) writeWatchDelay(attempt, delayMillis int) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.dataDir, "watch-"+itoa(attempt)+".delay-ms"), itoa(delayMillis)+"\n")
}

// writeHead writes the head SHA the nth `gh pr view` call reports.
func (h *waitForChecksHarness) writeHead(view int, sha string) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.dataDir, "head-"+itoa(view)), sha+"\n")
}

// writeRead writes the checks a plain --json read reports after the nth watch.
func (h *waitForChecksHarness) writeRead(attempt int, body string) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.dataDir, "read-"+itoa(attempt)+".json"), body+"\n")
}

// writeRequiredRead writes the checks a `gh pr checks --required --json` read
// reports after the nth watch; without it the fake reuses the plain read.
func (h *waitForChecksHarness) writeRequiredRead(attempt int, body string) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.dataDir, "required-"+itoa(attempt)+".json"), body+"\n")
}

// writeReadFailing makes the plain read after the nth watch fail.
func (h *waitForChecksHarness) writeReadFailing(attempt int, message string) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.dataDir, "read-"+itoa(attempt)+".status"), "1\n")
	writeDoc(h.t, filepath.Join(h.dataDir, "read-"+itoa(attempt)+".json"), message)
}

// watches returns how many --watch calls the fake served.
func (h *waitForChecksHarness) watches() int {
	h.t.Helper()
	data, err := os.ReadFile(filepath.Join(h.dataDir, "watch-count"))
	if err != nil {
		return 0
	}
	count, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0
	}
	return count
}

// argv returns the recorded gh argv log.
func (h *waitForChecksHarness) argv() string {
	return readText(h.t, h.argvPath)
}

// waitForChecksFakeGh serves `gh pr checks` for the waiter: a --watch call takes
// the next numbered watch fixture, and a plain read answers from the fixture for
// the watch it follows. It activates only under WAIT_FOR_CHECKS_FAKE_GH so every
// other harness keeps the shared fake's behaviour.
func waitForChecksFakeGh(args []string) (handled bool, stdout, stderr string, status int) {
	if envOption("WAIT_FOR_CHECKS_FAKE_GH") == "" || len(args) < 2 {
		return false, "", "", 0
	}
	if args[0] != "pr" {
		return false, "", "", 0
	}
	dir := envOption("WAIT_FOR_CHECKS_DIR")
	if args[1] == "view" {
		return waitForChecksHeadResponse(dir)
	}
	if args[1] != "checks" {
		return false, "", "", 0
	}
	if waitForChecksHasFlag(args, "--watch") {
		attempt, err := waitForChecksBumpWatchCount(dir)
		if err != nil {
			return true, "", "fake gh: record the watch attempt: " + err.Error() + "\n", 1
		}
		if delay, err := strconv.Atoi(strings.TrimSpace(waitForChecksReadOptional(
			filepath.Join(dir, "watch-"+itoa(attempt)+".delay-ms")))); err == nil && delay > 0 {
			//testenv:allow the fake watch dwells to cross the waiter's between-attempts timeout
			time.Sleep(time.Duration(delay) * time.Millisecond)
		}
		return true,
			waitForChecksReadOptional(filepath.Join(dir, "watch-"+itoa(attempt)+".out")),
			waitForChecksReadOptional(filepath.Join(dir, "watch-"+itoa(attempt)+".err")),
			waitForChecksReadStatus(filepath.Join(dir, "watch-"+itoa(attempt)+".status"))
	}
	attempt := waitForChecksWatchCount(dir)
	readPath := filepath.Join(dir, "read-"+itoa(attempt)+".json")
	if waitForChecksHasFlag(args, "--required") {
		requiredPath := filepath.Join(dir, "required-"+itoa(attempt)+".json")
		if _, err := os.Stat(requiredPath); err == nil {
			readPath = requiredPath
		}
	}
	body := waitForChecksReadOptional(readPath)
	if readStatus := waitForChecksReadStatus(readPath + ".status"); readStatus != 0 {
		return true, "", body, readStatus
	}
	return true, body, "", 0
}

// waitForChecksHeadResponse serves one `gh pr view` call: it records the view
// and answers with the numbered fixture, a shared head fixture, or the default.
func waitForChecksHeadResponse(dir string) (bool, string, string, int) {
	view, err := waitForChecksBumpHeadViewCount(dir)
	if err != nil {
		return true, "", "fake gh: record the head view: " + err.Error() + "\n", 1
	}
	for _, path := range []string{
		filepath.Join(dir, "head-"+itoa(view)),
		filepath.Join(dir, "head"),
	} {
		head, ok := waitForChecksReadFixture(path)
		if !ok {
			continue
		}
		if status := waitForChecksReadStatus(path + ".status"); status != 0 {
			return true, "", head, status
		}
		return true, head, "", 0
	}
	return true, defaultWaitForChecksHead + "\n", "", 0
}

// defaultWaitForChecksHead is the head SHA the fake gh reports when a test did
// not write a head fixture.
const defaultWaitForChecksHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// waitForChecksReadFixture returns a fixture's content and whether the file
// exists, so a test can distinguish an unwritten fixture from an empty one.
func waitForChecksReadFixture(path string) (string, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return string(data), true
}

// waitForChecksReadOptional returns a fixture's content, or an empty string when
// the fixture wrote none.
func waitForChecksReadOptional(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(data)
}

// waitForChecksReadStatus returns a fixture's exit status, defaulting to 0.
func waitForChecksReadStatus(path string) int {
	status, err := strconv.Atoi(strings.TrimSpace(waitForChecksReadOptional(path)))
	if err != nil {
		return 0
	}
	return status
}

// waitForChecksHasFlag reports whether args carries the given flag.
func waitForChecksHasFlag(args []string, flag string) bool {
	return slices.Contains(args, flag)
}

// waitForChecksWatchCount returns the number of watch calls served so far.
func waitForChecksWatchCount(dir string) int {
	data, err := os.ReadFile(filepath.Join(dir, "watch-count"))
	if err != nil {
		return 0
	}
	count, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0
	}
	return count
}

// waitForChecksBumpWatchCount records one more watch call and returns its index.
func waitForChecksBumpWatchCount(dir string) (int, error) {
	count := waitForChecksWatchCount(dir) + 1
	if err := os.WriteFile(filepath.Join(dir, "watch-count"), []byte(itoa(count)+"\n"), 0o600); err != nil {
		return count, err
	}
	return count, nil
}

// waitForChecksBumpHeadViewCount records one more head read and returns its index.
func waitForChecksBumpHeadViewCount(dir string) (int, error) {
	count := waitForChecksHeadViewCount(dir) + 1
	if err := os.WriteFile(filepath.Join(dir, "head-view-count"), []byte(itoa(count)+"\n"), 0o600); err != nil {
		return count, err
	}
	return count, nil
}

// waitForChecksHeadViewCount returns the number of head reads served so far.
func waitForChecksHeadViewCount(dir string) int {
	data, err := os.ReadFile(filepath.Join(dir, "head-view-count"))
	if err != nil {
		return 0
	}
	count, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0
	}
	return count
}
