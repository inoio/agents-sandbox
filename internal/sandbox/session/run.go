package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/learnpatterns"
	"github.com/inoio/agents-sandbox/internal/notify"
	"github.com/inoio/agents-sandbox/internal/sandbox/autogrow"
	"github.com/inoio/agents-sandbox/internal/sandbox/channel"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/learn"
	"github.com/inoio/agents-sandbox/internal/sandbox/lifecycle"
	"github.com/inoio/agents-sandbox/internal/sandbox/loginshell"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/ports"
	"github.com/inoio/agents-sandbox/internal/sandbox/prepare"
	"github.com/inoio/agents-sandbox/internal/sandbox/pressure"
	"github.com/inoio/agents-sandbox/internal/sandbox/resourceproposal"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	sandbox "github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// UI is the role set the session runners need: level logging, interactive
// prompts, progress spinners, and the raw streams the attach reset writes to.
type UI interface {
	termio.Logger
	termio.Prompter
	termio.SpinnerFactory
	termio.Streams
}

// promptUI is the role set a session step needs when it logs and prompts.
type promptUI interface {
	termio.Logger
	termio.Prompter
}

// attachUI adds the raw streams the attach terminal reset needs.
type attachUI interface {
	promptUI
	termio.Streams
}

// preparedSandbox is the subset of a prepared session that Run and Shell use.
// It is satisfied by *prepare.Session and by the fake used in tests.
type preparedSandbox interface {
	Cleanup()
	Sandbox() msb.Sandbox
	Target() string
	ServeHostPort() int
	ServePortDeferred() bool
	GuestCWD() string
	Key() state.Key
	HomeVolume() string
	ImageDigest() string
	AppliedLimits() prepare.AppliedLimits
	Resizer() msb.SandboxResizer
	BootMaxMemoryMiB() uint32
	OfferBootMaxMemoryMiB() uint32
	LauncherHomeFiles() (map[string][]byte, bool)
	ProvisioningGeneration() uint64
	ReleaseStartupKeepAlive() error
}

// releaseStartupKeeper hands the VM from prepare's startup keeper to the
// session's own hold (attach, directory-load wait, or serve-only keeper),
// reporting a keeper whose stop observed a touch failure at Verbose.
func releaseStartupKeeper(ses preparedSandbox, ui termio.Logger) {
	if err := ses.ReleaseStartupKeepAlive(); err != nil {
		ui.Verbosef("vm keepalive touch failed: %v", err)
	}
}

// resourceSupervision carries the live-resize driver and the VM's creation-time
// memory ceiling the attach's auto-grow supervisor uses, plus the ceiling a
// repair offer may suggest. The offer ceiling can be higher than the live VM's
// maximum on a kept VM: after a host RAM increase it may suggest a raise that
// the next launch's recreate would honour.
type resourceSupervision struct {
	Resizer         msb.SandboxResizer
	BootMaxMiB      uint32
	OfferBootMaxMiB uint32
}

// offerBootMaxMiB is the boot maximum the post-attach repair offer caps a
// suggested raise at. Both ceilings come from the prepared session, and its
// offer maximum is never below its boot maximum.
func (s resourceSupervision) offerBootMaxMiB() uint32 {
	return s.OfferBootMaxMiB
}

// supervisionFor reads the live-resize driver and the two memory ceilings off
// the prepared session.
func supervisionFor(ses preparedSandbox) resourceSupervision {
	return resourceSupervision{
		Resizer:         ses.Resizer(),
		BootMaxMiB:      ses.BootMaxMemoryMiB(),
		OfferBootMaxMiB: ses.OfferBootMaxMemoryMiB(),
	}
}

// prepareSandbox is a test seam swapped in tests to avoid real VM setup.
var prepareSandbox = func(ctx context.Context, opts options.RunOptions, skipVM bool, ui prepare.UI) (preparedSandbox, error) {
	return prepare.PrepareSandbox(ctx, opts, skipVM, ui)
}

// applyAppliedLimits replaces the run's configured resource limits with the ones
// prepare applied, including raises accepted while planning. The post-attach
// offers must build on the applied values: the CLI-resolved ones a same-run raise
// superseded would let an offer persist a value below the live limit
// (specs/resources/resource-limit-proposal.md).
func applyAppliedLimits(ses preparedSandbox, opts options.RunOptions) options.RunOptions {
	applied := ses.AppliedLimits()
	opts.Memory = applied.Memory
	opts.DiskSize = applied.DiskSize
	opts.WorkspaceQuota = applied.WorkspaceQuota
	opts.TmpSize = applied.TmpSize
	opts.MemoryAutogrowEnabled = applied.AutogrowEnabled
	opts.MemoryAutogrowMax = applied.AutogrowMax
	return opts
}

