package scripts

import (
	"errors"
	"io"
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
		"RUN_LOCK":                    filepath.Join(dir, ".run.lock"),
		"RUN_LOCK_HEARTBEAT_SECONDS":  "30",
		"RUN_LOCK_STALE_SECONDS":      "600",
		"RUN_LOCK_TERM_GRACE_SECONDS": "10",
		"RUN_LOCK_WAIT_SECONDS":       "0",
	}
	maps.Copy(pinned, env)
	return pinned
}

// runUnderLock drives scripts/with-run-lock.sh in dir.
func runUnderLock(t *testing.T, dir string, env map[string]string, args ...string) ScriptResult {
	t.Helper()
	return RunScript(t, dir, lockEnvironment(t, dir, env), repositoryScript(t, "with-run-lock.sh"), args...)
}

// runLockResolution drives --print-lock with no explicit path, so the
// script has to resolve the git common directory itself.
func runLockResolution(t *testing.T, dir string) ScriptResult {
	t.Helper()
	return RunScript(
		t,
		dir,
		map[string]string{"RUN_LOCK": ""},
		repositoryScript(t, "with-run-lock.sh"),
		"--print-lock",
	)
}

func TestRunLock(t *testing.T) {
	t.Parallel()

	lockPath := func(dir string) string { return filepath.Join(dir, ".run.lock") }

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
		result := runUnderLock(t, dir, nil, "sh", "-c", "echo ran")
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
		result := runUnderLock(t, dir, nil, "sh", "-c", "exit 7")
		if result.Status != 7 {
			t.Fatalf("exit status = %d, want 7 (stderr: %s)", result.Status, result.Stderr)
		}
		assertLockGone(t, dir)
	})

	t.Run("refuses a held lock naming owner and path", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeRunLock(t, dir, "host=other pid=123", "other", time.Now())
		result := runUnderLock(t, dir, nil, "sh", "-c", "echo should-not-run")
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

	t.Run("waits for a held lock to free and then runs", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeRunLock(t, dir, "host=other pid=123", "other", time.Now())
		go func() {
			//testenv:allow the simulated holder must free the lock while the wrapper polls
			time.Sleep(2 * time.Second)
			_ = os.RemoveAll(lockPath(dir))
		}()
		result := runUnderLock(
			t,
			dir,
			map[string]string{"RUN_LOCK_WAIT_SECONDS": "20"},
			"sh", "-c", "echo ran",
		)
		if result.Status != 0 {
			t.Fatalf("exit status = %d, want 0 (stderr: %s)", result.Status, result.Stderr)
		}
		if !strings.Contains(result.Stdout, "ran") {
			t.Errorf("stdout = %q, want the command to run once the lock freed", result.Stdout)
		}
		assertLockGone(t, dir)
	})

	t.Run("times out waiting for a held lock", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeRunLock(t, dir, "host=other pid=123", "other", time.Now())
		result := runUnderLock(
			t,
			dir,
			map[string]string{"RUN_LOCK_WAIT_SECONDS": "1"},
			"sh", "-c", "echo should-not-run",
		)
		if result.Status != 75 {
			t.Fatalf("exit status = %d, want 75 (stderr: %s)", result.Status, result.Stderr)
		}
		if strings.Contains(result.Stdout, "should-not-run") {
			t.Errorf("the command ran while the lock was held: %q", result.Stdout)
		}
		if !strings.Contains(result.Stderr, "timed out") {
			t.Errorf("stderr = %q, want a timeout notice", result.Stderr)
		}
		if !strings.Contains(result.Stderr, "host=other pid=123") {
			t.Errorf("stderr = %q, want it to name the holder", result.Stderr)
		}
	})

	t.Run("refuses a stale lock with the manual recovery", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeRunLock(t, dir, "host=dead pid=9", "dead", time.Now().Add(-time.Hour))
		result := runUnderLock(
			t,
			dir,
			map[string]string{"RUN_LOCK_STALE_SECONDS": "1"},
			"sh",
			"-c",
			"echo should-not-run",
		)
		if result.Status != 75 {
			t.Fatalf("exit status = %d, want 75 (stderr: %s)", result.Status, result.Stderr)
		}
		if strings.Contains(result.Stdout, "should-not-run") {
			t.Errorf("the command ran on a stale lock: %q", result.Stdout)
		}
		output := result.Stdout + result.Stderr
		if !strings.Contains(output, "is stale") {
			t.Errorf("output %q does not call the lock stale", output)
		}
		if !strings.Contains(output, "rm -rf '"+lockPath(dir)+"'") {
			t.Errorf("output %q does not name the manual recovery", output)
		}
		if !strings.Contains(output, "not taken over automatically") {
			t.Errorf("output %q does not explain why there is no takeover", output)
		}
		if _, err := os.Stat(lockPath(dir)); err != nil {
			t.Errorf("the stale lock was removed (stat err: %v)", err)
		}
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
		result := runUnderLock(
			t,
			dir,
			map[string]string{"RUN_LOCK_STALE_SECONDS": "0"},
			"sh",
			"-c",
			"echo should-not-run",
		)
		if result.Status != 75 {
			t.Fatalf("exit status = %d, want 75 (stderr: %s)", result.Status, result.Stderr)
		}
		if !strings.Contains(result.Stderr, "is stale") {
			t.Errorf("stderr = %q, want the lock refused as stale", result.Stderr)
		}
		if _, err := os.Stat(filepath.Join(dir, "pwned")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a heartbeat was evaluated as a shell expression (stat err: %v)", err)
		}
	})
}

