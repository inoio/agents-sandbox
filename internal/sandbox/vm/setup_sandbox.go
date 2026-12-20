package vm

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/homeconfig"
	"github.com/inoio/agents-sandbox/internal/sandbox/detached"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// defaultHookInterpreter is the interpreter used for a startup hook that does
// not declare a shebang.
const defaultHookInterpreter = "/bin/sh"

// hookFDIsTerminal is the terminal probe behind the production hook
// interactivity default; a variable so a test can pin the two-fd requirement.
var hookFDIsTerminal = term.IsTerminal

// hookInteractiveDefault reports whether a startup hook may run interactively:
// both the launcher's stdin and stdout are terminals. Requiring stdout keeps a
// redirected or piped run (agents-sandbox | tee log) on the non-interactive
// path, so a prompting hook fails visibly instead of blocking on a prompt the
// user cannot see.
func hookInteractiveDefault() bool {
	return hookFDIsTerminal(int(os.Stdin.Fd())) && hookFDIsTerminal(int(os.Stdout.Fd()))
}

// hookInteractiveFor resolves the hook interactivity the run was given: the
// injected seam when set, the production default otherwise.
func hookInteractiveFor(seams options.Seams) bool {
	if seams.HookInteractive != nil {
		return seams.HookInteractive()
	}
	return hookInteractiveDefault()
}

// runStartupHooks runs each configured startup hook inside the VM. When the
// launcher has a terminal (interactive) each hook runs through the interactive
// PTY attach, so a hook may prompt for a password or MFA; otherwise it runs
// through a non-interactive streaming exec with stdin closed, so a run without a
// TTY still runs the hooks. A hook with a shebang is executed directly so the VM
// kernel resolves the interpreter; one without falls back to /bin/sh. Hook
// scripts are marked executable during provisioning, so no +x bit is required on
// the host source. The hook's HOME is set so scripts can rely on it. The
// non-interactive arm's output is written verbatim to the session's
// stdout/stderr as the hook produces it; the interactive arm's output goes to
// the terminal through the PTY. The agent waits for the hook to finish and a
// hook that must outlive it is responsible for daemonizing itself. A hook that
// cannot start, or that exits non-zero, is reported with its target and the
// reason. Failures are logged, not fatal.
//
// It returns true when the user interrupted an interactive hook (Ctrl-C): the
// remaining hooks are skipped, because a hook the user stopped is usually a
// prerequisite a later one depends on, and the caller aborts the run.
func runStartupHooks(
	ctx context.Context,
	sb msb.Sandbox,
	hooks []homeconfig.HookSpec,
	ui termio.UI,
	interactive bool,
) bool {
	for _, h := range hooks {
		user := guest.DefaultUser
		home := "/home/dev"
		if h.Root {
			user = guest.RootUser
			home = "/root"
		}
		command := h.Target
		var args []string
		if !h.HasShebang {
			command = defaultHookInterpreter
			args = []string{h.Target}
		}
		ui.Infof("running startup hook %s (as %s, via %s)", h.Target, user, command)
		if runStartupHook(ctx, sb, h.Target, command, args, user, home, interactive, ui) {
			return true
		}
	}
	return false
}

// stderrTailBytes is the cap on stderr retained for a hook's failure warning.
// The hook's stderr is streamed to the UI in full; only the bounded tail is
// kept in launcher memory and echoed in the warning, so a hook with large
// stderr neither grows the launcher nor produces an unbounded log line.
const stderrTailBytes = 8 << 10

// stderrTail retains the last stderrTailBytes written bytes, discarding the
// oldest bytes first. It keeps its buffer at a fixed size once filled.
type stderrTail struct {
	buf []byte
}

func (t *stderrTail) Write(p []byte) {
	if len(p) >= stderrTailBytes {
		t.buf = append(t.buf[:0], p[len(p)-stderrTailBytes:]...)
		return
	}
	t.buf = append(t.buf, p...)
	if len(t.buf) > stderrTailBytes {
		t.buf = append(t.buf[:0], t.buf[len(t.buf)-stderrTailBytes:]...)
	}
}

// String returns the retained tail with surrounding whitespace trimmed.
func (t *stderrTail) String() string { return strings.TrimSpace(string(t.buf)) }

