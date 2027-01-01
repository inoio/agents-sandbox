package vm

import (
	"context"
	"errors"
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
	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// defaultHookInterpreter is the interpreter used for a hook that does not
// declare a shebang.
const defaultHookInterpreter = "/bin/sh"

// bootSetupLockWaitNotice is the one note a run that owes the boot setup prints
// before it waits for another run to finish its boot setup.
const bootSetupLockWaitNotice = "Waiting for another agents-sandbox run to finish the project VM's boot setup…"

// hookFDIsTerminal is the terminal probe behind the production blocking-hook
// interactivity default; a variable so a test can pin the two-fd requirement.
var hookFDIsTerminal = term.IsTerminal

// hookInteractiveDefault reports whether a blocking hook may run interactively:
// both the launcher's stdin and stdout are terminals. Requiring stdout keeps a
// redirected or piped run (agents-sandbox | tee log) on the non-interactive
// path, so a prompting hook fails visibly instead of blocking on a prompt the
// user cannot see.
func hookInteractiveDefault() bool {
	return hookFDIsTerminal(int(os.Stdin.Fd())) && hookFDIsTerminal(int(os.Stdout.Fd()))
}

// hookInteractiveFor resolves the hook interactivity the run was given: the
// injected seam when set, the production default otherwise.
func hookInteractiveFor(seam func() bool) bool {
	if seam != nil {
		return seam()
	}
	return hookInteractiveDefault()
}

// hookPhaseOf normalizes an empty hook phase to startup.
func hookPhaseOf(phase homeconfig.HookPhase) homeconfig.HookPhase {
	if phase == "" {
		return homeconfig.HookPhaseStartup
	}
	return phase
}

// hookLaunch is the launch shape of one hook: the provisioned target, the
// command and arguments the VM executes, and the user and HOME it runs with.
type hookLaunch struct {
	target  string
	command string
	args    []string
	user    string
	home    string
}

func newHookLaunch(h homeconfig.HookSpec) hookLaunch {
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
	return hookLaunch{target: h.Target, command: command, args: args, user: user, home: home}
}

// hookEnvironment returns the environment a hook runs with: its HOME.
func hookEnvironment(home string) map[string]string {
	return map[string]string{"HOME": home}
}

// SetUpUI is the role set sandbox setup needs: level logging and the raw
// streams hook output is written to verbatim.
type SetUpUI interface {
	termio.Logger
	termio.Streams
}

// runHooksInPhase runs the hooks whose normalized phase matches phase, in
// slice order. A blocking hook runs through the interactive PTY attach when the
// launcher has a terminal (interactive), so it may prompt for a password or
// MFA; otherwise it runs through a non-interactive streaming exec with stdin
// closed, so a run without a TTY still runs the hooks. A detached hook launches
// as a runtime-owned job regardless of interactivity. A hook with a shebang is
// executed directly so the VM kernel resolves the interpreter; one without
// falls back to /bin/sh. Hook scripts are marked executable during
// provisioning, so no +x bit is required on the host source. The hook's HOME is
// set so scripts can rely on it. A hook that cannot start, or that exits
// non-zero, is reported with its phase and target and the reason. Failures are
// logged, not fatal.
//
// It returns true when the user interrupted an interactive blocking hook
// (Ctrl-C): the remaining hooks are skipped, because a hook the user stopped is
// usually a prerequisite a later one depends on, and the caller aborts the run.
func runHooksInPhase(
	ctx context.Context,
	sb msb.Sandbox,
	hooks []homeconfig.HookSpec,
	phase homeconfig.HookPhase,
	ui SetUpUI,
	interactive bool,
) bool {
	phase = hookPhaseOf(phase)
	for _, h := range hooks {
		if hookPhaseOf(h.Phase) != phase {
			continue
		}
		launch := newHookLaunch(h)
		if h.Detached {
			runDetachedHook(
				ctx,
				sb,
				phase,
				launch.target,
				launch.command,
				launch.args,
				launch.user,
				launch.home,
				ui,
			)
			continue
		}
		ui.Infof("running %s hook %s (as %s, via %s)", phase, launch.target, launch.user, launch.command)
		if runBlockingHook(ctx, sb, phase, launch, interactive, ui) {
			return true
		}
	}
	return false
}

// runDetachedHook launches one detached hook as a runtime-owned job and returns
// once the launch has been acknowledged. The returned job handle is closed
// after a successful launch; the process keeps running, and the launcher never
// waits for it, restarts it, or kills it. A launch error warns and later hooks
// continue. Its stdin is closed so the job cannot block waiting for input.
func runDetachedHook(
	ctx context.Context,
	sb msb.Sandbox,
	phase homeconfig.HookPhase,
	target, command string,
	args []string,
	user, home string,
	ui termio.Logger,
) {
	ui.Infof("starting detached %s hook %s (as %s, via %s)", phase, target, user, command)
	job, err := sb.ExecDetached(ctx, command, args, msb.JobSpec{
		User:      user,
		Env:       hookEnvironment(home),
		StdinNull: true,
	})
	if err != nil {
		ui.Warnf("detached %s hook %s failed: %v", phase, target, err)
		return
	}
	if closeErr := job.Close(); closeErr != nil {
		ui.Verbosef("closing detached %s hook %s handle failed: %v", phase, target, closeErr)
	}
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

// runBlockingHook runs one blocking hook through the interactive PTY attach
// when the launcher has a terminal, or through the streaming exec seam
// otherwise. The interactive path streams the hook's output to the terminal
// itself; the streaming path is required, not the collected Exec: the collected
// response buffer is capped at ~1 MiB, so a hook that emits more would be cut
// off and misreported as failed even though it exited 0. A chunk is an
// arbitrary byte range, not a line, so the bytes go to the raw streams rather
// than through a line logger, which would add a newline per chunk and split
// lines that straddle chunks. The exit code is surfaced by the exited event; a
// hook that never starts, or a stream error, is logged as a warning, not fatal.
// It returns true only when the user interrupted the interactive hook.
func runBlockingHook(
	ctx context.Context,
	sb msb.Sandbox,
	phase homeconfig.HookPhase,
	launch hookLaunch,
	interactive bool,
	ui SetUpUI,
) bool {
	if interactive {
		return runBlockingHookInteractive(ctx, sb, phase, launch, ui)
	}
	handle, err := sb.ExecStream(
		ctx,
		launch.command,
		launch.args,
		msb.ExecRequest{User: launch.user, Env: hookEnvironment(launch.home)},
	)
	if err != nil {
		ui.Warnf("%s hook %s failed: %v", phase, launch.target, err)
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
			ui.Warnf("%s hook %s failed: %v", phase, launch.target, err)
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
				ui.Warnf("%s hook %s failed: %s", phase, launch.target, exitReason(event.ExitCode, stderr.String()))
			}
			return false
		case msb.StreamEventFailed:
			if event.Failure != "" {
				ui.Warnf("%s hook %s failed: %s", phase, launch.target, event.Failure)
			} else {
				ui.Warnf("%s hook %s failed: could not start", phase, launch.target)
			}
			return false
		}
	}
}