// TestRunLockPublishingLock pins both halves of the release window: an ownerless
// lock directory is a successor still publishing its owner and heartbeat, not a
// stale lock. A contender that inspects during that window must retry and then
// acquire the released path, instead of calling the lock stale and exiting 75
// while the path is free.
func TestRunLockPublishingLock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	lock := runLockPath(dir)
	if err := os.MkdirAll(lock, 0o755); err != nil {
		t.Fatalf("create the publishing lock directory: %v", err)
	}

	cmd := startUnderLock(t, dir, map[string]string{"RUN_LOCK_WAIT_SECONDS": "20"},
		"sh", "-c", "echo contender-ran")
	done := make(chan error, 1)
	go func() { done <- cmd.reap() }()

	// The contender inspects the ownerless directory well before this: an
	// immediate stale judgment (two reads a second apart) has already run.
	time.Sleep(3 * time.Second) //testenv:allow the publishing window is measured in real seconds
	writeRunLock(t, dir, "host=holder pid=1", "holder", time.Now())
	time.Sleep(500 * time.Millisecond) //testenv:allow the released path must be observed by a later poll
	if err := os.RemoveAll(lock); err != nil {
		t.Fatalf("release the publishing lock: %v", err)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the contender did not acquire the released lock: %v\n%s", err, readText(t, cmd.logPath))
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the contender never finished")
	}
	if log := readText(t, cmd.logPath); !strings.Contains(log, "contender-ran") {
		t.Errorf("the command did not run after the lock released:\n%s", log)
	}
	if _, err := os.Stat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the contender left the lock behind (stat err: %v)", err)
	}
}

