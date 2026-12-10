package driver

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
)

const (
	sessionReaperHelperEnv  = "DRIVER_SESSION_REAPER_HELPER"
	sessionReaperPIDFileEnv = "DRIVER_SESSION_REAPER_PID_FILE"
)

// simulateSessionTeardown runs the signal teardown's stop-and-await for grace and
// then restores the registry's previous teardown state, so a unit test can drive
// the teardown without the process-wide refusal the real one — the process is
// about to die — leaves for every later start.
func simulateSessionTeardown(t *testing.T, grace time.Duration) {
	t.Helper()

	liveSessions.mu.Lock()
	previousTeardown := liveSessions.rehearseDone
	liveSessions.rehearseDone = make(chan struct{})
	sessions := trackedSessions()
	liveSessions.mu.Unlock()

	stopAndAwait(sessions, grace)

	liveSessions.mu.Lock()
	liveSessions.rehearseDone = previousTeardown
	liveSessions.mu.Unlock()
}

// TestSessionReaperClosesLiveSessions pins the signal teardown: a pty session
// leads its own process group, so the msb run lock's process-group termination
// cannot reach it. The reaper must stop every tracked session and wait for it to
// be reaped before the test binary exits, and the reaped session leaves the
// registry. The assertion is made the moment the teardown returns: it must have
// waited for the completions itself, not left them to the test.
func TestSessionReaperClosesLiveSessions(t *testing.T) {
	sessions := []*Session{
		MustStartUnderPTY(t, "", nil, "/bin/sh", "-c", "echo ready; exec sleep 30"),
		MustStartUnderPTY(t, "", nil, "/bin/sh", "-c", "echo ready; exec sleep 30"),
	}
	for _, ses := range sessions {
		if err := ses.WaitForMarker("ready", 5*time.Second); err != nil {
			t.Fatal(err)
		}
	}

	simulateSessionTeardown(t, 5*time.Second)

	for _, ses := range sessions {
		if !closed(ses.waitDone) {
			t.Error("the teardown returned before the child's completion was published")
		}
		if !ses.HasExited() {
			t.Error("the teardown left a live session running")
		}
		if trackedSession(ses) {
			t.Error("the closed session is still tracked by the reaper")
		}
	}
}

// TestSessionReaperDoesNotAcceptACloseWithoutACompletionWait drives the teardown
// over a synthetic session whose close returns at once while its child completes
// only when the test allows. A teardown that merely closes would return with the
// completion unpublished; the real one must hold until it is.
func TestSessionReaperDoesNotAcceptACloseWithoutACompletionWait(t *testing.T) {
	completion := make(chan struct{})
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatalf("open pty: %v", err)
	}
	defer slave.Close()
	sessions := []*Session{{master: master, fd: int(master.Fd()), cancel: func() {}, waitDone: completion}}

	previous := awaitCompletion
	completed := make(chan struct{})
	awaitCompletion = func(session *Session, _ time.Time) bool {
		<-session.waitDone
		close(completed)
		return true
	}
	t.Cleanup(func() { awaitCompletion = previous })

	teardownReturned := make(chan struct{})
	go func() {
		stopAndAwait(sessions, 5*time.Second)
		close(teardownReturned)
	}()

	select {
	case <-teardownReturned:
		t.Fatal("the teardown returned while the child's completion was unpublished")
	case <-time.After(50 * time.Millisecond):
	}

	close(completion)
	select {
	case <-teardownReturned:
	case <-time.After(5 * time.Second):
		t.Fatal("the teardown did not return after the completion was published")
	}
	if !closed(completed) {
		t.Error("the teardown returned without waiting on the completion channel")
	}
}

