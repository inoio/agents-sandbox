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

// TestWaitForChecks drives `devtool wait-for-checks` through a fake gh: the
// bounded poll of a pull request's checks, bound to the pushed head SHA and
// retrying transport failures until the timeout with backoff.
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
		assertContains(t, "argv", h.argv(), "pr view 42 --json headRefOid,baseRefName,state")
		assertContains(t, "argv", h.argv(), "api repos/{owner}/{repo}/pulls/42")
		if got := h.plainReads(); got != 1 {
			t.Errorf("plain reads = %d, want 1", got)
		}
	})

	t.Run("waits for a pending check and passes when it settles", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeRead(1, `[{"name":"test","bucket":"pending"}]`)
		h.writeRead(2, `[{"name":"test","bucket":"pass"}]`)

		result := h.run("42", head, "--interval", "1")

		assertStatus(t, result, 0)
		assertContains(t, "stderr", result.Stderr, "checks pending; retrying")
		assertContains(t, "stdout", result.Stdout, "checks: all pass at "+head)
		if got := h.plainReads(); got != 2 {
			t.Errorf("plain reads = %d, want 2", got)
		}
	})

	t.Run("required mode reads all checks and skips advisory waits", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeRules("lint")
		h.writeRead(1, `[{"name":"lint","bucket":"pass"},{"name":"mutation (changed lines)","bucket":"pending"}]`)

		result := h.run("42", head, "--required")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "checks: required checks pass at "+head)
		assertContains(t, "argv", h.argv(), "pr checks 42 --json name,bucket,startedAt")
		assertNotContains(t, "argv", h.argv(), "--required")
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
		h.writeRules("lint")
		h.writeRead(1, `[{"name":"lint","bucket":"pass"},{"name":"codecov/patch","bucket":"fail"}]`)

		result := h.run("42", head)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "checks: required checks pass at "+head)
		assertContains(t, "stdout", result.Stdout, "advisory: codecov/patch=fail")
		assertNotContains(t, "stderr", result.Stderr, "a check failed")
	})

	t.Run("a superseded canceled run is ignored in favor of the newer check", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeRules("lint")
		h.writeRead(1, `[
			{"name":"lint","bucket":"cancel","startedAt":"2026-12-17T18:00:00Z"},
			{"name":"lint","bucket":"pass","startedAt":"2026-12-17T19:00:00Z"}
		]`)

		result := h.run("42", head)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "checks: all pass at "+head)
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

	t.Run("stops when the PR is closed without reading checks", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeState(1, "CLOSED")
		h.writeRead(1, `[{"name":"test","bucket":"pass"}]`)

		result := h.run("42", head)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "PR #42 is CLOSED, not OPEN; stopping")
		assertNotContains(t, "stdout", result.Stdout, "checks: all pass")
		if got := h.plainReads(); got != 0 {
			t.Errorf("plain reads = %d for a closed PR, want 0", got)
		}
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

	t.Run("a transient read failure retries and succeeds", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeReadFailing(1, "HTTP 500: Internal Server Error\n")
		h.writeRead(2, `[{"name":"test","bucket":"pass"}]`)

		result := h.run("42", head, "--interval", "1")

		assertStatus(t, result, 0)
		assertContains(t, "stderr", result.Stderr, "checks read failed (checks error); retrying")
		assertContains(t, "stdout", result.Stdout, "checks: all pass at "+head)
		if got := h.plainReads(); got != 2 {
			t.Errorf("plain reads = %d, want 2", got)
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

	t.Run("a blocking gh child is killed at the deadline and the wait times out", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		ticksPath := filepath.Join(h.workDir, "checks-child-ticks.txt")
		h.extraEnv = map[string]string{"WAIT_FOR_CHECKS_TICKS": ticksPath}

		started := time.Now()
		result := h.run("42", head, "--timeout", "1", "--interval", "1")
		elapsed := time.Since(started)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "timed out after 1s")
		if elapsed > 5*time.Second {
			t.Errorf("the wait took %s, want it ended near its 1s timeout", elapsed)
		}
		if !strings.Contains(readText(t, ticksPath), "tick\n") {
			t.Fatal("the fake gh child never started ticking")
		}
		ticks := strings.Count(readText(t, ticksPath), "tick\n")
		time.Sleep(
			300 * time.Millisecond,
		) //testenv:allow a negative observation needs a window to see the child tick again
		if later := strings.Count(readText(t, ticksPath), "tick\n"); later != ticks {
			t.Errorf("the fake gh child kept running after the timeout: %d ticks, then %d", ticks, later)
		}
	})

	t.Run("waits for a missing ruleset required context", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeRules("lint", "test", "race", "deadcode", "changelog", "integration (docker build)", "hermetic")
		h.writeRead(1, `[{"name":"changelog","bucket":"pass"}]`)
		h.writeRead(2, `[
			{"name":"changelog","bucket":"pass"},
			{"name":"lint","bucket":"pass"},
			{"name":"test","bucket":"pass"},
			{"name":"race","bucket":"pass"},
			{"name":"deadcode","bucket":"pass"},
			{"name":"integration (docker build)","bucket":"pass"},
			{"name":"hermetic","bucket":"skipping"}
		]`)

		result := h.run("42", head, "--required", "--interval", "1")

		assertStatus(t, result, 0)
		assertContains(t, "stderr", result.Stderr, "checks pending; retrying in 1s")
		assertContains(t, "stdout", result.Stdout, "checks: required checks pass at "+head)
		assertContains(t, "argv", h.argv(), "api repos/{owner}/{repo}/rules/branches/main")
		if got := h.plainReads(); got != 2 {
			t.Errorf("checks reads = %d, want 2", got)
		}
		assertNotContains(t, "argv", h.argv(), "--required")
	})

	t.Run("default mode waits for a missing required context", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeRules("lint", "test")
		h.writeRead(1, `[{"name":"lint","bucket":"pass"}]`)
		h.writeRead(2, `[{"name":"lint","bucket":"pass"},{"name":"test","bucket":"pass"}]`)

		result := h.run("42", head, "--interval", "1")

		assertStatus(t, result, 0)
		assertContains(t, "stderr", result.Stderr, "checks pending; retrying in 1s")
		assertContains(t, "stdout", result.Stdout, "checks: all pass at "+head)
		if got := h.plainReads(); got != 2 {
			t.Errorf("checks reads = %d, want 2", got)
		}
	})

	t.Run("rules API failure retries until timeout", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.extraEnv = map[string]string{}
		writeDoc(t, filepath.Join(h.dataDir, "rules.error"), "gh: rules failed\n")

		result := h.run("42", head, "--required", "--timeout", "1", "--interval", "1")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "checks read failed (checks error)")
		assertContains(t, "stderr", result.Stderr, "timed out after 1s")
		if got := h.plainReads(); got != 0 {
			t.Errorf("checks reads = %d, want 0", got)
		}
	})

	t.Run("empty ruleset is an error not a pass", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeRules()

		result := h.run("42", head, "--required", "--timeout", "1", "--interval", "1")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "timed out after 1s")
		if result.Stdout != "" {
			t.Errorf("stdout = %q, want empty", result.Stdout)
		}
	})

	t.Run("base movement refuses the verdict", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeRules("test")
		h.writeBase(1, "main")
		h.writeBase(2, "release/1.0")
		h.writeRead(1, `[{"name":"test","bucket":"pass"}]`)

		result := h.run("42", head, "--required")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "base moved from main to release/1.0")
		assertNotContains(t, "stdout", result.Stdout, "checks: required checks pass")
	})

	t.Run("stacked PR reads rules for the trunk base not the parent branch", func(t *testing.T) {
		t.Parallel()
		h := newWaitForChecksHarness(t)
		h.writeBase(1, "feat-parent")
		h.writeBase(2, "feat-parent")
		h.writeStack("main")
		h.writeRules("lint")
		h.writeRead(1, `[{"name":"lint","bucket":"pass"}]`)

		result := h.run("42", head, "--required")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "checks: required checks pass at "+head)
		assertContains(t, "argv", h.argv(), "api repos/{owner}/{repo}/pulls/42")
		assertContains(t, "argv", h.argv(), "api repos/{owner}/{repo}/stacks/900")
		assertContains(t, "argv", h.argv(), "api repos/{owner}/{repo}/rules/branches/main")
		assertNotContains(t, "argv", h.argv(), "/rules/branches/feat-parent")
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
	t        *testing.T
	workDir  string
	dataDir  string
	binDir   string
	argvPath string
	extraEnv map[string]string
}

