package scripts

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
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
