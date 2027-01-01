package journeys

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// launchShellCommand reports a shell that exits before its prompt, so a caller
// never treats a dead client as a submitted command.
func TestLaunchShellCommandReportsAMissingPrompt(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	binary := filepath.Join(root, "launcher")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexit 7\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	c := &Context{
		TB: t, Root: root, Home: t.TempDir(), Project: root, Binary: binary,
		Agent: opencode2AgentName, Harness: opencode2Harness,
	}
	err := launchShellCommand(c, "echo hi")
	if err == nil {
		t.Fatal("a shell that never shows its prompt: got nil error")
	}
	if !strings.Contains(err.Error(), shellPromptMarker) && !strings.Contains(err.Error(), "exited") {
		t.Errorf("error = %v, want the missing-prompt or early-exit reason", err)
	}
}

type fakeShellCommandSession struct {
	exited         bool
	exitAfterWrite bool
	writeErr       error
	waitCode       int
	waitErr        error
	waitCalls      int
}

func (session *fakeShellCommandSession) HasExited() bool { return session.exited }

func (session *fakeShellCommandSession) Write([]byte) error {
	if session.exitAfterWrite {
		session.exited = true
	}
	return session.writeErr
}

// TestTypeUntilExitReturnsOnceTheShellExits pins that waiting for the shell
// exit is not delayed by the retype interval: a command that exits right after
// the input is typed must be observed at once, not after keyRetypeInterval.
func TestTypeUntilExitReturnsOnceTheShellExits(t *testing.T) {
	t.Parallel()
	session := &fakeShellCommandSession{exitAfterWrite: true}
	start := time.Now()
	if err := typeUntilExit(session, []byte("true; exit\r"), 10*time.Second); err != nil {
		t.Fatalf("typeUntilExit: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Errorf("typeUntilExit waited %s after the shell exited, want it to return at once", elapsed)
	}
}

func (*fakeShellCommandSession) OutputTail() string { return "fake shell output" }

type waitResultShellSession struct {
	fakeShellCommandSession

	wait func(time.Duration) (int, error)
}

func (session *waitResultShellSession) WaitExit(duration time.Duration) (int, error) {
	return session.wait(duration)
}

func TestTypeUntilExitTimesOutWhenTheBudgetIsSpent(t *testing.T) {
	now := time.Unix(1000, 0)
	original := shellCommandNow
	t.Cleanup(func() { shellCommandNow = original })
	shellCommandNow = func() time.Time { return now }

	session := &waitResultShellSession{wait: func(duration time.Duration) (int, error) {
		if duration <= 0 {
			return 0, nil
		}
		return 0, errors.New("still running")
	}}
	err := typeUntilExit(session, []byte("true; exit\r"), 0)
	if err == nil || !strings.Contains(err.Error(), "did not exit within 0s") ||
		!strings.Contains(err.Error(), "fake shell output") {
		t.Fatalf("typeUntilExit = %v, want the timeout error with output tail", err)
	}
}

func TestTypeUntilExitAcceptsAWaitWithinTheRemainingBudget(t *testing.T) {
	now := time.Unix(1000, 0)
	original := shellCommandNow
	t.Cleanup(func() { shellCommandNow = original })
	shellCommandNow = func() time.Time { return now }

	waits := 0
	session := &waitResultShellSession{wait: func(duration time.Duration) (int, error) {
		waits++
		if duration != time.Nanosecond {
			t.Errorf("WaitExit duration = %s, want the remaining 1ns budget", duration)
		}
		return 0, nil
	}}
	if err := typeUntilExit(session, []byte("true; exit\r"), time.Nanosecond); err != nil {
		t.Fatalf("typeUntilExit = %v, want success", err)
	}
	if waits != 1 {
		t.Errorf("WaitExit calls = %d, want 1", waits)
	}
}

type exitOnWaitShellSession struct {
	fakeShellCommandSession

	writeCalls int
	waitCalls  int
}

func (session *exitOnWaitShellSession) Write([]byte) error {
	session.writeCalls++
	if session.writeCalls > 1 {
		return errors.New("rewrote after a successful wait")
	}
	return nil
}

func (session *exitOnWaitShellSession) WaitExit(time.Duration) (int, error) {
	session.waitCalls++
	if session.waitCalls > 1 {
		return 0, errors.New("waited after a successful wait")
	}
	return 0, nil
}

func TestTypeUntilExitReturnsWhenWaitExitSucceeds(t *testing.T) {
	t.Parallel()
	session := &exitOnWaitShellSession{}
	if err := typeUntilExit(session, []byte("true; exit\r"), 10*time.Second); err != nil {
		t.Fatalf("typeUntilExit = %v, want nil after WaitExit reports the exit", err)
	}
	if session.writeCalls != 1 || session.waitCalls != 1 {
		t.Errorf("calls = %d writes, %d waits; want one each", session.writeCalls, session.waitCalls)
	}
}

func (session *fakeShellCommandSession) WaitExit(time.Duration) (int, error) {
	session.waitCalls++
	return session.waitCode, session.waitErr
}

func TestRunShellCommandReturnsInputFailureWithoutWaiting(t *testing.T) {
	t.Parallel()
	cause := errors.New("terminal write failed")
	session := &fakeShellCommandSession{writeErr: cause, waitCode: 7}

	code, err := runShellCommand(session, "true")
	if code != 0 || !errors.Is(err, cause) {
		t.Errorf("runShellCommand = %d, %v; want zero and the input error", code, err)
	}
	if session.waitCalls != 0 {
		t.Errorf("WaitExit called %d times after input failed, want none", session.waitCalls)
	}
}

func TestRunShellCommandReturnsWaitFailure(t *testing.T) {
	t.Parallel()
	cause := errors.New("process wait failed")
	session := &fakeShellCommandSession{exited: true, waitCode: 7, waitErr: cause}

	code, err := runShellCommand(session, "true")
	if code != 7 || !errors.Is(err, cause) {
		t.Errorf("runShellCommand = %d, %v; want exit 7 and the wait error", code, err)
	}
	if session.waitCalls != 1 {
		t.Errorf("WaitExit called %d times, want once", session.waitCalls)
	}
}

type fakePromptSession struct {
	marker    string
	markerErr error
	writeErr  error
	waitErr   error
}

func (session *fakePromptSession) WaitForAnyMarker(time.Duration, ...string) (string, error) {
	return session.marker, session.markerErr
}

func (session *fakePromptSession) Write([]byte) error { return session.writeErr }

func (session *fakePromptSession) WaitForMarker(string, time.Duration) error {
	return session.waitErr
}

// TestWaitForShellPromptWrapsTheReconfigAnswerWriteFailure pins that a failed
// answer to the reconfig prompt is reported, not swallowed by the following
// prompt wait.
func TestWaitForShellPromptWrapsTheReconfigAnswerWriteFailure(t *testing.T) {
	t.Parallel()
	cause := errors.New("terminal write failed")
	session := &fakePromptSession{marker: reconfigPromptMarker, writeErr: cause}

	err := waitForShellPrompt(session)
	if !errors.Is(err, cause) {
		t.Errorf("waitForShellPrompt error = %v, want it to wrap the write cause", err)
	}
	if err == nil || !strings.Contains(err.Error(), "answer the launcher's reconfig prompt") {
		t.Errorf("waitForShellPrompt error = %v, want the reconfig-answer context", err)
	}
}

// TestWaitForShellPromptReturnsThePostAnswerPromptFailure pins that a shell
// which never shows its prompt after the reconfig answer is not treated as
// ready.
func TestWaitForShellPromptReturnsThePostAnswerPromptFailure(t *testing.T) {
	t.Parallel()
	cause := errors.New("shell prompt never appeared")
	session := &fakePromptSession{marker: reconfigPromptMarker, waitErr: cause}

	err := waitForShellPrompt(session)
	if !errors.Is(err, cause) {
		t.Errorf("waitForShellPrompt error = %v, want the prompt wait cause", err)
	}
}

func TestRunInShellReturnsCommandFailure(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	binary := filepath.Join(root, "launcher")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf 'dev@vm:/workspace$ '\nread _line\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	context := &Context{
		TB: t, Root: root, Home: t.TempDir(), Project: root, Binary: binary,
		Agent: opencode2AgentName, Harness: opencode2Harness,
	}
	cause := errors.New("journey shell command failed")

	code, session, err := runInShellWithCommandRunner(
		context,
		"true",
		func(shellCommandSession, string) (int, error) { return 0, cause },
	)
	if code != 0 || session == nil || !errors.Is(err, cause) {
		t.Errorf("runInShell = %d, %v, %v; want zero, a session, and the command error", code, session, err)
	}
}

// TestRunInShellReturnsThePromptFailure pins that a shell exiting before its
// prompt is reported instead of the command being typed into the dead session.
func TestRunInShellReturnsThePromptFailure(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	binary := filepath.Join(root, "launcher")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexit 7\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	context := &Context{
		TB: t, Root: root, Home: t.TempDir(), Project: root, Binary: binary,
		Agent: opencode2AgentName, Harness: opencode2Harness,
	}

	code, session, err := runInShellWithCommandRunner(context, "true", runShellCommand)
	if code != 0 || session == nil || err == nil {
		t.Errorf("runInShell = %d, %v, %v; want zero, a session, and the prompt error", code, session, err)
	}
}

func TestRunInShellAsideForCleanupReturnsStartFailure(t *testing.T) {
	t.Parallel()
	root, home, project := t.TempDir(), t.TempDir(), t.TempDir()
	context := &Context{
		Root: root, Home: home, Project: project, Agent: opencode2AgentName,
		Binary: filepath.Join(t.TempDir(), "missing-launcher"), Harness: opencode2Harness,
	}

	code, session, err := runInShellAsideForCleanup(context, "true")
	if code != 0 || session != nil || err == nil || !errors.Is(err, os.ErrNotExist) ||
		!strings.Contains(err.Error(), "start cleanup shell") {
		t.Errorf("cleanup shell start = %d, %v, %v; want zero, nil, wrapped start error", code, session, err)
	}
}

// TestRunInShellAsideForCleanupReportsAPromptFailure pins that a cleanup shell
// exiting before its prompt releases the session and reports the prompt failure
// rather than running the command against a dead client.
func TestRunInShellAsideForCleanupReportsAPromptFailure(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	binary := filepath.Join(root, "launcher")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexit 7\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	context := &Context{
		Root: root, Home: t.TempDir(), Project: t.TempDir(), Binary: binary,
		Agent: opencode2AgentName, Harness: opencode2Harness,
	}

	code, session, outputComplete, err := runCleanupShell(context, "true", runShellCommand)
	if code != 0 || session == nil || outputComplete || err == nil ||
		!strings.Contains(err.Error(), "wait for the cleanup shell prompt") {
		t.Errorf(
			"cleanup shell = %d, %v, complete %v, %v; want zero, a session, incomplete output, and the prompt error",
			code,
			session,
			outputComplete,
			err,
		)
	}
}

func TestRunInShellAsideForCleanupReturnsTheCommandError(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	binary := filepath.Join(root, "launcher")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf 'dev@vm:/workspace$ '\nread _line\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	context := &Context{
		Root: root, Home: t.TempDir(), Project: t.TempDir(), Binary: binary,
		Agent: opencode2AgentName, Harness: opencode2Harness,
	}
	cause := errors.New("command failed")

	code, session, outputComplete, err := runCleanupShell(context, "true",
		func(shell shellCommandSession, _ string) (int, error) {
			// The fixture blocks on read after its prompt, so the command releases it
			// instead of racing its exit; the drain then has output to finish.
			if writeErr := shell.Write([]byte("\n")); writeErr != nil {
				t.Fatalf("release the cleanup shell fixture: %v", writeErr)
			}
			return 7, cause
		})
	if code != 7 || session == nil || !outputComplete || !errors.Is(err, cause) {
		t.Errorf("cleanup shell = %d, %v, complete %v, %v; want 7, a session, complete output, and the command error",
			code, session, outputComplete, err)
	}
	if context.Session != nil || len(context.Clients) != 0 {
		t.Errorf("cleanup shell changed the journey clients: %v, %v", context.Session, context.Clients)
	}
}

type recordingCleanupShell struct {
	fakeShellCommandSession

	calls        []string
	grace        time.Duration
	drainStalled bool
}

func (session *recordingCleanupShell) DrainOutput(grace time.Duration) bool {
	session.calls = append(session.calls, "drain")
	session.grace = grace
	return !session.drainStalled
}

func (session *recordingCleanupShell) Close() {
	session.calls = append(session.calls, "close")
}

func TestRunInShellAsideForCleanupDrainsOutputBeforeClosing(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name         string
		code         int
		err          error
		drainStalled bool
	}{
		{name: "command succeeds"},
		{name: "command fails", code: 7, err: errors.New("cleanup shell command failed")},
		{name: "drain stalls", drainStalled: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			session := &recordingCleanupShell{drainStalled: test.drainStalled}
			code, outputComplete, err := finishCleanupShell(
				session,
				"cleanup",
				func(passedSession shellCommandSession, command string) (int, error) {
					if passedSession != session || command != "cleanup" {
						t.Errorf("run command = %v, %q; want the cleanup session and command", passedSession, command)
					}
					session.calls = append(session.calls, "run")
					return test.code, test.err
				},
			)
			if code != test.code || !errors.Is(err, test.err) {
				t.Errorf("cleanup shell = %d (%v), want %d (%v)", code, err, test.code, test.err)
			}
			if outputComplete == test.drainStalled {
				t.Errorf("cleanup shell output complete = %v, want %v", outputComplete, !test.drainStalled)
			}
			if diff := cmp.Diff([]string{"run", "drain", "close"}, session.calls); diff != "" {
				t.Errorf(
					"cleanup shell calls = %v, want %v (-want +got):\n%s",
					session.calls,
					[]string{"run", "drain", "close"},
					diff,
				)
			}
			if want := scaled(worktreeLineTimeout); session.grace != want {
				t.Errorf("drain grace = %s, want %s", session.grace, want)
			}
		})
	}
}

