// Package prepare runs the stages of a run/shell that ready the project VM,
// resolve-identity through setup-sandbox (specs/vm/lifecycle.md): it decides the
// agent version, the home volume and the VM reconfiguration, and calls the
// capabilities in package vm to act on those decisions. PreviewSandbox is the
// read-only --dry-run variant of the same stages.
package prepare

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/docslink"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/hostenv"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/interceptconflict"
	"github.com/inoio/agents-sandbox/internal/sandbox/keepalive"
	"github.com/inoio/agents-sandbox/internal/sandbox/learn"
	"github.com/inoio/agents-sandbox/internal/sandbox/lifecycle"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/ports"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/runtimemigration"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretbinding"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/sandbox/volume"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// Session is a prepared, ready-to-attach sandbox: the VM, its name, and the
// agent attach target.
type Session struct {
	// Sandbox is the underlying sandbox VM handle; nil when the VM was not
	// created (e.g. --dry-run-vm).
	Sandbox msb.Sandbox
	// Target is the agent attach target directory.
	Target string
	// GuestCWD is the guest directory the agent should start in, derived from
	// where the session was launched relative to the workspace bind root.
	GuestCWD string
	// ServeHostPort is the published host port the agent server is reachable at
	// in serve-only mode (0 when not serving).
	ServeHostPort int
	// ServePortDeferred reports whether the kept VM has no reachable serve-only
	// binding (it publishes none, or its config could not be read), so the agent
	// server is unreachable until the VM is recreated.
	ServePortDeferred bool
	// Key is the state key the session was prepared with.
	Key state.Key
	// HomeVolume is the name of the home volume mounted at /home/dev.
	HomeVolume string
	// ImageDigest is the content identity of the runner image the connected VM
	// runs; empty when that image cannot be identified so an image-keyed cache is
	// bypassed rather than keyed on a digest the VM does not run.
	ImageDigest string
	// AppliedLimits are the resource limits the run applied.
	AppliedLimits AppliedLimits
	// Resizer is the connected sandbox as a live-resize driver; nil when live
	// resizes are unsupported, disabling auto-grow rather than failing.
	Resizer msb.SandboxResizer
	// BootMaxMemoryMiB is the live VM's creation-time memory ceiling.
	BootMaxMemoryMiB uint32
	// OfferBootMaxMemoryMiB is the ceiling a post-session repair offer may
	// suggest a raise to.
	OfferBootMaxMemoryMiB uint32
	// LauncherHomeFiles is what this run provisioned into the home before any
	// edit the agent makes, by VM absolute path.
	LauncherHomeFiles map[string][]byte
	// HomeProvisioned is false when this run did not provision the home
	// completely, so LauncherHomeFiles is not what it holds.
	HomeProvisioned bool
	// UnappliedHomeFiles are the home files, by VM path, changed or removed on
	// the host since the VM started, which it does not hold as the host has them.
	UnappliedHomeFiles []string
	// ProvisioningGeneration is the key's provisioning generation this run's
	// provisioning advanced to (learn.GuardProvisioning); 0 without one.
	ProvisioningGeneration uint64
	// StartupKeepAlive stops the VM keeper started by ensure-vm; nil without a
	// VM or once released.
	StartupKeepAlive func() error
}

// startStartupKeepAlive starts the startup VM keeper; a seam so tests can
// observe and fail the hold.
var startStartupKeepAlive = keepalive.Start

// ReleaseStartupKeepAlive stops the startup keeper at the session handoff
// point. The first call stops the keeper and returns its last touch error;
// subsequent calls are no-ops.
func (s *Session) ReleaseStartupKeepAlive() error {
	stop := s.StartupKeepAlive
	s.StartupKeepAlive = nil
	if stop == nil {
		return nil
	}
	return stop()
}

// Cleanup releases the startup keeper and detaches the sandbox handle. It is a
// no-op when the session has no keeper or sandbox.
func (s *Session) Cleanup() {
	_ = s.ReleaseStartupKeepAlive()
	if s.Sandbox != nil {
		_ = s.Sandbox.Detach(context.Background())
	}
}

// AppliedLimits are the resource-limit settings a prepared run applied,
// including raises the user accepted while planning. The post-attach offers
// build on these rather than the CLI-resolved values a same-run raise
// supersedes (specs/resources/resource-limit-proposal.md).
type AppliedLimits struct {
	Memory         string
	DiskSize       string
	WorkspaceQuota string
	TmpSize        string
	// AutogrowEnabled is the memory auto-grow switch the run applies, including
	// an enable accepted while planning.
	AutogrowEnabled bool
	// AutogrowMax is the explicit memory-autogrow.max ceiling the run applies,
	// including a ceiling raise accepted while planning.
	AutogrowMax string
}

// appliedLimitsOf copies the string-only limit values out of a plan's
// plannedLimits. The session stores those rather than the plan's limits so its
// boxed value does not reach options.RunOptions (and so *lifecycle.Trace) by
// reflection, which would mark Trace's exported methods live for the deadcode
// gate.
func appliedLimitsOf(limits plannedLimits) AppliedLimits {
	return AppliedLimits{
		Memory:          limits.memory,
		DiskSize:        limits.diskSize,
		WorkspaceQuota:  limits.workspaceQuota,
		TmpSize:         limits.tmpSize,
		AutogrowEnabled: limits.autogrowEnabled,
		AutogrowMax:     limits.autogrowMax,
	}
}

// offerRuntimeHomeMigration is the session-start hook for the opt-in legacy
// home-volume copy: the production default a test overrides through
// options.Seams.RuntimeHomeMigrationOffer. Production always uses
// runtimemigration.Offer.
var offerRuntimeHomeMigration = runtimemigration.Offer

// runtimeHomeMigrationOffer returns the offer to use for this run: the injected
// seam when a test set one, else runtimemigration.Offer.
func runtimeHomeMigrationOffer(seams options.Seams) func(context.Context, msb.Client, runtimemigration.UI) error {
	if seam := seams.RuntimeHomeMigrationOffer; seam != nil {
		return func(ctx context.Context, client msb.Client, ui runtimemigration.UI) error {
			return seam(ctx, client, ui)
		}
	}
	return offerRuntimeHomeMigration
}

// UI is the role set preparing a sandbox needs: level logging, interactive
// prompts, progress spinners, and the raw streams startup hooks write to.
type UI interface {
	termio.Logger
	termio.Prompter
	termio.SpinnerFactory
	termio.Streams
}

// promptUI is the role set a prepare step needs when it logs and prompts.
type promptUI interface {
	termio.Logger
	termio.Prompter
}

// opsUI is the role set a prepare step needs when it logs and spins.
type opsUI interface {
	termio.Logger
	termio.SpinnerFactory
}

// homeUI is the role set the home-volume and runner-image decision flows need:
// logging, spinners, and interactive prompting.
type homeUI interface {
	opsUI
	termio.Prompter
}

// PrepareSandbox builds (or reuses) the project VM, provisions config, and
// returns a ready-to-attach Session. It is the setup half of a run:
// Run and Shell in the session package call it and then attach to the result.
//
// Its body is the ordered list of the vm-owned lifecycle stages
// (specs/vm/lifecycle.md, resolve-identity through setup-sandbox), run by one loop
// that records each stage into opts.Trace. Each stage calls one step with the
// values it reads and keeps the values it produces for the stages after it; the
// locals below are that hand-off, not a state the steps reach into.
//
// skipVM prepares everything except the VM lifecycle (the --dry-run-vm
// contract), leaving Session.Sandbox nil. A --dry-run preview never reaches
// here: session.Run and session.Shell render the preview and return before this
// call, so the hub has no preview mode of its own. A secret file the home stage
// would refuse stops the run before any image or state work.
func PrepareSandbox(
	ctx context.Context,
	opts options.RunOptions,
	skipVM bool,
	ui UI,
) (*Session, error) {
	client, dclient, paths := msb.Get(), docker.Get(), configpaths.Get()
	if err := envsecret.ValidateSecretFiles(configpaths.ConfigScopesWithGroups(paths, opts.ConfigSlug)); err != nil {
		return nil, err
	}
	var (
		session               sessionIdentity
		version               versionDecision
		decision              imageDecision
		home                  preparedHome
		assessment            reconfigAssessment
		plan                  reconfigPlan
		sb                    msb.Sandbox
		boot                  vm.VMBoot
		sandboxTarget         string
		generation            uint64
		provisionOutcome      reprovision.ProvisionOutcome
		startupKeepAlive      func() error
		releaseBackgroundLock func()
		err                   error
	)
	defer func() { stopPrepareKeepAlive(startupKeepAlive, ui) }()
	stages := []lifecycle.Stage{
		{ID: lifecycle.ResolveIdentity, Run: func() error {
			session, err = resolveIdentityStage(ctx, opts, ui)
			return err
		}},
		{ID: lifecycle.ResolveVersion, Run: func() error {
			version, err = resolveVersionStage(ctx, dclient, session, skipVM, opts, ui)
			return err
		}},
		{ID: lifecycle.PlanImage, Run: func() error {
			decision, err = planImageStage(ctx, dclient, paths, session, version, skipVM, opts, ui)
			if err != nil {
				return err
			}
			reconcileSupersededPendingImage(session.key, decision.Plan.DockerfileID, decision.Plan.Current, skipVM, ui)
			return nil
		}},
		{ID: lifecycle.EnsureHome, Run: func() error {
			home, err = ensureHomeForRun(ctx, client, dclient, session, &decision, skipVM, opts, ui)
			return err
		}},
		{ID: lifecycle.ResolveImageDisposition, Run: func() error {
			assessment, releaseBackgroundLock, err = resolveImageDispositionStage(
				ctx, paths, dclient, session, version, &decision, home, skipVM, opts, ui,
			)
			return err
		}},
		{ID: lifecycle.EnsureImage, Run: func() error {
			return ensureImageStage(
				ctx, client, dclient, session, &decision, &assessment, &home, skipVM, opts, ui,
			)
		}},
		{ID: lifecycle.PlanReconfig, Run: func() error {
			plan, err = planReconfigFromAssessment(
				ctx, paths, session, decision.RunInfo, home, assessment, skipVM, ui,
			)
			return err
		}},
		{ID: lifecycle.EnsureVM, Run: func() error {
			// All project inputs have been read; a changed approval must not reach the VM.
			if violation := projectguard.Violation(); violation != nil {
				return violation
			}
			sb, boot, startupKeepAlive, err = ensureVMStageWithKeepAlive(
				ctx, session, decision.RunInfo, home, &plan, skipVM, opts, ui,
			)
			return err
		}},
		{ID: lifecycle.SetupSandbox, Run: func() error {
			sandboxTarget, generation, provisionOutcome, err = setupSandboxStage(
				ctx, session, sb, boot, plan, decision.RunInfo, opts, ui,
			)
			return err
		}},
	}
	if err := lifecycle.Run(opts.Trace, stages); err != nil {
		if releaseBackgroundLock != nil {
			releaseBackgroundLock()
		}
		return nil, err
	}
	releaseBackgroundLock = nil
	retireSupersededReview(session.key, home.homeState.Learn, plan, boot, skipVM, ui)

	imageDigest := connectedImageDigest(
		decision.RunInfo.Digest, home.homeState.ImageDigest, plan.connectedImageRef, boot,
	)
	prepared := newSession(sb, session, sandboxTarget, imageDigest, plan, boot, provisionOutcome)
	prepared.ProvisioningGeneration = generation
	prepared.StartupKeepAlive = startupKeepAlive
	startupKeepAlive = nil
	return prepared, nil
}

