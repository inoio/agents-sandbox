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

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/hostenv"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/keepalive"
	"github.com/inoio/agents-sandbox/internal/sandbox/learn"
	"github.com/inoio/agents-sandbox/internal/sandbox/lifecycle"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/ports"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/runtimemigration"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/sandbox/volume"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// Session is a prepared, ready-to-attach sandbox: the VM, its name, and
// the agent attach target.
type Session struct {
	sb                    msb.Sandbox
	name                  string
	target                string
	cwd                   string
	guestCWD              string
	serveHostPort         int
	servePortDeferred     bool
	key                   state.Key
	homeVolume            string
	imageDigest           string
	appliedLimits         AppliedLimits
	resizer               msb.SandboxResizer
	bootMaxMemoryMiB      uint32
	offerBootMaxMemoryMiB uint32
	launcherHomeFiles     map[string][]byte
	homeProvisioned       bool
	// provisioningGeneration is the key's provisioning generation this run's
	// provisioning advanced to (learn.GuardProvisioning); 0 without one.
	provisioningGeneration uint64
	// startupKeepAlive stops the VM keeper started by ensure-vm; nil without a
	// VM or once released.
	startupKeepAlive func() error
}

// startStartupKeepAlive starts the startup VM keeper; a seam so tests can
// observe and fail the hold.
var startStartupKeepAlive = keepalive.Start

// ReleaseStartupKeepAlive stops the startup keeper at the session handoff
// point. The first call stops the keeper and returns its last touch error;
// subsequent calls are no-ops.
func (s *Session) ReleaseStartupKeepAlive() error {
	stop := s.startupKeepAlive
	s.startupKeepAlive = nil
	if stop == nil {
		return nil
	}
	return stop()
}

// Cleanup releases the startup keeper and detaches the sandbox handle. It is
// safe to call on a nil session.
func (s *Session) Cleanup() {
	_ = s.ReleaseStartupKeepAlive()
	if s.sb != nil {
		_ = s.sb.Detach(context.Background())
	}
}

// Sandbox returns the underlying sandbox VM handle. It is nil when the VM was
// not created (e.g. --dry-run-vm).
func (s *Session) Sandbox() msb.Sandbox {
	return s.sb
}

// Resizer returns the connected sandbox as a live-resize driver. It is nil when
// the sandbox cannot drive live resizes, which leaves auto-grow disabled rather
// than failing the session.
func (s *Session) Resizer() msb.SandboxResizer {
	return s.resizer
}

// BootMaxMemoryMiB returns the live VM's creation-time memory ceiling, which no
// live resize can exceed: the freshly created VM's maximum when this run created
// or recreated it, the plan's value for a reused VM, otherwise the host figure a
// freshly created VM would boot with. A zero plan value means the plan stage
// learned nothing, not that the maximum is zero.
func (s *Session) BootMaxMemoryMiB() uint32 {
	return s.bootMaxMemoryMiB
}

// OfferBootMaxMemoryMiB returns the ceiling a post-session repair offer may
// suggest a raise to. It is the VM's live maximum for a VM created or recreated
// in this run. A kept VM caps at the current host figure instead when that is
// higher, so after a host RAM increase the offer can suggest a raise the next
// launch's recreate honours.
func (s *Session) OfferBootMaxMemoryMiB() uint32 {
	return s.offerBootMaxMemoryMiB
}

// Target returns the agent attach target directory.
func (s *Session) Target() string {
	return s.target
}

// GuestCWD returns the guest directory the agent should start in, derived from
// where the session was launched relative to the workspace bind root.
func (s *Session) GuestCWD() string {
	return s.guestCWD
}

// ServeHostPort returns the published host port the agent server is reachable
// at in serve-only mode (0 when not serving).
func (s *Session) ServeHostPort() int {
	return s.serveHostPort
}

// ServePortDeferred reports whether the kept VM has no reachable serve-only
// binding (it publishes none, or its config could not be read), so the agent
// server is unreachable until the VM is recreated.
func (s *Session) ServePortDeferred() bool {
	return s.servePortDeferred
}

// LauncherHomeFiles returns, by VM absolute path, what this run provisioned
// into the home before any edit the agent makes: the launcher's content for the
// agent's main config and the files it overwrites at every start. The bool is
// false when this run did not provision the home completely, so the files are
// not what it holds.
func (s *Session) LauncherHomeFiles() (map[string][]byte, bool) {
	return s.launcherHomeFiles, s.homeProvisioned
}

// ProvisioningGeneration is the key's provisioning generation this run's
// provisioning advanced to; a baseline is recorded only while no later run
// provisioned the home.
func (s *Session) ProvisioningGeneration() uint64 {
	return s.provisioningGeneration
}

// HomeVolume returns the name of the home volume mounted at /home/dev.
func (s *Session) HomeVolume() string {
	return s.homeVolume
}