// TestRunInShellKeepsTheCurrentVMWhenTheReconfigPromptAppears pins that a shell
// launched beside a VM whose recorded policy differs from its launch's (a
// learn-mode run's observation proxy, say) takes the prompt's default instead of
// typing its command into the prompt and reading the rejected input as output.
func TestRunInShellKeepsTheCurrentVMWhenTheReconfigPromptAppears(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	binary := filepath.Join(root, "launcher")
	script := `#!/bin/sh
printf 'Project VM config changed:\n'
printf 'Applying requires rebuilding the VM, which would disconnect 1 active session(s).\n'
printf '  k) Keep current VM (default) - defer this change\n'
printf '  default [k] '
IFS= read -r answer
[ -z "$answer" ] || exit 9
printf 'dev@vm:/workspace$ '
IFS= read -r command
[ "$command" = "echo hi; exit" ] || exit 8
exit 0
`
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	context := &Context{
		TB: t, Root: root, Home: t.TempDir(), Project: t.TempDir(), Binary: binary,
		Agent: opencode2AgentName, Harness: opencode2Harness,
	}

	code, session, err := runInShellWithCommandRunner(context, "echo hi", runShellCommand)
	if err != nil || code != 0 {
		t.Fatalf("runInShell = %d, %v; want 0 and no error (session: %s)", code, err, session.OutputTail())
	}
}

