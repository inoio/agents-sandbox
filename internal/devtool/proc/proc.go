package proc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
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

var createPipe = os.Pipe

var streamDrainTimeout = defaultGrace

var kill = syscall.Kill

// Options controls one child execution.
type Options struct {
	Dir   string
	Env   []string
	Stdin []byte
	// Grace is the wait between SIGTERM and SIGKILL when terminating a
	// process group or, for interactive commands, the child. Zero uses the
	// default one-second grace.
	Grace time.Duration
	// Interactive starts the child in the caller's process group so it can
	// read credentials from the terminal. Cancellation signals the child and
	// its descendants.
	Interactive bool
}

// Output is the captured output of a finished child.
type Output struct {
	Stdout string
	Stderr string
}

// Runner executes a command, in its own process group unless Options.Interactive
// keeps it in the caller's group.
type Runner interface {
	Run(ctx context.Context, argv []string, opts Options) (Output, error)
}

// RunnerFunc adapts a function to a Runner.
type RunnerFunc func(context.Context, []string, Options) (Output, error)

// Run executes the adapted function.
func (f RunnerFunc) Run(ctx context.Context, argv []string, opts Options) (Output, error) {
	return f(ctx, argv, opts)
}

// Default returns the production runner.
func Default() Runner { return RunnerFunc(Run) }

// Error is a failed child invocation carrying stderr, exit status, and
// whether the child was terminated by a signal.
type Error struct {
	Stderr   string
	ExitCode int
	Signaled bool
	// Name labels the command in the status fallback message; empty uses
	// "command".
	Name string
}

// Error returns the captured stderr, or the exit status when none was written.
func (e *Error) Error() string {
	if message := strings.TrimSpace(e.Stderr); message != "" {
		return message
	}
	name := e.Name
	if name == "" {
		name = "command"
	}
	return fmt.Sprintf("%s exited with status %d", name, e.ExitCode)
}

// Stderr returns the stderr a failed command wrote.
func Stderr(err error) string {
	if procErr, ok := errors.AsType[*Error](err); ok {
		return procErr.Stderr
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return string(exitErr.Stderr)
	}
	return ""
}

// ExitStatus maps a command error to the process exit status it should carry.
func ExitStatus(err error) int {
	if procErr, ok := errors.AsType[*Error](err); ok {
		return max(procErr.ExitCode, 1)
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return max(exitErr.ExitCode(), 1)
	}
	return 1
}

// Signaled reports whether err is a command error caused by termination through
// a signal.
func Signaled(err error) bool {
	procErr, ok := errors.AsType[*Error](err)
	return ok && procErr.Signaled
}

// Run executes argv, capturing stdout and stderr to temporary files so a
// descendant that outlives the child cannot hold the caller. Non-interactive
// commands run in their own process group: when ctx ends, the group receives
// SIGTERM followed by SIGKILL after the grace period; after a normal exit, any
// remaining group members are cleaned up the same way. Interactive commands
// stay in the caller's process group so they can read the terminal; when ctx
// ends, the child and its descendants receive SIGTERM followed by SIGKILL, and
// no group cleanup runs.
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
	command := newProcessCommand(argv, opts, files.stdin, files.stdout, files.stderr)
	if err := ctx.Err(); err != nil {
		return Output{}, newError(err.Error(), 1, false)
	}
	if err := command.Start(); err != nil {
		return Output{}, newError(err.Error(), 2, false)
	}
	pid := command.Process.Pid
	verify, release := pinProcess(command.Process)
	defer release()
	canceled, termination, waitErr := waitForCommand(ctx, command, pid, grace, opts.Interactive)
	if !opts.Interactive {
		finishGroup(pid, grace, termination, verify)
	}
	return collectOutput(files, waitErr, canceled)
}