func retireSupersededReview(
	key state.Key, review *state.LearnSession, plan reconfigPlan, boot vm.VMBoot, skipVM bool, ui termio.Logger,
) {
	if skipVM || review == nil || review.HomeVolume == plan.homeVolume {
		return
	}
	if boot != vm.VMBootCreated {
		// A kept VM may still mount the review's home. Use the mount from the
		// same handle the run connected to, or defer when that is unknown.
		if plan.decision.Recreate || plan.existingVM == nil {
			return
		}
		liveMounts, err := plan.existingVM.ConfigMounts()
		if err != nil || liveMounts[mounts.VMHomeDir].Named != plan.homeVolume {
			return
		}
	}
	retired, err := learn.RetireSupersededSession(key, plan.homeVolume, *review)
	if err != nil {
		ui.Warnf("retiring the learning session for the previous home failed: %v", err)
	} else if retired {
		ui.Infof("The pending learning session belongs to a different home volume; discarded its record.")
	}
}

// ensureVMStageWithKeepAlive runs ensure-vm, clears an adopted pending-image
// marker, and, when it yields a VM, starts the startup keeper before
// setup-sandbox runs.
func ensureVMStageWithKeepAlive(
	ctx context.Context,
	session sessionIdentity,
	imageInfo image.ImageInfo,
	home preparedHome,
	plan *reconfigPlan,
	skipVM bool,
	opts options.RunOptions,
	ui opsUI,
) (msb.Sandbox, vm.VMBoot, func() error, error) {
	if err := markHostCopy(session.key, skipVM, opts); err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="VMBootConnected is the vm.VMBoot zero value"
		return nil, vm.VMBootConnected, nil, err
	}
	sb, boot, err := ensureVMStage(ctx, session, imageInfo, home, plan, skipVM, opts, ui)
	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="ensureVMStage returns a nil sandbox and the zero-value vm.VMBootConnected on every error (EnsureProjectVM returns both on error), so RETURN_ZERO of either is the identical value"
		return sb, boot, nil, err
	}
	// A switch-off run can settle the marker between this run's early clear and
	// its VM lock acquisition; re-clear it before setup copies host config.
	if err = markHostCopy(session.key, skipVM, opts); err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="PrepareSandbox aborts this stage and returns nil with the error, so it discards sb and boot"
		return sb, boot, nil, err
	}
	clearAdoptedPendingImage(session.key, imageInfo, boot, skipVM, ui)
	var stop func() error
	if sb != nil {
		stop, err = startStartupKeepAlive(ctx, sb, opts.IdleTimeout)
		if err != nil {
			// gomutants:disable-next-line RETURN_ZERO reason="PrepareSandbox's ensure-vm stage discards the returned sandbox and boot on error (lifecycle.Run aborts and PrepareSandbox returns nil, err), so RETURN_ZERO changes no observable value"
			return sb, boot, nil, fmt.Errorf("hold project VM %q alive: %w", vm.ProjectVMName(session.key), err)
		}
	}
	return sb, boot, stop, nil
}

// stopPrepareKeepAlive stops the startup keeper and reports its last touch
// failure at Verbose.
func stopPrepareKeepAlive(stop func() error, ui termio.Logger) {
	if stop == nil {
		return
	}
	if err := stop(); err != nil {
		ui.Verbosef("vm keepalive touch failed: %v", err)
	}
}

// connectedImageDigest returns the runner-image digest the VM this session
// connects to actually runs. A VM this run created or recreated (VMBootCreated)
// runs the planned image. A kept existing VM runs the image its content-addressed
// reference names: the planned digest when that reference matches it, otherwise
// the recorded digest when the reference matches that. When neither digest
// matches the live reference — including a kept VM whose record is stale after
// an interrupted image switch — the digest is unknown (empty), so image-keyed
// caches are bypassed rather than keyed on an image the VM does not run.
func connectedImageDigest(
	plannedDigest, recordedDigest, liveImageRef string,
	boot vm.VMBoot,
) string {
	if boot == vm.VMBootCreated {
		return plannedDigest
	}
	switch {
	case image.MatchesContentID(liveImageRef, plannedDigest):
		return plannedDigest
	case image.MatchesContentID(liveImageRef, recordedDigest):
		return recordedDigest
	default:
		return ""
	}
}

// newSession builds the prepared session from the stages' outputs. The limits
// are the plan's, which include raises accepted while planning, so the
// post-attach offers can build on the applied values (Session.AppliedLimits).
func newSession(
	sb msb.Sandbox,
	session sessionIdentity,
	sandboxTarget, imageDigest string,
	plan reconfigPlan,
	boot vm.VMBoot,
	provisionOutcome reprovision.ProvisionOutcome,
) *Session {
	resizer, _ := sb.(msb.SandboxResizer)
	bootMaxMemoryMiB := plan.bootMaxMemoryMiB
	if boot == vm.VMBootCreated {
		// gomutants:disable-next-line INTEGER_INCREMENT reason="the created VM maximum is a whole number of GiB (a multiple of 1024 MiB), so >0 and >1 agree on every value"
		if createdMax := vm.BootMaxMemoryMiB(); createdMax > 0 {
			bootMaxMemoryMiB = createdMax
		}
	}
	if bootMaxMemoryMiB == 0 {
		bootMaxMemoryMiB = vm.BootMaxMemoryMiB()
	}
	// A kept VM's repair offer may suggest a raise above its creation maximum
	// when the host has since gained RAM: the next launch's recreate would honour
	// it. A VM created or recreated in this run is capped at its real maximum.
	offerBootMaxMemoryMiB := bootMaxMemoryMiB
	if boot != vm.VMBootCreated {
		// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="at equality the branch returns hostMax and the fall-through returns the same offerBootMaxMemoryMiB, so > and >= agree"
		if hostMax := vm.BootMaxMemoryMiB(); hostMax > offerBootMaxMemoryMiB {
			offerBootMaxMemoryMiB = hostMax
		}
	}
	homeVolume := plan.homeVolume
	if boot != vm.VMBootCreated && plan.keptHomeVolume != "" {
		homeVolume = plan.keptHomeVolume
	}
	return &Session{
		Sandbox:               sb,
		Target:                sandboxTarget,
		GuestCWD:              session.guestCWD,
		ServeHostPort:         plan.serveHostPort,
		ServePortDeferred:     plan.decision.ServePortDeferred,
		Key:                   session.key,
		HomeVolume:            homeVolume,
		ImageDigest:           imageDigest,
		AppliedLimits:         appliedLimitsOf(plan.limits),
		Resizer:               resizer,
		BootMaxMemoryMiB:      bootMaxMemoryMiB,
		OfferBootMaxMemoryMiB: offerBootMaxMemoryMiB,
		LauncherHomeFiles:     provisionOutcome.LauncherHomeFiles,
		HomeProvisioned:       provisionOutcome.HomeProvisioned,
		UnappliedHomeFiles:    provisionOutcome.UnappliedHomeFiles,
		// Set by PrepareSandbox from the setup and ensure-vm stages.
		ProvisioningGeneration: 0, // gomutants:disable INTEGER_INCREMENT reason="PrepareSandbox sets the generation its provisioning returned"
		StartupKeepAlive:       nil,
	}
}

// sessionIdentity is what resolve-identity hands to the later stages: the
// workspace directory, the resolved agent capabilities, the resolved identity
// and the effective key.
type sessionIdentity struct {
	cwd      string
	guestCWD string
	agent    agent.Resolved
	identity git.Identity
	key      state.Key
	// mounts are the configured mounts, passed explicitly to later stages.
	mounts mounts.Mounts
	// configFiles is the provisioning config loaded by resolve-identity when a
	// configured bind mount exists, so a write conflict aborts before any state
	// or VM work and does not reload the config later.
	configFiles *reprovision.ConfigFiles
}

// loadConfigFilesForMountCheck loads the provisioning config and rejects writes
// under a configured bind mount before any state or VM work.
func loadConfigFilesForMountCheck(
	a agent.Resolved, opts options.RunOptions, configured mounts.Mounts, ui termio.Logger,
) (*reprovision.ConfigFiles, error) {
	configFiles, err := reprovision.LoadConfigFiles(a, opts.ConfigSlug, ui, opts.ProvisionsHostConfig())
	if err != nil {
		return nil, err
	}
	if err := reprovision.ValidateMountWrites(configFiles, configured); err != nil {
		return nil, err
	}
	return configFiles, nil
}

// RefuseOutsideWorktree refuses a linked worktree outside its checkout: its
// shared git dir lies outside the /workspace bind, and mounting that git dir
// into the VM read-write would expose the checkout's hooks, config, and refs
// inside the sandbox and could shadow guest paths. The error points at the
// contained bare-checkout layout instead.
func RefuseOutsideWorktree(identity git.Identity) error {
	if !identity.OutsideWorktree {
		return nil
	}
	return fmt.Errorf(
		"worktree %q is outside its checkout %q: agents-sandbox refuses to run an outside worktree; "+
			"keep worktrees inside the checkout or use the bare-worktree layout: %s",
		identity.WorktreeRoot,
		identity.CheckoutRoot,
		docslink.PageURL("recipes/bare-worktrees"),
	)
}

// resolveIdentityStage is the resolve-identity stage: it resolves the physical
// workspace directory, the agent and the workspace identity, and derives the
// effective key and the guest start directory.
func resolveIdentityStage(
	ctx context.Context, opts options.RunOptions, ui termio.Logger,
) (sessionIdentity, error) {
	if opts.ResolvedAgent.Profile == nil {
		return sessionIdentity{}, fmt.Errorf("unknown agent %q", opts.Agent)
	}
	cwd, err := resolveWorkspaceDir()
	if err != nil {
		return sessionIdentity{}, err
	}
	identity, err := git.ResolveIdentity(cwd)
	if err != nil {
		return sessionIdentity{}, err
	}
	if err = RefuseOutsideWorktree(identity); err != nil {
		return sessionIdentity{}, err
	}
	if guardErr := checkAssessedWorkspaceBind(opts, identity); guardErr != nil {
		return sessionIdentity{}, guardErr
	}
	key := state.Key{Slug: identity.CheckoutSlug, Agent: opts.ResolvedAgent.Profile.Name()}
	if reservationErr := learn.VerifySetupReservation(ctx, key); reservationErr != nil {
		return sessionIdentity{}, reservationErr
	}
	session := sessionIdentity{
		cwd:         cwd,
		guestCWD:    guestWorkspacePath(identity.BindRoot, cwd),
		agent:       opts.ResolvedAgent,
		identity:    identity,
		key:         key,
		mounts:      opts.Mounts,
		configFiles: nil,
	}
	if len(opts.Mounts) > 0 {
		session.configFiles, err = loadConfigFilesForMountCheck(session.agent, opts, opts.Mounts, ui)
		if err != nil {
			return sessionIdentity{}, err
		}
	}
	return session, nil
}