// learnSession is the subset of *learn.Run the session drives. It is an
// interface so a test can assert the learn wiring order without a real
// observation channel or home volume.
type learnSession interface {
	Overlay() network.Policy
	Passive() bool
	SetCredentials([]msb.SecretEntry)
	Stop() channel.Observation
	Close()
	ContinuedFrom() (time.Time, bool)
	ReplacedSavedSession() (time.Time, bool)
	CaptureBaseline(ctx context.Context, k state.Key, agentName string) (string, error)
	RecordManagedBaseline(
		k state.Key, launcherFiles map[string][]byte, provisioned bool, generation uint64,
		policy transfer.WriteBackPolicy, userPatterns []keypattern.Pattern,
	) error
	Finish(ctx context.Context, in learn.FinishInput) error
	PreserveForReplay(ui termio.Logger) error
}

// learnBegin and learnPassive are the session's learn seams; production uses
// learn.Begin and learn.Passive.
var (
	learnBegin = func(base network.Policy) (learnSession, error) {
		return learn.Begin(base)
	}
	learnPassive = func(base network.Policy) learnSession { return learn.Passive(base) }
)

// previewSandbox is a test seam swapped in tests to avoid real host inspection.
var previewSandbox = prepare.PreviewSandbox

// renderPreview reports what a real run would do, without doing it.
func renderPreview(ui termio.Logger, p prepare.Preview, shell bool) {
	switch {
	case p.ResolveVersionAtBuild:
		ui.Infof("dry-run: agent version resolved at build time")
	case p.UpgradeCheckSkipped:
		ui.Infof("dry-run: agent version %s (upgrade check not run)", p.AgentVersion)
	default:
		ui.Infof("dry-run: agent version %s", p.AgentVersion)
	}
	switch {
	case p.BuildImage:
		ui.Infof("dry-run: would build runner image %s (%s)", p.ImageTag, strings.Join(p.BuildReasons, "; "))
	case len(p.BuildReasons) > 0:
		ui.Infof("dry-run: would reuse runner image %s despite changes (--no-rebuild): %s",
			p.ImageTag, strings.Join(p.BuildReasons, "; "))
	default:
		ui.Infof("dry-run: would reuse runner image %s", p.ImageTag)
	}
	if p.CreateHome {
		ui.Infof("dry-run: would create home volume")
	} else {
		ui.Infof("dry-run: would reuse home volume %s", p.HomeVolume)
	}
	if shell {
		ui.Infof("dry-run: would start interactive shell session")
	} else {
		ui.Infof("dry-run: would start agent session")
	}
}

// previewAndRender resolves the read-only preview and reports it, returning nil
// so a dry run ends here: nothing is built, created, written, started, or
// attached.
func previewAndRender(ctx context.Context, opts options.RunOptions, ui termio.Logger, shell bool) error {
	p, err := previewSandbox(ctx, opts, ui)
	if err != nil {
		return err
	}
	renderPreview(ui, p, shell)
	return nil
}

// notifyWatch is a test seam; production uses notify.Watch.
var notifyWatch = notify.Watch

// startNotifyWatcher launches the notify watcher in a goroutine and returns a
// stop function. It is a no-op when notifications are inactive, the sandbox is
// nil (dry-run), or the agent provides no EventStreamSpec. The watcher runs
// until the session ctx is done or stop is called, whichever comes first. The
// stop function cancels the watcher, waits for it to finish, and returns the
// watcher's error (the drop summary) for the caller to log.
func startNotifyWatcher(
	ctx context.Context,
	sb msb.Sandbox,
	cfg notify.Config,
	ui termio.Logger,
	spec *agent.EventStreamSpec,
	projectSlug string,
) func() error {
	if sb == nil || !cfg.Active() || spec == nil {
		ui.Verbosef(
			"not starting notify watcher, sandbox nil %v, active %v, spec set %v",
			sb == nil,
			cfg.Active(),
			spec != nil,
		)
		return func() error { return nil }
	}
	backend := notify.NewBackend(cfg, ui)
	if projectSlug != "" {
		backend = notify.NewDedup(projectSlug, notify.StateClaimer{}, cfg, backend)
	}
	watchCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	var watchErr error
	go func() {
		defer close(done)
		ui.Verbosef("starting notify watcher, project %s, active %v, spec %+v", projectSlug, cfg.Active(), spec)
		watchErr = notifyWatch(watchCtx, notify.SandboxStreamOpener{Sandbox: sb}, *spec, backend)
	}()
	return func() error {
		cancel()
		<-done
		return watchErr
	}
}

func buildAttachCommand(a agent.Resolved, target string, args []string) string {
	if a.Attach == nil {
		return ""
	}
	return a.Attach.AttachCommand(target, args)
}

