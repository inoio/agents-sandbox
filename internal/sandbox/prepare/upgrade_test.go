package prepare

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/google/go-cmp/cmp"
	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	"github.com/moby/moby/client"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// TestAgentLatestVersionForSeamResolution pins the seam contract: a nil
// options.Seams.AgentLatestVersion uses the production default
// (agentLatestVersion), while a set field is used as-is.
func TestAgentLatestVersionForSeamResolution(t *testing.T) {
	orig := agentLatestVersion
	t.Cleanup(func() { agentLatestVersion = orig })
	agentLatestVersion = func(context.Context, agent.Agent) (string, error) { return "default", nil }

	if got, _ := agentLatestVersionFor(options.Seams{})(context.Background(), opencodeAgent(t)); got != "default" {
		t.Errorf("nil seam version = %q, want the production default %q", got, "default")
	}

	seam := func(context.Context, agent.Agent) (string, error) { return "seam", nil }
	if got, _ := agentLatestVersionFor(options.Seams{AgentLatestVersion: seam})(
		context.Background(), opencodeAgent(t),
	); got != "seam" {
		t.Errorf("set seam version = %q, want %q", got, "seam")
	}
}

// TestAgentLatestVersionAsksOnlyUpgradeCheckers pins that the latest release
// comes from the agent's upgrade checker, and an agent without one reports none.
func TestAgentLatestVersionAsksOnlyUpgradeCheckers(t *testing.T) {
	cases := []struct {
		name  string
		agent agent.Agent
		want  string
	}{
		{name: "upgrade checker", agent: upgradeCheckerAgent{}, want: "9.9.9"},
		{name: "no upgrade checker", agent: &fakeAgent{}, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := agentLatestVersion(context.Background(), tc.agent)
			if err != nil {
				t.Fatalf("agentLatestVersion: %v", err)
			}
			if got != tc.want {
				t.Errorf("agentLatestVersion = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestAgentVersionResolverForSeamResolution pins the resolver contract: a nil
// seam uses the shared buildVersionResolver default, a set seam resolves the
// latest version through it (unless a version is requested), and a requested
// version always wins.
func TestAgentVersionResolverForSeamResolution(t *testing.T) {
	orig := buildVersionResolver
	t.Cleanup(func() { buildVersionResolver = orig })
	buildVersionResolver = func(context.Context, agent.Agent, string) (string, error) { return "default", nil }

	if got, _ := agentVersionResolverFor(options.Seams{})(
		context.Background(), opencodeAgent(t), "",
	); got != "default" {
		t.Errorf("nil seam resolver = %q, want the default %q", got, "default")
	}

	seam := options.Seams{AgentLatestVersion: func(context.Context, agent.Agent) (string, error) {
		return "seam", nil
	}}
	if got, _ := agentVersionResolverFor(seam)(context.Background(), opencodeAgent(t), ""); got != "seam" {
		t.Errorf("set seam resolver = %q, want %q", got, "seam")
	}
	if got, _ := agentVersionResolverFor(seam)(context.Background(), opencodeAgent(t), "pinned"); got != "pinned" {
		t.Errorf("requested version resolver = %q, want the pin %q", got, "pinned")
	}
}

// TestBuildVersionResolverPrefersRequestedVersion pins the prepare-injected
// resolver's contract: a non-empty requested version is returned as-is without
// consulting the shared latest-version lookup, and an empty request falls back
// to it. A mutated guard that ignored the pin would rebuild with "latest".
func TestBuildVersionResolverPrefersRequestedVersion(t *testing.T) {
	withMockAgentLatestVersion(t, "2.0.0")
	a := opencodeAgent(t)

	got, err := buildVersionResolver(context.Background(), a, "1.2.3")
	if err != nil {
		t.Fatalf("buildVersionResolver(requested=1.2.3): %v", err)
	}
	if got != "1.2.3" {
		t.Errorf("buildVersionResolver(requested=1.2.3) = %q, want the requested 1.2.3", got)
	}

	got, err = buildVersionResolver(context.Background(), a, "")
	if err != nil {
		t.Fatalf("buildVersionResolver(requested=\"\"): %v", err)
	}
	if got != "2.0.0" {
		t.Errorf("buildVersionResolver(requested=\"\") = %q, want the latest 2.0.0", got)
	}
}

// TestResolveBuildVersionNoRebuildSkipsUpgradeCheck pins that --no-rebuild never
// runs the update check: accepting an upgrade would rebuild the image the user
// asked to keep. The version stays the one the existing image reports.
func TestResolveBuildVersionNoRebuildSkipsUpgradeCheck(t *testing.T) {
	origLatest := agentLatestVersion
	t.Cleanup(func() { agentLatestVersion = origLatest })
	agentLatestVersion = func(context.Context, agent.Agent) (string, error) {
		t.Fatal("--no-rebuild must not run the update check")
		return "", nil
	}
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
	withExistingAgentVersion(t)

	ui := termiotest.NewTestMock(t)
	result, err := resolveBuildVersion(
		context.Background(), docker.Get(), k, opencodeResolved(t), false, &ui,
		options.RunOptions{Agent: "opencode2", NoRebuild: true},
	)
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if result.buildVersion != "1.0.0" || result.upgrade != nil {
		t.Errorf("resolveBuildVersion = %+v, want buildVersion 1.0.0 with no upgrade", result)
	}
}

func TestResolveBuildVersionWithoutUpgradeChecker(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "fake"}
	seedAgentState(t, k, "1.5.0", state.AgentSourceTool)
	result, err := resolveBuildVersion(
		context.Background(), docker.Get(), k, agent.Resolve(&fakeAgent{}), false,
		&termiotest.Mock{}, options.RunOptions{Agent: "opencode2"},
	)
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if result.buildVersion != "1.5.0" {
		t.Errorf("resolveBuildVersion = %q, want recorded version 1.5.0", result.buildVersion)
	}
	if result.upgrade != nil {
		t.Error("expected no upgrade for an agent without an upgrade checker")
	}
}

// TestResolveBuildVersionWithoutUpgradeCheckerIgnoresImageLabel pins the
// no-checker guard's purpose: the recorded version is reused verbatim, never
// reconciled against the existing image label. Reconciliation is the
// upgrade-check path's job, and a checker-less agent must not silently adopt a
// version the image reports (which would defeat the stable image identity the
// guard preserves).
func TestResolveBuildVersionWithoutUpgradeCheckerIgnoresImageLabel(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "fake"}
	seedAgentState(t, k, "1.5.0", state.AgentSourceTool)
	withExistingAgentVersionValue(t, "2.0.0")

	result, err := resolveBuildVersion(
		context.Background(), docker.Get(), k, agent.Resolve(&fakeAgent{}), false,
		&termiotest.Mock{}, options.RunOptions{Agent: "opencode2"},
	)
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if result.buildVersion != "1.5.0" {
		t.Errorf(
			"resolveBuildVersion = %q, want the recorded 1.5.0 (a checker-less agent must not adopt the image's 2.0.0)",
			result.buildVersion,
		)
	}
	if result.upgrade != nil {
		t.Error("expected no upgrade for an agent without an upgrade checker")
	}
}

// TestResolveBuildVersionWithoutUpgradeCheckerHonorsPin pins the checker-less
// shortcut boundary: an explicit pin still wins even when the agent has no
// upgrade checker, rather than reusing the recorded version.
func TestResolveBuildVersionWithoutUpgradeCheckerHonorsPin(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "fake"}
	seedAgentState(t, k, "1.5.0", state.AgentSourceTool)

	got, err := resolveBuildVersion(
		context.Background(),
		docker.Get(),
		k,
		agent.Resolve(&fakeAgent{}),
		false,
		&termiotest.Mock{},
		options.RunOptions{Agent: "opencode2", AgentVersion: "2.3.4"},
	)
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if got.buildVersion != "2.3.4" {
		t.Errorf("resolveBuildVersion = %q, want the explicit pin 2.3.4", got.buildVersion)
	}
	if got.upgrade != nil {
		t.Errorf("resolveBuildVersion upgrade = %+v, want nil", got.upgrade)
	}
}

func TestResolveStaticAgentVersionPrecedence(t *testing.T) {
	notCalled := func(t *testing.T) func() (string, bool) {
		t.Helper()
		return func() (string, bool) {
			t.Error("image label lookup must not run in this case")
			return "", false
		}
	}
	cases := []struct {
		name          string
		version       string
		source        string
		requested     string
		imageVersion  func(t *testing.T) (string, bool)
		wantVersion   string
		wantUser      bool
		wantRecovered bool
	}{
		{
			name:         "user-provided ignores pin and label",
			version:      "1.0.0",
			source:       state.AgentSourceUser,
			requested:    "9.9.9",
			imageVersion: func(t *testing.T) (string, bool) { return "", false },
			wantVersion:  "1.0.0",
			wantUser:     true,
		},
		{
			name:         "explicit pin wins",
			version:      "1.0.0",
			source:       state.AgentSourceTool,
			requested:    "2.0.0",
			imageVersion: func(t *testing.T) (string, bool) { return "", false },
			wantVersion:  "2.0.0",
		},
		{
			name:          "image label overrides recorded cache",
			version:       "1.0.0",
			source:        state.AgentSourceTool,
			imageVersion:  func(t *testing.T) (string, bool) { return "2.0.0", true },
			wantVersion:   "2.0.0",
			wantRecovered: true,
		},
		{
			name:          "image label matching recorded cache is not a recovery",
			version:       "1.0.0",
			source:        state.AgentSourceTool,
			imageVersion:  func(t *testing.T) (string, bool) { return "1.0.0", true },
			wantVersion:   "1.0.0",
			wantRecovered: false,
		},
		{
			name:         "recorded cache fallback",
			version:      "1.0.0",
			source:       state.AgentSourceTool,
			imageVersion: func(t *testing.T) (string, bool) { return "", false },
			wantVersion:  "1.0.0",
		},
		{
			name:         "empty recorded and absent label",
			source:       state.AgentSourceTool,
			imageVersion: func(t *testing.T) (string, bool) { return "", false },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := state.Key{Slug: "proj", Agent: "opencode2"}
			seedAgentState(t, k, tc.version, tc.source)
			imageVersion := func() (string, bool) {
				if tc.name == "user-provided ignores pin and label" ||
					tc.name == "explicit pin wins" {
					return notCalled(t)()
				}
				return tc.imageVersion(t)
			}
			got, userProvided, recovered := resolveStaticAgentVersion(
				k, tc.requested, imageVersion,
			)
			if got != tc.wantVersion || userProvided != tc.wantUser || recovered != tc.wantRecovered {
				t.Errorf(
					"resolveStaticAgentVersion = (%q, user=%v, recovered=%v), want (%q, user=%v, recovered=%v)",
					got, userProvided, recovered, tc.wantVersion, tc.wantUser, tc.wantRecovered,
				)
			}
		})
	}
}

func TestResolveBuildVersionSkipsCheckForUserAgentSource(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "9.9.9", state.AgentSourceUser)

	var latestCalled bool
	origLatest := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) {
		latestCalled = true
		return "10.0.0", nil
	}
	t.Cleanup(func() { agentLatestVersion = origLatest })

	result, err := resolveBuildVersion(
		context.Background(), docker.Get(), k, opencodeResolved(t), false,
		&termiotest.Mock{}, options.RunOptions{Agent: "opencode2"},
	)
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if result.upgrade != nil {
		t.Error("expected no upgrade for a user-provided agent")
	}
	if !result.userProvided {
		t.Error("userProvided = false, want true for a user-provided agent")
	}
	if result.buildVersion != "9.9.9" {
		t.Errorf("resolveBuildVersion = %q, want recorded 9.9.9", result.buildVersion)
	}
	if latestCalled {
		t.Error("agentLatestVersion must not be called for a user-provided agent")
	}
}

