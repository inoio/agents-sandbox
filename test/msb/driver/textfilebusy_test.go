package driver

import (
	"os"
	"os/exec"
	"path/filepath"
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
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		time.Sleep(20 * time.Millisecond) //testenv:allow the write handle stays open for the first exec attempt
		_ = writer.Close()
	}()
	attempts := 0
	output, err := RunCombinedOutput(func() *exec.Cmd {
		attempts++
		return exec.CommandContext(t.Context(), script)
	})
	<-closed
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
		return exec.CommandContext(t.Context(), "/bin/sh", "-c", "printf failed; exit 7") //testenv:allow probes a real command that exits non-zero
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
