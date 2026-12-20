package prepare

import (
	"context"
	"errors"
	"fmt"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// errUpgradeQuit signals the user chose to abort the session because of the
// pending image upgrade.
var errUpgradeQuit = errors.New("agent upgrade cancelled")

// agentLatestVersion resolves an agent's newest release for the upgrade check.
// It is the same resolution the image build uses for a deferred version
// (agent.LatestVersion), so a change to how a release is resolved lands in one
// place; the production default a test overrides through
// options.Seams.AgentLatestVersion, so no test hits the network.
var agentLatestVersion = agent.LatestVersion

// agentLatestVersionFor returns the latest-release lookup to use for this run:
// the injected seam when a test set one, else agent.LatestVersion.
func agentLatestVersionFor(seams options.Seams) func(context.Context, agent.Agent) (string, error) {
	if seams.AgentLatestVersion != nil {
		return seams.AgentLatestVersion
	}
	return agentLatestVersion
}

// existingAgentVersion reports the agent release baked into a project's existing
// runner image, read from its identity label. A package seam so tests do not
// touch a real docker daemon.
var existingAgentVersion = image.ExistingAgentVersion

// runnerImagePresent reports whether a project's runner image exists locally,
// independently of whether it carries a release version label. A package seam
// so tests do not touch a real docker daemon.
var runnerImagePresent = image.RunnerImagePresent

// buildVersionResolver is the release resolver PrepareSandbox injects into the
// image build (image.BuildOptions.ResolveVersion). It defaults to the shared
// agentLatestVersion seam so a change to how a release is resolved lands in one
// place; tests override it when they need to observe the requested version.
var buildVersionResolver image.AgentVersionResolver = func(
	ctx context.Context, a agent.Agent, requested string,
) (string, error) {
	if requested != "" {
		return requested, nil
	}
	return agentLatestVersion(ctx, a)
}

// agentVersionResolverFor returns the release resolver the image build uses: the
// shared buildVersionResolver default, or a resolver over options.Seams
// AgentLatestVersion when a test injected one, so a run's upgrade check and its
// image build resolve a release the same way.
func agentVersionResolverFor(seams options.Seams) image.AgentVersionResolver {
	if seams.AgentLatestVersion == nil {
		return buildVersionResolver
	}
	return func(ctx context.Context, a agent.Agent, requested string) (string, error) {
		if requested != "" {
			return requested, nil
		}
		return seams.AgentLatestVersion(ctx, a)
	}
}

// upgradeChoice is the user's answer to the agent-upgrade prompt.
type upgradeChoice int

const (
	upgradeNow upgradeChoice = iota
	upgradeBackground
	upgradeKeep
	upgradeQuit
)

// acceptedUpgrade is an upgrade accepted this run: its target version, whether
// the rebuild is deferred to a background job, and the offered-version claim the
// run commits once the target is built or releases on failure.
type acceptedUpgrade struct {
	targetVersion string
	background    bool
	claim         *upgradeClaim
}

// buildVersionResult is resolveBuildVersion's decision: the version this run
// builds and uses, the accepted upgrade when one was chosen, and the release
// whose prompt was shown this run (empty when none was offered).
type buildVersionResult struct {
	version        string
	accepted       *acceptedUpgrade
	offeredVersion string
}

// buildVersionResultFor returns a decision that builds version with no upgrade.
func buildVersionResultFor(version, offered string) buildVersionResult {
	return buildVersionResult{
		version:        version,
		accepted:       nil,
		offeredVersion: offered,
	}
}

// resolveBuildVersion decides the agent version to bake into the runner
// image before the image is built, so a normal run never builds twice (once
// for the current version and once for an upgrade). A background upgrade keeps
// the current image for this run and returns the newer release as the
// background target; no synchronous build is triggered.
//
// A user-provided agent wins over an explicit pin: the tool does not own such an
// agent, so a rebuild would not change its version and any pin is ignored. An
// explicit pin on a tool-managed agent skips the update check entirely. An agent
// without an upgrade checker uses the current recorded version without any check.
// Otherwise the update check runs first and may offer to rebuild with a newer
// release, deciding the final version up front. A forced rebuild (--rebuild) only
// bypasses the cache; it does not suppress the update check.
//
// The current version comes from this project's per-(slug, agent) HomeState, so
// the prompt can only ever name this project's version, never another project's.
// It is reconciled against this project's existing image label before the check
// (see recoverAgentVersion): a missing baseline is recovered, and one that
// disagrees with a present image is a stale cache the label overrides.
//
// The offered release is returned because the offered set must be persisted
// after the home volume is resolved: pendingUpgrade can only record it when a
// state file already exists, and a state lost before this run is recreated
// later in PrepareSandbox. Without the deferred record, a "don't remind again"
// choice would be forgotten for that project.
func resolveBuildVersion(
	ctx context.Context,
	client msb.Client,
	dclient docker.Client,
	k state.Key,
	a agent.Resolved,
	skipVM bool,
	ui termio.UI,
	opts options.RunOptions,
) (buildVersionResult, error) {
	reconcileStaleBackgroundImageMarker(k, skipVM, ui)

	// A user-provided agent is not owned by the tool: a rebuild would not
	// change its version, so never check or offer an upgrade, and ignore any pin.
	// If no version was recorded, leave it empty so the image build can resolve a
	// real version if the current base image does not provide the agent.
	if version, userProvided := ResolveAgentVersionForBuild(k, opts.AgentVersion); userProvided {
		return buildVersionResultFor(version, ""), nil
	}

	// An explicitly pinned version is authoritative: never prompt for an upgrade.
	if opts.AgentVersion != "" {
		return buildVersionResultFor(opts.AgentVersion, ""), nil
	}

	// Without an upgrade checker there is nothing to check against; reuse the
	// recorded version so the image identity stays stable.
	if a.Upgrade == nil {
		return buildVersionResultFor(currentAgentVersion(k), ""), nil
	}

	current, _ := recoverAgentVersion(ctx, dclient, k, currentAgentVersion(k), ui)
	if current == "" {
		// No recorded baseline and no existing image to recover one from (e.g.,
		// first run): resolve latest at build time rather than prompting against
		// an unknown version.
		// gomutants:disable-next-line RETURN_ZERO reason="buildVersionResult{} is already the zero value"
		return buildVersionResult{}, nil
	}
	// Accepting an upgrade would rebuild the image --no-rebuild keeps.
	if opts.NoRebuild {
		return buildVersionResultFor(current, ""), nil
	}

	latest, offer := pendingUpgrade(ctx, a, k, ui, current, agentLatestVersionFor(opts.Seams))
	if !offer {
		return buildVersionResultFor(current, ""), nil
	}

	allowBackground := ui.IsInteractive() &&
		upgradeBackgroundAvailable(ctx, client, dclient, k, skipVM, opts, ui)
	choice, promptErr := promptUpgrade(ui, a.Profile, current, latest, allowBackground)
	if promptErr != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="buildVersionResult{} is already the zero value"
		return buildVersionResult{}, promptErr
	}
	//nolint:exhaustive // upgradeQuit exits with errUpgradeQuit before this switch; upgradeKeep uses the fall-through result
	switch choice {
	case upgradeNow:
		return buildVersionResult{
			version: latest,
			accepted: &acceptedUpgrade{
				targetVersion: latest,
				background:    false,
				claim:         newUpgradeClaim(k, latest),
			},
			offeredVersion: latest,
		}, nil
	case upgradeBackground:
		return buildVersionResult{
			version: current,
			accepted: &acceptedUpgrade{
				targetVersion: latest,
				background:    true,
				claim:         newUpgradeClaim(k, latest),
			},
			offeredVersion: latest,
		}, nil
	}
	return buildVersionResultFor(current, latest), nil
}