// TestRunLockHostileFiles pins that a guest-writable lock directory cannot
// block the wrapper or write through a link: a FIFO (directly or through a
// symlink), a dangling symlink, or an oversized heartbeat is unreadable, and the
// lock is refused as stale without creating the link's target. The symlink cases
// split the guards: a link to a host file pins read_bounded's own symlink check,
// while the link-to-FIFO and dangling-link cases pin the regular-file test and
// the absence of a hang.
func TestRunLockHostileFiles(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		mutate func(t *testing.T, lock string)
		verify func(t *testing.T, lock, log string)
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
			name: "symlink to a FIFO owner is not opened",
			mutate: func(t *testing.T, lock string) {
				t.Helper()
				target := filepath.Join(lock, "fifo-target")
				if err := syscall.Mkfifo(target, 0o644); err != nil {
					t.Fatalf("create FIFO target: %v", err)
				}
				path := filepath.Join(lock, "owner")
				if err := os.Remove(path); err != nil {
					t.Fatalf("remove owner: %v", err)
				}
				if err := os.Symlink("fifo-target", path); err != nil {
					t.Fatalf("link owner to the FIFO: %v", err)
				}
			},
		},
		{
			name: "dangling symlink owner does not create its target",
			mutate: func(t *testing.T, lock string) {
				t.Helper()
				path := filepath.Join(lock, "owner")
				if err := os.Remove(path); err != nil {
					t.Fatalf("remove owner: %v", err)
				}
				if err := os.Symlink(filepath.Join(lock, "dangling-target"), path); err != nil {
					t.Fatalf("link owner to a missing target: %v", err)
				}
			},
			verify: func(t *testing.T, lock, _ string) {
				t.Helper()
				if _, err := os.Lstat(filepath.Join(lock, "dangling-target")); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("the read followed a dangling symlink and created its target (stat err: %v)", err)
				}
			},
		},
		{
			name: "symlink to a regular owner file",
			mutate: func(t *testing.T, lock string) {
				t.Helper()
				outside := filepath.Join(filepath.Dir(lock), "host-owner")
				// The id matches the fresh heartbeat writeRunLock wrote, so an
				// unfollowed link would make the lock look live and print the
				// host file as the owner.
				if err := os.WriteFile(outside, []byte("host=secret-host pid=1 id=fifo\n"), 0o644); err != nil {
					t.Fatalf("write host owner file: %v", err)
				}
				path := filepath.Join(lock, "owner")
				if err := os.Remove(path); err != nil {
					t.Fatalf("remove owner: %v", err)
				}
				if err := os.Symlink(outside, path); err != nil {
					t.Fatalf("link owner to the host file: %v", err)
				}
			},
			verify: func(t *testing.T, _, log string) {
				t.Helper()
				if strings.Contains(log, "secret-host") {
					t.Errorf("the read followed a symlink to a host file:\n%s", log)
				}
			},
		},
		{
			name: "oversized heartbeat is not read as a live beat",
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
			writeRunLock(t, dir, "host=fifo pid=1", "fifo", time.Now())
			testCase.mutate(t, runLockPath(dir))

			cmd := startUnderLock(t, dir,
				map[string]string{"RUN_LOCK_STALE_SECONDS": "1"},
				"sh", "-c", "echo should-not-run")
			done := make(chan error, 1)
			go func() { done <- cmd.reap() }()
			select {
			case err := <-done:
				exitErr, ok := errors.AsType[*exec.ExitError](err)
				if !ok || exitErr.ExitCode() != 75 {
					t.Errorf("the wrapper did not refuse the stale lock: %v\n%s", err, readText(t, cmd.logPath))
				}
			case <-time.After(15 * time.Second):
				t.Fatal("the wrapper blocked on a hostile lock entry")
			}
			log := readText(t, cmd.logPath)
			if !strings.Contains(log, "is stale") {
				t.Errorf("the unreadable lock was not refused as stale:\n%s", log)
			}
			if strings.Contains(log, "should-not-run") {
				t.Errorf("the command ran on an unreadable lock:\n%s", log)
			}
			if testCase.verify != nil {
				testCase.verify(t, runLockPath(dir), log)
			}
		})
	}
}

// TestRunLockResolution pins the lock path across the layouts the launcher
// binds: a checkout (the checkout root is mounted), an outside worktree (its
// shared git dir is mounted at its host path), and a bare layout (the common dir
// itself is mounted).
func TestRunLockResolution(t *testing.T) {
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

		want := filepath.Join(repo, ".git", ".run.lock")
		for name, dir := range map[string]string{"main checkout": repo, "outside worktree": worktree} {
			result := runLockResolution(t, dir)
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

		want := filepath.Join(bare, ".run.lock")
		for name, dir := range map[string]string{"bare root": bare, "bare layout worktree": worktree} {
			result := runLockResolution(t, dir)
			if result.Status != 0 {
				t.Fatalf("%s: exit status = %d, want 0 (stderr: %s)", name, result.Status, result.Stderr)
			}
			if got := strings.TrimSpace(result.Stdout); got != want {
				t.Errorf("%s: lock path = %q, want %q", name, got, want)
			}
		}
	})
}