// closed reports whether ch is already closed, without blocking.
func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// TestSessionReaperRefusesAStartAfterItBegins pins the other half of the
// coordination: a session started once the teardown is under way is not
// registered — registering it would leave it unstopped past the re-raise — so the
// start is refused and its caller can kill it. It arms the teardown and restores
// it, then starts a session normally, pinning that a simulated teardown does not
// outlive the test that drove it.
func TestSessionReaperRefusesAStartAfterItBegins(t *testing.T) {
	refusedDuringTeardown := make(chan error, 1)
	finishedWhileTeardownHeld := make(chan struct{})
	liveSessions.mu.Lock()
	liveSessions.rehearseDone = make(chan struct{})
	liveSessions.mu.Unlock()
	go func() {
		defer close(finishedWhileTeardownHeld)
		ses, err := StartUnderPTY("", nil, []string{"/bin/sh", "-c", "sleep 30"})
		if ses != nil {
			ses.Close()
		}
		refusedDuringTeardown <- err
	}()
	// Wait for the start to finish before restoring, so the restore cannot race
	// it into a successful registration the teardown then never covers.
	<-finishedWhileTeardownHeld
	liveSessions.mu.Lock()
	liveSessions.rehearseDone = nil
	liveSessions.mu.Unlock()

	if err := <-refusedDuringTeardown; !errors.Is(err, errSessionStartRefused) {
		t.Fatalf("StartUnderPTY during the teardown = %v, want the refused start", err)
	}

	ses := MustStartUnderPTY(t, "", nil, "/bin/sh", "-c", "exit 0")
	if code, err := ses.WaitExit(5 * time.Second); err != nil || code != 0 {
		t.Fatalf("start after the teardown was restored = (%d, %v), want a normal start", code, err)
	}
}

// trackedSession reports whether the reaper still holds the session.
func trackedSession(ses *Session) bool {
	liveSessions.mu.Lock()
	defer liveSessions.mu.Unlock()
	_, tracked := liveSessions.sessions[ses]
	return tracked
}

// TestSessionReaperStopsSessionsOnSignal drives the signal wiring end to end in
// a child test binary: a TERM to the test process must stop its live pty session
// before the process dies, so the lock wrapper cannot release the lock while a
// harness is still alive.
func TestSessionReaperStopsSessionsOnSignal(t *testing.T) {
	if os.Getenv(
		sessionReaperHelperEnv,
	) == "1" { //testenv:allow the re-exec'd helper is selected by the parent's environment
		ses := MustStartUnderPTY(t, "", nil, "/bin/sh", "-c", "echo ready; exec sleep 30")
		if err := ses.WaitForMarker("ready", 5*time.Second); err != nil {
			t.Fatal(err)
		}
		pidFile := os.Getenv(sessionReaperPIDFileEnv) //testenv:allow the helper reads the pid path its parent passed
		if err := os.WriteFile(pidFile, []byte(strconv.Itoa(ses.cmd.Process.Pid)), 0o644); err != nil {
			t.Fatalf("write session pid: %v", err)
		}
		if err := syscall.Kill(
			os.Getpid(),
			syscall.SIGTERM,
		); err != nil { //testenv:allow the helper signals itself to drive the reaper end to end
			t.Fatalf("signal the test process: %v", err)
		}
		time.Sleep(10 * time.Second) //testenv:allow the helper waits for the reaper to terminate it
		t.Fatal("the session reaper did not terminate the test process")
	}

	sessionPidFile := filepath.Join(t.TempDir(), "session.pid")
	defer reapLeakedSession(sessionPidFile)

	output, status := runSignalledSessionReaperHelper(t, sessionPidFile)
	if !status.Signaled() || status.Signal() != syscall.SIGTERM {
		t.Fatalf("helper exit = %v, want termination by SIGTERM\n%s", status, output)
	}
	verifySessionReaper(t, sessionPidFile)
}