// runStartupHook runs one hook through the interactive PTY attach when the
// launcher has a terminal, or through the streaming exec seam otherwise. The
// interactive path streams the hook's output to the terminal itself; the
// streaming path is required, not the collected Exec: the collected response
// buffer is capped at ~1 MiB, so a hook that emits more would be cut off and
// misreported as failed even though it exited 0. A chunk is an arbitrary byte
// range, not a line, so the bytes go to the raw streams rather than through a
// line logger, which would add a newline per chunk and split lines that straddle
// chunks. The exit code is surfaced by the exited event; a hook that never
// starts, or a stream error, is logged as a warning, not fatal. It returns true
// only when the user interrupted the interactive hook.
func runStartupHook(
	ctx context.Context,
	sb msb.Sandbox,
	target, command string,
	args []string,
	user, home string,
	interactive bool,
	ui termio.UI,
) bool {
	if interactive {
		return runStartupHookInteractive(ctx, sb, target, command, args, user, home, ui)
	}
	handle, err := sb.ExecStream(
		ctx,
		command,
		args,
		msb.ExecRequest{User: user, Env: map[string]string{"HOME": home}},
	)
	if err != nil {
		ui.Warnf("startup hook %s failed: %v", target, err)
		return false
	}
	defer handle.Close()

	var stderr stderrTail
	for {
		event, err := handle.Recv(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return false
			}
			ui.Warnf("startup hook %s failed: %v", target, err)
			return false
		}
		switch event.Kind {
		case msb.StreamEventStdout:
			_, _ = ui.StdOut().Write(event.Data)
		case msb.StreamEventStderr:
			stderr.Write(event.Data)
			_, _ = ui.StdErr().Write(event.Data)
		case msb.StreamEventExited:
			if event.ExitCode != 0 {
				ui.Warnf("startup hook %s failed: %s", target, exitReason(event.ExitCode, stderr.String()))
			}
			return false
		case msb.StreamEventFailed:
			if event.Failure != "" {
				ui.Warnf("startup hook %s failed: %s", target, event.Failure)
			} else {
				ui.Warnf("startup hook %s failed: could not start", target)
			}
			return false
		}
	}
}

// runStartupHookInteractive runs one hook through the interactive PTY attach, so
// a hook that prompts for a password or MFA can read it from the launcher's
// terminal. The attach streams the hook's output itself and returns only an exit
// code, so the failure warning names the code without a stderr tail. It runs
// under SIGINT/SIGTERM cancellation like the agent attach, so Ctrl-C ends the
// hook and its terminal is restored instead of killing the launcher mid-attach,
// and it clears any guest-TUI emulator modes after an abnormal end (a signal
// death or an attach error) before the next launcher message. A failure is
// logged, not fatal; a failed attach is not retried through the streaming exec,
// because re-running a hook whose side effects may have started is worse than
// skipping it.
//
// It returns true when the user interrupted the hook (Ctrl-C or SIGTERM): the
// terminal is restored and the caller aborts the run, matching the agent attach,
// which also ends the run on a signal.
func runStartupHookInteractive(
	ctx context.Context,
	sb msb.Sandbox,
	target, command string,
	args []string,
	user, home string,
	ui termio.UI,
) bool {
	attachCtx, stopSignals := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	code, err := sb.AttachWith(
		attachCtx,
		command,
		args,
		msb.AttachRequest{User: user, Env: map[string]string{"HOME": home}},
	)
	interrupted := attachCtx.Err() != nil && ctx.Err() == nil
	if msb.AttachEndedAbnormally(err, code) || interrupted {
		termio.ResetTerminal(ui.StdOut())
	}
	if ctx.Err() != nil {
		return false
	}
	if interrupted {
		ui.Warnf("startup hook %s interrupted", target)
		return true
	}
	if err != nil {
		ui.Warnf("startup hook %s failed: %v", target, err)
		return false
	}
	if code != 0 {
		ui.Warnf("startup hook %s failed: exit %d", target, code)
	}
	return false
}

// exitReason describes a hook's non-zero exit for its failure warning: the exit
// code plus the retained stderr tail, which runStartupHook bounds.
func exitReason(exitCode int, tail string) string {
	if tail == "" {
		return fmt.Sprintf("exit %d", exitCode)
	}
	return fmt.Sprintf("exit %d: %s", exitCode, tail)
}