// TestRunLockPathErrors pins how a bad lock path is rejected without running the
// command.
func TestRunLockPathErrors(t *testing.T) {
	t.Parallel()

	t.Run("refuses to run when the common dir cannot be resolved", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		result := RunScript(t, dir, map[string]string{"RUN_LOCK": ""},
			repositoryScript(t, "with-run-lock.sh"), "sh", "-c", "echo should-not-run")
		if result.Status != 2 {
			t.Fatalf("exit status = %d, want 2 (stderr: %s)", result.Status, result.Stderr)
		}
		if !strings.Contains(result.Stderr, "cannot resolve") {
			t.Errorf("stderr = %q, want the refusal to name the unresolvable common dir", result.Stderr)
		}
		if strings.Contains(result.Stdout, "should-not-run") {
			t.Errorf("the command ran without a lock: %q", result.Stdout)
		}
		if _, err := os.Stat(filepath.Join(dir, ".run.lock")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a fallback lock was created (stat err: %v)", err)
		}
	})

	t.Run("a creation failure names the real error, not a held lock", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		missing := filepath.Join(dir, "missing", "lock")
		result := runUnderLock(t, dir, map[string]string{"RUN_LOCK": missing}, "sh", "-c", "echo should-not-run")
		if result.Status != 2 {
			t.Fatalf("exit status = %d, want 2 (stderr: %s)", result.Status, result.Stderr)
		}
		output := result.Stdout + result.Stderr
		if !strings.Contains(output, "cannot create") {
			t.Errorf("output %q does not report the creation failure", output)
		}
		if strings.Contains(output, "another run holds") {
			t.Errorf("output %q blames a held lock", output)
		}
		if strings.Contains(result.Stdout, "should-not-run") {
			t.Errorf("the command ran without a lock: %q", result.Stdout)
		}
	})

	t.Run("a persistent creation failure does not spin while waiting", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		parent := filepath.Join(dir, "not-a-directory")
		if err := os.WriteFile(parent, []byte("x\n"), 0o644); err != nil {
			t.Fatalf("write the non-directory parent: %v", err)
		}
		cmd := startUnderLock(t, dir, map[string]string{
			"RUN_LOCK":              filepath.Join(parent, "lock"),
			"RUN_LOCK_WAIT_SECONDS": "20",
		}, "sh", "-c", "echo should-not-run")
		done := make(chan error, 1)
		go func() { done <- cmd.reap() }()
		select {
		case err := <-done:
			exitErr, ok := errors.AsType[*exec.ExitError](err)
			if !ok || exitErr.ExitCode() != 2 {
				t.Errorf("exit = %v, want 2 (log:\n%s)", err, readText(t, cmd.logPath))
			}
		case <-time.After(15 * time.Second):
			t.Fatal("the wrapper spun on a persistent creation failure instead of reporting it")
		}
		log := readText(t, cmd.logPath)
		if !strings.Contains(log, "cannot create") {
			t.Errorf("output does not report the creation failure:\n%s", log)
		}
		if strings.Contains(log, "should-not-run") {
			t.Errorf("the command ran without a lock:\n%s", log)
		}
	})

	t.Run("a relative lock path is rejected", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		result := runUnderLock(
			t,
			dir,
			map[string]string{"RUN_LOCK": "relative.lock"},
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
}

// TestRunLockErrors pins the failures that must not be mistaken for a held
// lock.
func TestRunLockErrors(t *testing.T) {
	t.Parallel()
	t.Run("each timing value is validated separately", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		result := runUnderLock(t, dir, map[string]string{"RUN_LOCK_STALE_SECONDS": "1:2"},
			"sh", "-c", "echo should-not-run")
		if result.Status != 2 {
			t.Fatalf("exit status = %d, want 2 (stderr: %s)", result.Status, result.Stderr)
		}
		if !strings.Contains(result.Stderr, "RUN_LOCK_STALE_SECONDS") {
			t.Errorf("stderr = %q, want it to name the invalid setting", result.Stderr)
		}
		if strings.Contains(result.Stdout, "should-not-run") {
			t.Errorf("the command ran with an invalid timing value: %q", result.Stdout)
		}

		// Zero grace is refused: it would SIGKILL the command before worker
		// process groups such as gomutants' can drain, releasing the lock while
		// they still run.
		zeroDir := t.TempDir()
		zero := runUnderLock(t, zeroDir, map[string]string{"RUN_LOCK_TERM_GRACE_SECONDS": "0"},
			"sh", "-c", "echo should-not-run")
		if zero.Status != 2 {
			t.Fatalf("zero grace: exit status = %d, want 2 (stderr: %s)", zero.Status, zero.Stderr)
		}
		if !strings.Contains(zero.Stderr, "RUN_LOCK_TERM_GRACE_SECONDS") {
			t.Errorf("stderr = %q, want it to name the invalid setting", zero.Stderr)
		}
		if strings.Contains(zero.Stdout, "should-not-run") {
			t.Errorf("the command ran with a zero grace: %q", zero.Stdout)
		}
	})

	t.Run("the wait value is validated", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		result := runUnderLock(t, dir, map[string]string{"RUN_LOCK_WAIT_SECONDS": "soon"},
			"sh", "-c", "echo should-not-run")
		if result.Status != 2 {
			t.Fatalf("exit status = %d, want 2 (stderr: %s)", result.Status, result.Stderr)
		}
		if !strings.Contains(result.Stderr, "RUN_LOCK_WAIT_SECONDS") {
			t.Errorf("stderr = %q, want it to name the invalid wait", result.Stderr)
		}
		if strings.Contains(result.Stdout, "should-not-run") {
			t.Errorf("the command ran with an invalid wait: %q", result.Stdout)
		}
	})

	t.Run("a stale threshold that cannot outrun the heartbeat is warned about", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		result := runUnderLock(t, dir, map[string]string{
			"RUN_LOCK_STALE_SECONDS":     "10",
			"RUN_LOCK_HEARTBEAT_SECONDS": "30",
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
		lock := runLockPath(dir)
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
		result := runUnderLock(t, dir, nil, "sh", "-c", "echo should-not-run")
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
		writeRunLock(t, dir, "host=x pid=1 \x1b[31mevil", "other", time.Now())
		result := runUnderLock(t, dir, nil, "sh", "-c", "echo should-not-run")
		if result.Status != 75 {
			t.Fatalf("exit status = %d, want 75 (stderr: %s)", result.Status, result.Stderr)
		}
		if strings.Contains(result.Stdout+result.Stderr, "\x1b") {
			t.Errorf("output carries the raw escape sequence: %q", result.Stdout+result.Stderr)
		}
	})
}

