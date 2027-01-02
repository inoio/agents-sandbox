package vm

import (
	"context"
	"fmt"
	"time"

	"github.com/inoio/agents-sandbox/internal/hostfigures"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/keepalive"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/ports"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// VMBoot records how the project VM entered the running state this run.
type VMBoot int

const (
	// VMBootConnected means the VM was already running and was merely attached to.
	VMBootConnected VMBoot = iota
	// VMBootStarted means this invocation booted the VM from a created, stopped,
	// or crashed state.
	VMBootStarted
	// VMBootCreated means the VM was freshly created (first boot or recreation).
	VMBootCreated
)

// Booted reports whether the VM transitioned to running this run (started or
// created) rather than being already-running when attached to.
func (b VMBoot) Booted() bool {
	return b == VMBootStarted || b == VMBootCreated
}

// VMBootConnected is VMBoot's zero value, so a RETURN_ZERO mutant of it is the
// same constant. The pattern matches only that operand: a return that also hands
// back a sandbox puts VMBootConnected on its own line, so the sandbox operand's
// RETURN_ZERO mutant stays live.
//
// gomutants:disable-regexp ^\s*(return\snil,\s)?VMBootConnected, RETURN_ZERO reason="VMBootConnected is the zero value of VMBoot, so RETURN_ZERO compiles to the identical constant"

// acquireProjectVMLock takes the per-(slug, agent) creation lock that serializes
// a project VM's create and destroy. It is the production default a test
// overrides through ProjectVMCreation.Seams.ProjectVMLock. The acquire rejects a
// lock dir that did not resolve to an absolute path, so an unresolved state root
// fails the ensure instead of creating the lock under the process working
// directory.
var acquireProjectVMLock = state.AcquireProjectVMLock

// projectVMLock returns the creation lock for this ensure: the injected seam
// when a test set one, else the shared host flock. The injected seam is keyed by
// options.ProjectVMKey, so this adapter maps the state.Key the ensure carries.
func projectVMLock(seams CreationSeams) func(state.Key) (func(), error) {
	if seams.ProjectVMLock != nil {
		injectedLock := seams.ProjectVMLock
		return func(k state.Key) (func(), error) {
			return injectedLock(options.ProjectVMKey{Slug: k.Slug, Agent: k.Agent})
		}
	}
	return acquireProjectVMLock
}

// acquireProjectVMStartLock takes the per-(slug, agent) lock shared while an
// existing VM is connected to or started. It is the production default a test
// overrides through ProjectVMCreation.Seams.ProjectVMStartLock.
var acquireProjectVMStartLock = state.AcquireProjectVMLockShared

// startKeepAlive holds a connected VM against its idle timer; a seam so tests
// can observe and fail the startup hold.
var startKeepAlive = keepalive.Start

// projectVMStartLock returns the start lock for this ensure: the injected seam
// when a test set one, else the shared host flock.
func projectVMStartLock(seams CreationSeams) func(state.Key) (func(), error) {
	if seams.ProjectVMStartLock != nil {
		injectedLock := seams.ProjectVMStartLock
		return func(k state.Key) (func(), error) {
			return injectedLock(options.ProjectVMKey{Slug: k.Slug, Agent: k.Agent})
		}
	}
	return acquireProjectVMStartLock
}

// LifecycleUI is the role set project VM lifecycle control needs: level
// logging and progress spinners.
type LifecycleUI interface {
	termio.Logger
	termio.SpinnerFactory
}

// ProjectVMConfig is the VM creation and live-reconcile input the ensure-vm
// stage resolved from the run options.
type ProjectVMConfig struct {
	Recreate       bool
	Network        network.Policy
	Memory         string
	TmpSize        string
	DiskSize       string
	WorkspaceQuota string
	CPUs           uint8
	NestedVirt     bool
	IdleTimeout    time.Duration
	MaxLifetime    time.Duration
	Ports          []ports.PortMapping
	Mounts         mounts.Mounts
	ServeOnly      bool
	ServeHostPort  int
}

// ProjectVMCreation is the whole input to creating (or attaching to) a project
// VM: every value the ensure-vm stage resolved, passed through the creation path
// as one named value instead of a positional tuple. EnsureProjectVM owns the
// lifecycle decisions the request cannot carry (the lock, the name it derives);
// createOrAttachAfterLock and createProjectVM take the request plus the name
// EnsureProjectVM decided.
//
// Existing is the project VM the reconfiguration decision was read from
// (readLiveProjectVM in package prepare), or nil when none exists. It is used
// as-is rather than looked up again, so a recreate destroys exactly the VM the
// decision judged.
type ProjectVMCreation struct {
	Client       msb.Client
	DockerClient docker.Client
	Image        image.ImageInfo
	HomeVolume   string
	RepoPath     string
	Key          state.Key
	Existing     msb.SandboxHandle
	RepoSlug     string
	SkipVM       bool
	Env          envsecret.EnvSecrets
	UI           LifecycleUI
	Config       ProjectVMConfig
	Seams        CreationSeams
	// LiveModify selects a live modification to apply to the existing VM
	// instead of going straight to the connect/start path.
	LiveModify LiveModifyKind
	// FallbackRecreate allows a failed live modification to use the existing
	// recreate path instead of deferring the change.
	FallbackRecreate bool
	// HasDaemon reports whether the agent runs a serve daemon that a live env
	// modification must restart on a running VM.
	HasDaemon bool
	// CheckLiveModifyBasis runs under the exclusive project lock before a live
	// modification starts. It must confirm that the persisted state still
	// matches the snapshot the live-modify decision was planned from; a nil
	// error lets the modification proceed, and any other error aborts the run
	// fail-closed before a pending record is written or the VM is changed.
	CheckLiveModifyBasis func() error
	// BeginLiveModify validates the planning basis against the persisted state
	// and persists the durable pending live-modify record for kind with a fresh
	// ownership token in one home-state transaction before a live Modify or owed
	// follow-up runs. resumed reports whether a record of the same kind was
	// already present before this write. A basis mismatch returns an error
	// wrapping ErrLiveModifyBasisChanged and aborts the run fail-closed without
	// fallback recreation; any other failed write aborts the live action
	// fail-closed.
	BeginLiveModify func(LiveModifyKind) (token string, resumed bool, err error)
	// CompleteLiveModify commits the verified fingerprint for kind and clears
	// the pending record in one token-checked transaction. It is used when no
	// setup follow-up is owed (a daemonless env change on a connected VM).
	CompleteLiveModify func(LiveModifyKind, string) error
	// OnLiveModifyDeferred clears pending live-modify actions when a failed or
	// deferred live modification keeps the current VM.
	OnLiveModifyDeferred func()
	// ApplyHomeAction runs under the exclusive project lock after the
	// attached-client check confirms a recreate may proceed, and before the old
	// VM is destroyed. It returns the home volume the replacement VM mounts; a
	// failed action aborts the recreate while the old VM is still running.
	ApplyHomeAction func(context.Context) (string, error)
	// OnRecreateDeferred reconciles the calling run's plan when an ordinary
	// recreate keeps the current VM because a client attached or the count is
	// incomplete. It runs under the exclusive project lock after the held VM
	// has been reconnected.
	OnRecreateDeferred func()
	// OnVMCreated runs immediately after createProjectVM succeeds while the
	// exclusive project lock is still held, and before EnsureProjectVM returns.
	// It is called only for an actual creation or recreation, never for a
	// connect or start of an existing VM.
	OnVMCreated func()
}

// StopProjectVMForVolumeMutation stops the existing project VM before a
// home-volume merge mutates the volume it mounts. The caller holds the
// exclusive project-VM lock (recreateHeldVM runs ApplyHomeAction under it) and
// passes the retained handle plus the client used to re-read its current status
// under that lock; a status captured during planning can be stale after another
// launch started the VM. A replacement sandbox with the same name is never
// adopted or stopped. An inactive VM holds no runtime and is already safe; a
// paused or unknown status fails closed so the merge never runs against a live
// mount. The later recreate still destroys this stopped handle before creating
// the replacement.
func StopProjectVMForVolumeMutation(
	ctx context.Context,
	client msb.Client,
	handle msb.SandboxHandle,
	ui LifecycleUI,
) error {
	if handle == nil {
		return nil
	}
	name := handle.Name()
	current, err := client.GetSandbox(ctx, name)
	if msb.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("re-check project VM %q before merging the home volume: %w", name, err)
	}
	if !sameVMHandle(handle, current) {
		return fmt.Errorf(
			"project VM %q was replaced by a different sandbox since it was checked; rerun to reconfigure it",
			name,
		)
	}
	status := current.Status()
	switch {
	case msb.IsSandboxInactive(status):
		return nil
	case !msb.IsSandboxActive(status):
		return fmt.Errorf(
			"cannot stop project VM %q with unexpected status %q before merging the home volume",
			name,
			status,
		)
	case status == msb.SandboxStatusPaused:
		return fmt.Errorf(
			"cannot stop paused project VM %q before merging the home volume",
			name,
		)
	}
	if err := handle.Stop(ctx, msb.LifecycleOptions{Timeout: options.SandboxStopTimeout}); err != nil {
		if msb.IsReplaced(err) {
			return fmt.Errorf(
				"project VM %q was replaced by a different sandbox since it was checked; rerun to reconfigure it: %w",
				name,
				err,
			)
		}
		return fmt.Errorf("stop project VM %q before merging the home volume: %w", name, err)
	}
	ui.Verbosef("stopped project VM %s before merging the home volume", name)
	return nil
}