// logNotifyWatcherError stops the notify watcher and logs its drop-summary
// error, if any. It is deferred from Run so it runs only after the attach TUI
// has closed and can no longer be corrupted by the message.
func logNotifyWatcherError(stop func() error, ui termio.Logger) {
	if err := stop(); err != nil {
		ui.Verbosef("notify watcher: %v", err)
	}
}

// serveOnlyMessage builds the message printed when serving the agent daemon for
// external clients such as desktop apps. The basic-auth guidance is
// agent-specific: opencode's is opt-in, opencode2's is mandatory with a baked
// credential, so a client can only connect with the right hint.
//
// When a kept running VM has no reachable serve binding — the changed binding
// was deferred to the next recreate, or its bindings could not be read — no
// client can reach the agent yet, so the message states that the serve binding
// is unavailable instead of handing out a URL the VM does not carry.
//
// The stop hint matches how the serve-only context can actually be cancelled:
// Ctrl-D (EOF) only when an interactive stdin is watched, otherwise Ctrl-C.
func serveOnlyMessage(a agent.Resolved, port string, deferred bool, stdinWatched bool) string {
	if deferred {
		return "The agent server is not reachable from the host: the running VM has no serve binding to keep.\n\n" +
			"Stop the attached clients and re-run to recreate the VM, then connect a client again."
	}
	authHint := ""
	if a.Daemon != nil {
		if hint := a.Daemon.DaemonAuthHint(); hint != "" {
			authHint = hint + "\n"
		}
	}
	stopHint := "Press Ctrl-D to stop serving."
	if !stdinWatched {
		stopHint = "Press Ctrl-C to stop serving (stdin is not a terminal)."
	}
	return fmt.Sprintf("Connect a client to: http://%s:%s\n\n%s%s",
		ports.ServeOnlyBindAddr, port, authHint, stopHint)
}

// runServeOnly prints the connect message and keeps the VM alive, blocking
// until ctx is done (CTRL-D or SIGINT), without attaching an in-VM TUI. It
// holds the VM via the activity keeper so the msb idle timeout does not stop it
// while serving. The memory supervisor and pressure watcher sample for the whole
// serve, and the end-of-serve scan offers a raise for a logged OOM and
// permanence for a confirmed growth.
func runServeOnly(
	ctx context.Context,
	a agent.Resolved,
	k state.Key,
	sb msb.Sandbox,
	opts options.RunOptions,
	supervision resourceSupervision,
	ui promptUI,
	hostPort int,
	idleTimeout time.Duration,
	stdinWatched bool,
) error {
	ui.Infof("%s", serveOnlyMessage(a, strconv.Itoa(hostPort), false, stdinWatched))
	keeperCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	keeperDone := keepVMAlive(keeperCtx, sb, idleTimeout)
	defer func() {
		if err := keeperDone(); err != nil {
			ui.Verbosef("vm keepalive touch failed: %v", err)
		}
	}()

	// A serve holds the VM with no attach, so the supervisor and the pressure
	// watcher sample for the whole serve exactly as the attach path does.
	supervisor := autogrow.Start(ctx, supervision.Resizer, supervisorConfig(opts, supervision.BootMaxMiB, sb))
	stopPressure := startPressureWatcher(ctx, sb, pressure.DefaultThreshold(), supervisor.Observe)
	<-ctx.Done()

	// Stop sampling and read the summary while the VM is still alive and before
	// the lease is released and the VM reaped.
	_, outcome := stopSupervision(stopPressure, supervisor, ui)
	// Hand the terminal back after supervision (which reads no stdin) and before
	// the end-of-serve scan offers a raise: the CLI's stdin watcher and signal
	// handler must not compete with a prompt.
	releaseServeOnlyTerminal(ctx)
	// The serve ends by cancelling ctx, so the scan must not inherit that
	// cancellation: it still reads the running VM's log and metrics. Its own
	// timeout keeps a wedged read escapable without a second interrupt.
	scanCtx, cancelScan := context.WithTimeout(context.WithoutCancel(ctx), postSessionScanTimeout)
	defer cancelScan()
	// The serve observed no headroom trip to attribute, so the zero summary and
	// the OOM-only mode make the scan offer only from a logged OOM.
	var scanSummary pressureSummary
	_, repairPersisted, ceilingAnswered := offerMemoryRaiseAfterAttach(
		scanCtx, k, sb, scanSummary, supervision.offerBootMaxMiB(), supervision.BootMaxMiB, true, opts, ui,
	)
	if outcome.GrownToMiB > 0 && !repairPersisted && !ceilingAnswered {
		// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="at GrownToMiB == 0 OfferPermanentRaise(0) returns without writing or confirming, the same as skipping it, so > and >= agree"
		resourceproposal.OfferPermanentRaise(k, outcome.GrownToMiB, opts, configpaths.Get(), ui)
	}
	return ctx.Err()
}