// TestRunInShellRunsTheCommandOnceTheShellPromptAppears pins that waiting for
// the prompt does not disturb the plain launch: the command is typed on the
// prompt it already waited for.
func TestRunInShellRunsTheCommandOnceTheShellPromptAppears(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	binary := filepath.Join(root, "launcher")
	script := `#!/bin/sh
printf 'dev@vm:/workspace$ '
IFS= read -r command
[ "$command" = "echo hi; exit" ] || exit 8
exit 0
`
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	context := &Context{
		TB: t, Root: root, Home: t.TempDir(), Project: t.TempDir(), Binary: binary,
		Agent: opencode2AgentName, Harness: opencode2Harness,
	}

	code, session, err := runInShellWithCommandRunner(context, "echo hi", runShellCommand)
	if err != nil || code != 0 {
		t.Fatalf("runInShell = %d, %v; want 0 and no error (session: %s)", code, err, session.OutputTail())
	}
}

type recordingHistoryShell struct {
	writes            []string
	events            []string
	markerErrors      map[string]error
	writeError        error
	commandWriteError error
	exitWriteError    error
	waitCode          int
	waitError         error
}

func (session *recordingHistoryShell) HasExited() bool { return false }

func (session *recordingHistoryShell) Write(input []byte) error {
	session.writes = append(session.writes, string(input))
	session.events = append(session.events, "write")
	if len(session.writes) == 1 {
		return session.writeError
	}
	if len(session.writes) == 2 {
		return session.commandWriteError
	}
	if len(session.writes) == 3 {
		return session.exitWriteError
	}
	return nil
}