// EnsureProjectVM returns a live *msb.Sandbox for the project VM and how it
// entered the running state this run: VMBootCreated on first boot or
// recreation, VMBootStarted when this invocation booted an existing VM, or
// VMBootConnected when an already-running VM was merely attached to (and when
// creation.SkipVM leaves the lifecycle alone). A per-project host-side flock
// guards the first-boot race and the recreate destroy between concurrent
// invocations.
func EnsureProjectVM(ctx context.Context, creation ProjectVMCreation) (msb.Sandbox, VMBoot, error) {
	if creation.SkipVM {
		creation.UI.Verbosef("dry-run: VM lifecycle skipped")
		return nil, VMBootConnected, nil
	}

	// Validate the network policy before touching the VM: the recreate path
	// below destroys the running VM, so a policy that cannot be applied must
	// fail here rather than after the teardown. The secrets are load-time facts
	// by now (creation.Env), so the cross-field `off`-with-secrets rule is
	// enforced here too.
	if err := creation.Config.Network.ValidateWithSecrets(len(creation.Env.Secrets) > 0); err != nil {
		return nil, VMBootConnected, fmt.Errorf("network config: %w", err)
	}

	name := ProjectVMName(creation.Key)
	found := creation.Existing != nil
	if found {
		name = creation.Existing.Name()
	}

	// A live modification mutates the VM configuration, so it runs under the
	// exclusive project lock before the shared-lock fast path. A fallback
	// continues through the recreate slow path once the live lock is released.
	sb, boot, liveDone, fallbackFailure, err := maybeApplyLiveModify(ctx, &creation, name, found)
	if err != nil {
		return nil, VMBootConnected, err
	}
	if liveDone {
		return sb, boot, nil
	}

	// Non-mutating fast path: attach to, wait for, or start an existing VM
	// under the shared start lock, so concurrent starters do not serialize. A
	// recreate is mutating, so it always takes the exclusive lock.
	if found && !creation.Config.Recreate {
		return resolveExistingVMUnderStartLock(ctx, creation, name)
	}

	// Ensure runtime is available before acquiring the flock to reduce contention.
	if ensureErr := creation.Client.EnsureInstalled(ctx); ensureErr != nil {
		return nil, VMBootConnected, fmt.Errorf("microsandbox runtime: %w", ensureErr)
	}

	// Slow path: hold the per-project flock so concurrent invocations don't both
	// create (the loser would fail on the taken name), and so a recreate destroy
	// cannot race a VM another invocation just created.
	release, lockErr := projectVMLock(creation.Seams)(creation.Key)
	if lockErr != nil {
		return nil, VMBootConnected, fmt.Errorf("acquire project flock: %w", lockErr)
	}
	defer release()

	// Recreate: destroy the handle this session held, under the lock. The
	// destroy keeps context.Background() — a cancelled run must not leave a
	// half-replaced VM — and the pre-lock handle: per specs/identity/sandbox-identity.md
	// the launcher never re-looks-up the name to adopt a replacement.
	applyHomeAction := false
	if found {
		outcome, err := recreateHeldVM(ctx, &creation, name, fallbackFailure)
		if err != nil {
			// gomutants:disable-next-line RETURN_ZERO reason="VMBootConnected is the VMBoot zero value (it is the first iota constant), so a RETURN_ZERO replacement of VMBootConnected is the identical constant"
			return nil, VMBootConnected, err
		}
		if outcome.done {
			return outcome.sb, outcome.boot, nil
		}
		name = outcome.name
	} else {
		applyHomeAction = true
	}

	return createOrAttachAfterLock(ctx, &creation, name, applyHomeAction)
}