// Run creates (or reuses) the project VM, provisions config, starts the agent
// serve daemon, and attaches a TUI client.
//
// Note: Run is called from cli.go after all flags are resolved.
func Run(ctx context.Context, opts options.RunOptions, mode options.Mode, ui UI) error {
	if mode.Previews() {
		return previewAndRender(ctx, opts, ui, false)
	}

	// The never-widen diff compares against the pre-overlay policy, so capture it
	// before learn.Begin injects the proxy address and upstream CA.
	base := opts.Network
	var learnRun learnSession
	if opts.Learn {
		learnRun = beginLearn(base, ui)
		defer learnRun.Close()
		opts.Network = learnRun.Overlay()
		opts.SecretsLoaded = learnRun.SetCredentials
	}

	ses, err := prepareSandbox(ctx, opts, mode.SkipsVM(), ui)
	if err != nil {
		return err
	}
	defer ses.Cleanup()
	startDeferredMaintenance(ctx, opts)
	sb := ses.Sandbox()

	// A skip-VM prepare leaves sb nil (PrepareSandbox's skipVM contract), so
	// this mode check alone decides the dry-run-vm path. Keeping only
	// mode.SkipsVM() avoids a redundant sb == nil operand whose mutations cannot
	// change behaviour.
	if mode.SkipsVM() {
		ui.Infof("dry-run: Would start agent session in VM")
		if opts.MaxLifetime > 0 {
			ui.Infof("dry-run: max lifetime %s", opts.MaxLifetime)
		}
		return nil
	}

	opts.Trace.Record(lifecycle.Attach)
	k := ses.Key()
	opts = applyAppliedLimits(ses, opts)

	learnHome, err := captureRunBaseline(ctx, learnRun, ses, opts, ui)
	if errors.Is(err, learn.ErrPendingReview) {
		ui.Warnf("learn mode: %v", err)
		// Keep the observation transport up through attach; the prepared VM
		// already uses it. There is no baseline or after-run for this session.
		learnRun, err = nil, nil
	}
	if err != nil {
		return err
	}

	a := opts.ResolvedAgent
	stopNotify := startNotifyWatcher(ctx, sb, opts.Notify, ui, eventStreamSpec(a), k.Slug)
	defer logNotifyWatcherError(stopNotify, ui)
	stopHostOpener := startHostOpener(ctx, ses, opts.OpenLinks, ui)
	defer stopHostOpener()

	if opts.ServeOnly {
		supervision := supervisionFor(ses)
		releaseStartupKeeper(ses, ui)
		return runServeOnlySession(
			ctx,
			a,
			k,
			sb,
			ui,
			ses.ServeHostPort(),
			effectiveIdleTimeout(opts.IdleTimeout),
			ses.ServePortDeferred(),
			opts.ServeOnlyStdinWatched,
			opts,
			supervision,
		)
	}

	awaitDirectoryLoaded(ctx, a, sb, ses.Target(), effectiveIdleTimeout(opts.IdleTimeout), ui)
	releaseStartupKeeper(ses, ui)

	setup := buildAttachCommand(a, ses.Target(), opts.Args)
	ui.Verbosef("%s", setup)
	// Run through the resolved guest login shell so /etc/profile and
	// ~/.profile are sourced, putting tools installed under /usr/local/go/bin
	// and ~/go/bin on PATH for the agent and its child shells. The image's
	// composed PATH is restored by the /etc/profile.d/agents-sandbox-path.sh
	// merge.
	guard := guardLearnTeardown(ctx, learnRun, ui)
	defer guard.close()
	supervision := supervisionFor(ses)
	attachErr := runGuardedAttach(
		ctx, guard, k, sb, ses.GuestCWD(), ses.ImageDigest(), ui, supervision, opts, "-l", "-c", setup,
	)

	if learnRun != nil {
		finishLearnAfterRun(ctx, learnRun, learn.FinishInput{
			Key:       k,
			Slug:      opts.ConfigSlug,
			Agent:     k.Agent,
			Paths:     configpaths.Get(),
			Home:      learnHome,
			Base:      base,
			UI:        ui,
			Mode:      mode,
			SetByFlag: opts.SetByFlag,

			BeforePrompt:   guard.release,
			StrictTransfer: opts.StrictConfigTransferEnabled,
		})
	}
	printHostResumeCommand(a, opts.RelaunchFlags, ui)
	return attachErr
}

// eventStreamSpec returns the agent's session event stream for the notify
// watcher, or nil when the agent has none.
func eventStreamSpec(a agent.Resolved) *agent.EventStreamSpec {
	if a.EventStream == nil {
		return nil
	}
	eventStream := a.EventStream.EventStream()
	return &eventStream
}