// checkAssessedWorkspaceBind refuses a re-resolved workspace bind whose bind
// root differs from what the CLI preflight assessed under
// workspace.on-sensitive-bind, so a .git edit during runtime preparation cannot
// mount an unassessed host path.
func checkAssessedWorkspaceBind(opts options.RunOptions, identity git.Identity) error {
	assessed := opts.WorkspaceBind
	if assessed == nil {
		return nil
	}
	if identity.BindRoot == assessed.BindRoot {
		return nil
	}
	return fmt.Errorf(
		"workspace bind changed during startup (%s was assessed for /workspace <- %s, "+
			"but it now resolves to %s); refusing to mount an unassessed host path, rerun the command",
		viperconfig.KeyWorkspaceOnSensitiveBind,
		termio.EscapeControl(assessed.BindRoot),
		termio.EscapeControl(identity.BindRoot),
	)
}

// versionDecision is what resolve-version hands to the later stages: the
// release to build, whether it is user-provided, and an available agent-upgrade
// candidate that resolve-image-disposition may offer or build.
type versionDecision struct {
	buildVersion string
	userProvided bool
	upgrade      *agentUpgrade
}

// resolveVersionStage is the resolve-version stage. It resolves the agent
// version without prompting, returning an available upgrade candidate for the
// image-decision stages.
func resolveVersionStage(
	ctx context.Context,
	dclient docker.Client,
	session sessionIdentity,
	skipVM bool,
	opts options.RunOptions,
	ui promptUI,
) (versionDecision, error) {
	return resolveBuildVersion(
		ctx,
		dclient,
		session.key,
		session.agent,
		skipVM,
		ui,
		opts,
	)
}

// planRunnerImage computes the runner-image plan for agentVersion without
// building it. Planning with an explicit version performs no network lookup.
func planRunnerImage(
	ctx context.Context,
	dclient docker.Client,
	paths configpaths.ConfigPaths,
	session sessionIdentity,
	opts options.RunOptions,
	agentVersion string,
	userProvided bool,
	ui termio.Logger,
) (image.ImagePlan, error) {
	return image.PlanImage(
		ctx,
		dclient,
		session.agent.Profile,
		image.ReadProjectDockerfile(paths),
		session.key.Slug,
		buildOptions(opts, agentVersion, opts.Rebuild, userProvided, session.identity.BindRoot),
		ui,
	)
}

// planImageStage is the plan-image stage: it computes the runner image plan
// without building when a current image exists, and materializes the target
// immediately when no current image is present. When a current image is absent
// and an upgrade candidate exists, it resolves the mandatory version choice
// (build the upgrade target now vs build the current version now and mark the
// upgrade offered) before materializing; --dry-run-vm treats the choice as
// non-interactive. The returned RunInfo is the image this run starts with: the
// current image when a deferral may keep it, or the freshly built target.
func planImageStage(
	ctx context.Context,
	dclient docker.Client,
	paths configpaths.ConfigPaths,
	session sessionIdentity,
	version versionDecision,
	skipVM bool,
	opts options.RunOptions,
	ui homeUI,
) (imageDecision, error) {
	image.WarnIgnoredProjectConfig(paths, ui)
	fail := func(err error) (imageDecision, error) {
		//exhaustruct:ignore // every field is its zero value on an error return
		// gomutants:disable-next-line RETURN_ZERO reason="imageDecision{} is already the zero value, identical to a fresh zero value"
		return imageDecision{}, fmt.Errorf("ensuring image failed: %w", err)
	}
	plan, err := planRunnerImage(
		ctx, dclient, paths, session, opts, version.buildVersion, version.userProvided, ui,
	)
	if err != nil {
		return fail(err)
	}
	if err := rejectGuestHelperlessNoRebuild(plan, opts); err != nil {
		return fail(err)
	}
	decision := imageDecision{
		Plan:           plan,
		RunInfo:        plan.Current,
		Materialized:   false,
		Disposition:    imageDispositionNow,
		OfferedVersion: "",
	}
	if plan.HasCurrent {
		return decision, nil
	}
	if version.upgrade != nil {
		chosenPlan, offeredVersion, chooseErr := chooseAbsentImageUpgradePlan(
			ctx, dclient, paths, session, version, plan, skipVM, opts, ui,
		)
		if chooseErr != nil {
			return imageDecision{}, chooseErr
		}
		plan = chosenPlan
		decision.Plan = plan
		decision.OfferedVersion = offeredVersion
	}
	if _, err := buildPlannedImage(ctx, dclient, &decision, ui); err != nil {
		return imageDecision{}, err
	}
	return decision, nil
}

// chooseAbsentImageUpgradePlan resolves the mandatory build version when no
// current image exists and an upgrade is available. A non-interactive run —
// including --dry-run-vm — logs the availability and builds the current
// version. An interactive run offers the upgrade target now or the current
// version now with the target marked offered; the caller persists the mark
// once the image and home are settled.
func chooseAbsentImageUpgradePlan(
	ctx context.Context,
	dclient docker.Client,
	paths configpaths.ConfigPaths,
	session sessionIdentity,
	version versionDecision,
	currentPlan image.ImagePlan,
	skipVM bool,
	opts options.RunOptions,
	ui homeUI,
) (image.ImagePlan, string, error) {
	if skipVM || !ui.IsInteractive() {
		logAvailableAgentUpgrade(ui, session.agent.Profile.Name(), version.upgrade)
		return currentPlan, "", nil
	}
	answer, err := promptImageRebuild(ui, rebuildPromptOptions{
		reasons:         currentPlan.Reasons,
		upgrade:         version.upgrade,
		agentName:       session.agent.Profile.Name(),
		allowBackground: false,
		allowSkip:       false,
	})
	if err != nil {
		return image.ImagePlan{}, "", err
	}
	if answer.markOffered {
		return currentPlan, version.upgrade.target, nil
	}
	targetPlan, err := planRunnerImage(
		ctx, dclient, paths, session, opts, version.upgrade.target, version.userProvided, ui,
	)
	if err != nil {
		return image.ImagePlan{}, "", fmt.Errorf("ensuring image failed: %w", err)
	}
	return targetPlan, "", nil
}

// ensureImageStage runs the ensure-image stage: it materializes the chosen
// image target, commits a deferred fresh home from that image, persists an
// explicit don't-offer mark once the image and home are settled, and settles
// the question of an earlier host copy on the home volume. skipVM never writes
// the offered mark or asks.
func ensureImageStage(
	ctx context.Context,
	client msb.Client,
	dclient docker.Client,
	session sessionIdentity,
	decision *imageDecision,
	assessment *reconfigAssessment,
	home *preparedHome,
	skipVM bool,
	opts options.RunOptions,
	ui homeUI,
) error {
	if err := materializeImageDecision(ctx, dclient, session, decision, *assessment, home, skipVM, ui); err != nil {
		return err
	}
	if err := commitPendingFreshHome(ctx, client, session.key, decision.RunInfo, home, ui); err != nil {
		return err
	}
	if skipVM {
		return nil
	}
	persistOfferedVersion(session.key, decision.OfferedVersion, ui)
	if opts.ProvisionsHostConfig() {
		return nil
	}
	return settleHostCopy(ctx, dclient, session.key, decision.RunInfo, home, &assessment.live, ui)
}

// settleHostCopy, for a run that copies no host config, offers to replace a home
// volume that may still hold an earlier copy. A replacement or partial VM removal
// invalidates the live VM facts read before the offer.
func settleHostCopy(
	ctx context.Context,
	dclient docker.Client,
	k state.Key,
	imageInfo image.ImageInfo,
	home *preparedHome,
	live *liveProjectVM,
	ui homeUI,
) error {
	offer, err := volume.OfferHomeWithoutHostCopy(ctx, dclient, k, imageInfo, ui)
	if offer.Replaced {
		*live = liveProjectVM{}
	}
	if !offer.Replaced {
		return err
	}
	replacement, err := state.ReadState(k)
	if err != nil {
		return fmt.Errorf("read the new home volume: %w", err)
	}
	home.homeVolume = replacement.HomeVolume
	home.homeState = *replacement
	return nil
}

// markHostCopy records that the home volume may hold a host copy, for a run that
// copies host config. It runs before a recreate's home action (the second call
// after ensure-vm covers the volume that action installed) so no volume this run
// provisions is left recorded as never having had a host copy.
func markHostCopy(k state.Key, skipVM bool, opts options.RunOptions) error {
	if skipVM || !opts.ProvisionsHostConfig() {
		return nil
	}
	return volume.ForgetHostCopyAnswer(k)
}

// materializeImageDecision is the ensure-image stage: it materializes the
// planned target when the disposition is now (the absent-image case was already
// materialized by plan-image), records the final image's agent version for an
// existing or recovered home, and otherwise keeps the current image. For a
// deferred fresh home, commitPendingFreshHome records the volume and agent
// version. It logs the image the run uses.
func materializeImageDecision(
	ctx context.Context,
	dclient docker.Client,
	session sessionIdentity,
	decision *imageDecision,
	assessment reconfigAssessment,
	home *preparedHome,
	skipVM bool,
	ui homeUI,
) error {
	if decision.Disposition != imageDispositionNow ||
		decision.Materialized || !decision.Plan.NeedsBuild {
		finishNoBuildImageDecision(session, decision, assessment, home, skipVM, ui)
		ui.Verbosef("Using image '%s' (digest=%s)", decision.RunInfo.Ref, decision.RunInfo.Digest)
		return nil
	}
	info, err := buildPlannedImage(ctx, dclient, decision, ui)
	if err != nil {
		return err
	}
	recordImageUse(session.key, info, home, assessment, skipVM, ui)
	ui.Verbosef("Using image '%s' (digest=%s)", decision.RunInfo.Ref, decision.RunInfo.Digest)
	return nil
}

// finishNoBuildImageDecision records the reuse/alignment writes for the
// early-return branch of materializeImageDecision.
func finishNoBuildImageDecision(
	session sessionIdentity,
	decision *imageDecision,
	assessment reconfigAssessment,
	home *preparedHome,
	skipVM bool,
	ui homeUI,
) {
	dispositionNow := decision.Disposition == imageDispositionNow && !decision.Plan.NeedsBuild
	if dispositionNow && !decision.Materialized {
		image.LogReuseDecision(ui, decision.Plan)
	}
	if dispositionNow {
		recordImageUse(session.key, decision.RunInfo, home, assessment, skipVM, ui)
	}
}