// maybeApplyLiveModify runs the requested live modification under the
// exclusive project lock and reports whether the run is done (applied or
// deferred). A fallback sets Recreate on creation and returns the failure for
// EnsureProjectVM's exclusive recreate block to warn and re-check clients.
func maybeApplyLiveModify(
	ctx context.Context,
	creation *ProjectVMCreation,
	name string,
	found bool,
) (msb.Sandbox, VMBoot, bool, error, error) {
	if !found || creation.Config.Recreate || creation.LiveModify == LiveModifyNone {
		return nil, VMBootConnected, false, nil, nil
	}
	result, err := applyLiveModify(ctx, *creation, name)
	if err != nil {
		return nil, VMBootConnected, false, nil, err
	}
	if result.outcome != liveModifyFallback {
		return result.sb, result.boot, true, nil, nil
	}
	creation.Config.Recreate = true
	return nil, VMBootConnected, false, result.failure, nil
}

// recreateOutcome is either a deferred existing VM (done true with sb/boot) or
// the name a recreate should create under (done false).
//
//exhaustruct:ignore
type recreateOutcome struct {
	name string
	sb   msb.Sandbox
	boot VMBoot
	done bool
}

// recreateHeldVM destroys the held VM under the exclusive recreate lock. It
// first re-checks attached clients immediately before the destroy: any client
// attached or an incomplete count defers without destroying, while zero clients
// applies the planned home action and proceeds.
func recreateHeldVM(
	ctx context.Context,
	creation *ProjectVMCreation,
	name string,
	fallbackFailure error,
) (recreateOutcome, error) {
	// The exclusive project-VM lock is held across this count, the home action,
	// and the destroy below; client lease acquisition takes the same lock shared,
	// so no client can acquire a lease and attach between the check and destroy.
	// An incomplete count fails closed and defers like an attached client.
	active, countErr := state.CountActiveClientsChecked(creation.Key)
	if countErr != nil || active > 0 {
		if fallbackFailure != nil {
			sb, boot, err := deferFallbackLiveModify(ctx, *creation, name, fallbackFailure, countErr)
			return recreateOutcome{sb: sb, boot: boot, done: true}, err
		}
		return deferRecreate(ctx, *creation, name, active, countErr)
	}
	if fallbackFailure != nil {
		creation.UI.Warnf(
			"live %s update failed: %v; recreating the project VM",
			creation.LiveModify.label(),
			fallbackFailure,
		)
	}
	if creation.ApplyHomeAction != nil {
		homeVolume, applyErr := creation.ApplyHomeAction(ctx)
		if applyErr != nil {
			return recreateOutcome{}, applyErr
		}
		creation.HomeVolume = homeVolume
	}
	alreadyGone, destroyErr := destroyProjectVMHandle(
		context.Background(),
		creation.Existing,
		name,
		"rerun to reconfigure it",
	)
	if destroyErr != nil {
		return recreateOutcome{}, destroyErr
	}
	if alreadyGone {
		creation.UI.Verbosef("project VM %s was already gone; recreating from new config", name)
	} else {
		creation.UI.Verbosef("replaced project VM %s; recreating from new config", name)
	}
	// The replaced VM may have carried a legacy name; recreate under the
	// prefix-free scheme so the rename takes effect.
	return recreateOutcome{name: ProjectVMName(creation.Key)}, nil
}