// upgradeBackgroundAvailable reports whether the upgrade prompt may offer a
// background rebuild: an existing current runner image and a running project
// VM. Final keep-without-recreate eligibility is revalidated by the disposition
// stage, which falls back to building the upgrade now if it is lost. Explicit
// build flags and skipVM build now, so they never offer it.
func upgradeBackgroundAvailable(
	ctx context.Context,
	client msb.Client,
	dclient docker.Client,
	k state.Key,
	skipVM bool,
	opts options.RunOptions,
	ui termio.Logger,
) bool {
	if skipVM || opts.Rebuild || opts.NoRebuild || client == nil {
		return false
	}
	if !runnerImagePresent(ctx, dclient, k.Slug, k.Agent) {
		return false
	}
	handle, _, err := vm.FindProjectVM(ctx, client, k)
	if err != nil {
		ui.Verbosef("project VM lookup for background upgrade eligibility failed: %v (continuing)", err)
		return false
	}
	return handle != nil && handle.Status() == msb.SandboxStatusRunning
}

// reconcileStaleBackgroundImageMarker retires a background-image marker left
// building by a process that stopped mid-job, for both stale and upgrade
// triggers, and releases a building upgrade's offered claim so the next run can
// offer the release again. It proves no job is active through the key's
// background-job lock and leaves a live job's marker and claim untouched. Built
// and loaded markers represent a successful background image waiting for
// adoption and are left for adoption to clear; skipVM leaves both the marker and
// its claim untouched.
func reconcileStaleBackgroundImageMarker(k state.Key, skipVM bool, ui termio.Logger) {
	if skipVM {
		return
	}
	releaseJob, acquired, err := state.TryAcquirePendingImageJobLock(k)
	if err != nil {
		ui.Warnf("could not check background image job liveness: %v (continuing)", err)
		return
	}
	if !acquired {
		return
	}
	defer releaseJob()
	pending, err := state.ReadPendingImage(k)
	if err != nil {
		if errors.Is(err, state.ErrPendingImageNotFound) {
			return
		}
		ui.Warnf("could not read pending image marker: %v (continuing)", err)
		return
	}
	if pending.Status != state.PendingImageStatusBuilding ||
		(pending.Trigger != backgroundTriggerStale && pending.Trigger != backgroundTriggerUpgrade) {
		return
	}
	if err := state.ClearPendingImageReleasingOffered(k); err != nil {
		ui.Warnf("could not clear stale pending image marker: %v (continuing)", err)
	}
}

