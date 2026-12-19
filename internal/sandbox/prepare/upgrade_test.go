package prepare

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"
	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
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

	result, err := resolveBuildVersion(
		context.Background(),
		nil,
		docker.Get(),
		k,
		opencodeResolved(t),
		false,
		&termiotest.Mock{},
		options.RunOptions{Agent: "opencode2", NoRebuild: true},
	)
	got, upgraded, offered := result.version, result.shallUpgrade, result.offeredVersion
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if got != "1.0.0" || upgraded || offered != "" {
		t.Errorf("resolveBuildVersion = (%q, %v, %q), want (\"1.0.0\", false, \"\")", got, upgraded, offered)
	}
}

// TestResolveBuildVersionAppliesTheUpgradePromptAnswer pins what each answer
// to the interactive upgrade prompt does: rebuild takes the newer release,
// keep and an unrecognized answer stay on the recorded one, quit aborts the
// session, and a failing prompt is reported.
func TestResolveBuildVersionAppliesTheUpgradePromptAnswer(t *testing.T) {
	selectErr := errors.New("selection failed")
	cases := []struct {
		name         string
		answer       string
		answerErr    error
		wantVersion  string
		wantUpgraded bool
		wantErr      error
	}{
		{name: "rebuild", answer: "r", wantVersion: "1.9.6", wantUpgraded: true},
		{name: "keep", answer: "k", wantVersion: "1.0.0"},
		{name: "unrecognized answer keeps", answer: "unknown", wantVersion: "1.0.0"},
		{name: "quit", answer: "q", wantErr: errUpgradeQuit},
		{name: "prompt fails", answerErr: selectErr, wantErr: selectErr},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			withMockAgentLatestVersion(t, "1.9.6")
			k := state.Key{Slug: "proj", Agent: "opencode2"}
			seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
			ui := &termiotest.Mock{
				IsInteractiveResult: true,
				SelectFn: func(string, []termio.Choice, string) (string, error) {
					return tc.answer, tc.answerErr
				},
			}

			result, err := resolveBuildVersion(
				context.Background(),
				nil,
				docker.Get(),
				k,
				opencodeResolved(t),
				false,
				ui,
				options.RunOptions{Agent: "opencode2"},
			)
			got, upgraded := result.version, result.shallUpgrade

			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("error = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveBuildVersion: %v", err)
			}
			if got != tc.wantVersion || upgraded != tc.wantUpgraded {
				t.Errorf("resolveBuildVersion = (%q, upgraded=%v), want (%q, upgraded=%v)",
					got, upgraded, tc.wantVersion, tc.wantUpgraded)
			}
		})
	}
}