// interruptedExitCode is how the launcher exits after the user interrupts an
// interactive startup hook. 128+2 is the shell's convention for a process ended
// by SIGINT, so an interactive abort and a plain non-interactive run that dies
// on the signal both report 130 to a wrapping script.
const interruptedExitCode = 130

// ProvisionGuard runs provision, the home provisioning, inside whatever must
// stay ordered with it; nil provisions unguarded.
type ProvisionGuard func(provision func())

// PendingFollowUps names the durable follow-up markers a launch owns. Tokens
// bind each clear to the modification this launch applied: a launch clears a
// marker only while its token is still the persisted one, so an earlier launch
// finishing late cannot erase an obligation a newer launch wrote. An empty token
// matches only an unversioned marker.
//
//exhaustruct:ignore
type PendingFollowUps struct {
	DaemonRestartToken string
	BootSetup          bool
	BootSetupToken     string
}

// SetUpSandbox provisions a running project VM and returns the attach target.
// It writes the agent config files, records image provenance on a fresh boot,
// and then either restarts the agent daemon (restart, for a config change a VM
// that was already running must pick up) or, on a VM this run booted, runs the
// startup hooks, starts dockerd and ensures the agent daemon. It consumes the
// run's already-resolved agent capabilities (a) rather than re-looking-up the
// agent. The target is resolved from guestCWD and opts.Worktree.
func SetUpSandbox(
	ctx context.Context,
	k state.Key,
	sb msb.Sandbox,
	a agent.Resolved,
	opts options.RunOptions,
	seams options.Seams,
	cfs *reprovision.ConfigFiles,
	ui termio.UI,
	restart bool,
	boot VMBoot,
	pending PendingFollowUps,
	imageDigest string,
	guestCWD string,
	guardProvisioning ProvisionGuard,
) (string, error) {
	ui.Verbosef("expected config files: %v", cfs.Keys)

	// Provisioning (writing files) is idempotent and non-disruptive, so it is
	// always performed; without config to write it does nothing. Whether the
	// daemon is restarted to pick the config up is decided separately (the
	// restart flag): on a "keep" decision the files are still updated on disk so
	// the next daemon start sees them, without disturbing the running instance.
	provisioned := provisionSandbox(ctx, sb, cfs, ui, guardProvisioning)

	if boot == VMBootCreated && cfs.SuggestedSnippetDir != "" {
		ui.Infof(
			"Tip: put %s settings in %s; see 'agents-sandbox config agent'.",
			a.Profile.Name(),
			cfs.SuggestedSnippetDir,
		)
	}

	// Record image provenance and the agent version baseline on a fresh boot,
	// before either the restart path or the startup hooks.
	if boot.Booted() {
		recordImageProvenance(ctx, k, a, sb, imageDigest, ui)
	}

	// A restart applies to a daemon that is already running on stale provisioned
	// config. A VM this run booted, or one carrying a durable pending boot-setup
	// marker, owes the boot path its startup hooks, Docker, and a fresh daemon
	// start that reads the config just provisioned.
	if restart && !boot.Booted() && !pending.BootSetup {
		finishInPlaceRestart(ctx, k, a, sb, opts, seams, ui, provisioned, pending.DaemonRestartToken)
		return ResolveTarget(ctx, a, sb, opts.Worktree, guestCWD, ui)
	}

	bootScoped := boot.Booted() || pending.BootSetup
	if setupErr := runBootScopedSetup(ctx, k, sb, a, opts, seams, cfs, ui, bootScoped, pending); setupErr != nil {
		return "", setupErr
	}
	return ResolveTarget(ctx, a, sb, opts.Worktree, guestCWD, ui)
}

// provisionSandbox writes the provisioned files, optionally inside guard, and
// reports whether provisioning succeeded.
func provisionSandbox(
	ctx context.Context,
	sb msb.Sandbox,
	cfs *reprovision.ConfigFiles,
	ui termio.UI,
	guardProvisioning ProvisionGuard,
) bool {
	provisioned := true
	provisionHome := func() {
		if provErr := reprovision.Provision(ctx, sb, cfs, ui); provErr != nil {
			ui.Warnf("provision failed: %v (continuing)", provErr)
			provisioned = false
		}
	}
	if guardProvisioning == nil {
		provisionHome()
	} else {
		guardProvisioning(provisionHome)
	}
	return provisioned
}