// deferRecreate keeps the held existing VM connected and defers an ordinary
// recreate when a client attached or the active-client count is incomplete. It
// runs under the exclusive recreate lock after the client count.
func deferRecreate(
	ctx context.Context,
	creation ProjectVMCreation,
	name string,
	active int,
	countErr error,
) (recreateOutcome, error) {
	// Resolve the held VM before the deferral callback so the callback runs
	// against a verified, connected live VM and a replaced handle fails before it
	// can mutate the plan.
	sb, boot, err := resolveExistingVM(ctx, creation.Existing, creation.Config, name, creation.UI, nil)
	if err != nil {
		return recreateOutcome{}, err
	}
	if creation.OnRecreateDeferred != nil {
		creation.OnRecreateDeferred()
	}
	if countErr != nil {
		creation.UI.Warnf(
			"project VM config change deferred: cannot confirm no active clients (%v); keeping the current VM and deferring the change",
			countErr,
		)
	} else {
		creation.UI.Warnf(
			"project VM config change deferred: %d active client(s) attached before recreate; keeping the current VM and deferring the change",
			active,
		)
	}
	return recreateOutcome{sb: sb, boot: boot, done: true}, nil
}

// deferFallbackLiveModify emits the deferral warning and keeps the existing VM
// connected/started. It runs under the exclusive recreate lock after the fresh
// attached-client re-check found a client.
func deferFallbackLiveModify(
	ctx context.Context,
	creation ProjectVMCreation,
	name string,
	fallbackFailure error,
	countErr error,
) (msb.Sandbox, VMBoot, error) {
	if countErr != nil {
		creation.UI.Warnf(
			"live %s update failed: %v; cannot confirm no active clients (%v); keeping the current VM and deferring the change",
			creation.LiveModify.label(),
			fallbackFailure,
			countErr,
		)
	} else {
		creation.UI.Warnf(
			"live %s update failed: %v; keeping the current VM and deferring the change",
			creation.LiveModify.label(),
			fallbackFailure,
		)
	}
	if creation.OnLiveModifyDeferred != nil {
		creation.OnLiveModifyDeferred()
	}
	return resolveExistingVM(ctx, creation.Existing, creation.Config, name, creation.UI, nil)
}