func TestResolveBuildVersionUserAgentEmptyVersionLeavesResolutionToImageBuild(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "", state.AgentSourceUser)

	var latestCalled bool
	origLatest := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) {
		latestCalled = true
		return "10.0.0", nil
	}
	t.Cleanup(func() { agentLatestVersion = origLatest })

	result, err := resolveBuildVersion(
		context.Background(), docker.Get(), k, opencodeResolved(t), false,
		&termiotest.Mock{}, options.RunOptions{Agent: "opencode2"},
	)
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if result.upgrade != nil {
		t.Error("expected no upgrade for a user-provided agent")
	}
	if result.buildVersion != "" {
		t.Errorf("resolveBuildVersion = %q, want empty version", result.buildVersion)
	}
	if latestCalled {
		t.Error("agentLatestVersion must not be called for a user-provided agent")
	}
}

func TestResolveBuildVersionPinnedSkipsUpdateCheck(t *testing.T) {
	origLatest := agentLatestVersion
	defer func() { agentLatestVersion = origLatest }()
	latestCalled := false
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) {
		latestCalled = true
		return "2.0.0", nil
	}

	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	opts := options.RunOptions{AgentVersion: "2.0.0"}
	ui := &termiotest.Mock{}

	result, err := resolveBuildVersion(context.Background(), docker.Get(), k, opencodeResolved(t), false, ui, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.buildVersion != "2.0.0" {
		t.Errorf("expected pinned version 2.0.0, got %q", result.buildVersion)
	}
	if result.upgrade != nil {
		t.Error("expected no upgrade for a pinned version")
	}
	if latestCalled {
		t.Error("agentLatestVersion should NOT have been called when the version is pinned")
	}
}

func TestResolveBuildVersionRebuildStillChecksUpdate(t *testing.T) {
	origLatest := agentLatestVersion
	defer func() { agentLatestVersion = origLatest }()
	latestCalled := false
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) {
		latestCalled = true
		return "2.0.0", nil
	}

	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
	opts := options.RunOptions{Rebuild: true}
	ui := &termiotest.Mock{}

	result, err := resolveBuildVersion(context.Background(), docker.Get(), k, opencodeResolved(t), false, ui, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.buildVersion != "1.0.0" {
		t.Errorf("buildVersion = %q, want current version 1.0.0", result.buildVersion)
	}
	if result.upgrade == nil || result.upgrade.target != "2.0.0" {
		t.Errorf("upgrade = %+v, want candidate targeting 2.0.0", result.upgrade)
	}
	if !latestCalled {
		t.Error("agentLatestVersion should be called when Rebuild is set; --rebuild only bypasses the cache")
	}
}

func TestResolveBuildVersionUserProvidedWinsOverPin(t *testing.T) {
	origLatest := agentLatestVersion
	defer func() { agentLatestVersion = origLatest }()
	latestCalled := false
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) {
		latestCalled = true
		return "2.0.0", nil
	}

	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceUser)
	opts := options.RunOptions{AgentVersion: "9.9.9"}
	ui := &termiotest.Mock{}

	result, err := resolveBuildVersion(context.Background(), docker.Get(), k, opencodeResolved(t), false, ui, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.buildVersion != "1.0.0" {
		t.Errorf("expected recorded user-provided version 1.0.0, got %q", result.buildVersion)
	}
	if result.upgrade != nil {
		t.Error("expected no upgrade for a user-provided agent")
	}
	if !result.userProvided {
		t.Error("userProvided = false, want true for a user-provided agent")
	}
	if latestCalled {
		t.Error("agentLatestVersion must not be called for a user-provided agent")
	}
}

func TestResolveBuildVersionNoBaseline(t *testing.T) {
	origLatest := agentLatestVersion
	defer func() { agentLatestVersion = origLatest }()
	latestCalled := false
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) {
		latestCalled = true
		return "2.0.0", nil
	}

	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	opts := options.RunOptions{Agent: "opencode2"}
	ui := &termiotest.Mock{}

	result, err := resolveBuildVersion(context.Background(), docker.Get(), k, opencodeResolved(t), false, ui, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.buildVersion != "" {
		t.Errorf("expected empty version (no baseline), got %q", result.buildVersion)
	}
	if result.upgrade != nil {
		t.Error("expected no upgrade without a baseline")
	}
	if latestCalled {
		t.Error("agentLatestVersion should NOT have been called without a baseline")
	}
}

func TestResolveBuildVersionRecoversBaselineFromExistingImage(t *testing.T) {
	origLatest := agentLatestVersion
	defer func() { agentLatestVersion = origLatest }()
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.9.6", nil }

	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	// An existing state without a recorded baseline (as after the updater.yaml
	// migration), and an image that carries the baseline.
	if err := seedHomeState(k, state.HomeState{HomeVolume: "vol-1"}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	withExistingAgentVersion(t)

	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Error("resolveBuildVersion must not prompt")
		return "", nil
	}
	result, err := resolveBuildVersion(
		context.Background(), docker.Get(), k, opencodeResolved(t), false, ui,
		options.RunOptions{Agent: "opencode2"},
	)
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if result.buildVersion != "1.0.0" {
		t.Errorf("buildVersion = %q, want recovered baseline 1.0.0", result.buildVersion)
	}
	if result.upgrade == nil || *result.upgrade != (agentUpgrade{current: "1.0.0", target: "1.9.6"}) {
		t.Errorf("upgrade = %+v, want candidate 1.0.0 -> 1.9.6", result.upgrade)
	}
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.AgentVersion != "1.0.0" {
		t.Errorf("recorded agent_version = %q, want recovered 1.0.0 persisted", hs.AgentVersion)
	}
}

func TestResolveBuildVersionRecoveryDoesNotCreatePartialState(t *testing.T) {
	origLatest := agentLatestVersion
	defer func() { agentLatestVersion = origLatest }()
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.9.6", nil }

	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	// No state file at all, but the image carries a baseline. Recovery must use
	// it without creating a fingerprint-less partial state that would poison
	// home recovery (#183).
	withExistingAgentVersion(t)

	result, err := resolveBuildVersion(
		context.Background(), docker.Get(), k, opencodeResolved(t), false,
		&termiotest.Mock{}, options.RunOptions{Agent: "opencode2"},
	)
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if result.buildVersion != "1.0.0" {
		t.Errorf("resolveBuildVersion = %q, want recovered 1.0.0", result.buildVersion)
	}
	if result.upgrade == nil || result.upgrade.target != "1.9.6" {
		t.Errorf("upgrade = %+v, want candidate targeting 1.9.6", result.upgrade)
	}
	if _, err := state.ReadState(k); !errors.Is(err, state.ErrStateNotFound) {
		t.Fatalf("ReadState error = %v, want ErrStateNotFound (no partial state written)", err)
	}
}

func TestResolveBuildVersionRecoveredBaselineReusedOffline(t *testing.T) {
	origLatest := agentLatestVersion
	defer func() { agentLatestVersion = origLatest }()
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) {
		return "", errors.New("offline")
	}

	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	withExistingAgentVersion(t)

	result, err := resolveBuildVersion(
		context.Background(), docker.Get(), k, opencodeResolved(t), false,
		&termiotest.Mock{}, options.RunOptions{Agent: "opencode2"},
	)
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if result.buildVersion != "1.0.0" {
		t.Errorf(
			"buildVersion = %q, want recovered baseline 1.0.0 so the existing image is reused",
			result.buildVersion,
		)
	}
	if result.upgrade != nil {
		t.Error("expected no upgrade when the check is offline")
	}
}

