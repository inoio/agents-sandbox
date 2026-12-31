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
	"github.com/inoio/agents-sandbox/internal/sandbox/lifecycle"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/ports"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/runtimemigration"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretbinding"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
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
	client, dclient, paths := msb.Get(), docker.Get(), configpaths.Get()
	// The identity stage may adopt a legacy identity, destroying its VM, so a
	// secret file the home stage would refuse must stop the run first.
	if err := envsecret.ValidateSecretFiles(configpaths.ConfigScopes(paths, opts.ConfigSlug)); err != nil {
		return nil, err
	}
	// Reject a provisioning write beneath a configured bind mount before the
	// identity stage can adopt a legacy identity (which stops a legacy VM or
	// moves state), and reuse the loaded config later when the effective config
	// slug does not change.
	var earlyConfigFiles *reprovision.ConfigFiles
	if err := earlyMountCheckConfigFiles(opts, ui, &earlyConfigFiles); err != nil {
		return nil, err
	}
	earlyConfigSlug := opts.ConfigSlug
	var (
		session          sessionIdentity
		version          versionDecision
		imageInfo        image.ImageInfo
		home             preparedHome
		plan             reconfigPlan
		sb               msb.Sandbox
		boot             vm.VMBoot
		sandboxTarget    string
		startupKeepAlive func() error
	)
	defer func() { stopPrepareKeepAlive(startupKeepAlive, ui) }()
	stages := []lifecycle.Stage{
		{ID: lifecycle.ResolveIdentity, Run: func() error {
			var err error
			session, err = resolveIdentityForRun(
				ctx, client, paths, &opts, skipVM, earlyConfigFiles, earlyConfigSlug, ui,
			)
			return err
		}},
		{ID: lifecycle.ResolveVersion, Run: func() error {
			var err error
			version, err = resolveVersionStage(ctx, dclient, session, opts, ui)
			return err
		}},
		{ID: lifecycle.EnsureImage, Run: func() error {
			var err error
			imageInfo, err = ensureImageStage(ctx, dclient, paths, session, version, opts, ui)
			return err
		}},
		{ID: lifecycle.EnsureHome, Run: func() error {
			var err error
			home, err = ensureHomeStage(
				ctx,
				client,
				dclient,
				session.key,
				imageInfo,
				version.offeredVersion,
				skipVM,
				opts,
				ui,
			)
			return err
		}},
		{ID: lifecycle.PlanReconfig, Run: func() error {
			var err error
			plan, err = planReconfigStage(ctx, paths, session, imageInfo, home, skipVM, opts, ui)
			if err != nil {
				return err
			}
			opts.Recreate = plan.decision.Recreate
			opts.ServeHostPort = plan.serveHostPort
			return nil
		}},
		{ID: lifecycle.EnsureVM, Run: func() error {
			// Every project input this run uses has been read by now; one that
			// changed since its approval must not reach the VM.
			if violation := projectguard.Violation(); violation != nil {
				return violation
			}
			var err error
			sb, boot, startupKeepAlive, err = ensureVMStageWithKeepAlive(
				ctx, session, imageInfo, home, &plan, skipVM, opts, ui,
			)
			return err
		}},
		{ID: lifecycle.SetupSandbox, Run: func() error {
			var err error
			sandboxTarget, err = setupSandboxStage(ctx, session, sb, boot, plan, imageInfo, opts, ui)
			return err
		}},
	}
	if err := lifecycle.Run(opts.Trace, stages); err != nil {
		return nil, err
	}

	imageDigest := connectedImageDigest(
		imageInfo.Digest, home.homeState.ImageDigest, plan.connectedImageRef, boot,
	)
	prepared := newSession(sb, session, sandboxTarget, imageDigest, plan, boot)
	prepared.startupKeepAlive, startupKeepAlive = startupKeepAlive, nil
	return prepared, nil
}

// ensureVMStageWithKeepAlive runs ensure-vm and, when it yields a VM, starts
// the startup keeper before setup-sandbox runs.
func ensureVMStageWithKeepAlive(
	ctx context.Context,
	session sessionIdentity,
	imageInfo image.ImageInfo,
	home preparedHome,
	plan *reconfigPlan,
	skipVM bool,
	opts options.RunOptions,
	ui termio.UI,
) (msb.Sandbox, vm.VMBoot, func() error, error) {
	sb, boot, err := ensureVMStage(ctx, session, imageInfo, home, plan, skipVM, opts, ui)
	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="ensureVMStage returns a nil sandbox and the zero-value vm.VMBootConnected on every error (EnsureProjectVM returns both on error), so RETURN_ZERO of either is the identical value"
		return sb, boot, nil, err
	}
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
	plan reconfigPlan,
	boot vm.VMBoot,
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
		sb:                    sb,
		name:                  vm.ProjectVMName(session.key),
		target:                sandboxTarget,
		cwd:                   session.cwd,
		guestCWD:              session.guestCWD,
		serveHostPort:         plan.serveHostPort,
		servePortDeferred:     plan.decision.ServePortDeferred,
		key:                   session.key,
		homeVolume:            homeVolume,
		imageDigest:           imageDigest,
		appliedLimits:         appliedLimitsOf(plan.limits),
		resizer:               resizer,
		bootMaxMemoryMiB:      bootMaxMemoryMiB,
		offerBootMaxMemoryMiB: offerBootMaxMemoryMiB,
		startupKeepAlive:      nil,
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
	// configFiles is the provisioning config loaded by resolve-identity when a
	// configured bind mount exists, so a write conflict aborts before any state
	// or VM work and does not reload the config later.
	configFiles *reprovision.ConfigFiles
}

