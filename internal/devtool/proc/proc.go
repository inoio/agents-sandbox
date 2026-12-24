package proc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

const defaultGrace = time.Second

// clock supplies the timing behavior used for grace waits and process-group
// cleanup. Tests replace the package default to drive waits deterministically.
type clock interface {
	Now() time.Time
	NewTimer(time.Duration) (<-chan time.Time, func())
	Sleep(time.Duration)
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func (realClock) NewTimer(delay time.Duration) (<-chan time.Time, func()) {
	timer := time.NewTimer(delay)
	return timer.C, func() { _ = timer.Stop() }
}

func (realClock) Sleep(delay time.Duration) { time.Sleep(delay) }

var procClock clock = realClock{}

// Options controls one child execution.
type Options struct {
	Dir   string
	Env   []string
	Stdin []byte
	// Grace is the wait between SIGTERM and SIGKILL when ending a process
	// group. Zero uses the default one-second grace.
	Grace time.Duration
}

// Output is the captured output of a finished child.
type Output struct {
	Stdout string
	Stderr string
}

// Error is a failed child invocation carrying stderr and exit status.
type Error struct {
	Stderr   string
	ExitCode int
}

// Error returns the captured stderr, or the exit status when none was written.
func (e *Error) Error() string {
	if message := strings.TrimSpace(e.Stderr); message != "" {
		return message
	}
	return fmt.Sprintf("command exited with status %d", e.ExitCode)
}

// Stderr returns the stderr a failed command wrote.
func Stderr(err error) string {
	if commandErr, ok := errors.AsType[*Error](err); ok {
		return commandErr.Stderr
	}
	return ""
}

// ExitStatus maps a command error to the process exit status it should carry.
func ExitStatus(err error) int {
	if commandErr, ok := errors.AsType[*Error](err); ok {
		return max(commandErr.ExitCode, 1)
	}
	return 1
}

// Run executes argv in its own process group, capturing stdout and stderr to
// temporary files so a descendant that outlives the child cannot hold the
// caller. When ctx ends, the group receives SIGTERM followed by SIGKILL after
// the grace period; after a normal exit, any remaining group members are
// cleaned up the same way.
func Run(ctx context.Context, argv []string, opts Options) (Output, error) {
	if len(argv) == 0 {
		return Output{}, &Error{Stderr: "proc: empty command", ExitCode: 1}
	}
	if err := ctx.Err(); err != nil {
		return Output{}, &Error{Stderr: err.Error(), ExitCode: 1}
	}
	grace := opts.Grace
	if grace <= 0 {
		grace = defaultGrace
	}

	stdoutFile, err := os.CreateTemp("", "devtool-proc-stdout-*")
	if err != nil {
		return Output{}, &Error{Stderr: err.Error(), ExitCode: 1}
	}
	defer func() {
		_ = stdoutFile.Close()
		_ = os.Remove(stdoutFile.Name())
	}()
	stderrFile, err := os.CreateTemp("", "devtool-proc-stderr-*")
	if err != nil {
		return Output{}, &Error{Stderr: err.Error(), ExitCode: 1}
	}
	defer func() {
		_ = stderrFile.Close()
		_ = os.Remove(stderrFile.Name())
	}()

	//nolint:gosec,noctx // Run starts the caller-supplied command in its own process group and cancels it through that group.
	command := exec.Command(argv[0], argv[1:]...)
	command.Dir = opts.Dir
	if opts.Env != nil {
		command.Env = opts.Env
	}
	if opts.Stdin != nil {
		command.Stdin = bytes.NewReader(opts.Stdin)
	}
	command.Stdout = stdoutFile
	command.Stderr = stderrFile
	//nolint:exhaustruct_v5 // only Setpgid is set; the rest keep system defaults
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err := command.Start(); err != nil {
		return Output{}, &Error{Stderr: err.Error(), ExitCode: 2}
	}
	pid := command.Process.Pid
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()

	var waitErr error
	canceled := false
	select {
	case waitErr = <-done:
	case <-ctx.Done():
		canceled = true
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		timeout, stopTimer := procClock.NewTimer(grace)
		select {
		case waitErr = <-done:
			stopTimer()
		case <-timeout:
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			waitErr = <-done
		}
	}
	terminateGroup(pid, grace)

	stdout, _ := os.ReadFile(stdoutFile.Name())
	stderr, _ := os.ReadFile(stderrFile.Name())
	output := Output{Stdout: string(stdout), Stderr: string(stderr)}
	if waitErr == nil && !canceled {
		return output, nil
	}
	exitCode := 1
	if exitErr, ok := errors.AsType[*exec.ExitError](waitErr); ok {
		exitCode = max(exitErr.ExitCode(), 1)
	}
	return output, &Error{Stderr: output.Stderr, ExitCode: exitCode}
}

func terminateGroup(pid int, grace time.Duration) {
	if !groupAlive(pid) {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	if waitForGroupGone(pid, grace) {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	_ = waitForGroupGone(pid, grace)
}

func groupAlive(pid int) bool {
	err := syscall.Kill(-pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func waitForGroupGone(pid int, timeout time.Duration) bool {
	deadline := procClock.Now().Add(timeout)
	for {
		if !groupAlive(pid) {
			return true
		}
		remaining := deadline.Sub(procClock.Now())
		if remaining <= 0 {
			return false
		}
		procClock.Sleep(min(10*time.Millisecond, remaining))
	}
}