// TestResolveBuildVersionReconcilesStaleBaselineWithImage pins that a recorded
// baseline which disagrees with the present image is stale: the image label wins
// (it is what is actually installed) and the cache is rewritten, so the stale
// value can never select an older build.
func TestResolveBuildVersionReconcilesStaleBaselineWithImage(t *testing.T) {
	origLatest := agentLatestVersion
	defer func() { agentLatestVersion = origLatest }()
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.0.0", nil }

	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "0.9.0", state.AgentSourceTool) // stale: the image holds 1.0.0
	withExistingAgentVersion(t)                          // seam returns "1.0.0", true

	result, err := resolveBuildVersion(
		context.Background(), docker.Get(), k, opencodeResolved(t), false,
		&termiotest.Mock{}, options.RunOptions{Agent: "opencode2"},
	)
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if result.buildVersion != "1.0.0" {
		t.Errorf("resolveBuildVersion = %q, want the image's 1.0.0, not the stale 0.9.0", result.buildVersion)
	}
	if result.upgrade != nil {
		t.Error("expected no upgrade: 1.0.0 is not newer than the image's 1.0.0")
	}
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.AgentVersion != "1.0.0" {
		t.Errorf("recorded agent_version = %q, want the image's 1.0.0", hs.AgentVersion)
	}
}

// TestResolveBuildVersionPinWinsOverImageLabel pins that reconciliation never
// reaches an explicit pin: the pin returns before the recovery block.
func TestResolveBuildVersionPinWinsOverImageLabel(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "0.9.0", state.AgentSourceTool)
	withExistingAgentVersion(t) // image reports 1.0.0

	result, err := resolveBuildVersion(
		context.Background(), docker.Get(), k, opencodeResolved(t), false,
		&termiotest.Mock{}, options.RunOptions{Agent: "opencode2", AgentVersion: "3.0.0"},
	)
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if result.buildVersion != "3.0.0" {
		t.Errorf("resolveBuildVersion = %q, want the explicit pin 3.0.0", result.buildVersion)
	}
}

// TestResolveBuildVersionKeepsBaselineWhenImageAbsent pins the offline-reuse
// fallback: with no image label to reconcile against, the recorded value stays
// authoritative.
func TestResolveBuildVersionKeepsBaselineWhenImageAbsent(t *testing.T) {
	origLatest := agentLatestVersion
	defer func() { agentLatestVersion = origLatest }()
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.9.6", nil }

	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool) // no withExistingAgentVersion: seam defaults to absent

	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Error("resolveBuildVersion must not prompt")
		return "", nil
	}
	result, err := resolveBuildVersion(
		context.Background(), docker.Get(), k, opencodeResolved(t), false, ui,
		options.RunOptions{Agent: "opencode2"},
	)
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if result.buildVersion != "1.0.0" {
		t.Errorf("resolveBuildVersion = %q, want the recorded 1.0.0 kept for offline reuse", result.buildVersion)
	}
	if result.upgrade == nil || result.upgrade.target != "1.9.6" {
		t.Errorf("upgrade = %+v, want candidate targeting 1.9.6", result.upgrade)
	}
}

func TestResolveBuildVersionRecoveryPersistFailureStillUsesVersion(t *testing.T) {
	origLatest := agentLatestVersion
	defer func() { agentLatestVersion = origLatest }()
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.9.6", nil }

	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	withExistingAgentVersion(t)
	// A directory at the state path makes every state read/write fail, so the
	// recovery write cannot be recorded and the project state is unreadable.
	if err := os.MkdirAll(filepath.Join(state.KeyDir(k), "state.yaml"), 0o700); err != nil {
		t.Fatal(err)
	}

	ui := &termiotest.Mock{}
	result, err := resolveBuildVersion(
		context.Background(), docker.Get(), k, opencodeResolved(t), false, ui,
		options.RunOptions{Agent: "opencode2"},
	)
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if result.buildVersion != "1.0.0" {
		t.Errorf("resolveBuildVersion = %q, want recovered 1.0.0 even when persistence fails", result.buildVersion)
	}
	if result.upgrade != nil {
		t.Errorf("upgrade = %+v, want suppressed when project state is unreadable", result.upgrade)
	}
	if !contains(joinStrings(ui.VerboseCalls), "could not record recovered agent version") {
		t.Errorf("expected a verbose note about the failed recovery write, got %v", ui.VerboseCalls)
	}
}

func TestResolveBuildVersionNoNewerVersion(t *testing.T) {
	origLatest := agentLatestVersion
	defer func() { agentLatestVersion = origLatest }()
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.9.6", nil }

	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "2.0.0", state.AgentSourceTool)
	opts := options.RunOptions{Agent: "opencode2"}
	ui := &termiotest.Mock{}

	result, err := resolveBuildVersion(context.Background(), docker.Get(), k, opencodeResolved(t), false, ui, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.buildVersion != "2.0.0" {
		t.Errorf("expected current version 2.0.0, got %q", result.buildVersion)
	}
	if result.upgrade != nil {
		t.Error("expected no upgrade when no newer version exists")
	}
}

func TestResolveBuildVersionSkipsCheckWhenCheckedToday(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
	if err := seedRootState(state.RootState{Updates: state.Updates{Agents: map[string]state.AgentCheckState{
		"opencode2": {LastChecked: now(), LatestVersion: "1.2.0"},
	}}}); err != nil {
		t.Fatalf("seedRootState: %v", err)
	}

	origLatest := agentLatestVersion
	defer func() { agentLatestVersion = origLatest }()
	latestCalled := false
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) {
		latestCalled = true
		return "1.2.0", nil
	}

	opts := options.RunOptions{Agent: "opencode2"}
	ui := &termiotest.Mock{IsInteractiveResult: false}

	result, err := resolveBuildVersion(context.Background(), docker.Get(), k, opencodeResolved(t), false, ui, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.buildVersion != "1.0.0" {
		t.Errorf("expected current version 1.0.0, got %q", result.buildVersion)
	}
	if result.upgrade == nil || result.upgrade.target != "1.2.0" {
		t.Errorf("upgrade = %+v, want the cached 1.2.0 candidate", result.upgrade)
	}
	if latestCalled {
		t.Error("agentLatestVersion should NOT have been called when already checked today")
	}
}

// TestResolveBuildVersionRefreshesACachedPreGABeta pins the post-GA repair: a
// cached 0.0.0-beta-<build> latest is re-resolved instead of compared against
// the recorded beta, where plain semver orders the build numbers lexically.
func TestResolveBuildVersionRefreshesACachedPreGABeta(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "0.0.0-beta-9999", state.AgentSourceTool)
	if err := seedRootState(state.RootState{Updates: state.Updates{Agents: map[string]state.AgentCheckState{
		"opencode2": {LastChecked: now(), LatestVersion: "0.0.0-beta-10000"},
	}}}); err != nil {
		t.Fatalf("seedRootState: %v", err)
	}

	origLatest := agentLatestVersion
	defer func() { agentLatestVersion = origLatest }()
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) {
		return "2.2.6", nil
	}

	opts := options.RunOptions{Agent: "opencode2"}
	ui := &termiotest.Mock{IsInteractiveResult: true}

	result, err := resolveBuildVersion(
		context.Background(), docker.Get(), k, opencode2Resolved(t), false, ui, opts,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.buildVersion != "0.0.0-beta-9999" {
		t.Errorf("buildVersion = %q, want the recorded current 0.0.0-beta-9999", result.buildVersion)
	}
	if result.upgrade == nil || result.upgrade.target != "2.2.6" {
		t.Errorf("upgrade = %+v, want the refreshed 2.2.6 candidate", result.upgrade)
	}
	root, err := state.ReadRootState()
	if err != nil {
		t.Fatalf("ReadRootState: %v", err)
	}
	if cached := root.AgentCheck("opencode2").LatestVersion; cached != "2.2.6" {
		t.Errorf("cached latest = %q, want the refresh to replace the beta", cached)
	}
}

// TestResolveBuildVersionDoesNotReOfferVersion pins the offered-set gate: a
// release this project was already offered is not offered again, even though
// the cached and freshly fetched latest still name it.
func TestResolveBuildVersionDoesNotReOfferVersion(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatal(err)
	}
	hs.OfferedVersions = []string{"1.9.6"}
	if err := seedHomeState(k, *hs); err != nil {
		t.Fatal(err)
	}
	if err := seedRootState(state.RootState{Updates: state.Updates{Agents: map[string]state.AgentCheckState{
		"opencode2": {LastChecked: now().Add(-25 * time.Hour), LatestVersion: "1.9.6"},
	}}}); err != nil {
		t.Fatal(err)
	}

	origLatest := agentLatestVersion
	defer func() { agentLatestVersion = origLatest }()
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.9.6", nil }

	opts := options.RunOptions{Agent: "opencode2"}
	ui := &termiotest.Mock{IsInteractiveResult: true}

	result, err := resolveBuildVersion(context.Background(), docker.Get(), k, opencodeResolved(t), false, ui, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.buildVersion != "1.0.0" {
		t.Errorf("expected current version 1.0.0, got %q", result.buildVersion)
	}
	if result.upgrade != nil {
		t.Error("expected no upgrade for an already-offered version")
	}
}

func TestResolveBuildVersionUnparsableLatestKeepsCurrent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)

	origLatest := agentLatestVersion
	defer func() { agentLatestVersion = origLatest }()
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "not-a-version", nil }

	opts := options.RunOptions{Agent: "opencode2"}
	ui := &termiotest.Mock{IsInteractiveResult: true}

	result, err := resolveBuildVersion(
		context.Background(), docker.Get(), k, opencode2Resolved(t), false, ui, opts,
	)
	if err != nil {
		t.Fatalf("unparsable latest version must not fail the session, got: %v", err)
	}
	if result.buildVersion != "1.0.0" {
		t.Errorf("expected current version 1.0.0, got %q", result.buildVersion)
	}
	if result.upgrade != nil {
		t.Error("expected no upgrade when the latest version is unparsable")
	}
}