func (session *recordingHistoryShell) OutputTail() string { return "recorded shell output" }

func (session *recordingHistoryShell) WaitExit(time.Duration) (int, error) {
	session.events = append(session.events, "exit")
	return session.waitCode, session.waitError
}

func (session *recordingHistoryShell) WaitForMarker(marker string, _ time.Duration) error {
	session.events = append(session.events, "marker:"+marker)
	return session.markerErrors[marker]
}

func TestRunShellCommandWithoutHistoryDisablesHistoryBeforeSendingCommand(t *testing.T) {
	t.Parallel()
	session := &recordingHistoryShell{markerErrors: map[string]error{}}
	const credential = "host-key-value"

	exitCode, err := runShellCommandWithoutHistory(session, "grep -Fq "+shellQuote(credential))
	if err != nil || exitCode != 0 {
		t.Fatalf("runShellCommandWithoutHistory = %d, %v; want 0 and no error", exitCode, err)
	}
	if len(session.writes) != 3 {
		t.Fatalf("writes = %q, want the history setup, check command, and exit", session.writes)
	}
	if strings.Contains(session.writes[0], credential) ||
		strings.Contains(session.writes[0], shellHistoryDisabledMarker) ||
		!strings.Contains(session.writes[0], "set +o history") ||
		!strings.Contains(session.writes[0], "stty -echo") {
		t.Errorf("history setup = %q, want history and echo disabled without the credential", session.writes[0])
	}
	if !strings.Contains(session.writes[1], credential) {
		t.Errorf("check command = %q, want the credential check after history is disabled", session.writes[1])
	}
	if session.writes[2] != "exit \"$commandStatus\"\r" {
		t.Errorf("exit command = %q, want to exit after the markers are observed", session.writes[2])
	}
	wantEvents := []string{
		"write",
		"marker:" + shellHistoryDisabledMarker,
		"write",
		"marker:" + shellCommandStartedMarker,
		"marker:" + shellCommandCompletedMarker,
		"write",
		"exit",
	}
	if diff := cmp.Diff(wantEvents, session.events); diff != "" {
		t.Errorf("events = %v, want %v (-want +got):\n%s", session.events, wantEvents, diff)
	}
}

