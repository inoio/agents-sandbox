package git

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"testing"
)

func TestStderr(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "command error", err: &CommandError{Stderr: "fatal: boom"}, want: "fatal: boom"},
		{name: "command error without stderr", err: &CommandError{}, want: ""},
		{name: "wrapped command error", err: fmt.Errorf("wrap: %w", &CommandError{Stderr: "inner"}), want: "inner"},
		{name: "exec exit error", err: &exec.ExitError{Stderr: []byte("raw stderr")}, want: "raw stderr"},
		{name: "plain error", err: errors.New("plain"), want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Stderr(tt.err); got != tt.want {
				t.Fatalf("Stderr(%v) = %q, want %q", tt.err, got, tt.want)
			}
		})
	}
}

func TestExitStatus(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want int
	}{
		{name: "plain error", err: errors.New("plain"), want: 1},
		{name: "command error status", err: &CommandError{ExitCode: 128}, want: 128},
		{name: "command error zero status", err: &CommandError{ExitCode: 0}, want: 1},
		{name: "command error negative status", err: &CommandError{ExitCode: -3}, want: 1},
		{name: "wrapped command error", err: fmt.Errorf("wrap: %w", &CommandError{ExitCode: 7}), want: 7},
		{name: "exec exit error", err: &exec.ExitError{}, want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ExitStatus(tt.err); got != tt.want {
				t.Fatalf("ExitStatus(%v) = %d, want %d", tt.err, got, tt.want)
			}
		})
	}
}

func TestExitStatusExecExitError(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestExitStatusHelperProcess$")
	//testenv:allow the re-exec'd helper child inherits the parent environment
	cmd.Env = append(os.Environ(), "GIT_EXIT_STATUS_HELPER=1")
	err := cmd.Run()
	if err == nil {
		t.Fatal("expected helper process to fail")
	}
	if _, ok := errors.AsType[*exec.ExitError](err); !ok {
		t.Fatalf("err = %v (%T), want *exec.ExitError", err, err)
	}
	if got := ExitStatus(err); got != 7 {
		t.Fatalf("ExitStatus = %d, want 7", got)
	}
}

func TestExitStatusHelperProcess(t *testing.T) {
	//testenv:allow reads the helper-process guard the child sets
	if os.Getenv("GIT_EXIT_STATUS_HELPER") != "1" {
		t.Skip("helper process only")
	}
	os.Exit(7)
}

func TestCommandError(t *testing.T) {
	if got := (&CommandError{Stderr: " fatal\n", ExitCode: 128}).Error(); got != "fatal" {
		t.Fatalf("Error() = %q, want trimmed stderr", got)
	}
	if got := (&CommandError{ExitCode: 128}).Error(); got != "git exited with status 128" {
		t.Fatalf("Error() = %q, want status message", got)
	}
}