// TestResolveBuildVersionWithoutUpgradeChecker pins that an agent without an
// upgrade checker reuses the recorded version without prompting.
func TestResolveBuildVersionWithoutUpgradeChecker(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "fake"}
	seedAgentState(t, k, "1.5.0", state.AgentSourceTool)
	result, err := resolveBuildVersion(
		context.Background(),
		nil,
		docker.Get(),
		k,
		agent.Resolve(&fakeAgent{}),
		false,
		&termiotest.Mock{},
		options.RunOptions{Agent: "opencode2"},
	)
	got, upgraded := result.version, result.shallUpgrade
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if got != "1.5.0" {
		t.Errorf("resolveBuildVersion = %q, want recorded version 1.5.0", got)
	}
	if upgraded {
		t.Error("expected upgraded=false for an agent without an upgrade checker")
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
		context.Background(),
		nil,
		docker.Get(),
		k,
		agent.Resolve(&fakeAgent{}),
		false,
		&termiotest.Mock{},
		options.RunOptions{Agent: "opencode2"},
	)
	got, upgraded := result.version, result.shallUpgrade
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if got != "1.5.0" {
		t.Errorf(
			"resolveBuildVersion = %q, want the recorded 1.5.0 (a checker-less agent must not adopt the image's 2.0.0)",
			got,
		)
	}
	if upgraded {
		t.Error("expected upgraded=false for an agent without an upgrade checker")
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
		context.Background(),
		nil,
		docker.Get(),
		k,
		opencodeResolved(t),
		false,
		&termiotest.Mock{},
		options.RunOptions{Agent: "opencode2"},
	)
	got, upgraded := result.version, result.shallUpgrade
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if upgraded {
		t.Error("expected upgraded=false for a user-provided agent")
	}
	if got != "9.9.9" {
		t.Errorf("resolveBuildVersion = %q, want recorded 9.9.9", got)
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
		context.Background(),
		nil,
		docker.Get(),
		k,
		opencodeResolved(t),
		false,
		&termiotest.Mock{},
		options.RunOptions{Agent: "opencode2"},
	)
	got, upgraded := result.version, result.shallUpgrade
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if upgraded {
		t.Error("expected upgraded=false for a user-provided agent")
	}
	if got != "" {
		t.Errorf("resolveBuildVersion = %q, want empty version", got)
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

	result, err := resolveBuildVersion(context.Background(), nil, docker.Get(), k, opencodeResolved(t), false, ui, opts)
	got, upgraded := result.version, result.shallUpgrade
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "2.0.0" {
		t.Errorf("expected pinned version 2.0.0, got %q", got)
	}
	if upgraded {
		t.Error("expected upgraded=false for a pinned version")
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

	result, err := resolveBuildVersion(context.Background(), nil, docker.Get(), k, opencodeResolved(t), false, ui, opts)
	got, upgraded := result.version, result.shallUpgrade
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "1.0.0" {
		t.Errorf("expected current version 1.0.0 for a non-interactive keep, got %q", got)
	}
	if upgraded {
		t.Error("expected upgraded=false for a non-interactive keep")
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

	result, err := resolveBuildVersion(context.Background(), nil, docker.Get(), k, opencodeResolved(t), false, ui, opts)
	got, upgraded := result.version, result.shallUpgrade
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "1.0.0" {
		t.Errorf("expected recorded user-provided version 1.0.0, got %q", got)
	}
	if upgraded {
		t.Error("expected upgraded=false for a user-provided agent")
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

	result, err := resolveBuildVersion(context.Background(), nil, docker.Get(), k, opencodeResolved(t), false, ui, opts)
	got, upgraded := result.version, result.shallUpgrade
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "" {
		t.Errorf("expected empty version (no baseline), got %q", got)
	}
	if upgraded {
		t.Error("expected upgraded=false without a baseline")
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

	var prompt string
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(p string, _ []termio.Choice, _ string) (string, error) {
			prompt = p
			return "k", nil
		},
	}

	result, err := resolveBuildVersion(
		context.Background(),
		nil,
		docker.Get(),
		k,
		opencodeResolved(t),
		false,
		ui,
		options.RunOptions{Agent: "opencode2"},
	)
	got, upgraded, offered := result.version, result.shallUpgrade, result.offeredVersion
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if got != "1.0.0" {
		t.Errorf("resolveBuildVersion = %q, want recovered baseline 1.0.0", got)
	}
	if upgraded {
		t.Error("expected upgraded=false for a keep choice")
	}
	if offered != "1.9.6" {
		t.Errorf("offered = %q, want the shown release 1.9.6 returned for deferred persistence", offered)
	}
	for _, want := range []string{"1.0.0", "1.9.6"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt %q must name both the recovered baseline and the available version (%s)", prompt, want)
		}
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
		context.Background(),
		nil,
		docker.Get(),
		k,
		opencodeResolved(t),
		false,
		&termiotest.Mock{},
		options.RunOptions{Agent: "opencode2"},
	)
	got, upgraded := result.version, result.shallUpgrade
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if got != "1.0.0" {
		t.Errorf("resolveBuildVersion = %q, want recovered 1.0.0", got)
	}
	if upgraded {
		t.Error("expected upgraded=false for a non-interactive keep")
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
		context.Background(),
		nil,
		docker.Get(),
		k,
		opencodeResolved(t),
		false,
		&termiotest.Mock{},
		options.RunOptions{Agent: "opencode2"},
	)
	got, upgraded := result.version, result.shallUpgrade
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if got != "1.0.0" {
		t.Errorf("resolveBuildVersion = %q, want recovered baseline 1.0.0 so the existing image is reused", got)
	}
	if upgraded {
		t.Error("expected upgraded=false when the check is offline")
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
		context.Background(),
		nil,
		docker.Get(),
		k,
		opencodeResolved(t),
		false,
		&termiotest.Mock{},
		options.RunOptions{Agent: "opencode2"},
	)
	got, upgraded := result.version, result.shallUpgrade
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if got != "1.0.0" {
		t.Errorf("resolveBuildVersion = %q, want the image's 1.0.0, not the stale 0.9.0", got)
	}
	if upgraded {
		t.Error("expected upgraded=false: 1.0.0 is not newer than the image's 1.0.0")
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
		context.Background(),
		nil,
		docker.Get(),
		k,
		opencodeResolved(t),
		false,
		&termiotest.Mock{},
		options.RunOptions{Agent: "opencode2", AgentVersion: "3.0.0"},
	)
	got := result.version
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if got != "3.0.0" {
		t.Errorf("resolveBuildVersion = %q, want the explicit pin 3.0.0", got)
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

	ui := &termiotest.Mock{SelectFn: func(string, []termio.Choice, string) (string, error) { return "k", nil }}
	result, err := resolveBuildVersion(
		context.Background(),
		nil,
		docker.Get(),
		k,
		opencodeResolved(t),
		false,
		ui,
		options.RunOptions{Agent: "opencode2"},
	)
	got, upgraded := result.version, result.shallUpgrade
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if got != "1.0.0" {
		t.Errorf("resolveBuildVersion = %q, want the recorded 1.0.0 kept for offline reuse", got)
	}
	if upgraded {
		t.Error("expected upgraded=false for a keep choice")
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
		context.Background(),
		nil,
		docker.Get(),
		k,
		opencodeResolved(t),
		false,
		ui,
		options.RunOptions{Agent: "opencode2"},
	)
	got, upgraded := result.version, result.shallUpgrade
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if got != "1.0.0" {
		t.Errorf("resolveBuildVersion = %q, want recovered 1.0.0 even when persistence fails", got)
	}
	if upgraded {
		t.Error("expected upgraded=false")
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

	result, err := resolveBuildVersion(context.Background(), nil, docker.Get(), k, opencodeResolved(t), false, ui, opts)
	got, upgraded := result.version, result.shallUpgrade
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "2.0.0" {
		t.Errorf("expected current version 2.0.0, got %q", got)
	}
	if upgraded {
		t.Error("expected upgraded=false when no newer version exists")
	}
}

func TestResolveBuildVersionNonInteractiveLogsUpgradeAvailable(t *testing.T) {
	origLatest := agentLatestVersion
	defer func() { agentLatestVersion = origLatest }()
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.9.6", nil }

	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
	opts := options.RunOptions{Agent: "opencode2"}
	ui := &termiotest.Mock{IsInteractiveResult: false}

	result, err := resolveBuildVersion(context.Background(), nil, docker.Get(), k, opencodeResolved(t), false, ui, opts)
	got, upgraded := result.version, result.shallUpgrade
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "1.0.0" {
		t.Errorf("expected current version 1.0.0, got %q", got)
	}
	if upgraded {
		t.Error("expected upgraded=false in a non-interactive session")
	}
	wantInfo := "opencode2 1.9.6 available (image has 1.0.0); run 'agents-sandbox build' to upgrade"
	if !slices.Contains(ui.InfoCalls, wantInfo) {
		t.Errorf("expected info %q in output, got %v", wantInfo, ui.InfoCalls)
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

	result, err := resolveBuildVersion(context.Background(), nil, docker.Get(), k, opencodeResolved(t), false, ui, opts)
	got, upgraded := result.version, result.shallUpgrade
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "1.0.0" {
		t.Errorf("expected current version 1.0.0, got %q", got)
	}
	if upgraded {
		t.Error("expected upgraded=false when already checked today")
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
		context.Background(),
		nil,
		docker.Get(),
		k,
		opencode2Resolved(t),
		false,
		ui,
		opts,
	)
	got, upgraded := result.version, result.shallUpgrade
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "2.2.6" {
		t.Errorf("expected the refreshed 2.2.6 release, got %q", got)
	}
	if !upgraded {
		t.Error("expected the refreshed release to be offered")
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

	result, err := resolveBuildVersion(context.Background(), nil, docker.Get(), k, opencodeResolved(t), false, ui, opts)
	got, upgraded := result.version, result.shallUpgrade
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "1.0.0" {
		t.Errorf("expected current version 1.0.0, got %q", got)
	}
	if upgraded {
		t.Error("expected upgraded=false for an already-offered version")
	}
}

func TestResolveBuildVersionRecordsOfferedBeforePrompt(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)

	origLatest := agentLatestVersion
	defer func() { agentLatestVersion = origLatest }()
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.9.6", nil }

	opts := options.RunOptions{Agent: "opencode2"}
	ui := &termiotest.Mock{IsInteractiveResult: true}

	if _, err := resolveBuildVersion(
		context.Background(),
		nil,
		docker.Get(),
		k,
		opencodeResolved(t),
		false,
		ui,
		opts,
	); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// The prompt was shown (mock default returns "r" → Rebuild), so 1.9.6 must
	// now be recorded as offered in this project's HomeState, and the root
	// window refreshed.
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if !hs.Offered("1.9.6") {
		t.Error("expected 1.9.6 to be recorded as offered after the prompt")
	}
	root, err := state.ReadRootState()
	if err != nil {
		t.Fatalf("ReadRootState: %v", err)
	}
	if root.AgentCheck("opencode2").LastChecked.IsZero() {
		t.Error("expected LastChecked to be refreshed after a successful check")
	}
}

// TestResolveBuildVersionUnparsableLatestKeepsCurrent pins the comparison arm
// through the flow: opencode2 accepts a non-beta string, so it reaches NewerThan,
// whose plain semver parse fails. An unparsable latest must never fail the
// session or offer an upgrade.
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
		context.Background(),
		nil,
		docker.Get(),
		k,
		opencode2Resolved(t),
		false,
		ui,
		opts,
	)
	got, upgraded := result.version, result.shallUpgrade
	if err != nil {
		t.Fatalf("unparsable latest version must not fail the session, got: %v", err)
	}
	if got != "1.0.0" {
		t.Errorf("expected current version 1.0.0, got %q", got)
	}
	if upgraded {
		t.Error("expected upgraded=false when the latest version is unparsable")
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

	result, err := resolveBuildVersion(context.Background(), nil, docker.Get(), k, opencodeResolved(t), false, ui, opts)
	got, upgraded := result.version, result.shallUpgrade
	if err != nil {
		t.Fatalf("offline check must not fail the session, got: %v", err)
	}
	if got != "1.0.0" {
		t.Errorf("expected current version 1.0.0 when offline, got %q", got)
	}
	if upgraded {
		t.Error("expected upgraded=false when offline")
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

// TestResolveBuildVersionPromptNamesThisProjectsVersion is the cross-project
// regression: a globally cached latest version must never make the prompt name
// another project's image version. The prompt's "current" is this project's
// HomeState baseline (1.0.0), not a machine-global value.
func TestResolveBuildVersionPromptNamesThisProjectsVersion(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	// latest known version cached globally; this project's image baseline is 1.0.0
	if err := seedRootState(state.RootState{Updates: state.Updates{Agents: map[string]state.AgentCheckState{
		"opencode2": {LastChecked: now().Add(-time.Hour), LatestVersion: "1.9.6"},
	}}}); err != nil {
		t.Fatal(err)
	}
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
	origLatest := agentLatestVersion
	t.Cleanup(func() { agentLatestVersion = origLatest })
	agentLatestVersion = func(context.Context, agent.Agent) (string, error) { return "1.9.6", nil }
	var prompt string
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(p string, _ []termio.Choice, _ string) (string, error) {
			prompt = p
			return "k", nil
		},
	}
	if _, err := resolveBuildVersion(
		context.Background(),
		nil,
		docker.Get(),
		k,
		opencodeResolved(t),
		false,
		ui,
		options.RunOptions{Agent: "opencode2"},
	); err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if !strings.Contains(prompt, "1.0.0") || !strings.Contains(prompt, "1.9.6") {
		t.Errorf("prompt %q must name both 1.0.0 and 1.9.6", prompt)
	}
}

// TestResolveAgentVersionForBuild pins the one shared precedence both the
// standalone build and a run derive from: a user-provided agent is not owned by
// the tool, so the pin is ignored and the recorded version is used with
// userProvided=true; every other project honors the requested pin.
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

// TestPromptUpgradeNamesBothVersions pins the PR #225 wording: the prompt and
// the Rebuild choice both name the available release and this project's current
// version, so the user can tell exactly what a rebuild would change.
func TestPromptUpgradeNamesBothVersions(t *testing.T) {
	var prompt string
	var choices []termio.Choice
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(p string, c []termio.Choice, _ string) (string, error) {
			prompt, choices = p, c
			return "k", nil
		},
	}
	if choice, err := promptUpgrade(
		ui,
		opencodeAgent(t),
		"1.0.0",
		"2.0.0",
		false,
	); err != nil ||
		choice != upgradeKeep {
		t.Fatalf("promptUpgrade: %v", err)
	}
	for _, want := range []string{"1.0.0", "2.0.0"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt %q must name %s", prompt, want)
		}
	}
	rebuild := slices.IndexFunc(choices, func(c termio.Choice) bool { return c.Key == "r" })
	if rebuild < 0 {
		t.Fatalf("Rebuild choice missing from %+v", choices)
	}
	description := choices[rebuild].Description
	for _, want := range []string{"1.0.0", "2.0.0"} {
		if !strings.Contains(description, want) {
			t.Errorf("Rebuild description %q must name %s", description, want)
		}
	}
}

// TestPendingUpgradeDefersWhenRootLockIsTakenDuringTheCheck pins that a root
// lock another process takes while the version request runs defers the offer
// to the next run, even though the request found a newer release.
func TestPendingUpgradeDefersWhenRootLockIsTakenDuringTheCheck(t *testing.T) {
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

	latest, offer := pendingUpgrade(
		context.Background(),
		opencodeResolved(t),
		k,
		&termiotest.Mock{},
		"1.0.0",
		latestVersion,
	)
	if offer || latest != "" {
		t.Errorf("pendingUpgrade = (%q, %v), want the offer deferred while the root lock is held", latest, offer)
	}
}

// TestPendingUpgradeLockHeldDefers pins that a held root-state lock (e.g. an
// in-flight runtime-home copy campaign) defers the whole upgrade step to the
// next run instead of racing the other writer.
func TestPendingUpgradeLockHeldDefers(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)

	ok, err := state.WithRootState(true, func(*state.RootTxn) error {
		ui := &termiotest.Mock{
			IsInteractiveResult: true,
			SelectFn: func(_ string, _ []termio.Choice, _ string) (string, error) {
				t.Error("must not prompt while the root-state lock is held")
				return "r", nil
			},
		}
		latest, offer := pendingUpgrade(context.Background(), opencodeResolved(t), k, ui, "1.0.0", agentLatestVersion)
		if offer || latest != "" {
			t.Errorf("pendingUpgrade = (%q, %v), want no offer with a held lock", latest, offer)
		}
		return nil
	})
	if err != nil || !ok {
		t.Fatalf("WithRootState(blocking) = ok %v, err %v", ok, err)
	}
}

// TestPendingUpgradeSuppressedWhenAlreadyOffered pins the HomeState offered
// gate: a version already offered for this project is not offered again.
func TestPendingUpgradeSuppressedWhenAlreadyOffered(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatal(err)
	}
	hs.MarkOffered("1.2.0")
	if err := seedHomeState(k, *hs); err != nil {
		t.Fatal(err)
	}
	if err := seedRootState(state.RootState{Updates: state.Updates{Agents: map[string]state.AgentCheckState{
		"opencode2": {LastChecked: now().Add(-time.Hour), LatestVersion: "1.2.0"},
	}}}); err != nil {
		t.Fatal(err)
	}

	origLatest := agentLatestVersion
	defer func() { agentLatestVersion = origLatest }()
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.2.0", nil }

	latest, offer := pendingUpgrade(
		context.Background(),
		opencodeResolved(t),
		k,
		&termiotest.Mock{IsInteractiveResult: true},
		"1.0.0",
		agentLatestVersion,
	)
	if offer || latest != "" {
		t.Errorf("pendingUpgrade = (%q, %v), want no offer for an already-offered version", latest, offer)
	}
}

// TestPendingUpgradeClaimSuppressesNextOffer pins the atomic claim: one
// pendingUpgrade call both checks the offered gate and records the mark in a
// single home transaction, so an immediate second launch reading the same state
// does not prompt again.
func TestPendingUpgradeClaimSuppressesNextOffer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
	if err := seedRootState(state.RootState{Updates: state.Updates{Agents: map[string]state.AgentCheckState{
		"opencode2": {LastChecked: now(), LatestVersion: "1.2.0"},
	}}}); err != nil {
		t.Fatalf("seedRootState: %v", err)
	}

	latest, offer := pendingUpgrade(
		context.Background(),
		opencodeResolved(t),
		k,
		&termiotest.Mock{},
		"1.0.0",
		agentLatestVersion,
	)
	if !offer || latest != "1.2.0" {
		t.Fatalf("first pendingUpgrade = (%q, %v), want (1.2.0, true)", latest, offer)
	}

	latest, offer = pendingUpgrade(
		context.Background(),
		opencodeResolved(t),
		k,
		&termiotest.Mock{},
		"1.0.0",
		agentLatestVersion,
	)
	if offer || latest != "" {
		t.Errorf("second pendingUpgrade = (%q, %v), want no offer after the first claimed it", latest, offer)
	}
}