// warningLogger is the narrow warning surface releaseOfferedVersion writes
// through: the prepare-stage Logger for stale-marker reconciliation, or a
// background task's Reporter so its warning is replayable after attach.
type warningLogger interface {
	Warnf(format string, args ...any)
}

// releaseOfferedVersion removes a release from the project's offered set so a
// failed or cancelled background upgrade is offered again. It never depends on
// the caller's context, which may already be cancelled.
func releaseOfferedVersion(k state.Key, version string, logger warningLogger) {
	if err := state.RemoveOfferedVersion(k, version); err != nil {
		logger.Warnf("could not release offered upgrade version %s: %v (continuing)", version, err)
	}
}

// upgradeClaim owns the offered_versions claim of an accepted upgrade. Commit
// keeps the claim after a successful build; Release removes it unless the claim
// was committed or already released.
type upgradeClaim struct {
	key       state.Key
	version   string
	released  bool
	committed bool
}

func newUpgradeClaim(k state.Key, version string) *upgradeClaim {
	return &upgradeClaim{key: k, version: version, released: false, committed: false}
}

func (c *upgradeClaim) Commit() {
	if c != nil {
		c.committed = true
	}
}

func (c *upgradeClaim) Release(logger warningLogger) {
	if c == nil || c.committed || c.released {
		return
	}
	c.released = true
	releaseOfferedVersion(c.key, c.version, logger)
}

// ResolveAgentVersionForBuild applies the one agent-version precedence shared by
// the standalone build and a run. A user-provided agent is not owned by the
// tool, so any requested version (an explicit --agent-version pin) is ignored in
// favor of the recorded version and the caller must treat the build as
// user-provided. Every other project honors the requested version as-is.
func ResolveAgentVersionForBuild(k state.Key, requestedVersion string) (string, bool) {
	if currentAgentSource(k) == state.AgentSourceUser {
		return currentAgentVersion(k), true
	}
	return requestedVersion, false
}

// promptUpgrade offers to rebuild the runner image with a newer release. It
// reports the user's choice, or an error when the user aborts or the prompt
// fails. The background choice is appended only when allowBackground holds. A
// non-interactive session logs the availability but keeps the current version.
func promptUpgrade(
	ui termio.UI, a agent.Agent, current, latest string, allowBackground bool,
) (upgradeChoice, error) {
	if !ui.IsInteractive() {
		ui.Infof(
			"%s %s available (image has %s); run 'agents-sandbox build' to upgrade",
			a.Name(),
			latest,
			current,
		)
		return upgradeKeep, nil
	}

	prompt := fmt.Sprintf("Rebuild the runner image with %s %s? (current image has %s)", a.Name(), latest, current)
	choices := []termio.Choice{
		{Label: "Rebuild", Key: "r", Description: "Upgrade " + a.Name() + " " + current + " → " + latest},
	}
	if allowBackground {
		choices = append(choices, termio.Choice{
			Label: "Rebuild in background",
			Key:   "b",
			Description: "Keep " + a.Name() + " " + current +
				" for this run and build " + latest + " in the background for the next start (it can finish during the session; Ctrl-C keeps a completed build)",
		})
	}
	choices = append(
		choices,
		termio.Choice{
			Label:       "Keep",
			Key:         "k",
			Description: "Keep " + a.Name() + " " + current + ", don't remind again",
		},
		termio.Choice{Label: "Quit", Key: "q", Description: "Abort this session"},
	)
	choice, err := ui.Select(prompt, choices, "r")
	if err != nil {
		return upgradeKeep, err
	}
	switch choice {
	case "r":
		// gomutants:disable-next-line RETURN_ZERO reason="upgradeNow is upgradeChoice's zero value, so a fresh zero value is identical"
		return upgradeNow, nil
	case "b":
		if allowBackground {
			return upgradeBackground, nil
		}
		return upgradeKeep, nil
	case "q":
		return upgradeQuit, errUpgradeQuit
	default:
		return upgradeKeep, nil
	}
}