// printHostResumeCommand tells the user how to continue the agent's latest
// session from the host after an attach, however it ended: the agent's own
// resume line names the in-VM command, and a session cut short by a stopped VM
// is the one most worth resuming. The command repeats the run's launcher flags,
// so it starts the same VM. An agent without a resume command prints nothing.
func printHostResumeCommand(a agent.Resolved, relaunchFlags []string, ui termio.Logger) {
	if a.Resume == nil {
		return
	}
	command := []string{naming.Prefix, "--agent", a.Profile.Name()}
	command = append(command, relaunchFlags...)
	command = append(command, "--")
	command = append(command, a.Resume.ResumeArgs()...)
	ui.Infof("To continue the latest session in the sandbox, run: %s", strings.Join(command, " "))
}

// captureRunBaseline records the starting state before attach. Setup requires
// a baseline; a regular learning run can attach after warning about a failure.
func captureRunBaseline(
	ctx context.Context, learning learnSession, ses preparedSandbox, opts options.RunOptions, ui termio.Logger,
) (string, error) {
	if learning == nil {
		return "", nil
	}
	key := ses.Key()
	home, err := learning.CaptureBaseline(ctx, key, key.Agent)
	if err != nil {
		if opts.Setup || errors.Is(err, learn.ErrPendingReview) {
			return "", err
		}
		ui.Warnf("learn mode: capturing the session baseline failed: %v", err)
		return "", nil
	}
	reportTakenOverSession(learning, key.Agent, ui)
	recordManagedBaseline(learning, key, opts.ConfigSlug, ses, opts.StrictConfigTransferEnabled, ui)
	return home, nil
}

// beginLearn opens the observation channel, or a passive learn session when it
// is unavailable.
func beginLearn(base network.Policy, ui termio.Logger) learnSession {
	learnRun, err := learnBegin(base)
	if err != nil {
		ui.Warnf("learn mode: the observation channel is unavailable (%v); continuing with read-back only", err)
		return learnPassive(base)
	}
	return learnRun
}

// guardLearnTeardown returns the interrupt guard of a learn run; nil without one.
func guardLearnTeardown(ctx context.Context, learnRun learnSession, ui termio.Logger) *interruptGuard {
	if learnRun == nil {
		return nil
	}
	return newInterruptGuard(ctx, ui)
}

// effectiveIdleTimeout applies the single idle-timeout default, matching the VM
// lifecycle's creation-time fallback.
func effectiveIdleTimeout(configured time.Duration) time.Duration {
	if configured <= 0 {
		return options.DefaultVMIdleTimeout
	}
	return configured
}

// finishLearnAfterRun runs the interactive after-run while its owner context is
// live. On cancellation it preserves the capture for config learn instead.
func finishLearnAfterRun(ctx context.Context, learnRun learnSession, in learn.FinishInput) {
	if ctx.Err() == nil {
		if err := learnRun.Finish(ctx, in); err != nil {
			in.UI.Warnf("learn mode: the after-run failed: %v", err)
		}
		return
	}
	if err := learnRun.PreserveForReplay(in.UI); err != nil {
		in.UI.Warnf("learn mode: preserving the session for config learn failed: %v", err)
	}
}

// withClientSession owns the client-lease lifecycle shared by the attach and
// serve-only flows: it acquires a client lease for the run's resolved agent,
// runs body, explicitly releases the lease before reaping so
// state.CountActiveClients reflects only OTHER live clients, then reaps on the
// last client when shouldReap reports the session's error as reap-able. body's
// error is returned unchanged; the deferred release is a best-effort safety net
// (for a panicking body or reap).
func withClientSession(
	ctx context.Context,
	k state.Key,
	sb msb.Sandbox,
	ui termio.Logger,
	shouldReap func(sessionErr error) bool,
	a agent.Resolved,
	body func(a agent.Resolved) error,
) error {
	// Acquire a client lease so state tracks this session.
	release, acquireErr := state.AcquireClientLease(k)
	if acquireErr != nil {
		ui.Warnf("client lease failed: %v", acquireErr)
	}
	defer func() {
		if release != nil {
			release()
		}
	}()

	sessionErr := body(a)

	// Explicitly release the lease after the payload returns, before reaping.
	// This ensures state.CountActiveClients reflects only OTHER live clients.
	// The deferred release above is a safety net.
	if acquireErr == nil {
		release()
		release = nil
	}

	if shouldReap(sessionErr) {
		reapOnLastClient(ctx, k, sb, ui)
	}

	return sessionErr
}

// alwaysReap is the attach reap predicate: an attach reaps on the last client
// even when the attach itself failed.
func alwaysReap(error) bool { return true }

