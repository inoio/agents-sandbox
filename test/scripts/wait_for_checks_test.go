package scripts

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestWaitForChecks drives scripts/wait-for-checks.sh: the bounded poll of a
// pull request's checks, bound to the pushed head SHA and retrying transport
// failures until the timeout with backoff instead of counting them against a
// fixed attempt cap.
func TestWaitForChecks(t *testing.T) {
	t.Parallel()

	const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const moved = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	t.Run("passes on the first poll", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeRead(1, `[{"name":"test","bucket":"pass"}]`)

		result := h.run("42", head)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "checks: all pass at "+head)
		assertNotContains(t, "argv", h.argv(), "--watch")
		if got := h.plainReads(); got != 1 {
			t.Errorf("plain reads = %d, want 1", got)
		}
	})

	t.Run("waits for a pending check and passes when it settles", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeRead(1, `[{"name":"test","bucket":"pending"}]`)
		h.writeRead(2, `[{"name":"test","bucket":"pass"}]`)

		result := h.runWithFakeSleep("42", head, "--interval", "1")

		assertStatus(t, result, 0)
		assertContains(t, "stderr", result.Stderr, "checks pending; retrying")
		if got := h.plainReads(); got != 2 {
			t.Errorf("plain reads = %d, want 2", got)
		}
		if got := h.fakeSleeps(); !slices.Equal(got, []string{"1"}) {
			t.Errorf("sleep calls = %v, want one 1s interval delay", got)
		}
	})

	t.Run("waits for an advisory check before reporting pass", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeRead(1, `[{"name":"lint","bucket":"pass"},{"name":"mutation (changed lines)","bucket":"pending"}]`)
		h.writeRead(2, `[{"name":"lint","bucket":"pass"},{"name":"mutation (changed lines)","bucket":"pass"}]`)

		result := h.runWithFakeSleep("42", head, "--interval", "1")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "checks: all pass at "+head)
		if got := h.plainReads(); got != 2 {
			t.Errorf("plain reads = %d, want 2", got)
		}
	})

	t.Run("a required check turning pending during the read retries", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeRead(1, `[{"name":"lint","bucket":"pass"}]`)
		h.writeRequiredRead(1, `[{"name":"lint","bucket":"pending"}]`)
		h.writeRead(2, `[{"name":"lint","bucket":"pass"}]`)
		h.writeRequiredRead(2, `[{"name":"lint","bucket":"pass"}]`)

		result := h.runWithFakeSleep("42", head, "--interval", "1")

		assertStatus(t, result, 0)
		assertContains(t, "stderr", result.Stderr, "checks pending; retrying")
		if got := h.plainReads(); got != 2 {
			t.Errorf("plain reads = %d, want 2", got)
		}
	})

	t.Run("required mode reads only required checks and skips advisory waits", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeRequiredRead(1, `[{"name":"lint","bucket":"pass"}]`)
		h.writeRead(1, `[{"name":"lint","bucket":"pass"},{"name":"mutation (changed lines)","bucket":"pending"}]`)

		result := h.run("42", head, "--required")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "checks: required checks pass at "+head)
		assertContains(t, "argv", h.argv(), "pr checks 42 --required --json name,bucket,startedAt")
		assertNotContains(t, "argv", h.argv(), "pr checks 42 --json name,bucket,startedAt")
		assertNotContains(t, "stdout", result.Stdout, "advisory:")
	})

	t.Run("a failed required check ends the wait without another read", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeRead(1, `[{"name":"test","bucket":"fail"}]`)

		result := h.run("42", head)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "a check failed at "+head+": test")
		if got := h.plainReads(); got != 1 {
			t.Errorf("plain reads = %d, want 1", got)
		}
	})

	t.Run("an advisory failure does not fail the required checks", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeRead(1, `[{"name":"lint","bucket":"pass"},{"name":"codecov/patch","bucket":"fail"}]`)
		h.writeRequiredRead(1, `[{"name":"lint","bucket":"pass"}]`)

		result := h.run("42", head)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "checks: required checks pass at "+head)
		assertContains(t, "stdout", result.Stdout, "advisory: codecov/patch=fail")
		assertNotContains(t, "stderr", result.Stderr, "a check failed")
	})

	t.Run("a canceled advisory check is ignored, a canceled required check fails", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeRead(1, `[{"name":"lint","bucket":"pass"},{"name":"publish","bucket":"cancel"}]`)
		h.writeRequiredRead(1, `[{"name":"lint","bucket":"pass"}]`)
		result := h.run("42", head)
		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "advisory: publish=cancel")

		h2 := newWaitForChecksHarness(t)
		h2.writeRead(1, `[{"name":"lint","bucket":"cancel"}]`)
		h2.writeRequiredRead(1, `[{"name":"lint","bucket":"cancel"}]`)
		result = h2.run("42", head)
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
		h.writeRead(2, `[{"name":"lint","bucket":"pass"}]`)
		h.writeRequiredRead(2, `[{"name":"lint","bucket":"pass"}]`)

		result := h.runWithFakeSleep("42", head, "--interval", "1")

		assertStatus(t, result, 0)
		if got := h.plainReads(); got != 2 {
			t.Errorf("plain reads = %d, want 2", got)
		}
	})

	t.Run("a skipping bucket counts as pass", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeRead(1, `[{"name":"lint","bucket":"pass"},{"name":"docs","bucket":"skipping"}]`)

		result := h.run("42", head)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "checks: all pass")
	})

	t.Run("a fail bucket wins over a pending one", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeRead(1, `[{"name":"slow","bucket":"pending"},{"name":"test","bucket":"fail"}]`)

		result := h.run("42", head)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "a check failed at "+head+": test")
	})

	t.Run("a transient read failure retries with backoff and succeeds", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeRead(1, `[{"name":"test","bucket":"pending"}]`)
		for attempt := 1; attempt <= 6; attempt++ {
			h.writeReadFailing(attempt, "HTTP 500: Internal Server Error\n")
		}
		h.writeRead(7, `[{"name":"test","bucket":"pass"}]`)

		result := h.runWithFakeSleep("42", head, "--interval", "1")

		assertStatus(t, result, 0)
		assertContains(t, "stderr", result.Stderr, "checks read failed (checks error); retrying")
		if got := h.plainReads(); got != 7 {
			t.Errorf("plain reads = %d, want 7 (failures beyond the old five-attempt cap keep retrying)", got)
		}
		if got := h.fakeSleeps(); !slices.Equal(got, []string{"1", "2", "4", "8", "16", "32"}) {
			t.Errorf("sleep calls = %v, want interval then exponential backoff", got)
		}
	})

	t.Run("a checks read failure retries and then passes when checks were green", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeReadFailing(1, "Post https://api.github.com/graphql: EOF\n")
		h.writeRead(2, `[{"name":"test","bucket":"pass"}]`)

		result := h.runWithFakeSleep("42", head, "--interval", "1")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "checks: all pass at "+head)
	})

	t.Run("backoff stops growing at WAIT_FOR_CHECKS_MAX_BACKOFF", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.extraEnv = map[string]string{"WAIT_FOR_CHECKS_MAX_BACKOFF": "3"}
		for attempt := 1; attempt <= 4; attempt++ {
			h.writeReadFailing(attempt, "HTTP 500: Internal Server Error\n")
		}
		h.writeRead(5, `[{"name":"test","bucket":"pass"}]`)

		result := h.runWithFakeSleep("42", head, "--interval", "1")

		assertStatus(t, result, 0)
		if got := h.fakeSleeps(); !slices.Equal(got, []string{"1", "2", "3", "3"}) {
			t.Errorf("sleep calls = %v, want backoff capped at 3s", got)
		}
	})

	t.Run("invalid WAIT_FOR_CHECKS_MAX_BACKOFF is a usage error", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.extraEnv = map[string]string{"WAIT_FOR_CHECKS_MAX_BACKOFF": "0"}

		result := h.run("42", head)

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "WAIT_FOR_CHECKS_MAX_BACKOFF must be a positive whole number")
		if got := h.plainReads(); got != 0 {
			t.Errorf("plain reads = %d on a usage error, want 0", got)
		}
	})

	t.Run("empty, invalid, and unrecognized reads retry", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeRead(1, `[]`)
		h.writeRead(2, `not json`)
		h.writeRead(3, `[{"name":"test","bucket":"weird"}]`)
		h.writeRead(4, `[{"name":"test","bucket":"pass"}]`)

		result := h.runWithFakeSleep("42", head, "--interval", "1")

		assertStatus(t, result, 0)
		if got := h.plainReads(); got != 4 {
			t.Errorf("plain reads = %d, want 4", got)
		}
	})

	t.Run("stops when the PR head moves during the wait", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeHead(1, head)
		h.writeHead(2, moved)
		h.writeRead(1, `[{"name":"test","bucket":"pass"}]`)

		result := h.run("42", head)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr,
			"head moved from "+head+" to "+moved)
		assertNotContains(t, "stdout", result.Stdout, "checks: all pass")
	})

	t.Run("refuses a head that does not match the requested commit", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeHead(1, moved)
		h.writeRead(1, `[{"name":"test","bucket":"pass"}]`)

		result := h.run("42", head)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "head is "+moved+", not "+head)
		assertNotContains(t, "stdout", result.Stdout, "checks: all pass")
		if got := h.plainReads(); got != 0 {
			t.Errorf("plain reads = %d for a different head, want 0", got)
		}
	})

	t.Run("a transient head read failure retries instead of failing the wait", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeHeadFailing(1, "HTTP 502: Bad Gateway\n")
		h.writeHead(2, head)
		h.writeHead(3, head)
		h.writeRead(1, `[{"name":"test","bucket":"pass"}]`)

		result := h.runWithFakeSleep("42", head, "--interval", "1")

		assertStatus(t, result, 0)
		assertContains(t, "stderr", result.Stderr, "could not read the head of PR #42; retrying")
	})

	t.Run("a persistent head read failure times out", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeHeadFailingAlways("HTTP 502: Bad Gateway\n")

		result := h.run("42", head, "--timeout", "1", "--interval", "1")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "timed out after 1s")
	})

	t.Run("times out while checks stay pending", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeReadDelay(1, 1100)
		h.writeRead(1, `[{"name":"test","bucket":"pending"}]`)

		result := h.run("42", head, "--timeout", "1", "--interval", "1")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "timed out after 1s")
	})

	t.Run("uses the requested interval", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeRead(1, `[{"name":"test","bucket":"pending"}]`)
		h.writeRead(2, `[{"name":"test","bucket":"pass"}]`)

		result := h.runWithFakeSleep("42", head, "--interval", "7")

		assertStatus(t, result, 0)
		if got := h.fakeSleeps(); !slices.Equal(got, []string{"7"}) {
			t.Errorf("sleep calls = %v, want one 7s interval delay", got)
		}
	})

	t.Run("-h prints usage", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)

		result := h.run("-h")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "Usage:")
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
				if got := h.plainReads(); got != 0 {
					t.Errorf("plain reads = %d on a usage error, want 0", got)
				}
			})
		}
	})
}