// buildPlannedImage builds decision.Plan through BuildImage and updates the
// decision to the materialized target. The fresh-home path calls it from
// ensure-image before commitPendingFreshHome copies the image's /home/dev, so a
// new volume never prefills from a stale image that this run then replaces.
func buildPlannedImage(
	ctx context.Context,
	dclient docker.Client,
	decision *imageDecision,
	ui homeUI,
) (image.ImageInfo, error) {
	info, err := image.BuildImage(ctx, dclient, decision.Plan, ui)
	if err != nil {
		return image.ImageInfo{}, fmt.Errorf("ensuring image failed: %w", err)
	}
	decision.RunInfo = info
	decision.Materialized = true
	decision.Plan.Current = info
	decision.Plan.HasCurrent = true
	decision.Plan.NeedsBuild = false
	decision.Plan.Reasons = nil
	return info, nil
}

// recordImageUse records the agent version of the image this run uses and
// aligns a fresh home state's digest to it when no live VM owns that home. A
// deferred fresh home (pendingHomeCreate) is skipped: commitPendingFreshHome
// writes its volume and agent version once the volume is prefilled from the
// final run image.
func recordImageUse(
	k state.Key,
	info image.ImageInfo,
	home *preparedHome,
	assessment reconfigAssessment,
	skipVM bool,
	ui termio.Logger,
) {
	if home.pendingHomeCreate {
		return
	}
	persistAgentVersion(k, info.AgentVersion, ui)
	if !skipVM && home.freshState && assessment.live.handle == nil {
		alignFreshHomeImage(k, info.Digest, home, ui)
	}
}

// alignFreshHomeImage aligns a vmless home state to the final run image so a
// state written from the pre-build current image does not trigger a spurious
// image-change recreate on the next run.
func alignFreshHomeImage(k state.Key, digest string, home *preparedHome, ui termio.Logger) {
	if digest == "" || home.homeState.ImageDigest == digest {
		return
	}
	if err := state.WithHomeState(k, func(hs *state.HomeState, exists bool) (bool, error) {
		if !exists || hs.ImageDigest == digest {
			return false, nil
		}
		hs.ImageDigest = digest
		return true, nil
	}); err != nil {
		ui.Warnf("could not update the home image digest: %v (continuing)", err)
		return
	}
	home.homeState.ImageDigest = digest
}

// preparedHome is what ensure-home hands to the later stages: the host
// env/secret files and their fingerprints (loaded once per startup), the msb
// client and volume manager, and the resolved home volume and its state.
type preparedHome struct {
	env          envsecret.EnvSecrets
	fingerprints state.Fingerprints
	client       msb.Client
	dclient      docker.Client
	volumes      *volume.Manager
	homeVolume   string
	homeState    state.HomeState
	// freshState reports that this run created or recovered the key's home
	// state rather than reusing an existing one.
	freshState bool
	// pendingHomeCreate reports that this run will create and prefill a fresh
	// home volume after ensure-image settles the final run image, so the prefill
	// copies that image's /home/dev. Until then homeVolume is empty and
	// homeState is a provisional snapshot used by assessment and disposition.
	pendingHomeCreate bool
	// pendingHomePlan is the plan resolved by ensure-home for the deferred fresh
	// home, committed after ensure-image settles the final run image instead of
	// resolving the home volume a second time.
	pendingHomePlan volume.HomeVolumePlan
}

// ensureHomeForRun runs the ensure-home stage. It plans the home volume once:
// for an existing or recovered home it commits that plan, while a fresh home
// returns a provisional fingerprint-seeded state so ensure-image creates and
// prefills the volume from the final run image after the disposition decides
// whether that image is built now or kept for a background rebuild.
func ensureHomeForRun(
	ctx context.Context,
	client msb.Client,
	dclient docker.Client,
	session sessionIdentity,
	decision *imageDecision,
	skipVM bool,
	opts options.RunOptions,
	ui homeUI,
) (preparedHome, error) {
	if skipVM {
		return ensureHomeStage(
			ctx, client, dclient, session.key, session.mounts, decision.RunInfo, skipVM, opts, ui,
		)
	}
	env, fingerprints, freshState, err := loadHomeInputs(ctx, session.key, opts, session.mounts, ui)
	if err != nil {
		return preparedHome{}, err
	}
	if err = runRuntimeHomeMigrationOffer(
		ctx, client, ui, runtimeHomeMigrationOffer(opts.Seams),
	); err != nil {
		return preparedHome{}, err
	}
	plan, err := volume.PlanHomeVolume(ctx, client, session.key, func() (string, error) {
		return liveHomeVolume(ctx, client, session.key, ui)
	})
	if err != nil {
		return preparedHome{}, fmt.Errorf("plan home volume: %w", err)
	}
	if plan.NeedsCreate() {
		homeState := fingerprints.Apply(
			state.NewHomeState("", decision.RunInfo.Digest),
		)
		return preparedHome{
			env:               env,
			fingerprints:      fingerprints,
			client:            client,
			dclient:           dclient,
			volumes:           volume.NewManager(dclient),
			homeVolume:        "",
			homeState:         homeState,
			freshState:        freshState,
			pendingHomeCreate: true,
			pendingHomePlan:   plan,
		}, nil
	}
	volumes := volume.NewManager(dclient)
	homeVolume, homeState, err := volumes.CommitHomeVolumePlan(
		ctx, client, session.key, decision.RunInfo, false, fingerprints, plan, ui,
	)
	if err != nil {
		return preparedHome{}, fmt.Errorf("volume setup failed: %w", err)
	}
	persistAgentVersion(session.key, decision.RunInfo.AgentVersion, ui)
	return preparedHome{
		env:               env,
		fingerprints:      fingerprints,
		client:            client,
		dclient:           dclient,
		volumes:           volumes,
		homeVolume:        homeVolume,
		homeState:         homeState,
		freshState:        freshState,
		pendingHomeCreate: false,
		pendingHomePlan:   volume.HomeVolumePlan{},
	}, nil
}

// commitPendingFreshHome creates and prefills a fresh home volume from the
// final run image after ensure-image has settled it. For reused/recovered homes
// it is a no-op.
func commitPendingFreshHome(
	ctx context.Context,
	client msb.Client,
	k state.Key,
	imageInfo image.ImageInfo,
	home *preparedHome,
	ui homeUI,
) error {
	if !home.pendingHomeCreate {
		return nil
	}
	volumes := home.volumes
	homeVolume, homeState, err := volumes.CommitHomeVolumePlan(
		ctx, client, k, imageInfo, false, home.fingerprints, home.pendingHomePlan, ui,
	)
	if err != nil {
		return fmt.Errorf("volume setup failed: %w", err)
	}
	home.volumes = volumes
	home.homeVolume = homeVolume
	home.homeState = homeState
	home.pendingHomeCreate = false
	persistAgentVersion(k, imageInfo.AgentVersion, ui)
	return nil
}

// ensureHomeStage is the ensure-home stage for --dry-run-vm: it loads the host
// env/secret files, resolves the home volume and, once state exists, records the
// baked agent version.
func ensureHomeStage(
	ctx context.Context,
	client msb.Client,
	dclient docker.Client,
	k state.Key,
	mounts mounts.Mounts,
	imageInfo image.ImageInfo,
	skipVM bool,
	opts options.RunOptions,
	ui homeUI,
) (preparedHome, error) {
	env, fingerprints, freshState, err := loadHomeInputs(ctx, k, opts, mounts, ui)
	if err != nil {
		return preparedHome{}, err
	}
	volumes, homeVolume, homeState, err := prepareHomeVolume(
		ctx,
		client,
		dclient,
		k,
		imageInfo,
		skipVM,
		fingerprints,
		ui,
		runtimeHomeMigrationOffer(opts.Seams),
	)
	if err != nil {
		return preparedHome{}, err
	}
	persistAgentVersion(k, imageInfo.AgentVersion, ui)
	return preparedHome{
		env:               env,
		fingerprints:      fingerprints,
		client:            client,
		dclient:           dclient,
		volumes:           volumes,
		homeVolume:        homeVolume,
		homeState:         homeState,
		freshState:        freshState,
		pendingHomeCreate: false,
		pendingHomePlan:   volume.HomeVolumePlan{},
	}, nil
}

// loadHomeInputs loads the host env/secret files once and reports whether the
// key's home state is absent or unreadable for this run.
func loadHomeInputs(
	ctx context.Context,
	k state.Key,
	opts options.RunOptions,
	configuredMounts mounts.Mounts,
	ui termio.Logger,
) (envsecret.EnvSecrets, state.Fingerprints, bool, error) {
	env, fingerprints, err := loadEnvFingerprints(ctx, opts, configuredMounts, ui)
	if err != nil {
		return envsecret.EnvSecrets{}, state.Fingerprints{}, false, err
	}
	if opts.SecretsLoaded != nil {
		opts.SecretsLoaded(env.Secrets)
	}
	_, stateReadErr := state.ReadState(k)
	freshState := errors.Is(stateReadErr, state.ErrStateNotFound) ||
		errors.Is(stateReadErr, state.ErrStateUnparsable)
	return env, fingerprints, freshState, nil
}

// reconfigPlan is what plan-reconfig hands to the later stages: the merged
// agent config files (loaded once per startup, shared with provisioning), the
// project VM the decision was read from, the reconfig decision, the home
// volume after its home action, and the resource limits the run applies.
type reconfigPlan struct {
	configFiles *reprovision.ConfigFiles
	existingVM  msb.SandboxHandle
	// connectedImageRef is the runner-image reference the existing VM was
	// created with (empty without one), which identifies the image it runs when
	// this run keeps it.
	connectedImageRef string
	decision          reconfigDecision
	// serveHostPort is the published host port the agent server is reachable at
	// in serve-only mode after resolving a free probe for a new VM (0 when not
	// serving).
	serveHostPort     int
	keptServeHostPort int
	// keptServePortDeferred is the serve-port deferral a kept VM needs when a
	// late client defers a planned recreate.
	keptServePortDeferred bool
	homeVolume            string
	// keptHomeVolume is the readable named home mount of an existing VM this
	// run kept (connected, started, or a deferred recreate), when it differs
	// from the persisted homeVolume. The returned session reports it so host
	// watchers follow the running VM's mount; homeVolume stays the persisted
	// value for state and learning-retirement decisions.
	keptHomeVolume string
	// limits are the run's resource limits, including raises accepted while
	// planning.
	limits plannedLimits
	// bootMaxMemoryMiB is the live VM's creation-time memory ceiling (0 when the
	// plan stage could not read it).
	bootMaxMemoryMiB uint32
	// pendingLiveModify is the durable pre-mutation record this launch owns
	// from its live apply, with the callback that commits the verified
	// fingerprint and clears it after setup's follow-up succeeds.
	pendingLiveModify *vm.LiveModifyPending
	// liveModifyBasis is the persisted-state snapshot the live-modify decision
	// was planned from. The live apply re-checks it under the exclusive project
	// lock and fails closed when another launch committed newer state meanwhile.
	liveModifyBasis liveModifyBasis
}

// plannedLimits are the resource-limit settings a run applies.
type plannedLimits struct {
	memory          string
	diskSize        string
	workspaceQuota  string
	tmpSize         string
	autogrowEnabled bool
	autogrowMax     string
}