// earlyMountCheckConfigFiles loads the provisioning config and checks it against
// the configured mounts before the identity stage runs. Without configured
// mounts or a resolved profile there is nothing to check here.
func earlyMountCheckConfigFiles(
	opts options.RunOptions, ui termio.Logger, configFiles **reprovision.ConfigFiles,
) error {
	if len(opts.Mounts) == 0 || opts.ResolvedAgent.Profile == nil {
		return nil
	}
	loaded, err := loadConfigFilesForMountCheck(opts.ResolvedAgent, opts, opts.Mounts, ui)
	if err != nil {
		return err
	}
	*configFiles = loaded
	return nil
}

// resolveIdentityForRun runs the resolve-identity stage for PrepareSandbox,
// updates the run's effective mounts and config slug, and stores the
// mount-checked provisioning config on the identity.
func resolveIdentityForRun(
	ctx context.Context,
	client msb.Client,
	paths configpaths.ConfigPaths,
	opts *options.RunOptions,
	skipVM bool,
	earlyConfigFiles *reprovision.ConfigFiles,
	earlyConfigSlug string,
	ui termio.Logger,
) (sessionIdentity, error) {
	session, err := resolveIdentityStage(ctx, client, paths, *opts, skipVM, ui)
	if err != nil {
		return sessionIdentity{}, err
	}
	configuredMounts := opts.Mounts
	opts.Mounts = withSharedGitDirMount(opts.Mounts, session.identity, ui)
	// Adoption renames a bare root's legacy per-slug config dir onto the repo
	// slug, so the slug resolved at the CLI boundary (before adoption) can be
	// stale. Recompute it here, after adoption, so the later readers
	// (LoadConfigFiles, the env/secret fingerprints) read the dir now actually
	// holding the user's inputs. A read-only run leaves the legacy dir in place,
	// and the recomputation then keeps naming it.
	opts.ConfigSlug = reprovision.EffectiveConfigSlug(
		session.identity.RepoSlug,
		session.identity.LegacyRepoSlugs,
	)
	if err := assignMountCheckConfigFiles(
		&session, *opts, configuredMounts, earlyConfigFiles, earlyConfigSlug, ui,
	); err != nil {
		return sessionIdentity{}, err
	}
	return session, nil
}

// assignMountCheckConfigFiles stores the mount-checked provisioning config on
// the identity, reusing the early load when the effective config slug did not
// change after adoption and reloading otherwise.
func assignMountCheckConfigFiles(
	session *sessionIdentity,
	opts options.RunOptions,
	configured mounts.Mounts,
	early *reprovision.ConfigFiles,
	earlySlug string,
	ui termio.Logger,
) error {
	if len(configured) == 0 {
		return nil
	}
	if early != nil && opts.ConfigSlug == earlySlug {
		session.configFiles = early
		return nil
	}
	configFiles, err := loadConfigFilesForMountCheck(session.agent, opts, configured, ui)
	if err != nil {
		return err
	}
	session.configFiles = configFiles
	return nil
}

// loadConfigFilesForMountCheck loads the provisioning config and rejects writes
// under a configured bind mount before any state or VM work.
func loadConfigFilesForMountCheck(
	a agent.Resolved, opts options.RunOptions, configured mounts.Mounts, ui termio.Logger,
) (*reprovision.ConfigFiles, error) {
	configFiles, err := reprovision.LoadConfigFiles(a, opts.ConfigSlug, ui, provisionHostConfig(opts))
	if err != nil {
		return nil, err
	}
	if err := reprovision.ValidateMountWrites(configFiles, configured); err != nil {
		return nil, err
	}
	return configFiles, nil
}

