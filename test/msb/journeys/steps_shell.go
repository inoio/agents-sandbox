package journeys

import (
	"errors"
	"fmt"
	"time"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// keyRetypeInterval is how often typeUntilExit types its input again. The
// launcher's attach takes the terminal only once the VM is up, so input typed
// earlier can be lost.
const keyRetypeInterval = 2 * time.Second

const (
	shellHistoryDisabledMarker  = "__journey_shell_history_disabled__"
	shellCommandStartedMarker   = "__journey_shell_command_started__"
	shellCommandCompletedMarker = "__journey_shell_command_completed__"
)

// launchShellCommand waits for a new shell's prompt and submits command once.
// The shell exits with the command's status, which the caller checks after
// completing any interactive exchange.
func launchShellCommand(c *Context, command string) error {
	launchClient(c, []string{"shell"}, nil)
	if err := waitForShellPrompt(c.Session); err != nil {
		return err
	}
	return c.Session.Write([]byte(command + "; exit\r"))
}

// shellPromptSession is the driver surface waitForShellPrompt needs. *driver.Session
// satisfies it; the tests use a fake to reach the answer-write and prompt-wait
// failures a real pty cannot be made to produce deterministically.
type shellPromptSession interface {
	WaitForAnyMarker(timeout time.Duration, markers ...string) (string, error)
	Write([]byte) error
	WaitForMarker(marker string, timeout time.Duration) error
}

// waitForShellPrompt waits for a new shell's prompt, answering the launcher's
// reconfig prompt with its default first when the launch asks it. A journey
// attaches a shell to the VM its own run created, whose policy a plain shell
// launch does not reproduce (a learn-mode run's observation proxy is the common
// case); taking the prompt's default keeps that VM instead of typing the command
// into the prompt.
func waitForShellPrompt(session shellPromptSession) error {
	marker, err := session.WaitForAnyMarker(
		scaled(shellPromptTimeout), reconfigPromptMarker, shellPromptMarker)
	if err != nil {
		return err
	}
	if marker != reconfigPromptMarker {
		return nil
	}
	// The default (keep the current VM) is an empty answer.
	if err := session.Write([]byte("\r")); err != nil {
		return fmt.Errorf("answer the launcher's reconfig prompt: %w", err)
	}
	return session.WaitForMarker(shellPromptMarker, scaled(shellPromptTimeout))
}

// typeUntilExit types input into ses until the process exits or budget
// elapses. The input must end the process (a shell line ending in exit), so a
// repeat only runs once more when the first was lost.
type shellCommandSession interface {
	HasExited() bool
	Write([]byte) error
	OutputTail() string
	WaitExit(time.Duration) (int, error)
}

var shellCommandNow = time.Now

func typeUntilExit(ses shellCommandSession, input []byte, budget time.Duration) error {
	deadline := shellCommandNow().Add(budget)
	for {
		if ses.HasExited() {
			return nil
		}
		if err := ses.Write(input); err != nil {
			return fmt.Errorf("type the shell input: %w", err)
		}
		remaining := deadline.Sub(shellCommandNow())
		if remaining <= 0 {
			return fmt.Errorf("the shell did not exit within %s; output: %s", budget, ses.OutputTail())
		}
		// WaitExit returns as soon as the shell exits, so a lost input costs
		// the retype interval, not a successful one.
		if _, err := ses.WaitExit(min(keyRetypeInterval, remaining)); err == nil {
			return nil
		}
	}
}

// runInShell types command into a new `agents-sandbox shell` client, ending
// the shell with the command's status, and returns that status.
func runInShell(c *Context, command string) (int, *driver.Session, error) {
	return runInShellWithCommandRunner(c, command, runShellCommand)
}

func runInShellWithCommandRunner(
	c *Context,
	command string,
	runCommand func(shellCommandSession, string) (int, error),
) (int, *driver.Session, error) {
	launchClient(c, []string{"shell"}, nil)
	if err := waitForShellPrompt(c.Session); err != nil {
		return 0, c.Session, err
	}
	code, err := runCommand(c.Session, command)
	return code, c.Session, err
}

// runInShellAsideForCleanup starts a shell without fatal start handling and
// closes the temporary session when the command ends. It leaves the active
// client and client list untouched.
func runInShellAsideForCleanup(c *Context, command string) (int, *driver.Session, error) {
	code, session, _, err := runCleanupShell(c, command, runShellCommand)
	return code, session, err
}

// runCleanupShell runs command like runInShellAsideForCleanup and also reports
// whether the session's output finished draining before the session closed, so
// a caller that parses the output can refuse a truncated capture.
func runCleanupShell(
	c *Context,
	command string,
	runCommand func(shellCommandSession, string) (int, error),
) (code int, session *driver.Session, outputComplete bool, err error) {
	directory, environment, arguments := launcherInvocation(c, []string{"shell"}, nil)
	session, err = driver.TryLaunch(directory, environment, arguments...)
	if err != nil {
		// gomutants:disable-next-line RETURN_TRUE reason="callers read outputComplete only when err is nil"
		return 0, nil, false, fmt.Errorf("start cleanup shell: %w", err)
	}
	if promptErr := waitForShellPrompt(session); promptErr != nil {
		// The session is closed through finishCleanupShell's own flow below only
		// when the command runs; a prompt failure still has to release the client.
		session.Close()
		return 0, session, false, fmt.Errorf("wait for the cleanup shell prompt: %w", promptErr)
	}
	code, outputComplete, err = finishCleanupShell(session, command, runCommand)
	// gomutants:disable-next-line RETURN_TRUE reason="passes finishCleanupShell's drain result through, which its own test pins; a stalled drain on a real session costs the whole drain grace"
	return code, session, outputComplete, err
}

type cleanupShellSession interface {
	shellCommandSession
	DrainOutput(time.Duration) bool
	Close()
}

func finishCleanupShell(
	session cleanupShellSession,
	command string,
	runCommand func(shellCommandSession, string) (int, error),
) (int, bool, error) {
	defer session.Close()
	code, err := runCommand(session, command)
	outputComplete := session.DrainOutput(scaled(worktreeLineTimeout))
	return code, outputComplete, err
}

func runShellCommand(session shellCommandSession, command string) (int, error) {
	budget := scaled(loginExitTimeout)
	if err := typeUntilExit(session, []byte(command+"; exit\r"), budget); err != nil {
		return 0, err
	}
	return session.WaitExit(budget)
}

type shellCommandMarkerSession interface {
	shellCommandSession
	WaitForMarker(string, time.Duration) error
}

// runShellCommandWithoutHistory disables shell history and terminal echo before
// sending a command that contains a host credential. The markers confirm the
// shell accepted each line without retyping a long-running scan.
func runShellCommandWithoutHistory(session shellCommandSession, command string) (int, error) {
	markerSession, ok := session.(shellCommandMarkerSession)
	if !ok {
		return 0, errors.New("shell session cannot confirm history is disabled")
	}
	historyCommand := "set +o history && stty -echo && printf '%s%s\\n' " +
		shellQuote("__journey_shell_history_") + " " + shellQuote("disabled__")
	if err := session.Write([]byte(historyCommand + "\r")); err != nil {
		return 0, fmt.Errorf("disable history before the credential check: %w", err)
	}
	if err := markerSession.WaitForMarker(shellHistoryDisabledMarker, scaled(shellPromptTimeout)); err != nil {
		return 0, fmt.Errorf("wait for history to be disabled: %w", err)
	}

	commandBlock := "printf '%s\\n' " + shellQuote(shellCommandStartedMarker) + "\n(\n" + command +
		"\n)\ncommandStatus=$?\nprintf '%s:%s\\n' " + shellQuote(shellCommandCompletedMarker) +
		" \"$commandStatus\""
	if err := session.Write([]byte(commandBlock + "\r")); err != nil {
		return 0, fmt.Errorf("type the credential check: %w", err)
	}
	if err := markerSession.WaitForMarker(shellCommandStartedMarker, scaled(shellPromptTimeout)); err != nil {
		return 0, fmt.Errorf("wait for the credential check to start: %w", err)
	}
	if err := markerSession.WaitForMarker(shellCommandCompletedMarker, scaled(loginExitTimeout)); err != nil {
		return 0, fmt.Errorf("wait for the credential check to finish: %w", err)
	}
	// WaitForMarker rejects output from an exited process, so leave the shell
	// alive until both markers have been observed.
	if err := session.Write([]byte("exit \"$commandStatus\"\r")); err != nil {
		return 0, fmt.Errorf("exit the credential-check shell: %w", err)
	}
	return session.WaitExit(scaled(loginExitTimeout))
}

func runInShellAsideWithoutHistory(c *Context, command string) (int, *driver.Session, error) {
	return runInShellAsideWithCommandRunner(c, command, runShellCommandWithoutHistory)
}

func runInShellAsideWithCommandRunner(
	c *Context,
	command string,
	runCommand func(shellCommandSession, string) (int, error),
) (int, *driver.Session, error) {
	active, clients := c.Session, c.Clients
	defer func() { c.Session, c.Clients = active, clients }()
	return runInShellWithCommandRunner(c, command, runCommand)
}

// requireShellSuccess runs command through runShell and fails when the shell
// could not run or the command exited non-zero, naming activity and quoting the
// session's output.
func requireShellSuccess(c *Context, runShell worktreeShellRunner, command, activity string) error {
	code, session, err := runShell(c, command)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("%s exited %d: %s", activity, code, session.OutputTail())
	}
	return nil
}

// logHarnessDiagnostics prints the harness's own view of its sessions
// (Driving.Diagnostics) from the journey's VM, read through a shell client, so
// a failure the launcher's output does not explain carries the harness's view
// before the sweep removes the VM. The journey's active client is kept.
func logHarnessDiagnostics(c *Context) {
	logDiagnostics(c, c.Harness.Drive.Diagnostics)
}

func logReplyDiagnostics(c *Context) {
	logDiagnostics(c, c.Harness.Drive.ReplyDiagnostics)
}

func logDiagnostics(c *Context, command string) {
	if command == "" {
		return
	}
	active, clients := c.Session, c.Clients
	defer func() { c.Session, c.Clients = active, clients }()
	code, ses, err := runInShell(c, command)
	c.TB.Logf("%s diagnostics (exit %d, %v):\n%s", c.Agent, code, err, driver.StripANSI(ses.Output()))
}
