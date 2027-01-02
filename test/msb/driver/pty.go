package driver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

const (
	// ptyPollInterval is how often WaitForTUI re-inspects the captured output.
	ptyPollInterval = 50 * time.Millisecond
	// ptyDrainGrace bounds how long WaitForTUI waits for the master read loop
	// to flush the output a process wrote just before exiting.
	ptyDrainGrace = 500 * time.Millisecond
	// ptyOutputTailLimit caps the output an error message quotes.
	ptyOutputTailLimit = 500
	// quitOutputTailLimit is the longer cap the quit-timeout error quotes: a
	// harness that ignored its quit key is diagnosed from the last stretch of
	// its output, far beyond the short tail every other error message carries.
	quitOutputTailLimit = 8 * 1024
	// fallbackTerminalRows and fallbackTerminalCols size the child's terminal
	// when the test process has none to inherit. A full-screen TUI renders
	// into zero columns without a size, so a fallback is required.
	fallbackTerminalRows = 40
	fallbackTerminalCols = 120
)

// ptyWriteTimeout bounds how long Write waits for a stalled pty slave to accept
// input before reporting an error. A slave that has stopped reading its pty
// fills the kernel buffer, where a bare write blocks forever and outlasts every
// caller's own deadline. It is a var so a stall test can shorten it, where the
// elapsed duration is the one thing the assertion does not care about.
var ptyWriteTimeout = ptyWriteTimeoutDefault

// ptyWriteTimeoutDefault is the production write bound; a test pins the literal.
const ptyWriteTimeoutDefault = 5 * time.Second

// altScreenLeave is the sequence a harness emits as it gives the alternate
// screen back while quitting: its own teardown signal, and the point past which
// a further quit tap would reach a terminal the harness has already restored to
// cooked mode.
const altScreenLeave = "\x1b[?1049l"

// Session drives one child process attached to a pseudo-terminal. A suite uses
// it to start the launcher the way a user does and to watch its output for the
// full-screen TUI.
type Session struct {
	cmd    *exec.Cmd
	master *os.File

	// cancel stops the child; Close uses it to kill a session the test left
	// running.
	cancel context.CancelFunc

	mu     sync.Mutex
	buffer bytes.Buffer

	// reaped is set under mu once cmd.Wait has returned; Close consults it
	// under the same mutex before signalling the child's process group.
	reaped bool

	// waitErr is the result of cmd.Wait, valid once waitDone is closed.
	waitErr error

	// waitDone is closed once cmd.Wait has returned and waitErr is final.
	waitDone chan struct{}

	// readDone is closed once the master read loop stopped (EOF or error).
	readDone chan struct{}

	closeOnce sync.Once
}

// StartUnderPTY starts argv attached to a new pseudo-terminal. An empty dir
// runs the child in the test's working directory; a nil env inherits the parent
// environment. The caller owns the returned session's cleanup; a suite wraps
// this in MustStartUnderPTY, which fails the test on error.
func StartUnderPTY(dir string, env []string, argv []string) (*Session, error) {
	var ses *Session
	err := retryTextFileBusy(func() error {
		var err error
		ses, err = startUnderPTY(dir, env, argv)
		return err
	})
	return ses, err
}

func startUnderPTY(dir string, env []string, argv []string) (*Session, error) {
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	if dir != "" {
		cmd.Dir = dir
	}
	if env != nil {
		cmd.Env = env
	}
	// Cancel the whole process group rather than just the direct child: a
	// harness can leave grandchildren holding the pty.
	cmd.Cancel = func() error { return KillProcessGroup(cmd) }

	// pty.StartWithSize wires the child's stdio to the pty's slave side, puts
	// it in a new session (Setsid) and makes the pty its controlling terminal,
	// which is what lets the child's harness render full-screen. The new
	// session also makes the child a process-group leader, so its pid doubles
	// as its pgid and Close can signal the whole group. Adding Setpgid on top
	// would fail with EPERM: setpgid rejects a session leader.
	master, err := pty.StartWithSize(cmd, TerminalSize(os.Stdin))
	if err != nil {
		cancel()
		return nil, err
	}

	ses := &Session{
		cmd:       cmd,
		master:    master,
		cancel:    cancel,
		mu:        sync.Mutex{},
		buffer:    bytes.Buffer{},
		reaped:    false,
		waitErr:   nil,
		waitDone:  make(chan struct{}),
		readDone:  make(chan struct{}),
		closeOnce: sync.Once{},
	}
	// Register before the waiter starts: a short-lived child could otherwise be
	// reaped first, and registration would then insert a completed session that
	// no untrack removes. A refused registration still starts the waiter below,
	// so the child Close kills is reaped.
	registerErr := trackSession(ses)
	go ses.readOutput()
	go ses.waitProcess()
	if registerErr != nil {
		ses.Close()
		return nil, registerErr
	}
	return ses, nil
}