// destroyProjectVMHandle destroys a project VM handle identity-safely and
// classifies the outcome for every VM teardown path, reporting whether the name
// was already free before the request and returning the failure otherwise.
//
// A handle whose identity was replaced fails closed: its name now refers to a
// different persisted sandbox than the one this handle was resolved for, so
// destroying it would stop-and-remove a stranger's VM. The error says so and
// carries onReplaced, the caller's own instruction for what to do next. An
// already-gone name is a success reported through the
// boolean so callers can log it distinctly; any other destroy failure is
// returned as-is.
func destroyProjectVMHandle(
	ctx context.Context,
	handle msb.SandboxHandle,
	name, onReplaced string,
) (bool, error) {
	switch destroyErr := handle.Destroy(ctx, msb.LifecycleOptions{}); {
	case msb.IsReplaced(destroyErr):
		return false, fmt.Errorf(
			"project VM %q was replaced by a different sandbox since it was checked; %s: %w",
			name,
			onReplaced,
			destroyErr,
		)
	case msb.IsNotFound(destroyErr):
		return true, nil
	case destroyErr != nil:
		return false, fmt.Errorf("destroy old project VM %q: %w", name, destroyErr)
	default:
		return false, nil
	}
}

// resolveExistingVMUnderStartLock resolves the VM found before the lock while
// holding the project-VM lock shared. A prune takes the lock exclusively before
// it destroys a stopped VM, so it either sees this start finished (the VM is
// running) or skips the VM; it cannot destroy one that is being started. A VM a
// prune removed before this run took the lock fails with a rerun hint.
func resolveExistingVMUnderStartLock(
	ctx context.Context,
	creation ProjectVMCreation,
	name string,
) (msb.Sandbox, VMBoot, error) {
	spin := creation.UI.Spinner("Checking project VM")
	release, err := projectVMStartLock(creation.Seams)(creation.Key)
	if err != nil {
		err = fmt.Errorf("acquire project VM start lock: %w", err)
		stopSpinnerError(spin, err)
		return nil, VMBootConnected, err
	}
	defer release()
	sb, boot, err := resolveExistingVM(ctx, creation.Existing, creation.Config, name, creation.UI, spin)
	if msb.IsNotFound(err) || msb.IsReplaced(err) {
		// The plan was made for this VM, so creating or adopting another here
		// would apply a kept VM's decisions to a different one; the next run
		// plans afresh.
		err = fmt.Errorf("project VM %q was removed or replaced while this run was starting it; rerun: %w", name, err)
	}
	return sb, boot, err
}