// runBlockingHookInteractive runs one blocking hook through the interactive
// PTY attach, so a hook that prompts for a password or MFA can read it from the
// launcher's terminal. The attach streams the hook's output itself and returns
// only an exit code, so the failure warning names the code without a stderr
// tail. It runs under SIGINT/SIGTERM cancellation like the agent attach, so
// Ctrl-C ends the hook and its terminal is restored instead of killing the
// launcher mid-attach, and it clears any guest-TUI emulator modes after an
// abnormal end (a signal death or an attach error) before the next launcher
// message. A failure is logged, not fatal; a failed attach is not retried
// through the streaming exec, because re-running a hook whose side effects may
// have started is worse than skipping it.
//
// It returns true when the user interrupted the hook (Ctrl-C or SIGTERM): the
// terminal is restored and the caller aborts the run, matching the agent attach,
// which also ends the run on a signal.
func runBlockingHookInteractive(
	ctx context.Context,
	sb msb.Sandbox,
	phase homeconfig.HookPhase,
	launch hookLaunch,
	ui SetUpUI,
) bool {
	attachCtx, stopSignals := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	code, err := sb.AttachWith(
		attachCtx,
		launch.command,
		launch.args,
		msb.AttachRequest{User: launch.user, Env: hookEnvironment(launch.home)},
	)
	interrupted := attachCtx.Err() != nil && ctx.Err() == nil
	if msb.AttachEndedAbnormally(err, code) || interrupted {
		termio.ResetTerminal(ui.StdOut())
	}
	if ctx.Err() != nil {
		return false
	}
	if interrupted {
		ui.Warnf("%s hook %s interrupted", phase, launch.target)
		return true
	}
	if err != nil {
		ui.Warnf("%s hook %s failed: %v", phase, launch.target, err)
		return false
	}
	if code != 0 {
		ui.Warnf("%s hook %s failed: exit %d", phase, launch.target, code)
	}
	return false
}