func TestRunShellCommandWithoutHistoryReportsExitWriteFailure(t *testing.T) {
	t.Parallel()
	cause := errors.New("shell exit write failed")
	session := &recordingHistoryShell{
		markerErrors:   map[string]error{},
		exitWriteError: cause,
	}

	code, err := runShellCommandWithoutHistory(session, "true")
	if code != 0 || !errors.Is(err, cause) || !strings.Contains(err.Error(), "exit the credential-check shell") {
		t.Fatalf("runShellCommandWithoutHistory = %d, %v; want the exit-write error", code, err)
	}
	wantEvents := []string{
		"write",
		"marker:" + shellHistoryDisabledMarker,
		"write",
		"marker:" + shellCommandStartedMarker,
		"marker:" + shellCommandCompletedMarker,
		"write",
	}
	if diff := cmp.Diff(wantEvents, session.events); diff != "" {
		t.Errorf(
			"events = %v, want %v without waiting for shell exit (-want +got):\n%s",
			session.events,
			wantEvents,
			diff,
		)
	}
}

func TestRunShellCommandWithoutHistoryCompletesOnAnInteractiveShell(t *testing.T) {
	t.Parallel()
	shellPath, err := exec.LookPath("bash")
	if err != nil {
		t.Skipf("bash is not installed: %v", err)
	}
	for _, test := range []struct {
		name     string
		command  string
		wantCode int
	}{
		{
			name:     "success",
			command:  `test -n "$JOURNEYS_TEST_VALUE" && test "$JOURNEYS_TEST_VALUE" != 'host-key-value'`,
			wantCode: 0,
		},
		{name: "failure", command: "false", wantCode: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			session := driver.MustStartUnderPTY(t, home, []string{
				"HOME=" + home,
				"PATH=/usr/bin:/bin",
				"TERM=xterm-256color",
				"PS1=journey$ ",
				"HISTFILE=" + filepath.Join(home, ".bash_history"),
				"JOURNEYS_TEST_VALUE=not-host-key",
			}, shellPath, "--noprofile", "--norc", "-i")
			if err := session.WaitForMarker("journey$ ", 5*time.Second); err != nil {
				t.Fatalf("wait for the local shell prompt: %v", err)
			}

			code, err := runShellCommandWithoutHistory(session, test.command)
			if err != nil || code != test.wantCode {
				t.Fatalf("runShellCommandWithoutHistory = %d, %v; want exit %d (output: %s)",
					code, err, test.wantCode, session.OutputTail())
			}
		})
	}
}

