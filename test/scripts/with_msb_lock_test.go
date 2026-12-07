package scripts

import (
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

// lockEnvironment pins the lock to dir, whatever the caller exported, and pins
// the timing defaults before the test's own overrides.
func lockEnvironment(t *testing.T, dir string, env map[string]string) map[string]string {
	t.Helper()
	pinned := map[string]string{
		"MSB_RUN_LOCK":                    filepath.Join(dir, ".msb-run.lock"),
		"MSB_RUN_LOCK_HEARTBEAT_SECONDS":  "30",
		"MSB_RUN_LOCK_STALE_SECONDS":      "600",
		"MSB_RUN_LOCK_TERM_GRACE_SECONDS": "10",
	}
	maps.Copy(pinned, env)
	return pinned
}

// runWithMsbLock drives scripts/with-msb-lock.sh in dir.
func runWithMsbLock(t *testing.T, dir string, env map[string]string, args ...string) ScriptResult {
	t.Helper()
	return RunScript(t, dir, lockEnvironment(t, dir, env), repositoryScript(t, "with-msb-lock.sh"), args...)
}

// runWithMsbLockResolution drives --print-lock with no explicit path, so the
// script has to resolve the git common directory itself.
func runWithMsbLockResolution(t *testing.T, dir string) ScriptResult {
	t.Helper()
	return RunScript(
		t,
		dir,
		map[string]string{"MSB_RUN_LOCK": ""},
		repositoryScript(t, "with-msb-lock.sh"),
		"--print-lock",
	)
}

func TestWithMsbLock(t *testing.T) {
	t.Parallel()

	lockPath := func(dir string) string { return filepath.Join(dir, ".msb-run.lock") }

	assertLockGone := func(t *testing.T, dir string) {
		t.Helper()
		_, err := os.Stat(lockPath(dir))
		if !errors.Is(err, os.ErrNotExist) {
			t.Errorf("lock %s still exists after the run (stat err: %v)", lockPath(dir), err)
		}
	}

	t.Run("runs the command and releases the lock", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		result := runWithMsbLock(t, dir, nil, "sh", "-c", "echo ran")
		if result.Status != 0 {
			t.Fatalf("exit status = %d, want 0 (stderr: %s)", result.Status, result.Stderr)
		}
		if !strings.Contains(result.Stdout, "ran") {
			t.Errorf("stdout = %q, want it to contain the command output", result.Stdout)
		}
		assertLockGone(t, dir)
	})

	t.Run("propagates the command exit status", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		result := runWithMsbLock(t, dir, nil, "sh", "-c", "exit 7")
		if result.Status != 7 {
			t.Fatalf("exit status = %d, want 7 (stderr: %s)", result.Status, result.Stderr)
		}
		assertLockGone(t, dir)
	})

	t.Run("refuses a held lock naming owner and path", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeMsbLock(t, dir, "host=other pid=123", "other", time.Now())
		result := runWithMsbLock(t, dir, nil, "sh", "-c", "echo should-not-run")
		if result.Status != 75 {
			t.Fatalf("exit status = %d, want 75 (stderr: %s)", result.Status, result.Stderr)
		}
		if strings.Contains(result.Stdout, "should-not-run") {
			t.Errorf("the command ran while the lock was held: %q", result.Stdout)
		}
		output := result.Stdout + result.Stderr
		if !strings.Contains(output, lockPath(dir)) {
			t.Errorf("output %q does not name the lock path %s", output, lockPath(dir))
		}
		if !strings.Contains(output, "host=other pid=123") {
			t.Errorf("output %q does not name the owner", output)
		}
	})

	t.Run("takes over a stale lock", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeMsbLock(t, dir, "host=dead pid=9", "dead", time.Now().Add(-time.Hour))
		result := runWithMsbLock(
			t,
			dir,
			map[string]string{"MSB_RUN_LOCK_STALE_SECONDS": "1"},
			"sh",
			"-c",
			"echo took-over",
		)
		if result.Status != 0 {
			t.Fatalf("exit status = %d, want 0 (stderr: %s)", result.Status, result.Stderr)
		}
		if !strings.Contains(result.Stdout, "took-over") {
			t.Errorf("stdout = %q, want the command to have run", result.Stdout)
		}
		assertLockGone(t, dir)
	})

	t.Run("a non-numeric heartbeat is treated as stale, not evaluated", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		lock := lockPath(dir)
		if err := os.MkdirAll(lock, 0o755); err != nil {
			t.Fatalf("create lock dir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(lock, "owner"), []byte("host=x pid=1 id=x\n"), 0o644); err != nil {
			t.Fatalf("write owner: %v", err)
		}
		injection := "x[$(touch " + filepath.Join(dir, "pwned") + ")]"
		if err := os.WriteFile(filepath.Join(lock, "heartbeat.x"), []byte(injection+"\n"), 0o644); err != nil {
			t.Fatalf("write heartbeat: %v", err)
		}
		result := runWithMsbLock(t, dir, map[string]string{"MSB_RUN_LOCK_STALE_SECONDS": "0"}, "sh", "-c", "echo ran")
		if result.Status != 0 {
			t.Fatalf("exit status = %d, want 0 (stderr: %s)", result.Status, result.Stderr)
		}
		if _, err := os.Stat(filepath.Join(dir, "pwned")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a heartbeat was evaluated as a shell expression (stat err: %v)", err)
		}
	})
}