// startUnderLock launches the lock script as a real child process so a test
// can signal it. Output goes to a per-process file, not a pipe: a test kills the
// wrapper while its command keeps running, and a pipe would make Wait block on
// the surviving grandchild.
func startUnderLock(t *testing.T, dir string, env map[string]string, args ...string) *lockProcess {
	t.Helper()
	return startUnderLockExtra(t, dir, env, nil, args...)
}

// startUnderLockExtra is startUnderLock with descriptors inherited by the
// wrapper and its command, so a test can watch them close by EOF.
func startUnderLockExtra(
	t *testing.T,
	dir string,
	env map[string]string,
	extraFiles []*os.File,
	args ...string,
) *lockProcess {
	t.Helper()
	script := repositoryScript(t, "with-run-lock.sh")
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
		overlayEnvironment(
			testutil.GitIsolationEnvironment(os.Environ()),
			isolatedConfigOverlay(lockEnvironment(t, dir, env)),
		),
	) //testenv:allow the child lock process needs the caller's PATH, like RunScript's own child
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.ExtraFiles = extraFiles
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

// startUnderLockAndProbe starts the wrapper with an inherited pipe. eof
// closes only when every process holding the write end is gone, which is
// independent evidence for a descendant that outlives the wrapper (a zombie
// pid check would not see a surviving TERM-ignoring process).
func startUnderLockAndProbe(
	t *testing.T,
	dir string,
	env map[string]string,
	args ...string,
) (*lockProcess, <-chan struct{}) {
	t.Helper()
	readEnd, writeEnd, err := os.Pipe()
	if err != nil {
		t.Fatalf("create the descendant probe pipe: %v", err)
	}
	process := startUnderLockExtra(t, dir, env, []*os.File{writeEnd}, args...)
	if err := writeEnd.Close(); err != nil {
		t.Fatalf("close the parent's probe write end: %v", err)
	}
	t.Cleanup(func() { _ = readEnd.Close() })
	eof := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, readEnd)
		close(eof)
	}()
	return process, eof
}

// waitForEOF fails unless every holder of the probe pipe's write end is gone
// within timeout.
func waitForEOF(t *testing.T, eof <-chan struct{}, timeout time.Duration) {
	t.Helper()
	select {
	case <-eof:
	case <-time.After(timeout):
		t.Fatal("a descendant survived the wrapper (the probe pipe never reached EOF)")
	}
}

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