func plannedLimitsOf(opts options.RunOptions) plannedLimits {
	return plannedLimits{
		memory:          opts.Memory,
		diskSize:        opts.DiskSize,
		workspaceQuota:  opts.WorkspaceQuota,
		tmpSize:         opts.TmpSize,
		autogrowEnabled: opts.MemoryAutogrowEnabled,
		autogrowMax:     opts.MemoryAutogrowMax,
	}
}

// reconfigAssessment is the reconfiguration work shared by eligibility and the
// final decision: the loaded config files, the live VM facts, and the run
// options after accepted memory/disk raise offers. It is computed once so the
// raise prompts run once and eligibility sees the final desired configuration.
type reconfigAssessment struct {
	configFiles *reprovision.ConfigFiles
	live        liveProjectVM
	opts        options.RunOptions
}

// assessReconfig loads the merged agent config, reads the live project VM, and
// offers the recorded resource-limit raises, returning the shared assessment.
func assessReconfig(
	ctx context.Context,
	paths configpaths.ConfigPaths,
	session sessionIdentity,
	home preparedHome,
	skipVM bool,
	opts options.RunOptions,
	ui homeUI,
) (reconfigAssessment, error) {
	// Reject the unexpressible `intercept-tls: off` + secrets combination here,
	// before any prompt or VM read: the runtime re-enables interception to
	// substitute secret placeholders, so a recreate cannot honour `off`, and the
	// user must not be prompted for one that will fail.
	if err := validateNetworkWithSecrets(paths, opts, home.env.Secrets); err != nil {
		return reconfigAssessment{}, err
	}
	configFiles := session.configFiles
	if configFiles == nil {
		var err error
		configFiles, err = reprovision.LoadConfigFiles(session.agent, opts.ConfigSlug, ui, opts.ProvisionsHostConfig())
		if err != nil {
			return reconfigAssessment{}, err
		}
	}
	bindMountTargets := mounts.MountTargets(session.mounts)
	configFiles.BindMounts = session.mounts
	reprovision.WarnUnprovisionedDependencies(
		session.agent, configFiles, bindMountTargets, opts.ProvisionsHostConfig(), ui,
	)
	live, err := readLiveProjectVM(ctx, home.client, session.key, configFiles.ComparedPaths(), ui)
	if err != nil {
		return reconfigAssessment{}, err
	}
	// A hit left by a previous session is offered before the decision, so a
	// raise the user accepts applies to the VM this run creates or reconciles
	// (specs/resources/resource-limit-proposal.md). A skipVM (--dry-run-vm)
	// prepare skips it: like the deferred home action, a dry run must not
	// prompt or persist a change.
	if !skipVM {
		outcome := detectAndOfferMemoryRaise(
			ctx,
			live,
			session.key,
			opts,
			home.homeState,
			paths,
			ui,
		)
		if outcome.PersistedMemorySetting != "" {
			opts.Memory = outcome.PersistedMemorySetting
		}
		if outcome.EnableAccepted {
			opts.MemoryAutogrowEnabled = true
		}
		if outcome.PersistedCeilingSetting != "" {
			opts.MemoryAutogrowMax = outcome.PersistedCeilingSetting
		}
		opts = detectAndOfferDiskRaise(session.key, opts, home.homeState, paths, ui)
	}
	return reconfigAssessment{configFiles: configFiles, live: live, opts: opts}, nil
}

// validateNetworkWithSecrets refuses a network policy the run cannot apply
// beside its secrets.
func validateNetworkWithSecrets(
	paths configpaths.ConfigPaths, opts options.RunOptions, secrets []msb.SecretEntry,
) error {
	launch := interceptconflict.Launch{
		Paths: paths, Slug: opts.ConfigSlug, Agent: opts.Agent, Policy: opts.Network,
	}
	if err := launch.Validate(secrets); err != nil {
		return fmt.Errorf("network config: %w", err)
	}
	return nil
}

// resolveImageDispositionStage assesses the reconfiguration facts once and
// resolves the single image decision against them: stale causes plus an
// optional agent-upgrade cause choose one target plan and one dialog. A
// background choice registers the outliving rebuild task after the final
// eligibility check.
func resolveImageDispositionStage(
	ctx context.Context,
	paths configpaths.ConfigPaths,
	dclient docker.Client,
	session sessionIdentity,
	version versionDecision,
	decision *imageDecision,
	home preparedHome,
	skipVM bool,
	opts options.RunOptions,
	ui homeUI,
) (reconfigAssessment, func(), error) {
	assessment, err := assessReconfig(ctx, paths, session, home, skipVM, opts, ui)
	if err != nil {
		return reconfigAssessment{}, nil, err
	}
	upgrade := version.upgrade
	if decision.Materialized {
		// plan-image resolved the absent-image version choice already.
		upgrade = nil
	}
	if skipVM && upgrade != nil {
		// --dry-run-vm never prompts or registers background work; report the
		// available upgrade and let the stale-only policy apply.
		logAvailableAgentUpgrade(ui, session.agent.Profile.Name(), upgrade)
		upgrade = nil
	}
	if replanErr := replanPublishedBaseline(
		ctx, dclient, paths, session, version, upgrade, assessment.opts, decision, ui,
	); replanErr != nil {
		return reconfigAssessment{}, nil, replanErr
	}
	if upgrade != nil &&
		pendingImageTargetsUpgrade(session.key, upgrade.target, decision.Plan.Current, ui) {
		ui.Verbosef(
			"pending background image already targets agent %s; suppressing duplicate upgrade offer",
			upgrade.target,
		)
		upgrade = nil
	}
	eligible := false
	if decision.Plan.NeedsBuild || upgrade != nil {
		eligible = backgroundRebuildEligible(
			session.key, assessment.opts, dclient, home, *decision, skipVM, ui,
		)
	}
	reportGuestHelperRebuild(decision.Plan, ui)
	outcome, err := resolveImageDisposition(imageDispositionRequest{
		Plan:      decision.Plan,
		Upgrade:   upgrade,
		AgentName: session.agent.Profile.Name(),
		Opts:      assessment.opts,
		Key:       session.key,
		UI:        ui,
		Eligible:  eligible,
	})
	if err != nil {
		return reconfigAssessment{}, nil, err
	}
	var upgradePlan image.ImagePlan
	if outcome.useUpgrade {
		upgradePlan, err = planUpgradeTarget(
			ctx, paths, dclient, session, version, upgrade, assessment.opts, ui,
		)
		if err != nil {
			return reconfigAssessment{}, nil, err
		}
	}
	releaseJob := settleBackgroundDisposition(
		&outcome, session.key, assessment.opts, dclient, home, *decision, skipVM, ui,
	)
	disposition := applyUpgradeTarget(decision, outcome, upgrade, upgradePlan)
	if disposition == imageDispositionBackground &&
		!registerDispositionBackground(
			assessment.opts, dclient, home, session.key, decision, releaseJob, ui,
		) {
		disposition = fallbackFromBackgroundRegistration(
			&outcome, releaseJob, decision, upgrade, upgradePlan,
		)
		releaseJob = nil
	}
	if outcome.markOffered != "" {
		decision.OfferedVersion = outcome.markOffered
	}
	if !outcome.prompted || upgrade == nil {
		reportConfiguredImageRebuild(ui, assessment.opts, decision.Plan, disposition)
	}
	if outcome.remember && disposition == outcome.disposition {
		offerRememberImageRebuild(ui, paths, assessment.opts, session.key, disposition)
	}
	decision.Disposition = disposition
	return assessment, releaseJob, nil
}

// reportGuestHelperRebuild explains the forced synchronous disposition for a
// stale current image that predates the guest helper.
func reportGuestHelperRebuild(plan image.ImagePlan, ui termio.Logger) {
	if requiresGuestHelperRebuild(plan) {
		ui.Verbosef("current runner image lacks the guest helper; rebuilding now before setup")
	}
}

// planUpgradeTarget plans the upgrade target version without a network lookup.
func planUpgradeTarget(
	ctx context.Context,
	paths configpaths.ConfigPaths,
	dclient docker.Client,
	session sessionIdentity,
	version versionDecision,
	upgrade *agentUpgrade,
	opts options.RunOptions,
	ui termio.Logger,
) (image.ImagePlan, error) {
	plan, err := planRunnerImage(
		ctx, dclient, paths, session, opts, upgrade.target, version.userProvided, ui,
	)
	if err != nil {
		return image.ImagePlan{}, fmt.Errorf("ensuring image failed: %w", err)
	}
	return plan, nil
}

// applyUpgradeTarget selects the upgrade target plan when the decision uses the
// upgrade, returning the disposition to settle. The run image switches to the
// upgrade's current image only when the settled disposition is now; a background
// rebuild keeps the current run image and uses the target plan only for
// registration.
func applyUpgradeTarget(
	decision *imageDecision,
	outcome imageDispositionDecision,
	upgrade *agentUpgrade,
	upgradePlan image.ImagePlan,
) imageDisposition {
	if outcome.useUpgrade && upgrade != nil {
		decision.Plan = upgradePlan
		if outcome.disposition == imageDispositionNow && !upgradePlan.NeedsBuild {
			decision.RunInfo = upgradePlan.Current
		}
	}
	return outcome.disposition
}

// registerDispositionBackground registers the background rebuild for decision's
// target plan. Background disposition is only reachable after
// backgroundRebuildEligible, which already requires the registrar and image
// store registerBackgroundBuild needs.
func registerDispositionBackground(
	opts options.RunOptions,
	dclient docker.Client,
	home preparedHome,
	key state.Key,
	decision *imageDecision,
	releaseJob func(),
	ui termio.Logger,
) bool {
	targetPlan := decision.Plan
	job := image.BackgroundJob{
		Key:          key,
		Plan:         targetPlan,
		AgentVersion: targetPlan.AgentVersion,
	}
	if !registerBackgroundTask(opts, dclient, home.client, job, releaseJob) {
		return false
	}
	ui.Verbosef("runner image '%s' rebuild deferred to background", targetPlan.Tag)
	return true
}

// registerBackgroundTask is the registration seam; tests replace it to cover
// the defensive fallback when registration rejects an eligible background task.
var registerBackgroundTask = registerBackgroundBuild

// fallbackFromBackgroundRegistration releases a held job lock and switches a
// background outcome to a synchronous now rebuild after registration rejects
// an otherwise-eligible background task.
func fallbackFromBackgroundRegistration(
	outcome *imageDispositionDecision,
	releaseJob func(),
	decision *imageDecision,
	upgrade *agentUpgrade,
	upgradePlan image.ImagePlan,
) imageDisposition {
	if releaseJob != nil {
		releaseJob()
	}
	outcome.disposition = imageDispositionNow
	outcome.remember = false
	return applyUpgradeTarget(decision, *outcome, upgrade, upgradePlan)
}

// backgroundRebuildSupported reports the static preconditions for a deferred
// background rebuild. It excludes the per-key background-job lock, which is
// probed for eligibility and then acquired for handoff at registration.
func backgroundRebuildSupported(
	key state.Key,
	opts options.RunOptions,
	dclient docker.Client,
	home preparedHome,
	decision imageDecision,
	skipVM bool,
) bool {
	if skipVM || decision.Materialized || opts.Rebuild || opts.RegisterMaintenance == nil ||
		dclient == nil || home.client == nil || !imageDecisionHasCurrent(decision) ||
		explicitAgentVersionDiffers(key, opts, decision.Plan.Current.AgentVersion) ||
		requiresGuestHelperRebuild(decision.Plan) {
		return false
	}
	return true
}