// exitReason describes a hook's non-zero exit for its failure warning: the exit
// code plus the retained stderr tail, which runBlockingHook bounds.
func exitReason(exitCode int, tail string) string {
	if tail == "" {
		return fmt.Sprintf("exit %d", exitCode)
	}
	return fmt.Sprintf("exit %d: %s", exitCode, tail)
}

// interruptedExitCode is how the launcher exits after the user interrupts an
// interactive hook. 128+2 is the shell's convention for a process ended
// by SIGINT, so an interactive abort and a plain non-interactive run that dies
// on the signal both report 130 to a wrapping script.
const interruptedExitCode = 130

// ProvisionGuard runs provision, the home provisioning, inside whatever must
// stay ordered with it; nil provisions unguarded. The guarded provision returns
// the outcome of the provisioning it ran.
type ProvisionGuard func(provision func() reprovision.ProvisionOutcome)

// LiveModifyPending is the pending live-modify record a launch owns and the
// completion callback that commits its verified fingerprint and clears the
// record after setup's follow-up succeeds. Kind LiveModifyNone means no owned
// record. Token binds the completion to the record this launch wrote so an
// earlier launch finishing late cannot clear or overwrite a newer one.
// StillOwner checks the persisted record before setup performs the live
// follow-up; a lost ownership or a failed/nil check fails closed and skips the
// forced restart, boot-scoped live follow-up, and completion.
//
//exhaustruct:ignore
type LiveModifyPending struct {
	Kind       LiveModifyKind
	Token      string
	StillOwner func() (bool, error)
	Complete   func() error
}

// SandboxSetup is the input to provisioning and preparing a running project VM
// for attach.
type SandboxSetup struct {
	Key                state.Key
	Sandbox            msb.Sandbox
	Agent              agent.Resolved
	ConfigFiles        *reprovision.ConfigFiles
	UI                 SetUpUI
	Restart            bool
	Boot               VMBoot
	Pending            LiveModifyPending
	bootSetupOwed      bool
	pendingLost        bool
	ImageDigest        string
	GuestCWD           string
	GuardProvisioning  ProvisionGuard
	ServeOnly          bool
	Worktree           options.WorktreeSpec
	DockerReadyTimeout time.Duration
	DaemonReadyTimeout time.Duration
	Seams              SetupSeams
}

// setupProjectVMLock returns the per-project lock for this setup's
// written-home-files handover: the injected seam when a test set one, else the
// shared host flock the ensure-vm stage uses. The injected seam is keyed by
// options.ProjectVMKey, so this adapter maps the state.Key the setup carries,
// like projectVMLock does for the creation path.
func setupProjectVMLock(seams SetupSeams) func(state.Key) (func(), error) {
	if seams.ProjectVMLock != nil {
		injectedLock := seams.ProjectVMLock
		return func(k state.Key) (func(), error) {
			return injectedLock(options.ProjectVMKey{Slug: k.Slug, Agent: k.Agent})
		}
	}
	return acquireProjectVMLock
}

// setupBootSetupLock returns the per-project boot-setup lock for this setup:
// the injected seam when a test set one, else the shared host flock beside the
// ensure-vm lock. It maps the state.Key to options.ProjectVMKey like
// setupProjectVMLock.
func setupBootSetupLock(
	ctx context.Context, seams SetupSeams, k state.Key, onWait func(),
) (func(), error) {
	if seams.BootSetupLock != nil {
		return seams.BootSetupLock(ctx, options.ProjectVMKey{Slug: k.Slug, Agent: k.Agent}, onWait)
	}
	return state.AcquireBootSetupLock(ctx, k, onWait)
}