// processAlive reports whether pid names a running process. A zombie still
// answers signal 0, so the state from ps decides: a reaped-but-not-yet-gone
// process is dead for the test's purpose.
func processAlive(pid int) bool {
	if err := syscall.Kill(pid, 0); err != nil { //testenv:allow the lock test inspects a real child process it started
		return false
	}
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return false
	}
	return !strings.HasPrefix(strings.TrimSpace(string(out)), "Z")
}

// writeRunLock seeds a lock directory owned by owner under token.
func writeRunLock(t *testing.T, dir, owner, token string, heartbeat time.Time) {
	t.Helper()
	lock := runLockPath(dir)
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

func runLockPath(dir string) string { return filepath.Join(dir, ".run.lock") }

func runLockOwnerLine(t *testing.T, dir string) string {
	t.Helper()
	return strings.TrimSpace(readText(t, filepath.Join(runLockPath(dir), "owner")))
}

// TestRunLockOwnership pins what happens when a run's lock is replaced
// (for example by the manual recovery of a lock it still holds).
func TestRunLockOwnership(t *testing.T) {
	t.Parallel()
	lockPath := runLockPath
	ownerLine := runLockOwnerLine
	t.Run("a run whose lock is replaced stops its own tree and leaves the replacement alone", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		pidFile := filepath.Join(dir, "first.pid")
		// The first owner beats every second, so it notices a stolen lock within
		// one heartbeat interval.
		first := startUnderLock(t, dir, map[string]string{"RUN_LOCK_HEARTBEAT_SECONDS": "1"},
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

		// Simulate a manual recovery that replaced a lock its run still holds:
		// move the first owner's lock aside and install a fresh lock at the path.
		if err := os.Rename(lockPath(dir), lockPath(dir)+".test-replaced"); err != nil {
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
			t.Errorf("the replaced run changed the new owner's lock (owner = %q)", got)
		}
	})
}

// TestRunLockProcess pins the lock's behaviour across process lifecycle
// events a unit run cannot reproduce: a SIGKILLed owner and concurrent
// contenders, both of which meet a refused lock rather than a takeover.
func TestRunLockProcess(t *testing.T) {
	t.Parallel()
	lockPath := func(dir string) string { return filepath.Join(dir, ".run.lock") }

	ownerLine := func(t *testing.T, dir string) string {
		t.Helper()
		return strings.TrimSpace(readText(t, filepath.Join(lockPath(dir), "owner")))
	}

	t.Run("a killed run's lock is refused for manual recovery", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		cmd := startUnderLock(t, dir, map[string]string{"RUN_LOCK_HEARTBEAT_SECONDS": "1"}, "sleep", "8")
		waitFor(t, "the lock", func() bool {
			return ownerLine(t, dir) != ""
		})
		if err := cmd.cmd.Process.Kill(); err != nil {
			t.Fatalf("kill the lock owner: %v", err)
		}
		_ = cmd.reap()

		// Let the one-second stale threshold pass.
		time.Sleep(2500 * time.Millisecond) //testenv:allow the stale threshold is measured in real seconds
		result := runUnderLock(
			t,
			dir,
			map[string]string{"RUN_LOCK_STALE_SECONDS": "1"},
			"sh",
			"-c",
			"echo should-not-run",
		)
		if result.Status != 75 {
			t.Fatalf("exit status = %d, want 75 (stderr: %s)", result.Status, result.Stderr)
		}
		if !strings.Contains(result.Stderr, "is stale") {
			t.Errorf("stderr = %q, want the killed run's lock refused as stale", result.Stderr)
		}
		if _, err := os.Stat(lockPath(dir)); err != nil {
			t.Errorf("the stale lock was removed (stat err: %v)", err)
		}
	})

	t.Run("every contender is refused a stale lock", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeRunLock(t, dir, "host=dead pid=9", "dead", time.Now().Add(-time.Hour))

		const contenders = 8
		env := map[string]string{"RUN_LOCK_STALE_SECONDS": "5"}
		processes := make([]*lockProcess, 0, contenders)
		for range contenders {
			processes = append(processes, startUnderLock(t, dir, env, "sh", "-c", "echo should-not-run"))
		}
		for _, process := range processes {
			err := process.reap()
			// A refused run exits 75, which Wait reports as an *exec.ExitError.
			exitErr, ok := errors.AsType[*exec.ExitError](err)
			if !ok || exitErr.ExitCode() != 75 {
				t.Errorf("contender did not exit 75: %v\n%s", err, readText(t, process.logPath))
			}
			if strings.Contains(readText(t, process.logPath), "should-not-run") {
				t.Errorf("a contender ran on a stale lock:\n%s", readText(t, process.logPath))
			}
		}
		if _, err := os.Stat(lockPath(dir)); err != nil {
			t.Errorf("the stale lock was removed (stat err: %v)", err)
		}
	})
}