// TestPendingUpgradeOfferedWritePreservesFingerprints is the property guard for
// pendingUpgrade's offered mark: recording the offered version must merge into
// the existing HomeState, never replace it, so the project's env/secret
// fingerprints survive.
func TestPendingUpgradeOfferedWritePreservesFingerprints(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seed := state.HomeState{
		HomeVolume:   "vol",
		ImageDigest:  "d",
		AgentVersion: "1.0.0",
		AgentSource:  state.AgentSourceTool,
		EnvState:     state.EnvState{Hash: "e"},
		SecretState:  state.SecretState{Hash: "s"},
	}
	if err := seedHomeState(k, seed); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	if err := seedRootState(state.RootState{Updates: state.Updates{Agents: map[string]state.AgentCheckState{
		"opencode2": {LastChecked: now(), LatestVersion: "1.2.0"},
	}}}); err != nil {
		t.Fatalf("seedRootState: %v", err)
	}

	origLatest := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) {
		t.Error("agentLatestVersion must not be called when the check is not due")
		return "", nil
	}
	t.Cleanup(func() { agentLatestVersion = origLatest })

	latest, offer := pendingUpgrade(
		context.Background(),
		opencodeResolved(t),
		k,
		&termiotest.Mock{},
		"1.0.0",
		agentLatestVersion,
	)
	if !offer || latest != "1.2.0" {
		t.Fatalf("pendingUpgrade = (%q, %v), want (1.2.0, true)", latest, offer)
	}

	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.EnvState.Hash != "e" || got.SecretState.Hash != "s" {
		t.Errorf("fingerprints not preserved: %+v", got)
	}
	want := seed
	want.MarkOffered("1.2.0")
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("offered write changed unrelated fields:\n got %+v\nwant %+v", *got, want)
	}
}