// serveOnlyShouldReap reports whether a serve-only session's end is reap-able: a
// clean exit (nil) or a user cancel reaps, while any other payload error is an
// abnormal end that skips the reap, leaving the VM to its idle timeout. The same
// predicate classifies the result the caller sees: a reap-able exit reports a
// clean ExitError 0, an abnormal one is returned to the caller.
func serveOnlyShouldReap(sessionErr error) bool {
	return sessionErr == nil || errors.Is(sessionErr, context.Canceled)
}

// runServeOnlySession supplies the serve-only payload around the shared client
// session lifecycle: hold the VM (Touch keepalive) until ctx is done, supervise
// its memory and scan its OOM log, then report a clean exit.
//
// A deferred keep has no reachable serve binding, so nothing is served: it
// reports the unreachability and returns without taking a client lease or
// running the reaper.
func runServeOnlySession(
	ctx context.Context,
	a agent.Resolved,
	k state.Key,
	sb msb.Sandbox,
	ui promptUI,
	hostPort int,
	idleTimeout time.Duration,
	deferred bool,
	stdinWatched bool,
	opts options.RunOptions,
	supervision resourceSupervision,
) error {
	if deferred {
		ui.Warnf("%s", serveOnlyMessage(a, strconv.Itoa(hostPort), true, stdinWatched))
		return nil
	}
	sessionErr := withClientSession(
		ctx,
		k,
		sb,
		ui,
		serveOnlyShouldReap,
		a,
		func(a agent.Resolved) error {
			return runServeOnly(
				ctx, a, k, sb, opts, supervision, ui, hostPort, idleTimeout, stdinWatched,
			)
		},
	)
	if !serveOnlyShouldReap(sessionErr) {
		return sessionErr
	}
	return &sandbox.ExitError{Code: 0}
}

// Shell creates (or reuses) the project VM and drops the user into an
// interactive shell session, without starting the agent serve daemon.
func Shell(ctx context.Context, opts options.RunOptions, mode options.Mode, ui UI) error {
	if mode.Previews() {
		return previewAndRender(ctx, opts, ui, true)
	}

	ses, err := prepareSandbox(ctx, opts, mode.SkipsVM(), ui)
	if err != nil {
		return err
	}
	defer ses.Cleanup()
	startDeferredMaintenance(ctx, opts)
	sb := ses.Sandbox()

	// See Run: the skip-VM mode alone decides this path because a skip-VM
	// prepare leaves sb nil.
	if mode.SkipsVM() {
		ui.Infof("dry-run: Would start interactive shell session")
		if opts.MaxLifetime > 0 {
			ui.Infof("dry-run: max lifetime %s", opts.MaxLifetime)
		}
		return nil
	}

	opts.Trace.Record(lifecycle.Attach)
	opts = applyAppliedLimits(ses, opts)
	stopHostOpener := startHostOpener(ctx, ses, opts.OpenLinks, ui)
	defer stopHostOpener()

	supervision := supervisionFor(ses)
	releaseStartupKeeper(ses, ui)
	return runAttach(ctx, ses.Key(), sb, ses.GuestCWD(), ses.ImageDigest(), ui, supervision, opts, "-l")
}

func finalizeRun(attachErr error, exitCode int) error {
	if attachErr != nil {
		return fmt.Errorf("agent session failed: %w", attachErr)
	}
	if exitCode == 0 {
		return nil
	}
	return &sandbox.ExitError{Code: exitCode}
}

// runAttach supplies the attach payload around the shared client session
// lifecycle. The guest CWD is applied to every agent attach; pi and Claude Code
// ignore the attach target and rely solely on the working directory.
//
// Both Run and Shell route their attach through here, so the SIGINT/SIGTERM
// handling is shared: a signal cancels the attach context, AttachWith returns,
// and the reset below clears the guest TUI's emulator modes (the residue the
// SDK's termios restore does not cover) before the process exits.
func runAttach(
	ctx context.Context,
	k state.Key,
	sb msb.Sandbox,
	guestCWD, imageDigest string,
	ui attachUI,
	supervision resourceSupervision,
	opts options.RunOptions,
	shellArgs ...string,
) error {
	return runGuardedAttach(ctx, nil, k, sb, guestCWD, imageDigest, ui, supervision, opts, shellArgs...)
}

