package backport

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommandError(t *testing.T) {
	if got := (&CommandError{Stderr: " fatal: boom\n", ExitCode: 128}).Error(); got != "fatal: boom" {
		t.Fatalf("Error() = %q, want trimmed stderr", got)
	}
	if got := (&CommandError{ExitCode: 7}).Error(); got != "gh exited with status 7" {
		t.Fatalf("Error() = %q, want status message", got)
	}
}

func TestCommandErrorHelpers(t *testing.T) {
	wrapped := fmt.Errorf("wrap: %w", &CommandError{Stderr: "fatal: bad", ExitCode: 128})
	if got := stderrOf(wrapped); got != "fatal: bad" {
		t.Fatalf("stderrOf = %q, want stderr", got)
	}
	if got := exitStatusOf(wrapped); got != 128 {
		t.Fatalf("exitStatusOf = %d, want 128", got)
	}
	if got := stderrOf(errors.New("plain")); got != "" {
		t.Fatalf("stderrOf = %q, want empty", got)
	}
	if got := exitStatusOf(errors.New("plain")); got != 1 {
		t.Fatalf("exitStatusOf = %d, want 1", got)
	}
	zero := &CommandError{ExitCode: 0}
	if got := exitStatusOf(zero); got != 1 {
		t.Fatalf("exitStatusOf zero status = %d, want 1", got)
	}
	exitErr := &exec.ExitError{Stderr: []byte("child stderr")}
	if got := stderrOf(exitErr); got != "child stderr" {
		t.Fatalf("stderrOf exit error = %q, want child stderr", got)
	}
}

func TestCommandExitStatusExecExitError(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestCommandExitHelperProcess$")
	//testenv:allow the re-exec'd helper child inherits the parent environment
	cmd.Env = append(os.Environ(), "GH_COMMAND_EXIT_HELPER=1")
	err := cmd.Run()
	if err == nil {
		t.Fatal("expected helper process to fail")
	}
	if got := exitStatusOf(err); got != 7 {
		t.Fatalf("exitStatusOf = %d, want 7", got)
	}
}

func TestCommandExitStatusSignaled(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestCommandExitHelperProcess$")
	//testenv:allow the re-exec'd helper child inherits the parent environment
	cmd.Env = append(os.Environ(), "GH_COMMAND_EXIT_HELPER=signal")
	err := cmd.Run()
	if err == nil {
		t.Fatal("expected signaled helper process to fail")
	}
	if got := exitStatusOf(err); got != 1 {
		t.Fatalf("exitStatusOf = %d, want 1", got)
	}
}

func TestCommandExitHelperProcess(t *testing.T) {
	mode := os.Getenv("GH_COMMAND_EXIT_HELPER") //testenv:allow reads the helper-process guard the child sets
	switch mode {
	case "1":
		os.Exit(7)
	case "signal":
		process, err := os.FindProcess(os.Getpid())
		if err == nil {
			_ = process.Kill()
		}
		os.Exit(0)
	}
	t.Skip("helper process only")
}

func writeFakeCommand(t *testing.T, dir, name, script string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o750); err != nil {
		t.Fatalf("write fake %s: %v", name, err)
	}
}

func TestDefaultRunGH(t *testing.T) {
	t.Run("captures stdout", func(t *testing.T) {
		dir := t.TempDir()
		writeFakeCommand(t, dir, "gh", "printf 'out\\n\\n'\n")
		t.Setenv("PATH", dir)
		output, err := defaultRunGH("pr", "view", "7")
		if err != nil {
			t.Fatalf("defaultRunGH: %v", err)
		}
		if output != "out" {
			t.Fatalf("output = %q, want out", output)
		}
	})

	t.Run("wraps exit error", func(t *testing.T) {
		dir := t.TempDir()
		writeFakeCommand(t, dir, "gh", "printf 'gh: failed\\n' >&2\nexit 3\n")
		t.Setenv("PATH", dir)
		output, err := defaultRunGH("pr", "view", "7")
		if output != "" {
			t.Fatalf("output = %q, want empty", output)
		}
		commandErr, ok := errors.AsType[*CommandError](err)
		if !ok {
			t.Fatalf("err = %v (%T), want *CommandError", err, err)
		}
		if commandErr.Stderr != "gh: failed\n" || commandErr.ExitCode != 3 {
			t.Fatalf("CommandError = %+v, want stderr and exit status 3", commandErr)
		}
	})

	t.Run("unstartable gh reports operational status and diagnostic", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		output, err := defaultRunGH("pr", "view", "7")
		if output != "" {
			t.Fatalf("output = %q, want empty", output)
		}
		commandErr, ok := errors.AsType[*CommandError](err)
		if !ok {
			t.Fatalf("err = %v (%T), want *CommandError", err, err)
		}
		if commandErr.ExitCode != 2 {
			t.Fatalf("ExitCode = %d, want 2", commandErr.ExitCode)
		}
		if !strings.Contains(commandErr.Stderr, "gh") {
			t.Fatalf("Stderr = %q, want startup diagnostic", commandErr.Stderr)
		}
	})

	t.Run("signaled gh reports status 1", func(t *testing.T) {
		dir := t.TempDir()
		writeFakeCommand(t, dir, "gh", "kill -KILL $$\n")
		t.Setenv("PATH", dir)
		output, err := defaultRunGH("pr", "view", "7")
		if output != "" {
			t.Fatalf("output = %q, want empty", output)
		}
		commandErr, ok := errors.AsType[*CommandError](err)
		if !ok {
			t.Fatalf("err = %v (%T), want *CommandError", err, err)
		}
		if commandErr.ExitCode != 1 {
			t.Fatalf("ExitCode = %d, want 1", commandErr.ExitCode)
		}
	})
}
