package driver

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	sessionReaperHelperEnv  = "DRIVER_SESSION_REAPER_HELPER"
	sessionReaperPIDFileEnv = "DRIVER_SESSION_REAPER_PID_FILE"
)

// reapsLater reasons that a close returns before its child's reap completes, so
// a test asserting the reap's effects waits for waitDone. It is a no-op, so no
// mutant on the wait below can change the test's outcome.
func reapsLater(t *testing.T, ses *Session) {
	t.Helper()
	if ses == nil {
		t.Skip("the close returned no session")
	}
	<-ses.waitDone
}

// TestSessionReaperClosesLiveSessions pins the signal teardown: a pty session
// leads its own process group, so the msb run lock's process-group termination
// cannot reach it. The reaper must stop every tracked session and wait for it to
// be reaped before the test binary exits, and the reaped session leaves the
// registry.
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

	closeLiveSessions(5 * time.Second)

	for _, ses := range sessions {
		reapsLater(t, ses)
		if !ses.HasExited() {
			t.Error("closeLiveSessions left a live session running")
		}
		if trackedSession(ses) {
			t.Error("the closed session is still tracked by the reaper")
		}
	}
}

// TestSessionReaperRefusesAStartAfterItBegins pins the other half of the
// coordination: a session started once the teardown is under way is not
// registered — registering it would leave it unstopped past the re-raise — so the
// start is refused and its caller can kill it. It is last alphabetically in its
// file, so it arms the teardown only after every test that starts a session ran.
func TestSessionReaperRefusesAStartAfterItBegins(t *testing.T) {
	closeLiveSessions(5 * time.Second)

	ses, err := StartUnderPTY("", nil, []string{"/bin/sh", "-c", "sleep 30"})
	if !errors.Is(err, startRefused) {
		t.Fatalf("StartUnderPTY after the teardown began = %v, want the refused start", err)
	}
	if ses != nil {
		t.Fatal("StartUnderPTY returned a session it did not register")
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