// backgroundRebuildEligible reports whether this run can keep its current image
// and register the target rebuild as background work. It needs a current image
// to start on, a maintenance registrar and background image store, no forced
// rebuild or changed explicit agent-version pin, no --dry-run-vm, and a free
// per-key background-job lock at disposition. VM liveness and reconfig
// recreate/restart do not gate it: reconfig applies on the current image this
// run and only the image build/adoption is deferred.
func backgroundRebuildEligible(
	key state.Key,
	opts options.RunOptions,
	dclient docker.Client,
	home preparedHome,
	decision imageDecision,
	skipVM bool,
	ui termio.Logger,
) bool {
	if !backgroundRebuildSupported(key, opts, dclient, home, decision, skipVM) {
		return false
	}
	releaseJob, acquired, err := tryAcquirePendingImageJobLock(key)
	if err != nil {
		ui.Warnf("could not check background image job liveness: %v (continuing)", err)
		return false
	}
	if !acquired {
		return false
	}
	releaseJob()
	return true
}

// settleBackgroundDisposition confirms a chosen background disposition is still
// eligible and acquires the per-key job lock for handoff. If eligibility was
// lost while the dialog was open (for example another invocation took the job
// lock), it falls back to now and clears the remember flag so background is not
// persisted. A non-background disposition returns no held lock.
func settleBackgroundDisposition(
	outcome *imageDispositionDecision,
	key state.Key,
	opts options.RunOptions,
	dclient docker.Client,
	home preparedHome,
	decision imageDecision,
	skipVM bool,
	ui termio.Logger,
) func() {
	if outcome.disposition != imageDispositionBackground {
		return nil
	}
	if !backgroundRebuildSupported(key, opts, dclient, home, decision, skipVM) {
		outcome.disposition = imageDispositionNow
		outcome.remember = false
		return nil
	}
	releaseJob, acquired := acquireBackgroundRebuildJobLock(key, ui)
	if !acquired {
		outcome.disposition = imageDispositionNow
		outcome.remember = false
		return nil
	}
	return releaseJob
}

// acquireBackgroundRebuildJobLock takes the per-key background-job lock for a
// background disposition and returns its release to hand off to the outliving
// task. A contended lock (another invocation started a job while the dialog was
// open) or an error returns acquired=false so the caller falls back to now.
func acquireBackgroundRebuildJobLock(key state.Key, ui termio.Logger) (func(), bool) {
	releaseJob, acquired, err := tryAcquirePendingImageJobLock(key)
	if err != nil {
		ui.Warnf("could not acquire background image job lock: %v (continuing)", err)
		return nil, false
	}
	if !acquired {
		return nil, false
	}
	return releaseJob, true
}

// imageDecisionHasCurrent reports whether decision names a current image this
// run can start on: either the plan found one or ensure-image already populated
// the run info.
func imageDecisionHasCurrent(decision imageDecision) bool {
	return decision.Plan.HasCurrent || !reflect.ValueOf(decision.RunInfo).IsZero()
}

// planReconfigFromAssessment is the plan-reconfig stage: it resolves the final
// recreate/restart decision against the assessed live VM and resolves the
// serve-only host port. A real run's home-volume action is deferred to the
// ensure-vm stage, where it runs under the exclusive project lock only after
// the attached-client check confirms the recreate proceeds; a dry run applies
// its no-VM action here because it never enters the VM lifecycle.
func planReconfigFromAssessment(
	ctx context.Context,
	paths configpaths.ConfigPaths,
	session sessionIdentity,
	imageInfo image.ImageInfo,
	home preparedHome,
	assessment reconfigAssessment,
	skipVM bool,
	ui homeUI,
) (reconfigPlan, error) {
	opts := assessment.opts
	decision, err := resolveReconfigDecision(
		ctx, home.volumes, session.key, opts, session.mounts, imageInfo, home.homeVolume,
		home.homeState, assessment.configFiles, home.env, assessment.live,
		homeVolumePolicy(paths, opts, session.key, skipVM), ui,
	)
	if err != nil {
		return reconfigPlan{}, err
	}
	if decision.HomeAction != nil && *decision.HomeAction == volume.ActionQuit {
		ui.Infof("exiting as requested by user")
		return reconfigPlan{}, &vm.ExitError{Code: 1}
	}

	homeVolume := home.homeVolume
	if skipVM && decision.HomeAction != nil {
		// A dry run never replaces the home volume, and after the quit check
		// above its action cannot fail: keep records the digest best-effort and
		// migrate/reset only log the deferral.
		_, _ = applyReconfigHomeAction(
			ctx, home.client, home.volumes, session.key, home.homeVolume, imageInfo, skipVM, decision, ui,
		)
	}
	ui.Verbosef("recreate: %v, restart: %v", decision.Recreate, decision.Restart)
	serveHostPort, err := resolveServeHostPort(opts, decision.ServeHostPort)
	if err != nil {
		return reconfigPlan{}, err
	}
	connectedImageRef := ""
	if assessment.live.config != nil {
		connectedImageRef = assessment.live.config.Image
	}
	keptServeHostPort := existingServeHostPort(assessment.live.config, decision.ServeHostPort, opts.Ports)
	keptServePortDeferred := opts.ServeOnly && assessment.live.handle != nil &&
		!serveBindingReachable(assessment.live, opts.Ports)
	return reconfigPlan{
		configFiles:           assessment.configFiles,
		existingVM:            assessment.live.handle,
		connectedImageRef:     connectedImageRef,
		decision:              decision,
		serveHostPort:         serveHostPort,
		keptServeHostPort:     keptServeHostPort,
		keptServePortDeferred: keptServePortDeferred,
		homeVolume:            homeVolume,
		keptHomeVolume:        "",
		limits:                plannedLimitsOf(opts),
		bootMaxMemoryMiB:      bootMaxMemoryMiB(assessment.live),
		pendingLiveModify:     nil,
		liveModifyBasis:       liveModifyBasisOf(home.homeState),
	}, nil
}

// ensureVMStage is the ensure-vm stage: it creates, starts, recreates or
// reconnects the project VM and, on creation, persists the fingerprints.
func ensureVMStage(
	ctx context.Context,
	session sessionIdentity,
	imageInfo image.ImageInfo,
	home preparedHome,
	plan *reconfigPlan,
	skipVM bool,
	opts options.RunOptions,
	ui opsUI,
) (msb.Sandbox, vm.VMBoot, error) {
	sb, boot, err := vm.EnsureProjectVM(
		ctx,
		projectVMCreationFor(session, imageInfo, home, plan, skipVM, opts, ui),
	)
	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="EnsureProjectVM returns vm.VMBootConnected (the vm.VMBoot zero value, the first iota constant) on every error path, so a RETURN_ZERO replacement of boot is the identical constant"
		return nil, boot, err
	}
	if !skipVM && boot != vm.VMBootCreated {
		plan.keptHomeVolume = keptVMMountedHome(plan.existingVM)
	}
	return sb, boot, nil
}

// projectVMCreationFor maps the run stages' outputs and the plan's applied
// limits into the narrow VM creation request.
func projectVMCreationFor(
	session sessionIdentity,
	imageInfo image.ImageInfo,
	home preparedHome,
	plan *reconfigPlan,
	skipVM bool,
	opts options.RunOptions,
	ui vm.LifecycleUI,
) vm.ProjectVMCreation {
	return vm.ProjectVMCreation{
		Client:       home.client,
		DockerClient: home.dclient,
		Image:        imageInfo,
		HomeVolume:   plan.homeVolume,
		RepoPath:     session.identity.BindRoot,
		Key:          session.key,
		Existing:     plan.existingVM,
		RepoSlug:     session.identity.RepoSlug,
		SkipVM:       skipVM,
		Env:          home.env,
		UI:           ui,
		Config: vm.ProjectVMConfig{
			Recreate:       plan.decision.Recreate,
			Network:        opts.Network,
			Memory:         plan.limits.memory,
			TmpSize:        plan.limits.tmpSize,
			DiskSize:       plan.limits.diskSize,
			WorkspaceQuota: plan.limits.workspaceQuota,
			CPUs:           opts.CPUs,
			NestedVirt:     opts.NestedVirt,
			IdleTimeout:    opts.IdleTimeout,
			MaxLifetime:    opts.MaxLifetime,
			Ports:          opts.Ports,
			Mounts:         session.mounts,
			ServeOnly:      opts.ServeOnly,
			ServeHostPort:  plan.serveHostPort,
		},
		Seams: vm.CreationSeams{
			ProjectVMLock:      opts.Seams.ProjectVMLock,
			ProjectVMStartLock: opts.Seams.ProjectVMStartLock,
		},
		LiveModify:       liveModifyKind(plan.decision),
		FallbackRecreate: plan.decision.FallbackRecreate,
		HasDaemon:        !isDaemonless(opts.ResolvedAgent),
		CheckLiveModifyBasis: func() error {
			return checkLiveModifyBasis(session.key, plan.liveModifyBasis)
		},
		BeginLiveModify: func(kind vm.LiveModifyKind) (string, bool, error) {
			return plan.beginLiveModify(session.key, home.fingerprints, kind)
		},
		CompleteLiveModify: func(kind vm.LiveModifyKind, token string) error {
			return plan.completeLiveModify(session.key, home.fingerprints, kind, token)
		},
		OnLiveModifyDeferred: func() {
			plan.decision.Restart = false
			// A failed or deferred live action leaves its durable record for the
			// next launch but must not hand this launch an obligation to complete
			// or run boot setup against a configuration that was not applied.
			plan.pendingLiveModify = nil
		},
		ApplyHomeAction: func(ctx context.Context) (string, error) {
			if plan.decision.HomeAction != nil && plan.decision.Recreate &&
				*plan.decision.HomeAction == volume.ActionKeep && !skipVM {
				if stopErr := vm.StopProjectVMForVolumeMutation(
					ctx,
					home.client,
					plan.existingVM,
					ui,
				); stopErr != nil {
					return "", stopErr
				}
			}
			homeVolume, err := applyReconfigHomeAction(
				ctx, home.client, home.volumes, session.key, plan.homeVolume, imageInfo, skipVM,
				plan.decision, ui,
			)
			if err != nil {
				return "", err
			}
			plan.homeVolume = homeVolume
			return homeVolume, nil
		},
		OnRecreateDeferred: func() {
			plan.decision.Recreate = false
			plan.decision.HomeAction = nil
			plan.serveHostPort = plan.keptServeHostPort
			plan.decision.ServePortDeferred = plan.keptServePortDeferred
		},
		OnVMCreated: func() {
			// Runs under the exclusive project lock immediately after creation, so
			// no live-modify writer can install a newer pending record between this
			// fresh fingerprint write and its clear. Keep the owned record when the
			// write fails so setup's completion retries the commit.
			if err := persistConfigHashes(session.key, home.fingerprints, ui); err != nil {
				return
			}
			plan.pendingLiveModify = nil
		},
	}
}