// TestWithMsbLockHostileFiles pins that a guest-writable lock directory cannot
// block the wrapper: a FIFO or an oversized heartbeat is unreadable, not a hang.
func TestWithMsbLockHostileFiles(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		mutate func(t *testing.T, lock string)
	}{
		{
			name: "FIFO owner",
			mutate: func(t *testing.T, lock string) {
				t.Helper()
				path := filepath.Join(lock, "owner")
				if err := os.Remove(path); err != nil {
					t.Fatalf("remove owner: %v", err)
				}
				if err := syscall.Mkfifo(path, 0o644); err != nil {
					t.Fatalf("create owner FIFO: %v", err)
				}
			},
		},
		{
			name: "FIFO heartbeat",
			mutate: func(t *testing.T, lock string) {
				t.Helper()
				path := filepath.Join(lock, "heartbeat.fifo")
				if err := os.Remove(path); err != nil {
					t.Fatalf("remove heartbeat: %v", err)
				}
				if err := syscall.Mkfifo(path, 0o644); err != nil {
					t.Fatalf("create heartbeat FIFO: %v", err)
				}
			},
		},
		{
			name: "oversized heartbeat",
			mutate: func(t *testing.T, lock string) {
				t.Helper()
				if err := os.WriteFile(
					filepath.Join(lock, "heartbeat.fifo"),
					[]byte(strings.Repeat("9", 1<<20)),
					0o644,
				); err != nil {
					t.Fatalf("write oversized heartbeat: %v", err)
				}
			},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeMsbLock(t, dir, "host=fifo pid=1", "fifo", time.Now())
			testCase.mutate(t, msbLockPath(dir))

			cmd := startWithMsbLock(t, dir,
				map[string]string{"MSB_RUN_LOCK_STALE_SECONDS": "1"},
				"sh", "-c", "echo ran")
			done := make(chan error, 1)
			go func() { done <- cmd.reap() }()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("the wrapper failed: %v\n%s", err, readText(t, cmd.logPath))
				}
			case <-time.After(15 * time.Second):
				t.Fatal("the wrapper blocked on a hostile lock entry")
			}
			if !strings.Contains(readText(t, cmd.logPath), "ran") {
				t.Errorf(
					"the command did not run after the unreadable lock was taken over:\n%s",
					readText(t, cmd.logPath),
				)
			}
		})
	}
}

