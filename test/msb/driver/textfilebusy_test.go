package driver

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestRunCombinedOutputRetriesTextFileBusy pins the non-PTY retry: another
// test's fork can hold a freshly written script's write descriptor briefly, so
// a direct exec fails with ETXTBSY until the fork execs and closes it. The
// retry must build a fresh command for each attempt, since a failed command
// cannot be reused.
func TestRunCombinedOutputRetriesTextFileBusy(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "launcher")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf ready\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	writer, err := os.OpenFile(script, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	attempts := 0
	var closeErr error
	output, err := RunCombinedOutput(func() *exec.Cmd {
		attempts++
		if attempts == 2 && closeErr == nil {
			closeErr = writer.Close()
		}
		return exec.CommandContext(t.Context(), script)
	})
	if closeErr != nil {
		t.Fatalf("close write handle before retry: %v", closeErr)
	}
	if err != nil {
		t.Fatalf("RunCombinedOutput with a transient write handle: %v", err)
	}
	if string(output) != "ready" {
		t.Errorf("output = %q, want %q", output, "ready")
	}
	if attempts < 2 {
		t.Errorf("attempts = %d, want a retry after the first ETXTBSY", attempts)
	}
}

// TestRunCombinedOutputDoesNotRetryAnExitError pins that the retry is only for
// a failed exec that hit ETXTBSY, not a command that ran and exited non-zero.
func TestRunCombinedOutputDoesNotRetryAnExitError(t *testing.T) {
	attempts := 0
	output, err := RunCombinedOutput(func() *exec.Cmd {
		attempts++
		//testenv:allow the shell intentionally supplies command output and a nonzero exit status
		return exec.CommandContext(t.Context(), "/bin/sh", "-c", "printf failed; exit 7")
	})
	if err == nil {
		t.Fatal("RunCombinedOutput = nil error, want the command's exit error")
	}
	if string(output) != "failed" {
		t.Errorf("output = %q, want %q", output, "failed")
	}
	if attempts != 1 {
		t.Errorf("attempts = %d, want 1 without an ETXTBSY", attempts)
	}
}

func TestTextFileBusyRetryDefaults(t *testing.T) {
	if textFileBusyRetryWindow != time.Second {
		t.Fatalf("textFileBusyRetryWindow = %s, want 1s", textFileBusyRetryWindow)
	}
	if textFileBusyRetryDelay != 2*time.Millisecond {
		t.Fatalf("textFileBusyRetryDelay = %s, want 2ms", textFileBusyRetryDelay)
	}
}

func TestRetryTextFileBusyGivesUpAfterItsWindow(t *testing.T) {
	attempts := 0
	err := retryTextFileBusy(func() error {
		attempts++
		if attempts > 700 {
			return nil
		}
		return &os.PathError{Op: "fork/exec", Path: "launcher", Err: syscall.ETXTBSY}
	})
	if !errors.Is(err, syscall.ETXTBSY) {
		t.Fatalf("retryTextFileBusy() = %v after %d attempts, want the ETXTBSY deadline error", err, attempts)
	}
}