func TestResolveBuildVersionOfflineDoesNotUpdateLastChecked(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)

	origLatest := agentLatestVersion
	defer func() { agentLatestVersion = origLatest }()
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) {
		return "", errors.New("network unreachable")
	}

	opts := options.RunOptions{Agent: "opencode2"}
	ui := &termiotest.Mock{IsInteractiveResult: true}

	result, err := resolveBuildVersion(context.Background(), docker.Get(), k, opencodeResolved(t), false, ui, opts)
	if err != nil {
		t.Fatalf("offline check must not fail the session, got: %v", err)
	}
	if result.buildVersion != "1.0.0" {
		t.Errorf("expected current version 1.0.0 when offline, got %q", result.buildVersion)
	}
	if result.upgrade != nil {
		t.Error("expected no upgrade when offline")
	}
	if len(ui.WarnCalls) == 0 {
		t.Error("expected a warning about the failed update check")
	}

	// The failed (offline) check must NOT refresh LastChecked, so the next
	// online run within the same day still retries.
	root, err := state.ReadRootState()
	if err != nil {
		t.Fatalf("ReadRootState: %v", err)
	}
	if !root.AgentCheck("opencode2").LastChecked.IsZero() {
		t.Errorf(
			"expected LastChecked to remain zero after offline check, got %v",
			root.AgentCheck("opencode2").LastChecked,
		)
	}
}

func TestResolveAgentVersionForBuild(t *testing.T) {
	tests := []struct {
		name             string
		source           string
		recordedVersion  string
		requestedVersion string
		wantVersion      string
		wantUserProvided bool
	}{
		{
			name:             "user-provided agent ignores the pin",
			source:           state.AgentSourceUser,
			recordedVersion:  "1.0.0",
			requestedVersion: "9.9.9",
			wantVersion:      "1.0.0",
			wantUserProvided: true,
		},
		{
			name:             "user-provided agent without a recorded version leaves resolution to the build",
			source:           state.AgentSourceUser,
			recordedVersion:  "",
			requestedVersion: "9.9.9",
			wantVersion:      "",
			wantUserProvided: true,
		},
		{
			name:             "tool-managed agent honors the pin",
			source:           state.AgentSourceTool,
			recordedVersion:  "1.0.0",
			requestedVersion: "9.9.9",
			wantVersion:      "9.9.9",
			wantUserProvided: false,
		},
		{
			name:             "tool-managed agent without a pin passes the request through",
			source:           state.AgentSourceTool,
			recordedVersion:  "1.0.0",
			requestedVersion: "",
			wantVersion:      "",
			wantUserProvided: false,
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := state.Key{Slug: "proj", Agent: "opencode2"}
			seedAgentState(t, k, testCase.recordedVersion, testCase.source)

			version, userProvided := ResolveAgentVersionForBuild(k, testCase.requestedVersion)
			if version != testCase.wantVersion {
				t.Errorf("version = %q, want %q", version, testCase.wantVersion)
			}
			if userProvided != testCase.wantUserProvided {
				t.Errorf("userProvided = %v, want %v", userProvided, testCase.wantUserProvided)
			}
		})
	}
}

func TestAvailableAgentUpgradeDefersWhenRootLockIsTakenDuringTheCheck(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
	if err := seedRootState(dueRootState()); err != nil {
		t.Fatal(err)
	}

	held := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})
	latestVersion := func(context.Context, agent.Agent) (string, error) {
		go func() {
			defer close(done)
			_, _ = state.WithRootState(true, func(*state.RootTxn) error {
				close(held)
				<-release
				return nil
			})
		}()
		<-held
		return "2.0.0", nil
	}
	t.Cleanup(func() {
		close(release)
		<-done
	})

	got := availableAgentUpgrade(
		context.Background(), opencodeResolved(t), k, "1.0.0", latestVersion, &termiotest.Mock{},
	)
	if got != nil {
		t.Errorf("availableAgentUpgrade = %+v, want the offer deferred while the root lock is held", got)
	}
}

// TestAvailableAgentUpgradeLockHeldDefers pins that a held root-state lock
// (e.g. an in-flight runtime-home copy campaign) defers the whole upgrade step
// to the next run instead of racing the other writer.
func TestAvailableAgentUpgradeLockHeldDefers(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)

	ok, err := state.WithRootState(true, func(*state.RootTxn) error {
		ui := &termiotest.Mock{IsInteractiveResult: true}
		got := availableAgentUpgrade(
			context.Background(), opencodeResolved(t), k, "1.0.0", agentLatestVersion, ui,
		)
		if got != nil {
			t.Errorf("availableAgentUpgrade = %+v, want nil with a held lock", got)
		}
		return nil
	})
	if err != nil || !ok {
		t.Fatalf("WithRootState(blocking) = ok %v, err %v", ok, err)
	}
}

func TestAvailableAgentUpgradeRootStateReadErrorDoesNotClobber(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
	if err := seedRootState(state.RootState{
		Migrations: map[string]state.Migration{
			"runtime_home": {Status: state.MigrationDismissed},
		},
	}); err != nil {
		t.Fatal(err)
	}
	rootStatePath := filepath.Join(configpaths.Get().UserStateDir(), "state.yaml")
	corrupt := []byte("not: valid: yaml: [")
	if err := os.WriteFile(rootStatePath, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}

	origLatest := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.9.6", nil }
	t.Cleanup(func() { agentLatestVersion = origLatest })

	ui := &termiotest.Mock{}
	got := availableAgentUpgrade(context.Background(), opencodeResolved(t), k, "1.0.0", agentLatestVersion, ui)
	if got != nil {
		t.Errorf("availableAgentUpgrade = %+v, want nil on a root-state read error", got)
	}
	if !strings.Contains(strings.Join(ui.WarnCalls, " "), "could not read upgrade check state") {
		t.Errorf("expected a root-state read warning, got %v", ui.WarnCalls)
	}
	after, err := os.ReadFile(rootStatePath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !bytes.Equal(after, corrupt) {
		t.Errorf("root state was rewritten on a read error: got %q, want %q", after, corrupt)
	}
}

// TestAvailableAgentUpgradeWarnsOnRootStateWriteError pins that a failing
// root-state write (a read-only state directory) is a warning, and the offer
// still proceeds from the freshly fetched latest version.
func TestAvailableAgentUpgradeWarnsOnRootStateWriteError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: a read-only directory does not block writes")
	}
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
	if err := seedRootState(state.RootState{Updates: state.Updates{Agents: map[string]state.AgentCheckState{
		"opencode2": {LastChecked: now().Add(-25 * time.Hour), LatestVersion: "1.0.0"},
	}}}); err != nil {
		t.Fatal(err)
	}
	stateDir := configpaths.Get().UserStateDir()
	if err := os.MkdirAll(filepath.Join(stateDir, "locks"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "locks", "root.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(stateDir, 0o500); err != nil {
		t.Skipf("cannot chmod state dir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(stateDir, 0o700) })

	origLatest := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.9.6", nil }
	t.Cleanup(func() { agentLatestVersion = origLatest })

	ui := &termiotest.Mock{}
	got := availableAgentUpgrade(context.Background(), opencodeResolved(t), k, "1.0.0", agentLatestVersion, ui)
	if got == nil || got.target != "1.9.6" {
		t.Fatalf("availableAgentUpgrade = %+v, want candidate targeting 1.9.6", got)
	}
	if !strings.Contains(strings.Join(ui.WarnCalls, " "), "could not persist upgrade check state") {
		t.Errorf("expected a root-state persist warning, got %v", ui.WarnCalls)
	}
}

// TestAvailableAgentUpgradeNoOfferWhenLatestEmpty pins that a successful check
// that yields no version never offers.
func TestAvailableAgentUpgradeNoOfferWhenLatestEmpty(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)

	origLatest := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "", nil }
	t.Cleanup(func() { agentLatestVersion = origLatest })

	got := availableAgentUpgrade(
		context.Background(), opencodeResolved(t), k, "1.0.0", agentLatestVersion, &termiotest.Mock{},
	)
	if got != nil {
		t.Errorf("availableAgentUpgrade = %+v, want nil for an empty latest", got)
	}
}

func TestCheckAgentUpgradeDefersWhenRootLockHeld(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if err := seedRootState(dueRootState()); err != nil {
		t.Fatal(err)
	}

	// Hold the root lock for the whole call: another process's in-flight
	// campaign is exactly the contended case the non-blocking read defers on.
	held := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = state.WithRootState(true, func(*state.RootTxn) error {
			close(held)
			<-release
			return nil
		})
	}()
	<-held
	t.Cleanup(func() {
		close(release)
		<-done
	})

	latestCalled := false
	origLatest := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) {
		latestCalled = true
		return "1.9.6", nil
	}
	t.Cleanup(func() { agentLatestVersion = origLatest })

	entry, checked := checkAgentUpgrade(
		context.Background(),
		opencodeAgent(t),
		&termiotest.Mock{},
		agentLatestVersion,
	)
	if checked {
		t.Error("checkAgentUpgrade must defer while the root lock is held")
	}
	if entry != (state.AgentCheckState{}) {
		t.Errorf("entry = %+v, want the zero value on defer", entry)
	}
	if latestCalled {
		t.Error("the version request must not run when the cached read was skipped")
	}
}