// resolveExistingVM brings an already-existing VM to a connected state through
// the runtime's identity-safe connect-or-start: it attaches to a running VM,
// waits for one another caller is starting, or starts a created, stopped or
// crashed one. The boot counts as started only when this run booted the VM, so
// the once-per-boot setup runs exactly once however many callers race.
//
// The handle is resolved by the caller — before the flock on the fast path, or
// under it after the post-lock re-check. spin is the lookup's active spinner,
// which only the pre-lock path has; the post-lock re-check passes nil, and the
// transition reports through ui alone.
func resolveExistingVM(
	ctx context.Context,
	handle msb.SandboxHandle,
	config ProjectVMConfig,
	name string,
	ui termio.Logger,
	spin termio.Spinner,
) (msb.Sandbox, VMBoot, error) {
	const maxKeepAliveAttempts = 2
	var (
		sb            msb.Sandbox
		booted        bool
		stopKeepAlive func() error
	)
	for attempt := 0; ; attempt++ {
		var err error
		sb, booted, err = handle.ConnectOrStart(ctx)
		if err != nil {
			stopSpinnerError(spin, err)
			return nil, VMBootConnected, fmt.Errorf("connect or start sandbox %q: %w", name, err)
		}
		stopKeepAlive, err = startKeepAlive(ctx, sb, config.IdleTimeout)
		if err == nil {
			break
		}
		// The VM can hit its idle timeout between connect-or-start resolving it
		// and the keeper's first touch. Retry once so a stopped VM is booted and
		// reported as started instead of continuing with stale boot metadata.
		if booted || attempt+1 >= maxKeepAliveAttempts || ctx.Err() != nil {
			err = fmt.Errorf("hold project VM %q alive: %w", name, err)
			stopSpinnerError(spin, err)
			return nil, VMBootConnected, err
		}
	}
	stopSpinner(spin)
	boot := VMBootConnected
	if booted {
		boot = VMBootStarted
		ui.Infof("started existing project VM: %s", name)
	} else {
		ui.Infof("connected to existing project VM: %s", name)
	}
	reconcileResources(ctx, handle, config, ui)
	if err := stopKeepAlive(); err != nil {
		ui.Verbosef("vm keepalive touch failed: %v", err)
	}
	return sb, boot, nil
}

// stopSpinner finishes a lookup spinner when one is active. A nil spinner means
// the handle was resolved without one (the post-lock re-check).
func stopSpinner(spin termio.Spinner) {
	if spin != nil {
		spin.Stop()
	}
}

// stopSpinnerError finishes a lookup spinner with err when one is active.
func stopSpinnerError(spin termio.Spinner, err error) {
	if spin != nil {
		spin.StopError(err)
	}
}

