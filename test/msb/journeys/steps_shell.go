package journeys

import (
	"fmt"
	"time"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// keyRetypeInterval is how often typeUntilExit types its input again. The
// launcher's attach takes the terminal only once the VM is up, so input typed
// earlier can be lost.
const keyRetypeInterval = 2 * time.Second

// launchShellCommand waits for a new shell's prompt and submits command once.
// The shell exits with the command's status, which the caller checks after
// completing any interactive exchange.
func launchShellCommand(c *Context, command string) error {
	launchClient(c, []string{"shell"}, nil)
	if err := c.Session.WaitForMarker(shellPromptMarker, scaled(shellPromptTimeout)); err != nil {
		return err
	}
	return c.Session.Write([]byte(command + "; exit\r"))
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

func typeUntilExit(ses shellCommandSession, input []byte, budget time.Duration) error {
	return pollUntil(budget, keyRetypeInterval, func() (bool, error) {
		if ses.HasExited() {
			return true, nil
		}
		if err := ses.Write(input); err != nil {
			return false, fmt.Errorf("type the shell input: %w", err)
		}
		return false, nil
	}, func() error {
		return fmt.Errorf("the shell did not exit within %s; output: %s", budget, ses.OutputTail())
	})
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