// TestCheckAgentUpgradeDefersWhenRootStateUnreadable pins the unreadable-cached
// read: an error from the root transaction warns and defers, and the version
// request never runs over an unknown document.
func TestCheckAgentUpgradeDefersWhenRootStateUnreadable(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	rootStatePath := filepath.Join(configpaths.Get().UserStateDir(), "state.yaml")
	if err := os.WriteFile(rootStatePath, []byte("not: valid: yaml: ["), 0o600); err != nil {
		t.Fatal(err)
	}

	latestCalled := false
	origLatest := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) {
		latestCalled = true
		return "1.9.6", nil
	}
	t.Cleanup(func() { agentLatestVersion = origLatest })

	ui := &termiotest.Mock{}
	entry, checked := checkAgentUpgrade(context.Background(), opencodeAgent(t), ui, agentLatestVersion)
	if checked {
		t.Error("checkAgentUpgrade must defer when the root state is unreadable")
	}
	if entry != (state.AgentCheckState{}) {
		t.Errorf("entry = %+v, want the zero value on defer", entry)
	}
	if latestCalled {
		t.Error("the version request must not run when the cached read failed")
	}
	if !strings.Contains(strings.Join(ui.WarnCalls, " "), "could not read upgrade check state") {
		t.Errorf("expected a root-state read warning, got %v", ui.WarnCalls)
	}
}

// TestCheckAgentUpgradeDefersWhenVersionRequestFails pins the offline arm: a
// failed version request warns, leaves the window open, and defers (checked
// false) so the caller retries next run.
func TestCheckAgentUpgradeDefersWhenVersionRequestFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if err := seedRootState(dueRootState()); err != nil {
		t.Fatal(err)
	}

	origLatest := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) {
		return "", errors.New("offline")
	}
	t.Cleanup(func() { agentLatestVersion = origLatest })

	ui := &termiotest.Mock{}
	entry, checked := checkAgentUpgrade(context.Background(), opencodeAgent(t), ui, agentLatestVersion)
	if checked {
		t.Error("checkAgentUpgrade must defer when the version request fails")
	}
	if entry != (state.AgentCheckState{}) {
		t.Errorf("entry = %+v, want the zero value on defer", entry)
	}
	if !strings.Contains(strings.Join(ui.WarnCalls, " "), "could not check for opencode2 updates") {
		t.Errorf("expected an offline warning, got %v", ui.WarnCalls)
	}
}

// TestCheckAgentUpgradeIgnoresFreshReleaseTheProfileRejects pins that a fresh
// release the profile does not accept is treated like an unavailable check: the
// update channel itself returning a pre-GA 0.0.0-beta-<build> must not reach
// NewerThan, which would order beta-9999 after beta-10000 and offer a downgrade.
func TestCheckAgentUpgradeIgnoresFreshReleaseTheProfileRejects(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if err := seedRootState(dueRootState()); err != nil {
		t.Fatal(err)
	}

	origLatest := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) {
		return "0.0.0-beta-9999", nil
	}
	t.Cleanup(func() { agentLatestVersion = origLatest })

	ui := &termiotest.Mock{}
	entry, checked := checkAgentUpgrade(context.Background(), opencode2Resolved(t).Profile, ui, agentLatestVersion)
	if checked {
		t.Error("checkAgentUpgrade must defer when the fetched release is not accepted")
	}
	if entry != (state.AgentCheckState{}) {
		t.Errorf("entry = %+v, want the zero value on defer", entry)
	}
	if !strings.Contains(strings.Join(ui.WarnCalls, " "), "could not check for opencode2 updates") {
		t.Errorf("expected a rejected-release warning, got %v", ui.WarnCalls)
	}
	root, err := state.ReadRootState()
	if err != nil {
		t.Fatalf("ReadRootState: %v", err)
	}
	if cached := root.AgentCheck("opencode2").LatestVersion; cached != "1.0.0" {
		t.Errorf("persisted LatestVersion = %q, want the cached 1.0.0 unchanged by a rejected release", cached)
	}
}

// TestResolveBuildVersionDoesNotOfferAFreshRejectedRelease pins the flow arm:
// with the update channel itself returning a pre-GA beta, nothing is offered,
// the recorded version is kept, and no prompt is shown.
func TestResolveBuildVersionDoesNotOfferAFreshRejectedRelease(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "0.0.0-beta-10000", state.AgentSourceTool)
	if err := seedRootState(state.RootState{Updates: state.Updates{Agents: map[string]state.AgentCheckState{
		"opencode2": {LastChecked: now(), LatestVersion: "0.0.0-beta-10000"},
	}}}); err != nil {
		t.Fatalf("seedRootState: %v", err)
	}

	origLatest := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) {
		return "0.0.0-beta-9999", nil
	}
	t.Cleanup(func() { agentLatestVersion = origLatest })

	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Error("resolveBuildVersion must not prompt")
		return "", nil
	}

	result, err := resolveBuildVersion(
		context.Background(), docker.Get(), k, opencode2Resolved(t), false, ui,
		options.RunOptions{Agent: "opencode2"},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.upgrade != nil {
		t.Errorf("upgrade = %+v, want no upgrade for a rejected release", result.upgrade)
	}
	if result.buildVersion != "0.0.0-beta-10000" {
		t.Errorf("buildVersion = %q, want the recorded 0.0.0-beta-10000", result.buildVersion)
	}
}

func TestCheckAgentUpgradeDefersWhenRootLockHeldDuringWrite(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if err := seedRootState(dueRootState()); err != nil {
		t.Fatal(err)
	}

	held := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})
	origLatest := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) {
		// Take the root lock while the request is "in flight" so the
		// subsequent write transaction contends.
		go func() {
			defer close(done)
			_, _ = state.WithRootState(true, func(*state.RootTxn) error {
				close(held)
				<-release
				return nil
			})
		}()
		<-held
		return "1.9.6", nil
	}
	t.Cleanup(func() { agentLatestVersion = origLatest })
	t.Cleanup(func() {
		close(release)
		<-done
	})

	entry, checked := checkAgentUpgrade(
		context.Background(),
		opencodeAgent(t),
		&termiotest.Mock{},
		agentLatestVersion,
	)
	if checked {
		t.Error("checkAgentUpgrade must defer when the write transaction is contended")
	}
	if entry.LatestVersion != "1.9.6" {
		t.Errorf("entry.LatestVersion = %q, want the freshly fetched 1.9.6", entry.LatestVersion)
	}
}

// TestCheckAgentUpgradeNetworkRunsWithoutRootLock is the #334 regression: the
// agent-version request must not run while the launcher-global root lock is held,
// so unrelated projects are not serialized behind one project's egress check. The
// stub asserts the lock is free by taking it non-blocking from inside the request.
func TestCheckAgentUpgradeNetworkRunsWithoutRootLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if err := seedRootState(state.RootState{Updates: state.Updates{Agents: map[string]state.AgentCheckState{
		"opencode2": {LastChecked: now().Add(-25 * time.Hour), LatestVersion: "1.0.0"},
	}}}); err != nil {
		t.Fatal(err)
	}

	origLatest := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) {
		ok, err := state.WithRootState(false, func(*state.RootTxn) error { return nil })
		if err != nil {
			t.Fatalf("WithRootState during the version request: %v", err)
		}
		if !ok {
			t.Error("the root lock is held while the version request runs")
		}
		return "1.9.6", nil
	}
	t.Cleanup(func() { agentLatestVersion = origLatest })

	entry, checked := checkAgentUpgrade(
		context.Background(),
		opencodeAgent(t),
		&termiotest.Mock{},
		agentLatestVersion,
	)
	if !checked {
		t.Fatal("checkAgentUpgrade deferred unexpectedly")
	}
	if entry.LatestVersion != "1.9.6" {
		t.Errorf("LatestVersion = %q, want 1.9.6", entry.LatestVersion)
	}
}

// TestCheckAgentUpgradeSkipsWriteWhenWindowRefreshedConcurrently is the
// single-write guard for #334: while one process's version request is in flight,
// another process may refresh the window. The re-check under the lock must then
// skip this process's write and reuse the freshest cached entry, so two
// concurrent due checks persist at most one refresh.
func TestCheckAgentUpgradeSkipsWriteWhenWindowRefreshedConcurrently(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if err := seedRootState(state.RootState{Updates: state.Updates{Agents: map[string]state.AgentCheckState{
		"opencode2": {LastChecked: now().Add(-25 * time.Hour), LatestVersion: "1.0.0"},
	}}}); err != nil {
		t.Fatal(err)
	}

	concurrentCheckedAt := now()
	origLatest := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) {
		ok, err := state.WithRootState(false, func(txn *state.RootTxn) error {
			txn.State().SetAgentCheck("opencode2", state.AgentCheckState{
				LastChecked:   concurrentCheckedAt,
				LatestVersion: "1.9.9",
			})
			return txn.Commit()
		})
		if err != nil {
			t.Fatalf("concurrent refresh: %v", err)
		}
		if !ok {
			t.Fatal("concurrent refresh could not take the free root lock")
		}
		return "1.9.6", nil
	}
	t.Cleanup(func() { agentLatestVersion = origLatest })

	entry, checked := checkAgentUpgrade(
		context.Background(),
		opencodeAgent(t),
		&termiotest.Mock{},
		agentLatestVersion,
	)
	if !checked {
		t.Fatal("checkAgentUpgrade deferred unexpectedly")
	}
	if entry.LatestVersion != "1.9.9" {
		t.Errorf("LatestVersion = %q, want the concurrently refreshed 1.9.9", entry.LatestVersion)
	}
	root, err := state.ReadRootState()
	if err != nil {
		t.Fatalf("ReadRootState: %v", err)
	}
	if got := root.AgentCheck("opencode2").LatestVersion; got != "1.9.9" {
		t.Errorf("persisted LatestVersion = %q, want 1.9.9 (this process's write must be skipped)", got)
	}
}