// MustStartUnderPTY starts argv under a pseudo-terminal, failing tb if it
// cannot start and closing the session in tb's cleanup.
func MustStartUnderPTY(tb TB, dir string, env []string, argv ...string) *Session {
	tb.Helper()

	ses, err := StartUnderPTY(dir, env, argv)
	if err != nil {
		tb.Fatalf("start %v under pty: %v", argv, err)
	}
	tb.Cleanup(ses.Close)
	return ses
}

// TerminalSize returns the window size for the child's pty: the given terminal
// when it has one, so an interactive run renders at the real window size, else
// a generous fallback. Without a size a full-screen TUI renders into a
// zero-column terminal.
func TerminalSize(file *os.File) *pty.Winsize {
	if rows, cols, err := pty.Getsize(file); err == nil {
		return &pty.Winsize{
			Rows: TerminalDimension(rows),
			Cols: TerminalDimension(cols),
			X:    0,
			Y:    0,
		}
	}
	return &pty.Winsize{
		Rows: fallbackTerminalRows,
		Cols: fallbackTerminalCols,
		X:    0,
		Y:    0,
	}
}

// TerminalDimension narrows a terminal dimension reported as an int to the
// uint16 width of a pty.Winsize field.
func TerminalDimension(value int) uint16 {
	if value < 0 {
		return 0
	}
	if value > math.MaxUint16 {
		return math.MaxUint16
	}
	return uint16(value)
}