// waitForChecksHarness drives the poller with a fake gh whose answers come from
// numbered fixture files under WAIT_FOR_CHECKS_DIR.
type waitForChecksHarness struct {
	t            *testing.T
	workDir      string
	dataDir      string
	argvPath     string
	sleepLogPath string
	extraEnv     map[string]string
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
	env := map[string]string{
		"WAIT_FOR_CHECKS_FAKE_GH": "1",
		"WAIT_FOR_CHECKS_DIR":     h.dataDir,
		"GH_ARGV":                 h.argvPath,
		"PATH":                    BinDir(h.t, "gh") + string(os.PathListSeparator) + envOption("PATH"),
	}
	maps.Copy(env, h.extraEnv)
	return RunScript(h.t, h.workDir, env, repositoryScript(h.t, "wait-for-checks.sh"), args...)
}

// runWithFakeSleep runs the poller with a fake sleep on PATH that records its
// arguments instead of waiting, so a test can assert the retry delays without
// spending them in wall time.
func (h *waitForChecksHarness) runWithFakeSleep(args ...string) ScriptResult {
	h.t.Helper()
	_ = os.Remove(h.argvPath)
	_ = os.Remove(h.sleepLogPath)
	env := map[string]string{
		"WAIT_FOR_CHECKS_FAKE_GH":   "1",
		"WAIT_FOR_CHECKS_DIR":       h.dataDir,
		"WAIT_FOR_CHECKS_SLEEP_LOG": h.sleepLogPath,
		"GH_ARGV":                   h.argvPath,
		"PATH": BinDir(h.t, "gh") + string(os.PathListSeparator) +
			BinDir(h.t, "sleep") + string(os.PathListSeparator) + envOption("PATH"),
	}
	maps.Copy(env, h.extraEnv)
	return RunScript(h.t, h.workDir, env, repositoryScript(h.t, "wait-for-checks.sh"), args...)
}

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