// runGuardedAttach is runAttach with an interrupt guard that holds from the end
// of the attach on.
func runGuardedAttach(
	ctx context.Context,
	guard *interruptGuard,
	k state.Key,
	sb msb.Sandbox,
	guestCWD, imageDigest string,
	ui attachUI,
	supervision resourceSupervision,
	opts options.RunOptions,
	shellArgs ...string,
) error {
	return withClientSession(
		guard.teardown(ctx),
		k,
		sb,
		ui,
		alwaysReap,
		opts.ResolvedAgent,
		func(agent.Resolved) error {
			// Start the supervisor before the watcher subscribes, and stop it
			// after the watcher is drained, so no sample reaches a stopped
			// loop. The supervisor never prompts while the attach owns the
			// terminal; its outcome is logged at verbose level below.
			supervisor := autogrow.Start(ctx, supervision.Resizer, supervisorConfig(opts, supervision.BootMaxMiB, sb))
			stopPressure := startPressureWatcher(ctx, sb, pressure.DefaultThreshold(), supervisor.Observe)
			attachReq := msb.AttachRequest{Cwd: guestCWD}
			if opts.Root {
				attachReq.User = guest.RootUser
			}
			loginShell := loginshell.Ensure(ctx, k, sb.FS(), imageDigest, guest.DefaultUser, ui)
			exitCode, interrupted, attachErr := attachUntilSignal(ctx, sb, guard, loginShell, shellArgs, attachReq)
			// The guest TUI's emulator modes (alternate screen, mouse) survive
			// a killed TUI; clear them before the launcher's post-attach
			// messages re-enter the terminal. A clean exit restored them
			// itself, and leaving the alternate screen again would restore a
			// stale saved cursor. ui.StdOut() is the real os.Stdout here;
			// termio.ResetTerminal's TTY check only accepts an *os.File, so a
			// wrapping writer would silently disable the reset.
			endedAbnormally := msb.AttachEndedAbnormally(attachErr, exitCode) || interrupted
			if endedAbnormally {
				termio.ResetTerminal(ui.StdOut())
			}
			// Stop sampling and read the summary while the VM is still alive
			// and before the lease is released and the VM reaped.
			summary, outcome := stopSupervision(stopPressure, supervisor, ui)
			ui.Verbosef(
				"memory pressure during attach: min headroom fraction %.2f, tripped %v",
				summary.MinHeadroomFraction,
				summary.Tripped,
			)
			var repairPersisted, ceilingAnswered bool
			if endedAbnormally && !interrupted {
				_, repairPersisted, ceilingAnswered = offerMemoryRaiseAfterAttach(
					ctx,
					k,
					sb,
					summary,
					supervision.offerBootMaxMiB(),
					supervision.BootMaxMiB,
					false,
					opts,
					guard.promptingUI(ui),
				)
			} else {
				ui.Verbosef(
					"no in-session memory-raise offer: abnormal end %v, interrupted %v, exit code %d",
					endedAbnormally, interrupted, exitCode,
				)
			}
			if !interrupted {
				offerDiskRaiseAfterAttach(ctx, k, sb, opts, guard.promptingUI(ui))
				// A repair offer that persisted a raise already keeps the
				// session's new limit for a later run; when it persisted
				// nothing, keep a growth the supervisor confirmed by writing the
				// grown value as the memory setting. persisted covers a ceiling
				// raise too: it returns no memory setting but still wrote one.
				// An answered explicit-ceiling offer already decided this
				// session's memory question, so it suppresses the permanence
				// prompt even when it persisted nothing (a decline).
				if outcome.GrownToMiB > 0 && !repairPersisted && !ceilingAnswered {
					resourceproposal.OfferPermanentRaise(
						k, outcome.GrownToMiB, opts, configpaths.Get(), guard.promptingUI(ui),
					)
				}
			}
			if attachErr != nil && !interrupted && vmStoppedDuringAttach(ctx, k) {
				ui.Verbosef("the attach ended with: %v", attachErr)
				return errVMStoppedDuringAttach
			}
			return finalizeRun(attachErr, exitCode)
		},
	)
}

// stopSupervision stops the pressure watcher and the supervisor, logs what the
// supervisor did and any watcher read error, and returns the summary. It is
// shared by the attach and serve-only lifetimes so they stop and summarise the
// same way; the caller runs it while the VM is still alive and before the lease
// is released and the VM reaped.
func stopSupervision(
	stopPressure func() pressureSummary,
	supervisor *autogrow.Supervisor,
	ui termio.Logger,
) (pressureSummary, autogrow.Outcome) {
	summary := stopPressure()
	outcome := supervisor.Stop()
	logSupervisorOutcome(outcome, ui)
	if summary.ReadErr != nil {
		ui.Verbosef("pressure watcher: metrics read failed: %v", summary.ReadErr)
	}
	return summary, outcome
}