// TestCheckAgentUpgradeSecondReadErrorDefers pins that a root state that
// becomes unreadable between the cached read and the post-fetch write is warned
// about and deferred, rather than overwritten.
func TestCheckAgentUpgradeSecondReadErrorDefers(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if err := seedRootState(state.RootState{Updates: state.Updates{Agents: map[string]state.AgentCheckState{
		"opencode2": {LastChecked: now().Add(-25 * time.Hour), LatestVersion: "1.0.0"},
	}}}); err != nil {
		t.Fatal(err)
	}
	rootStatePath := filepath.Join(configpaths.Get().UserStateDir(), "state.yaml")

	origLatest := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) {
		// The document becomes unreadable while the request is in flight.
		if err := os.WriteFile(rootStatePath, []byte("not: valid: yaml: ["), 0o600); err != nil {
			t.Fatalf("corrupt root state: %v", err)
		}
		return "1.9.6", nil
	}
	t.Cleanup(func() { agentLatestVersion = origLatest })

	ui := &termiotest.Mock{}
	entry, checked := checkAgentUpgrade(context.Background(), opencodeAgent(t), ui, agentLatestVersion)
	if checked {
		t.Error("checkAgentUpgrade must defer when the root state becomes unreadable")
	}
	if entry != (state.AgentCheckState{}) {
		t.Errorf("entry = %+v, want the zero value on defer", entry)
	}
	if !strings.Contains(strings.Join(ui.WarnCalls, " "), "could not read upgrade check state") {
		t.Errorf("expected a root-state read warning, got %v", ui.WarnCalls)
	}
}

// TestCurrentAgentSourceReadsTheRecordedSource pins that the recorded agent
// source is returned, and nothing for a project without state.
func TestCurrentAgentSourceReadsTheRecordedSource(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	if got := currentAgentSource(k); got != "" {
		t.Errorf("currentAgentSource() = %q, want empty", got)
	}
	if err := seedHomeState(k, state.HomeState{AgentSource: state.AgentSourceUser}); err != nil {
		t.Fatal(err)
	}
	if got := currentAgentSource(k); got != state.AgentSourceUser {
		t.Errorf("currentAgentSource() = %q, want user", got)
	}
}

// TestCurrentAgentVersionAndSourceAreEmptyWhenStateCannotBeRead pins that an
// unreadable project state counts as "nothing recorded" rather than an error.
func TestCurrentAgentVersionAndSourceAreEmptyWhenStateCannotBeRead(t *testing.T) {
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	unreadableStates := map[string]func(t *testing.T){
		"corrupt state file": func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			stateDir := filepath.Join(configpaths.Get().UserStateDir(), k.Slug, k.Agent)
			if err := os.MkdirAll(stateDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(
				filepath.Join(stateDir, "state.yaml"),
				[]byte("::: not yaml :::"),
				0o600,
			); err != nil {
				t.Fatal(err)
			}
		},
		"state directory cannot be read": withFailingStateDir,
	}
	for name, arrange := range unreadableStates {
		t.Run(name, func(t *testing.T) {
			arrange(t)
			if got := currentAgentVersion(k); got != "" {
				t.Errorf("currentAgentVersion() = %q, want empty", got)
			}
			if got := currentAgentSource(k); got != "" {
				t.Errorf("currentAgentSource() = %q, want empty", got)
			}
		})
	}
}

// withFailingStateDir installs a ConfigPaths whose UserStateDir is a regular
// file, so any attempt to read or write <stateDir>/... fails.
func withFailingStateDir(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "userstate")
	if err := os.WriteFile(stateFile, []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	orig := configpaths.Get
	configpaths.Get = func() configpaths.ConfigPaths {
		return failingStateDirConfigPaths{stateDir: stateFile}
	}
	t.Cleanup(func() { configpaths.Get = orig })
}

// dueRootState seeds a root document whose opencode check is due (older than the
// once-per-day window), so checkAgentUpgrade would run the version request.
func dueRootState() state.RootState {
	return state.RootState{Updates: state.Updates{Agents: map[string]state.AgentCheckState{
		"opencode2": {LastChecked: now().Add(-25 * time.Hour), LatestVersion: "1.0.0"},
	}}}
}

// withExistingAgentVersion makes the project's existing runner image report the
// fixture baseline version.
func withExistingAgentVersion(t *testing.T) {
	t.Helper()
	withExistingAgentVersionValue(t, "1.0.0")
}

// withExistingAgentVersionValue makes the project's existing runner image report
// version, restoring the seam afterwards.
func withExistingAgentVersionValue(t *testing.T, version string) {
	t.Helper()
	orig := existingAgentVersion
	existingAgentVersion = func(_ context.Context, _ docker.Client, _, _ string) (string, bool) { return version, true }
	t.Cleanup(func() { existingAgentVersion = orig })
}

func TestResolveBuildVersionReconcilesDeadBuildingMarkerWithoutTouchingOfferedVersions(t *testing.T) {
	cases := []struct {
		name           string
		status         string
		skipVM         bool
		targetVersion  string
		wantMarkerKept bool
	}{
		{
			name:           "building marker clears",
			status:         state.PendingImageStatusBuilding,
			targetVersion:  "2.0.0",
			wantMarkerKept: false,
		},
		{
			name:           "built marker is kept",
			status:         state.PendingImageStatusBuilt,
			targetVersion:  "2.0.0",
			wantMarkerKept: true,
		},
		{
			name:           "loaded marker is kept",
			status:         state.PendingImageStatusLoaded,
			targetVersion:  "2.0.0",
			wantMarkerKept: true,
		},
		{
			name:           "skipVM leaves the building marker untouched",
			status:         state.PendingImageStatusBuilding,
			skipVM:         true,
			targetVersion:  "2.0.0",
			wantMarkerKept: true,
		},
		{
			name:           "building marker without an agent version clears",
			status:         state.PendingImageStatusBuilding,
			targetVersion:  "",
			wantMarkerKept: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := state.Key{Slug: "proj", Agent: "opencode2"}
			seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
			hs, err := state.ReadState(k)
			if err != nil {
				t.Fatalf("ReadState: %v", err)
			}
			hs.OfferedVersions = []string{"1.5.0", "2.0.0"}
			if err := seedHomeState(k, *hs); err != nil {
				t.Fatalf("seedHomeState: %v", err)
			}
			pending := state.PendingImage{
				Status:       tc.status,
				AgentVersion: tc.targetVersion,
				CreatedAt:    time.Now(),
			}
			if err := state.WritePendingImage(k, pending); err != nil {
				t.Fatalf("WritePendingImage: %v", err)
			}
			withExistingAgentVersionValue(t, "1.0.0")
			withMockAgentLatestVersion(t, "2.0.0")
			ui := &termiotest.Mock{IsInteractiveResult: true}
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
				t.Error("resolveBuildVersion must not prompt")
				return "", nil
			}

			got, err := resolveBuildVersion(
				context.Background(), docker.Get(), k, opencodeResolved(t), tc.skipVM, ui,
				options.RunOptions{Agent: "opencode2"},
			)
			if err != nil {
				t.Fatalf("resolveBuildVersion: %v", err)
			}
			if got.upgrade != nil {
				t.Errorf("upgrade = %+v, want nil for an already-offered release", got.upgrade)
			}
			if len(ui.WarnCalls) != 0 {
				t.Errorf("WarnCalls = %v, want none for a clean reconciliation", ui.WarnCalls)
			}
			after, err := state.ReadState(k)
			if err != nil {
				t.Fatalf("ReadState after: %v", err)
			}
			if !after.Offered("2.0.0") || !after.Offered("1.5.0") {
				t.Errorf("offered versions = %v, want offered versions untouched", after.OfferedVersions)
			}
			marker, markerErr := state.ReadPendingImage(k)
			if tc.wantMarkerKept {
				if markerErr != nil {
					t.Fatalf("ReadPendingImage: %v, want marker kept", markerErr)
				}
				if marker.Status != pending.Status || marker.AgentVersion != pending.AgentVersion {
					t.Errorf("pending marker = %+v, want preserved %+v", marker, pending)
				}
				return
			}
			if !errors.Is(markerErr, state.ErrPendingImageNotFound) {
				t.Errorf("ReadPendingImage = %+v, %v; want cleared", marker, markerErr)
			}
		})
	}
}