// pendingUpgrade resolves whether a newer version is available and should be
// offered for rebuild. The network check and its cached latest version are
// machine-global (RootState), while the once-per-version offered gate is
// per-project (HomeState), so the prompt never names another project's version.
//
// The two documents are written in two separate transactions, never nested: the
// host-only root lock is taken only to read and to write the network-check
// bookkeeping, never across the version request itself (see checkAgentUpgrade),
// and is released before the home transaction records the offered mark. Within
// the home document, reading the offered set and appending the new release happen
// in one transaction, so the offer is claimed atomically and concurrent launches
// cannot both prompt. A held root lock (e.g. an in-flight runtime-home copy
// campaign) defers the whole step to the next run rather than racing it. An
// offline or failed check never fails the session and leaves the once-per-day
// window open. It requires an upgrade checker: resolveBuildVersion never asks
// for an agent without one.
func pendingUpgrade(
	ctx context.Context,
	a agent.Resolved,
	k state.Key,
	ui termio.Logger,
	currentVersion string,
	latestVersion func(context.Context, agent.Agent) (string, error),
) (string, bool) {
	entry, checked := checkAgentUpgrade(ctx, a.Profile, ui, latestVersion)
	if !checked {
		return "", false
	}
	latest := entry.LatestVersion
	newer, newerErr := a.Upgrade.NewerThan(latest, currentVersion)
	if newerErr != nil || !newer {
		// An empty or unparsable version never fails the session.
		return "", false
	}

	// Claim the offer for this (project, release) atomically: check and mark
	// inside a single home transaction, so two concurrent launches of the same
	// project cannot both pass the "already offered" gate and show the prompt.
	// The transaction never creates a state — it runs before home resolution, so
	// creating one here would leave a fingerprint-less partial state that poisons
	// that step's recovery. When no state exists yet we still offer; the
	// deferred persistOfferedVersion records the mark after home resolution.
	offer := false
	if writeErr := state.WithHomeState(k, func(hs *state.HomeState, exists bool) (bool, error) {
		if !exists {
			offer = true
			return false, nil
		}
		if hs.Offered(latest) {
			return false, nil
		}
		hs.MarkOffered(latest)
		offer = true
		return true, nil
	}); writeErr != nil {
		ui.Warnf("could not read or persist project state: %v (continuing)", writeErr)
	}
	if !offer {
		return "", false
	}
	return latest, true
}

// checkAgentUpgrade runs the machine-global version check and returns this
// agent's cached check state. The host-only root lock is never held across the
// version request: the cached state is read under a non-blocking transaction to
// decide whether the check is due, the lock is released for the request, and the
// result is persisted under a second non-blocking transaction that re-checks
// DueForCheck first, so two concurrent due checks persist at most one refresh.
//
// The bool is true whenever the cached state was read — even for a checker-less
// agent, in which case the returned state is the zero value (no entry is ever
// persisted without a checker), so a caller must also consult whether a checker
// exists (as pendingUpgrade does). The bool is false when the check could not run
// — the lock was held, the root state was unreadable, or the version request
// failed — or when the profile rejects the fetched release — and the caller must
// then defer the upgrade step. A root-state write failure is warned and does not
// suppress the offer: the freshly fetched version is still used this run.
func checkAgentUpgrade(
	ctx context.Context,
	a agent.Agent,
	ui termio.Logger,
	latestVersion func(context.Context, agent.Agent) (string, error),
) (state.AgentCheckState, bool) {
	entry, ok := readAgentCheck(a, ui)
	if !ok {
		return state.AgentCheckState{}, false
	}
	if !entry.DueForCheck(now()) && acceptsVersion(a, entry.LatestVersion) {
		return entry, true
	}

	latest, latestErr := latestVersion(ctx, a)
	if latestErr != nil {
		// Offline or unreachable: never fail the session, and leave the
		// once-per-day window open so the next online run retries.
		ui.Warnf("could not check for %s updates: %v", a.Name(), latestErr)
		return state.AgentCheckState{}, false
	}
	if !acceptsVersion(a, latest) {
		// The channel can still serve a release the profile rejects; comparing it
		// would order two pre-GA betas as beta-9999 > beta-10000 and offer a
		// downgrade. Treat it like an unavailable check: warn, offer nothing, and
		// leave the window open so the next run re-resolves.
		ui.Warnf("could not check for %s updates: release %s is not accepted", a.Name(), latest)
		return state.AgentCheckState{}, false
	}
	// A successful check refreshes the once-per-day window regardless of whether
	// an upgrade is available.
	refreshed := state.AgentCheckState{LastChecked: now(), LatestVersion: latest}
	return recordAgentCheck(a, refreshed, ui)
}