// TestPendingUpgradeRootStateReadErrorDoesNotClobber is the regression for the
// clobber bug: an unreadable root state (which holds the migrations registry and
// every other agent's cached check) must never be overwritten by the upgrade
// check. On a read error the step warns, returns no offer, and leaves the file
// byte-for-byte unchanged.
func TestPendingUpgradeRootStateReadErrorDoesNotClobber(t *testing.T) {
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
	latest, offer := pendingUpgrade(context.Background(), opencodeResolved(t), k, ui, "1.0.0", agentLatestVersion)
	if offer || latest != "" {
		t.Errorf("pendingUpgrade = (%q, %v), want no offer on a root-state read error", latest, offer)
	}
	if !strings.Contains(strings.Join(ui.WarnCalls, " "), "could not read upgrade check state") {
		t.Errorf("expected a root-state read warning, got %v", ui.WarnCalls)
	}
	got, err := os.ReadFile(rootStatePath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !bytes.Equal(got, corrupt) {
		t.Errorf("root state was rewritten on a read error: got %q, want %q", got, corrupt)
	}
}

// TestPendingUpgradeWarnsOnRootStateWriteError pins that a failing root-state
// write (a read-only state directory) is a warning, and the offer still
// proceeds from the freshly fetched latest version.
func TestPendingUpgradeWarnsOnRootStateWriteError(t *testing.T) {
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
	latest, offer := pendingUpgrade(context.Background(), opencodeResolved(t), k, ui, "1.0.0", agentLatestVersion)
	if !offer || latest != "1.9.6" {
		t.Fatalf("pendingUpgrade = (%q, %v), want (1.9.6, true)", latest, offer)
	}
	if !strings.Contains(strings.Join(ui.WarnCalls, " "), "could not persist upgrade check state") {
		t.Errorf("expected a root-state persist warning, got %v", ui.WarnCalls)
	}
}

// TestPendingUpgradeNoOfferWhenLatestEmpty pins that a successful check that
// yields no version never offers.
func TestPendingUpgradeNoOfferWhenLatestEmpty(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)

	origLatest := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "", nil }
	t.Cleanup(func() { agentLatestVersion = origLatest })

	latest, offer := pendingUpgrade(
		context.Background(),
		opencodeResolved(t),
		k,
		&termiotest.Mock{},
		"1.0.0",
		agentLatestVersion,
	)
	if offer || latest != "" {
		t.Errorf("pendingUpgrade = (%q, %v), want no offer for an empty latest", latest, offer)
	}
}

// TestPendingUpgradeWarnsOnProjectStateReadError pins that an unreadable
// project state (a directory at its path) is a warning and offers nothing.
func TestPendingUpgradeWarnsOnProjectStateReadError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	if err := seedRootState(state.RootState{Updates: state.Updates{Agents: map[string]state.AgentCheckState{
		"opencode2": {LastChecked: now(), LatestVersion: "1.2.0"},
	}}}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(
		filepath.Join(configpaths.Get().UserStateDir(), k.Slug, k.Agent, "state.yaml"),
		0o700,
	); err != nil {
		t.Fatal(err)
	}

	ui := &termiotest.Mock{}
	latest, offer := pendingUpgrade(context.Background(), opencodeResolved(t), k, ui, "1.0.0", agentLatestVersion)
	if offer || latest != "" {
		t.Errorf("pendingUpgrade = (%q, %v), want no offer on a project-state read error", latest, offer)
	}
	if !strings.Contains(strings.Join(ui.WarnCalls, " "), "could not read or persist project state") {
		t.Errorf("expected a project-state read warning, got %v", ui.WarnCalls)
	}
}

// TestPendingUpgradeOffersWhenProjectStateMissing pins that a project without
// state is offered the version but nothing is persisted: creating a state
// before home resolution would leave a fingerprint-less partial state that
// poisons home recovery.
func TestPendingUpgradeOffersWhenProjectStateMissing(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	if err := seedRootState(state.RootState{Updates: state.Updates{Agents: map[string]state.AgentCheckState{
		"opencode2": {LastChecked: now(), LatestVersion: "1.2.0"},
	}}}); err != nil {
		t.Fatal(err)
	}

	latest, offer := pendingUpgrade(
		context.Background(),
		opencodeResolved(t),
		k,
		&termiotest.Mock{},
		"1.0.0",
		agentLatestVersion,
	)
	if !offer || latest != "1.2.0" {
		t.Fatalf("pendingUpgrade = (%q, %v), want (1.2.0, true)", latest, offer)
	}
	if _, err := state.ReadState(k); !errors.Is(err, state.ErrStateNotFound) {
		t.Fatalf("ReadState error = %v, want ErrStateNotFound (no partial state written)", err)
	}
}

// TestPendingUpgradeWarnsOnProjectStateWriteError pins that a failing
// project-state write (a read-only key directory) is a warning and the offer is
// still returned.
func TestPendingUpgradeWarnsOnProjectStateWriteError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: a read-only directory does not block writes")
	}
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
	if err := seedRootState(state.RootState{Updates: state.Updates{Agents: map[string]state.AgentCheckState{
		"opencode2": {LastChecked: now(), LatestVersion: "1.2.0"},
	}}}); err != nil {
		t.Fatal(err)
	}
	keyDir := state.KeyDir(k)
	if err := os.Chmod(keyDir, 0o555); err != nil {
		t.Skipf("cannot chmod key dir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(keyDir, 0o700) })

	ui := &termiotest.Mock{}
	latest, offer := pendingUpgrade(context.Background(), opencodeResolved(t), k, ui, "1.0.0", agentLatestVersion)
	if !offer || latest != "1.2.0" {
		t.Fatalf("pendingUpgrade = (%q, %v), want (1.2.0, true)", latest, offer)
	}
	joined := strings.Join(ui.WarnCalls, " ")
	if !strings.Contains(joined, "could not read or persist project state") {
		t.Errorf("expected a project-state persist warning, got %q", joined)
	}
}

// TestCheckAgentUpgradeDefersWhenRootLockHeld pins that a contended root lock at
// the cached read defers the step without running the version request: the
// non-blocking read returns ok=false, and checkAgentUpgrade must propagate it
// rather than fall through to the network.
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

	var prompts []string
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(prompt string, _ []termio.Choice, defaultKey string) (string, error) {
		prompts = append(prompts, prompt)
		return defaultKey, nil
	}

	result, err := resolveBuildVersion(
		context.Background(),
		nil,
		docker.Get(),
		k,
		opencode2Resolved(t),
		false,
		ui,
		options.RunOptions{Agent: "opencode2"},
	)
	got, upgraded, offered := result.version, result.shallUpgrade, result.offeredVersion
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if upgraded || offered != "" {
		t.Errorf("resolveBuildVersion = (%q, %v, %q), want no upgrade and no offer", got, upgraded, offered)
	}
	if got != "0.0.0-beta-10000" {
		t.Errorf("version = %q, want the recorded 0.0.0-beta-10000", got)
	}
	if len(prompts) != 0 {
		t.Errorf("prompts = %v, want no upgrade prompt", prompts)
	}
}

// TestCheckAgentUpgradeDefersWhenRootLockHeldDuringWrite pins the post-request
// lock contention: if another process takes the root lock while the version
// request runs, the write is skipped and the check reports itself unchecked,
// so the caller defers the offer to the next run.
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
	origPresent := runnerImagePresent
	runnerImagePresent = func(_ context.Context, _ docker.Client, _, _ string) bool { return true }
	t.Cleanup(func() { runnerImagePresent = origPresent })
}