// holdBootSetupLock serializes a boot-owing run on the per-key boot-setup lock
// and re-checks the guest boot-setup marker under it: when another run finished
// the boot setup while this run waited, the marker is present and the lock
// releases without holding the run boot-scoped. The returned release is always
// callable and is a no-op when the run owes no boot setup or no longer owes it.
func holdBootSetupLock(
	ctx context.Context, setup *SandboxSetup, ui termio.Logger,
) (func(), error) {
	noRelease := func() {}
	if !owesBootHooks(*setup) {
		return noRelease, nil
	}
	release, lockErr := setupBootSetupLock(ctx, setup.Seams, setup.Key, func() {
		ui.Info(bootSetupLockWaitNotice)
	})
	if lockErr != nil {
		return nil, fmt.Errorf("acquire boot setup lock: %w", lockErr)
	}
	if setup.bootSetupOwed {
		stillMissing, err := reprovision.BootSetupDone(ctx, setup.Sandbox)
		if err != nil {
			release()
			return noRelease, err
		}
		setup.bootSetupOwed = !stillMissing
	}
	if !owesBootHooks(*setup) {
		release()
		return noRelease, nil
	}
	return release, nil
}

// provisionWrittenHomeFiles performs the written-home-files handover under the
// exclusive per-project lock: a boot-scoped run's record removal, this
// provisioning's read of the record that decides the home files, and the
// provisioning's record write. Provisioning is idempotent, bounded, and
// non-disruptive, so the lock is brief; it releases before provenance
// recording, hooks, and daemon work, so no slow boot step holds it. A run that
// owes the boot hooks forgets the record first (so every home file is written)
// and fails closed when its provisioning fails (provisionSandbox). A run that
// did not boot the VM re-checks its pending record under the lock before the
// handover, carrying an entry-time loss into that check: a superseded run
// writes nothing, so its older snapshot cannot overwrite a replacing run's
// setup.
func provisionWrittenHomeFiles(
	ctx context.Context, setup *SandboxSetup, ui termio.Logger, pendingLostAtEntry bool,
) (bool, reprovision.ProvisionOutcome, error) {
	var outcome reprovision.ProvisionOutcome
	release, lockErr := setupProjectVMLock(setup.Seams)(setup.Key)
	if lockErr != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="provisioning never ran, so the outcome is the zero value"
		return false, outcome, fmt.Errorf("acquire project flock: %w", lockErr)
	}
	defer release()
	if !setup.Boot.Booted() && (pendingLostAtEntry || !pendingLiveModifyOwned(ui, setup.Pending)) {
		// gomutants:disable-next-line RETURN_ZERO reason="provisioning never ran, so the outcome is the zero value"
		return false, outcome, nil
	}
	bootScoped := owesBootHooks(*setup)
	if bootScoped {
		if err := reprovision.ForgetWrittenHomeFiles(ctx, setup.Sandbox); err != nil {
			// gomutants:disable-next-line RETURN_ZERO reason="provisioning never ran, so the outcome is the zero value"
			return false, outcome, err
		}
	}
	return provisionSandbox(ctx, setup.Sandbox, setup.ConfigFiles, ui, setup.GuardProvisioning, bootScoped)
}