// TestWithMsbLockResolution pins the lock path across the layouts the launcher
// binds: a checkout (the checkout root is mounted), an outside worktree (its
// shared git dir is mounted at its host path), and a bare layout (the common dir
// itself is mounted).
func TestWithMsbLockResolution(t *testing.T) {
	t.Parallel()
	t.Run("print-lock resolves the shared git dir from a checkout and an outside worktree", func(t *testing.T) {
		t.Parallel()
		repo := t.TempDir()
		gitInit(t, repo)
		gitConfig(t, repo, "user.name", "Test User")
		gitConfig(t, repo, "user.email", "test@example.com")
		if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("x\n"), 0o644); err != nil {
			t.Fatalf("write tracked file: %v", err)
		}
		gitWriteAndCommit(t, repo, "initial")

		// The worktree is outside the checkout, so the launcher binds it as its own
		// checkout and mounts the shared git dir at its host path.
		worktree := filepath.Join(t.TempDir(), "wt")
		gitRun(t, repo, "worktree", "add", worktree)

		want := filepath.Join(repo, ".git", ".msb-run.lock")
		for name, dir := range map[string]string{"main checkout": repo, "outside worktree": worktree} {
			result := runWithMsbLockResolution(t, dir)
			if result.Status != 0 {
				t.Fatalf("%s: exit status = %d, want 0 (stderr: %s)", name, result.Status, result.Stderr)
			}
			if got := strings.TrimSpace(result.Stdout); got != want {
				t.Errorf("%s: lock path = %q, want %q", name, got, want)
			}
		}
	})

	t.Run("print-lock resolves the bare root's common dir for a bare layout", func(t *testing.T) {
		t.Parallel()
		repo := t.TempDir()
		gitInit(t, repo)
		gitConfig(t, repo, "user.name", "Test User")
		gitConfig(t, repo, "user.email", "test@example.com")
		if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("x\n"), 0o644); err != nil {
			t.Fatalf("write tracked file: %v", err)
		}
		gitWriteAndCommit(t, repo, "initial")

		bare := filepath.Join(t.TempDir(), "repo.git")
		gitRun(t, repo, "clone", "--bare", "-q", repo, bare)
		worktree := filepath.Join(t.TempDir(), "wt")
		gitRun(t, bare, "worktree", "add", worktree)

		want := filepath.Join(bare, ".msb-run.lock")
		for name, dir := range map[string]string{"bare root": bare, "bare layout worktree": worktree} {
			result := runWithMsbLockResolution(t, dir)
			if result.Status != 0 {
				t.Fatalf("%s: exit status = %d, want 0 (stderr: %s)", name, result.Status, result.Stderr)
			}
			if got := strings.TrimSpace(result.Stdout); got != want {
				t.Errorf("%s: lock path = %q, want %q", name, got, want)
			}
		}
	})
}