func waitForChecksFakeSleep(args []string) (string, string, int) {
	for _, env := range []string{"WAIT_FOR_CHECKS_SLEEP_LOG", "WAIT_FOR_GREPTILE_SLEEP_LOG"} {
		logPath := envOption(env)
		if logPath == "" {
			continue
		}
		file, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return "", "fake sleep: open log: " + err.Error() + "\n", 1
		}
		_, _ = file.WriteString(strings.Join(args, " ") + "\n")
		_ = file.Close()
	}
	return "", "", 0
}

func (h *waitForChecksHarness) writeRead(attempt int, body string) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.dataDir, "read-"+itoa(attempt)+".json"), body+"\n")
}

func (h *waitForChecksHarness) writeRequiredRead(attempt int, body string) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.dataDir, "required-"+itoa(attempt)+".json"), body+"\n")
}

func (h *waitForChecksHarness) writeReadFailing(attempt int, message string) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.dataDir, "read-"+itoa(attempt)+".status"), "1\n")
	writeDoc(h.t, filepath.Join(h.dataDir, "read-"+itoa(attempt)+".json"), message)
}

func (h *waitForChecksHarness) writeReadDelay(attempt, delayMillis int) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.dataDir, "read-"+itoa(attempt)+".delay-ms"), itoa(delayMillis)+"\n")
}