func TestPromptUpgradeOffersBackgroundOnlyWhenAllowed(t *testing.T) {
	t.Run("offers background when allowed", func(t *testing.T) {
		var choices []termio.Choice
		var defaultKey string
		ui := &termiotest.Mock{
			IsInteractiveResult: true,
			SelectFn: func(_ string, got []termio.Choice, gotDefault string) (string, error) {
				choices, defaultKey = got, gotDefault
				return "b", nil
			},
		}
		choice, err := promptUpgrade(ui, opencodeAgent(t), "1.0.0", "2.0.0", true)
		if err != nil {
			t.Fatalf("promptUpgrade: %v", err)
		}
		if choice != upgradeBackground {
			t.Errorf("choice = %v, want upgradeBackground", choice)
		}
		if defaultKey != "r" {
			t.Errorf("default key = %q, want r", defaultKey)
		}
		var keys []string
		for _, c := range choices {
			keys = append(keys, c.Key)
		}
		if want := []string{"r", "b", "k", "q"}; !slices.Equal(keys, want) {
			t.Errorf("choice keys = %v, want %v", keys, want)
		}
		for answer, want := range map[string]upgradeChoice{
			"r": upgradeNow,
			"b": upgradeBackground,
			"k": upgradeKeep,
		} {
			answerUI := &termiotest.Mock{
				IsInteractiveResult: true,
				SelectFn: func(string, []termio.Choice, string) (string, error) {
					return answer, nil
				},
			}
			got, err := promptUpgrade(answerUI, opencodeAgent(t), "1.0.0", "2.0.0", true)
			if err != nil {
				t.Fatalf("promptUpgrade(%q): %v", answer, err)
			}
			if got != want {
				t.Errorf("promptUpgrade(%q) = %v, want %v", answer, got, want)
			}
		}
		quitUI := &termiotest.Mock{
			IsInteractiveResult: true,
			SelectFn: func(string, []termio.Choice, string) (string, error) {
				return "q", nil
			},
		}
		got, err := promptUpgrade(quitUI, opencodeAgent(t), "1.0.0", "2.0.0", true)
		if !errors.Is(err, errUpgradeQuit) || got != upgradeQuit {
			t.Errorf("promptUpgrade(q) = (%v, %v), want (upgradeQuit, errUpgradeQuit)", got, err)
		}
		unknownUI := &termiotest.Mock{
			IsInteractiveResult: true,
			SelectFn: func(string, []termio.Choice, string) (string, error) {
				return "unknown", nil
			},
		}
		got, err = promptUpgrade(unknownUI, opencodeAgent(t), "1.0.0", "2.0.0", true)
		if err != nil || got != upgradeKeep {
			t.Errorf("promptUpgrade(unknown) = (%v, %v), want (upgradeKeep, nil)", got, err)
		}
	})

	t.Run("omits background when not allowed", func(t *testing.T) {
		var choices []termio.Choice
		var defaultKey string
		ui := &termiotest.Mock{
			IsInteractiveResult: true,
			SelectFn: func(_ string, got []termio.Choice, gotDefault string) (string, error) {
				choices, defaultKey = got, gotDefault
				return "k", nil
			},
		}
		choice, err := promptUpgrade(ui, opencodeAgent(t), "1.0.0", "2.0.0", false)
		if err != nil {
			t.Fatalf("promptUpgrade: %v", err)
		}
		if choice != upgradeKeep {
			t.Errorf("choice = %v, want upgradeKeep", choice)
		}
		if defaultKey != "r" {
			t.Errorf("default key = %q, want r", defaultKey)
		}
		var keys []string
		for _, c := range choices {
			keys = append(keys, c.Key)
			if c.Key == "b" {
				t.Errorf("background choice %+v offered when not allowed", c)
			}
		}
		if want := []string{"r", "k", "q"}; !slices.Equal(keys, want) {
			t.Errorf("choice keys = %v, want %v", keys, want)
		}
	})

	t.Run("non-interactive logs and keeps", func(t *testing.T) {
		ui := &termiotest.Mock{
			IsInteractiveResult: false,
			SelectFn: func(string, []termio.Choice, string) (string, error) {
				t.Fatal("non-interactive promptUpgrade must not select")
				return "", nil
			},
		}
		choice, err := promptUpgrade(ui, opencodeAgent(t), "1.0.0", "2.0.0", true)
		if err != nil {
			t.Fatalf("promptUpgrade: %v", err)
		}
		if choice != upgradeKeep {
			t.Errorf("choice = %v, want upgradeKeep", choice)
		}
		want := "opencode2 2.0.0 available (image has 1.0.0); run 'agents-sandbox build' to upgrade"
		if !slices.Contains(ui.InfoCalls, want) {
			t.Errorf("InfoCalls = %v, want %q", ui.InfoCalls, want)
		}
	})
}

func TestResolveBuildVersionBackgroundReturnsCurrentForRun(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
	withExistingAgentVersionValue(t, "1.0.0")
	withMockAgentLatestVersion(t, "2.0.0")
	client := &msbtest.MockMsbClient{
		GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
			return &msbtest.MockSandboxHandle{Status_: msb.SandboxStatusRunning}, nil
		},
	}
	selects := 0
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(_ string, choices []termio.Choice, _ string) (string, error) {
		selects++
		if !slices.ContainsFunc(choices, func(c termio.Choice) bool { return c.Key == "b" }) {
			t.Errorf("background choice missing from %+v", choices)
		}
		return "b", nil
	}

	got, err := resolveBuildVersion(
		context.Background(), client, docker.Get(), k, opencodeResolved(t), false, ui,
		options.RunOptions{Agent: "opencode2"},
	)
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if got.version != "1.0.0" {
		t.Errorf("version = %q, want current 1.0.0", got.version)
	}
	if got.shallUpgrade {
		t.Error("shallUpgrade = true, want false for a background upgrade")
	}
	if !got.backgroundUpgrade {
		t.Error("backgroundUpgrade = false, want true")
	}
	if got.backgroundVersion != "2.0.0" {
		t.Errorf("backgroundVersion = %q, want 2.0.0", got.backgroundVersion)
	}
	if got.offeredVersion != "2.0.0" {
		t.Errorf("offeredVersion = %q, want 2.0.0", got.offeredVersion)
	}
	if selects != 1 {
		t.Errorf("select calls = %d, want 1", selects)
	}
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if !hs.Offered("2.0.0") {
		t.Errorf("offered versions = %v, want 2.0.0 recorded", hs.OfferedVersions)
	}
}

func TestResolveBuildVersionOffersBackgroundWhenImageLacksReleaseLabel(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
	withMockAgentLatestVersion(t, "2.0.0")

	origVersion := existingAgentVersion
	existingAgentVersion = func(context.Context, docker.Client, string, string) (string, bool) {
		return "", false
	}
	t.Cleanup(func() { existingAgentVersion = origVersion })
	origPresent := runnerImagePresent
	runnerImagePresent = func(context.Context, docker.Client, string, string) bool { return true }
	t.Cleanup(func() { runnerImagePresent = origPresent })

	client := &msbtest.MockMsbClient{
		GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
			return &msbtest.MockSandboxHandle{Status_: msb.SandboxStatusRunning}, nil
		},
	}
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(_ string, choices []termio.Choice, _ string) (string, error) {
		if !slices.ContainsFunc(choices, func(c termio.Choice) bool { return c.Key == "b" }) {
			t.Errorf("background choice missing from %+v", choices)
		}
		return "b", nil
	}

	got, err := resolveBuildVersion(
		context.Background(), client, docker.Get(), k, opencodeResolved(t), false, ui,
		options.RunOptions{Agent: "opencode2"},
	)
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if !got.backgroundUpgrade || got.backgroundVersion != "2.0.0" {
		t.Errorf("resolveBuildVersion = %+v, want background upgrade to 2.0.0", got)
	}
}

func TestBackgroundUpgradeFailureReleasesOfferedClaim(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cancel bool
	}{
		{name: "build fails"},
		{name: "build cancelled", cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runBackgroundUpgradeFailureCase(t, tc.cancel)
		})
	}
	t.Run("successful build with failed load keeps the claim", runBackgroundUpgradeLoadFailureCase)
}