// TestWithMsbLockErrors pins the failures that must not be mistaken for a held
// lock.
func TestWithMsbLockErrors(t *testing.T) {
	t.Parallel()
	t.Run("refuses to run when the common dir cannot be resolved", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		result := RunScript(t, dir, map[string]string{"MSB_RUN_LOCK": ""},
			repositoryScript(t, "with-msb-lock.sh"), "sh", "-c", "echo should-not-run")
		if result.Status != 2 {
			t.Fatalf("exit status = %d, want 2 (stderr: %s)", result.Status, result.Stderr)
		}
		if !strings.Contains(result.Stderr, "cannot resolve") {
			t.Errorf("stderr = %q, want the refusal to name the unresolvable common dir", result.Stderr)
		}
		if strings.Contains(result.Stdout, "should-not-run") {
			t.Errorf("the command ran without a lock: %q", result.Stdout)
		}
		if _, err := os.Stat(filepath.Join(dir, ".msb-run.lock")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a fallback lock was created (stat err: %v)", err)
		}
	})

	t.Run("a creation failure names the real error, not a held lock", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		missing := filepath.Join(dir, "missing", "lock")
		result := runWithMsbLock(t, dir, map[string]string{"MSB_RUN_LOCK": missing}, "sh", "-c", "echo should-not-run")
		if result.Status != 2 {
			t.Fatalf("exit status = %d, want 2 (stderr: %s)", result.Status, result.Stderr)
		}
		output := result.Stdout + result.Stderr
		if !strings.Contains(output, "cannot create") {
			t.Errorf("output %q does not report the creation failure", output)
		}
		if strings.Contains(output, "another msb run holds") {
			t.Errorf("output %q blames a held lock", output)
		}
		if strings.Contains(result.Stdout, "should-not-run") {
			t.Errorf("the command ran without a lock: %q", result.Stdout)
		}
	})

	t.Run("a relative lock path is rejected", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		result := runWithMsbLock(
			t,
			dir,
			map[string]string{"MSB_RUN_LOCK": "relative.lock"},
			"sh",
			"-c",
			"echo should-not-run",
		)
		if result.Status != 2 {
			t.Fatalf("exit status = %d, want 2 (stderr: %s)", result.Status, result.Stderr)
		}
		if !strings.Contains(result.Stderr, "absolute") {
			t.Errorf("stderr = %q, want it to require an absolute path", result.Stderr)
		}
		if strings.Contains(result.Stdout, "should-not-run") {
			t.Errorf("the command ran with a relative lock path: %q", result.Stdout)
		}
	})

	t.Run("a stale threshold that cannot outrun the heartbeat is warned about", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		result := runWithMsbLock(t, dir, map[string]string{
			"MSB_RUN_LOCK_STALE_SECONDS":     "10",
			"MSB_RUN_LOCK_HEARTBEAT_SECONDS": "30",
		}, "sh", "-c", "echo ran")
		if result.Status != 0 {
			t.Fatalf("exit status = %d, want 0 (stderr: %s)", result.Status, result.Stderr)
		}
		if !strings.Contains(result.Stderr, "not greater than") {
			t.Errorf("stderr = %q, want a warning about the stale threshold", result.Stderr)
		}
	})

	t.Run("the held-lock owner line is bounded", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		lock := msbLockPath(dir)
		if err := os.MkdirAll(lock, 0o755); err != nil {
			t.Fatalf("create lock dir: %v", err)
		}
		owner := "host=big pid=1 id=big " + strings.Repeat("A", 300) + "TAILMARKER"
		if err := os.WriteFile(filepath.Join(lock, "owner"), []byte(owner+"\n"), 0o644); err != nil {
			t.Fatalf("write owner: %v", err)
		}
		if err := os.WriteFile(
			filepath.Join(lock, "heartbeat.big"),
			[]byte(strconv.FormatInt(time.Now().Unix(), 10)+"\n"),
			0o644,
		); err != nil {
			t.Fatalf("write heartbeat: %v", err)
		}
		result := runWithMsbLock(t, dir, nil, "sh", "-c", "echo should-not-run")
		if result.Status != 75 {
			t.Fatalf("exit status = %d, want 75 (stderr: %s)", result.Status, result.Stderr)
		}
		output := result.Stdout + result.Stderr
		if strings.Contains(output, "TAILMARKER") {
			t.Errorf("output carries the unbounded tail of the owner line: %q", output)
		}
		if len(output) > 2048 {
			t.Errorf("output is %d bytes, want the owner line bounded", len(output))
		}
	})

	t.Run("the held-lock owner line is sanitized", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeMsbLock(t, dir, "host=x pid=1 \x1b[31mevil", "other", time.Now())
		result := runWithMsbLock(t, dir, nil, "sh", "-c", "echo should-not-run")
		if result.Status != 75 {
			t.Fatalf("exit status = %d, want 75 (stderr: %s)", result.Status, result.Stderr)
		}
		if strings.Contains(result.Stdout+result.Stderr, "\x1b") {
			t.Errorf("output carries the raw escape sequence: %q", result.Stdout+result.Stderr)
		}
	})
}