func TestRunShellCommandWithoutHistoryNeverSendsTheCheckIfSetupFails(t *testing.T) {
	t.Parallel()
	cause := errors.New("history setup failed")
	for _, test := range []struct {
		name              string
		writeError        error
		commandWriteError error
		markerErrors      map[string]error
		wantWrites        int
		wantEvents        []string
	}{
		{name: "history setup write failed", writeError: cause, wantWrites: 1, wantEvents: []string{"write"}},
		{
			name:         "history was not disabled",
			markerErrors: map[string]error{shellHistoryDisabledMarker: cause},
			wantWrites:   1,
			wantEvents:   []string{"write", "marker:" + shellHistoryDisabledMarker},
		},
		{
			name:              "check command write failed",
			commandWriteError: cause,
			wantWrites:        2,
			wantEvents:        []string{"write", "marker:" + shellHistoryDisabledMarker, "write"},
		},
		{
			name:         "check command did not start",
			markerErrors: map[string]error{shellCommandStartedMarker: cause},
			wantWrites:   2,
			wantEvents: []string{
				"write", "marker:" + shellHistoryDisabledMarker,
				"write", "marker:" + shellCommandStartedMarker,
			},
		},
		{
			name:         "check command did not finish",
			markerErrors: map[string]error{shellCommandCompletedMarker: cause},
			wantWrites:   2,
			wantEvents: []string{
				"write", "marker:" + shellHistoryDisabledMarker,
				"write", "marker:" + shellCommandStartedMarker,
				"marker:" + shellCommandCompletedMarker,
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			session := &recordingHistoryShell{
				writeError: test.writeError, commandWriteError: test.commandWriteError, markerErrors: test.markerErrors,
			}
			code, err := runShellCommandWithoutHistory(session, "grep -Fq 'host-key-value'")
			if code != 0 || !errors.Is(err, cause) {
				t.Fatalf("runShellCommandWithoutHistory error = %v, want the setup cause", err)
			}
			if len(session.writes) != test.wantWrites || cmp.Diff(test.wantEvents, session.events) != "" {
				t.Errorf("writes/events = %q, %v; want %d writes and events %v",
					session.writes, session.events, test.wantWrites, test.wantEvents)
			}
		})
	}
}

func TestRunShellCommandWithoutHistoryRequiresMarkerSupport(t *testing.T) {
	t.Parallel()
	code, err := runShellCommandWithoutHistory(&fakeShellCommandSession{}, "true")
	if code != 0 || err == nil || !strings.Contains(err.Error(), "cannot confirm history is disabled") {
		t.Errorf("runShellCommandWithoutHistory = %d, %v; want the marker-support error", code, err)
	}
}

func TestRequireShellSuccessReportsTheShellFailure(t *testing.T) {
	t.Parallel()
	failure := errors.New("no shell")
	err := requireShellSuccess(&Context{TB: t}, func(*Context, string) (int, *driver.Session, error) {
		return 0, nil, failure
	}, "true", "checking")
	if !errors.Is(err, failure) {
		t.Errorf("error = %v, want %v", err, failure)
	}
}

func TestRequireShellSuccessReportsTheExitCodeAndOutput(t *testing.T) {
	t.Parallel()
	session := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "printf guest-output")
	if _, err := session.WaitExit(time.Minute); err != nil {
		t.Fatal(err)
	}
	session.DrainOutput(time.Minute)
	var command string
	runShell := func(_ *Context, got string) (int, *driver.Session, error) {
		command = got
		return 3, session, nil
	}

	err := requireShellSuccess(&Context{TB: t}, runShell, "false", "checking")

	if want := `checking exited 3: "guest-output"`; err == nil || err.Error() != want {
		t.Errorf("error = %v, want %s", err, want)
	}
	if command != "false" {
		t.Errorf("command = %q, want %q", command, "false")
	}
}