// readOutput captures everything the child writes until the pty reports EOF or
// an error, which happens once every slave descriptor is closed.
func (s *Session) readOutput() {
	defer close(s.readDone)
	buf := make([]byte, 4096)
	for {
		n, err := s.master.Read(buf)
		if n > 0 {
			s.mu.Lock()
			s.buffer.Write(buf[:n])
			s.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

// waitProcess reaps the child exactly once; waitDone publishes the result.
func (s *Session) waitProcess() {
	waitErr := s.cmd.Wait()
	s.mu.Lock()
	s.waitErr = waitErr
	s.reaped = true
	s.mu.Unlock()
	// Untrack only once the child is recorded reaped: doing it in Close, before
	// the group signal, would let a signal teardown's snapshot miss a session
	// whose child does not answer the hangup and so can outlive the binary.
	// waitDone still closes last, so anything waiting on it sees a reaped child.
	untrackSession(s)
	close(s.waitDone)
}

// Output returns a copy of everything captured so far.
func (s *Session) Output() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return bytes.Clone(s.buffer.Bytes())
}

// Write sends data to the child's terminal, bounding the wait so a slave that
// has stopped reading its pty cannot block the caller past ptyWriteTimeout. A
// closed session refuses the write: the master's descriptor is used only through
// a reference Close respects, as it stays open while the read loop is reading it
// and its number is free for reuse afterwards.
func (s *Session) Write(data []byte) error {
	master, err := s.master.SyscallConn()
	// gomutants:disable-next-line BRANCH_IF reason="unreachable: SyscallConn fails only for a nil file, and a session always has its master"
	if err != nil {
		return err
	}
	var writeErr error
	if err := master.Control(func(fd uintptr) { writeErr = writeBytes(int(fd), data) }); err != nil {
		return fmt.Errorf("write to the pty: %w", err)
	}
	return writeErr
}

// writeBytes writes data to the pty master. The master is a blocking descriptor
// on which SetWriteDeadline is a no-op, so it polls for writability before each
// byte: the kernel reports the pty writable only when the next write has room,
// and a byte is the most that guarantee covers. A stalled slave fails the write
// with a timeout error instead of hanging, so a caller like TapUntilMarker can
// enforce its own budget and name the step it was driving.
func writeBytes(fd int, data []byte) error {
	deadline := time.Now().Add(ptyWriteTimeout)
	for len(data) > 0 {
		if err := waitWritable(fd, deadline); err != nil {
			return err
		}
		n, err := unix.Write(fd, data[:1])
		// gomutants:disable-next-line BRANCH_IF reason="unreachable in-process: a blocking pty write returns only after transferring the byte or with a fatal error, and Go restarts a signal-interrupted write, so the retry has no triggering input"
		if err != nil {
			if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EINTR) {
				continue
			}
			return err
		}
		// gomutants:disable-next-line BRANCH_IF,INTEGER_DECREMENT reason="unreachable: a blocking pty write reports the byte it transferred or an error, never a nil-error zero write"
		if n == 0 {
			return errors.New("pty write made no progress")
		}
		data = data[n:]
	}
	return nil
}

// waitWritable blocks until the pty master is writable or deadline elapses. A
// poll timeout means a stalled slave whose buffer is full; reporting it as the
// write's timeout lets the caller fail with its own budget instead of hanging.
func waitWritable(fd int, deadline time.Time) error {
	pollFds := []unix.PollFd{{
		Fd:     int32(fd),
		Events: unix.POLLOUT,
		// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT reason="Revents is an output field the poll overwrites, so its seed value is unobservable"
		Revents: 0,
	}}
	for {
		remaining := time.Until(deadline)
		// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT,CONDITIONALS_BOUNDARY reason="the check only distinguishes an already-elapsed deadline; the nanosecond boundary and its +/-1 shift reach the same timeout error"
		if remaining <= 0 {
			return fmt.Errorf(
				"pty write timed out after %s: the child has stopped reading its terminal",
				ptyWriteTimeout,
			)
		}
		// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT reason="the clamp only avoids a zero poll timeout for a sub-millisecond remainder, which loops to the same timeout error"
		timeoutMillis := max(1, int(remaining/time.Millisecond))
		ready, err := unix.Poll(pollFds, timeoutMillis)
		if err != nil {
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			return err
		}
		if ready > 0 {
			return nil
		}
	}
}

// inRawMode reports whether the terminal is in raw mode. The launcher's msb
// attach client puts the test pty in raw mode while it drives the session and
// restores it before it exits, so the pty falling back to cooked mode is the
// signal that the attach is on its way out: a key written past that point is no
// longer a keystroke but the SIGINT the cooked terminal makes of it, which kills
// the launcher mid-teardown. Reading it through the master works because a pty
// master and slave share one termios (the master has no line discipline of its
// own). A read error reports false, which the quit loop treats as "stop tapping".
func (s *Session) inRawMode() bool {
	termios, err := unix.IoctlGetTermios(int(s.master.Fd()), ioctlReadTermios)
	if err != nil {
		return false
	}
	return termios.Lflag&unix.ICANON == 0
}

// WaitForTUI blocks until the child's output shows a full-screen TUI while the
// child is still alive, or the child exits, whichever comes first. A marker the
// child wrote seconds before exiting is not accepted: a client that draws its
// TUI and immediately exits never handled input, so its exit lets it pass the
// smoke test as if it had quit on the quit keys. The error names what was seen
// instead.
func (s *Session) WaitForTUI(timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if TUIStarted(s.Output()) && !s.HasExited() {
			return nil
		}
		if s.HasExited() {
			return s.ExitedWithoutTUIError()
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf(
				"no full-screen TUI within %s (process still running); output: %s",
				timeout, s.OutputTail())
		}
		select {
		case <-time.After(ptyPollInterval):
		case <-s.waitDone:
		}
	}
}