// sandboxSetupFor maps the run stages' outputs into the narrow sandbox setup
// request.
func sandboxSetupFor(
	session sessionIdentity,
	sb msb.Sandbox,
	boot vm.VMBoot,
	plan reconfigPlan,
	imageInfo image.ImageInfo,
	opts options.RunOptions,
	ui vm.SetUpUI,
	guard vm.ProvisionGuard,
) vm.SandboxSetup {
	var pending vm.LiveModifyPending
	if plan.pendingLiveModify != nil {
		pending = *plan.pendingLiveModify
	}
	return vm.SandboxSetup{
		Key:                session.key,
		Sandbox:            sb,
		Agent:              session.agent,
		ConfigFiles:        plan.configFiles,
		UI:                 ui,
		Restart:            plan.decision.Restart,
		Boot:               boot,
		Pending:            pending,
		ImageDigest:        imageInfo.Digest,
		GuestCWD:           session.guestCWD,
		GuardProvisioning:  guard,
		ServeOnly:          opts.ServeOnly,
		Worktree:           opts.Worktree,
		DockerReadyTimeout: opts.DockerReadyTimeout,
		DaemonReadyTimeout: opts.DaemonReadyTimeout,
		Seams: vm.SetupSeams{
			ProjectVMLock:   opts.Seams.ProjectVMLock,
			BootSetupLock:   opts.Seams.BootSetupLock,
			HookInteractive: opts.Seams.HookInteractive,
			DaemonHealth:    opts.Seams.DaemonHealth,
		},
	}
}

// beginLiveModify persists the pending record for kind and installs this
// launch's owned pending state with its ownership check and completion
// callback. An unsupported kind fails before touching state.
func (plan *reconfigPlan) beginLiveModify(
	k state.Key,
	fingerprints state.Fingerprints,
	kind vm.LiveModifyKind,
) (string, bool, error) {
	stateKind, kindErr := pendingLiveModifyKind(kind)
	if kindErr != nil {
		return "", false, kindErr
	}
	token, resumed, beginErr := beginPendingLiveModify(k, stateKind, plan.liveModifyBasis)
	if beginErr != nil {
		return "", false, beginErr
	}
	plan.pendingLiveModify = &vm.LiveModifyPending{
		Kind:  kind,
		Token: token,
		StillOwner: func() (bool, error) {
			return ownsPendingLiveModify(k, stateKind, token)
		},
		Complete: func() error {
			return completePendingLiveModify(k, stateKind, token, fingerprints)
		},
	}
	return token, resumed, nil
}

// completeLiveModify commits the verified fingerprint for kind and clears this
// launch's pending state. An unsupported kind is rejected before touching
// state. The immediate completion ends this launch's ownership whether or not
// the transaction installed: a failure leaves the durable record for the next
// launch without making setup treat it as a boot obligation.
func (plan *reconfigPlan) completeLiveModify(
	k state.Key,
	fingerprints state.Fingerprints,
	kind vm.LiveModifyKind,
	token string,
) error {
	stateKind, kindErr := pendingLiveModifyKind(kind)
	if kindErr != nil {
		return kindErr
	}
	completeErr := completePendingLiveModify(k, stateKind, token, fingerprints)
	if plan.pendingLiveModify != nil && plan.pendingLiveModify.Kind == kind &&
		plan.pendingLiveModify.Token == token {
		plan.pendingLiveModify = nil
	}
	return completeErr
}

// liveModifyKind maps the resolved decision's live modify actions to the VM
// lifecycle request. ResolveReconfig leaves the actions mutually exclusive.
func liveModifyKind(decision reconfigDecision) vm.LiveModifyKind {
	switch {
	case decision.ModifyEnv:
		return vm.LiveModifyEnv
	case decision.ModifyMounts:
		return vm.LiveModifyMounts
	default:
		return vm.LiveModifyNone
	}
}

// pendingLiveModifyKind maps the VM lifecycle's live modification kind to the
// persisted pending-record kind.
func pendingLiveModifyKind(kind vm.LiveModifyKind) (state.PendingLiveModifyKind, error) {
	switch kind {
	case vm.LiveModifyEnv:
		return state.PendingLiveModifyEnv, nil
	case vm.LiveModifyMounts:
		return state.PendingLiveModifyMount, nil
	case vm.LiveModifyNone:
		return "", fmt.Errorf("no live modification kind")
	default:
		return "", fmt.Errorf("unknown live modification kind %d", kind)
	}
}

// setupSandboxStage is the setup-sandbox stage: it provisions the VM and
// resolves the attach target. Without a VM (--dry-run-vm) the target is the
// guest start directory.
func setupSandboxStage(
	ctx context.Context,
	session sessionIdentity,
	sb msb.Sandbox,
	boot vm.VMBoot,
	plan reconfigPlan,
	imageInfo image.ImageInfo,
	opts options.RunOptions,
	ui vm.SetUpUI,
) (string, uint64, reprovision.ProvisionOutcome, error) {
	if sb == nil {
		ui.Infof("VM lifecycle skipped (--dry-run-vm)")
		ui.Verbosef("attach target: %s", session.guestCWD)
		return session.guestCWD, 0, reprovision.ProvisionOutcome{}, nil
	}
	var generation uint64
	guard := func(provision func() reprovision.ProvisionOutcome) {
		generation = guardWriteBackBaseline(session.key, provision, ui)
	}
	sandboxTarget, outcome, err := vm.SetUpSandbox(
		ctx,
		sandboxSetupFor(session, sb, boot, plan, imageInfo, opts, ui, guard),
	)
	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="a failed stage's results are discarded"
		return "", 0, reprovision.ProvisionOutcome{}, err
	}
	reportActivePorts(opts, plan, ui)
	ui.Verbosef("attach target: %s", sandboxTarget)
	return sandboxTarget, generation, outcome, nil
}

// guardWriteBackBaseline provisions the home through learn.GuardProvisioning
// for an agent with a write-back policy, which drops the strict write-back
// baseline of the key's learning session once this run provisioned different
// agent config, or not all of it, or left a unit file unapplied, and tells the user why that session's
// config will not be saved. A provisioning that refused before its first write
// keeps the baseline instead: nothing was written, so the home still holds what
// it describes. It returns the provisioning generation.
func guardWriteBackBaseline(
	k state.Key, provision func() reprovision.ProvisionOutcome, ui termio.Logger,
) uint64 {
	policy, hasPolicy := transfer.WriteBackPolicyFor(k.Agent)
	if !hasPolicy {
		provision()
		return 0
	}
	generation, err := learn.GuardProvisioning(k, policy, func() learn.ProvisionReport {
		outcome := provision()
		return learn.ProvisionReport{
			LauncherFiles:      outcome.LauncherHomeFiles,
			Complete:           outcome.HomeProvisioned && !learn.LacksUnitFile(policy, outcome.UnappliedHomeFiles),
			RefusedBeforeWrite: outcome.RefusedBeforeWrite,
		}
	})
	switch {
	case err == nil, errors.Is(err, learn.ErrManagedBaselineMissing):
	case errors.Is(err, learn.ErrManagedBaselineChanged), errors.Is(err, learn.ErrHomeNotProvisioned):
		ui.Warnf("learn mode: %v, so the config changes of the %s learning session will not be saved.",
			err, k.Agent)
	default:
		ui.Warnf("learn mode: checking the managed config baseline failed: %v", err)
	}
	return generation
}

func buildOptions(
	opts options.RunOptions,
	agentVersion string,
	force, userProvided bool,
	projectRoot string,
) image.BuildOptions {
	return image.BuildOptions{
		Force:        force,
		NoRebuild:    opts.NoRebuild,
		AgentVersion: agentVersion,
		UserProvided: userProvided,
		Docker:       opts.Docker,
		ProjectRoot:  projectRoot,
		// Route the image build's release resolution through the same
		// latest-release lookup (options.Seams.AgentLatestVersion, or
		// agentLatestVersion) the upgrade check uses.
		ResolveVersion:      image.NewAgentVersionResolver(agentLatestVersionFor(opts.Seams)),
		CacheFrom:           opts.CacheFrom,
		CacheTo:             opts.CacheTo,
		BuildCACertificates: opts.BuildCACertificates,
	}
}

// resolveWorkspaceDir returns the current working directory with all symlinks
// resolved to their physical path. It is used as the workspace bind-mount
// source. microsandbox's virtiofs bind mount rejects a host source whose path
// contains a symlink with a cryptic "Not a directory" error (e.g. macOS
// resolves /tmp to /private/tmp), so the physical path must be passed.
func resolveWorkspaceDir() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("get current directory: %w", err)
	}
	return resolveWorkspacePath(cwd)
}

// resolveWorkspacePath resolves all symlinks in dir to their physical path.
// It is split out from resolveWorkspaceDir so the symlink-resolution step and
// its error handling can be unit-tested without touching the process cwd.
func resolveWorkspacePath(dir string) (string, error) {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("resolve symlinks in %q: %w", dir, err)
	}
	return resolved, nil
}

// guestWorkspacePath maps the host cwd to the directory the agent should start
// in inside the VM, given the host directory bound at /workspace: the cwd's
// path relative to the bind root, appended with POSIX separators. Components
// align by filesystem identity like git's containment check, so a
// differently-spelled alias of the bind root still resolves inside /workspace.
// A relative path or a cwd outside the bind root starts at the workspace mount
// path.
func guestWorkspacePath(bindRoot, cwd string) string {
	guestParts := append([]string{mounts.WorkspaceMountPath}, workspaceOffset(bindRoot, cwd)...)
	return path.Join(guestParts...)
}

// workspaceOffset returns the components of cwd below bindRoot, or nil when the
// paths are relative, cwd is not under bindRoot, or they cannot be aligned.
func workspaceOffset(bindRoot, cwd string) []string {
	if !filepath.IsAbs(bindRoot) || !filepath.IsAbs(cwd) {
		return nil
	}
	rootParts := workspacePathComponents(bindRoot)
	cwdParts := workspacePathComponents(cwd)
	if len(cwdParts) < len(rootParts) {
		return nil
	}
	for i, rootPart := range rootParts {
		if rootPart == cwdParts[i] {
			continue
		}
		rootInfo, rootErr := os.Stat(workspaceComponentPrefix(rootParts[:i+1]))
		cwdInfo, cwdErr := os.Stat(workspaceComponentPrefix(cwdParts[:i+1]))
		if rootErr != nil || cwdErr != nil || !os.SameFile(rootInfo, cwdInfo) {
			return nil
		}
	}
	return cwdParts[len(rootParts):]
}

func workspacePathComponents(path string) []string {
	return strings.FieldsFunc(filepath.Clean(path), func(r rune) bool {
		return r == rune(filepath.Separator)
	})
}

func workspaceComponentPrefix(parts []string) string {
	all := make([]string, 0, len(parts)+1)
	all = append(all, string(filepath.Separator))
	all = append(all, parts...)
	return filepath.Join(all...)
}