// resolveIdentityStage is the resolve-identity stage: it resolves the physical
// workspace directory, the agent and the workspace identity, adopting a legacy
// identity first, and derives the effective key and the guest start directory.
func resolveIdentityStage(
	ctx context.Context,
	client msb.Client,
	paths configpaths.ConfigPaths,
	opts options.RunOptions,
	skipVM bool,
	ui termio.Logger,
) (sessionIdentity, error) {
	if opts.ResolvedAgent.Profile == nil {
		return sessionIdentity{}, fmt.Errorf("unknown agent %q", opts.Agent)
	}
	cwd, err := resolveWorkspaceDir()
	if err != nil {
		return sessionIdentity{}, err
	}
	a, identity, adoption, err := resolveSessionIdentity(ctx, client, paths, cwd, opts.ResolvedAgent, skipVM, ui)
	if err != nil {
		return sessionIdentity{}, err
	}
	return sessionIdentity{
		cwd:         cwd,
		guestCWD:    guestWorkspacePath(identity.BindRoot, cwd),
		agent:       a,
		identity:    identity,
		key:         state.Key{Slug: adoption.Slug, Agent: a.Profile.Name()},
		configFiles: nil,
	}, nil
}

// versionDecision is what resolve-version hands to the later stages: the
// release to build, whether it is user-provided, whether an upgrade was
// accepted, and the release whose upgrade prompt was shown.
type versionDecision struct {
	buildVersion   string
	userProvided   bool
	shallUpgrade   bool
	offeredVersion string
}

// resolveVersionStage is the resolve-version stage. It decides the agent
// version to bake before the image is touched: this may offer an upgrade up
// front, so a normal run never rebuilds the image twice. See
// resolveBuildVersion for the decision rules.
func resolveVersionStage(
	ctx context.Context,
	dclient docker.Client,
	session sessionIdentity,
	opts options.RunOptions,
	ui termio.UI,
) (versionDecision, error) {
	agentVersion, shallUpgrade, offeredVersion, err := resolveBuildVersion(
		ctx,
		dclient,
		session.key,
		session.agent,
		ui,
		opts,
	)
	if err != nil {
		return versionDecision{}, err
	}
	buildVersion, userProvided := ResolveAgentVersionForBuild(session.key, agentVersion)
	return versionDecision{
		buildVersion:   buildVersion,
		userProvided:   userProvided,
		shallUpgrade:   shallUpgrade,
		offeredVersion: offeredVersion,
	}, nil
}

// ensureImageHook is the image entry point ensureImageStage calls. It is a
// package var so the stage's test can capture the build options without a
// docker daemon.
var ensureImageHook = image.EnsureImage

// ensureImageStage is the ensure-image stage: it builds or reuses the runner
// image at the decided version and loads it into microsandbox. The image build
// receives the session's bind root for the build CA containment check.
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
	env, fingerprints, err := loadEnvFingerprints(ctx, opts, ui)
	if err != nil {
		return preparedHome{}, err
	}
	if opts.SecretsLoaded != nil {
		opts.SecretsLoaded(env.Secrets)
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
		env:          env,
		fingerprints: fingerprints,
		client:       client,
		dclient:      dclient,
		volumes:      volumes,
		homeVolume:   homeVolume,
		homeState:    homeState,
	}, nil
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
	// value for state decisions.
	keptHomeVolume string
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