// SetUpSandbox provisions a running project VM and returns the attach target
// and the provisioning outcome. It writes the agent config files, records image
// provenance on a fresh boot, and then either restarts the agent daemon
// (restart, for a config change a VM that was already running must pick up) or
// runs the boot pipeline: startup hooks, dockerd, docker hooks, the agent
// daemon, and ready hooks. A missing boot-setup marker on the VM's /tmp means
// the boot setup is owed: the run takes the boot-setup lock, re-checks the
// marker under it, and only when it is still missing provisions boot-scoped,
// runs the boot pipeline, and writes the marker after the ready hooks. A
// marker-present connect is ordinary and takes no lock. Hooks also run for a
// connected VM carrying a pending live mount record, never on the config-restart
// path. It consumes the run's already-resolved agent capabilities rather than
// re-looking-up the agent. The target is resolved from the setup's GuestCWD and
// Worktree.
func SetUpSandbox(
	ctx context.Context, setup SandboxSetup,
) (string, reprovision.ProvisionOutcome, error) {
	ui := setup.UI
	ui.Verbosef("expected config files: %v", setup.ConfigFiles.Keys)

	bootSetupDone, markerErr := reprovision.BootSetupDone(ctx, setup.Sandbox)
	if markerErr != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="marker read failed before provisioning or setup ran"
		return "", reprovision.ProvisionOutcome{}, markerErr
	}
	setup.bootSetupOwed = !bootSetupDone

	// A run that owes the boot hooks writes their scripts again, whatever an
	// interrupted setup or the agent left on the VM's /tmp. A connected run
	// that lost its pending record at this entry check carries that loss into
	// the locked provisioning check.
	pendingLostAtEntry := dropSupersededPending(ui, &setup)

	releaseBootSetup, lockErr := holdBootSetupLock(ctx, &setup, ui)
	if lockErr != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="provisioning and setup never ran, so the outcome is the zero value"
		return "", reprovision.ProvisionOutcome{}, lockErr
	}
	defer releaseBootSetup()

	// Provisioning (writing files) is idempotent and non-disruptive, so it is
	// always performed; without config to write it does nothing. Whether the
	// daemon is restarted to pick the config up is decided separately (the
	// restart flag): on a "keep" decision the files are still updated on disk so
	// the next daemon start sees them, without disturbing the running instance.
	provisioned, outcome, err := provisionWrittenHomeFiles(ctx, &setup, ui, pendingLostAtEntry)

	// Record image provenance and the agent version baseline on a fresh boot,
	// before either the restart path or the startup hooks. A booted VM records
	// it even when boot-scoped provisioning fails and aborts setup: the next
	// connect finishes the boot setup but never records provenance itself.
	if setup.Boot.Booted() {
		recordImageProvenance(ctx, setup.Key, setup.Agent, setup.Sandbox, setup.ImageDigest, ui)
	}

	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="every provisionWrittenHomeFiles error leaves the outcome zero"
		return "", outcome, err
	}

	if setup.Boot == VMBootCreated && setup.ConfigFiles.SuggestedSnippetDir != "" {
		ui.Infof(
			"Tip: put %s settings in %s; see 'agents-sandbox config agent'.",
			setup.Agent.Profile.Name(),
			setup.ConfigFiles.SuggestedSnippetDir,
		)
	}

	// A later launch may have taken the pending record while this one provisioned.
	dropSupersededPending(ui, &setup)
	if !provisioned && owesBootHooks(setup) {
		// Provisioning was skipped because a later run superseded this one or
		// its ownership could not be confirmed, so it runs connected-only setup
		// and never discharges the boot-setup obligation: the marker stays
		// missing for the next run to rerun the boot setup.
		setup.bootSetupOwed = false
		setup.Restart = false
		setup.Pending = LiveModifyPending{}
	}

	// A restart applies to a daemon that is already running on stale provisioned
	// config. A VM this run booted, or one carrying a pending mount record or a
	// boot-setup obligation, owes the boot path its startup hooks, Docker, and a
	// fresh daemon start that reads the config just provisioned.
	if setup.Restart && !owesBootHooks(setup) {
		finishInPlaceRestart(ctx, setup, provisioned)
		target, resolveErr := ResolveTarget(
			ctx, setup.Agent, setup.Sandbox, setup.Worktree, setup.GuestCWD, ui,
		)
		return target, outcome, resolveErr
	}

	target, pipelineErr := runBootPipeline(ctx, setup, provisioned)
	return target, outcome, pipelineErr
}

// dropSupersededPending clears a pending live record this launch no longer
// owns and reports whether it dropped one. The record belongs to it only while
// the persisted one still carries its kind and token: a later launch may have
// replaced or completed it, so a stale launch must not force-restart the daemon
// or run the pending-record follow-up for configuration it no longer owns. A
// launch that booted the VM still keeps its boot pipeline and the boot setup it
// owes. The drop marks the loss on the setup, which the ready phase uses to
// leave the missing marker missing.
func dropSupersededPending(ui termio.Logger, setup *SandboxSetup) bool {
	if setup.Pending.Kind == LiveModifyNone || pendingLiveModifyStillOwned(ui, setup.Pending) {
		return false
	}
	setup.Restart = false
	setup.pendingLost = true
	setup.Pending = LiveModifyPending{}
	return true
}