// reportPublishedPorts prints the requested user mappings. Whether the running
// VM actually carries them — the gating — is decided by reportActivePorts.
func reportPublishedPorts(opts options.RunOptions, ui termio.Logger) {
	for _, mapping := range opts.Ports {
		ui.Infof("published port: 127.0.0.1:%d → guest port %d", mapping.HostPort, mapping.GuestPort)
	}
}

// reportActivePorts reports the requested user ports only when the running VM
// actually carries them: on a fresh create, a recreate, or a kept VM whose
// ports did not change. A kept VM defers a ports change to the next recreate
// and still runs the old bindings, so the deferral is warned about instead.
func reportActivePorts(opts options.RunOptions, plan reconfigPlan, ui termio.Logger) {
	if len(opts.Ports) == 0 {
		return
	}
	if plan.existingVM != nil && !plan.decision.Recreate && plan.decision.PortsChanged {
		ui.Warnf("ports change deferred: the running VM keeps its published ports until the next recreate")
		return
	}
	reportPublishedPorts(opts, ui)
}

// resolveServeHostPort returns the host port to publish in serve-only mode: the
// reconfig plan's port when it produced one (an existing VM reuses its
// published port), else a free probe, so the VM-creation binding and the serve
// message (both read from the plan) agree on the very first run. It errors when
// no free host port remains in the probe range: publishing the agent server is
// then impossible, and a silent fallback would hand out a port that is already
// taken.
func resolveServeHostPort(opts options.RunOptions, planned int) (int, error) {
	if !opts.ServeOnly || planned != 0 {
		return planned, nil
	}
	probed := ports.ResolveServeHostPort(nil, true, opts.Ports)
	if probed == 0 {
		return 0, fmt.Errorf(
			"no free host port for the agent server in %d-%d; free a loopback port or publish fewer user ports",
			ports.ServeOnlyBasePort, ports.ServeOnlyBasePort+ports.ProbeRange-1,
		)
	}
	return probed, nil
}

// prepareHomeVolume offers the opt-in legacy home-volume copy, then resolves the
// project's home volume and its state. It returns the volume manager for the
// caller's subsequent reconfig/VM steps.
//
// A home volume pending recovery is not passed here: a legacy recovery marker
// lives in the checkout state's RecoveredHomeVolume, which ResolveHomeVolume
// recovers, so the reference survives any step that fails before home
// resolution.
func prepareHomeVolume(
	ctx context.Context,
	client msb.Client,
	dclient docker.Client,
	k state.Key,
	imageInfo image.ImageInfo,
	skipVM bool,
	fingerprints state.Fingerprints,
	ui homeUI,
	offerMigration func(context.Context, msb.Client, runtimemigration.UI) error,
) (*volume.Manager, string, state.HomeState, error) {
	if err := runRuntimeHomeMigrationOffer(ctx, client, ui, offerMigration); err != nil {
		return nil, "", state.HomeState{}, err
	}
	return resolveHomeVolume(ctx, client, dclient, k, imageInfo, skipVM, fingerprints, ui)
}

// runRuntimeHomeMigrationOffer offers the opt-in legacy home-volume copy. A
// pending migration is a deliberate block, not an offer failure, so it is
// returned unwrapped.
func runRuntimeHomeMigrationOffer(
	ctx context.Context,
	client msb.Client,
	ui homeUI,
	offerMigration func(context.Context, msb.Client, runtimemigration.UI) error,
) error {
	if err := offerMigration(ctx, client, ui); err != nil {
		if errors.Is(err, runtimemigration.ErrMigrationPending) {
			return err
		}
		return fmt.Errorf("runtime home migration offer failed: %w", err)
	}
	return nil
}

// resolveHomeVolume resolves the home volume and its state, reading the live
// VM's mounted volume when home resolution needs it and prefilling a fresh one
// with imageInfo when needed.
func resolveHomeVolume(
	ctx context.Context,
	client msb.Client,
	dclient docker.Client,
	k state.Key,
	imageInfo image.ImageInfo,
	skipVM bool,
	fingerprints state.Fingerprints,
	ui homeUI,
) (*volume.Manager, string, state.HomeState, error) {
	volumes := volume.NewManager(dclient)
	homeVol, vs, err := volumes.ResolveHomeVolume(
		ctx, client, k, imageInfo, skipVM, fingerprints, func() (string, error) {
			return liveHomeVolume(ctx, client, k, ui)
		}, ui,
	)
	if err != nil {
		return nil, "", state.HomeState{}, fmt.Errorf("volume setup failed: %w", err)
	}
	ui.Verbosef("home volume: %s", homeVol)
	return volumes, homeVol, vs, nil
}

// persistAgentVersion records the release baked into the runner image as this
// project's upgrade baseline, once the home volume is resolved so a fresh state
// exists. It is the writer of record: unlike boot-time provenance it does not
// depend on the profile implementing a VersionProvider. A failure only warns;
// the next run reconciles from the image label.
func persistAgentVersion(k state.Key, version string, ui termio.Logger) {
	if err := state.RecordAgentVersion(k, version); err != nil {
		ui.Warnf("could not persist the agent version: %v (continuing)", err)
	}
}

// persistOfferedVersion records an explicit "don't offer again" choice once the
// image and home are settled. It is called after ensure-image and
// commitPendingFreshHome so it covers both an existing home state and a fresh
// home volume created in this run.
func persistOfferedVersion(k state.Key, version string, ui termio.Logger) {
	if version == "" {
		return
	}
	if err := state.WithHomeState(k, func(hs *state.HomeState, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		hs.MarkOffered(version)
		return true, nil
	}); err != nil {
		ui.Warnf("could not persist project state: %v (continuing)", err)
	}
}

// keptVMMountedHome returns the named home volume the kept VM mounts, or ""
// when the handle is absent, its mounts are unreadable, or it has no named home
// mount.
func keptVMMountedHome(handle msb.SandboxHandle) string {
	if handle == nil {
		return ""
	}
	liveMounts, err := handle.ConfigMounts()
	if err != nil {
		return ""
	}
	return liveMounts[mounts.VMHomeDir].Named
}

// liveHomeVolume returns the home volume currently mounted by the project VM,
// or "" when the project has no VM. It reports uncertainty separately so the
// resolver can protect a pending learning review before replacing its home.
func liveHomeVolume(ctx context.Context, client msb.Client, k state.Key, ui termio.Logger) (string, error) {
	volume, found, err := vm.ProjectVMHomeVolume(ctx, client, k)
	if err == nil && found && volume == "" {
		err = errors.New("the project VM has no readable named home mount")
	}
	if err != nil {
		ui.Verbosef("project VM lookup for home-volume recovery failed: %v", err)
	}
	return volume, err
}

// hostEnvDefaults is the production host-env resolver and the fallback when
// options.Seams.HostEnvDefaults is nil. Sealed in TestMain so prepare tests
// never read real host state; tests that assert the merge override it or the
// seam.
var hostEnvDefaults = hostenv.Defaults

// hostEnvDefaultsFor returns the resolver for a run: the injected seam when a
// test set one, the production default otherwise.
func hostEnvDefaultsFor(seams options.Seams) func(scopes []configpaths.ConfigScope) map[string]string {
	if seams.HostEnvDefaults != nil {
		return seams.HostEnvDefaults
	}
	return hostEnvDefaults
}

// acquireSecretReadLock takes the per-slug lock the automatic secret writers
// hold, waiting only while the launch context lasts, so the launch reads and
// fingerprints secret files against a settled slug state. It is a seam so tests
// can drive the lock without a filesystem.
var acquireSecretReadLock = state.AcquireSlugLockContext

// loadEnvFingerprints reads the host env and secret files once per run and
// derives the VM-config fingerprints from that single read, so the persisted
// fingerprints and the env/secrets baked into a newly created VM cannot
// disagree. The host-derived environment defaults are merged under the
// configured values, so a configured value wins.
func loadEnvFingerprints(
	ctx context.Context,
	opts options.RunOptions,
	configuredMounts mounts.Mounts,
	ui termio.Logger,
) (envsecret.EnvSecrets, state.Fingerprints, error) {
	release, err := acquireSecretReadLock(ctx, opts.ConfigSlug, secretbinding.LockName, func() {
		ui.Info(secretbinding.LockWaitNotice(opts.ConfigSlug))
	})
	if err != nil {
		return envsecret.EnvSecrets{}, state.Fingerprints{}, fmt.Errorf("lock env and secret files: %w", err)
	}
	defer release()
	paths := configpaths.Get()
	scopes := configpaths.ConfigScopesWithGroups(paths, opts.ConfigSlug)
	env, err := envsecret.LoadEnvAndSecrets(ui, scopes, opts.AllowPlaceholderFor)
	if err != nil {
		return envsecret.EnvSecrets{}, state.Fingerprints{}, err
	}
	// Host defaults still read the group-free scopes: only envsecret consumes
	// group scopes in this slice.
	env.Vars = hostenv.Under(env.Vars, hostEnvDefaultsFor(opts.Seams)(configpaths.ConfigScopes(paths, opts.ConfigSlug)))
	return env, desiredFingerprints(opts, env, configuredMounts), nil
}

// desiredFingerprints builds the VM-config fingerprints for the current run:
// the one computation that seeds a fresh home volume's state (avoiding a
// fingerprint-less state beside a VM) and that persistConfigHashes records
// after a VM is created. Building it once keeps the two in lock-step; the env
// and secrets are the caller's single load, so the host files are not re-read
// (nor re-warned about) per consumer.
func desiredFingerprints(
	opts options.RunOptions, env envsecret.EnvSecrets, configuredMounts mounts.Mounts,
) state.Fingerprints {
	return state.Fingerprints{
		Env:            state.BuildEnvState(env.Vars),
		Secret:         state.BuildSecretState(env.Secrets),
		Network:        buildNetworkFingerprints(opts),
		Mount:          state.BuildMountState(configuredMounts),
		LearnRecording: opts.NetworkRecording,
	}
}

// buildNetworkFingerprints records the network state of a VM created from this
// run's policy. A recording VM hashes the observation overlay, which a later
// ordinary run must undo, but describes the user policy underneath it.
func buildNetworkFingerprints(opts options.RunOptions) state.NetworkState {
	network := state.BuildNetworkState(opts.Network)
	if opts.NetworkRecording {
		network.Entries = opts.NetworkBase.Describe()
	}
	return network
}

// persistConfigHashes records the desired env/secret/network/mount
// fingerprints when a project VM is freshly created (or recreated), so
// subsequent runs can detect changes. It persists the fingerprints computed by
// desiredFingerprints, so the seeded and persisted sets cannot diverge. A write
// failure warns and returns the error so callers can keep in-memory state
// aligned with the persisted state.
func persistConfigHashes(k state.Key, fingerprints state.Fingerprints, ui termio.Logger) error {
	if err := persistFingerprints(k, fingerprints); err != nil {
		ui.Warnf("persisting config fingerprints on VM creation: %v (continuing)", err)
		return err
	}
	return nil
}