func TestResolveBuildVersionClearsDeadBuildingMarkerWithoutReleasingOffered(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
	if err := state.WithHomeState(k, func(hs *state.HomeState, _ bool) (bool, error) {
		hs.OfferedVersions = []string{"1.5.0", "2.0.0"}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := state.WritePendingImage(k, state.PendingImage{
		Status:       state.PendingImageStatusBuilding,
		AgentVersion: "2.0.0", CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	withExistingAgentVersionValue(t, "1.0.0")
	withMockAgentLatestVersion(t, "1.0.0")
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Error("resolveBuildVersion must not prompt")
		return "", nil
	}
	if _, err := resolveBuildVersion(
		context.Background(), docker.Get(), k,
		opencodeResolved(t), false, ui, options.RunOptions{Agent: "opencode2"},
	); err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if !hs.Offered("2.0.0") || !hs.Offered("1.5.0") {
		t.Errorf("OfferedVersions = %v, want offered versions untouched", hs.OfferedVersions)
	}
	if _, err := state.ReadPendingImage(k); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("ReadPendingImage = %v, want cleared", err)
	}
}

func TestReconcileStaleBackgroundImageMarkerBranches(t *testing.T) {
	key := state.Key{Slug: "proj", Agent: "opencode2"}

	t.Run("missing marker is silent", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ui := termiotest.NewTestMock(t)
		reconcileStaleBackgroundImageMarker(key, false, &ui)
		if len(ui.WarnCalls) != 0 {
			t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
		}
	})

	t.Run("corrupt marker warns", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		if err := os.MkdirAll(state.PendingImagePath(key), 0o700); err != nil {
			t.Fatal(err)
		}
		ui := termiotest.NewTestMock(t)
		reconcileStaleBackgroundImageMarker(key, false, &ui)
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "could not read pending image marker") {
			t.Errorf("WarnCalls = %v, want read warning", ui.WarnCalls)
		}
	})

	t.Run("building marker clears without touching offered versions", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		seedAgentState(t, key, "1.0.0", state.AgentSourceTool)
		if err := state.WithHomeState(key, func(hs *state.HomeState, _ bool) (bool, error) {
			hs.OfferedVersions = []string{"2.0.0"}
			return true, nil
		}); err != nil {
			t.Fatal(err)
		}
		pending := state.PendingImage{
			Status:       state.PendingImageStatusBuilding,
			AgentVersion: "2.0.0", CreatedAt: time.Now(),
		}
		if err := state.WritePendingImage(key, pending); err != nil {
			t.Fatal(err)
		}
		reconcileStaleBackgroundImageMarker(key, false, &termiotest.Mock{})
		hs, err := state.ReadState(key)
		if err != nil || !hs.Offered("2.0.0") {
			t.Errorf("OfferedVersions = %v (err %v), want offered version untouched", hs, err)
		}
		if _, err := state.ReadPendingImage(key); !errors.Is(err, state.ErrPendingImageNotFound) {
			t.Errorf("ReadPendingImage = %v, want building marker cleared", err)
		}
	})

	t.Run("clear failure warns and preserves offered versions", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		seedAgentState(t, key, "1.0.0", state.AgentSourceTool)
		if err := state.WithHomeState(key, func(hs *state.HomeState, _ bool) (bool, error) {
			hs.OfferedVersions = []string{"2.0.0"}
			return true, nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := state.WritePendingImage(key, state.PendingImage{
			Status:       state.PendingImageStatusBuilding,
			AgentVersion: "2.0.0", CreatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		removeErr := errors.New("clear boom")
		restore := state.OverridePendingImageRemoveForTest(func(string) error { return removeErr })
		defer restore()
		ui := termiotest.NewTestMock(t)
		reconcileStaleBackgroundImageMarker(key, false, &ui)
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "could not clear stale pending image marker") {
			t.Errorf("WarnCalls = %v, want clear warning", ui.WarnCalls)
		}
		hs, err := state.ReadState(key)
		if err != nil {
			t.Fatal(err)
		}
		if !hs.Offered("2.0.0") {
			t.Errorf("OfferedVersions = %v, want offered version untouched", hs.OfferedVersions)
		}
	})
}

func TestReconcileStaleBackgroundImageMarkerPreservesLiveJob(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, key, "1.0.0", state.AgentSourceTool)
	if err := state.WithHomeState(key, func(hs *state.HomeState, _ bool) (bool, error) {
		hs.OfferedVersions = []string{"2.0.0"}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	releaseJob, acquired, err := state.TryAcquirePendingImageJobLock(key)
	if err != nil || !acquired {
		t.Fatalf("TryAcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
	}
	pending := state.PendingImage{
		Status:       state.PendingImageStatusBuilding,
		AgentVersion: "2.0.0", CreatedAt: time.Now(),
	}
	if err := state.WritePendingImage(key, pending); err != nil {
		t.Fatal(err)
	}

	reconcileStaleBackgroundImageMarker(key, false, &termiotest.Mock{})
	hs, err := state.ReadState(key)
	if err != nil || !hs.Offered("2.0.0") {
		t.Errorf("OfferedVersions = %v (err %v), want offered version untouched", hs.OfferedVersions, err)
	}
	got, err := state.ReadPendingImage(key)
	if err != nil || got.Status != pending.Status {
		t.Errorf("ReadPendingImage = (%+v, %v), want live job marker preserved", got, err)
	}

	releaseJob()
	reconcileStaleBackgroundImageMarker(key, false, &termiotest.Mock{})
	hs, err = state.ReadState(key)
	if err != nil {
		t.Fatal(err)
	}
	if !hs.Offered("2.0.0") {
		t.Errorf("OfferedVersions = %v, want offered version untouched", hs.OfferedVersions)
	}
	if _, err := state.ReadPendingImage(key); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("ReadPendingImage = %v, want dead job marker cleared", err)
	}
}

func TestReconcileStaleBackgroundImageMarkerFailurePaths(t *testing.T) {
	t.Run("job lock check error warns", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "lock-error", Agent: "opencode2"}
		lockDir := state.ProjectVMLockDir(key)
		if err := os.MkdirAll(filepath.Dir(lockDir), 0o700); err != nil {
			t.Fatalf("mkdir lock parent: %v", err)
		}
		if err := os.WriteFile(lockDir, []byte("not a dir"), 0o600); err != nil {
			t.Fatalf("write lock dir file: %v", err)
		}
		ui := termiotest.NewTestMock(t)
		reconcileStaleBackgroundImageMarker(key, false, &ui)
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "could not check background image job liveness") {
			t.Errorf("WarnCalls = %v, want job liveness warning", ui.WarnCalls)
		}
	})

	t.Run("missing marker is a clean no-op", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "missing-marker", Agent: "opencode2"}
		ui := termiotest.NewTestMock(t)
		reconcileStaleBackgroundImageMarker(key, false, &ui)
		if len(ui.WarnCalls) != 0 {
			t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
		}
	})

	t.Run("unreadable marker warns", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "corrupt-marker", Agent: "opencode2"}
		if err := os.MkdirAll(state.PendingImagePath(key), 0o700); err != nil {
			t.Fatalf("mkdir marker path: %v", err)
		}
		ui := termiotest.NewTestMock(t)
		reconcileStaleBackgroundImageMarker(key, false, &ui)
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "could not read pending image marker") {
			t.Errorf("WarnCalls = %v, want read warning", ui.WarnCalls)
		}
	})

	t.Run("built marker is ignored", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "built-marker", Agent: "opencode2"}
		if err := state.WithHomeState(key, func(hs *state.HomeState, _ bool) (bool, error) {
			hs.OfferedVersions = []string{"2.0.0"}
			return true, nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := state.WritePendingImage(key, state.PendingImage{
			Status:       state.PendingImageStatusBuilt,
			AgentVersion: "2.0.0", CreatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		ui := termiotest.NewTestMock(t)
		reconcileStaleBackgroundImageMarker(key, false, &ui)
		if len(ui.WarnCalls) != 0 {
			t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
		}
		if _, err := state.ReadPendingImage(key); err != nil {
			t.Errorf("ReadPendingImage = %v, want built marker preserved", err)
		}
	})

	t.Run("clear failure warns", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "clear-fail", Agent: "opencode2"}
		if err := state.WithHomeState(key, func(hs *state.HomeState, _ bool) (bool, error) {
			hs.OfferedVersions = []string{"2.0.0"}
			return true, nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := state.WritePendingImage(key, state.PendingImage{
			Status:       state.PendingImageStatusBuilding,
			AgentVersion: "2.0.0", CreatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		removeErr := errors.New("remove boom")
		restore := state.OverridePendingImageRemoveForTest(func(string) error { return removeErr })
		defer restore()
		ui := termiotest.NewTestMock(t)
		reconcileStaleBackgroundImageMarker(key, false, &ui)
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "could not clear stale pending image marker") {
			t.Errorf("WarnCalls = %v, want clear warning", ui.WarnCalls)
		}
		hs, err := state.ReadState(key)
		if err != nil {
			t.Fatal(err)
		}
		if !hs.Offered("2.0.0") {
			t.Errorf("OfferedVersions = %v, want offered version untouched", hs.OfferedVersions)
		}
	})
}

func TestAvailableAgentUpgradeReturnsCandidateWithoutOffering(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seed := state.HomeState{
		HomeVolume:   "vol",
		ImageDigest:  "sha256:d",
		AgentVersion: "1.0.0",
		AgentSource:  state.AgentSourceTool,
		EnvState:     state.EnvState{Hash: "e"},
		SecretState:  state.SecretState{Hash: "s"},
	}
	if err := seedHomeState(k, seed); err != nil {
		t.Fatal(err)
	}
	ui := termiotest.NewTestMock(t)

	got := availableAgentUpgrade(
		context.Background(),
		opencodeResolved(t),
		k,
		"1.0.0",
		func(context.Context, agent.Agent) (string, error) { return "2.0.0", nil },
		&ui,
	)
	if got == nil || *got != (agentUpgrade{current: "1.0.0", target: "2.0.0"}) {
		t.Fatalf("availableAgentUpgrade = %+v, want candidate 1.0.0 -> 2.0.0", got)
	}
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if diff := cmp.Diff(seed, *hs); diff != "" {
		t.Errorf("HomeState = %+v, want unchanged %+v (-want +got):\n%s", *hs, seed, diff)
	}
}

func TestAvailableAgentUpgradeSkipsOfferedVersion(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatal(err)
	}
	hs.MarkOffered("2.0.0")
	if err := seedHomeState(k, *hs); err != nil {
		t.Fatal(err)
	}
	ui := termiotest.NewTestMock(t)

	got := availableAgentUpgrade(
		context.Background(),
		opencodeResolved(t),
		k,
		"1.0.0",
		func(context.Context, agent.Agent) (string, error) { return "2.0.0", nil },
		&ui,
	)
	if got != nil {
		t.Errorf("availableAgentUpgrade = %+v, want nil for an already-offered version", got)
	}
}

func TestAvailableAgentUpgradeOffersWhenStateMissing(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	ui := termiotest.NewTestMock(t)

	got := availableAgentUpgrade(
		context.Background(),
		opencodeResolved(t),
		k,
		"1.0.0",
		func(context.Context, agent.Agent) (string, error) { return "2.0.0", nil },
		&ui,
	)
	if got == nil || got.target != "2.0.0" {
		t.Fatalf("availableAgentUpgrade = %+v, want candidate targeting 2.0.0", got)
	}
	if _, err := state.ReadState(k); !errors.Is(err, state.ErrStateNotFound) {
		t.Fatalf("ReadState error = %v, want ErrStateNotFound (no state created)", err)
	}
}

func TestAvailableAgentUpgradeWarnsAndSuppressesOnProjectStateReadError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	if err := os.MkdirAll(filepath.Join(state.KeyDir(k), "state.yaml"), 0o700); err != nil {
		t.Fatal(err)
	}
	ui := termiotest.NewTestMock(t)

	got := availableAgentUpgrade(
		context.Background(),
		opencodeResolved(t),
		k,
		"1.0.0",
		func(context.Context, agent.Agent) (string, error) { return "2.0.0", nil },
		&ui,
	)
	if got != nil {
		t.Errorf("availableAgentUpgrade = %+v, want nil on project-state read error", got)
	}
	if !strings.Contains(strings.Join(ui.WarnCalls, " "), "could not read project state") {
		t.Errorf("WarnCalls = %v, want a project-state read warning", ui.WarnCalls)
	}
}