func newWaitForChecksHarness(t *testing.T) *waitForChecksHarness {
	t.Helper()
	// Build devtool before a caller starts timing a wait: the one-time build
	// otherwise lands inside a deadline subtest's elapsed measurement.
	_ = devtoolBinary(t)
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		t.Fatalf("create data dir: %v", err)
	}
	return &waitForChecksHarness{
		t:        t,
		workDir:  root,
		dataDir:  dataDir,
		binDir:   BinDir(t, "gh"),
		argvPath: filepath.Join(root, "argv.txt"),
	}
}

func (h *waitForChecksHarness) run(args ...string) ScriptResult {
	h.t.Helper()
	_ = os.Remove(h.argvPath)
	env := map[string]string{
		"WAIT_FOR_CHECKS_FAKE_GH": "1",
		"WAIT_FOR_CHECKS_DIR":     h.dataDir,
		"GH_ARGV":                 h.argvPath,
		"PATH":                    h.binDir + string(os.PathListSeparator) + envOption("PATH"),
	}
	maps.Copy(env, h.extraEnv)
	return RunDevtool(h.t, h.workDir, env, append([]string{"wait-for-checks"}, args...)...)
}

func (h *waitForChecksHarness) writeRead(attempt int, body string) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.dataDir, "read-"+itoa(attempt)+".json"), body+"\n")
}