// TestRunLockTermination pins what the lock guarantees when the run is
// terminated: the whole command tree stops, and the lock is released only after
// it is gone.
func TestRunLockTermination(t *testing.T) {
	t.Parallel()
	t.Run("a terminated run forwards the signal and releases the lock", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		started := filepath.Join(dir, "started")
		cmd := startUnderLock(t, dir, nil,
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
		if _, err := os.Stat(runLockPath(dir)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf(
				"lock still exists after the owner was terminated (stat err: %v); log:\n%s",
				err,
				readText(t, cmd.logPath),
			)
		}
	})

	t.Run("a normal exit waits for a leftover process group", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		pidFile := filepath.Join(dir, "grandchild.pid")
		result := runUnderLock(t, dir, map[string]string{"RUN_LOCK_TERM_GRACE_SECONDS": "1"},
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
		if _, err := os.Stat(runLockPath(dir)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("lock still exists after the tree drained (stat err: %v)", err)
		}
	})

	t.Run("a termination reaches the whole command tree", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		pidFile := filepath.Join(dir, "grandchild.pid")
		// Both the leader and the grandchild ignore TERM, so only the KILL
		// escalation can end them; both inherit the probe pipe.
		cmd, eof := startUnderLockAndProbe(t, dir,
			map[string]string{"RUN_LOCK_TERM_GRACE_SECONDS": "1"},
			"sh", "-c",
			`trap '' TERM; ( trap '' TERM; exec sleep 30 ) & echo $! > "$1"; while :; do sleep 0.2; done`,
			"sh", pidFile)
		waitFor(t, "the lock", func() bool {
			return runLockOwnerLine(t, dir) != ""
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
		waitForEOF(t, eof, 5*time.Second)
		if processAlive(grandchild) {
			t.Errorf("grandchild %d survived the lock owner's termination", grandchild)
		}
		if _, err := os.Stat(runLockPath(dir)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("lock still exists after the tree was terminated (stat err: %v)", err)
		}
	})

	t.Run("the lock is held until a TERM-ignoring tree is killed", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		started := filepath.Join(dir, "started")
		pidFile := filepath.Join(dir, "grandchild.pid")
		cmd, eof := startUnderLockAndProbe(
			t,
			dir,
			map[string]string{"RUN_LOCK_TERM_GRACE_SECONDS": "2"},
			"sh",
			"-c",
			`trap '' TERM; ( trap '' TERM; exec sleep 30 ) & echo $! > "$1"; echo started > "$2"; while :; do sleep 0.2; done`,
			"sh",
			pidFile,
			started,
		)
		waitFor(t, "the command to start", func() bool {
			return readText(t, started) != ""
		})
		if err := cmd.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatalf("signal the lock owner: %v", err)
		}

		// Within the grace period the command tree is still alive, so the lock
		// and its heartbeat must still be there.
		time.Sleep(500 * time.Millisecond) //testenv:allow the grace period is measured in real seconds
		if _, err := os.Stat(runLockPath(dir)); err != nil {
			t.Errorf("lock disappeared before the command tree was gone (stat err: %v)", err)
		}

		done := make(chan error, 1)
		go func() { done <- cmd.reap() }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("the lock script did not escalate within 10s")
		}
		waitForEOF(t, eof, 5*time.Second)
		grandchild, err := strconv.Atoi(strings.TrimSpace(readText(t, pidFile)))
		if err != nil {
			t.Fatalf("parse grandchild pid: %v", err)
		}
		if processAlive(grandchild) {
			t.Errorf("grandchild %d survived the TERM-ignoring tree", grandchild)
		}
		if _, err := os.Stat(runLockPath(dir)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf(
				"lock still exists after the tree was killed (stat err: %v); log:\n%s",
				err,
				readText(t, cmd.logPath),
			)
		}
	})
}