// ImageDigest returns the content identity of the runner image the connected VM
// runs, which keys the recorded guest login shell. It is empty when that image
// cannot be identified, so an image-keyed cache is bypassed rather than keyed on
// a digest the VM does not run.
func (s *Session) ImageDigest() string {
	return s.imageDigest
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

// AppliedLimits returns the resource limits the run applied.
func (s *Session) AppliedLimits() AppliedLimits {
	return s.appliedLimits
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

// Key returns the state key the session was prepared with: the checkout-scoped
// project slug and the agent. Callers key the notify dedup, the client lease and
// the attach reap off it instead of re-resolving identity from the cwd.
func (s *Session) Key() state.Key {
	return s.key
}

// offerRuntimeHomeMigration is the session-start hook for the opt-in legacy
// home-volume copy: the production default a test overrides through
// options.Seams.RuntimeHomeMigrationOffer. Production always uses
// runtimemigration.Offer.
var offerRuntimeHomeMigration = runtimemigration.Offer

// runtimeHomeMigrationOffer returns the offer to use for this run: the injected
// seam when a test set one, else runtimemigration.Offer.
func runtimeHomeMigrationOffer(seams options.Seams) func(context.Context, msb.Client, termio.UI) error {
	if seams.RuntimeHomeMigrationOffer != nil {
		return seams.RuntimeHomeMigrationOffer
	}
	return offerRuntimeHomeMigration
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
// call, so the hub has no preview mode of its own.
func PrepareSandbox(
	ctx context.Context,
	opts options.RunOptions,
	skipVM bool,
	ui termio.UI,
) (*Session, error) {
	client := msb.Get()
	dclient := docker.Get()
	paths := configpaths.Get()
	// A secret file the home stage would refuse must stop the run before any
	// image or state work.
	if err := envsecret.ValidateSecretFiles(configpaths.ConfigScopes(paths, opts.ConfigSlug)); err != nil {
		return nil, err
	}
	var (
		session          sessionIdentity
		version          versionDecision
		decision         imageDecision
		home             preparedHome
		assessment       reconfigAssessment
		plan             reconfigPlan
		sb               msb.Sandbox
		boot             vm.VMBoot
		sandboxTarget    string
		generation       uint64
		startupKeepAlive func() error
	)
	defer func() { stopPrepareKeepAlive(startupKeepAlive, ui) }()
	stages := []lifecycle.Stage{
		{ID: lifecycle.ResolveIdentity, Run: func() error {
			var err error
			session, err = resolveIdentityAndMounts(&opts, ui)
			return err
		}},
		{ID: lifecycle.ResolveVersion, Run: func() error {
			var err error
			version, err = resolveVersionStage(ctx, client, dclient, session, skipVM, opts, ui)
			return err
		}},
		{ID: lifecycle.PlanImage, Run: func() error {
			var err error
			decision, err = planImageAndReconcile(ctx, dclient, paths, session, version, opts, skipVM, ui)
			return err
		}},
		{ID: lifecycle.EnsureHome, Run: func() error {
			var err error
			home, err = ensureHomeForRun(
				ctx, client, dclient, session, version, &decision, skipVM, opts, ui,
			)
			return err
		}},
		{ID: lifecycle.ResolveImageDisposition, Run: func() error {
			var err error
			assessment, err = resolveImageDispositionStage(
				ctx, paths, dclient, session, version, &decision, home, skipVM, opts, ui,
			)
			return err
		}},
		{ID: lifecycle.EnsureImage, Run: func() error {
			return ensureImageForRun(
				ctx, client, dclient, session, version, &decision, assessment, &home, skipVM, ui,
			)
		}},
		{ID: lifecycle.PlanReconfig, Run: func() error {
			var err error
			plan, opts, err = planReconfigForRun(
				ctx, paths, session, decision.RunInfo, home, assessment, skipVM, opts, ui,
			)
			return err
		}},
		{ID: lifecycle.EnsureVM, Run: func() error {
			// Every project input this run uses has been read by now; one that
			// changed since its approval must not reach the VM.
			if violation := projectguard.Violation(); violation != nil {
				return violation
			}
			var err error
			sb, boot, startupKeepAlive, err = ensureVMStageWithKeepAlive(
				ctx, session, decision.RunInfo, home, plan, skipVM, opts, ui,
			)
			return err
		}},
		{ID: lifecycle.SetupSandbox, Run: func() error {
			var err error
			sandboxTarget, generation, err = setupSandboxStage(
				ctx, session, sb, boot, plan, decision.RunInfo, opts, ui,
			)
			return err
		}},
	}
	if err := lifecycle.Run(opts.Trace, stages); err != nil {
		releaseFailedBackgroundUpgrade(session.key, version, decision, ui)
		return nil, err
	}

	imageDigest := connectedImageDigest(
		decision.RunInfo.Digest, home.homeState.ImageDigest, plan.connectedImageRef, boot,
	)
	prepared := newSession(sb, session, sandboxTarget, imageDigest, opts, plan, boot)
	prepared.provisioningGeneration = generation
	prepared.startupKeepAlive = startupKeepAlive
	startupKeepAlive = nil
	return prepared, nil
}

// releaseFailedBackgroundUpgrade releases an accepted upgrade's offered claim
// when prepare fails before its target was built. A registered background task
// never started and releases its background target; a synchronous upgrade that
// failed or never reached its build releases its offered version. A target that
// was built successfully keeps its claim, and a build-failure path that already
// released skips the repeat release.
func releaseFailedBackgroundUpgrade(
	k state.Key, version versionDecision, decision imageDecision, ui termio.Logger,
) {
	if decision.upgradeClaimReleased {
		return
	}
	if version.backgroundUpgrade {
		if decision.backgroundUpgradeRegistered || !decision.upgradeBuilt {
			releaseAbortedBackgroundUpgrade(k, version.backgroundVersion, ui)
		}
		return
	}
	if version.shallUpgrade && !decision.upgradeBuilt {
		releaseOfferedVersion(k, version.offeredVersion, ui)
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
	plan reconfigPlan,
	skipVM bool,
	opts options.RunOptions,
	ui termio.UI,
) (msb.Sandbox, vm.VMBoot, func() error, error) {
	sb, boot, err := ensureVMStage(ctx, session, imageInfo, home, plan, skipVM, opts, ui)
	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="ensureVMStage returns a nil sandbox and the zero-value vm.VMBootConnected on every error (EnsureProjectVM returns both on error), so RETURN_ZERO of either is the identical value"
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
func stopPrepareKeepAlive(stop func() error, ui termio.UI) {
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
	opts options.RunOptions,
	plan reconfigPlan,
	boot vm.VMBoot,
) *Session {
	resizer, _ := sb.(msb.SandboxResizer)
	launcherHomeFiles, homeProvisioned := launcherHomeFilesOf(plan.configFiles)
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
	return &Session{
		sb:                    sb,
		name:                  vm.ProjectVMName(session.key),
		target:                sandboxTarget,
		cwd:                   session.cwd,
		guestCWD:              session.guestCWD,
		serveHostPort:         opts.ServeHostPort,
		servePortDeferred:     plan.decision.ServePortDeferred,
		key:                   session.key,
		homeVolume:            plan.homeVolume,
		imageDigest:           imageDigest,
		appliedLimits:         appliedLimitsOf(plan.limits),
		resizer:               resizer,
		bootMaxMemoryMiB:      bootMaxMemoryMiB,
		offerBootMaxMemoryMiB: offerBootMaxMemoryMiB,
		launcherHomeFiles:     launcherHomeFiles,
		homeProvisioned:       homeProvisioned,
		// Set by PrepareSandbox from the setup and ensure-vm stages.
		provisioningGeneration: 0, // gomutants:disable INTEGER_INCREMENT reason="PrepareSandbox sets the generation its provisioning returned"
		startupKeepAlive:       nil,
	}
}

// launcherHomeFilesOf reads what a run provisioned into the home from its
// loaded config files, which may be absent.
func launcherHomeFilesOf(configFiles *reprovision.ConfigFiles) (map[string][]byte, bool) {
	if configFiles == nil {
		return nil, false
	}
	return configFiles.LauncherHomeFiles()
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
}

// resolveIdentityStage is the resolve-identity stage: it resolves the physical
// workspace directory, the agent and the workspace identity, and derives the
// effective key and the guest start directory.
func resolveIdentityStage(opts options.RunOptions) (sessionIdentity, error) {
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
	return sessionIdentity{
		cwd:      cwd,
		guestCWD: guestWorkspacePath(identity.BindRoot, cwd),
		agent:    opts.ResolvedAgent,
		identity: identity,
		key:      state.Key{Slug: identity.CheckoutSlug, Agent: opts.ResolvedAgent.Profile.Name()},
	}, nil
}

// versionDecision is what resolve-version hands to the later stages: the
// release to build, whether it is user-provided, whether an upgrade was
// accepted synchronously or deferred to a background target, and the release
// whose upgrade prompt was shown.
type versionDecision struct {
	buildVersion      string
	userProvided      bool
	shallUpgrade      bool
	backgroundUpgrade bool
	backgroundVersion string
	offeredVersion    string
}

// resolveVersionStage is the resolve-version stage. It decides the agent
// version to bake before the image is touched: this may offer an upgrade up
// front, so a normal run never rebuilds the image twice. See
// resolveBuildVersion for the decision rules.
func resolveVersionStage(
	ctx context.Context,
	client msb.Client,
	dclient docker.Client,
	session sessionIdentity,
	skipVM bool,
	opts options.RunOptions,
	ui termio.UI,
) (versionDecision, error) {
	result, err := resolveBuildVersion(
		ctx,
		client,
		dclient,
		session.key,
		session.agent,
		skipVM,
		ui,
		opts,
	)
	if err != nil {
		return versionDecision{}, err
	}
	buildVersion, userProvided := ResolveAgentVersionForBuild(session.key, result.version)
	return versionDecision{
		buildVersion:      buildVersion,
		userProvided:      userProvided,
		shallUpgrade:      result.shallUpgrade,
		backgroundUpgrade: result.backgroundUpgrade,
		backgroundVersion: result.backgroundVersion,
		offeredVersion:    result.offeredVersion,
	}, nil
}

// resolveIdentityAndMounts resolves the workspace identity and adds the shared
// git-dir mount when the session is an outside worktree.
func resolveIdentityAndMounts(opts *options.RunOptions, ui termio.Logger) (sessionIdentity, error) {
	session, err := resolveIdentityStage(*opts)
	if err != nil {
		return sessionIdentity{}, err
	}
	opts.Mounts = withSharedGitDirMount(opts.Mounts, session.identity, ui)
	return session, nil
}

// planImageAndReconcile runs the plan-image stage and clears a pending marker
// superseded by the desired source signature.
func planImageAndReconcile(
	ctx context.Context,
	dclient docker.Client,
	paths configpaths.ConfigPaths,
	session sessionIdentity,
	version versionDecision,
	opts options.RunOptions,
	skipVM bool,
	ui termio.UI,
) (imageDecision, error) {
	decision, err := planImageStage(ctx, dclient, paths, session, version, opts, ui)
	if err != nil {
		// Preserve the decision's upgrade-claim release marker so PrepareSandbox
		// does not release the same claim a second time.
		return decision, err
	}
	reconcileSupersededPendingImage(session.key, decision.Plan.DockerfileID, skipVM, ui)
	return decision, nil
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
	ui termio.UI,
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
// immediately when no current image is present. The returned RunInfo is the
// image this run starts with: the current image when a deferral may keep it, or
// the freshly built target.
func planImageStage(
	ctx context.Context,
	dclient docker.Client,
	paths configpaths.ConfigPaths,
	session sessionIdentity,
	version versionDecision,
	opts options.RunOptions,
	ui termio.UI,
) (imageDecision, error) {
	image.WarnIgnoredProjectConfig(paths, ui)
	fail := func(err error) (imageDecision, error) {
		released := false
		if version.shallUpgrade || version.backgroundUpgrade {
			releaseOfferedVersion(session.key, version.offeredVersion, ui)
			released = true
		}
		var zeroPlan image.ImagePlan
		var zeroInfo image.ImageInfo
		//exhaustruct:ignore // only the release flag is meaningful on an error return
		return imageDecision{
			Plan:                        zeroPlan,
			RunInfo:                     zeroInfo,
			Materialized:                false,
			Disposition:                 imageDispositionNow,
			backgroundUpgradeRegistered: false,
			upgradeBuilt:                false,
			upgradeClaimReleased:        released,
		}, fmt.Errorf("ensuring image failed: %w", err)
	}
	plan, err := planRunnerImage(
		ctx, dclient, paths, session, opts, version.buildVersion, version.userProvided, ui,
	)
	if err != nil {
		return fail(err)
	}
	decision := imageDecision{
		Plan:                        plan,
		RunInfo:                     plan.Current,
		Materialized:                false,
		Disposition:                 imageDispositionNow,
		backgroundUpgradeRegistered: false,
		upgradeBuilt:                false,
		upgradeClaimReleased:        false,
	}
	if plan.HasCurrent {
		return decision, nil
	}
	if version.backgroundUpgrade {
		// The current image vanished after the upgrade check: build the
		// accepted upgrade now rather than materializing the older version.
		plan, err = planRunnerImage(
			ctx, dclient, paths, session, opts, version.backgroundVersion, version.userProvided, ui,
		)
		if err != nil {
			return fail(err)
		}
		decision.Plan = plan
	}
	info, err := image.BuildImage(ctx, dclient, plan, ui)
	if err != nil {
		return fail(err)
	}
	decision.RunInfo = info
	decision.Materialized = true
	if version.shallUpgrade || version.backgroundUpgrade {
		decision.upgradeBuilt = true
		ui.Verbosef("runner image rebuilt with a newer %s version", session.agent.Profile.Name())
	}
	return decision, nil
}

// ensureImageForRun runs the ensure-image stage: it materializes the planned
// image when the disposition is now, then commits any deferred fresh home from
// the final run image.
func ensureImageForRun(
	ctx context.Context,
	client msb.Client,
	dclient docker.Client,
	session sessionIdentity,
	version versionDecision,
	decision *imageDecision,
	assessment reconfigAssessment,
	home *preparedHome,
	skipVM bool,
	ui termio.UI,
) error {
	if err := materializeImageDecision(
		ctx, dclient, session, version, decision, assessment, home, skipVM, ui,
	); err != nil {
		return err
	}
	return commitPendingFreshHome(
		ctx, client, session.key, decision.RunInfo, version.offeredVersion, home, ui,
	)
}

// materializeImageDecision is the ensure-image stage: it materializes the
// planned target when the disposition is now (the absent-image case was already
// materialized by plan-image), records the final image's agent version for an
// existing or recovered home, and otherwise keeps the current image. For a
// deferred fresh home, commitPendingFreshHome records the volume, agent version,
// and offered mark. It logs the image the run uses.
func materializeImageDecision(
	ctx context.Context,
	dclient docker.Client,
	session sessionIdentity,
	version versionDecision,
	decision *imageDecision,
	assessment reconfigAssessment,
	home *preparedHome,
	skipVM bool,
	ui termio.UI,
) error {
	if decision.Disposition != imageDispositionNow ||
		decision.Materialized || !decision.Plan.NeedsBuild {
		finishNoBuildImageDecision(
			session, version, decision, assessment, home, skipVM, ui,
		)
		ui.Verbosef("Using image '%s' (digest=%s)", decision.RunInfo.Ref, decision.RunInfo.Digest)
		return nil
	}
	info, err := buildPlannedImage(ctx, dclient, session, version, decision, ui)
	if err != nil {
		return err
	}
	if !home.pendingHomeCreate {
		persistAgentVersion(session.key, info.AgentVersion, ui)
		if !skipVM && home.freshState && assessment.live.handle == nil {
			alignFreshHomeImage(session.key, info.Digest, home, ui)
		}
	}
	ui.Verbosef("Using image '%s' (digest=%s)", decision.RunInfo.Ref, decision.RunInfo.Digest)
	return nil
}

// finishNoBuildImageDecision records the reuse/alignment writes for the
// early-return branch of materializeImageDecision.
func finishNoBuildImageDecision(
	session sessionIdentity,
	version versionDecision,
	decision *imageDecision,
	assessment reconfigAssessment,
	home *preparedHome,
	skipVM bool,
	ui termio.UI,
) {
	reusedCurrent := decision.Disposition == imageDispositionNow &&
		!decision.Materialized && !decision.Plan.NeedsBuild
	if reusedCurrent {
		image.LogReuseDecision(ui, decision.Plan)
		if version.shallUpgrade || version.backgroundUpgrade {
			decision.upgradeBuilt = true
		}
	}
	if decision.Disposition == imageDispositionNow && !decision.Materialized &&
		version.backgroundUpgrade && !home.pendingHomeCreate {
		persistAgentVersion(session.key, decision.RunInfo.AgentVersion, ui)
		if !skipVM && home.freshState && assessment.live.handle == nil {
			alignFreshHomeImage(session.key, decision.RunInfo.Digest, home, ui)
		}
	}
}

// buildPlannedImage builds decision.Plan through BuildImage and updates the
// decision to the materialized target. The fresh-home path calls it from
// ensure-image before commitPendingFreshHome copies the image's /home/dev, so a
// new volume never prefills from a stale image that this run then replaces.
func buildPlannedImage(
	ctx context.Context,
	dclient docker.Client,
	session sessionIdentity,
	version versionDecision,
	decision *imageDecision,
	ui termio.UI,
) (image.ImageInfo, error) {
	info, err := image.BuildImage(ctx, dclient, decision.Plan, ui)
	if err != nil {
		if version.shallUpgrade || version.backgroundUpgrade {
			releaseOfferedVersion(session.key, version.offeredVersion, ui)
			decision.upgradeClaimReleased = true
		}
		return image.ImageInfo{}, fmt.Errorf("ensuring image failed: %w", err)
	}
	if version.shallUpgrade || version.backgroundUpgrade {
		decision.upgradeBuilt = true
		ui.Verbosef("runner image rebuilt with a newer %s version", session.agent.Profile.Name())
	}
	decision.RunInfo = info
	decision.Materialized = true
	decision.Plan.Current = info
	decision.Plan.HasCurrent = true
	decision.Plan.NeedsBuild = false
	decision.Plan.Reasons = nil
	return info, nil
}

// alignFreshHomeImage keeps a home state created in this run from recording the
// pre-build current image when this run then materializes a new target for a
// fresh VM.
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

// ensureImageHook is the image entry point ensureImageStage calls. It is a
// package var so the stage's test can capture the build options without a
// docker daemon.
var ensureImageHook = image.EnsureImage

// ensureImageStage is the eager ensure-image stage seam: it builds or reuses
// the runner image at the decided version and loads it into microsandbox. The
// image build receives the session's bind root for the build CA containment
// check.
//
//deadcode:ignore reason="eager EnsureImage stage seam retained for tests outside PrepareSandbox's plan/materialize flow"
func ensureImageStage(
	ctx context.Context,
	dclient docker.Client,
	paths configpaths.ConfigPaths,
	session sessionIdentity,
	version versionDecision,
	opts options.RunOptions,
	ui termio.UI,
) (image.ImageInfo, error) {
	imageInfo, err := ensureImageHook(
		ctx,
		dclient,
		paths,
		session.agent.Profile,
		session.key.Slug,
		image.ReadProjectDockerfile(paths),
		buildOptions(opts, version.buildVersion, opts.Rebuild, version.userProvided, session.identity.BindRoot),
		ui,
	)
	if err != nil {
		return image.ImageInfo{}, fmt.Errorf("ensuring image failed: %w", err)
	}
	if version.shallUpgrade {
		ui.Verbosef("runner image rebuilt with a newer %s version", session.agent.Profile.Name())
	}
	ui.Verbosef("Using image '%s' (digest=%s)", imageInfo.Ref, imageInfo.Digest)
	return imageInfo, nil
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
	// copies that image's /home/dev. homeVolume and homeState hold a provisional
	// snapshot used by assessment and disposition until then.
	pendingHomeCreate bool
}

// freshHomeSentinelHomeVolume stands in for the not-yet-created fresh home
// volume while the image disposition is resolved. Any live VM whose home mount
// differs from it needs a recreate, keeping deferral ineligible as the real
// fresh volume will.
const freshHomeSentinelHomeVolume = "pending-fresh-home-volume"

// ensureHomeForRun runs the ensure-home stage. For an existing or recovered home
// it resolves and commits the volume as before. For a fresh home it runs the
// blockers first and returns a provisional fingerprint-seeded state; the volume
// is created and prefilled in ensure-image from the final run image, after the
// disposition decides whether that image is built now or kept for a background
// rebuild.
func ensureHomeForRun(
	ctx context.Context,
	client msb.Client,
	dclient docker.Client,
	session sessionIdentity,
	version versionDecision,
	decision *imageDecision,
	skipVM bool,
	opts options.RunOptions,
	ui termio.UI,
) (preparedHome, error) {
	if skipVM {
		return ensureHomeStage(
			ctx, client, dclient, session.key, decision.RunInfo,
			version.offeredVersion, skipVM, opts, ui,
		)
	}
	env, fingerprints, freshState, err := loadHomeInputs(session.key, opts, ui)
	if err != nil {
		return preparedHome{}, err
	}
	if err = runRuntimeHomeMigrationOffer(
		ctx, client, ui, runtimeHomeMigrationOffer(opts.Seams),
	); err != nil {
		return preparedHome{}, err
	}
	recovered := liveHomeVolume(ctx, client, session.key, ui)
	_, create, err := volume.PreviewHomeVolume(ctx, client, session.key, recovered)
	if err != nil {
		return preparedHome{}, fmt.Errorf("plan home volume: %w", err)
	}
	if create {
		homeState := fingerprints.Apply(
			state.NewHomeState(freshHomeSentinelHomeVolume, decision.RunInfo.Digest),
		)
		return preparedHome{
			env:               env,
			fingerprints:      fingerprints,
			client:            client,
			dclient:           dclient,
			volumes:           volume.NewManager(dclient),
			homeVolume:        freshHomeSentinelHomeVolume,
			homeState:         homeState,
			freshState:        freshState,
			pendingHomeCreate: true,
		}, nil
	}
	volumes, homeVolume, homeState, err := resolveHomeVolume(
		ctx, client, dclient, session.key, decision.RunInfo, false, fingerprints, recovered, ui,
	)
	if err != nil {
		return preparedHome{}, err
	}
	persistOfferedVersion(session.key, version.offeredVersion, ui)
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
	offeredVersion string,
	home *preparedHome,
	ui termio.UI,
) error {
	if !home.pendingHomeCreate {
		return nil
	}
	recovered := liveHomeVolume(ctx, client, k, ui)
	volumes, homeVolume, homeState, err := resolveHomeVolume(
		ctx, client, home.dclient, k, imageInfo, false, home.fingerprints, recovered, ui,
	)
	if err != nil {
		return err
	}
	home.volumes = volumes
	home.homeVolume = homeVolume
	home.homeState = homeState
	home.pendingHomeCreate = false
	persistOfferedVersion(k, offeredVersion, ui)
	persistAgentVersion(k, imageInfo.AgentVersion, ui)
	return nil
}

// ensureHomeStage is the ensure-home stage: it loads the host env/secret files,
// resolves the home volume and, once state exists, records the deferred
// offered-upgrade mark and the baked agent version.
func ensureHomeStage(
	ctx context.Context,
	client msb.Client,
	dclient docker.Client,
	k state.Key,
	imageInfo image.ImageInfo,
	offeredVersion string,
	skipVM bool,
	opts options.RunOptions,
	ui termio.UI,
) (preparedHome, error) {
	env, fingerprints, freshState, err := loadHomeInputs(k, opts, ui)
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
	persistOfferedVersion(k, offeredVersion, ui)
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
	}, nil
}

// loadHomeInputs loads the host env/secret files once and reports whether the
// key's home state is absent or unreadable for this run.
func loadHomeInputs(
	k state.Key, opts options.RunOptions, ui termio.UI,
) (envsecret.EnvSecrets, state.Fingerprints, bool, error) {
	env, fingerprints, err := loadEnvFingerprints(opts, ui)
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
	homeVolume        string
	// limits are the run's resource limits, including raises accepted while
	// planning.
	limits plannedLimits
	// bootMaxMemoryMiB is the live VM's creation-time memory ceiling (0 when the
	// plan stage could not read it).
	bootMaxMemoryMiB uint32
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

func (l plannedLimits) applyTo(opts options.RunOptions) options.RunOptions {
	opts.Memory = l.memory
	opts.DiskSize = l.diskSize
	opts.WorkspaceQuota = l.workspaceQuota
	opts.TmpSize = l.tmpSize
	opts.MemoryAutogrowEnabled = l.autogrowEnabled
	opts.MemoryAutogrowMax = l.autogrowMax
	return opts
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
	ui termio.UI,
) (reconfigAssessment, error) {
	// Reject the unexpressible `intercept-tls: off` + secrets combination here,
	// before any prompt or VM read: the runtime re-enables interception to
	// substitute secret placeholders, so a recreate cannot honour `off`, and the
	// user must not be prompted for one that will fail.
	if err := opts.Network.ValidateWithSecrets(len(home.env.Secrets) > 0); err != nil {
		return reconfigAssessment{}, fmt.Errorf("network config: %w", err)
	}
	configFiles, err := reprovision.LoadConfigFiles(session.agent, opts.ConfigSlug, ui, provisionHostConfig(opts))
	if err != nil {
		return reconfigAssessment{}, err
	}
	reprovision.WarnUnprovisionedDependencies(
		session.agent, configFiles, mounts.MountTargets(opts.Mounts), provisionHostConfig(opts), ui,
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
		raised, enabled, ceiling := detectAndOfferMemoryRaise(
			ctx,
			live,
			session.key,
			opts,
			home.homeState,
			paths,
			ui,
		)
		if raised != "" {
			opts.Memory = raised
		}
		if enabled {
			opts.MemoryAutogrowEnabled = true
		}
		if ceiling != "" {
			opts.MemoryAutogrowMax = ceiling
		}
		opts = detectAndOfferDiskRaise(session.key, opts, home.homeState, paths, ui)
	}
	return reconfigAssessment{configFiles: configFiles, live: live, opts: opts}, nil
}

// resolveImageDispositionStage assesses the reconfiguration facts once and
// resolves the image disposition against them. A background choice registers
// the outliving rebuild task after the final eligibility check and falls back
// to now when no registrar is available.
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
	ui termio.UI,
) (reconfigAssessment, error) {
	assessment, err := assessReconfig(ctx, paths, session, home, skipVM, opts, ui)
	if err != nil {
		return reconfigAssessment{}, err
	}
	if version.backgroundUpgrade {
		return assessment, resolveBackgroundUpgradeDisposition(
			ctx, paths, dclient, session, version, decision, assessment, home, skipVM, ui,
		)
	}
	eligible := imageDeferralEligible(assessment, decision.RunInfo, home, skipVM)
	chosen, remember, err := resolveImageDisposition(imageDispositionRequest{
		Plan:     decision.Plan,
		Opts:     assessment.opts,
		Key:      session.key,
		Paths:    paths,
		UI:       ui,
		Eligible: eligible,
		ForceNow: version.shallUpgrade,
	})
	if err != nil {
		return reconfigAssessment{}, err
	}
	disposition := chosen
	if disposition == imageDispositionBackground {
		job := image.BackgroundJob{
			Key:          session.key,
			Plan:         decision.Plan,
			Trigger:      backgroundTriggerStale,
			AgentVersion: decision.Plan.AgentVersion,
		}
		if !registerBackgroundBuild(assessment.opts, dclient, home.client, job, nil) {
			disposition = imageDispositionNow
		} else {
			ui.Verbosef("runner image '%s' rebuild deferred to background", decision.Plan.Tag)
		}
	}
	reportConfiguredImageRebuild(ui, assessment.opts, decision.Plan, disposition)
	if remember && disposition == chosen {
		offerRememberImageRebuild(ui, paths, assessment.opts, session.key, disposition)
	}
	decision.Disposition = disposition
	return assessment, nil
}

// resolveBackgroundUpgradeDisposition handles an upgrade whose user chose the
// background choice: it plans the newer version's target snapshot and
// revalidates eligibility against the final assessed configuration. Only an
// eligible job is registered; otherwise the accepted upgrade falls back to
// materializing now rather than being dropped. The current run keeps its image
// when the job is registered.
func resolveBackgroundUpgradeDisposition(
	ctx context.Context,
	paths configpaths.ConfigPaths,
	dclient docker.Client,
	session sessionIdentity,
	version versionDecision,
	decision *imageDecision,
	assessment reconfigAssessment,
	home preparedHome,
	skipVM bool,
	ui termio.UI,
) error {
	if !decision.Plan.HasCurrent {
		// plan-image already materialized the fallback target because the
		// current image was absent.
		decision.Disposition = imageDispositionNow
		return nil
	}
	upgradePlan, err := planRunnerImage(
		ctx, dclient, paths, session, assessment.opts,
		version.backgroundVersion, version.userProvided, ui,
	)
	if err != nil {
		return fmt.Errorf("ensuring image failed: %w", err)
	}
	eligible := imageDeferralEligible(assessment, decision.RunInfo, home, skipVM)
	if eligible {
		job := image.BackgroundJob{
			Key:          session.key,
			Plan:         upgradePlan,
			Trigger:      backgroundTriggerUpgrade,
			AgentVersion: version.backgroundVersion,
		}
		if registerBackgroundBuild(
			assessment.opts,
			dclient,
			home.client,
			job,
			func(_ context.Context, reporter termio.Reporter) {
				releaseOfferedVersion(session.key, version.backgroundVersion, reporter)
			},
		) {
			decision.Disposition = imageDispositionBackground
			decision.backgroundUpgradeRegistered = true
			ui.Verbosef("runner image '%s' upgrade deferred to background", upgradePlan.Tag)
			return nil
		}
	}
	decision.Plan = upgradePlan
	decision.Materialized = false
	if !upgradePlan.NeedsBuild {
		decision.RunInfo = upgradePlan.Current
	}
	return nil
}

// imageDeferralEligible reports whether the current image can be kept for this
// run: the project VM is running and the pure reconfig plan on the current
// image does not require a recreate.
func imageDeferralEligible(
	assessment reconfigAssessment,
	current image.ImageInfo,
	home preparedHome,
	skipVM bool,
) bool {
	if skipVM || assessment.live.handle == nil ||
		assessment.live.handle.Status() != msb.SandboxStatusRunning {
		return false
	}
	plan, _ := buildReconfigPlan(
		assessment.opts,
		current,
		home.homeVolume,
		home.homeState,
		assessment.configFiles,
		home.env,
		assessment.live,
	)
	return !plan.Recreate
}

// planReconfigStage is the plan-reconfig stage wrapper used by direct callers
// and tests: it assesses the reconfiguration facts and then resolves the final
// decision and home action.
//
//deadcode:ignore reason="plan-reconfig stage wrapper retained for tests and callers outside PrepareSandbox's assessed flow"
//nolint:unparam // preserves the stage wrapper signature for tests that pass an empty image
func planReconfigStage(
	ctx context.Context,
	paths configpaths.ConfigPaths,
	session sessionIdentity,
	imageInfo image.ImageInfo,
	home preparedHome,
	skipVM bool,
	opts options.RunOptions,
	ui termio.UI,
) (reconfigPlan, error) {
	assessment, err := assessReconfig(ctx, paths, session, home, skipVM, opts, ui)
	if err != nil {
		return reconfigPlan{}, err
	}
	return planReconfigFromAssessment(ctx, paths, session, imageInfo, home, assessment, skipVM, ui)
}

// planReconfigForRun runs the plan-reconfig stage and resolves the serve-only
// host port into the returned options.
func planReconfigForRun(
	ctx context.Context,
	paths configpaths.ConfigPaths,
	session sessionIdentity,
	imageInfo image.ImageInfo,
	home preparedHome,
	assessment reconfigAssessment,
	skipVM bool,
	opts options.RunOptions,
	ui termio.UI,
) (reconfigPlan, options.RunOptions, error) {
	plan, err := planReconfigFromAssessment(
		ctx, paths, session, imageInfo, home, assessment, skipVM, ui,
	)
	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="every caller discards the options when the error is non-nil, so zeroing opts is unobservable"
		return reconfigPlan{}, opts, err
	}
	opts.Recreate = plan.decision.Recreate
	serveHostPort, err := resolveServeHostPort(opts, plan.decision.ServeHostPort)
	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="every caller discards the options when the error is non-nil, so zeroing opts is unobservable"
		return reconfigPlan{}, opts, err
	}
	opts.ServeHostPort = serveHostPort
	return plan, opts, nil
}

// planReconfigFromAssessment is the plan-reconfig stage: it resolves the final
// recreate/restart decision against the assessed live VM and applies the
// resulting home-volume action.
func planReconfigFromAssessment(
	ctx context.Context,
	paths configpaths.ConfigPaths,
	session sessionIdentity,
	imageInfo image.ImageInfo,
	home preparedHome,
	assessment reconfigAssessment,
	skipVM bool,
	ui termio.UI,
) (reconfigPlan, error) {
	opts := assessment.opts
	decision, err := resolveReconfigDecision(
		ctx, home.volumes, session.key, opts, imageInfo, home.homeVolume, home.homeState,
		assessment.configFiles, home.env, assessment.live,
		homeVolumePolicy(paths, opts, session.key, skipVM), ui,
	)
	if err != nil {
		return reconfigPlan{}, err
	}

	homeVolume, err := applyReconfigHomeAction(
		ctx, home.client, home.volumes, session.key, home.homeVolume, imageInfo, skipVM, decision, ui,
	)
	if err != nil {
		return reconfigPlan{}, err
	}
	ui.Verbosef("recreate: %v, restart: %v", decision.Recreate, decision.Restart)
	connectedImageRef := ""
	if assessment.live.config != nil {
		connectedImageRef = assessment.live.config.Image
	}
	return reconfigPlan{
		configFiles:       assessment.configFiles,
		existingVM:        assessment.live.handle,
		connectedImageRef: connectedImageRef,
		decision:          decision,
		homeVolume:        homeVolume,
		limits:            plannedLimitsOf(opts),
		bootMaxMemoryMiB:  bootMaxMemoryMiB(assessment.live),
	}, nil
}

// ensureVMStage is the ensure-vm stage: it creates, starts, recreates or
// reconnects the project VM and, on creation, persists the fingerprints.
func ensureVMStage(
	ctx context.Context,
	session sessionIdentity,
	imageInfo image.ImageInfo,
	home preparedHome,
	plan reconfigPlan,
	skipVM bool,
	opts options.RunOptions,
	ui termio.UI,
) (msb.Sandbox, vm.VMBoot, error) {
	// The plan's limits include raises accepted while planning.
	opts = plan.limits.applyTo(opts)
	sb, boot, err := vm.EnsureProjectVM(ctx, vm.ProjectVMCreation{
		Client:       home.client,
		DockerClient: home.dclient,
		Options:      opts,
		Image:        imageInfo,
		HomeVolume:   plan.homeVolume,
		RepoPath:     session.identity.BindRoot,
		Key:          session.key,
		Existing:     plan.existingVM,
		RepoSlug:     session.identity.RepoSlug,
		SkipVM:       skipVM,
		Env:          home.env,
		UI:           ui,
		Seams:        opts.Seams,
	})
	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="EnsureProjectVM returns vm.VMBootConnected (the vm.VMBoot zero value, the first iota constant) on every error path, so a RETURN_ZERO replacement of boot is the identical constant"
		return nil, boot, err
	}
	if boot == vm.VMBootCreated {
		persistConfigHashes(session.key, home.fingerprints, ui)
	}
	return sb, boot, nil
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
	ui termio.UI,
) (string, uint64, error) {
	if sb == nil {
		ui.Infof("VM lifecycle skipped (--dry-run-vm)")
		ui.Verbosef("attach target: %s", session.guestCWD)
		return session.guestCWD, 0, nil
	}
	var generation uint64
	guard := func(provision func()) {
		generation = guardWriteBackBaseline(session.key, plan.configFiles, provision, ui)
	}
	sandboxTarget, err := vm.SetUpSandbox(
		ctx,
		session.key,
		sb,
		session.agent,
		opts,
		opts.Seams,
		plan.configFiles,
		ui,
		plan.decision.Restart,
		boot,
		imageInfo.Digest,
		session.guestCWD,
		guard,
	)
	if err != nil {
		return "", 0, err // gomutants:disable INTEGER_INCREMENT reason="a failed stage's results are discarded"
	}
	reportActivePorts(opts, plan, ui)
	ui.Verbosef("attach target: %s", sandboxTarget)
	return sandboxTarget, generation, nil
}

// guardWriteBackBaseline provisions the home through learn.GuardProvisioning
// for an agent with a write-back policy, which drops the strict write-back
// baseline of the key's learning session once this run provisioned different
// agent config, or not all of it, and tells the user why that session's
// config will not be saved. It returns the provisioning generation.
func guardWriteBackBaseline(
	k state.Key, configFiles *reprovision.ConfigFiles, provision func(), ui termio.Logger,
) uint64 {
	policy, hasPolicy := transfer.WriteBackPolicyFor(k.Agent)
	if !hasPolicy {
		provision()
		return 0
	}
	generation, err := learn.GuardProvisioning(k, policy, func() (map[string][]byte, bool) {
		provision()
		return launcherHomeFilesOf(configFiles)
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
		// Route the image build's release resolution through the prepare seam
		// (buildVersionResolver by default, or the injected options.Seams
		// AgentLatestVersion), which defaults to the same agentLatestVersion
		// lookup the upgrade check uses.
		ResolveVersion:      agentVersionResolverFor(opts.Seams),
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
// path relative to the bind root, appended with POSIX separators. A cwd that
// cannot be related to the bind root starts at the workspace mount path.
func guestWorkspacePath(bindRoot, cwd string) string {
	rel, err := filepath.Rel(bindRoot, cwd)
	if err != nil {
		return mounts.WorkspaceMountPath
	}
	return path.Join(mounts.WorkspaceMountPath, filepath.ToSlash(rel))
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
// published port), else a free probe, so the VM-creation binding (read from
// opts.ServeHostPort) and the serve message (read from the Session) agree on
// the very first run. It errors when no free host port remains in the probe
// range: publishing the agent server is then impossible, and a silent fallback
// would hand out a port that is already taken.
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
	ui termio.UI,
	offerMigration func(context.Context, msb.Client, termio.UI) error,
) (*volume.Manager, string, state.HomeState, error) {
	if err := runRuntimeHomeMigrationOffer(ctx, client, ui, offerMigration); err != nil {
		return nil, "", state.HomeState{}, err
	}
	recovered := liveHomeVolume(ctx, client, k, ui)
	return resolveHomeVolume(ctx, client, dclient, k, imageInfo, skipVM, fingerprints, recovered, ui)
}

// runRuntimeHomeMigrationOffer offers the opt-in legacy home-volume copy. A
// pending migration is a deliberate block, not an offer failure, so it is
// returned unwrapped.
func runRuntimeHomeMigrationOffer(
	ctx context.Context,
	client msb.Client,
	ui termio.UI,
	offerMigration func(context.Context, msb.Client, termio.UI) error,
) error {
	if err := offerMigration(ctx, client, ui); err != nil {
		if errors.Is(err, runtimemigration.ErrMigrationPending) {
			return err
		}
		return fmt.Errorf("runtime home migration offer failed: %w", err)
	}
	return nil
}

// resolveHomeVolume resolves the home volume and its state from the already
// observed live-VM volume, prefilling a fresh one with imageInfo when needed.
func resolveHomeVolume(
	ctx context.Context,
	client msb.Client,
	dclient docker.Client,
	k state.Key,
	imageInfo image.ImageInfo,
	skipVM bool,
	fingerprints state.Fingerprints,
	recoveredVolume string,
	ui termio.UI,
) (*volume.Manager, string, state.HomeState, error) {
	volumes := volume.NewManager(dclient)
	homeVol, vs, err := volumes.ResolveHomeVolume(
		ctx, client, k, imageInfo, skipVM, fingerprints, recoveredVolume, ui,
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

// persistOfferedVersion records that the given release's upgrade prompt has been
// shown, once the home volume is resolved. pendingUpgrade records it directly
// when a state file already exists; this deferred record covers the case where
// the state was recreated by home resolution in this same run, so a "don't
// remind again" choice still sticks.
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

// liveHomeVolume returns the home volume currently mounted by the project VM,
// or "" when the project has no VM or its mounts cannot be read. It lets home
// resolution recover the volume when the state file was lost. The
// mount is read from the VM's persisted config, because the SDK's Config()
// leaves cfg.Volumes empty on a read-back (specs/vm/live-mount-readback.md). A
// not-found VM is expected (first run); any other lookup error is logged so a
// transient failure is visible rather than silently orphaning the volume.
func liveHomeVolume(ctx context.Context, client msb.Client, k state.Key, ui termio.Logger) string {
	volume, _, err := vm.ProjectVMHomeVolume(ctx, client, k)
	if err != nil {
		ui.Verbosef("project VM lookup for home-volume recovery failed: %v (continuing)", err)
		return ""
	}
	return volume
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

// loadEnvFingerprints reads the host env and secret files once per run and
// derives the VM-config fingerprints from that single read, so the persisted
// fingerprints and the env/secrets baked into a newly created VM cannot
// disagree. The host-derived environment defaults are merged under the
// configured values, so a configured value wins.
func loadEnvFingerprints(
	opts options.RunOptions,
	ui termio.Logger,
) (envsecret.EnvSecrets, state.Fingerprints, error) {
	scopes := configpaths.ConfigScopes(configpaths.Get(), opts.ConfigSlug)
	env, err := envsecret.LoadEnvAndSecrets(ui, scopes, opts.AllowPlaceholderFor)
	if err != nil {
		return envsecret.EnvSecrets{}, state.Fingerprints{}, err
	}
	env.Vars = hostenv.Under(env.Vars, hostEnvDefaultsFor(opts.Seams)(scopes))
	return env, desiredFingerprints(opts, env), nil
}

// desiredFingerprints builds the VM-config fingerprints for the current run:
// the one computation that seeds a fresh home volume's state (avoiding a
// fingerprint-less state beside a VM) and that persistConfigHashes records
// after a VM is created. Building it once keeps the two in lock-step; the env
// and secrets are the caller's single load, so the host files are not re-read
// (nor re-warned about) per consumer.
func desiredFingerprints(opts options.RunOptions, env envsecret.EnvSecrets) state.Fingerprints {
	return state.Fingerprints{
		Env:     state.BuildEnvState(env.Vars),
		Secret:  state.BuildSecretState(env.Secrets),
		Network: state.BuildNetworkState(opts.Network),
		Mount:   state.BuildMountState(opts.Mounts),
	}
}

// persistConfigHashes records the desired env/secret/network/mount
// fingerprints when a project VM is freshly created (or recreated), so
// subsequent runs can detect changes. It persists the fingerprints computed by
// desiredFingerprints, so the seeded and persisted sets cannot diverge.
func persistConfigHashes(k state.Key, fingerprints state.Fingerprints, ui termio.Logger) {
	if err := persistFingerprints(k, fingerprints); err != nil {
		ui.Warnf("persisting config fingerprints on VM creation: %v (continuing)", err)
	}
}

// provisionHostConfig reports whether the agent's host config files should be
// copied into the VM. A nil option enables it, kept as the internal contract;
// the CLI always sets the option from the resolved config, whose default is
// off (provisioning is opt-in).
func provisionHostConfig(opts options.RunOptions) bool {
	if opts.ProvisionHostConfig == nil {
		return true
	}
	return *opts.ProvisionHostConfig
}