func runBackgroundUpgradeFailureCase(t *testing.T, cancel bool) {
	t.Helper()
	fixture := installUpgradeBackgroundFixture(t)
	var tasks *[]registeredBackgroundTask
	opts := options.RunOptions{
		Agent:               "opencode2",
		RegisterMaintenance: captureBackgroundTasks(&tasks),
	}
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		if !strings.Contains(prompt, "Rebuild the runner image with") {
			t.Fatalf("unexpected prompt %q", prompt)
		}
		return "b", nil
	}
	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if len(*tasks) != 1 {
		t.Fatalf("registered tasks = %d, want 1", len(*tasks))
	}
	before, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if !before.Offered("2.0.0") {
		t.Fatalf("offered versions before task = %v, want 2.0.0", before.OfferedVersions)
	}

	if cancel {
		buildStarted := make(chan struct{})
		fixture.dockerMock.ImageBuildFn = func(ctx context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			close(buildStarted)
			<-ctx.Done()
			return client.ImageBuildResult{}, ctx.Err()
		}
		taskCtx, cancelTask := context.WithCancel(context.Background())
		errCh := make(chan error, 1)
		go func() {
			errCh <- (*tasks)[0].run(taskCtx, &termiotest.Mock{})
		}()
		<-buildStarted
		cancelTask()
		if err := <-errCh; err == nil {
			t.Fatal("cancelled background task succeeded, want an error")
		}
	} else {
		fixture.dockerMock.ImageBuildFn = func(context.Context, io.Reader, client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{}, errors.New("build failed")
		}
		if err := (*tasks)[0].run(context.Background(), &termiotest.Mock{}); err == nil {
			t.Fatal("failing background task succeeded, want an error")
		}
	}

	after, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if after.Offered("2.0.0") {
		t.Errorf("offered versions = %v, want 2.0.0 released after failure", after.OfferedVersions)
	}
	want := *before
	want.OfferedVersions = nil
	if !reflect.DeepEqual(*after, want) {
		t.Errorf("released claim changed other fields:\n got %+v\nwant %+v", *after, want)
	}
	if _, err := state.ReadPendingImage(fixture.key); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("pending marker after failed build = %v, want not found", err)
	}

	secondUI := &termiotest.Mock{IsInteractiveResult: true}
	promptShown := false
	secondUI.SelectFn = func(string, []termio.Choice, string) (string, error) {
		promptShown = true
		return "k", nil
	}
	again, err := resolveBuildVersion(
		context.Background(), fixture.msbMock, docker.Get(), fixture.key,
		opencodeResolved(t), false, secondUI, options.RunOptions{Agent: "opencode2"},
	)
	if err != nil {
		t.Fatalf("second resolveBuildVersion: %v", err)
	}
	if !promptShown || again.offeredVersion != "2.0.0" {
		t.Errorf("second resolveBuildVersion = %+v (prompted=%v), want 2.0.0 offered again",
			again, promptShown)
	}
	if again.version != "1.0.0" || again.backgroundUpgrade || again.shallUpgrade {
		t.Errorf("second resolveBuildVersion = %+v, want current version kept", again)
	}
}

func runBackgroundUpgradeLoadFailureCase(t *testing.T) {
	t.Helper()
	fixture := installUpgradeBackgroundFixture(t)
	fixture.msbMock.ImageLoadFn = func(context.Context, string, io.Reader) error {
		return errors.New("load failed")
	}
	var tasks *[]registeredBackgroundTask
	opts := options.RunOptions{
		Agent:               "opencode2",
		RegisterMaintenance: captureBackgroundTasks(&tasks),
	}
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		if !strings.Contains(prompt, "Rebuild the runner image with") {
			t.Fatalf("unexpected prompt %q", prompt)
		}
		return "b", nil
	}
	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if len(*tasks) != 1 {
		t.Fatalf("registered tasks = %d, want 1", len(*tasks))
	}
	if err := (*tasks)[0].run(context.Background(), &termiotest.Mock{}); err == nil {
		t.Fatal("background task succeeded with a failed load, want an error")
	}
	if *fixture.buildCalls != 1 {
		t.Errorf("docker build calls = %d, want 1", *fixture.buildCalls)
	}
	hs, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if !hs.Offered("2.0.0") {
		t.Errorf("offered versions = %v, want 2.0.0 kept after a successful build", hs.OfferedVersions)
	}
	marker, err := state.ReadPendingImage(fixture.key)
	if err != nil {
		t.Fatalf("ReadPendingImage: %v", err)
	}
	if marker.Status != state.PendingImageStatusBuilt || marker.Trigger != backgroundTriggerUpgrade ||
		marker.AgentVersion != "2.0.0" {
		t.Errorf("pending marker = %+v, want built upgrade marker kept for lazy load", marker)
	}
}

func TestReleaseOfferedVersionWarnsOnFailure(t *testing.T) {
	withFailingStateDir(t)
	reporter := &termiotest.Mock{}
	var logger termio.Reporter = reporter
	releaseOfferedVersion(state.Key{Slug: "proj", Agent: "opencode2"}, "2.0.0", logger)
	if !strings.Contains(strings.Join(reporter.WarnCalls, " "), "could not release offered upgrade version") {
		t.Errorf("reporter WarnCalls = %v, want a release failure warning", reporter.WarnCalls)
	}
}

func TestBackgroundUpgradeFailureReleaseWarningUsesTaskReporter(t *testing.T) {
	installUpgradeBackgroundFixture(t)
	var tasks *[]registeredBackgroundTask
	opts := options.RunOptions{
		Agent:               "opencode2",
		RegisterMaintenance: captureBackgroundTasks(&tasks),
	}
	prepareUI := &termiotest.Mock{IsInteractiveResult: true}
	prepareUI.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		if !strings.Contains(prompt, "Rebuild the runner image with") {
			t.Fatalf("unexpected prompt %q", prompt)
		}
		return "b", nil
	}
	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, prepareUI)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if len(*tasks) != 1 {
		t.Fatalf("registered tasks = %d, want 1", len(*tasks))
	}
	warningsBeforeTask := slices.Clone(prepareUI.WarnCalls)
	withFailingStateDir(t)
	taskReporter := &termiotest.Mock{}
	if err := (*tasks)[0].run(context.Background(), taskReporter); err == nil {
		t.Fatal("background task succeeded with an unwritable state dir, want an error")
	}
	if !strings.Contains(strings.Join(taskReporter.WarnCalls, " "), "could not release offered upgrade version") {
		t.Errorf("task reporter WarnCalls = %v, want the release failure warning", taskReporter.WarnCalls)
	}
	if !slices.Equal(prepareUI.WarnCalls, warningsBeforeTask) {
		t.Errorf("prepare UI WarnCalls = %v, want unchanged %v", prepareUI.WarnCalls, warningsBeforeTask)
	}
}