// startWithMsbLock launches the lock script as a real child process so a test
// can signal it. Output goes to a per-process file, not a pipe: a test kills the
// wrapper while its command keeps running, and a pipe would make Wait block on
// the surviving grandchild.
func startWithMsbLock(t *testing.T, dir string, env map[string]string, args ...string) *lockProcess {
	t.Helper()
	script := repositoryScript(t, "with-msb-lock.sh")
	// Read the script so cmd/go records it as a test-cache input, as RunScript does.
	if _, err := os.ReadFile(script); err != nil {
		t.Fatalf("read script %s: %v", script, err)
	}
	logPath := filepath.Join(t.TempDir(), "process.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatalf("open process log: %v", err)
	}
	cmd := exec.Command("bash", append([]string{script}, args...)...)
	cmd.Dir = dir
	cmd.Env = withRaceExitSleepDisabled(
		overlayEnvironment(testutil.GitIsolationEnvironment(os.Environ()), lockEnvironment(t, dir, env)),
	) //testenv:allow the child lock process needs the caller's PATH, like RunScript's own child
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		t.Fatalf("start lock script: %v", err)
	}
	// A test may wait from a goroutine (to bound a stop), so Wait must be safe to
	// call concurrently with the cleanup's reap.
	process := &lockProcess{cmd: cmd, wait: sync.OnceValue(cmd.Wait), logPath: logPath}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = process.wait()
		_ = logFile.Close()
		if t.Failed() {
			t.Logf("lock script %v output:\n%s", args, readText(t, logPath))
		}
	})
	return process
}

// lockProcess is a running lock script whose Wait is safe to call more than once
// and from more than one goroutine.
type lockProcess struct {
	cmd     *exec.Cmd
	wait    func() error
	logPath string
}

func (p *lockProcess) reap() error { return p.wait() }

// waitFor polls cond for up to five seconds, or fails the test.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	const timeout = 5 * time.Second
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(
			20 * time.Millisecond,
		) //testenv:allow the lock heartbeat is wall-clock based; polling it must let real time pass
	}
	t.Fatalf("timed out after %s waiting for %s", timeout, what)
}

func processAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil //testenv:allow the lock test inspects a real child process it started
}

// writeMsbLock seeds a lock directory owned by owner under token.
func writeMsbLock(t *testing.T, dir, owner, token string, heartbeat time.Time) {
	t.Helper()
	lock := msbLockPath(dir)
	if err := os.MkdirAll(lock, 0o755); err != nil {
		t.Fatalf("create lock dir: %v", err)
	}
	line := owner + " id=" + token + "\n"
	if err := os.WriteFile(filepath.Join(lock, "owner"), []byte(line), 0o644); err != nil {
		t.Fatalf("write owner: %v", err)
	}
	if err := os.WriteFile(
		filepath.Join(lock, "heartbeat."+token),
		[]byte(strconv.FormatInt(heartbeat.Unix(), 10)+"\n"),
		0o644,
	); err != nil {
		t.Fatalf("write heartbeat: %v", err)
	}
}

func msbLockPath(dir string) string { return filepath.Join(dir, ".msb-run.lock") }

func msbLockOwnerLine(t *testing.T, dir string) string {
	t.Helper()
	return strings.TrimSpace(readText(t, filepath.Join(msbLockPath(dir), "owner")))
}