// owesBootHooks reports whether this run executes the boot-scoped setup. A
// pending mount record still owes it even with the marker present: a completion
// failure leaves the record set and the next run must discharge it.
func owesBootHooks(setup SandboxSetup) bool {
	return setup.bootSetupOwed || setup.Pending.Kind == LiveModifyMounts
}

// refusesProvisioning reports whether provisioning stopped before writing
// because no write could be trusted: the guest helper predates the path
// resolution, the resolution failed, or a write resolves into a bind mount. The
// error carries its own guidance.
func refusesProvisioning(err error) bool {
	return errors.Is(err, reprovision.ErrHelperOutdated) ||
		errors.Is(err, reprovision.ErrMountConflict) ||
		errors.Is(err, reprovision.ErrPathResolution)
}

// provisionSandbox writes the provisioned files, optionally inside guard, and
// reports whether provisioning succeeded. Some failures would leave the VM
// acting on unjudged or incomplete configuration and are fatal with their
// verbatim text: a missing guest helper (recreation guidance), a helper that
// predates the provisioning path resolution (ErrHelperOutdated), a failed
// resolution (ErrPathResolution) and a write that resolves into a bind mount
// (ErrMountConflict). A boot-scoped run (one that owes the boot hooks) fails on
// any other error too: its hooks would run against home files provisioning
// never wrote, and the record Provision skips on failure lets a following
// client's provisioning rewrite every home file, the hook scripts included, so
// those hooks would execute that client's scripts. The failure leaves the VM
// running and the boot-setup marker missing, so the next run reruns boot setup.
// A non-boot-scoped run keeps the non-disruptive warning.
func provisionSandbox(
	ctx context.Context,
	sb msb.Sandbox,
	cfs *reprovision.ConfigFiles,
	ui termio.Logger,
	guardProvisioning ProvisionGuard,
	bootScoped bool,
) (bool, reprovision.ProvisionOutcome, error) {
	provisioned := true
	var outcome reprovision.ProvisionOutcome
	var fatalErr error
	provisionHome := func() reprovision.ProvisionOutcome {
		provOutcome, provErr := reprovision.Provision(ctx, sb, cfs, ui)
		outcome = provOutcome
		if provErr != nil {
			if errors.Is(provErr, guesthelper.ErrHelperMissing) {
				fatalErr = fmt.Errorf(
					"project VM lacks the guest helper; recreate the VM to adopt the current runner image: %w",
					provErr,
				)
				// gomutants:disable-next-line RETURN_ZERO reason="the helper preflight fails before provisioning writes anything; only the refusal flag the guard's keep reads differs from zero"
				return provOutcome
			}
			if refusesProvisioning(provErr) {
				fatalErr = provErr
				// gomutants:disable-next-line RETURN_ZERO reason="these failures abort before provisioning writes anything; only the refusal flag the guard's keep reads differs from zero"
				return provOutcome
			}
			if bootScoped {
				fatalErr = fmt.Errorf(
					"provision failed: %w; the boot hooks did not run; the next run retries the boot setup (or run `agents-sandbox stop` and start again to run them)",
					provErr,
				)
				// gomutants:disable-next-line RETURN_ZERO reason="a boot-scoped run has forgotten its written-home-files record; only the refusal flag the guard's keep reads differs from zero"
				return provOutcome
			}
			ui.Warnf("provision failed: %v (continuing)", provErr)
			provisioned = false
		}
		return provOutcome
	}
	if guardProvisioning == nil {
		provisionHome()
	} else {
		guardProvisioning(provisionHome)
	}
	return provisioned, outcome, fatalErr
}

// pendingLiveModifyOwned reports whether a present pending record is still
// owned by this launch; no pending record has no ownership requirement.
func pendingLiveModifyOwned(ui termio.Logger, pending LiveModifyPending) bool {
	if pending.Kind == LiveModifyNone {
		return true
	}
	return pendingLiveModifyStillOwned(ui, pending)
}