// finishInPlaceRestart restarts the already-running agent daemon after
// provisioning, clearing the durable pending marker only after the restart
// succeeds and only when provisioning itself succeeded.
func finishInPlaceRestart(
	ctx context.Context,
	k state.Key,
	a agent.Resolved,
	sb msb.Sandbox,
	opts options.RunOptions,
	seams options.Seams,
	ui termio.UI,
	provisioned bool,
	daemonRestartToken string,
) {
	if !provisioned {
		return
	}
	if restartErr := restartDaemons(
		ctx, a, sb, opts.ServeOnly, ui, seams, opts.DaemonReadyTimeout,
	); restartErr != nil {
		return
	}
	warnPendingMarkerClear(ui, "daemon restart", clearPendingDaemonRestart(k, daemonRestartToken))
}

// runBootScopedSetup runs startup hooks (when boot-scoped), starts dockerd,
// ensures the agent daemon, and clears the pending markers only after all of
// that succeeds.
func runBootScopedSetup(
	ctx context.Context,
	k state.Key,
	sb msb.Sandbox,
	a agent.Resolved,
	opts options.RunOptions,
	seams options.Seams,
	cfs *reprovision.ConfigFiles,
	ui termio.UI,
	bootScoped bool,
	pending PendingFollowUps,
) error {
	if bootScoped {
		// Serve-only owns stdin with its stop watcher (serveOnlyContext), so a
		// hook prompt could not reach a reader; every other run may prompt when
		// the launcher has a terminal.
		interactive := hookInteractiveFor(seams) && !opts.ServeOnly
		if runStartupHooks(ctx, sb, cfs.Hooks, ui, interactive) {
			return &ExitError{Code: interruptedExitCode}
		}
	}

	if dockerErr := detached.StartDockerdIfPresent(ctx, sb, ui, opts.DockerReadyTimeout); dockerErr != nil {
		return fmt.Errorf("docker startup: %w", dockerErr)
	}

	if daemonErr := detached.EnsureDaemon(
		ctx,
		a,
		opts.ServeOnly,
		false,
		sb,
		ui,
		seams,
		opts.DaemonReadyTimeout,
	); daemonErr != nil {
		return daemonErr
	}

	if bootScoped {
		warnPendingMarkerClear(ui, "daemon restart", clearPendingDaemonRestart(k, pending.DaemonRestartToken))
		warnPendingMarkerClear(ui, "boot setup", clearPendingBootSetup(k, pending.BootSetupToken))
	}
	return nil
}

func warnPendingMarkerClear(ui termio.Logger, marker string, err error) {
	if err != nil {
		ui.Warnf("clearing pending %s marker: %v (continuing)", marker, err)
	}
}

// restartDaemons restarts the agent's daemon so an already-provisioned VM picks
// up an agent-config change or a live env update. Secret changes still take the
// recreate path.
func restartDaemons(
	ctx context.Context, a agent.Resolved, sb msb.Sandbox, serveOnly bool, ui termio.Logger, seams options.Seams,
	readyTimeout time.Duration,
) error {
	ui.Infof("%s serve restarting…", a.Profile.Name())
	// detached.EnsureDaemon no-ops for an agent without a DaemonProvider.
	if err := detached.EnsureDaemon(ctx, a, serveOnly, true, sb, ui, seams, readyTimeout); err != nil {
		ui.Warnf("daemon restart failed: %v (using existing)", err)
		return err
	}
	return nil
}

// clearPendingDaemonRestart clears the durable daemon-restart marker after a
// successful restart or fresh daemon start, but only when token still owns the
// persisted marker, preserving every other field and any newer obligation.
func clearPendingDaemonRestart(k state.Key, token string) error {
	return state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists || !cur.PendingDaemonRestart || cur.PendingDaemonRestartToken != token {
			return false, nil
		}
		cur.PendingDaemonRestart = false
		cur.PendingDaemonRestartToken = ""
		return true, nil
	})
}

// clearPendingBootSetup clears the durable boot-setup marker after boot-scoped
// setup completes, but only when token still owns the persisted marker,
// preserving every other field and any newer obligation.
func clearPendingBootSetup(k state.Key, token string) error {
	return state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists || !cur.PendingBootSetup || cur.PendingBootSetupToken != token {
			return false, nil
		}
		cur.PendingBootSetup = false
		cur.PendingBootSetupToken = ""
		return true, nil
	})
}