func (h *waitForChecksHarness) writeHead(view int, sha string) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.dataDir, "head-"+itoa(view)), sha+"\n")
}

func (h *waitForChecksHarness) writeHeadFailing(view int, message string) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.dataDir, "head-"+itoa(view)+".error"), message)
}

func (h *waitForChecksHarness) writeHeadFailingAlways(message string) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.dataDir, "head.error"), message)
}

// plainReads returns how many non-required checks reads the script made.
func (h *waitForChecksHarness) plainReads() int {
	h.t.Helper()
	return strings.Count(h.argv(), "pr checks 42 --json")
}

func (h *waitForChecksHarness) argv() string {
	return readText(h.t, h.argvPath)
}

// waitForChecksFakeGh serves `gh pr checks` and `gh pr view` for the poller. It
// activates only under WAIT_FOR_CHECKS_FAKE_GH so every other harness keeps the
// shared fake's behaviour.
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
	required := waitForChecksHasFlag(args, "--required")
	readPath, err := waitForChecksReadPath(dir, required)
	if err != nil {
		return true, "", "fake gh: record the checks read: " + err.Error() + "\n", 1
	}
	readBase := strings.TrimSuffix(readPath, ".json")
	if delay, err := strconv.Atoi(strings.TrimSpace(waitForChecksReadOptional(
		readBase + ".delay-ms"))); err == nil && delay > 0 {
		//testenv:allow the fake read dwells to cross the poller's timeout
		time.Sleep(time.Duration(delay) * time.Millisecond)
	}
	body, ok := waitForChecksReadFixture(readPath)
	if !ok {
		return true, "", "fake gh: no checks fixture " + filepath.Base(readPath) + "\n", 1
	}
	if readStatus := waitForChecksReadStatus(readBase + ".status"); readStatus != 0 {
		return true, "", body, readStatus
	}
	return true, body, "", 0
}

func waitForChecksReadPath(dir string, required bool) (string, error) {
	if !required {
		attempt, err := waitForChecksBumpCount(filepath.Join(dir, "read-count"))
		if err != nil {
			return "", err
		}
		return filepath.Join(dir, "read-"+itoa(attempt)+".json"), nil
	}
	if plain := waitForChecksCount(filepath.Join(dir, "read-count")); plain > 0 {
		if _, err := os.Stat(filepath.Join(dir, "required-"+itoa(plain)+".json")); err == nil {
			return filepath.Join(dir, "required-"+itoa(plain)+".json"), nil
		}
		return filepath.Join(dir, "read-"+itoa(plain)+".json"), nil
	}
	attempt, err := waitForChecksBumpCount(filepath.Join(dir, "required-count"))
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "required-"+itoa(attempt)+".json"), nil
}

func waitForChecksHeadResponse(dir string) (bool, string, string, int) {
	view, err := waitForChecksBumpCount(filepath.Join(dir, "head-view-count"))
	if err != nil {
		return true, "", "fake gh: record the head view: " + err.Error() + "\n", 1
	}
	if message := waitForChecksReadOptional(filepath.Join(dir, "head.error")); message != "" {
		return true, "", message, 1
	}
	if message := waitForChecksReadOptional(filepath.Join(dir, "head-"+itoa(view)+".error")); message != "" {
		return true, "", message, 1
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

const defaultWaitForChecksHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func waitForChecksReadFixture(path string) (string, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return string(data), true
}

func waitForChecksReadOptional(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(data)
}

func waitForChecksReadStatus(path string) int {
	status, err := strconv.Atoi(strings.TrimSpace(waitForChecksReadOptional(path)))
	if err != nil {
		return 0
	}
	return status
}

func waitForChecksHasFlag(args []string, flag string) bool {
	return slices.Contains(args, flag)
}

func waitForChecksBumpCount(path string) (int, error) {
	count := waitForChecksCount(path) + 1
	if err := os.WriteFile(path, []byte(itoa(count)+"\n"), 0o600); err != nil {
		return count, err
	}
	return count, nil
}

func waitForChecksCount(path string) int {
	data, _ := os.ReadFile(path)
	count, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	return count
}