// ExitedWithoutTUIError describes a child that stopped before a full-screen TUI
// could be observed while it was alive, draining pending output first so the
// message can show what the child did print.
func (s *Session) ExitedWithoutTUIError() error {
	s.DrainOutput(ptyDrainGrace)
	if TUIStarted(s.Output()) {
		return fmt.Errorf(
			"process entered the alternate screen but had already exited (%s); a TUI seen only after exit proves nothing about handling input; output: %s",
			s.ExitStatus(),
			s.OutputTail(),
		)
	}
	return fmt.Errorf(
		"no full-screen TUI before the process exited (%s); output: %s",
		s.ExitStatus(), s.OutputTail())
}

// WaitSettled blocks until settle has elapsed with the child still alive, and
// reports the child's exit as an error when it stops first. It is the readiness
// signal for a harness that keeps the terminal's normal buffer, where no
// terminal-level marker announces that the UI is up.
//
// It waits out the launcher rather than the child: before the harness runs, the
// launcher installs or loads an image and starts a VM, and its output is silent
// for seconds at a time while it does, so a quiet stream cannot stand in for a
// rendered screen.
func (s *Session) WaitSettled(settle time.Duration) error {
	deadline := time.Now().Add(settle)
	for {
		if s.HasExited() {
			return s.ExitedWithoutTUIError()
		}
		if !time.Now().Before(deadline) {
			return nil
		}
		select {
		case <-time.After(ptyPollInterval):
		case <-s.waitDone:
		}
	}
}

// MarkerText normalizes text for marker matching: escape sequences are removed,
// then every whitespace character, so a marker can be written with the spaces a
// human sees while still matching output whose spaces are rendered as cursor
// moves. It is deliberately lossy — two lines collapse together — which is safe
// because the tap-until-exit quit loop tolerates a marker seen a little early.
func MarkerText(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\t', '\n', '\r', '\v', '\f':
			// gomutants:disable-next-line INTEGER_INCREMENT reason="strings.Map drops the rune for any negative mapping, so -1 and -2 are indistinguishable"
			return -1
		}
		return r
	}, StripANSI([]byte(s)))
}

// WaitForMarker blocks until the child's output contains marker while the child
// is still alive, or the child exits, or timeout elapses. It is the readiness
// signal for a normal-buffer harness whose CLI prints a stable startup line: it
// ends as soon as that line appears, where WaitSettled always waits out the full
// budget. timeout is a ceiling, not the expected wait.
//
// The match runs on MarkerText of both sides: escape sequences removed, then all
// whitespace. A diff-painting TUI (claude-code's Ink) both interleaves escape
// sequences and renders spaces by moving the cursor, so "Welcome to Claude Code"
// arrives as "Welcome\e[1Cto\e[1CClaude\e[1CCode" and neither a raw nor an
// ANSI-only match would find it.
func (s *Session) WaitForMarker(marker string, timeout time.Duration) error {
	_, err := s.WaitForAnyMarker(timeout, marker)
	return err
}

// WaitForAnyMarker waits until the session's output contains one of markers and
// returns that marker. It is for a launch that has more than one valid readiness
// signal, such as a shell prompt or the launcher's reconfig prompt, where the
// caller must know which one it saw. The match and the budget are
// WaitForMarker's.
func (s *Session) WaitForAnyMarker(timeout time.Duration, markers ...string) (string, error) {
	needles := make([]string, len(markers))
	for index, marker := range markers {
		needles[index] = MarkerText(marker)
	}
	deadline := time.Now().Add(timeout)
	for {
		output := MarkerText(string(s.Output()))
		for index, needle := range needles {
			if strings.Contains(output, needle) && !s.HasExited() {
				return markers[index], nil
			}
		}
		if s.HasExited() {
			s.DrainOutput(ptyDrainGrace)
			return "", fmt.Errorf(
				"no readiness marker %s before the process exited (%s); output: %s",
				quotedMarkers(markers), s.ExitStatus(), s.OutputTail())
		}
		if !time.Now().Before(deadline) {
			return "", fmt.Errorf(
				"no readiness marker %s within %s (process still running); output: %s",
				quotedMarkers(markers), timeout, s.OutputTail())
		}
		select {
		case <-time.After(ptyPollInterval):
		case <-s.waitDone:
		}
	}
}