// pendingLiveModifyStillOwned checks whether this launch still owns the
// persisted pending record before a live follow-up. Missing ownership check
// configuration, a checker error, or a lost record all fail closed.
func pendingLiveModifyStillOwned(ui termio.Logger, pending LiveModifyPending) bool {
	if pending.StillOwner == nil {
		ui.Warnf("live %s update: no ownership check configured; skipping the follow-up", pending.Kind.label())
		return false
	}
	owned, err := pending.StillOwner()
	if err != nil {
		ui.Warnf("live %s update ownership check failed: %v; skipping the follow-up", pending.Kind.label(), err)
		return false
	}
	if !owned {
		ui.Warnf("live %s update is no longer owned by this launch; skipping the follow-up", pending.Kind.label())
		return false
	}
	return true
}

// finishInPlaceRestart restarts the already-running agent daemon after
// provisioning, committing the pending live-modify record's verified
// fingerprint and clearing it only after the restart succeeds and provisioning
// itself succeeded.
func finishInPlaceRestart(ctx context.Context, setup SandboxSetup, provisioned bool) {
	if !provisioned || !pendingLiveModifyOwned(setup.UI, setup.Pending) {
		return
	}
	if restartErr := restartDaemons(
		ctx,
		setup.Agent,
		setup.Sandbox,
		setup.ServeOnly,
		setup.UI,
		setup.Seams.DaemonHealth,
		setup.DaemonReadyTimeout,
	); restartErr != nil {
		return
	}
	completeLiveModifyPending(setup.UI, setup.Pending)
}

// runBootPipeline interleaves the boot-only hook phases with Docker and agent
// daemon startup, then resolves the attach target. A connected VM carrying a
// pending mount record or a missing boot-setup marker takes the same
// boot-scoped path, and the pending records commit only after the whole setup
// succeeds: a boot-scoped provisioning failure aborts setup before this
// pipeline runs.
func runBootPipeline(ctx context.Context, setup SandboxSetup, provisioned bool) (string, error) {
	ui := setup.UI
	bootScoped := owesBootHooks(setup)
	// A launch that booted the VM owns its boot phases even if a later launch
	// takes over its pending record.
	bootOwed := setup.Boot.Booted()
	interactive := false
	if bootScoped {
		// Serve-only owns stdin with its stop watcher (serveOnlyContext), so a
		// hook prompt could not reach a reader; every other run may prompt when
		// the launcher has a terminal.
		interactive = hookInteractiveFor(setup.Seams.HookInteractive) && !setup.ServeOnly
		if runHooksInPhase(
			ctx, setup.Sandbox, setup.ConfigFiles.Hooks, homeconfig.HookPhaseStartup, ui, interactive,
		) {
			return "", &ExitError{Code: interruptedExitCode}
		}
	}

	pendingOwned, restart := pendingLiveModifyOwnedForPipeline(ui, setup.Pending, true, setup.Restart)

	dockerPresent, dockerErr := detached.StartDockerdIfPresent(
		ctx, setup.Sandbox, ui, setup.DockerReadyTimeout,
	)
	if dockerErr != nil {
		return "", fmt.Errorf("docker startup: %w", dockerErr)
	}

	if bootScoped && (pendingOwned || bootOwed) {
		if !dockerPresent {
			warnDockerHooksWithoutEngine(setup.ConfigFiles.Hooks, ui)
		}
		if runHooksInPhase(
			ctx, setup.Sandbox, setup.ConfigFiles.Hooks, homeconfig.HookPhaseDocker, ui, interactive,
		) {
			return "", &ExitError{Code: interruptedExitCode}
		}
	}
	// Hooks and Docker startup can outlast the earlier check; recheck ownership
	// before a forced restart or ready phase acts on the pending record.
	pendingOwned, restart = pendingLiveModifyOwnedForPipeline(ui, setup.Pending, pendingOwned, restart)
	forceRestart := restart && !setup.Boot.Booted()
	if forceRestart {
		ui.Infof("%s serve restarting…", setup.Agent.Profile.Name())
	}
	if daemonErr := detached.EnsureDaemon(
		ctx,
		setup.Agent,
		setup.ServeOnly,
		forceRestart,
		setup.Sandbox,
		ui,
		setup.Seams.DaemonHealth,
		setup.DaemonReadyTimeout,
	); daemonErr != nil {
		return "", daemonErr
	}

	if bootScoped {
		if err := runReadyPhaseWhenOwned(
			ctx, setup.Sandbox, setup.ConfigFiles, ui, interactive, provisioned,
			setup.Pending, setup.pendingLost, pendingOwned, bootOwed,
		); err != nil {
			return "", err
		}
	}

	return ResolveTarget(ctx, setup.Agent, setup.Sandbox, setup.Worktree, setup.GuestCWD, ui)
}