func TestStaleBackgroundUpgradeMarkerReleasesClaimOnNextStart(t *testing.T) {
	cases := []struct {
		name           string
		status         string
		skipVM         bool
		targetVersion  string
		wantPrompt     bool
		wantMarkerKept bool
		wantClaimKept  bool
	}{
		{
			name:           "building upgrade releases claim and clears marker",
			status:         state.PendingImageStatusBuilding,
			targetVersion:  "2.0.0",
			wantPrompt:     true,
			wantMarkerKept: false,
			wantClaimKept:  true,
		},
		{
			name:           "built upgrade marker is kept with its claim",
			status:         state.PendingImageStatusBuilt,
			targetVersion:  "2.0.0",
			wantMarkerKept: true,
			wantClaimKept:  true,
		},
		{
			name:           "loaded upgrade marker is kept with its claim",
			status:         state.PendingImageStatusLoaded,
			targetVersion:  "2.0.0",
			wantMarkerKept: true,
			wantClaimKept:  true,
		},
		{
			name:           "skipVM leaves the building marker and claim untouched",
			status:         state.PendingImageStatusBuilding,
			skipVM:         true,
			targetVersion:  "2.0.0",
			wantMarkerKept: true,
			wantClaimKept:  true,
		},
		{
			name:           "building upgrade without an agent version is left untouched",
			status:         state.PendingImageStatusBuilding,
			targetVersion:  "",
			wantMarkerKept: true,
			wantClaimKept:  true,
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
				Trigger:      "upgrade",
				AgentVersion: tc.targetVersion,
				CreatedAt:    time.Now(),
			}
			if err := state.WritePendingImage(k, pending); err != nil {
				t.Fatalf("WritePendingImage: %v", err)
			}
			withExistingAgentVersionValue(t, "1.0.0")
			withMockAgentLatestVersion(t, "2.0.0")
			client := &msbtest.MockMsbClient{
				GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
					return &msbtest.MockSandboxHandle{Status_: msb.SandboxStatusRunning}, nil
				},
			}
			prompted := false
			ui := &termiotest.Mock{IsInteractiveResult: true}
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
				prompted = true
				return "k", nil
			}

			got, err := resolveBuildVersion(
				context.Background(), client, docker.Get(), k, opencodeResolved(t), tc.skipVM, ui,
				options.RunOptions{Agent: "opencode2"},
			)
			if err != nil {
				t.Fatalf("resolveBuildVersion: %v", err)
			}
			if prompted != tc.wantPrompt {
				t.Errorf("prompted = %v, want %v (result %+v)", prompted, tc.wantPrompt, got)
			}
			if tc.wantPrompt && got.offeredVersion != "2.0.0" {
				t.Errorf("offeredVersion = %q, want 2.0.0", got.offeredVersion)
			}

			if len(ui.WarnCalls) != 0 {
				t.Errorf("WarnCalls = %v, want none for a clean reconciliation", ui.WarnCalls)
			}
			after, err := state.ReadState(k)
			if err != nil {
				t.Fatalf("ReadState after: %v", err)
			}
			if gotClaim := after.Offered("2.0.0"); gotClaim != tc.wantClaimKept {
				t.Errorf("Offered(2.0.0) = %v, want %v (versions %v)",
					gotClaim, tc.wantClaimKept, after.OfferedVersions)
			}
			if !after.Offered("1.5.0") {
				t.Errorf("offered versions = %v, want unrelated 1.5.0 preserved", after.OfferedVersions)
			}
			marker, markerErr := state.ReadPendingImage(k)
			if tc.wantMarkerKept {
				if markerErr != nil {
					t.Fatalf("ReadPendingImage: %v, want marker kept", markerErr)
				}
				if marker.Status != pending.Status || marker.Trigger != pending.Trigger ||
					marker.AgentVersion != pending.AgentVersion {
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

func TestBackgroundUpgradeSuccessKeepsClaimAndAdopts(t *testing.T) {
	fixture := installUpgradeBackgroundFixture(t)
	var tasks *[]registeredBackgroundTask
	opts := options.RunOptions{
		Agent:               "opencode2",
		RegisterMaintenance: captureBackgroundTasks(&tasks),
	}
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		if !strings.Contains(prompt, "Rebuild the runner image with") {
			t.Fatalf("unexpected prompt %q", prompt)
		}
		return "b", nil
	}
	first, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, ui)
	if err != nil {
		t.Fatalf("first PrepareSandbox: %v", err)
	}
	defer first.Cleanup()
	if len(*tasks) != 1 {
		t.Fatalf("registered tasks = %d, want 1", len(*tasks))
	}
	if err := (*tasks)[0].run(context.Background(), &termiotest.Mock{}); err != nil {
		t.Fatalf("background task: %v", err)
	}
	hsAfterTask, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState after task: %v", err)
	}
	if !hsAfterTask.Offered("2.0.0") {
		t.Errorf("offered versions after success = %v, want 2.0.0 kept", hsAfterTask.OfferedVersions)
	}
	if hsAfterTask.AgentVersion != "1.0.0" || hsAfterTask.ImageDigest != fixture.oldDigest {
		t.Errorf("background task changed HomeState to %+v, want current version/digest untouched", hsAfterTask)
	}
	marker, err := state.ReadPendingImage(fixture.key)
	if err != nil {
		t.Fatalf("ReadPendingImage after task: %v", err)
	}
	if marker.Status != state.PendingImageStatusLoaded || marker.Trigger != "upgrade" ||
		marker.AgentVersion != "2.0.0" || marker.Digest != fixture.newDigest || marker.Ref != fixture.newRef {
		t.Errorf("pending marker = %+v, want loaded upgrade target", marker)
	}

	secondUI := &termiotest.Mock{IsInteractiveResult: true}
	secondUI.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("next start must not re-prompt for the adopted upgrade")
		return "", nil
	}
	second, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, secondUI)
	if err != nil {
		t.Fatalf("second PrepareSandbox: %v", err)
	}
	defer second.Cleanup()
	if got := second.ImageDigest(); got != fixture.newDigest {
		t.Errorf("session ImageDigest = %q, want adopted %q", got, fixture.newDigest)
	}
	if *fixture.buildCalls != 1 {
		t.Errorf("docker build calls = %d, want 1 (no rebuild on adoption)", *fixture.buildCalls)
	}
	if !fixture.existing.DidDestroy() {
		t.Error("existing VM was not recreated for the background-built image")
	}
	hsAfterAdoption, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState after adoption: %v", err)
	}
	if hsAfterAdoption.AgentVersion != "2.0.0" {
		t.Errorf("AgentVersion = %q, want adopted 2.0.0", hsAfterAdoption.AgentVersion)
	}
	if hsAfterAdoption.ImageDigest != fixture.newDigest {
		t.Errorf("ImageDigest = %q, want adopted %q", hsAfterAdoption.ImageDigest, fixture.newDigest)
	}
	if !hsAfterAdoption.Offered("2.0.0") {
		t.Errorf("offered versions = %v, want claim kept through adoption", hsAfterAdoption.OfferedVersions)
	}
	if _, err := state.ReadPendingImage(fixture.key); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("pending marker after adoption = %v, want cleared", err)
	}
}

func TestPromptUpgradeSelectErrorReturnsKeep(t *testing.T) {
	selectErr := errors.New("prompt boom")
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			return "", selectErr
		},
	}
	got, err := promptUpgrade(ui, opencodeAgent(t), "1.0.0", "2.0.0", true)
	if !errors.Is(err, selectErr) || got != upgradeKeep {
		t.Errorf("promptUpgrade error = (%v, %v), want (upgradeKeep, %v)", got, err, selectErr)
	}
}

func TestUpgradeBackgroundAvailableDecisionTable(t *testing.T) {
	key := state.Key{Slug: "proj", Agent: "opencode2"}
	origPresent := runnerImagePresent
	t.Cleanup(func() { runnerImagePresent = origPresent })
	dockertest.WithNoopDockerMock(t)

	cases := []struct {
		name         string
		skipVM       bool
		opts         options.RunOptions
		client       msb.Client
		presentCalls int
		present      bool
		getSandboxFn func(context.Context, string) (msb.SandboxHandle, error)
		want         bool
		wantVerbose  string
	}{
		{
			name:   "skipVM short-circuits before image probe",
			skipVM: true, client: &msbtest.MockMsbClient{}, want: false,
		},
		{
			name: "rebuild short-circuits",
			opts: options.RunOptions{Rebuild: true}, client: &msbtest.MockMsbClient{}, want: false,
		},
		{
			name: "no-rebuild short-circuits",
			opts: options.RunOptions{NoRebuild: true}, client: &msbtest.MockMsbClient{}, want: false,
		},
		{
			name:   "nil client short-circuits",
			client: nil, want: false,
		},
		{
			name:   "missing runner image stops",
			client: &msbtest.MockMsbClient{}, presentCalls: 1, present: false, want: false,
		},
		{
			name: "lookup error logs verbose and stops",
			client: &msbtest.MockMsbClient{GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
				return nil, errors.New("daemon boom")
			}},
			presentCalls: 1, present: true, want: false,
			wantVerbose: "project VM lookup for background upgrade eligibility failed",
		},
		{
			name: "not found stops",
			client: &msbtest.MockMsbClient{GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
				return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: "missing"}
			}},
			presentCalls: 1, present: true, want: false,
		},
		{
			name: "nil handle stops",
			client: &msbtest.MockMsbClient{GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
				return nil, nil //nolint:nilnil // the seam may report found with a nil handle
			}},
			presentCalls: 1, present: true, want: false,
		},
		{
			name: "stopped VM stops",
			client: &msbtest.MockMsbClient{GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
				return &msbtest.MockSandboxHandle{Status_: msb.SandboxStatusStopped}, nil
			}},
			presentCalls: 1, present: true, want: false,
		},
		{
			name: "running VM allows background",
			client: &msbtest.MockMsbClient{GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
				return &msbtest.MockSandboxHandle{Status_: msb.SandboxStatusRunning}, nil
			}},
			presentCalls: 1, present: true, want: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			presentCalls := 0
			runnerImagePresent = func(context.Context, docker.Client, string, string) bool {
				presentCalls++
				return tc.present
			}
			ui := termiotest.NewTestMock(t)
			got := upgradeBackgroundAvailable(
				context.Background(), tc.client, docker.Get(), key,
				tc.skipVM, tc.opts, &ui,
			)
			if got != tc.want {
				t.Errorf("upgradeBackgroundAvailable = %v, want %v", got, tc.want)
			}
			if presentCalls != tc.presentCalls {
				t.Errorf("runnerImagePresent calls = %d, want %d", presentCalls, tc.presentCalls)
			}
			if tc.wantVerbose != "" && !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), tc.wantVerbose) {
				t.Errorf("VerboseCalls = %v, want %q", ui.VerboseCalls, tc.wantVerbose)
			}
		})
	}
}