// logSupervisorOutcome reports what the memory supervisor did at verbose level,
// outside the attach's terminal ownership: each confirmed step, whether the host
// guard applied or skipped a step, whether a step was skipped for an unconfirmed
// live limit, and the stop reason. A skip does not end supervision, so it is
// reported independently of the stop reason. The ceiling
// stop without growth states the ceiling only, since the live limit can sit
// above it; a ceiling reached by growing names the grown-to value too.
func logSupervisorOutcome(outcome autogrow.Outcome, ui termio.Logger) {
	for _, step := range outcome.Steps {
		ui.Verbosef("memory auto-grow: %d MiB to %d MiB", step.FromMiB, step.ToMiB)
	}
	if outcome.HostUnknown {
		ui.Verbosef("memory auto-grow: host memory availability was unknown, so the host guard was not applied")
	}
	if outcome.SkippedByHost {
		ui.Verbosef("memory auto-grow skipped a step: the host had no room to grow")
	}
	if outcome.SkippedUnknownLimit {
		ui.Verbosef("memory auto-grow skipped a step: the live memory limit could not be confirmed")
	}
	switch {
	case outcome.Err != nil:
		ui.Verbosef("memory auto-grow stopped on error: %v", outcome.Err)
	case outcome.Unconfirmed:
		ui.Verbosef("memory auto-grow stopped with an unconfirmed step")
	case outcome.AtCeiling && outcome.GrownToMiB == 0:
		ui.Verbosef(
			"memory auto-grow stopped at the ceiling: the memory limit is already at or above the %d MiB ceiling",
			outcome.CeilingMiB,
		)
	case outcome.AtCeiling:
		ui.Verbosef(
			"memory auto-grow stopped at the ceiling: grew to %d MiB of %d MiB",
			outcome.GrownToMiB, outcome.CeilingMiB,
		)
	}
}

// attachUntilSignal runs the attach with SIGINT/SIGTERM canceling it, so a
// signal ends the attach and the caller restores the terminal before exiting.
// The signal handling is released when the attach returns: the post-attach
// prompt keeps the default Ctrl-C behavior. The guard holds before that release,
// so no interrupt falls between them. interrupted reports whether a signal ended
// the attach; the guest exit code and attach error are returned alongside it.
func attachUntilSignal(
	ctx context.Context,
	sb msb.SandboxAttacher,
	guard *interruptGuard,
	shell string,
	shellArgs []string,
	attachReq msb.AttachRequest,
) (int, bool, error) {
	attachCtx, stopSignals := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	exitCode, attachErr := sb.AttachWith(attachCtx, shell, shellArgs, attachReq)
	guard.hold()
	return exitCode, attachCtx.Err() != nil && ctx.Err() == nil, attachErr
}

// startDeferredMaintenance starts a run's background maintenance after prepare,
// when the session's VM exists and the sweep can no longer race its creation.
func startDeferredMaintenance(ctx context.Context, opts options.RunOptions) {
	if opts.StartMaintenance != nil {
		opts.StartMaintenance(ctx)
	}
}

// reportTakenOverSession says what the learning run's baseline did to the
// session it found, at the point it did it: whether it continued an unfinished
// session or replaced one saved for review. Deciding at the question instead
// would miss a session another launcher consumed or saved in between.
func reportTakenOverSession(learnRun learnSession, agentName string, ui termio.Logger) {
	if replaced, ok := learnRun.ReplacedSavedSession(); ok {
		ui.Warnf("learn mode: this learning session replaced the %s session from %s that was saved for review.",
			agentName, learn.StartedLabel(replaced))
	}
	startedAt, continued := learnRun.ContinuedFrom()
	if !continued {
		return
	}
	ui.Infof("learn mode: continuing the unfinished %s learning session from %s; its network observation was lost, "+
		"so this run observes the network afresh and its after-run also covers the earlier home changes.",
		agentName, learn.StartedLabel(startedAt))
}

// launcherHomeFiles is the part of the prepared session the write-back
// baseline reads.
type launcherHomeFiles interface {
	LauncherHomeFiles() (map[string][]byte, bool)
	ProvisioningGeneration() uint64
}

// recordManagedBaseline records the config the run provisioned as the strict
// write-back's baseline, when the strict transfer is on and the agent has a
// reviewed write-back policy. A failure leaves no baseline, so the after-run
// refuses the write-back instead of comparing against an earlier session's.
func recordManagedBaseline(
	learnRun learnSession, k state.Key, configSlug string, provisioned launcherHomeFiles, strictTransfer bool,
	ui termio.Logger,
) {
	if !strictTransfer {
		return
	}
	policy, hasPolicy := transfer.WriteBackPolicyFor(k.Agent)
	if !hasPolicy {
		return
	}
	files, complete := provisioned.LauncherHomeFiles()
	if err := learnRun.RecordManagedBaseline(
		k,
		files,
		complete,
		provisioned.ProvisioningGeneration(),
		policy,
		learnpatterns.Load(configpaths.Get(), configSlug, k.Agent).Patterns,
	); err != nil {
		ui.Warnf("learn mode: recording the managed config baseline failed: %v", err)
	}
}
