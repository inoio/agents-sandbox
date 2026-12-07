package scripts

import (
	"errors"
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

// runWithMsbLock drives scripts/with-msb-lock.sh in dir.
func runWithMsbLock(t *testing.T, dir string, env map[string]string, args ...string) ScriptResult {
	t.Helper()
	return RunScript(t, dir, env, repositoryScript(t, "with-msb-lock.sh"), args...)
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

	writeLock := func(t *testing.T, dir, owner string, heartbeat time.Time) {
		t.Helper()
		lock := lockPath(dir)
		if err := os.MkdirAll(lock, 0o755); err != nil {
			t.Fatalf("create lock dir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(lock, "owner"), []byte(owner+"\n"), 0o644); err != nil {
			t.Fatalf("write owner: %v", err)
		}
		if err := os.WriteFile(
			filepath.Join(lock, "heartbeat"),
			[]byte(strconv.FormatInt(heartbeat.Unix(), 10)+"\n"),
			0o644,
		); err != nil {
			t.Fatalf("write heartbeat: %v", err)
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
		writeLock(t, dir, "host=other pid=123", time.Now())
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
		writeLock(t, dir, "host=dead pid=9", time.Now().Add(-time.Hour))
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

	t.Run("print-lock resolves the git common directory from a linked worktree", func(t *testing.T) {
		t.Parallel()
		repo := t.TempDir()
		gitInit(t, repo)
		gitConfig(t, repo, "user.name", "Test User")
		gitConfig(t, repo, "user.email", "test@example.com")
		if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("x\n"), 0o644); err != nil {
			t.Fatalf("write tracked file: %v", err)
		}
		gitWriteAndCommit(t, repo, "initial")

		worktree := filepath.Join(t.TempDir(), "wt")
		gitRun(t, repo, "worktree", "add", worktree)

		for name, dir := range map[string]string{"main checkout": repo, "linked worktree": worktree} {
			result := runWithMsbLock(t, dir, nil, "--print-lock")
			if result.Status != 0 {
				t.Fatalf("%s: exit status = %d, want 0 (stderr: %s)", name, result.Status, result.Stderr)
			}
			if got, want := strings.TrimSpace(result.Stdout), lockPath(repo); got != want {
				t.Errorf("%s: lock path = %q, want %q", name, got, want)
			}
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
		overlayEnvironment(testutil.GitIsolationEnvironment(os.Environ()), env),
	) //testenv:allow the child lock process needs the caller's PATH, like RunScript's own child
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		t.Fatalf("start lock script: %v", err)
	}
	// A test may wait from a goroutine (to bound a stop), so Wait must be safe to
	// call concurrently with the cleanup's reap.
	process := &lockProcess{cmd: cmd, wait: sync.OnceValue(cmd.Wait)}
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
	cmd  *exec.Cmd
	wait func() error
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

// TestWithMsbLockProcess pins the lock's behaviour across process lifecycle
// events a unit run cannot reproduce: a SIGKILLed owner, a takeover, and a
// termination request.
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

	t.Run("a taken-over owner does not release the new owner's lock", func(t *testing.T) {
		dir := t.TempDir()
		// A takes the lock and heartbeats once (interval far beyond the run), so
		// its heartbeat goes stale while it still owns the lock.
		first := startWithMsbLock(t, dir, map[string]string{"MSB_RUN_LOCK_HEARTBEAT_SECONDS": "1000"}, "sleep", "2")
		waitFor(t, "the first owner", func() bool {
			return ownerLine(t, dir) != ""
		})
		time.Sleep(1200 * time.Millisecond) //testenv:allow the first owner's heartbeat ages in real seconds

		second := startWithMsbLock(t, dir, map[string]string{"MSB_RUN_LOCK_STALE_SECONDS": "0"}, "sleep", "4")
		wantOwner := "pid=" + strconv.Itoa(second.cmd.Process.Pid)
		waitFor(t, "the second owner to take over", func() bool {
			return strings.Contains(ownerLine(t, dir), wantOwner)
		})

		if err := first.reap(); err != nil {
			t.Fatalf("first lock script: %v", err)
		}
		time.Sleep(200 * time.Millisecond) //testenv:allow give the exited owner's cleanup a moment to run
		if got := ownerLine(t, dir); !strings.Contains(got, wantOwner) {
			t.Fatalf("first owner's exit removed the second owner's lock (owner = %q)", got)
		}

		if err := second.reap(); err != nil {
			t.Fatalf("second lock script: %v", err)
		}
		if _, err := os.Stat(lockPath(dir)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("lock still exists after the second owner exited (stat err: %v)", err)
		}
	})

	t.Run("a terminated run forwards the signal and releases the lock", func(t *testing.T) {
		dir := t.TempDir()
		cmd := startWithMsbLock(t, dir, nil, "sleep", "30")
		waitFor(t, "the lock", func() bool {
			return ownerLine(t, dir) != ""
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
		if _, err := os.Stat(lockPath(dir)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("lock still exists after the owner was terminated (stat err: %v)", err)
		}
	})
}