// runSignalledSessionReaperHelper re-executes the test binary's helper mode,
// which starts a pty session and TERMs itself, writing the session's pid to
// pidFile, and reports how the helper died.
func runSignalledSessionReaperHelper(t *testing.T, pidFile string) ([]byte, syscall.WaitStatus) {
	t.Helper()

	cmd := exec.Command(os.Args[0], "-test.run=^TestSessionReaperStopsSessionsOnSignal$")
	cmd.Env = append(
		os.Environ(),
		sessionReaperHelperEnv+"=1",
		sessionReaperPIDFileEnv+"="+pidFile,
	) //testenv:allow the helper inherits the parent environment
	output, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("helper exited without a signal: %v\n%s", err, output)
	}
	status, ok := exitErr.Sys().(syscall.WaitStatus)
	if !ok {
		t.Fatalf("helper exit %v carries no wait status\n%s", err, output)
	}
	return output, status
}

// verifySessionReaper asserts the helper's pty session is gone once the helper
// died: the launcher and its VM must not outlive the signalled test binary. It
// leaves a leaked session alone — reapLeakedSession kills it — so every failure
// below this point still ends with the process gone.
func verifySessionReaper(t *testing.T, pidFile string) {
	t.Helper()

	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("read the session pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatalf("parse the session pid: %v", err)
	}
	err = syscall.Kill(pid, 0) //testenv:allow probes the pty session the reaper should have reaped
	if !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("the pty session %d outlived the test binary's TERM (kill err: %v)", pid, err)
	}
}

// reapLeakedSession kills the helper's pty session by the pid it left behind, so
// a failed assertion — the reaper never fired, or the helper died some other way
// and the session outlived it — does not leave a launcher and its VM running.
func reapLeakedSession(pidFile string) {
	data, err := os.ReadFile(pidFile)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL) //testenv:allow reaps a leaked session so a failed test leaves no process
}

// TestSessionReapGracePinsTheRunLockWindow pins the teardown ceiling the run-lock
// contract states: five seconds, comfortably inside the wrapper's 10s SIGKILL
// grace, which is what makes a shifted value harmless. The literal is deliberate,
// as for pruning's autoPruneDefaultThreshold: asserting a value derived from
// sessionReapGrace would move with a mutated constant.
func TestSessionReapGracePinsTheRunLockWindow(t *testing.T) {
	if sessionReapGrace != 5*time.Second {
		t.Errorf("sessionReapGrace = %v, want 5s", sessionReapGrace)
	}
}

// TestSessionReaperExitsWhenTheReRaiseIsIgnored pins the ignored-disposition path
// end to end in a child test binary whose SIGHUP is inherited as ignored: the
// teardown must still terminate it, with the conventional 128+signal status,
// instead of continuing into a suite whose later starts are all refused. The helper
// starts a live pty session so the teardown's stop-and-wait is exercised too. The
// fallback grace is shortened so the helper exits within the run lock's window.
func TestSessionReaperExitsWhenTheReRaiseIsIgnored(t *testing.T) {
	previousGrace := reRaiseFallbackGrace
	reRaiseFallbackGrace = 50 * time.Millisecond //testenv:allow a shortened wall-clock fallback in the ignored-disposition helper
	t.Cleanup(func() { reRaiseFallbackGrace = previousGrace })

	if os.Getenv(
		sessionReaperIgnoredHelperEnv,
	) == "1" { //testenv:allow the re-exec'd helper is selected by the parent's environment
		if !signal.Ignored(syscall.SIGHUP) {
			t.Fatal("the helper did not inherit SIGHUP as ignored")
		}
		ses := MustStartUnderPTY(t, "", nil, "/bin/sh", "-c", "echo ready; exec sleep 30")
		if err := ses.WaitForMarker("ready", 5*time.Second); err != nil {
			t.Fatal(err)
		}
		//testenv:allow the helper reads the pid path its parent passed
		pidFile := os.Getenv(sessionReaperIgnoredPIDFileEnv)
		if err := os.WriteFile(pidFile, []byte(strconv.Itoa(ses.cmd.Process.Pid)), 0o644); err != nil {
			t.Fatalf("write session pid: %v", err)
		}
		if err := syscall.Kill(
			os.Getpid(),
			syscall.SIGHUP,
		); err != nil { //testenv:allow the helper signals itself to drive the reaper end to end
			t.Fatalf("signal the test process: %v", err)
		}
		time.Sleep(10 * time.Second) //testenv:allow the helper waits for the reaper to terminate it
		t.Fatal("the session reaper did not terminate the test process")
	}

	sessionPidFile := filepath.Join(t.TempDir(), "session.pid")
	defer reapLeakedSession(sessionPidFile)

	output, status := runIgnoredDispositionSessionReaperHelper(t, sessionPidFile)
	if !status.Exited() || status.ExitStatus() != 128+int(syscall.SIGHUP) {
		t.Fatalf("helper exit = %v, want exit %d\n%s", status, 128+int(syscall.SIGHUP), output)
	}
	verifySessionReaper(t, sessionPidFile)
}