func TestResolveBuildVersionNonInteractiveSkipsBackgroundProbe(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
	withMockAgentLatestVersion(t, "2.0.0")
	withExistingAgentVersionValue(t, "1.0.0")
	presentCalls := 0
	runnerImagePresent = func(context.Context, docker.Client, string, string) bool {
		presentCalls++
		return true
	}
	client := &msbtest.MockMsbClient{
		GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
			return &msbtest.MockSandboxHandle{Status_: msb.SandboxStatusRunning}, nil
		},
	}
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = false
	got, err := resolveBuildVersion(
		context.Background(), client, docker.Get(), k, opencodeResolved(t), false, &ui,
		options.RunOptions{Agent: "opencode2"},
	)
	if err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if got.version != "1.0.0" || got.shallUpgrade || got.backgroundUpgrade || got.offeredVersion != "2.0.0" {
		t.Errorf("resolveBuildVersion = %+v, want non-interactive keep with offered claim", got)
	}
	if presentCalls != 0 {
		t.Errorf("runnerImagePresent calls = %d, want 0 for non-interactive UI", presentCalls)
	}
}

func TestStaleBackgroundUpgradeMarkerReleasesClaimWithoutReoffer(t *testing.T) {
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
		Status: state.PendingImageStatusBuilding, Trigger: backgroundTriggerUpgrade,
		AgentVersion: "2.0.0", CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	withExistingAgentVersionValue(t, "1.0.0")
	withMockAgentLatestVersion(t, "1.0.0")
	prompted := false
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			prompted = true
			return "k", nil
		},
	}
	if _, err := resolveBuildVersion(
		context.Background(), &msbtest.MockMsbClient{}, docker.Get(), k,
		opencodeResolved(t), false, ui, options.RunOptions{Agent: "opencode2"},
	); err != nil {
		t.Fatalf("resolveBuildVersion: %v", err)
	}
	if prompted {
		t.Error("resolveBuildVersion prompted despite no newer version")
	}
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.Offered("2.0.0") {
		t.Errorf("OfferedVersions = %v, want 2.0.0 released with no re-offer", hs.OfferedVersions)
	}
	if !hs.Offered("1.5.0") {
		t.Errorf("OfferedVersions = %v, want unrelated 1.5.0 preserved", hs.OfferedVersions)
	}
	if _, err := state.ReadPendingImage(k); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("ReadPendingImage = %v, want cleared", err)
	}
}

func TestReconcileStaleBackgroundUpgradeMarkerBranches(t *testing.T) {
	key := state.Key{Slug: "proj", Agent: "opencode2"}

	t.Run("missing marker is silent", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ui := termiotest.NewTestMock(t)
		reconcileStaleBackgroundUpgradeMarker(key, false, &ui)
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
		reconcileStaleBackgroundUpgradeMarker(key, false, &ui)
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "could not read pending image marker") {
			t.Errorf("WarnCalls = %v, want read warning", ui.WarnCalls)
		}
	})

	t.Run("non-upgrade building marker is left untouched", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		seedAgentState(t, key, "1.0.0", state.AgentSourceTool)
		if err := state.WithHomeState(key, func(hs *state.HomeState, _ bool) (bool, error) {
			hs.OfferedVersions = []string{"2.0.0"}
			return true, nil
		}); err != nil {
			t.Fatal(err)
		}
		pending := state.PendingImage{
			Status: state.PendingImageStatusBuilding, Trigger: backgroundTriggerStale,
			AgentVersion: "2.0.0", CreatedAt: time.Now(),
		}
		if err := state.WritePendingImage(key, pending); err != nil {
			t.Fatal(err)
		}
		reconcileStaleBackgroundUpgradeMarker(key, false, &termiotest.Mock{})
		hs, err := state.ReadState(key)
		if err != nil || !hs.Offered("2.0.0") {
			t.Errorf("OfferedVersions = %v (err %v), want claim kept", hs, err)
		}
		got, err := state.ReadPendingImage(key)
		if err != nil || !pendingImagesEqualForPrepare(got, pending) {
			t.Errorf("ReadPendingImage = (%+v, %v), want preserved", got, err)
		}
	})

	t.Run("clear failure warns after releasing claim", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		seedAgentState(t, key, "1.0.0", state.AgentSourceTool)
		if err := state.WithHomeState(key, func(hs *state.HomeState, _ bool) (bool, error) {
			hs.OfferedVersions = []string{"2.0.0"}
			return true, nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := state.WritePendingImage(key, state.PendingImage{
			Status: state.PendingImageStatusBuilding, Trigger: backgroundTriggerUpgrade,
			AgentVersion: "2.0.0", CreatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		removeErr := errors.New("clear boom")
		restore := state.OverridePendingImageRemoveForTest(func(string) error { return removeErr })
		defer restore()
		ui := termiotest.NewTestMock(t)
		reconcileStaleBackgroundUpgradeMarker(key, false, &ui)
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "could not clear stale pending image marker") {
			t.Errorf("WarnCalls = %v, want clear warning", ui.WarnCalls)
		}
		hs, err := state.ReadState(key)
		if err != nil {
			t.Fatal(err)
		}
		if hs.Offered("2.0.0") {
			t.Errorf("OfferedVersions = %v, want claim released despite clear failure", hs.OfferedVersions)
		}
	})
}

func TestRecoverAgentVersionReturnsFoundFlag(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, key, "1.0.0", state.AgentSourceTool)
	orig := existingAgentVersion
	t.Cleanup(func() { existingAgentVersion = orig })

	cases := []struct {
		name      string
		imageVer  string
		imageOK   bool
		wantVer   string
		wantFound bool
	}{
		{
			name:      "missing image keeps fallback without found",
			imageVer:  "",
			imageOK:   false,
			wantVer:   "1.0.0",
			wantFound: false,
		},
		{name: "matching image reports found", imageVer: "1.0.0", imageOK: true, wantVer: "1.0.0", wantFound: true},
		{
			name:      "different image wins and reports found",
			imageVer:  "2.0.0",
			imageOK:   true,
			wantVer:   "2.0.0",
			wantFound: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			existingAgentVersion = func(context.Context, docker.Client, string, string) (string, bool) {
				return tc.imageVer, tc.imageOK
			}
			ui := termiotest.NewTestMock(t)
			got, found := recoverAgentVersion(context.Background(), docker.Get(), key, "1.0.0", &ui)
			if got != tc.wantVer || found != tc.wantFound {
				t.Errorf("recoverAgentVersion = (%q, %v), want (%q, %v)", got, found, tc.wantVer, tc.wantFound)
			}
		})
	}
}

func TestResolveBuildVersionPromptErrorReturnsZeroResult(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
	withMockAgentLatestVersion(t, "2.0.0")
	withExistingAgentVersionValue(t, "1.0.0")
	selectErr := errors.New("prompt boom")
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			return "", selectErr
		},
	}
	got, err := resolveBuildVersion(
		context.Background(), &msbtest.MockMsbClient{}, docker.Get(), k,
		opencodeResolved(t), false, ui, options.RunOptions{Agent: "opencode2"},
	)
	if !errors.Is(err, selectErr) {
		t.Fatalf("resolveBuildVersion error = %v, want %v", err, selectErr)
	}
	if got != (buildVersionResult{}) {
		t.Errorf("resolveBuildVersion result = %+v, want zero result", got)
	}
}

func TestPromptUpgradeRejectsBackgroundChoiceWhenNotAllowed(t *testing.T) {
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			return "b", nil
		},
	}
	got, err := promptUpgrade(ui, opencodeAgent(t), "1.0.0", "2.0.0", false)
	if err != nil || got != upgradeKeep {
		t.Errorf("promptUpgrade(b without background) = (%v, %v), want (upgradeKeep, nil)", got, err)
	}
}
