package proc

import (
	"context"
	"errors"
	"fmt"
	"io"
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

var createTempFile = os.CreateTemp

var kill = syscall.Kill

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

// Error is a failed child invocation carrying stderr, exit status, and
// whether the child was terminated by a signal.
type Error struct {
	Stderr   string
	ExitCode int
	Signaled bool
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

// Run executes argv in its own process group, capturing stdout and stderr to
// temporary files so a descendant that outlives the child cannot hold the
// caller. When ctx ends, the group receives SIGTERM followed by SIGKILL after
// the grace period; after a normal exit, any remaining group members are
// cleaned up the same way.
func Run(ctx context.Context, argv []string, opts Options) (Output, error) {
	if len(argv) == 0 {
		return Output{}, newError("proc: empty command", 1, false)
	}
	if err := ctx.Err(); err != nil {
		return Output{}, newError(err.Error(), 1, false)
	}
	grace := opts.Grace
	if grace <= 0 {
		grace = defaultGrace
	}
	files, err := createProcessFiles(opts.Stdin)
	if err != nil {
		return Output{}, newError(err.Error(), 1, false)
	}
	defer files.cleanup()
	command := newProcessCommand(argv, opts, files)
	if err := ctx.Err(); err != nil {
		return Output{}, newError(err.Error(), 1, false)
	}
	if err := command.Start(); err != nil {
		return Output{}, newError(err.Error(), 2, false)
	}
	pid := command.Process.Pid
	waitErr, canceled := waitForCommand(ctx, command, pid, grace)
	terminateGroup(pid, grace)
	return collectOutput(files, waitErr, canceled)
}

func newError(message string, exitCode int, signaled bool) *Error {
	return &Error{Stderr: message, ExitCode: exitCode, Signaled: signaled}
}

type processFiles struct {
	stdin     *os.File
	stdout    *os.File
	stderr    *os.File
	temporary []*os.File
}

func (files *processFiles) cleanup() {
	for _, file := range files.temporary {
		_ = file.Close()
		_ = os.Remove(file.Name())
	}
}

func createProcessFiles(stdin []byte) (processFiles, error) {
	var files processFiles
	create := func(pattern string) (*os.File, error) {
		file, err := createTempFile("", pattern)
		if err != nil {
			return nil, err
		}
		files.temporary = append(files.temporary, file)
		return file, nil
	}
	if stdin != nil {
		stdinFile, err := create("devtool-proc-stdin-*")
		if err != nil {
			return processFiles{}, err
		}
		if _, err := stdinFile.Write(stdin); err != nil {
			files.cleanup()
			return processFiles{}, err
		}
		if _, err := stdinFile.Seek(0, io.SeekStart); err != nil {
			files.cleanup()
			return processFiles{}, err
		}
		files.stdin = stdinFile
	}
	stdoutFile, err := create("devtool-proc-stdout-*")
	if err != nil {
		files.cleanup()
		return processFiles{}, err
	}
	stderrFile, err := create("devtool-proc-stderr-*")
	if err != nil {
		files.cleanup()
		return processFiles{}, err
	}
	files.stdout = stdoutFile
	files.stderr = stderrFile
	return files, nil
}

func newProcessCommand(argv []string, opts Options, files processFiles) *exec.Cmd {
	//nolint:gosec,noctx // starts the caller-supplied command in its own process group
	command := exec.Command(argv[0], argv[1:]...)
	command.Dir = opts.Dir
	if opts.Env != nil {
		command.Env = opts.Env
	}
	if files.stdin != nil {
		command.Stdin = files.stdin
	}
	command.Stdout = files.stdout
	command.Stderr = files.stderr
	//nolint:exhaustruct_v5 // only Setpgid is set; the rest keep system defaults
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return command
}

func waitForCommand(
	ctx context.Context,
	command *exec.Cmd,
	pid int,
	grace time.Duration,
) (error, bool) {
	done := make(chan error)
	go func() { done <- command.Wait() }()
	select {
	case waitErr := <-done:
		return waitErr, false
	case <-ctx.Done():
		_ = kill(-pid, syscall.SIGTERM)
		timeout, stopTimer := procClock.NewTimer(grace)
		select {
		case waitErr := <-done:
			stopTimer()
			return waitErr, true
		case <-timeout:
			_ = kill(-pid, syscall.SIGKILL)
			return <-done, true
		}
	}
}

func collectOutput(files processFiles, waitErr error, canceled bool) (Output, error) {
	stdout, stdoutErr := readCaptured(files.stdout)
	stderr, stderrErr := readCaptured(files.stderr)
	output := Output{Stdout: string(stdout), Stderr: string(stderr)}
	captureErr := errors.Join(stdoutErr, stderrErr)
	exitCode, signaled := exitDetails(waitErr)
	if captureErr != nil {
		failureStderr := output.Stderr
		if failureStderr != "" && !strings.HasSuffix(failureStderr, "\n") {
			failureStderr += "\n"
		}
		failureStderr += "proc: could not read captured output: " + captureErr.Error() + "\n"
		return output, newError(failureStderr, exitCode, signaled)
	}
	if waitErr == nil && !canceled {
		return output, nil
	}
	return output, newError(output.Stderr, exitCode, signaled)
}

func exitDetails(waitErr error) (int, bool) {
	exitCode := 1
	signaled := false
	if exitErr, ok := errors.AsType[*exec.ExitError](waitErr); ok {
		if status, ok := exitErr.Sys().(syscall.WaitStatus); ok {
			signaled = status.Signaled()
		}
		exitCode = max(exitErr.ExitCode(), 1)
	}
	return exitCode, signaled
}

func readCaptured(file *os.File) ([]byte, error) {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("seek %s: %w", file.Name(), err)
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", file.Name(), err)
	}
	return data, nil
}

func terminateGroup(pid int, grace time.Duration) {
	if !groupAlive(pid) {
		return
	}
	_ = kill(-pid, syscall.SIGTERM)
	if waitForGroupGone(pid, grace) {
		return
	}
	_ = kill(-pid, syscall.SIGKILL)
	_ = waitForGroupGone(pid, grace)
}

func groupAlive(pid int) bool {
	err := kill(-pid, 0)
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