// RunStream executes argv like Run, streaming stdout and stderr live to the
// supplied writers instead of capturing them into Output. Non-interactive
// commands keep Run's process-group placement, cancellation teardown, and
// lingering-group cleanup.
func RunStream(
	ctx context.Context,
	argv []string,
	opts Options,
	stdout, stderr io.Writer,
) error {
	if len(argv) == 0 {
		return newError("proc: empty command", 1, false)
	}
	if err := ctx.Err(); err != nil {
		return newError(err.Error(), 1, false)
	}
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	grace := opts.Grace
	if grace <= 0 {
		grace = defaultGrace
	}
	process, err := startStreamingProcess(ctx, argv, opts, stdout, stderr)
	if err != nil {
		return err
	}
	defer process.cleanup()
	pid := process.command.Process.Pid
	verify, release := pinProcess(process.command.Process)
	defer release()
	canceled, termination, waitErr := waitForCommand(
		ctx,
		process.command,
		pid,
		grace,
		opts.Interactive,
	)
	if !opts.Interactive {
		finishGroup(pid, grace, termination, verify)
	}
	process.waitCopies()
	if waitErr == nil && !canceled {
		return nil
	}
	exitCode, signaled := exitDetails(waitErr)
	return newError("", exitCode, signaled)
}

type streamingProcess struct {
	command *exec.Cmd
	stdin   *os.File
	readers []*os.File
	copies  sync.WaitGroup
}

func startStreamingProcess(
	ctx context.Context,
	argv []string,
	opts Options,
	stdout, stderr io.Writer,
) (*streamingProcess, error) {
	var stdinFile *os.File
	if opts.Stdin != nil {
		file, err := createStdinFile(opts.Stdin)
		if err != nil {
			return nil, newError(err.Error(), 1, false)
		}
		stdinFile = file
	}
	stdoutReader, stdoutWriter, err := createPipe()
	if err != nil {
		cleanupStdin(stdinFile)
		return nil, newError(err.Error(), 2, false)
	}
	stderrReader, stderrWriter, err := createPipe()
	if err != nil {
		_ = stdoutReader.Close()
		_ = stdoutWriter.Close()
		cleanupStdin(stdinFile)
		return nil, newError(err.Error(), 2, false)
	}
	command := newProcessCommand(argv, opts, stdinFile, stdoutWriter, stderrWriter)
	if err := ctx.Err(); err != nil {
		_ = stdoutReader.Close()
		_ = stdoutWriter.Close()
		_ = stderrReader.Close()
		_ = stderrWriter.Close()
		cleanupStdin(stdinFile)
		return nil, newError(err.Error(), 1, false)
	}
	if err := command.Start(); err != nil {
		_ = stdoutReader.Close()
		_ = stdoutWriter.Close()
		_ = stderrReader.Close()
		_ = stderrWriter.Close()
		cleanupStdin(stdinFile)
		return nil, newError(err.Error(), 2, false)
	}
	_ = stdoutWriter.Close()
	_ = stderrWriter.Close()
	process := &streamingProcess{
		command: command,
		stdin:   stdinFile,
		readers: []*os.File{stdoutReader, stderrReader},
		copies:  sync.WaitGroup{},
	}
	var outputLock sync.Mutex
	process.copies.Add(2)
	go copyStream(&process.copies, stdout, stdoutReader, &outputLock)
	go copyStream(&process.copies, stderr, stderrReader, &outputLock)
	return process, nil
}

func cleanupStdin(file *os.File) {
	if file == nil {
		return
	}
	_ = file.Close()
	_ = os.Remove(file.Name())
}

func (p *streamingProcess) cleanup() {
	for _, reader := range p.readers {
		_ = reader.Close()
	}
	cleanupStdin(p.stdin)
}

func (p *streamingProcess) waitCopies() {
	done := make(chan struct{})
	go func() {
		p.copies.Wait()
		close(done)
	}()
	timer := time.NewTimer(streamDrainTimeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		for _, reader := range p.readers {
			_ = reader.Close()
		}
		<-done
	}
}

type lockedWriter struct {
	mutex  *sync.Mutex
	writer io.Writer
}

func (w lockedWriter) Write(data []byte) (int, error) {
	w.mutex.Lock()
	defer w.mutex.Unlock()
	return w.writer.Write(data)
}