// quotedMarkers renders markers for a readiness error, keeping the single-marker
// wording WaitForMarker had.
func quotedMarkers(markers []string) string {
	quoted := make([]string, len(markers))
	for index, marker := range markers {
		quoted[index] = strconv.Quote(marker)
	}
	return strings.Join(quoted, ", ")
}

// TapUntilMarker writes key to the session on the quit-press interval until its
// output contains marker, the session exits, or budget elapses. It is how a
// session with no startup marker is readied — the docker-storage shell's attach
// takes the terminal only after the VM is up, so a single write can be lost to
// the mode switch. To quit a harness, use QuitUntilMarker. The marker is
// assembled at runtime by the caller so the pty's echoed input never matches it.
// It returns nil once marker appears; otherwise an error naming marker and why
// it stopped.
func TapUntilMarker(ses *Session, key []byte, marker string, budget time.Duration) error {
	deadline := time.Now().Add(budget)
	for {
		if outputHasMarker(ses, marker) {
			return nil
		}
		if ses.HasExited() {
			return fmt.Errorf("session exited before %q appeared", marker)
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("%q never appeared within %s", marker, budget)
		}
		if err := ses.Write(key); err != nil {
			return fmt.Errorf("write %q waiting for %q: %w", key, marker, err)
		}
		time.Sleep(QuitPressInterval) //testenv:allow the tap cadence is the behavior under test
	}
}

// outputHasMarker reports whether the session has printed marker.
func outputHasMarker(ses *Session, marker string) bool {
	return strings.Contains(MarkerText(string(ses.Output())), MarkerText(marker))
}

// WaitExit blocks until the child exits and returns its exit code. A process
// that exited successfully yields 0; one killed by a signal, -1. Only a wait
// that does not complete within the timeout (or fails outright) is an error.
func (s *Session) WaitExit(timeout time.Duration) (int, error) {
	select {
	case <-s.waitDone:
	case <-time.After(timeout):
		return 0, fmt.Errorf("process did not exit within %s", timeout)
	}
	if s.waitErr != nil {
		if _, ok := ExitErrorCode(s.waitErr); !ok {
			return 0, fmt.Errorf("wait for process: %w", s.waitErr)
		}
	}
	return ExitCode(s.waitErr), nil
}

// Signal sends sig to the child alone, as a supervisor stopping it would, and
// reports os.ErrProcessDone once the child has been reaped.
func (s *Session) Signal(sig os.Signal) error {
	return s.cmd.Process.Signal(sig)
}

// HasExited reports whether the child has been reaped. It reads the flag under
// the same mutex waitProcess records it under.
func (s *Session) HasExited() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reaped
}

// ExitedWithin reports whether the child has been reaped within timeout. An
// already-reaped child reports true at once, without waiting out the timeout; a
// live child costs the full timeout before it reports false.
func (s *Session) ExitedWithin(timeout time.Duration) bool {
	// The untimed check comes first because a non-positive timeout makes
	// time.After ready immediately: with both cases ready select picks at
	// random, so a zero-timeout caller would report a reaped child as live
	// about half the time.
	select {
	case <-s.waitDone:
		return true
	default:
	}
	select {
	case <-s.waitDone:
		return true
	case <-time.After(timeout):
		return false
	}
}

// Close kills the child's process group if it is still running and closes the
// pty master. It is idempotent and safe to call from a cleanup; it does not wait
// for the child, which waitProcess untracks once it has reaped it.
func (s *Session) Close() {
	s.closeOnce.Do(func() {
		// Once the child is reaped its pid could belong to an unrelated
		// process, so signalling the group would hit the wrong process.
		if !s.HasExited() {
			s.cancel()
		}
		_ = s.master.Close()
	})
}

