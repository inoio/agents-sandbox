package prepare

import (
	"context"
	"errors"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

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

// resolveStaticAgentVersion owns the static agent-version precedence shared by
// the preview and real resolution: a user-provided agent keeps its recorded
// version and ignores the pin, an explicit pin wins, an existing image label
// overrides the recorded cache, and the recorded cache is the fallback. It
// performs no network request, prompt, or state write.
func resolveStaticAgentVersion(
	k state.Key,
	requestedVersion string,
	imageVersion func() (string, bool),
) (string, bool, bool) {
	if version, userProvided := ResolveAgentVersionForBuild(k, requestedVersion); userProvided {
		return version, true, false
	}
	if requestedVersion != "" {
		return requestedVersion, false, false
	}
	recorded := currentAgentVersion(k)
	if imageVersion != nil {
		if version, ok := imageVersion(); ok {
			return version, false, version != recorded
		}
	}
	return recorded, false, false
}

// agentUpgrade is a newer agent release available for this project: the
// recovered current version and the release an upgrade would build.
type agentUpgrade struct {
	current string
	target  string
}

// resolveBuildVersion resolves the agent version to bake into the runner image
// and returns an upgrade candidate without prompting or writing offered_versions.
//
// A user-provided agent wins over an explicit pin: the tool does not own such an
// agent, so a rebuild would not change its version and any pin is ignored. An
// explicit pin on a tool-managed agent skips the update check entirely. An agent
// without an upgrade checker uses the current recorded version without any check.
// Otherwise the update check runs once and returns a newer release candidate
// when one is available and not already offered. A forced rebuild (--rebuild)
// only bypasses the image cache; it does not suppress the update check.
//
// The current version comes from this project's per-(slug, agent) HomeState and
// is reconciled against this project's existing image label before the check
// (see resolveStaticAgentVersion): a missing baseline is recovered, and one that
// disagrees with a present image is a stale cache the label overrides.
func resolveBuildVersion(
	ctx context.Context,
	dclient docker.Client,
	k state.Key,
	a agent.Resolved,
	skipVM bool,
	ui termio.UI,
	opts options.RunOptions,
) (versionDecision, error) {
	reconcileStaleBackgroundImageMarker(k, skipVM, ui)

	// A user-provided agent is not owned by the tool: a rebuild would not
	// change its version, so never check or offer an upgrade, and ignore any pin.
	// If no version was recorded, leave it empty so the image build can resolve a
	// real version if the current base image does not provide the agent.
	if version, userProvided := ResolveAgentVersionForBuild(k, opts.AgentVersion); userProvided {
		return versionDecision{buildVersion: version, userProvided: true, upgrade: nil}, nil
	}

	// An explicitly pinned version is authoritative: never check for an upgrade.
	if opts.AgentVersion != "" {
		return versionDecision{buildVersion: opts.AgentVersion, userProvided: false, upgrade: nil}, nil
	}

	// Without an upgrade checker there is nothing to check against; reuse the
	// recorded version so the image identity stays stable.
	if a.Upgrade == nil {
		return versionDecision{buildVersion: currentAgentVersion(k), userProvided: false, upgrade: nil}, nil
	}

	current, _, recoveredLabel := resolveStaticAgentVersion(
		k,
		"",
		func() (string, bool) {
			return existingAgentVersion(ctx, dclient, k.Slug, k.Agent)
		},
	)
	if recoveredLabel {
		if err := state.RecordAgentVersion(k, current); err != nil {
			ui.Verbosef("could not record recovered agent version: %v", err)
		}
	}
	if current == "" {
		// No recorded baseline and no existing image to recover one from (e.g.,
		// first run): resolve latest at build time rather than checking against
		// an unknown version.
		// gomutants:disable-next-line RETURN_ZERO reason="versionDecision{} is already the zero value"
		return versionDecision{}, nil
	}
	// Accepting an upgrade would rebuild the image --no-rebuild keeps.
	if opts.NoRebuild {
		return versionDecision{buildVersion: current, userProvided: false, upgrade: nil}, nil
	}

	upgrade := availableAgentUpgrade(
		ctx, a, k, current, agentLatestVersionFor(opts.Seams), ui,
	)
	return versionDecision{buildVersion: current, userProvided: false, upgrade: upgrade}, nil
}

// availableAgentUpgrade returns the newer release candidate for this project, or
// nil when there is none, when the upgrade check is deferred, or when the release
// was already offered for this project. It reads HomeState without writing it:
// offered_versions is recorded only when the user explicitly chooses not to be
// offered the release again. A state read error warns and suppresses the offer.
func availableAgentUpgrade(
	ctx context.Context,
	a agent.Resolved,
	k state.Key,
	current string,
	latestVersion func(context.Context, agent.Agent) (string, error),
	ui termio.Logger,
) *agentUpgrade {
	if a.Upgrade == nil || current == "" {
		return nil
	}
	entry, checked := checkAgentUpgrade(ctx, a.Profile, ui, latestVersion)
	if !checked {
		return nil
	}
	latest := entry.LatestVersion
	newer, newerErr := a.Upgrade.NewerThan(latest, current)
	if newerErr != nil || !newer {
		// An empty or unparsable version never fails the session.
		return nil
	}

	offer := false
	if readErr := state.WithHomeState(k, func(hs *state.HomeState, exists bool) (bool, error) {
		if !exists {
			offer = true
			return false, nil
		}
		offer = !hs.Offered(latest)
		return false, nil
	}); readErr != nil {
		ui.Warnf("could not read project state: %v (continuing)", readErr)
		return nil
	}
	if !offer {
		return nil
	}
	return &agentUpgrade{current: current, target: latest}
}

// logAvailableAgentUpgrade prints the informational line a non-interactive run
// shows instead of offering an available agent upgrade.
func logAvailableAgentUpgrade(ui termio.Logger, agentName string, upgrade *agentUpgrade) {
	ui.Infof(
		"%s %s available (image has %s); run 'agents-sandbox build' to upgrade",
		agentName,
		upgrade.target,
		upgrade.current,
	)
}

// reconcileStaleBackgroundImageMarker clears a building pending-image marker
// left by a process that stopped mid-job so the next run's background work or
// adoption starts clean. It proves no job is active through the key's
// background-job lock and leaves a live job's marker untouched. Built and loaded
// markers represent a successful background image waiting for adoption and are
// left for adoption to clear; skipVM leaves every marker untouched. Markers are
// prune/adoption state only, so clearing one never touches offered versions.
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
	if pending.Status != state.PendingImageStatusBuilding {
		return
	}
	if err := state.ClearPendingImage(k); err != nil {
		ui.Warnf("could not clear stale pending image marker: %v (continuing)", err)
	}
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
// exists (as availableAgentUpgrade does). The bool is false when the check could not run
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