func copyStream(copies *sync.WaitGroup, destination io.Writer, source *os.File, lock *sync.Mutex) {
	defer copies.Done()
	_, _ = io.Copy(lockedWriter{mutex: lock, writer: destination}, source)
}

func newError(message string, exitCode int, signaled bool) *Error {
	return &Error{Stderr: message, ExitCode: exitCode, Signaled: signaled, Name: ""}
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

func createStdinFile(stdin []byte) (*os.File, error) {
	file, err := createTempFile("", "devtool-proc-stdin-*")
	if err != nil {
		return nil, err
	}
	if _, err := file.Write(stdin); err != nil {
		_ = file.Close()
		_ = os.Remove(file.Name())
		return nil, err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		_ = file.Close()
		_ = os.Remove(file.Name())
		return nil, err
	}
	return file, nil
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
		stdinFile, err := createStdinFile(stdin)
		if err != nil {
			files.cleanup()
			return processFiles{}, err
		}
		files.temporary = append(files.temporary, stdinFile)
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

func newProcessCommand(
	argv []string,
	opts Options,
	stdin *os.File,
	stdout, stderr io.Writer,
) *exec.Cmd {
	//nolint:gosec,noctx // starts the caller-supplied command, in its own group unless interactive
	command := exec.Command(argv[0], argv[1:]...)
	command.Dir = opts.Dir
	if opts.Env != nil {
		command.Env = opts.Env
	}
	if stdin != nil {
		command.Stdin = stdin
	}
	command.Stdout = stdout
	command.Stderr = stderr
	if !opts.Interactive {
		//nolint:exhaustruct_v5 // only Setpgid is set; the rest keep system defaults
		command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	return command
}

type groupTermination struct {
	termSent bool
	deadline time.Time
	killSent bool
}

func waitForCommand(
	ctx context.Context,
	command *exec.Cmd,
	pid int,
	grace time.Duration,
	interactive bool,
) (bool, groupTermination, error) {
	done := make(chan error)
	go func() { done <- command.Wait() }()
	select {
	case waitErr := <-done:
		return false, groupTermination{termSent: false, deadline: time.Time{}, killSent: false}, waitErr
	case <-ctx.Done():
		if interactive {
			waitErr := cancelInteractive(done, pid, grace)
			return true, groupTermination{termSent: true, deadline: time.Time{}, killSent: false}, waitErr
		}
		deadline := procClock.Now().Add(grace)
		_ = kill(-pid, syscall.SIGTERM)
		timeout, stopTimer := procClock.NewTimer(grace)
		select {
		case waitErr := <-done:
			stopTimer()
			return true, groupTermination{termSent: true, deadline: deadline, killSent: false}, waitErr
		case <-timeout:
			_ = kill(-pid, syscall.SIGKILL)
			return true, groupTermination{termSent: true, deadline: deadline, killSent: true}, <-done
		}
	}
}

type processIdentity struct {
	pid   int
	token string
}

var loadProcessChildren = processChildren

func descendantProcesses(root int) []processIdentity {
	children := loadProcessChildren()
	var descendants []processIdentity
	queue := []int{root}
	seen := map[int]bool{root: true}
	for len(queue) > 0 {
		parent := queue[0]
		queue = queue[1:]
		for _, child := range children[parent] {
			if seen[child.pid] {
				continue
			}
			seen[child.pid] = true
			descendants = append(descendants, child)
			queue = append(queue, child.pid)
		}
	}
	return descendants
}

func mergeProcesses(tracked, additional []processIdentity) []processIdentity {
	seen := make(map[int]bool, len(tracked))
	for _, process := range tracked {
		seen[process.pid] = true
	}
	for _, process := range additional {
		if seen[process.pid] {
			continue
		}
		seen[process.pid] = true
		tracked = append(tracked, process)
	}
	return tracked
}

func cancelInteractive(done <-chan error, pid int, grace time.Duration) error {
	deadline := procClock.Now().Add(grace)
	tracked := descendantProcesses(pid)
	signalProcesses(tracked, syscall.SIGTERM)
	_ = kill(pid, syscall.SIGTERM)
	timeout, stopTimer := procClock.NewTimer(grace)
	var waitErr error
	select {
	case waitErr = <-done:
		stopTimer()
	case <-timeout:
		tracked = mergeProcesses(tracked, descendantProcesses(pid))
		signalProcesses(tracked, syscall.SIGKILL)
		_ = kill(pid, syscall.SIGKILL)
		waitErr = <-done
	}
	finishProcesses(tracked, deadline, grace)
	return waitErr
}

func finishProcesses(processes []processIdentity, deadline time.Time, grace time.Duration) {
	if len(processes) == 0 {
		return
	}
	if remaining := deadline.Sub(procClock.Now()); remaining > 0 {
		if waitForProcessesGone(processes, remaining) {
			return
		}
	}
	signalProcesses(processes, syscall.SIGKILL)
	_ = waitForProcessesGone(processes, grace)
}

func signalProcesses(processes []processIdentity, signal syscall.Signal) {
	for _, process := range processes {
		current, ok := processToken(process.pid)
		if ok && current == process.token {
			_ = kill(process.pid, signal)
		}
	}
}

func waitForProcessesGone(processes []processIdentity, timeout time.Duration) bool {
	deadline := procClock.Now().Add(timeout)
	for {
		if processesGone(processes) {
			return true
		}
		remaining := deadline.Sub(procClock.Now())
		if remaining <= 0 {
			return false
		}
		procClock.Sleep(min(10*time.Millisecond, remaining))
	}
}

func processesGone(processes []processIdentity) bool {
	for _, process := range processes {
		current, ok := processToken(process.pid)
		if ok && current == process.token {
			return false
		}
	}
	return true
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

// parseProcStat returns field 4 (parent pid) and field 22 (start time) of a
// Linux /proc/<pid>/stat line.
func parseProcStat(data []byte) (int, string, bool) {
	_, after, found := bytes.CutLast(data, []byte(")"))
	if !found {
		return 0, "", false
	}
	fields := strings.Fields(string(after))
	if len(fields) <= 19 {
		return 0, "", false
	}
	parent, err := strconv.Atoi(fields[1])
	if err != nil {
		return 0, "", false
	}
	return parent, fields[19], true
}

// parseProcStatStartTime returns field 22 of a Linux /proc/<pid>/stat line.
func parseProcStatStartTime(data []byte) (string, bool) {
	_, start, ok := parseProcStat(data)
	return start, ok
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

func finishGroup(
	pid int,
	grace time.Duration,
	termination groupTermination,
	verify func(int) bool,
) {
	if termination.killSent {
		if groupAlive(pid, verify) {
			_ = waitForGroupGone(pid, grace, verify)
		}
		return
	}
	if termination.termSent {
		if !groupAlive(pid, verify) {
			return
		}
		if remaining := termination.deadline.Sub(procClock.Now()); remaining > 0 {
			if waitForGroupGone(pid, remaining, verify) {
				return
			}
		}
		_ = kill(-pid, syscall.SIGKILL)
		_ = waitForGroupGone(pid, grace, verify)
		return
	}
	terminateGroup(pid, grace, verify)
}

func terminateGroup(pid int, grace time.Duration, verify func(int) bool) {
	if !groupAlive(pid, verify) {
		return
	}
	_ = kill(-pid, syscall.SIGTERM)
	if waitForGroupGone(pid, grace, verify) {
		return
	}
	_ = kill(-pid, syscall.SIGKILL)
	_ = waitForGroupGone(pid, grace, verify)
}

func groupAlive(pid int, verify func(int) bool) bool {
	err := kill(-pid, 0)
	if err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	return verify == nil || verify(pid)
}

func waitForGroupGone(pid int, timeout time.Duration, verify func(int) bool) bool {
	deadline := procClock.Now().Add(timeout)
	for {
		if !groupAlive(pid, verify) {
			return true
		}
		remaining := deadline.Sub(procClock.Now())
		if remaining <= 0 {
			return false
		}
		procClock.Sleep(min(10*time.Millisecond, remaining))
	}
}