// KillProcessGroup SIGKILLs the command's process group. The child runs in its
// own session, so its pid is also its pgid and the group covers any
// grandchildren.
func KillProcessGroup(cmd *exec.Cmd) error {
	return KillProcessGroupWith(syscall.Kill, cmd)
}

// KillProcessGroupWith SIGKILLs the command's process group using the given
// signal function. The signal is a parameter rather than a package variable so
// a test can exercise the failure paths without a shared variable the cancel
// goroutine a timed-out session leaves behind could still be reading. It
// reports os.ErrProcessDone, the "no needless error" signal exec.Cmd.Wait
// understands: the process is finished either way, and reporting a
// cancellation error would hide its real exit status.
func KillProcessGroupWith(signal func(pid int, sig syscall.Signal) error, cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return os.ErrProcessDone
	}
	err := signal(-cmd.Process.Pid, syscall.SIGKILL)
	if err == nil || errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}

// DrainOutput waits up to grace for the read loop to flush output written just
// before exit. The read loop can stall past the exit, so it bounds the wait: a
// grandchild still holding the pty keeps the master open, and the loop then
// never sees EOF. It reports whether the read loop finished, so a caller that
// parses the whole output can tell a complete capture from a truncated one.
func (s *Session) DrainOutput(grace time.Duration) bool {
	select {
	case <-s.readDone:
		return true
	case <-time.After(grace):
		return false
	}
}

// ExitStatus names the child's exit for error messages.
func (s *Session) ExitStatus() string {
	if s.waitErr == nil {
		return "exit code 0"
	}
	if code, ok := ExitErrorCode(s.waitErr); ok {
		return fmt.Sprintf("exit code %d", code)
	}
	return s.waitErr.Error()
}

// OutputTail renders the tail of the captured output, without escape
// sequences, for an error message.
func (s *Session) OutputTail() string {
	return s.outputTailWithin(ptyOutputTailLimit)
}

// QuitOutputTail renders the same tail at the cap the quit-timeout error
// quotes, long enough to show what a harness that ignored its quit key was
// printing when it stopped answering.
func (s *Session) QuitOutputTail() string {
	return s.outputTailWithin(quitOutputTailLimit)
}

// outputTailWithin renders the last limit bytes of the captured output, without
// escape sequences, for an error message. The cut lands on a rune boundary by
// dropping any partial rune the byte offset splits.
func (s *Session) outputTailWithin(limit int) string {
	text := StripANSI(s.Output())
	if len(text) > limit {
		text = "…" + strings.ToValidUTF8(text[len(text)-limit:], "")
	}
	return fmt.Sprintf("%q", text)
}

// ExitErrorCode returns the exit code carried by err and whether err is an
// *exec.ExitError.
func ExitErrorCode(err error) (int, bool) {
	exitErr, ok := errors.AsType[*exec.ExitError](err)
	if !ok {
		return 0, false
	}
	return exitErr.ExitCode(), true
}

// ExitCode maps the error from cmd.Wait to a process exit code: 0 for a clean
// exit, the process's code for an *exec.ExitError, and -1 otherwise (a process
// killed by a signal, or a wait that failed outright).
func ExitCode(waitErr error) int {
	if code, ok := ExitErrorCode(waitErr); ok {
		return code
	}
	if waitErr == nil {
		return 0
	}
	return -1
}

// TuiLeft reports whether the accumulated output shows a harness giving the
// alternate screen back, the signal that an alternate-screen harness caught the
// quit and is tearing down rather than still listening for a further tap.
func TuiLeft(output []byte) bool {
	return bytes.Contains(output, []byte(altScreenLeave))
}

// TeardownStarted reports whether the quit loop should stop tapping and only
// wait for the exit: the harness gave the alternate screen back, or the
// launcher's attach has restored the test pty to cooked mode. The
// alternate-screen check starts from the second press, so a leave sequence left
// by the readiness wait cannot end the loop before it has tapped once; the
// cooked check applies from the first press, so a session that is already
// tearing down is never tapped.
func TeardownStarted(ses *Session, presses int) bool {
	if presses > 1 && TuiLeft(ses.Output()) {
		return true
	}
	return !ses.inRawMode()
}