// pendingLiveModifyOwnedForPipeline rechecks a pending live-modify record's
// ownership and clears the restart request when ownership is lost. With no
// pending record it leaves both inputs unchanged.
func pendingLiveModifyOwnedForPipeline(
	ui termio.Logger,
	pending LiveModifyPending,
	owned bool,
	restart bool,
) (bool, bool) {
	if !owned || pending.Kind == LiveModifyNone {
		return owned, restart
	}
	if !pendingLiveModifyOwned(ui, pending) {
		return false, false
	}
	return true, restart
}

// runReadyPhaseWhenOwned runs the ready hooks, commits the pending record, and
// writes the boot-setup marker only while this launch still owns the record,
// provisioned, and the run was not canceled during the hooks. A ready hook can
// take a while, so ownership is rechecked immediately before the completion and
// the marker write, and pendingLost covers the launch's record being dropped at
// entry or after provisioning: a run that lost its pending record must not
// claim the boot setup or discharge the record, because the launch that
// replaced it owns the follow-up, kept the marker missing at its entry, and
// reruns the boot setup from there.
func runReadyPhaseWhenOwned(
	ctx context.Context,
	sb msb.Sandbox,
	cfs *reprovision.ConfigFiles,
	ui SetUpUI,
	interactive bool,
	provisioned bool,
	pending LiveModifyPending,
	pendingLost bool,
	pendingOwned bool,
	bootOwed bool,
) error {
	if !pendingOwned && !bootOwed {
		return nil
	}
	if pendingOwned && !pendingLiveModifyOwned(ui, pending) {
		pendingOwned = false
		if !bootOwed {
			return nil
		}
	}
	if runHooksInPhase(ctx, sb, cfs.Hooks, homeconfig.HookPhaseReady, ui, interactive) {
		return &ExitError{Code: interruptedExitCode}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if pendingLost || !pendingLiveModifyOwned(ui, pending) {
		return nil
	}
	if provisioned && pendingOwned {
		completeLiveModifyPending(ui, pending)
	}
	if provisioned {
		if err := reprovision.MarkBootSetupDone(ctx, sb); err != nil {
			ui.Warnf("persisting boot setup state: %v (continuing)", err)
		}
	}
	return nil
}

// completeLiveModifyPending runs the pending record's completion callback,
// warning and continuing when the state transaction fails so the record stays
// for the next launch.
func completeLiveModifyPending(ui termio.Logger, pending LiveModifyPending) {
	if pending.Complete == nil {
		return
	}
	if err := pending.Complete(); err != nil {
		ui.Warnf("persisting live %s state: %v (continuing)", pending.Kind.label(), err)
	}
}

// warnDockerHooksWithoutEngine warns for each docker-phase hook that the runner
// image has no Docker engine; the phase still runs those hooks.
func warnDockerHooksWithoutEngine(hooks []homeconfig.HookSpec, ui termio.Logger) {
	for _, h := range hooks {
		if hookPhaseOf(h.Phase) != homeconfig.HookPhaseDocker {
			continue
		}
		ui.Warnf("docker hook %s: the runner image has no Docker engine; running it anyway", h.Target)
	}
}

// restartDaemons restarts the agent's daemon so an already-provisioned VM picks
// up an agent-config change or a live env update. Secret changes still take the
// recreate path.
func restartDaemons(
	ctx context.Context,
	a agent.Resolved,
	sb msb.Sandbox,
	serveOnly bool,
	ui termio.Logger,
	health func(context.Context, msb.Sandbox, guest.HTTPRequest) (string, int, error),
	readyTimeout time.Duration,
) error {
	ui.Infof("%s serve restarting…", a.Profile.Name())
	// detached.EnsureDaemon no-ops for an agent without a DaemonProvider.
	if err := detached.EnsureDaemon(ctx, a, serveOnly, true, sb, ui, health, readyTimeout); err != nil {
		ui.Warnf("daemon restart failed: %v (using existing)", err)
		return err
	}
	return nil
}