// readAgentCheck reads this agent's cached machine-global check state under a
// non-blocking root transaction. The bool is false when the root lock is held or
// the root state is unreadable, so the caller defers the step to the next run.
func readAgentCheck(a agent.Agent, ui termio.Logger) (state.AgentCheckState, bool) {
	var entry state.AgentCheckState
	ok, err := state.WithRootState(false, func(txn *state.RootTxn) error {
		entry = txn.State().AgentCheck(a.Name())
		return nil
	})
	if err != nil {
		// An unreadable root state must never be overwritten: a zero-value
		// rewrite would discard the migrations registry and every other agent's
		// cached check.
		ui.Warnf("could not read upgrade check state (root lock/read failed): %v (skipping check)", err)
		return state.AgentCheckState{}, false
	}
	return entry, ok
}

// acceptsVersion reports whether a profile accepts a latest version, cached or
// freshly fetched. A profile that constrains its version space rejects a release
// it cannot offer, so the check re-resolves or defers instead of offering an
// unusable version: opencode2 rejects a pre-GA 0.0.0-beta-<build> release,
// which cannot be compared as semver.
func acceptsVersion(a agent.Agent, version string) bool {
	acceptor, ok := a.(agent.VersionAcceptor)
	return !ok || acceptor.AcceptsVersion(version)
}

// recordAgentCheck persists a refreshed check state under a non-blocking root
// transaction, unless another process already refreshed the window while the
// version request ran. In that case the write is skipped and the freshest cached
// entry is returned, so concurrent due checks persist at most one refresh. A held
// lock or unreadable state defers the step; a write failure is warned but the
// freshly fetched entry is still returned, so the offer is not suppressed.
func recordAgentCheck(a agent.Agent, refreshed state.AgentCheckState, ui termio.Logger) (state.AgentCheckState, bool) {
	entry := refreshed
	ok, err := state.WithRootState(false, func(txn *state.RootTxn) error {
		current := txn.State().AgentCheck(a.Name())
		if !current.DueForCheck(now()) && acceptsVersion(a, current.LatestVersion) {
			// Another process refreshed the window while the version request ran:
			// keep its fresher entry and write nothing. A cached entry the profile
			// rejects is refreshed even when the window is fresh.
			entry = current
			return nil
		}
		txn.State().SetAgentCheck(a.Name(), entry)
		if commitErr := txn.Commit(); commitErr != nil {
			ui.Warnf("could not persist upgrade check state: %v (continuing)", commitErr)
		}
		return nil
	})
	if err != nil {
		ui.Warnf("could not read upgrade check state (root lock/read failed): %v (skipping check)", err)
		return state.AgentCheckState{}, false
	}
	return entry, ok
}

// currentAgentVersion returns the agent version recorded for this project's
// image, or "" when none has been recorded or the state cannot be read.
func currentAgentVersion(k state.Key) string {
	hs, err := state.ReadState(k)
	if err != nil {
		return ""
	}
	return hs.AgentVersion
}

// currentAgentSource returns the agent-source recorded for this project's
// image, or "" when none has been recorded or the state cannot be read.
func currentAgentSource(k state.Key) string {
	hs, err := state.ReadState(k)
	if err != nil {
		return ""
	}
	return hs.AgentSource
}

// recoverAgentVersion reconciles a project's upgrade baseline with the release
// its existing runner image reports. A missing image (or a non-release sentinel)
// leaves the recorded value as the authoritative offline fallback; a label that
// disagrees with the recorded value wins, because the image is what is actually
// installed, and the cache is rewritten. It returns the version to build and
// whether an existing runner image supplied a release label.
func recoverAgentVersion(
	ctx context.Context,
	dclient docker.Client,
	k state.Key,
	recorded string,
	ui termio.Logger,
) (string, bool) {
	version, ok := existingAgentVersion(ctx, dclient, k.Slug, k.Agent)
	if !ok || version == recorded {
		return recorded, ok
	}
	if err := state.RecordAgentVersion(k, version); err != nil {
		ui.Verbosef("could not record recovered agent version: %v", err)
	}
	return version, true
}