// TestWithMsbLockOwnership pins what happens when a run loses its lock to a
// takeover, or when a takeover displaces a live lock.
func TestWithMsbLockOwnership(t *testing.T) {
	lockPath := msbLockPath
	ownerLine := msbLockOwnerLine
	t.Run("a run that loses its lock stops its own tree and leaves the successor alone", func(t *testing.T) {
		dir := t.TempDir()
		pidFile := filepath.Join(dir, "first.pid")
		// The first owner beats every second, so it notices a stolen lock within
		// one heartbeat interval.
		first := startWithMsbLock(t, dir, map[string]string{"MSB_RUN_LOCK_HEARTBEAT_SECONDS": "1"},
			"sh", "-c", "echo $$ > \"$1\"; exec sleep 30", "sh", pidFile)
		waitFor(t, "the first owner", func() bool {
			return ownerLine(t, dir) != ""
		})
		waitFor(t, "the first owner's command", func() bool {
			return readText(t, pidFile) != ""
		})
		commandPID, err := strconv.Atoi(strings.TrimSpace(readText(t, pidFile)))
		if err != nil {
			t.Fatalf("parse command pid: %v", err)
		}

		// Simulate the takeover deterministically: move the first owner's lock
		// aside and install a successor at the path.
		if err := os.Rename(lockPath(dir), lockPath(dir)+".test-takeover"); err != nil {
			t.Fatalf("move the first owner's lock aside: %v", err)
		}
		if err := os.MkdirAll(lockPath(dir), 0o755); err != nil {
			t.Fatalf("create the successor lock: %v", err)
		}
		successorOwner := "host=successor pid=999 id=successor"
		if err := os.WriteFile(
			filepath.Join(lockPath(dir), "owner"), []byte(successorOwner+"\n"), 0o644,
		); err != nil {
			t.Fatalf("write the successor owner: %v", err)
		}
		if err := os.WriteFile(
			filepath.Join(lockPath(dir), "heartbeat.successor"),
			[]byte(strconv.FormatInt(time.Now().Unix(), 10)+"\n"),
			0o644,
		); err != nil {
			t.Fatalf("write the successor heartbeat: %v", err)
		}

		// Losing ownership must stop the run, not let it continue unlocked.
		done := make(chan error, 1)
		go func() { done <- first.reap() }()
		select {
		case err := <-done:
			if err == nil {
				t.Error("the run that lost its lock exited successfully, want a terminated run")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the run that lost its lock kept running")
		}
		if processAlive(commandPID) {
			t.Errorf("the run's command %d survived the loss of the lock", commandPID)
		}
		if got := ownerLine(t, dir); got != successorOwner {
			t.Errorf("former owner changed the successor's lock (owner = %q)", got)
		}
	})

	t.Run("a live lock moved aside is never nested into an occupied path", func(t *testing.T) {
		dir := t.TempDir()
		writeMsbLock(t, dir, "host=dead pid=9", "dead", time.Now().Add(-time.Hour))
		cmd := startWithMsbLock(t, dir, map[string]string{
			"MSB_RUN_LOCK_STALE_SECONDS":             "60",
			"MSB_RUN_LOCK_TEST_ASIDE_WINDOW_SECONDS": "2",
		}, "sh", "-c", "echo should-not-run")

		asides, err := filepath.Glob(lockPath(dir) + ".stale.*")
		if err != nil {
			t.Fatalf("glob the aside directory: %v", err)
		}
		waitFor(t, "the takeover rename", func() bool {
			asides, err = filepath.Glob(lockPath(dir) + ".stale.*")
			return err == nil && len(asides) == 1
		})
		aside := asides[0]

		// The moved directory turns out to be live, and a third contender takes
		// the now-free path before it is judged.
		if err := os.WriteFile(filepath.Join(aside, "heartbeat.dead"),
			[]byte(strconv.FormatInt(time.Now().Unix(), 10)+"\n"), 0o644); err != nil {
			t.Fatalf("refresh the moved lock's heartbeat: %v", err)
		}
		if err := os.MkdirAll(lockPath(dir), 0o755); err != nil {
			t.Fatalf("create the third contender's lock: %v", err)
		}
		thirdOwner := "host=third pid=777 id=third"
		if err := os.WriteFile(filepath.Join(lockPath(dir), "owner"), []byte(thirdOwner+"\n"), 0o644); err != nil {
			t.Fatalf("write the third contender's owner: %v", err)
		}

		done := make(chan error, 1)
		go func() { done <- cmd.reap() }()
		select {
		case err := <-done:
			exitErr, ok := errors.AsType[*exec.ExitError](err)
			if !ok || exitErr.ExitCode() != 75 {
				t.Fatalf("exit = %v, want 75", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the refused takeover did not exit")
		}
		log := readText(t, cmd.logPath)
		if !strings.Contains(log, "must be stopped") {
			t.Errorf("output %q does not warn about the displaced live lock", log)
		}
		if _, err := os.Stat(filepath.Join(lockPath(dir), filepath.Base(aside))); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the live lock was nested into %s (stat err: %v)", lockPath(dir), err)
		}
		if got := ownerLine(t, dir); got != thirdOwner {
			t.Errorf("the third contender's owner changed (owner = %q)", got)
		}
		if strings.Contains(log, "should-not-run") {
			t.Errorf("the command ran while the lock was contended: %q", log)
		}
	})
}

// TestWithMsbLockProcess pins the lock's behaviour across process lifecycle
// events a unit run cannot reproduce: a SIGKILLed owner, a takeover, and
// concurrent contenders.
func TestWithMsbLockProcess(t *testing.T) {
	lockPath := func(dir string) string { return filepath.Join(dir, ".msb-run.lock") }

	ownerLine := func(t *testing.T, dir string) string {
		t.Helper()
		return strings.TrimSpace(readText(t, filepath.Join(lockPath(dir), "owner")))
	}

	t.Run("a killed run does not hold the lock forever", func(t *testing.T) {
		dir := t.TempDir()
		cmd := startWithMsbLock(t, dir, map[string]string{"MSB_RUN_LOCK_HEARTBEAT_SECONDS": "1"}, "sleep", "8")
		waitFor(t, "the lock", func() bool {
			return ownerLine(t, dir) != ""
		})
		if err := cmd.cmd.Process.Kill(); err != nil {
			t.Fatalf("kill the lock owner: %v", err)
		}
		_ = cmd.reap()

		// Let the one-second stale threshold pass. A heartbeat that survives its
		// owner keeps refreshing, so the lock would never age out.
		time.Sleep(2500 * time.Millisecond) //testenv:allow the stale threshold is measured in real seconds
		result := runWithMsbLock(
			t,
			dir,
			map[string]string{"MSB_RUN_LOCK_STALE_SECONDS": "1"},
			"sh",
			"-c",
			"echo took-over",
		)
		if result.Status != 0 {
			t.Fatalf("a killed run's lock was not taken over: status = %d (stderr: %s)", result.Status, result.Stderr)
		}
		if !strings.Contains(result.Stdout, "took-over") {
			t.Errorf("stdout = %q, want the command to have run", result.Stdout)
		}
	})

	t.Run("exactly one of many contenders takes over a stale lock", func(t *testing.T) {
		dir := t.TempDir()
		lock := lockPath(dir)
		if err := os.MkdirAll(lock, 0o755); err != nil {
			t.Fatalf("create lock dir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(lock, "owner"), []byte("host=dead pid=9 id=dead\n"), 0o644); err != nil {
			t.Fatalf("write owner: %v", err)
		}
		old := strconv.FormatInt(time.Now().Add(-time.Hour).Unix(), 10)
		if err := os.WriteFile(filepath.Join(lock, "heartbeat.dead"), []byte(old+"\n"), 0o644); err != nil {
			t.Fatalf("write heartbeat: %v", err)
		}

		const contenders = 8
		env := map[string]string{
			"MSB_RUN_LOCK_STALE_SECONDS":     "5",
			"MSB_RUN_LOCK_HEARTBEAT_SECONDS": "1",
		}
		processes := make([]*lockProcess, 0, contenders)
		for range contenders {
			processes = append(processes, startWithMsbLock(t, dir, env, "sh", "-c", "sleep 3"))
		}
		winner := 0
		for _, process := range processes {
			err := process.reap()
			// A refused run exits 75, which Wait reports as an *exec.ExitError.
			switch exitErr, ok := errors.AsType[*exec.ExitError](err); {
			case err == nil:
				winner++
			case ok && exitErr.ExitCode() == 75:
			default:
				t.Errorf("contender failed: %v", err)
			}
		}
		if winner != 1 {
			t.Errorf("%d contenders ran, want exactly 1", winner)
		}
	})
}

// TestWithMsbLockTermination pins what the lock guarantees when the run is
// terminated: the whole command tree stops, and the lock is released only after
// it is gone.
func TestWithMsbLockTermination(t *testing.T) {
	t.Run("a terminated run forwards the signal and releases the lock", func(t *testing.T) {
		dir := t.TempDir()
		started := filepath.Join(dir, "started")
		cmd := startWithMsbLock(t, dir, nil,
			"sh", "-c", "echo started > \"$1\"; exec sleep 30", "sh", started)
		waitFor(t, "the command to start", func() bool {
			return readText(t, started) != ""
		})
		if err := cmd.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatalf("signal the lock owner: %v", err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.reap() }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("the lock script did not exit within 5s of SIGTERM")
		}
		if _, err := os.Stat(msbLockPath(dir)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf(
				"lock still exists after the owner was terminated (stat err: %v); log:\n%s",
				err,
				readText(t, cmd.logPath),
			)
		}
	})

	t.Run("a normal exit waits for a leftover process group", func(t *testing.T) {
		dir := t.TempDir()
		pidFile := filepath.Join(dir, "grandchild.pid")
		result := runWithMsbLock(t, dir, map[string]string{"MSB_RUN_LOCK_TERM_GRACE_SECONDS": "1"},
			"sh", "-c", "sleep 30 & echo $! > \"$1\"; exit 0", "sh", pidFile)
		if result.Status != 0 {
			t.Fatalf("exit status = %d, want 0 (stderr: %s)", result.Status, result.Stderr)
		}
		grandchild, err := strconv.Atoi(strings.TrimSpace(readText(t, pidFile)))
		if err != nil {
			t.Fatalf("parse grandchild pid: %v", err)
		}
		if processAlive(grandchild) {
			t.Errorf("grandchild %d survived the command's direct exit", grandchild)
		}
		if _, err := os.Stat(msbLockPath(dir)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("lock still exists after the tree drained (stat err: %v)", err)
		}
	})

	t.Run("a termination reaches the whole command tree", func(t *testing.T) {
		dir := t.TempDir()
		pidFile := filepath.Join(dir, "grandchild.pid")
		cmd := startWithMsbLock(t, dir, nil,
			"sh", "-c", "sleep 30 & echo $! > \"$1\"; wait", "sh", pidFile)
		waitFor(t, "the lock", func() bool {
			return msbLockOwnerLine(t, dir) != ""
		})
		waitFor(t, "the grandchild pid", func() bool {
			data, err := os.ReadFile(pidFile)
			return err == nil && strings.TrimSpace(string(data)) != ""
		})
		grandchild, err := strconv.Atoi(strings.TrimSpace(readText(t, pidFile)))
		if err != nil {
			t.Fatalf("parse grandchild pid: %v", err)
		}
		if !processAlive(grandchild) {
			t.Fatalf("grandchild %d is not running before the signal", grandchild)
		}

		if err := cmd.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatalf("signal the lock owner: %v", err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.reap() }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("the lock script did not exit within 10s of SIGTERM")
		}
		if processAlive(grandchild) {
			t.Errorf("grandchild %d survived the lock owner's termination", grandchild)
		}
		if _, err := os.Stat(msbLockPath(dir)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("lock still exists after the tree was terminated (stat err: %v)", err)
		}
	})

	t.Run("the lock is held until a TERM-ignoring tree is killed", func(t *testing.T) {
		dir := t.TempDir()
		started := filepath.Join(dir, "started")
		cmd := startWithMsbLock(t, dir, map[string]string{"MSB_RUN_LOCK_TERM_GRACE_SECONDS": "2"},
			"sh", "-c", `trap '' TERM; echo started > "$1"; while :; do sleep 0.2; done`, "sh", started)
		waitFor(t, "the command to start", func() bool {
			return readText(t, started) != ""
		})
		if err := cmd.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatalf("signal the lock owner: %v", err)
		}

		// Within the grace period the command tree is still alive, so the lock
		// and its heartbeat must still be there.
		time.Sleep(500 * time.Millisecond) //testenv:allow the grace period is measured in real seconds
		if _, err := os.Stat(msbLockPath(dir)); err != nil {
			t.Errorf("lock disappeared before the command tree was gone (stat err: %v)", err)
		}

		done := make(chan error, 1)
		go func() { done <- cmd.reap() }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("the lock script did not escalate within 10s")
		}
		if _, err := os.Stat(msbLockPath(dir)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf(
				"lock still exists after the tree was killed (stat err: %v); log:\n%s",
				err,
				readText(t, cmd.logPath),
			)
		}
	})
}