const (
	sessionReaperIgnoredHelperEnv  = "DRIVER_SESSION_REAPER_IGNORED_HELPER"
	sessionReaperIgnoredPIDFileEnv = "DRIVER_SESSION_REAPER_IGNORED_PID_FILE"
)

// runIgnoredDispositionSessionReaperHelper re-executes the test binary's helper
// mode with SIGHUP inherited as ignored. os/signal's ignore is undone when a Go
// child execs, so a Go parent cannot hand it down: an outer shell sets SIGHUP to
// ignore and execs a second shell, which carries that disposition while it execs
// the test binary. The parent HUP's the helper once it has started its session —
// before then the signal would take the default disposition — so the helper
// receives a signal it inherited as ignored.
func runIgnoredDispositionSessionReaperHelper(t *testing.T, pidFile string) ([]byte, syscall.WaitStatus) {
	t.Helper()

	// exec.Command("sh", "-c", …) runs sh with its argv[0] taken from argv[0]
	// ("sh"), so "$0" is the shell name, not the path after "-c": the shell text
	// stays fixed and the test binary path travels as "$1".
	shell := exec.Command(
		"/bin/sh",
		"-c",
		"trap '' HUP; exec sh -c 'exec \"$1\" -test.run=^TestSessionReaperExitsWhenTheReRaiseIsIgnored$' sh \"$1\"",
		"sh",
		os.Args[0],
	) //testenv:allow the test helper must re-exec the test binary with an inherited ignored SIGHUP
	shell.Env = append(
		os.Environ(),
		sessionReaperIgnoredHelperEnv+"=1",
		sessionReaperIgnoredPIDFileEnv+"="+pidFile,
	) //testenv:allow the helper inherits the parent environment
	output := &strings.Builder{}
	shell.Stdout = output
	shell.Stderr = output
	if err := shell.Start(); err != nil {
		t.Fatalf("start the SIGHUP-ignoring helper: %v", err)
	}
	t.Cleanup(func() {
		_ = shell.Process.Kill()
		_ = shell.Wait()
	})
	if err := awaitFile(pidFile, 30*time.Second); err != nil {
		t.Fatalf("wait for the helper's session pid: %v\n%s", err, output.String())
	}
	if err := shell.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatalf("HUP the SIGHUP-ignoring helper: %v", err)
	}
	err := shell.Wait()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("helper exited without an exit status: %v\n%s", err, output.String())
	}
	status, ok := exitErr.Sys().(syscall.WaitStatus)
	if !ok {
		t.Fatalf("helper exit %v carries no wait status\n%s", err, output.String())
	}
	return []byte(output.String()), status
}

// awaitFile waits, up to timeout, for path to exist, so a signal reaches a child
// only after it has installed the handler that should receive it.
func awaitFile(path string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(path); err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s did not appear within %s", path, timeout)
		}
		time.Sleep(10 * time.Millisecond) //testenv:allow a bounded poll for the child's pid file
	}
}