// createOrAttachAfterLock re-checks for the VM after the flock was acquired,
// attaching to one invocation created, or creating it under the name
// EnsureProjectVM decided. When applyHomeAction is set and this run creates
// the VM, the home action runs under the project-VM lock first and its
// returned volume becomes the new VM's home mount.
func createOrAttachAfterLock(
	ctx context.Context,
	creation *ProjectVMCreation,
	name string,
	applyHomeAction bool,
) (msb.Sandbox, VMBoot, error) {
	handle, err := creation.Client.GetSandbox(ctx, name)
	if err == nil {
		return resolveExistingVM(ctx, handle, creation.Config, name, creation.UI, nil)
	}
	if !msb.IsNotFound(err) {
		return nil, VMBootConnected, fmt.Errorf("re-check sandbox %q: %w", name, err)
	}
	if applyHomeAction && creation.ApplyHomeAction != nil {
		homeVolume, applyErr := creation.ApplyHomeAction(ctx)
		if applyErr != nil {
			return nil, VMBootConnected, applyErr
		}
		creation.HomeVolume = homeVolume
	}

	sb, err := createProjectVM(ctx, *creation, name)
	if err != nil {
		return nil, VMBootConnected, err
	}
	if creation.OnVMCreated != nil {
		creation.OnVMCreated()
	}
	return sb, VMBootCreated, nil
}

// reconcileResources best-effort reconciles live VM resources with opts.
func reconcileResources(ctx context.Context, handle msb.SandboxHandle, config ProjectVMConfig, ui termio.Logger) {
	if recErr := reconcileResourceConfig(ctx, handle, config, ui); recErr != nil {
		ui.Warnf("could not reconcile VM resources: %v", recErr)
	}
}

// BootMaxMemoryMiB is the boot-time memory maximum a project VM is created
// with: the host's installed RAM in whole GiB. No live modification can raise
// a VM's memory above it.
func BootMaxMemoryMiB() uint32 {
	//nolint:gosec // G115: physical RAM in GiB cannot overflow uint32
	return options.ParseMemoryGiB(uint32(hostfigures.TotalMemoryGiB()))
}

// bootMemoryMiB is the memory a new project VM boots with: the configured
// memory, clamped to the boot maximum with a warning. A host whose RAM cannot
// be read reports a maximum of 0, which means unknown, not none: the configured
// memory boots as is, as the raise proposal also treats 0.
func bootMemoryMiB(memory string, ui termio.Logger) uint32 {
	memoryMiB := options.ParseMemory(memory)
	// gomutants:disable-next-line INTEGER_INCREMENT reason="the boot maximum is whole GiB (a multiple of 1024 MiB), so > 0 and > 1 agree on every value it takes"
	if maxMiB := BootMaxMemoryMiB(); maxMiB > 0 && memoryMiB > maxMiB {
		ui.Warnf("memory limited to %d MiB (host maximum); requested %d MiB", maxMiB, memoryMiB)
		return maxMiB
	}
	return memoryMiB
}

// effectiveTmpSizeMiB is the tmpfs size a new project VM mounts: the resolved
// tmp-size, clamped to the effective memory with a warning. Validation compares
// an explicit tmp against the configured memory; the boot clamp can lower the
// effective memory on a smaller host, and a RAM-backed tmpfs cannot exceed the
// VM's memory. The memory-derived default is already below the effective memory,
// so the clamp only bites an explicit value above it.
func effectiveTmpSizeMiB(tmpSpec string, effectiveMemoryMiB uint32, ui termio.Logger) uint32 {
	tmpMiB := options.ResolveTmpSizeMiB(tmpSpec, effectiveMemoryMiB)
	if tmpMiB > effectiveMemoryMiB {
		ui.Warnf("tmp-size limited to %d MiB (VM memory); requested %d MiB", effectiveMemoryMiB, tmpMiB)
		return effectiveMemoryMiB
	}
	return tmpMiB
}