func (h *waitForChecksHarness) writeStack(trunk string) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.dataDir, "pulls.json"), `{"stack":{"number":900}}`+"\n")
	writeDoc(
		h.t,
		filepath.Join(h.dataDir, "stack.json"),
		`{"base":{"ref":`+strconv.Quote(trunk)+`}}`+"\n",
	)
}

func (h *waitForChecksHarness) writeRules(contexts ...string) {
	h.t.Helper()
	entries := make([]string, len(contexts))
	for index, context := range contexts {
		entries[index] = `{"context":` + strconv.Quote(context) + `}`
	}
	writeDoc(
		h.t,
		filepath.Join(h.dataDir, "rules.json"),
		`[[{"type":"required_status_checks","parameters":{"required_status_checks":[`+
			strings.Join(entries, ",")+`]}}]]`+"\n",
	)
}

func (h *waitForChecksHarness) writeReadFailing(attempt int, message string) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.dataDir, "read-"+itoa(attempt)+".status"), "1\n")
	writeDoc(h.t, filepath.Join(h.dataDir, "read-"+itoa(attempt)+".json"), message)
}

func (h *waitForChecksHarness) writeHead(view int, sha string) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.dataDir, "head-"+itoa(view)), sha+"\n")
}

func (h *waitForChecksHarness) writeBase(view int, base string) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.dataDir, "base-"+itoa(view)), base+"\n")
}

func (h *waitForChecksHarness) writeState(view int, state string) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.dataDir, "state-"+itoa(view)), state+"\n")
}

// plainReads returns how many non-required checks reads the command made.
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
	dir := envOption("WAIT_FOR_CHECKS_DIR")
	if args[0] == "api" && strings.Contains(args[1], "/rules/branches/") {
		if message := waitForChecksReadOptional(filepath.Join(dir, "rules.error")); message != "" {
			return true, "", message, 1
		}
		if body, ok := waitForChecksReadFixture(filepath.Join(dir, "rules.json")); ok {
			return true, body, "", 0
		}
		return true, `[[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"test"}]}}]]` + "\n", "", 0
	}
	if args[0] == "api" && strings.Contains(args[1], "/pulls/") {
		if body, ok := waitForChecksReadFixture(filepath.Join(dir, "pulls.json")); ok {
			return true, body, "", 0
		}
		return true, `{"stack":null}` + "\n", "", 0
	}
	if args[0] == "api" && strings.Contains(args[1], "/stacks/") {
		if body, ok := waitForChecksReadFixture(filepath.Join(dir, "stack.json")); ok {
			return true, body, "", 0
		}
		return true, "", "fake gh: no stack fixture\n", 1
	}
	if args[0] != "pr" {
		return false, "", "", 0
	}
	if args[1] == "view" {
		return waitForChecksHeadResponse(dir)
	}
	if args[1] != "checks" {
		return false, "", "", 0
	}
	if ticksPath := envOption("WAIT_FOR_CHECKS_TICKS"); ticksPath != "" {
		for {
			if err := appendLine(ticksPath, "tick"); err != nil {
				return true, "", "fake gh: tick: " + err.Error() + "\n", 1
			}
			time.Sleep(25 * time.Millisecond) //testenv:allow the fake read ticks until the poller kills it
		}
	}
	required := waitForChecksHasFlag(args, "--required")
	readPath, err := waitForChecksReadPath(dir, required)
	if err != nil {
		return true, "", "fake gh: record the checks read: " + err.Error() + "\n", 1
	}
	readBase := strings.TrimSuffix(readPath, ".json")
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
	head := defaultWaitForChecksHead
	for _, path := range []string{
		filepath.Join(dir, "head-"+itoa(view)),
		filepath.Join(dir, "head"),
	} {
		fixture, ok := waitForChecksReadFixture(path)
		if !ok {
			continue
		}
		if status := waitForChecksReadStatus(path + ".status"); status != 0 {
			return true, "", fixture, status
		}
		head = strings.TrimSpace(fixture)
		break
	}
	base := "main"
	for _, path := range []string{
		filepath.Join(dir, "base-"+itoa(view)),
		filepath.Join(dir, "base"),
	} {
		fixture, ok := waitForChecksReadFixture(path)
		if !ok {
			continue
		}
		base = strings.TrimSpace(fixture)
		break
	}
	state := "OPEN"
	for _, path := range []string{
		filepath.Join(dir, "state-"+itoa(view)),
		filepath.Join(dir, "state"),
	} {
		fixture, ok := waitForChecksReadFixture(path)
		if !ok {
			continue
		}
		state = strings.TrimSpace(fixture)
		break
	}
	return true, `{"headRefOid":` + strconv.Quote(head) + `,"baseRefName":` + strconv.Quote(base) +
		`,"state":` + strconv.Quote(state) + `}` + "\n", "", 0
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