func TestResolveBuildVersionDoesNotPromptOrWriteOffered(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
	withExistingAgentVersionValue(t, "1.0.0")
	withMockAgentLatestVersion(t, "2.0.0")

	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("resolveBuildVersion must not prompt")
		return "", nil
	}
	result, err := resolveBuildVersion(
		context.Background(),
		docker.Get(),
		k,
		opencodeResolved(t),
		false,
		&ui,
		options.RunOptions{Agent: "opencode2"},
	)
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if result.buildVersion != "1.0.0" || result.userProvided {
		t.Errorf("resolveBuildVersion version/userProvided = (%q, %v), want (1.0.0, false)",
			result.buildVersion, result.userProvided)
	}
	if result.upgrade == nil || *result.upgrade != (agentUpgrade{current: "1.0.0", target: "2.0.0"}) {
		t.Fatalf("upgrade = %+v, want candidate 1.0.0 -> 2.0.0", result.upgrade)
	}
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatal(err)
	}
	if hs.Offered("2.0.0") {
		t.Errorf("OfferedVersions = %v, want no offered mark without an explicit don't-offer choice",
			hs.OfferedVersions)
	}
}

func TestResolveBuildVersionNoCurrentImageInteractiveVersionChoice(t *testing.T) {
	cases := []struct {
		name            string
		answer          string
		wantVersion     string
		wantOffered     string
		wantChoiceLabel string
	}{
		{
			name:            "builds the upgrade target",
			answer:          "1",
			wantVersion:     "2.0.0",
			wantChoiceLabel: "Rebuild now with",
		},
		{
			name:            "keeps current and marks target offered",
			answer:          "2",
			wantVersion:     "1.0.0",
			wantOffered:     "2.0.0",
			wantChoiceLabel: "don't offer",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			builtVersion := ""
			built := false
			dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
				ImageInspectFn: func(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
					if ref == "docker.io/library/debian:trixie-slim" {
						return client.ImageInspectResult{ID: "sha256:base"}, nil
					}
					if !built {
						return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
					}
					return client.ImageInspectResult{
						ID: "sha256:" + strings.Repeat("a", 64),
						Config: &dockerspec.DockerOCIImageConfig{
							Env: []string{"PATH=/usr/bin"},
							Labels: map[string]string{
								"org.agents-sandbox.identity.agent-version": builtVersion,
							},
						},
					}, nil
				},
				ImageBuildFn: func(_ context.Context, _ io.Reader, opts client.ImageBuildOptions) (client.ImageBuildResult, error) {
					built = true
					if arg := opts.BuildArgs["OPENCODE2_VERSION"]; arg != nil {
						builtVersion = *arg
					}
					return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
				},
			})
			session := sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)}
			selectCalls := 0
			var prompt string
			var choices []termio.Choice
			ui := termiotest.NewTestMock(t)
			ui.IsInteractiveResult = true
			ui.SelectFn = func(gotPrompt string, gotChoices []termio.Choice, _ string) (string, error) {
				selectCalls++
				prompt, choices = gotPrompt, gotChoices
				return tc.answer, nil
			}

			decision, err := planImageStage(
				context.Background(),
				docker.Get(),
				configpaths.Get(),
				session,
				versionDecision{
					buildVersion: "1.0.0",
					upgrade:      &agentUpgrade{current: "1.0.0", target: "2.0.0"},
				},
				false,
				options.RunOptions{Agent: "opencode2"},
				&ui,
			)
			if err != nil {
				t.Fatalf("planImageStage: %v", err)
			}
			if selectCalls != 1 {
				t.Errorf("select calls = %d, want 1", selectCalls)
			}
			if !strings.Contains(prompt, "agent 1.0.0 → 2.0.0") {
				t.Errorf("prompt = %q, want the agent upgrade cause", prompt)
			}
			if len(choices) != 2 {
				t.Fatalf("choices = %+v, want two forced version choices", choices)
			}
			if !slices.ContainsFunc(choices, func(c termio.Choice) bool {
				return strings.Contains(c.Label, tc.wantChoiceLabel)
			}) {
				t.Errorf("choices = %+v, want one labeled %q", choices, tc.wantChoiceLabel)
			}
			if !decision.Materialized {
				t.Error("Materialized = false, want the absent image materialized")
			}
			if decision.Plan.AgentVersion != tc.wantVersion ||
				decision.RunInfo.AgentVersion != tc.wantVersion ||
				builtVersion != tc.wantVersion {
				t.Errorf(
					"plan/run/built version = (%q, %q, %q), want %q",
					decision.Plan.AgentVersion, decision.RunInfo.AgentVersion, builtVersion, tc.wantVersion,
				)
			}
			if decision.OfferedVersion != tc.wantOffered {
				t.Errorf("OfferedVersion = %q, want %q", decision.OfferedVersion, tc.wantOffered)
			}
			if _, err := state.ReadState(session.key); !errors.Is(err, state.ErrStateNotFound) {
				t.Errorf("ReadState error = %v, want no offered mark persisted before home settlement", err)
			}
		})
	}
}

// TestPlanImageStageSkipVMDoesNotPromptForAbsentImageUpgrade pins that
// --dry-run-vm treats the absent-image upgrade choice as non-interactive: it
// logs availability, builds the current version, and records no offered mark.
func TestPlanImageStageSkipVMDoesNotPromptForAbsentImageUpgrade(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	builtVersion := ""
	built := false
	buildCalls := 0
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			if ref == "docker.io/library/debian:trixie-slim" {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			if !built {
				return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
			}
			return client.ImageInspectResult{
				ID: "sha256:" + strings.Repeat("b", 64),
				Config: &dockerspec.DockerOCIImageConfig{
					Env: []string{"PATH=/usr/bin"},
					Labels: map[string]string{
						"org.agents-sandbox.identity.agent-version": builtVersion,
					},
				},
			}, nil
		},
		ImageBuildFn: func(_ context.Context, _ io.Reader, opts client.ImageBuildOptions) (client.ImageBuildResult, error) {
			buildCalls++
			built = true
			if arg := opts.BuildArgs["OPENCODE2_VERSION"]; arg != nil {
				builtVersion = *arg
			}
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
	})
	session := sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)}
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("--dry-run-vm must not prompt for the absent-image upgrade choice")
		return "", nil
	}

	decision, err := planImageStage(
		context.Background(), docker.Get(), configpaths.Get(), session,
		versionDecision{
			buildVersion: "1.0.0",
			upgrade:      &agentUpgrade{current: "1.0.0", target: "2.0.0"},
		}, true,
		options.RunOptions{Agent: "opencode2"}, &ui,
	)
	if err != nil {
		t.Fatalf("planImageStage: %v", err)
	}
	if buildCalls != 1 || !decision.Materialized || builtVersion != "1.0.0" {
		t.Errorf("builds = %d, materialized = %v, built version = %q; want one 1.0.0 build",
			buildCalls, decision.Materialized, builtVersion)
	}
	if decision.Plan.AgentVersion != "1.0.0" || decision.RunInfo.AgentVersion != "1.0.0" {
		t.Errorf("plan/run versions = (%q, %q), want current 1.0.0",
			decision.Plan.AgentVersion, decision.RunInfo.AgentVersion)
	}
	if decision.OfferedVersion != "" {
		t.Errorf("OfferedVersion = %q, want no mark under --dry-run-vm", decision.OfferedVersion)
	}
	if !strings.Contains(strings.Join(ui.InfoCalls, "\n"), "opencode2 2.0.0 available (image has 1.0.0)") {
		t.Errorf("InfoCalls = %v, want the upgrade availability line", ui.InfoCalls)
	}
	if _, err := state.ReadState(session.key); !errors.Is(err, state.ErrStateNotFound) {
		t.Errorf("ReadState error = %v, want no state written", err)
	}
}

func TestAvailableAgentUpgradeReturnsNilWithoutCheckerOrCurrent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	latest := func(context.Context, agent.Agent) (string, error) {
		t.Fatal("availableAgentUpgrade must not check without a checker or current version")
		return "", nil
	}
	ui := termiotest.NewTestMock(t)

	if got := availableAgentUpgrade(
		context.Background(), opencodeResolved(t), k, "", latest, &ui,
	); got != nil {
		t.Errorf("availableAgentUpgrade(empty current) = %+v, want nil", got)
	}
	if got := availableAgentUpgrade(
		context.Background(), agent.Resolve(&fakeAgent{}), k, "1.0.0", latest, &ui,
	); got != nil {
		t.Errorf("availableAgentUpgrade(no checker) = %+v, want nil", got)
	}
}