func createProjectVM(ctx context.Context, creation ProjectVMCreation, name string) (msb.Sandbox, error) {
	info, err := image.EnsureLoaded(ctx, creation.DockerClient, creation.Client, creation.Image, creation.UI)
	if err != nil {
		return nil, fmt.Errorf("load runner image: %w", err)
	}
	opts := creation.Config
	cpus := opts.CPUs
	hostCPUs := hostfigures.NumCPUs()
	if cpus == 0 {
		cpus = hostCPUs
	}

	vmEnv := buildProjectVMEnv(creation.Env.Vars, info.Env)
	creation.UI.Verbosef("adding docker env definitions to project VM environment: %s", info.Env)

	effectiveMemoryMiB := bootMemoryMiB(opts.Memory, creation.UI)
	mountConfigs := buildMounts(
		creation.HomeVolume,
		creation.RepoPath,
		effectiveTmpSizeMiB(opts.TmpSize, effectiveMemoryMiB, creation.UI),
		options.ResolveWorkspaceQuotaMiB(opts.WorkspaceQuota),
		opts.Mounts,
	)

	spin := creation.UI.Spinner("Starting project VM")
	idleTimeout := opts.IdleTimeout
	if idleTimeout <= 0 {
		idleTimeout = options.DefaultVMIdleTimeout
	}
	networkSpec, err := opts.Network.Spec()
	if err != nil {
		spin.StopError(err)
		return nil, fmt.Errorf("network config: %w", err)
	}
	spec := msb.SandboxSpec{
		Image: info.Ref,
		// The labels carry the artifact's identity and kind authoritatively; the
		// name cannot distinguish a folder that itself begins with a legacy
		// prefix, and it may have been truncated. The grouping label carries the
		// repo slug so list --label project=<repo> groups every clone of one
		// origin.
		Labels: naming.ProjectSandboxLabels(
			creation.Key.Slug,
			creation.Key.Agent,
			creation.RepoSlug,
			info.Ref,
		),
		Mounts:       mountConfigs,
		Secrets:      creation.Env.Secrets,
		Env:          vmEnv,
		Workdir:      defaultTargetDir,
		CPUs:         cpus,
		MaxCPUs:      hostCPUs,
		MemoryMiB:    effectiveMemoryMiB,
		MaxMemoryMiB: BootMaxMemoryMiB(),
		Detached:     true,
		IdleTimeout:  idleTimeout,
		MaxDuration:  opts.MaxLifetime,
		NestedVirt:   opts.NestedVirt,
		Ports:        ports.PublishBindings(opts.ServeOnly, opts.ServeHostPort, opts.Ports),
		Network:      networkSpec,
	}
	if opts.DiskSize != "" {
		spec.RootDiskMiB = options.ParseMemory(opts.DiskSize)
	}
	sb, err := creation.Client.CreateSandbox(ctx, name, spec)
	if msb.IsSandboxAlreadyExists(err) {
		// Never replace or adopt it: it is not the VM this run checked for
		// (specs/identity/sandbox-identity.md).
		err = fmt.Errorf(
			"project VM %q appeared after it was checked for; rerun to attach to it: %w",
			name,
			err,
		)
	}
	if err != nil {
		spin.StopError(err)
		return nil, fmt.Errorf("create sandbox: %w", err)
	}
	spin.Stop()
	creation.UI.Infof("created new project VM: %s", name)
	return sb, nil
}

// tmpMountPath is the mount point used for the sandbox tmpfs.
const tmpMountPath = mounts.TmpMountPath

// workspaceHostPermissions propagates guest rwx bits onto the real host
// /workspace inodes. The microsandbox default ("private") keeps guest chmod
// virtualized, so an in-VM git write drops the host file's exec bit while the
// guest still reports the tree clean. Mirror keeps host git working trees in
// sync; setuid/setgid and uid/gid are never propagated.
const workspaceHostPermissions = msb.HostPermissionsMirror

func buildMounts(
	homeVol, repoPath string,
	tmpSizeMiB, workspaceQuotaMiB uint32,
	extra mounts.Mounts,
) map[string]msb.MountConfig {
	built := map[string]msb.MountConfig{
		mounts.VMHomeDir: msb.Mount.Named(homeVol, msb.MountOptions{}),
		defaultTargetDir: msb.Mount.Bind(repoPath, msb.MountOptions{
			QuotaMiB:        workspaceQuotaMiB,
			HostPermissions: workspaceHostPermissions,
		}),
		tmpMountPath: msb.Mount.Tmpfs(msb.TmpfsOptions{
			SizeMiB:  tmpSizeMiB,
			Readonly: false,
			Noexec:   false,
			Nosuid:   false,
			Nodev:    false,
		}),
	}
	for target, mount := range extra {
		built[target] = msb.Mount.Bind(mount.Source, msb.MountOptions{Readonly: mount.Readonly})
	}
	return built
}