// planReconfigStage is the plan-reconfig stage: it loads the merged agent
// config, reads the live project VM and decides recreate vs restart vs nothing,
// resolving the serve-only host port. A real run's home-volume action is
// deferred to the ensure-vm stage, where it runs under the exclusive project
// lock only after the attached-client check confirms the recreate proceeds; a
// dry run applies its no-VM action here because it never enters the VM
// lifecycle.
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
	// Reject the unexpressible `intercept-tls: off` + secrets combination here,
	// before any prompt or VM read: the runtime re-enables interception to
	// substitute secret placeholders, so a recreate cannot honour `off`, and the
	// user must not be prompted for one that will fail.
	if err := opts.Network.ValidateWithSecrets(len(home.env.Secrets) > 0); err != nil {
		return reconfigPlan{}, fmt.Errorf("network config: %w", err)
	}
	configFiles := session.configFiles
	if configFiles == nil {
		var err error
		configFiles, err = reprovision.LoadConfigFiles(session.agent, opts.ConfigSlug, ui, provisionHostConfig(opts))
		if err != nil {
			return reconfigPlan{}, err
		}
	}
	bindMountTargets := mounts.MountTargets(opts.Mounts)
	configFiles.BindMounts = opts.Mounts
	reprovision.WarnUnprovisionedDependencies(
		session.agent, configFiles, bindMountTargets, provisionHostConfig(opts), ui,
	)
	live, err := readLiveProjectVM(ctx, home.client, session.key, configFiles.ComparedPaths(), ui)
	if err != nil {
		return reconfigPlan{}, err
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
	decision, err := resolveReconfigDecision(
		ctx, home.volumes, session.key, opts, imageInfo, home.homeVolume, home.homeState, configFiles,
		home.env, live, homeVolumePolicy(paths, opts, session.key, skipVM), ui,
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
	if live.config != nil {
		connectedImageRef = live.config.Image
	}
	keptServeHostPort := existingServeHostPort(live.config, decision.ServeHostPort, opts.Ports)
	keptServePortDeferred := opts.ServeOnly && live.handle != nil &&
		!serveBindingReachable(live, opts.Ports)
	return reconfigPlan{
		configFiles:           configFiles,
		existingVM:            live.handle,
		connectedImageRef:     connectedImageRef,
		decision:              decision,
		serveHostPort:         serveHostPort,
		keptServeHostPort:     keptServeHostPort,
		keptServePortDeferred: keptServePortDeferred,
		homeVolume:            homeVolume,
		keptHomeVolume:        "",
		limits:                plannedLimitsOf(opts),
		bootMaxMemoryMiB:      bootMaxMemoryMiB(live),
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
	ui termio.UI,
) (msb.Sandbox, vm.VMBoot, error) {
	// The plan's limits include raises accepted while planning.
	opts = plan.limits.applyTo(opts)
	opts.Recreate = plan.decision.Recreate
	opts.ServeHostPort = plan.serveHostPort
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
		ApplyHomeAction: func(ctx context.Context) (string, error) {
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
	})
	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="EnsureProjectVM returns vm.VMBootConnected (the vm.VMBoot zero value, the first iota constant) on every error path, so a RETURN_ZERO replacement of boot is the identical constant"
		return nil, boot, err
	}
	if !skipVM && boot != vm.VMBootCreated {
		plan.keptHomeVolume = keptVMMountedHome(plan.existingVM)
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
) (string, error) {
	sandboxTarget := session.guestCWD
	if sb == nil {
		ui.Infof("VM lifecycle skipped (--dry-run-vm)")
	} else {
		var err error
		sandboxTarget, err = vm.SetUpSandbox(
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
		)
		if err != nil {
			return "", err
		}
		reportActivePorts(opts, plan, ui)
	}
	ui.Verbosef("attach target: %s", sandboxTarget)
	return sandboxTarget, nil
}

// resolveSessionIdentity derives the workspace identity for cwd from the
// run's already-resolved agent, then adopts a legacy origin-keyed identity.
// Adoption runs before any other work so its notice explains the pause
// and the runner image builds under the effective (checkout-scoped) tag; a
// skipVM prepare makes it read-only, so the rest of the run keeps resolving
// against the legacy location. It returns the adoption so the caller can use the
// effective slug; a home volume a VM-only adoption preserved is recorded in the
// checkout state, not in the adoption value.
func resolveSessionIdentity(
	ctx context.Context,
	client msb.Client,
	paths configpaths.ConfigPaths,
	cwd string,
	a agent.Resolved,
	skipVM bool,
	ui termio.Logger,
) (agent.Resolved, git.Identity, vm.IdentityAdoption, error) {
	identity, err := git.ResolveIdentity(cwd)
	if err != nil {
		return agent.Resolved{}, git.Identity{}, vm.IdentityAdoption{}, err
	}
	adoption, err := vm.AdoptLegacyIdentity(ctx, paths, client, identity, a.Profile.Name(), !skipVM, ui)
	if err != nil {
		return agent.Resolved{}, git.Identity{}, vm.IdentityAdoption{}, err
	}
	return a, identity, adoption, nil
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
// A home volume preserved by a VM-only identity adoption is not passed
// here: adoption records it in the checkout state's RecoveredHomeVolume, which
// ResolveHomeVolume recovers, so the reference survives any caller that discards
// the adoption result or any step that fails before home resolution.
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
	if err := offerMigration(ctx, client, ui); err != nil {
		// A pending migration is a deliberate block, not an offer failure:
		// return it as-is so the user sees the guidance, not a wrapper.
		if errors.Is(err, runtimemigration.ErrMigrationPending) {
			return nil, "", state.HomeState{}, err
		}
		return nil, "", state.HomeState{}, fmt.Errorf("runtime home migration offer failed: %w", err)
	}

	volumes := volume.NewManager(dclient)
	recovered := liveHomeVolume(ctx, client, k, ui)
	homeVol, vs, err := volumes.ResolveHomeVolume(
		ctx, client, k, imageInfo, skipVM, fingerprints, recovered, ui,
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
	ui termio.Logger,
) (envsecret.EnvSecrets, state.Fingerprints, error) {
	release, err := acquireSecretReadLock(ctx, opts.ConfigSlug, secretbinding.LockName, func() {
		ui.Info(secretbinding.LockWaitNotice(opts.ConfigSlug))
	})
	if err != nil {
		return envsecret.EnvSecrets{}, state.Fingerprints{}, fmt.Errorf("lock env and secret files: %w", err)
	}
	defer release()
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
