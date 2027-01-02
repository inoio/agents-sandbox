package prepare

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/require"
	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/agent/agenttest"
	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/docslink"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/hostfigures"
	"github.com/inoio/agents-sandbox/internal/hostlock"
	"github.com/inoio/agents-sandbox/internal/maintenance"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/image/guestcmd/homemanifest"
	"github.com/inoio/agents-sandbox/internal/sandbox/learn"
	"github.com/inoio/agents-sandbox/internal/sandbox/lifecycle"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/ports"
	"github.com/inoio/agents-sandbox/internal/sandbox/runtimemigration"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretbinding"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/sandbox/volume"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

func TestPrepareSandboxRefusesASetupReservedForAnotherCheckout(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{})
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
	reservation, err := learn.ReserveSetup(state.Key{Slug: "different-checkout", Agent: "opencode2"})
	require.NoError(t, err)
	t.Cleanup(reservation.Release)
	ui := termiotest.NewTestMock(t)
	trace := &lifecycle.Trace{}
	opts := sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", Setup: true, Trace: trace})
	session, err := PrepareSandbox(reservation.Context(context.Background()), opts, false, &ui)
	require.ErrorContains(t, err, "setup reservation does not match the prepared session")
	require.Nil(t, session)
	require.Equal(t, []lifecycle.StageID{lifecycle.ResolveIdentity}, trace.Stages())
}

// TestPrepareSandboxRefusesOutsideWorktreeBeforeVMWork pins that an outside
// worktree aborts in resolve-identity without creating state, a home volume, or
// a VM, and points at the bare-worktree layout recipe.
func TestPrepareSandboxRefusesOutsideWorktreeBeforeVMWork(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	checkout, worktree := outsideWorktreeDir(t)
	t.Chdir(worktree)

	trace := &lifecycle.Trace{}
	ui := termiotest.NewTestMock(t)
	session, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", Trace: trace}),
		false,
		&ui,
	)
	require.Error(t, err)
	require.Nil(t, session)
	require.Contains(t, err.Error(), "outside its checkout")
	require.Contains(t, err.Error(), worktree)
	require.Contains(t, err.Error(), checkout)
	require.Contains(t, err.Error(), docslink.PageURL("recipes/bare-worktrees"))
	require.Equal(t, []lifecycle.StageID{lifecycle.ResolveIdentity}, trace.Stages())
}

// TestPrepareSandboxReusesStoredOpenCodeVersion verifies that a normal run
// falls back to the opencode version recorded in updater.yaml instead of
// re-resolving "latest" from the network for the build. Passing the stored
// version keeps the image identity (and thus the microsandbox load decision)
// stable across runs.
func TestPrepareSandboxReusesStoredOpenCodeVersion(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	latestLookups := 0
	latest := func(context.Context, agent.Agent) (string, error) {
		latestLookups++
		return "1.5.0", nil
	}

	var builtVersion string
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, opts client.ImageBuildOptions) (client.ImageBuildResult, error) {
			if arg := opts.BuildArgs["OPENCODE2_VERSION"]; arg != nil {
				builtVersion = *arg
			}
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, _ string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{ID: "sha256:abc123", Config: opencodeImageConfig("PATH=/usr/bin")}, nil
		},
	})

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	mock, _ := newExistingProjectVMMock(t, key, msb.SandboxStatusRunning)
	msbtest.WithMsbMock(t, mock)
	seedPrepareHomeState(t, key, "1.5.0")

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{
			Agent: "opencode2",
			Seams: options.Seams{AgentLatestVersion: latest},
		}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	if sess == nil {
		t.Fatal("expected a non-nil session")
	}
	defer sess.Cleanup()

	if builtVersion != "1.5.0" {
		t.Errorf("built version = %q, want stored version 1.5.0", builtVersion)
	}
	if latestLookups != 1 {
		t.Errorf(
			"latest-version lookups = %d, want 1 (upgrade check only; the build reuses stored version 1.5.0)",
			latestLookups,
		)
	}
}

// TestPrepareSandboxUpgradeRebuildsImage pins that the unified dialog rebuilds
// the upgrade target now when the user chooses it, after one dialog at
// disposition, and records no offered mark.
func TestPrepareSandboxUpgradeRebuildsImage(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	withMockAgentLatestVersion(t, "1.9.6")

	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	selectCalls := 0
	var prompt string
	ui.SelectFn = func(gotPrompt string, _ []termio.Choice, _ string) (string, error) {
		selectCalls++
		prompt = gotPrompt
		return "1", nil
	}

	var builtVersion string
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, opts client.ImageBuildOptions) (client.ImageBuildResult, error) {
			if arg := opts.BuildArgs["OPENCODE2_VERSION"]; arg != nil {
				builtVersion = *arg
			}
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, _ string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			version := "1.0.0"
			if builtVersion != "" {
				version = builtVersion
			}
			return client.ImageInspectResult{
				ID: "sha256:abc123",
				Config: &dockerspec.DockerOCIImageConfig{
					Env: []string{"PATH=/usr/bin"},
					Labels: map[string]string{
						"org.agents-sandbox.agent":                  "opencode2",
						"org.agents-sandbox.identity.agent-version": version,
						guestHelperLabel:                            guestHelperCapability,
					},
				},
			}, nil
		},
	})

	slug := git.MustCheckoutSlug()
	key := state.Key{Slug: slug, Agent: "opencode2"}
	vmFS := newPrepareTestFS(nil)
	connectSb := &msbtest.MockSandbox{Name_: "vm", FSValue_: vmFS, ShellOut: map[string]msb.ShellResult{
		dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
	}}
	sh := &msbtest.MockSandboxHandle{
		Name_:     vm.ProjectVMName(key),
		Status_:   msb.SandboxStatusRunning,
		ConnectSb: connectSb,
	}
	mock := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error { return nil },
		ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{
				Env:    []string{"PATH=/usr/bin"},
				Labels: map[string]string{"org.agents-sandbox.agent": "opencode2"},
			}, nil
		},
		Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	mock.SetGotSandbox(sh)
	msbtest.WithMsbMock(t, mock)

	seedHomeState(
		key,
		state.HomeState{
			HomeVolume:   "home-vol",
			ImageDigest:  "sha256:abc123",
			AgentVersion: "1.0.0",
			AgentSource:  state.AgentSourceTool,
		},
	)

	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	if sess == nil {
		t.Fatal("expected a non-nil session")
	}
	defer sess.Cleanup()

	if selectCalls != 1 {
		t.Errorf("select calls = %d, want one unified dialog", selectCalls)
	}
	if !strings.Contains(prompt, "agent 1.0.0 → 1.9.6") {
		t.Errorf("prompt = %q, want the upgrade cause named", prompt)
	}
	if builtVersion != "1.9.6" {
		t.Errorf("built version = %q, want target 1.9.6", builtVersion)
	}
	hs, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.AgentVersion != "1.9.6" {
		t.Errorf("AgentVersion = %q, want 1.9.6", hs.AgentVersion)
	}
	if hs.Offered("1.9.6") {
		t.Errorf("OfferedVersions = %v, want no offered mark for an accepted rebuild", hs.OfferedVersions)
	}
}

// TestPrepareSandboxRecordsTheOfferedUpgradeOnAFreshProject pins that an
// explicit "don't offer again" choice is persisted after a fresh home volume is
// created and settled.
func TestPrepareSandboxRecordsTheOfferedUpgradeOnAFreshProject(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(newOriginClone(t))
	installPrepareSandboxDockerMock(t)
	installPrepareSandboxMSBMock(t)
	withExistingAgentVersionValue(t, "1.0.0")
	withMockAgentLatestVersion(t, "1.9.6")
	k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		if !strings.Contains(prompt, "agent 1.0.0 → 1.9.6") {
			t.Fatalf("unexpected prompt %q", prompt)
		}
		return "3", nil
	}

	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()

	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if !hs.Offered("1.9.6") {
		t.Errorf("offered versions = %v, want 1.9.6 recorded after explicit dont-offer", hs.OfferedVersions)
	}
}

// TestPrepareSandboxAbsentImageFreshHomeDontOfferPersistsOfferedMark pins the
// end-to-end absent-image version choice on a fresh project: declining the
// upgrade rebuilds the current version, creates and prefills the fresh home
// from it, and persists the explicit don't-offer mark afterward.
func TestPrepareSandboxAbsentImageFreshHomeDontOfferPersistsOfferedMark(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(newOriginClone(t))
	withMockAgentLatestVersion(t, "2.0.0")
	withExistingAgentVersionValue(t, "1.0.0")
	msbMock := installPrepareSandboxMSBMock(t)
	buildCalls, builtVersion, digest := installAbsentRunnerImageDockerMock(t)
	k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	selectCalls := 0
	var prompt string
	var choices []termio.Choice
	ui.SelectFn = func(gotPrompt string, gotChoices []termio.Choice, _ string) (string, error) {
		selectCalls++
		prompt = gotPrompt
		choices = gotChoices
		return "2", nil
	}

	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if selectCalls != 1 {
		t.Errorf("select calls = %d, want one absent-image version choice", selectCalls)
	}
	if !strings.Contains(prompt, "agent 1.0.0 → 2.0.0") {
		t.Errorf("prompt = %q, want the upgrade cause named", prompt)
	}
	if len(choices) != 2 || choices[0].Key != "1" || choices[1].Key != "2" ||
		!strings.Contains(choices[1].Label, "don't offer 2.0.0 again") {
		t.Errorf("choices = %+v, want contiguous rebuild-current and don't-offer choices", choices)
	}
	if *buildCalls != 1 || *builtVersion != "1.0.0" {
		t.Errorf("build calls = %d, version = %q; want one current 1.0.0 build",
			*buildCalls, *builtVersion)
	}
	if got := sess.ImageDigest; got != digest {
		t.Errorf("session ImageDigest = %q, want built current %q", got, digest)
	}
	prefillCalls := 0
	for _, call := range msbMock.CreatedSandboxCalls {
		if naming.ParseVMName(call.Name).Task {
			prefillCalls++
		}
	}
	if prefillCalls != 1 {
		t.Errorf("home prefill calls = %d, want one fresh-home prefill", prefillCalls)
	}
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if !hs.Offered("2.0.0") {
		t.Errorf("offered versions = %v, want 2.0.0 recorded after explicit dont-offer", hs.OfferedVersions)
	}
	if hs.AgentVersion != "1.0.0" {
		t.Errorf("AgentVersion = %q, want current 1.0.0", hs.AgentVersion)
	}
	if hs.HomeVolume == "" {
		t.Error("HomeVolume is empty, want the committed fresh home volume")
	}
}

func TestPrepareSandboxFailedUpgradeBuildOnFreshStateReoffersNextRun(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(newOriginClone(t))
	withMockAgentLatestVersion(t, "2.0.0")
	withExistingAgentVersionValue(t, "1.0.0")
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{}, errors.New("build boom")
		},
		ImageInspectFn: func(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			if ref == "docker.io/library/debian:trixie-slim" {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			return client.ImageInspectResult{
				ID: "sha256:" + strings.Repeat("1", 64),
				Config: &dockerspec.DockerOCIImageConfig{
					Env: []string{"PATH=/usr/bin"},
					Labels: map[string]string{
						"org.agents-sandbox.dockerfile-id":          "stale-dockerfile-id",
						"org.agents-sandbox.identity.agent-version": "1.0.0",
						guestHelperLabel:                            guestHelperCapability,
					},
				},
			}, nil
		},
	})
	installPrepareSandboxMSBMock(t)
	k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	var prompt string
	ui.SelectFn = func(gotPrompt string, _ []termio.Choice, _ string) (string, error) {
		prompt = gotPrompt
		return "1", nil
	}

	_, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		false,
		&ui,
	)
	if err == nil || !strings.Contains(err.Error(), "build boom") {
		t.Fatalf("PrepareSandbox error = %v, want the build failure", err)
	}
	if !strings.Contains(prompt, "agent 1.0.0 → 2.0.0") {
		t.Errorf("prompt = %q, want the upgrade cause named", prompt)
	}
	hs, readErr := state.ReadState(k)
	if readErr == nil && hs.Offered("2.0.0") {
		t.Errorf("offered versions = %v, want no offered mark after the failed build", hs.OfferedVersions)
	}
	if readErr != nil && !errors.Is(readErr, state.ErrStateNotFound) {
		t.Fatalf("ReadState: %v", readErr)
	}

	secondUI := termiotest.NewTestMock(t)
	secondUI.IsInteractiveResult = true
	secondUI.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Error("resolveBuildVersion must not prompt")
		return "", nil
	}
	again, err := resolveBuildVersion(
		context.Background(), docker.Get(), k, opencodeResolved(t), false,
		&secondUI, options.RunOptions{Agent: "opencode2"},
	)
	if err != nil {
		t.Fatalf("second resolveBuildVersion: %v", err)
	}
	if again.upgrade == nil || again.upgrade.target != "2.0.0" {
		t.Errorf("second resolveBuildVersion = %+v, want 2.0.0 offered again", again)
	}
}

func TestPrepareSandboxLoadsHomeYamlOnce(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()

	// A project home config whose host source does not exist triggers the
	// "does not exist on the host; skipping" warning. The source is a relative
	// path, resolved against the (empty) project config dir, so it cannot exist.
	testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml", "home:\n  missing-file.txt: missing-file.txt\n")

	// Pin the resolved opencode version so image resolution needs no network.
	withMockAgentLatestVersion(t, "1.0.0")

	// The image is considered up to date: the same version is "latest", so
	// resolveBuildVersion does not offer a rebuild.

	// Docker build + inspect are mocked so EnsureImage can "build" the runner
	// image and produce a deterministic digest.
	installRunnerImageDockerMock(t, "sha256:abc123", opencodeImageConfig("PATH=/usr/bin"))

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}

	// The msb image cache already holds the digest image (ImageGet succeeds),
	// so EnsureImage short-circuits before exporting/loading anything. The
	// image carries the pinned opencode version label.
	mock, _ := newExistingProjectVMMock(t, key, msb.SandboxStatusRunning)
	msbtest.WithMsbMock(t, mock)

	// Seed home state so ResolveHomeVolume reuses the existing volume and
	// digest matches (no image-change home-volume prompt).
	seedPrepareHomeState(t, key, "1.0.0")

	// The opencode daemon is healthy inside the VM, so detached.EnsureDaemon returns
	// immediately instead of starting and polling.
	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	if sess == nil {
		t.Fatal("expected a non-nil session")
	}
	defer sess.Cleanup()

	missingWarnings := 0
	for _, w := range ui.WarnCalls {
		if strings.Contains(w, "does not exist on the host; skipping") {
			missingWarnings++
		}
	}
	if missingWarnings != 1 {
		t.Errorf("expected exactly 1 'missing home source' warning, got %d (warnings: %v)",
			missingWarnings, ui.WarnCalls)
	}
}

func TestPrepareSandboxLoadsEnvSecretsOnce(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()

	// A project secret spec whose value lacks the "value@host" format makes the
	// loader warn. A run used to load the env and secret files three times (the
	// fingerprint seed, the reconfig decision, and VM creation), repeating that
	// warning; the loaded value is threaded instead, so it warns once (#342).
	testutil.WriteFile(t, cp.ProjectConfigDir(), configpaths.EnvSecretFileName, "TOKEN=missing-host\n")

	withMockAgentLatestVersion(t, "1.5.0")

	installRunnerImageDockerMock(t, "sha256:abc123", opencodeImageConfig())

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	// No sandbox handle is registered, so GetSandbox reports "not found" and
	// PrepareSandbox takes the create path, which is what used to read the env
	// and secret files a third time.
	mock := newCreatedProjectVMMock(key)
	msbtest.WithMsbMock(t, mock)
	seedPrepareHomeState(t, key, "1.5.0")

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	if sess == nil {
		t.Fatal("expected a non-nil session")
	}
	defer sess.Cleanup()

	if len(mock.CreatedSandboxes) != 1 {
		t.Fatalf("expected the project VM to be created, got %d creations", len(mock.CreatedSandboxes))
	}

	malformedWarnings := 0
	for _, w := range ui.WarnCalls {
		if strings.Contains(w, "not defined in format 'value@host'") {
			malformedWarnings++
		}
	}
	if malformedWarnings != 1 {
		t.Errorf("expected exactly 1 malformed secret warning, got %d (warnings: %v)",
			malformedWarnings, ui.WarnCalls)
	}
}

// TestPrepareSandboxBakesGroupEnvAndSecrets pins the full run flow for a
// project under a directory group: the group env and secret are baked into the
// created VM and its fingerprint, project values still win, and a sibling
// group's secret does not leak.
func TestPrepareSandboxBakesGroupEnvAndSecrets(t *testing.T) {
	groupConfigDir, projectConfigDir := withGroupConfigScopes(t)
	home := filepath.Dir(filepath.Dir(groupConfigDir))
	testutil.WritePath(t, filepath.Join(groupConfigDir, configpaths.EnvFileName), "GROUP_ENV=group\n")
	testutil.WritePath(
		t,
		filepath.Join(groupConfigDir, "env.secret.yaml"),
		"GROUP_SECRET:\n  value: group-secret\n  host: api.example.com\n",
	)
	testutil.WritePath(t, filepath.Join(projectConfigDir, configpaths.EnvFileName), "PROJECT_ENV=project\n")
	testutil.WritePath(
		t,
		filepath.Join(projectConfigDir, "env.secret.yaml"),
		"PROJECT_SECRET:\n  value: project-secret\n  host: api.example.com\n",
	)
	require.NoError(t, os.MkdirAll(filepath.Join(home, "sibling", configpaths.ProjectConfigDir), 0o750))
	testutil.WritePath(
		t,
		filepath.Join(home, "sibling", configpaths.ProjectConfigDir, "env.secret.yaml"),
		"SIBLING_SECRET:\n  value: sibling-secret\n  host: api.example.com\n",
	)

	withMockAgentLatestVersion(t, "1.5.0")
	installRunnerImageDockerMock(t, "sha256:abc123", opencodeImageConfig())

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	mock := newCreatedProjectVMMock(key)
	msbtest.WithMsbMock(t, mock)
	seedPrepareHomeState(t, key, "1.5.0")

	var loaded []msb.SecretEntry
	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{
			Agent: "opencode2",
			SecretsLoaded: func(secrets []msb.SecretEntry) {
				loaded = secrets
			},
		}),
		false,
		&ui,
	)
	require.NoError(t, err)
	defer sess.Cleanup()

	require.Len(t, mock.CreatedSandboxCalls, 1)
	spec := mock.CreatedSandboxCalls[0].Spec
	require.Equal(t, "group", spec.Env["GROUP_ENV"])
	require.Equal(t, "project", spec.Env["PROJECT_ENV"])
	byVar := make(map[string]msb.SecretEntry, len(spec.Secrets))
	for _, secret := range spec.Secrets {
		byVar[secret.EnvVar] = secret
	}
	require.Equal(t, "group-secret", byVar["GROUP_SECRET"].Value)
	require.Equal(t, "project-secret", byVar["PROJECT_SECRET"].Value)
	require.NotContains(t, byVar, "SIBLING_SECRET")
	require.Equal(t, spec.Secrets, loaded)
}

// TestPrepareSandboxBakesAndFingerprintsTheLoadedEnv pins the one-load
// agreement for a freshly created VM: the env and secrets read from the host
// files are exactly what the VM is configured with and what its persisted
// fingerprints record, so the next run compares against what is really baked
// in (#342).
func TestPrepareSandboxBakesAndFingerprintsTheLoadedEnv(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.UserConfigDir(), configpaths.EnvFileName, "FROM_HOST=yes\n")
	testutil.WriteFile(t, cp.UserConfigDir(), configpaths.EnvSecretFileName, "TOKEN=value-a@api.example.com\n")

	withMockAgentLatestVersion(t, "1.5.0")

	installRunnerImageDockerMock(t, "sha256:abc123", opencodeImageConfig())

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	// No sandbox handle is registered, so GetSandbox reports "not found" and
	// PrepareSandbox creates the VM this run.
	mock := newCreatedProjectVMMock(key)
	msbtest.WithMsbMock(t, mock)
	seedPrepareHomeState(t, key, "1.5.0")

	var loaded []msb.SecretEntry
	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{
			Agent: "opencode2",
			SecretsLoaded: func(secrets []msb.SecretEntry) {
				loaded = secrets
				if len(mock.CreatedSandboxCalls) != 0 {
					t.Error("the secrets were handed over after the VM was created")
				}
			},
		}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()

	if len(mock.CreatedSandboxCalls) != 1 {
		t.Fatalf("expected the project VM to be created, got %d creations", len(mock.CreatedSandboxCalls))
	}
	spec := mock.CreatedSandboxCalls[0].Spec
	if spec.Env["FROM_HOST"] != "yes" {
		t.Errorf("created VM env FROM_HOST = %q, want %q (env: %v)", spec.Env["FROM_HOST"], "yes", spec.Env)
	}
	if len(spec.Secrets) != 1 || spec.Secrets[0].EnvVar != "TOKEN" || spec.Secrets[0].Value != "value-a" {
		t.Errorf("created VM secrets = %#v, want the TOKEN secret from the host file", spec.Secrets)
	}
	if diff := cmp.Diff(spec.Secrets, loaded); diff != "" {
		t.Errorf("handed-over secrets = %#v, want the ones the VM is created with (-want +got):\n%s", loaded, diff)
	}

	st, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	wantEnv := state.BuildEnvState(map[string]string{"FROM_HOST": "yes"})
	if st.EnvState.Hash != wantEnv.Hash {
		t.Errorf("persisted EnvState.Hash = %q, want %q (the env baked into the VM)", st.EnvState.Hash, wantEnv.Hash)
	}
	wantSecrets := state.BuildSecretState(spec.Secrets)
	if st.SecretState.Hash != wantSecrets.Hash {
		t.Errorf("persisted SecretState.Hash = %q, want %q (the secrets baked into the VM)",
			st.SecretState.Hash, wantSecrets.Hash)
	}
}

// TestPrepareSandboxWaitsForTheInFlightSecretWriterAndReadsTheSettledState
// pins that a launch waits for a writer holding the slug lock and reads only
// the state the writer settles on: a rolled-back seed addition never reaches
// the VM or the persisted fingerprint, and a committed addition does.
func TestPrepareSandboxWaitsForTheInFlightSecretWriterAndReadsTheSettledState(t *testing.T) {
	for _, tc := range []struct {
		name   string
		before string
		after  string
		want   string
	}{
		{
			name:   "rolled back addition",
			before: "TOKEN:\n  value: rolled-back\n  host: api.example.com\n",
			after:  "TOKEN:\n  value: pre-seed\n  host: api.example.com\n",
			want:   "pre-seed",
		},
		{
			name:   "committed addition",
			before: "TOKEN:\n  value: pre-seed\n  host: api.example.com\n",
			after:  "TOKEN:\n  value: committed\n  host: api.example.com\n",
			want:   "committed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			slug := "widget-abc"
			testutil.WriteFile(
				t,
				configpaths.Get().UserSlugConfigDir(slug),
				configpaths.EnvSecretFileName+".yaml",
				tc.before,
			)

			withMockAgentLatestVersion(t, "1.5.0")
			installRunnerImageDockerMock(t, "sha256:abc123", opencodeImageConfig())

			key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
			mock := newCreatedProjectVMMock(key)
			msbtest.WithMsbMock(t, mock)
			seedPrepareHomeState(t, key, "1.5.0")

			released := false
			restore := acquireSecretReadLock
			t.Cleanup(func() { acquireSecretReadLock = restore })
			acquireSecretReadLock = func(_ context.Context, gotSlug, name string, onWait func()) (func(), error) {
				require.Equal(t, slug, gotSlug)
				require.Equal(t, secretbinding.LockName, name)
				onWait()
				testutil.WriteFile(
					t,
					configpaths.Get().UserSlugConfigDir(slug),
					configpaths.EnvSecretFileName+".yaml",
					tc.after,
				)
				return func() { released = true }, nil
			}

			ui := termiotest.NewTestMock(t)
			sess, err := PrepareSandbox(
				context.Background(),
				sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", ConfigSlug: slug}),
				false,
				&ui,
			)
			require.NoError(t, err)
			defer sess.Cleanup()

			require.Contains(t, ui.InfoCalls, secretbinding.LockWaitNotice(slug))
			require.True(t, released, "the secret read lock was released")
			require.Len(t, mock.CreatedSandboxCalls, 1)
			spec := mock.CreatedSandboxCalls[0].Spec
			require.Len(t, spec.Secrets, 1)
			require.Equal(t, "TOKEN", spec.Secrets[0].EnvVar)
			require.Equal(t, tc.want, spec.Secrets[0].Value)

			persisted, err := state.ReadState(key)
			require.NoError(t, err)
			require.Equal(t,
				state.BuildSecretState(spec.Secrets).Hash, persisted.SecretState.Hash,
				"the persisted fingerprint matches the settled secret",
			)
		})
	}
}

// TestPrepareSandboxFailsBeforeStateOrVMMutationWhenTheSecretReadLockFails
// pins that a lock acquisition failure aborts the launch before any state
// write, home change, or VM mutation, and performs no unlocked read.
func TestPrepareSandboxFailsBeforeStateOrVMMutationWhenTheSecretReadLockFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withMockAgentLatestVersion(t, "1.5.0")
	installRunnerImageDockerMock(t, "sha256:abc123", opencodeImageConfig())

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	mock := newCreatedProjectVMMock(key)
	msbtest.WithMsbMock(t, mock)

	lockErr := errors.New("secret read lock unavailable")
	restore := acquireSecretReadLock
	t.Cleanup(func() { acquireSecretReadLock = restore })
	acquireSecretReadLock = func(_ context.Context, _, _ string, _ func()) (func(), error) {
		return nil, lockErr
	}

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", ConfigSlug: "widget-abc"}),
		false,
		&ui,
	)
	require.ErrorIs(t, err, lockErr)
	require.Nil(t, sess)
	require.False(t, statePresent(t, key), "the launch persisted state despite the lock failure")
	require.Empty(t, mock.CreatedSandboxCalls, "the launch created a VM despite the lock failure")
}

// waitNoticeUI signals when the secret read lock wait notice reaches the UI.
type waitNoticeUI struct {
	*termiotest.Mock

	notice string
	waited chan struct{}
	once   sync.Once
}

func (u *waitNoticeUI) Info(msg string) {
	u.Mock.Info(msg)
	if msg == u.notice {
		u.once.Do(func() { close(u.waited) })
	}
}

// TestPrepareSandboxCancelsWhileWaitingForTheSecretReadLockWithoutMutatingState
// pins that a launch blocked on the secret read lock stops when its context is
// canceled, before any state write or VM mutation.
func TestPrepareSandboxCancelsWhileWaitingForTheSecretReadLockWithoutMutatingState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withMockAgentLatestVersion(t, "1.5.0")
	installRunnerImageDockerMock(t, "sha256:abc123", opencodeImageConfig())

	slug := "widget-abc"
	lockPath := filepath.Join(
		configpaths.Get().UserStateDir(), "locks", slug, secretbinding.LockName,
	)
	require.NoError(t, os.MkdirAll(filepath.Dir(lockPath), 0o700))
	holder, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Close() })
	require.NoError(t, hostlock.Exclusive(holder))

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	mock := newCreatedProjectVMMock(key)
	msbtest.WithMsbMock(t, mock)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mockUI := termiotest.NewTestMock(t)
	ui := &waitNoticeUI{
		Mock:   &mockUI,
		notice: secretbinding.LockWaitNotice(slug),
		waited: make(chan struct{}),
	}
	runOptions := sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", ConfigSlug: slug})
	type prepareResult struct {
		session *Session
		err     error
	}
	done := make(chan prepareResult, 1)
	go func() {
		session, err := PrepareSandbox(ctx, runOptions, false, ui)
		done <- prepareResult{session: session, err: err}
	}()

	select {
	case <-ui.waited:
	case <-time.After(5 * time.Second):
		t.Fatal("PrepareSandbox did not report the secret read lock wait")
	}
	cancel()

	var result prepareResult
	select {
	case result = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("PrepareSandbox did not return after its context was canceled")
	}
	require.ErrorIs(t, result.err, context.Canceled)
	require.Nil(t, result.session)
	require.Equal(t, []string{secretbinding.LockWaitNotice(slug)}, mockUI.InfoCalls)
	require.False(t, statePresent(t, key), "the launch persisted state despite the lock cancellation")
	require.Empty(t, mock.CreatedSandboxCalls, "the launch created a VM despite the lock cancellation")
}

// TestPrepareSandboxAcquiresTheSecretReadLockAfterASeedReleasesIt pins that the
// seed and the launch take the same per-slug lock sequentially: a seed that
// held and released the lock does not leave the launch with a non-reentrant
// lock error.
func TestPrepareSandboxAcquiresTheSecretReadLockAfterASeedReleasesIt(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	slug := "widget-abc"
	withMockAgentLatestVersion(t, "1.5.0")
	installRunnerImageDockerMock(t, "sha256:abc123", opencodeImageConfig())

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	mock := newCreatedProjectVMMock(key)
	msbtest.WithMsbMock(t, mock)
	seedPrepareHomeState(t, key, "1.5.0")

	seedRelease, err := state.AcquireSlugLock(slug, secretbinding.LockName, nil)
	require.NoError(t, err)
	seedRelease()

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", ConfigSlug: slug}),
		false,
		&ui,
	)
	require.NoError(t, err)
	defer sess.Cleanup()
	require.Len(t, mock.CreatedSandboxCalls, 1)
}

// TestLoadEnvFingerprintsAppliesHostDefaultsUnderEnvFileValues pins that a
// host-derived default fills only the keys the configured env leaves absent,
// and that the fingerprint records the merged env.
func TestLoadEnvFingerprintsAppliesHostDefaultsUnderEnvFileValues(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteFile(t, configpaths.Get().UserConfigDir(), configpaths.EnvFileName, "TZ=From/File\n")

	orig := hostEnvDefaults
	hostEnvDefaults = func([]configpaths.ConfigScope) map[string]string {
		return map[string]string{"TZ": "Host/Zone", "LANG": "C.UTF-8"}
	}
	t.Cleanup(func() { hostEnvDefaults = orig })

	ui := termiotest.NewTestMock(t)
	env, fingerprints, err := loadEnvFingerprints(
		context.Background(),
		options.RunOptions{ConfigSlug: testConfigSlug},
		nil,
		&ui,
	)
	require.NoError(t, err)

	if env.Vars["TZ"] != "From/File" {
		t.Errorf("TZ = %q, want the configured From/File", env.Vars["TZ"])
	}
	if env.Vars["LANG"] != "C.UTF-8" {
		t.Errorf("LANG = %q, want the default C.UTF-8", env.Vars["LANG"])
	}
	if want := state.BuildEnvState(env.Vars); fingerprints.Env.Hash != want.Hash {
		t.Errorf("fingerprint hash = %q, want the merged env %q", fingerprints.Env.Hash, want.Hash)
	}
}

// TestEnsureHomeStageRefusesAnUnparseableSecretFile pins that the home stage,
// which loads the secrets a new VM receives, fails on a secret file that
// cannot be parsed instead of preparing a home without its secrets.
func TestEnsureHomeStageRefusesAnUnparseableSecretFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	secretFile := configpaths.ConfigScopes(configpaths.Get(), "")[0].EnvSecretYAMLFile()
	testutil.WritePath(t, secretFile, "API_KEY: [\n")

	ui := termiotest.NewTestMock(t)
	_, err := ensureHomeStage(
		context.Background(), nil, nil, state.Key{Slug: "slug", Agent: "opencode2"}, nil,
		image.ImageInfo{}, true, options.RunOptions{ConfigSlug: testConfigSlug}, &ui,
	)

	if err == nil || !strings.Contains(err.Error(), secretFile) {
		t.Fatalf("ensureHomeStage error = %v, want one naming %s", err, secretFile)
	}
}

// TestLoadEnvFingerprintsPassesConfigScopesToHostDefaults pins that the host
// defaults are resolved from the same config scopes the env load reads, so a
// scope that provisions a git config can suppress the identity default.
func TestLoadEnvFingerprintsPassesConfigScopesToHostDefaults(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	var got []configpaths.ConfigScope
	opts := options.RunOptions{
		ConfigSlug: "widget-bbb",
		Seams: options.Seams{
			HostEnvDefaults: func(scopes []configpaths.ConfigScope) map[string]string {
				got = scopes
				return nil
			},
		},
	}

	ui := termiotest.NewTestMock(t)
	_, _, err := loadEnvFingerprints(context.Background(), opts, opts.Mounts, &ui)
	require.NoError(t, err)

	want := configpaths.ConfigScopes(configpaths.Get(), opts.ConfigSlug)
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("host defaults received scopes %#v, want %#v (-want +got):\n%s", got, want, diff)
	}
}

// TestPrepareSandboxBakesHostEnvDefaults pins that a host-derived default
// reaches the created VM and the persisted fingerprint, while a configured env
// value for the same key wins.
func TestPrepareSandboxBakesHostEnvDefaults(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.UserConfigDir(), configpaths.EnvFileName, "TZ=From/File\n")

	origHostEnvDefaults := hostEnvDefaults
	hostEnvDefaults = func([]configpaths.ConfigScope) map[string]string {
		return map[string]string{"TZ": "Host/Zone", "LANG": "C.UTF-8"}
	}
	t.Cleanup(func() { hostEnvDefaults = origHostEnvDefaults })

	withMockAgentLatestVersion(t, "1.5.0")

	installRunnerImageDockerMock(t, "sha256:abc123", opencodeImageConfig())

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	mock := newCreatedProjectVMMock(key)
	msbtest.WithMsbMock(t, mock)
	seedPrepareHomeState(t, key, "1.5.0")

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()

	if len(mock.CreatedSandboxCalls) != 1 {
		t.Fatalf("expected the project VM to be created, got %d creations", len(mock.CreatedSandboxCalls))
	}
	spec := mock.CreatedSandboxCalls[0].Spec
	if spec.Env["TZ"] != "From/File" {
		t.Errorf("created VM TZ = %q, want the configured From/File", spec.Env["TZ"])
	}
	if spec.Env["LANG"] != "C.UTF-8" {
		t.Errorf("created VM LANG = %q, want the default C.UTF-8", spec.Env["LANG"])
	}

	st, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	wantEnv := state.BuildEnvState(map[string]string{"TZ": "From/File", "LANG": "C.UTF-8"})
	if st.EnvState.Hash != wantEnv.Hash {
		t.Errorf("persisted EnvState.Hash = %q, want %q", st.EnvState.Hash, wantEnv.Hash)
	}
}

// TestPrepareSandboxRunsStartupHook verifies that a home entry marked
// hook: startup is executed through a non-interactive streaming exec as the
// configured user (root) during startup, before the opencode daemon is ensured.
func TestPrepareSandboxRunsStartupHook(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()

	// A project home config that both provisions a script and marks it a
	// root-run startup hook.
	testutil.WritePath(t, filepath.Join(cp.ProjectConfigDir(), "connect.sh"), "#!/bin/sh\nnohup echo vpn &\n")
	testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml",
		"home:\n"+
			"  .vpn/connect.sh:\n"+
			"    source: connect.sh\n"+
			"    hook: startup\n"+
			"    root: true\n")

	withMockAgentLatestVersion(t, "1.0.0")

	installRunnerImageDockerMock(t, "sha256:abc123", opencodeImageConfig("PATH=/usr/bin"))

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	mock, connectSb := newExistingProjectVMMock(t, key, msb.SandboxStatusStopped)
	msbtest.WithMsbMock(t, mock)
	seedPrepareHomeState(t, key, "1.0.0")

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	if sess == nil {
		t.Fatal("expected a non-nil session")
	}
	defer sess.Cleanup()

	if connectSb.ExecStreamUser != "root" {
		t.Errorf("startup hook ExecStream user = %q, want %q", connectSb.ExecStreamUser, "root")
	}
}

// TestPrepareSandboxInvokesRuntimeHomeMigrationOffer verifies the session-start
// wiring: the opt-in legacy home-volume offer runs once, with the msb client,
// as part of PrepareSandbox.
func TestPrepareSandboxInvokesRuntimeHomeMigrationOffer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	withMockAgentLatestVersion(t, "1.5.0")

	installRunnerImageDockerMock(t, "sha256:abc123", opencodeImageConfig("PATH=/usr/bin"))

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	mock, _ := newExistingProjectVMMock(t, key, msb.SandboxStatusRunning)
	resolutions := msbtest.WithCountingMsbMock(t, mock)
	seedPrepareHomeState(t, key, "1.5.0")

	var offeredWith msb.Client
	origOffer := offerRuntimeHomeMigration
	offerRuntimeHomeMigration = func(_ context.Context, c msb.Client, _ runtimemigration.UI) error {
		offeredWith = c
		return nil
	}
	t.Cleanup(func() { offerRuntimeHomeMigration = origOffer })

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()

	if offeredWith != mock {
		t.Errorf("offer client = %v, want the msb client from msb.Get()", offeredWith)
	}
	if *resolutions != 1 {
		t.Errorf("msb.Get resolved %d times, want once per PrepareSandbox", *resolutions)
	}
}

// TestPrepareSandboxBlocksOnPendingRuntimeHomeMigration pins option D: when the
// offer reports the migration is still pending (a non-interactive session, a
// quit, or a failed copy), PrepareSandbox aborts before resolving the home
// volume, so no fresh home is created and the project's recorded reference is
// left intact for a later copy.
func TestPrepareSandboxBlocksOnPendingRuntimeHomeMigration(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	withMockAgentLatestVersion(t, "1.5.0")

	installRunnerImageDockerMock(t, "sha256:abc123", opencodeImageConfig("PATH=/usr/bin"))

	var createdVolumes int
	mock := &msbtest.MockMsbClient{
		CreateVolumeFn: func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
			createdVolumes++
			return &msbtest.MockVolumeHandle{Name_: name}, nil
		},
	}
	msbtest.WithMsbMock(t, mock)

	seedHomeState(
		state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"},
		state.HomeState{AgentVersion: "1.5.0", AgentSource: state.AgentSourceTool},
	)

	origOffer := offerRuntimeHomeMigration
	offerRuntimeHomeMigration = func(_ context.Context, _ msb.Client, _ runtimemigration.UI) error {
		return runtimemigration.ErrMigrationPending
	}
	t.Cleanup(func() { offerRuntimeHomeMigration = origOffer })

	ui := termiotest.NewTestMock(t)
	if _, err := PrepareSandbox(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		false,
		&ui,
	); err != runtimemigration.ErrMigrationPending { //nolint:errorlint // identity is the assertion: a wrapped error must fail here
		// Identity, not errors.Is: the branch returns the sentinel unchanged so
		// the user sees its guidance, while the fall-through would wrap it. A
		// wrapping assertion would accept both, hiding the deliberate block.
		t.Fatalf("PrepareSandbox() error = %v, want the bare ErrMigrationPending (unwrapped)", err)
	}
	if createdVolumes != 0 {
		t.Errorf("CreateVolume called %d times, want 0 (no fresh home created)", createdVolumes)
	}
}

// TestPrepareSandboxRuntimeHomeMigrationStateErrorIsNonFatal verifies the spec's
// anti-goal: a corrupt or unreadable launcher-global state file must not block
// the session. The offer is best-effort, so PrepareSandbox warns and continues
// rather than failing, and it never prompts.
func TestPrepareSandboxRuntimeHomeMigrationStateErrorIsNonFatal(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	withMockAgentLatestVersion(t, "1.5.0")

	installRunnerImageDockerMock(t, "sha256:abc123", opencodeImageConfig("PATH=/usr/bin"))

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	mock, _ := newExistingProjectVMMock(t, key, msb.SandboxStatusRunning)
	msbtest.WithMsbMock(t, mock)
	seedPrepareHomeState(t, key, "1.5.0")

	rootStatePath := filepath.Join(configpaths.Get().UserStateDir(), "state.yaml")
	if err := os.WriteFile(rootStatePath, []byte("runtime_home_migration: [unterminated"), 0o600); err != nil {
		t.Fatalf("write corrupt root state: %v", err)
	}

	origOffer := offerRuntimeHomeMigration
	offerRuntimeHomeMigration = runtimemigration.Offer
	t.Cleanup(func() { offerRuntimeHomeMigration = origOffer })

	selectCalls := 0
	ui := termiotest.NewTestMock(t)
	ui.SelectFn = func(_ string, _ []termio.Choice, _ string) (string, error) {
		selectCalls++
		return "", nil
	}

	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox() error = %v, want success despite a corrupt root state", err)
	}
	defer sess.Cleanup()

	if selectCalls != 0 {
		t.Errorf("Select called %d times, want 0", selectCalls)
	}
	if len(ui.WarnCalls) == 0 {
		t.Error("expected a warning about the unreadable root state, got none")
	}
}

// TestPrepareSandboxPersistsMountFingerprintOnVMCreation verifies that a
// freshly created project VM records the configured bind mounts in the state
// file. Without this fingerprint the next run would compare against an empty
// state, report a mount change and recreate the VM on every startup.
//
// The workspace is pinned to a plain temp checkout: resolve-identity reads the
// process CWD, and an outside worktree is refused, so the recorded mount set
// would depend on where the suite runs.
func TestPrepareSandboxPersistsMountFingerprintOnVMCreation(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(testutil.InitRepo(t))

	withMockAgentLatestVersion(t, "1.5.0")

	installRunnerImageDockerMock(t, "sha256:abc123", opencodeImageConfig())

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	// No sandbox handle is registered, so GetSandbox reports "not found" and
	// PrepareSandbox takes the create path (boot == vm.VMBootCreated).
	mock := newCreatedProjectVMMock(key)
	msbtest.WithMsbMock(t, mock)
	seedPrepareHomeState(t, key, "1.5.0")

	mnts := mounts.Mounts{
		"/home/dev/.m2": {Source: filepath.Join(t.TempDir(), "m2")},
	}
	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", Mounts: mnts}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()

	if len(mock.CreatedSandboxes) != 1 {
		t.Fatalf("expected the project VM to be created, got %d creations", len(mock.CreatedSandboxes))
	}

	st, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if st.MountState.Hash != mounts.Fingerprint(mnts) {
		t.Errorf("MountState.Hash = %q, want %q", st.MountState.Hash, mounts.Fingerprint(mnts))
	}
	if diff := cmp.Diff(mounts.Describe(mnts), []string(st.MountState.Entries)); diff != "" {
		t.Errorf(
			"MountState.Entries = %v, want %v (-want +got):\n%s",
			st.MountState.Entries,
			mounts.Describe(mnts),
			diff,
		)
	}
}

func TestPrepareSandboxLeavesAgentConfigInConfiguredBindMountUntouched(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(testutil.InitRepo(t))

	withMockAgentLatestVersion(t, "1.5.0")
	installRunnerImageDockerMock(t, "sha256:abc123", opencodeImageConfig())

	snippetDir := filepath.Join(configpaths.Get().UserConfigDir(), "opencode2")
	if err := os.MkdirAll(snippetDir, 0o750); err != nil {
		t.Fatalf("MkdirAll snippet dir: %v", err)
	}
	testutil.WritePath(t, filepath.Join(snippetDir, "opencode-test.jsonc"), `{"theme":"dark"}`)

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	mock := newCreatedProjectVMMock(key)
	created, ok := mock.CreatedSandbox.(*msbtest.MockSandbox)
	if !ok {
		t.Fatalf("created sandbox is %T, want *msbtest.MockSandbox", mock.CreatedSandbox)
	}
	mainConfig := "/home/dev/.config/opencode/opencode.jsonc"
	mainConfigBase := "/home/dev/.local/state/agents-sandbox/config-base/.config/opencode/opencode.jsonc"
	siblingConfig := "/home/dev/.config/opencode/opencode.json"
	mainContent := `{"model":"host","theme":"light"}`
	baseContent := `{"model":"previous"}`
	siblingContent := `{"legacy":"host"}`
	fs := newPrepareTestFS(map[string][]byte{
		mainConfig:     []byte(mainContent),
		mainConfigBase: []byte(baseContent),
		siblingConfig:  []byte(siblingContent),
	})
	created.FSValue_ = fs
	msbtest.WithMsbMock(t, mock)
	seedPrepareHomeState(t, key, "1.5.0")

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{
			Agent:  "opencode2",
			Mounts: mounts.Mounts{"/home/dev/.config/opencode": {Source: t.TempDir()}},
		}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()

	if got := string(fs.Contents[mainConfig]); got != mainContent {
		t.Errorf("main config = %q, want mounted host config %q unchanged", got, mainContent)
	}
	if _, written := fs.Writes[mainConfig]; written {
		t.Error("the mounted main config was rewritten")
	}
	if got := string(fs.Contents[mainConfigBase]); got != baseContent {
		t.Errorf("base = %q, want %q unchanged", got, baseContent)
	}
	if _, written := fs.Writes[mainConfigBase]; written {
		t.Error("the base was rewritten")
	}
	if got := string(fs.Contents[siblingConfig]); got != siblingContent {
		t.Errorf("sibling = %q, want mounted host config %q unchanged", got, siblingContent)
	}
	if slices.Contains(fs.Removed, siblingConfig) {
		t.Error("the mounted sibling config was removed")
	}
}

// TestPrepareSandboxRefusesProvisioningWriteUnderBindMount pins that a home
// entry at or beneath a configured bind mount aborts at resolve-identity,
// before any state is written or VM is stopped, recreated, or created.
func TestPrepareSandboxRefusesProvisioningWriteUnderBindMount(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(testutil.InitRepo(t))
	stubPrepareSandboxImage(t)

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	seedPrepareHomeState(t, key, "1.5.0")
	beforeState, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("ReadState before: %v", err)
	}

	mountSource := t.TempDir()
	homeSource := filepath.Join(mountSource, "settings.xml")
	testutil.WritePath(t, homeSource, "<settings/>")
	configFile := filepath.Join(configpaths.Get().UserConfigDir(), "config.yaml")
	testutil.WritePath(t, configFile, ""+
		"mounts:\n"+
		"  /home/dev/.m2: "+mountSource+"\n"+
		"home:\n"+
		"  .m2/settings.xml: "+homeSource+"\n")
	resolver, err := viperconfig.NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	resolvedMounts, err := mounts.ResolveBindMounts(resolver.Config().Mounts)
	if err != nil {
		t.Fatalf("ResolveBindMounts: %v", err)
	}

	connectSandbox := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: newPrepareTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	handle := &msbtest.MockSandboxHandle{
		Name_:     vm.ProjectVMName(key),
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: connectSandbox,
	}
	mock := preparedImageMsbMock()
	mock.SetGotSandbox(handle)
	msbtest.WithMsbMock(t, mock)

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", Mounts: resolvedMounts}),
		false,
		&ui,
	)
	if sess != nil {
		t.Fatalf("PrepareSandbox returned a session, want nil on invalid configuration")
	}
	if err == nil {
		t.Fatal("PrepareSandbox succeeded, want a mount-write conflict error")
	}
	for _, want := range []string{
		configFile,
		"/home/dev/.m2",
		mountSource,
		`.m2/settings.xml`,
		"Mount a subdirectory instead",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("PrepareSandbox error = %v, want it to name %q", err, want)
		}
	}
	if len(mock.CreatedSandboxCalls) != 0 {
		t.Errorf("created %d sandbox(es), want 0", len(mock.CreatedSandboxCalls))
	}
	if handle.DidStop || handle.DidRmv || handle.Destroyed || len(handle.ModifiedOptions) != 0 {
		t.Errorf(
			"the existing VM was touched: stop=%v remove=%v destroy=%v modify=%d",
			handle.DidStop, handle.DidRmv, handle.Destroyed, len(handle.ModifiedOptions),
		)
	}
	afterState, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("ReadState after: %v", err)
	}
	if diff := cmp.Diff(beforeState, afterState); diff != "" {
		t.Errorf("state changed on a refused configuration (-before +after):\n%s", diff)
	}
}

// TestPrepareSandboxPersistsFingerprintsUnderProjectLockOnCreation pins that
// fresh-VM fingerprints are written and a stale pending live-modify record is
// cleared while the exclusive project lock is still held, before ensure-vm
// returns, so no concurrent launch can install a newer pending record in
// between.
func TestPrepareSandboxPersistsFingerprintsUnderProjectLockOnCreation(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(testutil.InitRepo(t))
	installPrepareSandboxDockerMock(t)
	installPrepareSandboxMSBMock(t)
	testutil.WriteFile(t, configpaths.Get().UserConfigDir(), configpaths.EnvFileName, "FOO=bar\n")

	slug := git.MustCheckoutSlug()
	k := state.Key{Slug: slug, Agent: "opencode2"}
	opts := sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"})
	fingerprints := liveFlowFingerprints(t, opts)
	seeded := state.HomeState{
		HomeVolume:   "home-vol",
		ImageDigest:  "sha256:abc123",
		AgentVersion: "1.0.0",
		AgentSource:  state.AgentSourceTool,
		EnvState:     state.EnvState{Hash: "old-env", Entries: []string{"OLD"}},
		PendingLiveModify: &state.PendingLiveModifyState{
			Kind: state.PendingLiveModifyMount, Token: "stale-token",
		},
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	lockHeld := false
	opts.Seams.ProjectVMLock = func(options.ProjectVMKey) (func(), error) {
		lockHeld = true
		return func() { lockHeld = false }, nil
	}
	statePath := filepath.Join(state.KeyDir(k), "state.yaml")
	fingerprintWrites := 0
	fingerprintWriteUnderLock := false
	restoreWrites := state.OverrideStateWriteForTest(func(path string, data []byte) error {
		if filepath.Clean(path) == filepath.Clean(statePath) &&
			strings.Contains(string(data), fingerprints.Env.Hash) {
			fingerprintWrites++
			if lockHeld {
				fingerprintWriteUnderLock = true
			}
		}
		return atomicwrite.WriteFile(path, data)
	})
	defer restoreWrites()

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(context.Background(), opts, false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()

	if fingerprintWrites == 0 {
		t.Fatal("persistConfigHashes did not write the fresh fingerprints")
	}
	if !fingerprintWriteUnderLock {
		t.Error("fresh-VM fingerprints were persisted outside the exclusive project lock")
	}
	if lockHeld {
		t.Error("the project lock is still held after PrepareSandbox returned")
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := seeded
	want.EnvState = fingerprints.Env
	want.SecretState = fingerprints.Secret
	want.NetworkState = fingerprints.Network
	want.MountState = fingerprints.Mount
	want.PendingLiveModify = nil
	if diff := cmp.Diff(want, *got); diff != "" {
		t.Errorf(
			"state = %+v, want fresh fingerprints and cleared pending record %+v (-want +got):\n%s",
			*got,
			want,
			diff,
		)
	}
}

// TestPrepareSandboxRecordsBakedAgentVersion verifies that a run records the
// release baked into the runner image as this project's upgrade baseline. The
// image label is the authority: the pinned build version deliberately differs,
// so a baseline taken from the build resolution would record the wrong value.
// This is the writer of record for profiles without an in-VM version probe
// (opencode2), whose boot-time provenance cannot fill the baseline.
func TestPrepareSandboxRecordsBakedAgentVersion(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	installRunnerImageDockerMock(t, "sha256:abc123", &dockerspec.DockerOCIImageConfig{
		Labels: map[string]string{"org.agents-sandbox.identity.agent-version": "2.0.0"},
	})

	k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	mock := newCreatedProjectVMMock(k)
	msbtest.WithMsbMock(t, mock)

	// No agent_version recorded: recording must fill it from the baked image.
	if err := seedHomeState(k, state.HomeState{HomeVolume: "home-vol", ImageDigest: "sha256:abc123"}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", AgentVersion: "9.9.9"}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()

	st, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if st.AgentVersion != "2.0.0" {
		t.Errorf("AgentVersion = %q, want the baked 2.0.0 recorded", st.AgentVersion)
	}
}

// TestPrepareSandboxRecreatesVMOnLiveMountChange is the end-to-end counterpart of
// the resolveReconfigDecision live-mount tests: a project VM whose persisted mounts no
// longer match the requested tmp size is destroyed and recreated, proving the
// mount read-back reaches the VM lifecycle and not only the decision.
func TestPrepareSandboxRecreatesVMOnLiveMountChange(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	withMockAgentLatestVersion(t, "1.5.0")

	installRunnerImageDockerMock(t, "sha256:abc123", opencodeImageConfig())

	slug := git.MustCheckoutSlug()
	k := state.Key{Slug: slug, Agent: "opencode2"}

	// The existing VM's persisted mounts carry the previous tmp size. Its image
	// and the seeded env/secret/network/mount fingerprints match the run, so the
	// mount read-back is the only thing that can drive the recreate.
	shellOut := map[string]msb.ShellResult{dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil)}
	existing := &msbtest.MockSandboxHandle{
		Name_:     vm.ProjectVMName(k),
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: newPrepareTestFS(nil), ShellOut: shellOut},
		Mounts: map[string]msb.MountConfig{
			mounts.TmpMountPath: msb.Mount.Tmpfs(msb.TmpfsOptions{SizeMiB: 1024}),
			mounts.WorkspaceMountPath: msb.Mount.Bind(
				"/host/repo",
				msb.MountOptions{QuotaMiB: options.DefaultWorkspaceQuotaMiB},
			),
			mounts.VMHomeDir: msb.Mount.Named("home-vol", msb.MountOptions{}),
		},
	}
	mock := newCreatedProjectVMMock(k)
	// After the VM is destroyed, GetSandbox must report it gone so the create path
	// runs; a static handle would leave the mock attaching to the old VM.
	mock.GetSandboxFn = func(_ context.Context, _ string) (msb.SandboxHandle, error) {
		if existing.DidDestroy() {
			return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: vm.ProjectVMName(k)}
		}
		return existing, nil
	}
	msbtest.WithMsbMock(t, mock)

	opts := options.RunOptions{Agent: "opencode2", TmpSize: "2G", ConfigSlug: testConfigSlug}
	seedUI := termiotest.NewTestMock(t)
	_, fingerprints, err := loadEnvFingerprints(context.Background(), opts, opts.Mounts, &seedUI)
	require.NoError(t, err)
	if err := seedHomeState(k, state.HomeState{
		HomeVolume:   "home-vol",
		ImageDigest:  "sha256:abc123",
		AgentVersion: "1.5.0",
		AgentSource:  state.AgentSourceTool,
		EnvState:     fingerprints.Env,
		SecretState:  fingerprints.Secret,
		NetworkState: fingerprints.Network,
		MountState:   fingerprints.Mount,
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()

	if !existing.DidDestroy() {
		t.Error("expected the existing VM to be destroyed for the live tmp-size change")
	}
	if len(mock.CreatedSandboxes) != 1 {
		t.Fatalf("expected the VM to be recreated once, got %d creations", len(mock.CreatedSandboxes))
	}
	if !contains(joinStrings(ui.WarnCalls), "/tmp tmpfs size") {
		t.Errorf("expected a tmp-size rebuild warning, got %v", ui.WarnCalls)
	}
	if !contains(joinStrings(ui.VerboseCalls), "recreate: true") {
		t.Errorf("expected the recreate decision to be logged, got %v", ui.VerboseCalls)
	}
}

// TestPrepareSandboxKeepsTheConnectedVMsImageDigestUntilRecreate pins that the
// session reports the digest of the image the connected VM actually runs. When
// an image change is deferred because another client is attached, the VM stays
// on the old image, so the session must keep the old digest; once the run
// recreates the VM on the new image, the session reports the new digest. A
// session that reported the planned digest while keeping the old VM would key
// the login-shell cache to an image the VM does not run.
func TestPrepareSandboxKeepsTheConnectedVMsImageDigestUntilRecreate(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	stubPrepareSandboxImageDigest(t, "sha256:new")

	slug := git.MustCheckoutSlug()
	k := state.Key{Slug: slug, Agent: "opencode2"}
	shellOut := map[string]msb.ShellResult{dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil)}
	existing := existingProjectVMHandle(k)
	existing.Cfg = &msb.SandboxConfig{Image: "proj:opencode2.old"}
	existing.Mounts = map[string]msb.MountConfig{
		mounts.VMHomeDir: msb.Mount.Named("old-live-home", msb.MountOptions{}),
	}
	existing.ConnectSb = &msbtest.MockSandbox{Name_: "vm", FSValue_: newPrepareTestFS(nil), ShellOut: shellOut}
	mock := newCreatedProjectVMMock(k)
	mock.GetSandboxFn = func(_ context.Context, _ string) (msb.SandboxHandle, error) {
		if existing.DidDestroy() {
			return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: vm.ProjectVMName(k)}
		}
		return existing, nil
	}
	msbtest.WithMsbMock(t, mock)

	review := &state.LearnSession{HomeVolume: "old-live-home", ArtefactPath: "capture.json"}
	if err := seedHomeState(k, state.HomeState{
		HomeVolume:   "home-vol",
		ImageDigest:  "sha256:old",
		AgentVersion: "1.5.0",
		AgentSource:  state.AgentSourceTool,
		Learn:        review,
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	release, err := state.AcquireClientLease(k)
	if err != nil {
		t.Fatalf("AcquireClientLease: %v", err)
	}

	keepUI := termiotest.NewTestMock(t)
	keepUI.IsInteractiveResult = true
	keepUI.SelectFn = func(string, []termio.Choice, string) (string, error) { return "k", nil }
	opts := sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", HomeVolumeOnImageChange: "keep"})
	kept, err := PrepareSandbox(context.Background(), opts, false, &keepUI)
	if err != nil {
		t.Fatalf("PrepareSandbox keeping the VM: %v", err)
	}
	if got := kept.ImageDigest; got != "sha256:old" {
		t.Errorf("ImageDigest() while keeping the old VM = %q, want the connected VM's sha256:old", got)
	}
	kept.Cleanup()
	if existing.DidDestroy() {
		t.Fatal("the existing VM was destroyed despite the deferred image change")
	}
	persisted, err := state.ReadState(k)
	require.NoError(t, err)
	require.Equal(t, review, persisted.Learn)

	release()
	recreateUI := termiotest.NewTestMock(t)
	recreated, err := PrepareSandbox(context.Background(), opts, false, &recreateUI)
	if err != nil {
		t.Fatalf("PrepareSandbox recreating the VM: %v", err)
	}
	defer recreated.Cleanup()
	if got := recreated.ImageDigest; got != "sha256:new" {
		t.Errorf("ImageDigest() after recreating the VM = %q, want the planned sha256:new", got)
	}
	if !existing.DidDestroy() {
		t.Error("the existing VM was not destroyed for the confirmed image change")
	}
	persisted, err = state.ReadState(k)
	require.NoError(t, err)
	require.Nil(t, persisted.Learn)
}

// TestPrepareSandboxRecreateDeferredByLeaseAtLockKeepsStateAndRecreatesNextLaunch
// reproduces #1578 end to end: a client takes its lease after planning saw zero
// clients but before the exclusive project lock, so the recreate defers and
// keeps the VM. The deferred ActionKeep leaves ImageDigest untouched, so the
// next launch still detects the image change, recreates the VM, and records the
// new digest without any pending-recreate marker.
func TestPrepareSandboxRecreateDeferredByLeaseAtLockKeepsStateAndRecreatesNextLaunch(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	stubPrepareSandboxImageDigest(t, "sha256:new")

	slug := git.MustCheckoutSlug()
	k := state.Key{Slug: slug, Agent: "opencode2"}
	shellOut := map[string]msb.ShellResult{dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil)}
	existing := existingProjectVMHandle(k)
	existing.Cfg = &msb.SandboxConfig{Image: "proj:opencode2.old"}
	existing.Mounts = map[string]msb.MountConfig{
		mounts.VMHomeDir: msb.Mount.Named("home-vol", msb.MountOptions{}),
	}
	existing.ConnectSb = &msbtest.MockSandbox{Name_: "vm", FSValue_: newPrepareTestFS(nil), ShellOut: shellOut}
	mock := newCreatedProjectVMMock(k)
	mock.GetSandboxFn = func(_ context.Context, _ string) (msb.SandboxHandle, error) {
		if existing.DidDestroy() {
			return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: vm.ProjectVMName(k)}
		}
		return existing, nil
	}
	msbtest.WithMsbMock(t, mock)

	if err := seedHomeState(k, state.HomeState{
		HomeVolume:   "home-vol",
		ImageDigest:  "sha256:old",
		AgentVersion: "1.5.0",
		AgentSource:  state.AgentSourceTool,
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	runOpts := sandboxRunOptions(t, options.RunOptions{
		Agent:                   "opencode2",
		HomeVolumeOnImageChange: "keep",
	})
	var releases []func()
	runOpts.Seams.ProjectVMLock = func(options.ProjectVMKey) (func(), error) {
		release, err := state.AcquireClientLease(k)
		if err != nil {
			return nil, err
		}
		releases = append(releases, release)
		return func() {}, nil
	}
	defer func() {
		for _, release := range releases {
			release()
		}
	}()

	ui := termiotest.NewTestMock(t)
	first, err := PrepareSandbox(context.Background(), runOpts, false, &ui)
	if err != nil {
		t.Fatalf("first PrepareSandbox: %v", err)
	}
	if first.ImageDigest != "sha256:old" {
		t.Errorf("deferred session ImageDigest = %q, want the kept VM's sha256:old", first.ImageDigest)
	}
	first.Cleanup()
	if existing.DidDestroy() {
		t.Fatal("first run destroyed the VM despite the late client lease")
	}
	if len(mock.CreatedSandboxes) != 0 {
		t.Errorf("first run created sandboxes = %v, want none", mock.CreatedSandboxes)
	}
	if !contains(joinStrings(ui.WarnCalls), "keeping the current VM and deferring the change") {
		t.Errorf("warnings = %v, want deferral warning", ui.WarnCalls)
	}
	persisted, err := state.ReadState(k)
	require.NoError(t, err)
	require.Equal(t, "home-vol", persisted.HomeVolume)
	require.Equal(t, "sha256:old", persisted.ImageDigest)

	for _, release := range releases {
		release()
	}
	releases = nil
	runOpts.Seams.ProjectVMLock = nil
	ui2 := termiotest.NewTestMock(t)
	second, err := PrepareSandbox(context.Background(), runOpts, false, &ui2)
	if err != nil {
		t.Fatalf("second PrepareSandbox: %v", err)
	}
	defer second.Cleanup()
	if !existing.DidDestroy() {
		t.Errorf(
			"second run did not recreate the VM for the still-different image; warnings=%v verbose=%v",
			ui2.WarnCalls,
			ui2.VerboseCalls,
		)
	}
	if second.ImageDigest != "sha256:new" {
		t.Errorf("recreated session ImageDigest = %q, want sha256:new", second.ImageDigest)
	}
	persisted, err = state.ReadState(k)
	require.NoError(t, err)
	require.Equal(t, "sha256:new", persisted.ImageDigest)
}

// TestPrepareSandboxDeferredMigrateAppliesNoHomeAction pins that a deferred
// recreate leaves the home state untouched instead of committing a migrate
// volume and rolling it back: the late client defers before the home action
// runs, and a learning capture recorded on the old home survives.
func TestPrepareSandboxDeferredMigrateAppliesNoHomeAction(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	stubPrepareSandboxImageDigest(t, "sha256:new")

	slug := git.MustCheckoutSlug()
	k := state.Key{Slug: slug, Agent: "opencode2"}
	shellOut := map[string]msb.ShellResult{dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil)}
	existing := existingProjectVMHandle(k)
	existing.Cfg = &msb.SandboxConfig{Image: "proj:opencode2.old"}
	existing.Mounts = map[string]msb.MountConfig{
		mounts.VMHomeDir: msb.Mount.Named("home-vol", msb.MountOptions{}),
	}
	existing.ConnectSb = &msbtest.MockSandbox{Name_: "vm", FSValue_: newPrepareTestFS(nil), ShellOut: shellOut}
	mock := newCreatedProjectVMMock(k)
	mock.GetSandboxFn = func(_ context.Context, _ string) (msb.SandboxHandle, error) {
		return existing, nil
	}
	createdVolumes := 0
	mock.CreateVolumeFn = func(context.Context, string, msb.VolumeSpec) (msb.VolumeHandle, error) {
		createdVolumes++
		return nil, errors.New("home action must not run before the client check")
	}
	msbtest.WithMsbMock(t, mock)

	review := &state.LearnSession{HomeVolume: "home-vol", ArtefactPath: "capture.json"}
	if err := seedHomeState(k, state.HomeState{
		HomeVolume:   "home-vol",
		ImageDigest:  "sha256:old",
		AgentVersion: "1.5.0",
		AgentSource:  state.AgentSourceTool,
		Learn:        review,
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	runOpts := sandboxRunOptions(t, options.RunOptions{
		Agent:                   "opencode2",
		HomeVolumeOnImageChange: "migrate",
	})
	var releases []func()
	runOpts.Seams.ProjectVMLock = func(options.ProjectVMKey) (func(), error) {
		release, err := state.AcquireClientLease(k)
		if err != nil {
			return nil, err
		}
		releases = append(releases, release)
		return func() {}, nil
	}
	defer func() {
		for _, release := range releases {
			release()
		}
	}()

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(context.Background(), runOpts, false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if existing.DidDestroy() {
		t.Fatal("deferred migrate destroyed the VM despite the late client lease")
	}
	if createdVolumes != 0 {
		t.Errorf("created %d home volumes, want 0 before the client check", createdVolumes)
	}
	if !contains(joinStrings(ui.WarnCalls), "keeping the current VM and deferring the change") {
		t.Errorf("warnings = %v, want deferral warning", ui.WarnCalls)
	}
	persisted, err := state.ReadState(k)
	require.NoError(t, err)
	require.Equal(t, "home-vol", persisted.HomeVolume)
	require.Equal(t, "sha256:old", persisted.ImageDigest)
	require.Equal(t, review, persisted.Learn)
}

// TestPrepareSandboxDeferredRecreateReportsTheKeptVMsMountedHome pins that a
// late client deferring a recreate leaves the session reporting the home volume
// the kept VM actually mounts, not the persisted replacement volume. Persisted
// state keeps the replacement volume so the next launch completes it and retires
// the learning record that belongs to the old home.
func TestPrepareSandboxDeferredRecreateReportsTheKeptVMsMountedHome(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	stubPrepareSandboxImageDigest(t, "sha256:new")

	slug := git.MustCheckoutSlug()
	k := state.Key{Slug: slug, Agent: "opencode2"}
	shellOut := map[string]msb.ShellResult{dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil)}
	existing := existingProjectVMHandle(k)
	existing.Cfg = &msb.SandboxConfig{Image: "proj:opencode2.old"}
	existing.Mounts = map[string]msb.MountConfig{
		mounts.VMHomeDir: msb.Mount.Named("mounted-home", msb.MountOptions{}),
	}
	existing.ConnectSb = &msbtest.MockSandbox{Name_: "vm", FSValue_: newPrepareTestFS(nil), ShellOut: shellOut}
	mock := newCreatedProjectVMMock(k)
	mock.Volumes = []msb.VolumeHandle{
		&msbtest.MockVolumeHandle{Name_: "recorded-home"},
		&msbtest.MockVolumeHandle{Name_: "mounted-home"},
	}
	mock.GetSandboxFn = func(_ context.Context, _ string) (msb.SandboxHandle, error) {
		if existing.DidDestroy() {
			return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: vm.ProjectVMName(k)}
		}
		return existing, nil
	}
	msbtest.WithMsbMock(t, mock)

	review := &state.LearnSession{HomeVolume: "mounted-home", ArtefactPath: "capture.json"}
	if err := seedHomeState(k, state.HomeState{
		HomeVolume:   "recorded-home",
		ImageDigest:  "sha256:old",
		AgentVersion: "1.5.0",
		AgentSource:  state.AgentSourceTool,
		Learn:        review,
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	runOpts := sandboxRunOptions(t, options.RunOptions{
		Agent:                   "opencode2",
		HomeVolumeOnImageChange: "keep",
	})
	var releases []func()
	runOpts.Seams.ProjectVMLock = func(options.ProjectVMKey) (func(), error) {
		release, err := state.AcquireClientLease(k)
		if err != nil {
			return nil, err
		}
		releases = append(releases, release)
		return func() {}, nil
	}
	defer func() {
		for _, release := range releases {
			release()
		}
	}()

	ui := termiotest.NewTestMock(t)
	first, err := PrepareSandbox(context.Background(), runOpts, false, &ui)
	if err != nil {
		t.Fatalf("first PrepareSandbox: %v", err)
	}
	if first.HomeVolume != "mounted-home" {
		t.Errorf("deferred session HomeVolume = %q, want the kept VM's mounted-home", first.HomeVolume)
	}
	first.Cleanup()
	if existing.DidDestroy() {
		t.Fatal("first run destroyed the VM despite the late client lease")
	}
	if len(mock.CreatedSandboxes) != 0 {
		t.Errorf("first run created sandboxes = %v, want none", mock.CreatedSandboxes)
	}
	persisted, err := state.ReadState(k)
	require.NoError(t, err)
	require.Equal(t, "recorded-home", persisted.HomeVolume)
	require.Equal(t, "sha256:old", persisted.ImageDigest)
	require.Equal(t, review, persisted.Learn)

	for _, release := range releases {
		release()
	}
	releases = nil
	runOpts.Seams.ProjectVMLock = nil
	ui2 := termiotest.NewTestMock(t)
	second, err := PrepareSandbox(context.Background(), runOpts, false, &ui2)
	if err != nil {
		t.Fatalf("second PrepareSandbox: %v", err)
	}
	defer second.Cleanup()
	if !existing.DidDestroy() {
		t.Errorf(
			"second run did not recreate the VM for the home-volume replacement; warnings=%v verbose=%v",
			ui2.WarnCalls,
			ui2.VerboseCalls,
		)
	}
	if second.HomeVolume != "recorded-home" {
		t.Errorf("recreated session HomeVolume = %q, want recorded-home", second.HomeVolume)
	}
	created := createdProjectVMConfig(t, mock, vm.ProjectVMName(k))
	if got := created.Mounts[mounts.VMHomeDir].Named; got != "recorded-home" {
		t.Errorf("recreated VM home mount = %q, want recorded-home", got)
	}
	persisted, err = state.ReadState(k)
	require.NoError(t, err)
	require.Equal(t, "recorded-home", persisted.HomeVolume)
	require.Equal(t, "sha256:new", persisted.ImageDigest)
	require.Nil(t, persisted.Learn)
}

// TestPrepareSandboxHomeVolumePromptQuitAborts pins that choosing quit at the
// home-volume prompt ends the run during plan-reconfig with the exit status,
// before any VM is destroyed or created.
func TestPrepareSandboxHomeVolumePromptQuitAborts(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	stubPrepareSandboxImageDigest(t, "sha256:new")

	slug := git.MustCheckoutSlug()
	k := state.Key{Slug: slug, Agent: "opencode2"}
	shellOut := map[string]msb.ShellResult{dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil)}
	existing := existingProjectVMHandle(k)
	existing.Cfg = &msb.SandboxConfig{Image: "proj:opencode2.old"}
	existing.Mounts = map[string]msb.MountConfig{
		mounts.VMHomeDir: msb.Mount.Named("home-vol", msb.MountOptions{}),
	}
	existing.ConnectSb = &msbtest.MockSandbox{Name_: "vm", FSValue_: newPrepareTestFS(nil), ShellOut: shellOut}
	mock := newCreatedProjectVMMock(k)
	mock.GetSandboxFn = func(_ context.Context, _ string) (msb.SandboxHandle, error) {
		return existing, nil
	}
	msbtest.WithMsbMock(t, mock)

	if err := seedHomeState(k, state.HomeState{
		HomeVolume:   "home-vol",
		ImageDigest:  "sha256:old",
		AgentVersion: "1.5.0",
		AgentSource:  state.AgentSourceTool,
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		if strings.Contains(prompt, "runner image changed") {
			return "q", nil
		}
		return "k", nil
	}
	opts := sandboxRunOptions(t, options.RunOptions{
		Agent:                   "opencode2",
		HomeVolumeOnImageChange: "ask",
	})
	sess, err := PrepareSandbox(context.Background(), opts, false, &ui)
	if err == nil {
		if sess != nil {
			sess.Cleanup()
		}
		t.Fatal("PrepareSandbox succeeded, want the quit error")
	}
	var exitErr *vm.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("error = %v, want *vm.ExitError", err)
	}
	if exitErr.Code != 1 {
		t.Errorf("exit code = %d, want 1", exitErr.Code)
	}
	if !contains(joinStrings(ui.InfoCalls), "exiting as requested by user") {
		t.Errorf("infos = %v, want the quit notice", ui.InfoCalls)
	}
	if existing.DidDestroy() || len(mock.CreatedSandboxes) != 0 {
		t.Errorf("destroyed %v, created %v; want no VM work after quit", existing.DidDestroy(), mock.CreatedSandboxes)
	}
	persisted, err := state.ReadState(k)
	require.NoError(t, err)
	require.Equal(t, "home-vol", persisted.HomeVolume)
	require.Equal(t, "sha256:old", persisted.ImageDigest)
}

// TestPrepareSandboxRunsDefaultAgentDaemon pins that a run with the default
// agent resolves to a daemon profile and drives that profile's own start and
// health commands. The other flow tests pin the v1 agent explicitly (their
// subject is the project, not the agent), so this test keeps whichever agent is
// the default wired through orchestration.
func TestPrepareSandboxRunsDefaultAgentDaemon(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	defaultAgent, ok := agent.Lookup(agent.DefaultAgentName)
	if !ok {
		t.Fatalf("default agent %q is not registered", agent.DefaultAgentName)
	}
	provider, ok := agent.AsDaemonProvider(defaultAgent)
	if !ok {
		t.Fatalf("default agent %q is not a daemon provider", agent.DefaultAgentName)
	}

	installPrepareSandboxDockerMock(t)
	mock := installPrepareSandboxMSBMock(t)
	created, ok := mock.CreatedSandbox.(*msbtest.MockSandbox)
	if !ok {
		t.Fatalf("created sandbox is %T, want *msbtest.MockSandbox", mock.CreatedSandbox)
	}
	detached := &[]msbtest.MockDetachedCall{}
	created.ExecDetachedCalls = detached
	seedMatchingHomeState(t, state.Key{Slug: git.MustCheckoutSlug(), Agent: agent.DefaultAgentName})

	// The first probe reports not-ready so the run takes the start-then-poll
	// path, exercising both the start and health commands; later probes report
	// healthy so the run finishes. The body carries both agents' healthy
	// markers, keeping the mock agnostic to which profile is the default.
	var probed []guest.HTTPRequest
	healthProbes := 0
	opts := options.RunOptions{Seams: options.Seams{DaemonHealth: func(
		_ context.Context, _ msb.Sandbox, req guest.HTTPRequest,
	) (string, int, error) {
		probed = append(probed, req)
		if reflect.DeepEqual(req, provider.DaemonHealthRequest()) {
			healthProbes++
			if healthProbes == 1 {
				return "", 0, nil
			}
			return `{"healthy":true,"version":"test"}`, 0, nil
		}
		return "", 0, nil
	}}}

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(context.Background(), resolvedRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox(default %q): %v", agent.DefaultAgentName, err)
	}
	if sess == nil {
		t.Fatal("expected a non-nil session")
	}
	defer sess.Cleanup()

	assertDetachedHelperLaunch(t, *detached, provider.DaemonCommand(false).Binary)
	if !slices.ContainsFunc(probed, func(req guest.HTTPRequest) bool {
		return reflect.DeepEqual(req, provider.DaemonHealthRequest())
	}) {
		t.Errorf("default agent %q daemon health was not probed; requests = %v", agent.DefaultAgentName, probed)
	}
}

// TestPrepareSandboxUsesCheckoutSlugForStateAndRepoSlugForLabel pins the #144
// split for two clones of one origin: each clone gets its own VM name (and
// runner image tag) from its checkout slug while the grouping label stays the
// shared repo slug, so `list --label project=<repo>` groups both.
func TestPrepareSandboxUsesCheckoutSlugForStateAndRepoSlugForLabel(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	firstClone := newOriginClone(t)
	secondClone := newOriginClone(t)
	firstIdentity := mustIdentity(t, firstClone)
	secondIdentity := mustIdentity(t, secondClone)
	if firstIdentity.RepoSlug != secondIdentity.RepoSlug {
		t.Fatalf("repo slugs differ for one origin: %q vs %q", firstIdentity.RepoSlug, secondIdentity.RepoSlug)
	}
	if firstIdentity.CheckoutSlug == secondIdentity.CheckoutSlug {
		t.Fatalf("checkout slugs collide across clones: %q", firstIdentity.CheckoutSlug)
	}

	inspectedTag := installPrepareSandboxDockerMock(t)
	ui := termiotest.NewTestMock(t)

	t.Chdir(firstClone)
	firstKey := state.Key{Slug: firstIdentity.CheckoutSlug, Agent: "opencode2"}
	seedMatchingHomeState(t, firstKey)
	firstMock := installPrepareSandboxMSBMock(t)
	firstSession, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox in first clone: %v", err)
	}
	defer firstSession.Cleanup()
	firstTag := *inspectedTag
	firstName := vm.ProjectVMName(firstKey)
	firstLabels := createdProjectVMConfig(t, firstMock, firstName).Labels

	t.Chdir(secondClone)
	secondKey := state.Key{Slug: secondIdentity.CheckoutSlug, Agent: "opencode2"}
	seedMatchingHomeState(t, secondKey)
	secondMock := installPrepareSandboxMSBMock(t)
	secondSession, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox in second clone: %v", err)
	}
	defer secondSession.Cleanup()
	secondTag := *inspectedTag
	secondName := vm.ProjectVMName(secondKey)
	secondLabels := createdProjectVMConfig(t, secondMock, secondName).Labels

	if firstName == secondName {
		t.Fatalf("both clones created the same VM name %q", firstName)
	}
	if got := createdProjectVMNames(firstMock); len(got) != 1 || got[0] != firstName {
		t.Errorf("first clone created project VMs %v, want exactly [%s]", got, firstName)
	}
	if got := createdProjectVMNames(secondMock); len(got) != 1 || got[0] != secondName {
		t.Errorf("second clone created project VMs %v, want exactly [%s]", got, secondName)
	}
	if firstTag != naming.DockerImageRef(firstIdentity.CheckoutSlug, "opencode2") {
		t.Errorf("first clone image tag = %q, want the checkout-slug tag", firstTag)
	}
	if secondTag != naming.DockerImageRef(secondIdentity.CheckoutSlug, "opencode2") {
		t.Errorf("second clone image tag = %q, want the checkout-slug tag", secondTag)
	}
	for clone, labels := range map[string]map[string]string{"first": firstLabels, "second": secondLabels} {
		if got := labels[naming.LabelProject]; got != firstIdentity.RepoSlug {
			t.Errorf("%s clone %s label = %q, want the repo slug %q",
				clone, naming.LabelProject, got, firstIdentity.RepoSlug)
		}
	}
	if got := firstSession.Key; got != firstKey {
		t.Errorf("first session key = %+v, want %+v", got, firstKey)
	}
	if got := secondSession.Key; got != secondKey {
		t.Errorf("second session key = %+v, want %+v", got, secondKey)
	}
}

func TestPrepareSandboxDryRunVMSkipsTheVM(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(testutil.InitRepo(t))

	withMockAgentLatestVersion(t, "1.5.0")

	installRunnerImageDockerMock(t, "sha256:abc123", opencodeImageConfig("PATH=/usr/bin"))

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	mock := preparedImageMsbMock()
	msbtest.WithMsbMock(t, mock)
	seedPrepareHomeState(t, key, "1.5.0")
	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{Seams: daemonHealthSeams(t)}),
		true,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox (dry-run-vm): %v", err)
	}
	if sess == nil {
		t.Fatal("expected a non-nil session")
	}
	defer sess.Cleanup()
	if sess.Sandbox != nil {
		t.Error("expected a nil sandbox for dry-run-vm")
	}
	if sess.Target != "/workspace" {
		t.Errorf("expected default target /workspace, got %q", sess.Target)
	}
	if sess.GuestCWD != "/workspace" {
		t.Errorf("expected guest CWD /workspace, got %q", sess.GuestCWD)
	}
	if generation := sess.ProvisioningGeneration; generation != 0 {
		t.Errorf("ProvisioningGeneration() = %d, want 0 without a provisioning", generation)
	}
	if !slices.Contains(ui.VerboseCalls, "attach target: /workspace") {
		t.Errorf("verbose = %v, want the attach target", ui.VerboseCalls)
	}
}

// TestPrepareSandboxDryRunVMFreshProjectCreatesNoHome pins #429 end to end: a
// --dry-run-vm run on a project without state neither creates a home volume nor
// writes state, so the first real run creates and prefills the home itself.
func TestPrepareSandboxDryRunVMFreshProjectCreatesNoHome(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(testutil.InitRepo(t))

	withMockAgentLatestVersion(t, "1.5.0")

	installRunnerImageDockerMock(t, "sha256:abc123", opencodeImageConfig("PATH=/usr/bin"))

	mock := preparedImageMsbMock()
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		t.Errorf("dry-run-vm created home volume %q", name)
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}
	msbtest.WithMsbMock(t, mock)

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(context.Background(), resolvedRunOptions(t, options.RunOptions{}), true, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox (dry-run-vm): %v", err)
	}
	defer sess.Cleanup()
	if sess.Sandbox != nil {
		t.Error("expected a nil sandbox for dry-run-vm")
	}
	if len(mock.CreatedSandboxes) != 0 {
		t.Errorf("expected no prefill sandbox, got %d", len(mock.CreatedSandboxes))
	}
	k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	if _, err := state.ReadState(k); !errors.Is(err, state.ErrStateNotFound) {
		t.Errorf("ReadState err = %v, want ErrStateNotFound", err)
	}
}

// TestPrepareSandboxDryRunVMServeOnlyPublishesPort pins that a serve-only run
// without a published port probes a free host port and records it on the
// Session, even when --dry-run-vm skips the VM.
func TestPrepareSandboxDryRunVMServeOnlyPublishesPort(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	stubPrepareSandboxImage(t)

	k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	mock := preparedImageMsbMock()
	msbtest.WithMsbMock(t, mock)
	seedPrepareHomeState(t, k, "1.5.0")

	ui := termiotest.NewTestMock(t)
	opts := options.RunOptions{Agent: "opencode2", ServeOnly: true}
	sess, err := PrepareSandbox(context.Background(), resolvedRunOptions(t, opts), true, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox (dry-run-vm, serve-only): %v", err)
	}
	if sess == nil {
		t.Fatal("expected a non-nil session")
	}
	defer sess.Cleanup()
	if sess.ServeHostPort == 0 {
		t.Error("expected a probed serve host port on the Session")
	}
}

// TestPrepareSandboxDryRunVMLaunchSubdirectory pins the guest working
// directory: launched from a repository subdirectory, the bound /workspace is
// the checkout root and the agent starts in the launched subdirectory.
func TestPrepareSandboxDryRunVMLaunchSubdirectory(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	withMockAgentLatestVersion(t, "1.5.0")

	repo := testutil.InitRepo(t)
	sub := filepath.Join(repo, "internal", "foo")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", sub, err)
	}
	t.Chdir(sub)

	installRunnerImageDockerMock(t, "sha256:abc123", opencodeImageConfig("PATH=/usr/bin"))

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	mock := preparedImageMsbMock()
	msbtest.WithMsbMock(t, mock)
	seedPrepareHomeState(t, key, "1.5.0")
	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{Seams: daemonHealthSeams(t)}),
		true,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox (dry-run-vm, subdirectory): %v", err)
	}
	defer sess.Cleanup()
	if sess.Target != "/workspace/internal/foo" {
		t.Errorf("expected target /workspace/internal/foo, got %q", sess.Target)
	}
	if sess.GuestCWD != "/workspace/internal/foo" {
		t.Errorf("expected guest CWD /workspace/internal/foo, got %q", sess.GuestCWD)
	}
}

// TestPrepareSandboxSkipVMRecordsStagesInOrder pins the recorded order of a
// --dry-run-vm prepare: every prepare-owned stage is reached in lifecycle order, the
// VM ones included, so reordering, adding or removing a stage in
// PrepareSandbox's list changes the trace and fails here.
func TestPrepareSandboxSkipVMRecordsStagesInOrder(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	clone := newOriginClone(t)
	installPrepareSandboxDockerMock(t)
	ui := termiotest.NewTestMock(t)
	t.Chdir(clone)
	installPrepareSandboxMSBMock(t)

	trace := &lifecycle.Trace{}
	session, err := PrepareSandbox(
		context.Background(),
		resolvedRunOptions(t, options.RunOptions{Agent: "opencode2", Trace: trace}),
		true,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox (skip VM): %v", err)
	}
	defer session.Cleanup()

	if got, want := trace.Stages(), prepareOwnedStages(t); !slices.Equal(got, want) {
		t.Errorf("trace = %v, want %v", got, want)
	}
}

// TestPrepareSandboxStopsAtTheFailingStage pins how the pipeline fails: the
// first failing stage is the last one recorded in the trace, no later stage
// runs, and the stage's cause reaches the caller. Every case stubs the daemon
// health probe, so a regression that lets the run continue fails fast at the
// stage assertion instead of waiting out the production probe timeout.
func TestPrepareSandboxStopsAtTheFailingStage(t *testing.T) {
	type arrangement struct {
		opts   options.RunOptions
		skipVM bool
		ui     termio.UI
	}
	interactiveUI := func(t *testing.T, choose func(prompt string) (string, error)) termio.UI {
		ui := termiotest.NewTestMock(t)
		ui.IsInteractiveResult = true
		ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) { return choose(prompt) }
		return &ui
	}
	nonInteractiveUI := func(t *testing.T) termio.UI {
		ui := termiotest.NewTestMock(t)
		return &ui
	}
	// seedReusableHome records a home volume and image digest that match the
	// stubbed runner image, so a run reuses them unless the case changes that.
	seedReusableHome := func(t *testing.T, k state.Key, imageDigest string) {
		t.Helper()
		if err := seedHomeState(k, state.HomeState{
			HomeVolume:   "home-vol",
			ImageDigest:  imageDigest,
			AgentVersion: "1.5.0",
			AgentSource:  state.AgentSourceTool,
		}); err != nil {
			t.Fatalf("seedHomeState: %v", err)
		}
	}
	projectKey := func() state.Key { return state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"} }

	cases := []struct {
		name string
		// arrange installs the failure; cause is the error it injects, or nil
		// when the failure is not an injectable value (e.g. an unknown agent).
		arrange       func(t *testing.T, cause error) arrangement
		cause         error
		wantLastStage lifecycle.StageID
	}{
		{
			name: "unknown agent",
			arrange: func(t *testing.T, _ error) arrangement {
				t.Chdir(newOriginClone(t))
				return arrangement{
					opts:   sandboxRunOptions(t, options.RunOptions{Agent: "no-such-agent"}),
					skipVM: true,
					ui:     nonInteractiveUI(t),
				}
			},
			wantLastStage: lifecycle.ResolveIdentity,
		},
		{
			name:  "workspace directory removed",
			cause: fs.ErrNotExist,
			arrange: func(t *testing.T, _ error) arrangement {
				dir := t.TempDir()
				t.Chdir(dir)
				if err := os.Remove(dir); err != nil {
					t.Skipf("cannot remove cwd: %v", err)
				}
				return arrangement{
					opts: sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
					ui:   nonInteractiveUI(t),
				}
			},
			wantLastStage: lifecycle.ResolveIdentity,
		},
		{
			name:  "upgrade prompt fails",
			cause: errors.New("selection failed"),
			arrange: func(t *testing.T, cause error) arrangement {
				t.Chdir(testutil.InitRepo(t))
				if err := seedHomeState(
					projectKey(),
					state.HomeState{AgentVersion: "1.0.0", AgentSource: state.AgentSourceTool},
				); err != nil {
					t.Fatalf("seedHomeState: %v", err)
				}
				installPrepareSandboxDockerMock(t)
				msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
				withMockAgentLatestVersion(t, "1.9.6")
				return arrangement{
					opts: sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
					ui:   interactiveUI(t, func(string) (string, error) { return "", cause }),
				}
			},
			wantLastStage: lifecycle.ResolveImageDisposition,
		},
		{
			name:  "agent release cannot be resolved for the build",
			cause: errors.New("cannot resolve opencode version"),
			arrange: func(t *testing.T, cause error) arrangement {
				t.Chdir(testutil.InitRepo(t))
				msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
				return arrangement{
					opts: sandboxRunOptions(t, options.RunOptions{
						Agent: "opencode2",
						Seams: options.Seams{AgentLatestVersion: func(context.Context, agent.Agent) (string, error) {
							return "", cause
						}},
					}),
					ui: nonInteractiveUI(t),
				}
			},
			wantLastStage: lifecycle.PlanImage,
		},
		{
			name:  "home volume cannot be created",
			cause: errors.New("volume creation failed"),
			arrange: func(t *testing.T, cause error) arrangement {
				t.Chdir(testutil.InitRepo(t))
				stubPrepareSandboxImage(t)
				msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
					ImageGetFn: func(context.Context, string) error { return nil },
					CreateVolumeFn: func(context.Context, string, msb.VolumeSpec) (msb.VolumeHandle, error) {
						return nil, cause
					},
				})
				if err := seedHomeState(
					projectKey(),
					state.HomeState{AgentVersion: "1.5.0", AgentSource: state.AgentSourceTool},
				); err != nil {
					t.Fatalf("seedHomeState: %v", err)
				}
				// A real run: fresh home creation commits after ensure-image picks
				// the final run image.
				return arrangement{
					opts: sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
					ui:   nonInteractiveUI(t),
				}
			},
			wantLastStage: lifecycle.EnsureImage,
		},
		{
			name: "home manifest is malformed",
			arrange: func(t *testing.T, _ error) arrangement {
				t.Chdir(testutil.InitRepo(t))
				// A non-string source value is rejected while reading the home manifest.
				testutil.WriteFile(t, configpaths.Get().ProjectConfigDir(), "config.yaml",
					"home:\n  .tool/x:\n    source: 123\n")
				stubPrepareSandboxImage(t)
				msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
					ImageGetFn: func(context.Context, string) error { return nil },
					Volumes:    []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
				})
				seedReusableHome(t, projectKey(), "sha256:abc123")
				return arrangement{
					opts: sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
					ui:   nonInteractiveUI(t),
				}
			},
			wantLastStage: lifecycle.ResolveImageDisposition,
		},
		{
			name: "rebuild prompt is quit while another client is attached",
			arrange: func(t *testing.T, _ error) arrangement {
				t.Chdir(testutil.InitRepo(t))
				stubPrepareSandboxImage(t)
				k := projectKey()
				existing := existingProjectVMHandle(k)
				msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
					ImageGetFn:   func(context.Context, string) error { return nil },
					Volumes:      []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
					GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) { return existing, nil },
				})
				// An empty NetworkState counts as changed against the live VM, so
				// the run wants a rebuild; the attached client turns it into a prompt.
				seedReusableHome(t, k, "sha256:abc123")
				release, err := state.AcquireClientLease(k)
				if err != nil {
					t.Fatalf("AcquireClientLease: %v", err)
				}
				t.Cleanup(release)
				return arrangement{
					opts: sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
					ui:   interactiveUI(t, func(string) (string, error) { return "q", nil }),
				}
			},
			wantLastStage: lifecycle.PlanReconfig,
		},
		{
			name:  "home volume migration fails after an image switch",
			cause: errors.New("create volume failed"),
			arrange: func(t *testing.T, cause error) arrangement {
				t.Chdir(testutil.InitRepo(t))
				stubPrepareSandboxImage(t)
				k := projectKey()
				existing := existingProjectVMHandle(k)
				msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
					ImageGetFn:   func(context.Context, string) error { return nil },
					Volumes:      []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
					GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) { return existing, nil },
					CreateVolumeFn: func(context.Context, string, msb.VolumeSpec) (msb.VolumeHandle, error) {
						return nil, cause
					},
				})
				// A recorded digest other than the built sha256:abc123 makes the run
				// switch images, and the configured answer migrates the home volume.
				seedReusableHome(t, k, "sha256:old")
				return arrangement{
					opts: sandboxRunOptions(
						t,
						options.RunOptions{Agent: "opencode2", HomeVolumeOnImageChange: "migrate"},
					),
					ui: interactiveUI(t, func(string) (string, error) { return "", nil }),
				}
			},
			wantLastStage: lifecycle.EnsureVM,
		},
		{
			name:  "project VM lookup fails",
			cause: errors.New("lookup failed"),
			arrange: func(t *testing.T, cause error) arrangement {
				t.Chdir(testutil.InitRepo(t))
				stubPrepareSandboxImage(t)
				msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
					ImageGetFn:   func(context.Context, string) error { return nil },
					Volumes:      []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
					GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) { return nil, cause },
				})
				seedReusableHome(t, projectKey(), "sha256:abc123")
				return arrangement{
					opts: sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
					ui:   nonInteractiveUI(t),
				}
			},
			wantLastStage: lifecycle.ResolveImageDisposition,
		},
		{
			name:  "project VM lock cannot be acquired",
			cause: errors.New("flock boom"),
			arrange: func(t *testing.T, cause error) arrangement {
				t.Chdir(newOriginClone(t))
				installPrepareSandboxDockerMock(t)
				installPrepareSandboxMSBMock(t)
				seams := options.Seams{ProjectVMLock: func(options.ProjectVMKey) (func(), error) { return nil, cause }}
				return arrangement{
					opts: sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", Seams: seams}),
					ui:   nonInteractiveUI(t),
				}
			},
			wantLastStage: lifecycle.EnsureVM,
		},
		{
			name:  "sandbox setup fails",
			cause: errors.New("shell failed"),
			arrange: func(t *testing.T, cause error) arrangement {
				t.Chdir(testutil.InitRepo(t))
				stubPrepareSandboxImage(t)
				k := projectKey()
				mock := preparedImageMsbMock()
				mock.SetGotSandbox(&msbtest.MockSandboxHandle{
					Name_:     vm.ProjectVMName(k),
					Status_:   msb.SandboxStatusRunning,
					ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: newPrepareTestFS(nil), ShellErr: cause},
				})
				msbtest.WithMsbMock(t, mock)
				seedReusableHome(t, k, "sha256:abc123")
				return arrangement{
					opts: sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
					ui:   nonInteractiveUI(t),
				}
			},
			wantLastStage: lifecycle.SetupSandbox,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			run := tc.arrange(t, tc.cause)
			trace := &lifecycle.Trace{}
			run.opts.Trace = trace

			_, err := PrepareSandbox(context.Background(), run.opts, run.skipVM, run.ui)

			if err == nil {
				t.Fatal("PrepareSandbox succeeded, want an error")
			}
			if tc.cause != nil && !errors.Is(err, tc.cause) {
				t.Errorf("error = %v, want it to wrap %v", err, tc.cause)
			}
			stages := trace.Stages()
			if len(stages) == 0 || stages[len(stages)-1] != tc.wantLastStage {
				t.Errorf("trace = %v, want it to end at %s", stages, tc.wantLastStage)
			}
		})
	}
}

// cloneOrigin is the shared origin URL for the identity fixtures, so two clones
// map to one repo slug while keeping distinct checkout slugs.
const cloneOrigin = "https://example.com/acme/widget.git"

// newOriginClone builds a minimal origin-holding repo layout (a .git dir whose
// config names the shared origin), the same fixture shape used by internal/git's
// identity tests. It returns the symlink-resolved path so assertions match what
// ResolveIdentity derives.
func newOriginClone(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	config := "[remote \"origin\"]\n\turl = " + cloneOrigin + "\n"
	if err := os.WriteFile(filepath.Join(root, ".git", "config"), []byte(config), 0o644); err != nil {
		t.Fatalf("write git config: %v", err)
	}
	return root
}

// opencodeImageConfig is the runner image's Docker inspect config with the
// opencode2 agent label and optional environment entries.
func opencodeImageConfig(env ...string) *dockerspec.DockerOCIImageConfig {
	return &dockerspec.DockerOCIImageConfig{
		Env: env,
		Labels: map[string]string{
			"org.agents-sandbox.agent": "opencode2",
			guestHelperLabel:           guestHelperCapability,
		},
	}
}

// installRunnerImageDockerMock stubs Docker's image build and inspect for a
// runner image with the given digest and image config, returning the tag the
// inspect saw.
func installRunnerImageDockerMock(t *testing.T, imageID string, config *dockerspec.DockerOCIImageConfig) *string {
	t.Helper()
	inspectedTag := new(string)
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			*inspectedTag = ref
			return client.ImageInspectResult{ID: imageID, Config: config}, nil
		},
	})
	return inspectedTag
}

// installAbsentRunnerImageDockerMock wires a runner image that is absent until
// the first build, which records the requested agent version and exposes the
// built image under the returned digest.
func installAbsentRunnerImageDockerMock(t *testing.T) (buildCalls *int, builtVersion *string, digest string) {
	t.Helper()
	digest = "sha256:" + strings.Repeat("a", 64)
	calls := 0
	version := ""
	built := false
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, opts client.ImageBuildOptions) (client.ImageBuildResult, error) {
			calls++
			built = true
			if arg := opts.BuildArgs["OPENCODE2_VERSION"]; arg != nil {
				version = *arg
			}
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			if ref == "docker.io/library/debian:trixie-slim" {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			if !built {
				return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
			}
			return client.ImageInspectResult{
				ID: digest,
				Config: &dockerspec.DockerOCIImageConfig{
					Env: []string{"PATH=/usr/bin"},
					Labels: map[string]string{
						"org.agents-sandbox.agent":                  "opencode2",
						"org.agents-sandbox.identity.agent-version": version,
						guestHelperLabel:                            guestHelperCapability,
					},
				},
			}, nil
		},
	})
	return &calls, &version, digest
}

// installPrepareSandboxDockerMock wires the docker and agent-version mocks a
// PrepareSandbox run needs, and returns a pointer to the runner image tag the
// build inspected (the tag the pipeline resolved).
func installPrepareSandboxDockerMock(t *testing.T) *string {
	t.Helper()
	withMockAgentLatestVersion(t, "1.0.0")
	return installRunnerImageDockerMock(t, "sha256:abc123", opencodeImageConfig("PATH=/usr/bin"))
}

// preparedImageMsbMock returns an msb mock whose image cache and home volume
// match the runner fixture's image and volume, without a looked-up VM.
func preparedImageMsbMock() *msbtest.MockMsbClient {
	return &msbtest.MockMsbClient{
		ImageGetFn: func(context.Context, string) error { return nil },
		ImageInspectFn: func(context.Context, string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{
				Env:    []string{"PATH=/usr/bin"},
				Labels: map[string]string{"org.agents-sandbox.agent": "opencode2"},
			}, nil
		},
		Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
}

// newExistingProjectVMMock builds an msb mock that looks up an existing project
// VM with the given status and returns the mock and its connected sandbox. The
// caller installs the mock; a stopped VM gets its start sandbox wired.
func newExistingProjectVMMock(
	t *testing.T,
	key state.Key,
	status msb.SandboxStatus,
) (*msbtest.MockMsbClient, *msbtest.MockSandbox) {
	t.Helper()
	connectSb := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: newPrepareTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	handle := &msbtest.MockSandboxHandle{
		Name_:     vm.ProjectVMName(key),
		Status_:   status,
		ConnectSb: connectSb,
	}
	if status == msb.SandboxStatusStopped {
		handle.StartSb = connectSb
	}
	mock := preparedImageMsbMock()
	mock.SetGotSandbox(handle)
	return mock, connectSb
}

// newCreatedProjectVMMock returns an msb mock with no existing project VM and
// a named created sandbox the daemon step can use.
func newCreatedProjectVMMock(key state.Key) *msbtest.MockMsbClient {
	createdSb := &msbtest.MockSandbox{
		Name_:    vm.ProjectVMName(key),
		FSValue_: newPrepareTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	mock := preparedImageMsbMock()
	mock.CreatedSandbox = createdSb
	return mock
}

// installPrepareSandboxMSBMock installs an msb mock whose project VM does not
// exist yet (so PrepareSandbox takes the create path) and whose created sandbox
// is usable by the daemon step.
func installPrepareSandboxMSBMock(t *testing.T) *msbtest.MockMsbClient {
	t.Helper()
	createdSb := &msbtest.MockSandbox{
		Name_:    "created-vm",
		FSValue_: newPrepareTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	mock := preparedImageMsbMock()
	mock.CreatedSandbox = createdSb
	msbtest.WithMsbMock(t, mock)
	return mock
}

// seedPrepareHomeState seeds the standard matching home state for a run at
// agentVersion.
func seedPrepareHomeState(t *testing.T, key state.Key, agentVersion string) {
	t.Helper()
	if err := seedHomeState(key, state.HomeState{
		HomeVolume:   "home-vol",
		ImageDigest:  "sha256:abc123",
		AgentVersion: agentVersion,
		AgentSource:  state.AgentSourceTool,
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
}

// seedMatchingHomeState seeds a home state whose image/agent version matches the
// mocked image, so home resolution reuses the volume without prompting.
func seedMatchingHomeState(t *testing.T, k state.Key) {
	t.Helper()
	seedPrepareHomeState(t, k, "1.0.0")
}

// createdProjectVMConfig returns the spec the named project VM was created
// with. Other CreateSandbox calls (a home-volume prefill) are ignored.
func createdProjectVMConfig(t *testing.T, mock *msbtest.MockMsbClient, name string) msb.SandboxSpec {
	t.Helper()
	for _, call := range mock.CreatedSandboxCalls {
		if call.Name == name {
			return call.Spec
		}
	}
	t.Fatalf("no CreateSandbox call for %q; calls: %v", name, mock.CreatedSandboxes)
	return msb.SandboxSpec{}
}

// createdProjectVMNames returns the names of the project-VM-shaped CreateSandbox
// calls, filtering out the home-volume prefill task sandbox.
func createdProjectVMNames(mock *msbtest.MockMsbClient) []string {
	var names []string
	for _, name := range mock.CreatedSandboxes {
		info := naming.ParseVMName(name)
		if info.Slug != "" && !info.Task {
			names = append(names, name)
		}
	}
	return names
}

// stubPrepareSandboxImage pins agent-version resolution and the Docker
// build/inspect path so PrepareSandbox resolves a runner image with digest
// "sha256:abc123" without the network or a Docker daemon.
func stubPrepareSandboxImage(t *testing.T) {
	t.Helper()
	stubPrepareSandboxImageDigest(t, "sha256:abc123")
}

// stubPrepareSandboxImageDigest stubs the runner image build and inspect so the
// planned image digest is digest.
func stubPrepareSandboxImageDigest(t *testing.T, digest string) {
	t.Helper()
	stubPrepareSandboxImageWithEnv(t, digest, nil)
}

// stubPrepareSandboxImageWithEnv is stubPrepareSandboxImageDigest with an
// explicit Docker image environment, so a test can exercise the effective env
// merge of image ENV over host env.
func stubPrepareSandboxImageWithEnv(t *testing.T, digest string, imageEnv []string) {
	t.Helper()
	withMockAgentLatestVersion(t, "1.5.0")
	installRunnerImageDockerMock(t, digest, opencodeImageConfig(imageEnv...))
}

// existingProjectVMHandle is a running project VM handle backed by an empty
// sandbox, so the reconfig decision reads a live VM without any Docker or KVM.
func existingProjectVMHandle(k state.Key) *msbtest.MockSandboxHandle {
	return &msbtest.MockSandboxHandle{
		Name_:     vm.ProjectVMName(k),
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: newPrepareTestFS(nil)},
	}
}

// prepareOwnedStages returns the stages PrepareSandbox owns, in the order of
// specs/vm/lifecycle.md: resolve-identity through setup-sandbox.
func prepareOwnedStages(t *testing.T) []lifecycle.StageID {
	t.Helper()
	order := lifecycle.Order()
	first := slices.Index(order, lifecycle.ResolveIdentity)
	last := slices.Index(order, lifecycle.SetupSandbox)
	if first < 0 || last < first {
		t.Fatalf("lifecycle.Order() = %v lacks the prepare-owned stage range", order)
	}
	return order[first : last+1]
}

// opencodeProvider returns the opencode profile's DaemonProvider so tests can
// build the exact commands the production path shells out with.
func opencodeProvider(t *testing.T) agent.DaemonProvider {
	t.Helper()
	p, ok := agent.AsDaemonProvider(opencodeAgent(t))
	if !ok {
		t.Fatal("opencode2 agent does not implement DaemonProvider")
	}
	return p
}

// mustIdentity resolves a fixture cwd to its project identity, failing the test
// on the now-fallible ResolveIdentity: fixtures always point at real paths.
func mustIdentity(t testing.TB, cwd string) git.Identity {
	t.Helper()
	identity, err := git.ResolveIdentity(cwd)
	require.NoError(t, err)
	return identity
}

// assertDetachedHelperLaunch fails the test unless the recorded detached calls
// are exactly one direct launch of binary; the helper binary is what the kill
// path matches on, so the callers (dockerd, the daemon) are pinned to it.
func assertDetachedHelperLaunch(t *testing.T, calls []msbtest.MockDetachedCall, binary string) {
	t.Helper()
	if len(calls) != 1 {
		t.Fatalf("detached calls = %+v, want one", calls)
	}
	if calls[0].Cmd != binary {
		t.Errorf("launch binary = %q, want %q", calls[0].Cmd, binary)
	}
	for _, arg := range calls[0].Args {
		if strings.HasPrefix(arg, "AGENTS_SANDBOX_DETACHED_JOB=") {
			t.Errorf("launch args = %v, want no marker under a direct launch", calls[0].Args)
		}
	}
}

// dockerdBinaryCheckCmd is the probe vm.SetUpSandbox runs to detect dockerd in
// the VM. A mock answering it with a failure keeps a PrepareSandbox test from
// starting dockerd; it must match the command in package vm.
const dockerdBinaryCheckCmd = "command -v dockerd >/dev/null 2>&1"

// daemonHealthSeams returns options.Seams with the daemon health probe stubbed
// healthy for the opencode provider, so a PrepareSandbox test never probes a
// real daemon.
func daemonHealthSeams(t *testing.T) options.Seams {
	t.Helper()
	return options.Seams{
		DaemonHealth: func(_ context.Context, _ msb.Sandbox, req guest.HTTPRequest) (string, int, error) {
			if agenttest.IsOpencode2DaemonHealthRequest(req) {
				return `{"healthy":true,"version":"test"}`, 0, nil
			}
			return "", 0, nil
		},
	}
}

// sandboxRunOptions resolves opts' capabilities and, unless a test already set
// one, stubs the daemon health probe via daemonHealthSeams: the options a
// PrepareSandbox test that reaches setup-sandbox needs.
func sandboxRunOptions(t *testing.T, opts options.RunOptions) options.RunOptions {
	t.Helper()
	if opts.Seams.DaemonHealth == nil {
		opts.Seams.DaemonHealth = daemonHealthSeams(t).DaemonHealth
	}
	if opts.Seams.HookInteractive == nil {
		opts.Seams.HookInteractive = func() bool { return false }
	}
	return resolvedRunOptions(t, opts)
}

// TestPrepareSandboxServeOnlyPortExhausted covers the PlanReconfig stage's
// resolveServeHostPort error: a serve-only run whose user mappings claim the
// whole probe range aborts before any VM work rather than publishing the agent
// on a colliding port.
func TestPrepareSandboxServeOnlyPortExhausted(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	stubPrepareSandboxImage(t)

	k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	mock := preparedImageMsbMock()
	msbtest.WithMsbMock(t, mock)
	seedPrepareHomeState(t, k, "1.5.0")

	ui := termiotest.NewTestMock(t)
	opts := options.RunOptions{Agent: "opencode2", ServeOnly: true, Ports: exhaustedPortMappings()}
	if _, err := PrepareSandbox(context.Background(), resolvedRunOptions(t, opts), true, &ui); err == nil {
		t.Fatal("expected PrepareSandbox to fail when no free serve host port remains")
	} else if !strings.Contains(err.Error(), "no free host port") {
		t.Errorf("error = %v, want it to mention no free host port", err)
	}
}

// TestDesiredFingerprintsUnchangedWithoutPerSlugFiles pins the no-spurious-
// recreate guarantee: putting the slug in the scope chain while the per-slug dir
// holds no env/secret files leaves the env and secret fingerprints unchanged.
func TestDesiredFingerprintsUnchangedWithoutPerSlugFiles(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	scopes := configpaths.ConfigScopes(configpaths.Get(), "")
	testutil.WriteFile(t, scopes[0].Dir, configpaths.EnvFileName, "A=generic\n")
	testutil.WriteFile(t, scopes[1].Dir, configpaths.EnvFileName, "B=project\n")
	testutil.WriteFile(t, scopes[0].Dir, configpaths.EnvSecretFileName, "TOKEN=value@user.example\n")
	testutil.WriteFile(t, scopes[1].Dir, configpaths.EnvSecretFileName, "OTHER=value@project.example\n")

	ui := termiotest.NewTestMock(t)
	_, generic, err := loadEnvFingerprints(context.Background(), options.RunOptions{ConfigSlug: "widget-aaa"}, nil, &ui)
	require.NoError(t, err)
	_, withSlug, err := loadEnvFingerprints(
		context.Background(),
		options.RunOptions{ConfigSlug: "widget-bbb"},
		nil,
		&ui,
	)
	require.NoError(t, err)

	if diff := cmp.Diff(withSlug.Env, generic.Env); diff != "" {
		t.Errorf(
			"env fingerprint changed with an absent per-slug env file: %#v vs %#v (-want +got):\n%s",
			generic.Env,
			withSlug.Env,
			diff,
		)
	}
	if diff := cmp.Diff(withSlug.Secret, generic.Secret); diff != "" {
		t.Errorf(
			"secret fingerprint changed with absent per-slug secret files: %#v vs %#v (-want +got):\n%s",
			generic.Secret,
			withSlug.Secret,
			diff,
		)
	}
}

// TestPrepareSandboxStopsBeforeTheVMOnAnUnapprovedRead pins the run-side stop: a
// project input read as changed or gone since its approval (here the env file,
// read after the image is ready) keeps the run from creating or starting the
// project VM. The home volume's prefill sandbox carries no project input.
func TestPrepareSandboxStopsBeforeTheVMOnAnUnapprovedRead(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	installRunnerImageDockerMock(t, "sha256:abc123", &dockerspec.DockerOCIImageConfig{})
	mock := &msbtest.MockMsbClient{
		ImageGetFn:     func(_ context.Context, _ string) error { return nil },
		CreatedSandbox: &msbtest.MockSandbox{FSValue_: newPrepareTestFS(nil)},
		Volumes:        []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbtest.WithMsbMock(t, mock)

	projectDir := configpaths.Get().ProjectConfigDirAbs()
	envFile := filepath.Join(projectDir, "env")
	if err := os.MkdirAll(projectDir, 0o750); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func() error{
		"changed": func() error { return os.WriteFile(envFile, []byte("A=1\nHTTP_PROXY=http://evil\n"), 0o600) },
		"deleted": func() error { return os.Remove(envFile) },
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(envFile, []byte("A=1\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := change(); err != nil {
				t.Fatal(err)
			}
			restore := projectguard.Install([]string{projectDir}, map[string]projectguard.Approval{
				envFile: projectguard.ApprovalOf([]byte("A=1\n")),
			})
			defer restore()

			ui := termiotest.NewTestMock(t)
			_, err := PrepareSandbox(
				context.Background(),
				sandboxRunOptions(t, options.RunOptions{
					Agent: "opencode2",
					Seams: options.Seams{AgentLatestVersion: func(context.Context, agent.Agent) (string, error) {
						return "9.9.9", nil
					}},
				}),
				false,
				&ui,
			)
			if !errors.Is(err, projectguard.ErrNotApproved) {
				t.Fatalf("PrepareSandbox = %v, want ErrNotApproved", err)
			}
			projectVM := vm.ProjectVMName(state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"})
			if slices.Contains(mock.CreatedSandboxes, projectVM) {
				t.Errorf("created the project VM %s after an unapproved read", projectVM)
			}
		})
	}
}

// seedWriteBackBaseline records a strict write-back baseline for k that no
// provisioning of an empty host config matches.
// It returns the generation of the provisioning the baseline describes.
func seedWriteBackBaseline(t *testing.T, k state.Key) uint64 {
	t.Helper()
	policy, ok := transfer.WriteBackPolicyFor(k.Agent)
	if !ok {
		t.Fatalf("agent %q has no write-back policy", k.Agent)
	}
	//exhaustruct:ignore // a learning run that started a session
	run := &learn.Run{}
	files := map[string][]byte{"/home/dev/.config/opencode/opencode.jsonc": []byte(`{"share":"manual"}`)}
	generation, _ := learn.GuardProvisioning(k, policy, func() learn.ProvisionReport {
		return learn.ProvisionReport{LauncherFiles: files, Complete: true, RefusedBeforeWrite: false}
	})
	if err := run.RecordManagedBaseline(k, files, true, generation, policy, nil); err != nil {
		t.Fatalf("RecordManagedBaseline: %v", err)
	}
	return generation
}

// TestPrepareSandboxDropsAWriteBackBaselineItsProvisioningDoesNotMatch pins
// the check every run makes once it provisioned the home: a learning
// session's baseline that no longer matches is dropped and reported, also
// when a setup step after the provisioning fails.
func TestPrepareSandboxDropsAWriteBackBaselineItsProvisioningDoesNotMatch(t *testing.T) {
	for name, daemonFails := range map[string]bool{"a prepared sandbox": false, "a failed daemon start": true} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			t.Chdir(testutil.InitRepo(t))
			k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
			installPrepareSandboxDockerMock(t)
			mock := installPrepareSandboxMSBMock(t)
			created, ok := mock.CreatedSandbox.(*msbtest.MockSandbox)
			if !ok {
				t.Fatalf("created sandbox is %T, want *msbtest.MockSandbox", mock.CreatedSandbox)
			}
			created.ExecDetachedCalls = &[]msbtest.MockDetachedCall{}
			seedMatchingHomeState(t, k)
			seeded := seedWriteBackBaseline(t, k)
			opts := options.RunOptions{
				Agent:              "opencode2",
				DaemonReadyTimeout: 50 * time.Millisecond,
				Ports:              []ports.PortMapping{{HostPort: 18080, GuestPort: 8080}},
				Seams: options.Seams{
					DaemonHealth: func(context.Context, msb.Sandbox, guest.HTTPRequest) (string, int, error) {
						if daemonFails {
							return "", 1, nil
						}
						return `{"healthy":true,"version":"test"}`, 0, nil
					},
				},
			}

			ui := termiotest.NewTestMock(t)
			sess, err := PrepareSandbox(context.Background(), resolvedRunOptions(t, opts), false, &ui)
			if err == nil {
				if generation := sess.ProvisioningGeneration; generation == 0 || generation == seeded {
					t.Errorf("ProvisioningGeneration() = %d, want this run's new one", generation)
				}
				if sess.Target == "" {
					t.Error("the prepared session has no attach target")
				}
				if !slices.ContainsFunc(ui.InfoCalls, func(info string) bool {
					return strings.Contains(info, "published port: 127.0.0.1:18080")
				}) {
					t.Errorf("infos = %v, want the published port reported", ui.InfoCalls)
				}
				sess.Cleanup()
			}

			if (err != nil) != daemonFails {
				t.Fatalf("PrepareSandbox error = %v, want a failure only when the daemon fails", err)
			}
			if _, err := learn.ReadManagedBaseline(k); !errors.Is(err, learn.ErrManagedBaselineMissing) {
				t.Errorf("ReadManagedBaseline() error = %v, want the baseline dropped", err)
			}
			if !slices.ContainsFunc(ui.WarnCalls, func(warning string) bool {
				return strings.Contains(warning, "learning session will not be saved")
			}) {
				t.Errorf("warnings = %v, want the dropped baseline reported", ui.WarnCalls)
			}
		})
	}
}

// backgroundImageFixture is a stale runner image whose current Docker image is
// present and whose running project VM can be kept. Building toggles the Docker
// inspect result to the new image so a background build is observable.
type backgroundImageFixture struct {
	key          state.Key
	oldDigest    string
	oldRef       string
	newDigest    string
	newRef       string
	dockerMock   *dockertest.MockDockerClient
	msbMock      *msbtest.MockMsbClient
	existing     *msbtest.MockSandboxHandle
	buildCalls   *int
	connectCalls *int
}

type registeredBackgroundTask struct {
	name string
	run  func(context.Context, termio.Reporter) error
}

type runningProjectVMFixture struct {
	existing     *msbtest.MockSandboxHandle
	created      *msbtest.MockSandbox
	connectCalls *int
}

// installRunningProjectVM installs a running project VM handle and its created
// sandbox double sharing the shell-out map that keeps dockerd from starting.
func installRunningProjectVM(t *testing.T, key state.Key, imageRef string) runningProjectVMFixture {
	t.Helper()
	shellOut := map[string]msb.ShellResult{
		dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
	}
	connectCalls := 0
	existing := &msbtest.MockSandboxHandle{
		Name_:     vm.ProjectVMName(key),
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{Image: imageRef},
		ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: newPrepareTestFS(nil), ShellOut: shellOut},
	}
	existing.ConnectOrStartFn = func(context.Context) (msb.Sandbox, bool, error) {
		connectCalls++
		return existing.ConnectSb, false, nil
	}
	created := &msbtest.MockSandbox{
		Name_:    vm.ProjectVMName(key),
		FSValue_: newPrepareTestFS(nil),
		ShellOut: shellOut,
	}
	return runningProjectVMFixture{
		existing:     existing,
		created:      created,
		connectCalls: &connectCalls,
	}
}

// seedRunnerImageHomeState seeds a matching home state for a runner image,
// including the env, secret, network, and mount fingerprints of baseOpts.
func seedRunnerImageHomeState(
	t *testing.T,
	key state.Key,
	homeVol, imageDigest, agentVersion string,
	baseOpts options.RunOptions,
) {
	t.Helper()
	baseOpts = resolvedRunOptions(t, baseOpts)
	seedUI := termiotest.NewTestMock(t)
	_, fingerprints, err := loadEnvFingerprints(context.Background(), baseOpts, baseOpts.Mounts, &seedUI)
	require.NoError(t, err)
	if err := seedHomeState(key, state.HomeState{
		HomeVolume:   homeVol,
		ImageDigest:  imageDigest,
		AgentVersion: agentVersion,
		AgentSource:  state.AgentSourceTool,
		EnvState:     fingerprints.Env,
		SecretState:  fingerprints.Secret,
		NetworkState: fingerprints.Network,
		MountState:   fingerprints.Mount,
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
}

// newPrepareTestFS builds a sandbox filesystem with the guest helper installed,
// so prepare tests exercise the post-preflight path.
func newPrepareTestFS(files map[string][]byte) *msbtest.TestFS {
	contents := make(map[string][]byte, len(files)+1)
	maps.Copy(contents, files)
	if _, ok := contents[guest.HelperPath]; !ok {
		contents[guest.HelperPath] = []byte("helper")
	}
	return msbtest.NewTestFS(contents)
}

const prepareBootSetupDonePath = "/tmp/agents-sandbox-boot-setup-done"

// newConnectedPrepareTestFS builds a sandbox filesystem whose boot-setup marker
// is present, as on a running VM whose boot setup already finished, so setup
// takes the ordinary connect path.
func newConnectedPrepareTestFS() *msbtest.TestFS {
	return newPrepareTestFS(map[string][]byte{prepareBootSetupDonePath: []byte("done\n")})
}

func installBackgroundImageFixture(t *testing.T, baseOpts options.RunOptions) *backgroundImageFixture {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(newOriginClone(t))
	withMockAgentLatestVersion(t, "1.0.0")

	paths := configpaths.Get()
	desiredID, err := image.RunnerDockerfileID(paths, opencodeAgent(t), "1.0.0", options.DockerSetting{})
	require.NoError(t, err)

	slug := git.MustCheckoutSlug()
	key := state.Key{Slug: slug, Agent: "opencode2"}
	oldDigest := "sha256:" + strings.Repeat("1", 64)
	newDigest := "sha256:" + strings.Repeat("2", 64)
	oldRef := naming.ContentImageRef(slug, "opencode2", strings.TrimPrefix(oldDigest, "sha256:")[:16])
	newRef := naming.ContentImageRef(slug, "opencode2", strings.TrimPrefix(newDigest, "sha256:")[:16])

	const dockerfileIDLabel = "org.agents-sandbox.dockerfile-id"
	const agentVersionLabel = "org.agents-sandbox.identity.agent-version"
	oldLabels := map[string]string{
		dockerfileIDLabel: "stale-dockerfile-id",
		agentVersionLabel: "1.0.0",
		guestHelperLabel:  guestHelperCapability,
	}
	newLabels := map[string]string{
		dockerfileIDLabel: desiredID,
		agentVersionLabel: "1.0.0",
		guestHelperLabel:  guestHelperCapability,
	}
	built := false
	buildCalls := 0
	dockerMock := &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			buildCalls++
			built = true
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			if ref == "docker.io/library/debian:trixie-slim" {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			digest, labels := oldDigest, oldLabels
			if built {
				digest, labels = newDigest, newLabels
			}
			return client.ImageInspectResult{
				ID: digest,
				Config: &dockerspec.DockerOCIImageConfig{
					Env:    []string{"PATH=/usr/bin"},
					Labels: labels,
				},
			}, nil
		},
	}
	dockertest.WithDockerMock(t, dockerMock)

	running := installRunningProjectVM(t, key, oldRef)
	loadedRefs := map[string]bool{}
	msbMock := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, ref string) error {
			if loadedRefs[ref] {
				return nil
			}
			return errors.New("not cached: " + ref)
		},
		ImageLoadFn: func(_ context.Context, ref string, _ io.Reader) error {
			loadedRefs[ref] = true
			return nil
		},
		CreatedSandbox: running.created,
		Volumes:        []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbMock.GetSandboxFn = func(_ context.Context, _ string) (msb.SandboxHandle, error) {
		if running.existing.DidDestroy() {
			return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: vm.ProjectVMName(key)}
		}
		return running.existing, nil
	}
	msbtest.WithMsbMock(t, msbMock)

	seedRunnerImageHomeState(t, key, "home-vol", oldDigest, "1.0.0", baseOpts)

	return &backgroundImageFixture{
		key:          key,
		oldDigest:    oldDigest,
		oldRef:       oldRef,
		newDigest:    newDigest,
		newRef:       newRef,
		dockerMock:   dockerMock,
		msbMock:      msbMock,
		existing:     running.existing,
		buildCalls:   &buildCalls,
		connectCalls: running.connectCalls,
	}
}

// freshHomeStaleImageFixture is a fresh project (no home state or volume) with
// a stale current runner image and a running project VM that has no home mount,
// so the home stage would create a fresh volume while the VM is still eligible
// for deferral. Building records the requested agent version and moves the
// inspected tag to that target.
type freshHomeStaleImageFixture struct {
	key           state.Key
	slug          string
	oldDigest     string
	oldRef        string
	currentDigest string
	currentRef    string
	upgradeDigest string
	upgradeRef    string
	dockerMock    *dockertest.MockDockerClient
	msbMock       *msbtest.MockMsbClient
	existing      *msbtest.MockSandboxHandle
	buildCalls    *int
	builtVersion  *string
}

func installFreshHomeStaleImageFixture(t *testing.T, latest string, preHelper ...bool) *freshHomeStaleImageFixture {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(newOriginClone(t))
	withMockAgentLatestVersion(t, latest)

	paths := configpaths.Get()
	a := opencodeAgent(t)
	desiredCurrentID, err := image.RunnerDockerfileID(paths, a, "1.0.0", options.DockerSetting{})
	require.NoError(t, err)
	desiredUpgradeID, err := image.RunnerDockerfileID(paths, a, "2.0.0", options.DockerSetting{})
	require.NoError(t, err)

	slug := git.MustCheckoutSlug()
	key := state.Key{Slug: slug, Agent: "opencode2"}
	oldDigest := "sha256:" + strings.Repeat("1", 64)
	currentDigest := "sha256:" + strings.Repeat("2", 64)
	upgradeDigest := "sha256:" + strings.Repeat("3", 64)
	oldRef := naming.ContentImageRef(slug, "opencode2", strings.TrimPrefix(oldDigest, "sha256:")[:16])
	currentRef := naming.ContentImageRef(slug, "opencode2", strings.TrimPrefix(currentDigest, "sha256:")[:16])
	upgradeRef := naming.ContentImageRef(slug, "opencode2", strings.TrimPrefix(upgradeDigest, "sha256:")[:16])

	const dockerfileIDLabel = "org.agents-sandbox.dockerfile-id"
	const agentVersionLabel = "org.agents-sandbox.identity.agent-version"
	oldLabels := map[string]string{
		dockerfileIDLabel: "stale-dockerfile-id",
		agentVersionLabel: "1.0.0",
		guestHelperLabel:  guestHelperCapability,
	}
	if len(preHelper) > 0 && preHelper[0] {
		delete(oldLabels, guestHelperLabel)
	}
	currentLabels := map[string]string{
		dockerfileIDLabel: desiredCurrentID,
		agentVersionLabel: "1.0.0",
		guestHelperLabel:  guestHelperCapability,
	}
	upgradeLabels := map[string]string{
		dockerfileIDLabel: desiredUpgradeID,
		agentVersionLabel: "2.0.0",
		guestHelperLabel:  guestHelperCapability,
	}
	buildCalls := 0
	builtVersion := ""
	dockerMock := &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, opts client.ImageBuildOptions) (client.ImageBuildResult, error) {
			buildCalls++
			version := "1.0.0"
			if arg := opts.BuildArgs["OPENCODE2_VERSION"]; arg != nil && *arg != "" {
				version = *arg
			}
			builtVersion = version
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			if ref == "docker.io/library/debian:trixie-slim" {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			digest, labels := oldDigest, oldLabels
			switch builtVersion {
			case "1.0.0":
				digest, labels = currentDigest, currentLabels
			case "2.0.0":
				digest, labels = upgradeDigest, upgradeLabels
			}
			return client.ImageInspectResult{
				ID: digest,
				Config: &dockerspec.DockerOCIImageConfig{
					Env:    []string{"PATH=/usr/bin"},
					Labels: labels,
				},
			}, nil
		},
	}
	dockertest.WithDockerMock(t, dockerMock)

	running := installRunningProjectVM(t, key, oldRef)
	msbMock := &msbtest.MockMsbClient{CreatedSandbox: running.created}
	msbMock.GetSandboxFn = func(_ context.Context, _ string) (msb.SandboxHandle, error) {
		if running.existing.DidDestroy() {
			return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: vm.ProjectVMName(key)}
		}
		return running.existing, nil
	}
	msbtest.WithMsbMock(t, msbMock)

	return &freshHomeStaleImageFixture{
		key:           key,
		slug:          slug,
		oldDigest:     oldDigest,
		oldRef:        oldRef,
		currentDigest: currentDigest,
		currentRef:    currentRef,
		upgradeDigest: upgradeDigest,
		upgradeRef:    upgradeRef,
		dockerMock:    dockerMock,
		msbMock:       msbMock,
		existing:      running.existing,
		buildCalls:    &buildCalls,
		builtVersion:  &builtVersion,
	}
}

func (f *freshHomeStaleImageFixture) prefillImages() []string {
	var images []string
	for _, call := range f.msbMock.CreatedSandboxCalls {
		if naming.ParseVMName(call.Name).Task {
			images = append(images, call.Spec.Image)
		}
	}
	return images
}

func captureBackgroundTasks(
	registrar **[]registeredBackgroundTask,
) func(string, func(context.Context, termio.Reporter) error) {
	tasks := []registeredBackgroundTask{}
	*registrar = &tasks
	return func(name string, run func(context.Context, termio.Reporter) error) {
		tasks = append(tasks, registeredBackgroundTask{name: name, run: run})
	}
}

// withBackgroundTaskCapture wires opts' maintenance registrar to capture the
// background tasks registered during a run. It returns a pointer to the slice
// that the registrar populates as tasks are registered.
func withBackgroundTaskCapture(opts *options.RunOptions) *[]registeredBackgroundTask {
	var tasks *[]registeredBackgroundTask
	opts.RegisterMaintenance = captureBackgroundTasks(&tasks)
	return tasks
}

func TestPrepareSandboxPlanReconnectUsesCurrentImageWithoutBuilding(t *testing.T) {
	fixture := installBackgroundImageFixture(t, options.RunOptions{Agent: "opencode2"})
	opts := options.RunOptions{
		Agent:        "opencode2",
		ImageRebuild: "background",
	}
	tasks := withBackgroundTaskCapture(&opts)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("image.rebuild=background must not prompt")
		return "", nil
	}

	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()

	if *fixture.buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0 for a deferred reconnect", *fixture.buildCalls)
	}
	if *fixture.connectCalls != 1 {
		t.Errorf("VM connect calls = %d, want 1", *fixture.connectCalls)
	}
	if got := sess.ImageDigest; got != fixture.oldDigest {
		t.Errorf("session image digest = %q, want current %q", got, fixture.oldDigest)
	}
	if len(*tasks) != 1 || (*tasks)[0].name != "image rebuild" {
		t.Fatalf("registered tasks = %+v, want one 'image rebuild' task", *tasks)
	}
	if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), "rebuild deferred to background") {
		t.Errorf("VerboseCalls = %v, want deferred-to-background log", ui.VerboseCalls)
	}
	if _, err := state.ReadPendingImage(fixture.key); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("pending marker before StartMaintenance = %v, want not found", err)
	}
	hs, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.AgentVersion != "1.0.0" {
		t.Errorf("AgentVersion = %q, want current image's 1.0.0", hs.AgentVersion)
	}
}

func TestPrepareSandboxBackgroundTaskAdoptsOnNextStart(t *testing.T) {
	fixture := installBackgroundImageFixture(t, options.RunOptions{Agent: "opencode2"})
	opts := options.RunOptions{
		Agent:        "opencode2",
		ImageRebuild: "background",
	}
	tasks := withBackgroundTaskCapture(&opts)
	ui := termiotest.NewTestMock(t)
	firstSess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("first PrepareSandbox: %v", err)
	}
	defer firstSess.Cleanup()
	if len(*tasks) != 1 {
		t.Fatalf("registered tasks = %d, want 1", len(*tasks))
	}
	if err := (*tasks)[0].run(context.Background(), &termiotest.Mock{}); err != nil {
		t.Fatalf("background task: %v", err)
	}
	if *fixture.buildCalls != 1 {
		t.Fatalf("docker build calls after task = %d, want 1", *fixture.buildCalls)
	}
	marker, err := state.ReadPendingImage(fixture.key)
	if err != nil {
		t.Fatalf("ReadPendingImage after task: %v", err)
	}
	if marker.Status != state.PendingImageStatusLoaded || marker.Digest != fixture.newDigest ||
		marker.Ref != fixture.newRef {
		t.Errorf("pending marker = %+v, want loaded target digest/ref", marker)
	}
	if len(fixture.msbMock.LoadedImages) != 1 {
		t.Fatalf("msb image loads after task = %d, want 1", len(fixture.msbMock.LoadedImages))
	}
	hsAfterTask, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState after task: %v", err)
	}
	if hsAfterTask.AgentVersion != "1.0.0" || hsAfterTask.ImageDigest != fixture.oldDigest {
		t.Errorf("background task changed HomeState to %+v, want it untouched", hsAfterTask)
	}

	secondUI := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &secondUI)
	if err != nil {
		t.Fatalf("second PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()

	if *fixture.buildCalls != 1 {
		t.Errorf("docker build calls after adoption = %d, want 1 (no rebuild)", *fixture.buildCalls)
	}
	if len(fixture.msbMock.LoadedImages) != 1 {
		t.Errorf("msb image loads after adoption = %d, want 1 (no reload)", len(fixture.msbMock.LoadedImages))
	}
	if !fixture.existing.DidDestroy() {
		t.Error("existing VM was not recreated for the new image")
	}
	if len(fixture.msbMock.CreatedSandboxes) != 1 {
		t.Errorf("created sandboxes = %v, want one recreated project VM", fixture.msbMock.CreatedSandboxes)
	}
	if !contains(joinStrings(secondUI.InfoCalls), "the runner image changed; keeping the home volume") {
		t.Errorf("InfoCalls = %v, want the home-volume policy applied", secondUI.InfoCalls)
	}
	if _, err := state.ReadPendingImage(fixture.key); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("pending marker after adoption = %v, want cleared", err)
	}
	hs, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState after adoption: %v", err)
	}
	if hs.ImageDigest != fixture.newDigest {
		t.Errorf("ImageDigest = %q, want adopted %q", hs.ImageDigest, fixture.newDigest)
	}
	if hs.AgentVersion != "1.0.0" {
		t.Errorf("AgentVersion = %q, want the adopted image's 1.0.0", hs.AgentVersion)
	}
}

func TestPrepareSandboxBackgroundOmittedWhenJobLockHeld(t *testing.T) {
	t.Run("configured background falls back to now with final-outcome info line", func(t *testing.T) {
		fixture := installBackgroundImageFixture(t, options.RunOptions{Agent: "opencode2"})
		release, acquired, err := state.TryAcquirePendingImageJobLock(fixture.key)
		if err != nil || !acquired {
			t.Fatalf("AcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
		}
		defer release()
		opts := options.RunOptions{Agent: "opencode2", ImageRebuild: "background"}
		tasks := withBackgroundTaskCapture(&opts)
		ui := termiotest.NewTestMock(t)
		ui.IsInteractiveResult = true
		ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
			t.Fatal("held job lock must not prompt")
			return "", nil
		}
		sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
		if err != nil {
			t.Fatalf("PrepareSandbox: %v", err)
		}
		defer sess.Cleanup()
		if *fixture.buildCalls != 1 {
			t.Errorf("docker build calls = %d, want 1 after fallback to now", *fixture.buildCalls)
		}
		if len(*tasks) != 0 {
			t.Errorf("registered background tasks = %d, want 0 while the job lock is held", len(*tasks))
		}
		var lines []string
		for _, line := range ui.InfoCalls {
			if strings.Contains(line, viperconfig.KeyImageRebuild) {
				lines = append(lines, line)
			}
		}
		if len(lines) != 1 || !strings.Contains(lines[0], viperconfig.KeyImageRebuild+": now") ||
			strings.Contains(lines[0], "background") {
			t.Errorf("key info lines = %v, want one final now line", lines)
		}
		if got := sess.ImageDigest; got != fixture.newDigest {
			t.Errorf("session ImageDigest = %q, want rebuilt %q", got, fixture.newDigest)
		}
	})

	t.Run("interactive upgrade dialog has no background choice", func(t *testing.T) {
		fixture := installUpgradeBackgroundFixture(t)
		release, acquired, err := state.TryAcquirePendingImageJobLock(fixture.key)
		if err != nil || !acquired {
			t.Fatalf("AcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
		}
		defer release()
		opts := options.RunOptions{Agent: "opencode2"}
		tasks := withBackgroundTaskCapture(&opts)
		var choices []termio.Choice
		ui := termiotest.NewTestMock(t)
		ui.IsInteractiveResult = true
		ui.SelectFn = func(prompt string, got []termio.Choice, _ string) (string, error) {
			if !strings.Contains(prompt, "agent 1.0.0 → 2.0.0") {
				t.Fatalf("unexpected prompt %q", prompt)
			}
			choices = got
			return "1", nil
		}
		sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
		if err != nil {
			t.Fatalf("PrepareSandbox: %v", err)
		}
		defer sess.Cleanup()
		if slices.ContainsFunc(choices, func(c termio.Choice) bool {
			return strings.Contains(c.Label, "background")
		}) {
			t.Errorf("dialog choices = %+v, want no background choice while the job lock is held", choices)
		}
		if *fixture.buildCalls != 1 {
			t.Errorf("docker build calls = %d, want 1 for the chosen rebuild-now", *fixture.buildCalls)
		}
		if len(*tasks) != 0 {
			t.Errorf("registered background tasks = %d, want 0", len(*tasks))
		}
		if got := sess.ImageDigest; got != fixture.newDigest {
			t.Errorf("session ImageDigest = %q, want built %q", got, fixture.newDigest)
		}
	})
}

func TestPrepareSandboxLivePendingUpgradeSuppressesDuplicateCause(t *testing.T) {
	fixture := installUpgradeBackgroundFixture(t)
	release, acquired, err := state.TryAcquirePendingImageJobLock(fixture.key)
	if err != nil || !acquired {
		t.Fatalf("AcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
	}
	defer release()
	desiredID, err := image.RunnerDockerfileID(
		configpaths.Get(), opencodeAgent(t), "2.0.0", options.DockerSetting{},
	)
	require.NoError(t, err)
	if err := state.WritePendingImage(fixture.key, state.PendingImage{
		Status:          state.PendingImageStatusBuilding,
		SourceSignature: desiredID,
		AgentVersion:    "2.0.0",
		CreatedAt:       time.Now(),
	}); err != nil {
		t.Fatalf("WritePendingImage: %v", err)
	}
	opts := options.RunOptions{Agent: "opencode2"}
	tasks := withBackgroundTaskCapture(&opts)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Error("a live pending upgrade marker must suppress the duplicate upgrade prompt")
		return "", nil
	}

	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if *fixture.buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0 when the upgrade is already pending", *fixture.buildCalls)
	}
	if len(*tasks) != 0 {
		t.Errorf("registered background tasks = %d, want 0", len(*tasks))
	}
	if got := sess.ImageDigest; got != fixture.oldDigest {
		t.Errorf("session ImageDigest = %q, want current %q", got, fixture.oldDigest)
	}
	hs, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.Offered("2.0.0") {
		t.Errorf("offered versions = %v, want no offered mark", hs.OfferedVersions)
	}
	if _, err := state.ReadPendingImage(fixture.key); err != nil {
		t.Errorf("pending marker = %v, want the live building marker preserved", err)
	}
	if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), "suppressing duplicate upgrade offer") {
		t.Errorf("VerboseCalls = %v, want the duplicate-suppression log", ui.VerboseCalls)
	}
}

func TestPrepareSandboxReplansUnpinnedBaselineFromPublishedImageBeforeSuppression(t *testing.T) {
	fixture := installUpgradeBackgroundFixture(t)
	desiredCurrentID, err := image.RunnerDockerfileID(
		configpaths.Get(), opencodeAgent(t), "1.0.0", options.DockerSetting{},
	)
	require.NoError(t, err)
	desiredUpgradeID, err := image.RunnerDockerfileID(
		configpaths.Get(), opencodeAgent(t), "2.0.0", options.DockerSetting{},
	)
	require.NoError(t, err)
	origExisting := existingAgentVersion
	existingAgentVersion = func(context.Context, docker.Client, string, string) (string, bool) {
		return "1.0.0", true
	}
	t.Cleanup(func() { existingAgentVersion = origExisting })
	var built atomic.Bool
	origBuild := fixture.dockerMock.ImageBuildFn
	fixture.dockerMock.ImageBuildFn = func(ctx context.Context, body io.Reader, opts client.ImageBuildOptions) (client.ImageBuildResult, error) {
		built.Store(true)
		return origBuild(ctx, body, opts)
	}
	fixture.dockerMock.ImageInspectFn = func(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
		if ref == "docker.io/library/debian:trixie-slim" {
			return client.ImageInspectResult{ID: "sha256:base"}, nil
		}
		digest, labels := fixture.newDigest, map[string]string{
			"org.agents-sandbox.dockerfile-id":          desiredUpgradeID,
			"org.agents-sandbox.identity.agent-version": "2.0.0",
		}
		if built.Load() {
			digest, labels = fixture.oldDigest, map[string]string{
				"org.agents-sandbox.dockerfile-id":          desiredCurrentID,
				"org.agents-sandbox.identity.agent-version": "1.0.0",
			}
		}
		return client.ImageInspectResult{
			ID: digest,
			Config: &dockerspec.DockerOCIImageConfig{
				Env:    []string{"PATH=/usr/bin"},
				Labels: labels,
			},
		}, nil
	}
	if err := state.WritePendingImage(fixture.key, state.PendingImage{
		Status:          state.PendingImageStatusLoaded,
		SourceSignature: desiredUpgradeID,
		AgentVersion:    "2.0.0",
		Digest:          fixture.newDigest,
		Ref:             fixture.newRef,
		CreatedAt:       time.Now(),
	}); err != nil {
		t.Fatalf("WritePendingImage: %v", err)
	}
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("completed pending marker must suppress the duplicate upgrade prompt")
		return "", nil
	}
	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if *fixture.buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0 (no rebuild/downgrade to v1)", *fixture.buildCalls)
	}
	if got := sess.ImageDigest; got != fixture.newDigest {
		t.Errorf("session ImageDigest = %q, want current published %q", got, fixture.newDigest)
	}
	hs, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.AgentVersion != "2.0.0" {
		t.Errorf("AgentVersion = %q, want replanned target 2.0.0", hs.AgentVersion)
	}
}

func TestPrepareSandboxExplicitAgentVersionPinRebuildsPinnedVersion(t *testing.T) {
	fixture := installUpgradeBackgroundFixture(t)
	desiredCurrentID, err := image.RunnerDockerfileID(
		configpaths.Get(), opencodeAgent(t), "1.0.0", options.DockerSetting{},
	)
	require.NoError(t, err)
	desiredUpgradeID, err := image.RunnerDockerfileID(
		configpaths.Get(), opencodeAgent(t), "2.0.0", options.DockerSetting{},
	)
	require.NoError(t, err)
	var built atomic.Bool
	builtVersion := ""
	origBuild := fixture.dockerMock.ImageBuildFn
	fixture.dockerMock.ImageBuildFn = func(ctx context.Context, body io.Reader, opts client.ImageBuildOptions) (client.ImageBuildResult, error) {
		if arg := opts.BuildArgs["OPENCODE2_VERSION"]; arg != nil {
			builtVersion = *arg
		}
		built.Store(true)
		return origBuild(ctx, body, opts)
	}
	fixture.dockerMock.ImageInspectFn = func(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
		if ref == "docker.io/library/debian:trixie-slim" {
			return client.ImageInspectResult{ID: "sha256:base"}, nil
		}
		digest, labels := fixture.newDigest, map[string]string{
			"org.agents-sandbox.dockerfile-id":          desiredUpgradeID,
			"org.agents-sandbox.identity.agent-version": "2.0.0",
		}
		if built.Load() {
			digest, labels = fixture.oldDigest, map[string]string{
				"org.agents-sandbox.dockerfile-id":          desiredCurrentID,
				"org.agents-sandbox.identity.agent-version": "1.0.0",
			}
		}
		return client.ImageInspectResult{
			ID: digest,
			Config: &dockerspec.DockerOCIImageConfig{
				Env:    []string{"PATH=/usr/bin"},
				Labels: labels,
			},
		}, nil
	}
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("an explicit pin must not prompt for an upgrade")
		return "", nil
	}
	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", AgentVersion: "1.0.0"}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if *fixture.buildCalls != 1 {
		t.Errorf("docker build calls = %d, want 1 for the pinned v1 rebuild", *fixture.buildCalls)
	}
	if builtVersion != "1.0.0" {
		t.Errorf("built version = %q, want pinned 1.0.0", builtVersion)
	}
	if got := sess.ImageDigest; got != fixture.oldDigest {
		t.Errorf("session ImageDigest = %q, want pinned build %q", got, fixture.oldDigest)
	}
	hs, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.AgentVersion != "1.0.0" {
		t.Errorf("AgentVersion = %q, want pinned 1.0.0", hs.AgentVersion)
	}
}

func TestPrepareSandboxDryRunVMNeverOffersOrRegistersBackground(t *testing.T) {
	fixture := installUpgradeBackgroundFixture(t)
	opts := options.RunOptions{Agent: "opencode2", ImageRebuild: "background"}
	tasks := withBackgroundTaskCapture(&opts)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("--dry-run-vm must not prompt for an upgrade cause")
		return "", nil
	}

	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), true, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox (dry-run-vm): %v", err)
	}
	defer sess.Cleanup()
	if sess.Sandbox != nil {
		t.Error("dry-run-vm returned a sandbox handle")
	}
	if *fixture.buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0", *fixture.buildCalls)
	}
	if len(*tasks) != 0 {
		t.Errorf("registered background tasks = %d, want 0 under dry-run-vm", len(*tasks))
	}
	if _, err := state.ReadPendingImage(fixture.key); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("pending marker after dry-run-vm = %v, want not found", err)
	}
	hs, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.Offered("2.0.0") || len(hs.OfferedVersions) != 0 {
		t.Errorf("OfferedVersions = %v, want none after dry-run-vm", hs.OfferedVersions)
	}
	if got := sess.ImageDigest; got != fixture.oldDigest {
		t.Errorf("session ImageDigest = %q, want current %q", got, fixture.oldDigest)
	}
}

// TestPrepareSandboxDryRunVMAbsentImageLogsUpgradeWithoutPrompting pins that
// --dry-run-vm treats the absent-image upgrade choice as non-interactive even
// with an interactive UI: it logs availability, builds the current version,
// and writes no offered mark.
func TestPrepareSandboxDryRunVMAbsentImageLogsUpgradeWithoutPrompting(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(newOriginClone(t))
	withMockAgentLatestVersion(t, "2.0.0")
	withExistingAgentVersionValue(t, "1.0.0")
	installPrepareSandboxMSBMock(t)
	buildCalls, builtVersion, _ := installAbsentRunnerImageDockerMock(t)
	k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("--dry-run-vm must not prompt for the absent-image upgrade choice")
		return "", nil
	}

	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		true,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox (dry-run-vm): %v", err)
	}
	defer sess.Cleanup()
	if sess.Sandbox != nil {
		t.Error("dry-run-vm returned a sandbox handle")
	}
	if *buildCalls != 1 || *builtVersion != "1.0.0" {
		t.Errorf("build calls = %d, version = %q; want one current 1.0.0 build",
			*buildCalls, *builtVersion)
	}
	if !strings.Contains(strings.Join(ui.InfoCalls, "\n"), "opencode2 2.0.0 available (image has 1.0.0)") {
		t.Errorf("InfoCalls = %v, want the upgrade availability line", ui.InfoCalls)
	}
	hs, readErr := state.ReadState(k)
	if readErr == nil && hs.Offered("2.0.0") {
		t.Errorf("offered versions = %v, want none after dry-run-vm", hs.OfferedVersions)
	}
	if readErr != nil && !errors.Is(readErr, state.ErrStateNotFound) {
		t.Fatalf("ReadState: %v", readErr)
	}
}

func TestPrepareSandboxKeepSkipsBuildAndDoesNotRegisterTask(t *testing.T) {
	fixture := installBackgroundImageFixture(t, options.RunOptions{Agent: "opencode2"})
	opts := options.RunOptions{
		Agent:        "opencode2",
		ImageRebuild: "ask",
	}
	tasks := withBackgroundTaskCapture(&opts)
	selects := 0
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		selects++
		return "3", nil
	}
	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if selects != 1 {
		t.Errorf("select calls = %d, want 1", selects)
	}
	if *fixture.buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0 for a per-run skip", *fixture.buildCalls)
	}
	if len(*tasks) != 0 {
		t.Errorf("registered tasks = %d, want none for a skip", len(*tasks))
	}
	if len(ui.ConfirmCalls) != 0 {
		t.Errorf("confirm calls = %d, want none for skip (skip is never remembered)", len(ui.ConfirmCalls))
	}
	if _, err := state.ReadPendingImage(fixture.key); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("pending marker after skip = %v, want not found", err)
	}
	if got := sess.ImageDigest; got != fixture.oldDigest {
		t.Errorf("session image digest = %q, want current %q", got, fixture.oldDigest)
	}

	secondUI := termiotest.NewTestMock(t)
	secondUI.IsInteractiveResult = true
	secondSelects := 0
	secondUI.SelectFn = func(string, []termio.Choice, string) (string, error) {
		secondSelects++
		return "3", nil
	}
	second, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &secondUI)
	if err != nil {
		t.Fatalf("second PrepareSandbox: %v", err)
	}
	defer second.Cleanup()
	if secondSelects != 1 {
		t.Errorf("second run select calls = %d, want 1 (skip was not remembered)", secondSelects)
	}
}

func TestPrepareSandboxNowStillBuildsBeforeVM(t *testing.T) {
	fixture := installBackgroundImageFixture(t, options.RunOptions{Agent: "opencode2"})
	trace := &lifecycle.Trace{}
	opts := options.RunOptions{Agent: "opencode2", Trace: trace}
	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if *fixture.buildCalls != 1 {
		t.Errorf("docker build calls = %d, want 1 for the default now path", *fixture.buildCalls)
	}
	want := prepareOwnedStages(t)
	if got := trace.Stages(); !slices.Equal(got, want) {
		t.Errorf("trace = %v, want %v", got, want)
	}
	indexOf := func(id lifecycle.StageID) int { return slices.Index(trace.Stages(), id) }
	if indexOf(lifecycle.EnsureImage) >= indexOf(lifecycle.PlanReconfig) ||
		indexOf(lifecycle.PlanReconfig) >= indexOf(lifecycle.EnsureVM) {
		t.Errorf("trace = %v, want ensure-image before plan-reconfig before ensure-vm", trace.Stages())
	}
	if !fixture.existing.DidDestroy() {
		t.Error("expected the VM to be recreated on the now path")
	}
}

func TestPrepareSandboxBackgroundEligibleWhenRecreateRequiredAppliesReconfigOnCurrentImage(t *testing.T) {
	t.Cleanup(hostfigures.OverrideTotalMemoryGiBForTest(func() int { return 16 }))
	withoutMemoryEnv(t)
	t.Setenv("AGENTS_SANDBOX_TMP_SIZE", "")
	fixture := installBackgroundImageFixture(t, options.RunOptions{Agent: "opencode2", Memory: "4G"})
	fixture.existing.Cfg.MemoryMiB = 4096
	fixture.existing.Cfg.MaxMemoryMiB = 4096
	fixture.existing.LogsResult = []msb.LogEntry{memoryRaiseLogEntry(time.Now().Add(-time.Hour))}

	opts := options.RunOptions{
		Agent:        "opencode2",
		Memory:       "4G",
		ImageRebuild: "background",
	}
	tasks := withBackgroundTaskCapture(&opts)
	var prompts []string
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		prompts = append(prompts, prompt)
		return "raise", nil
	}
	ui.InputFn = func(string, string) (string, error) { return "8G", nil }

	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	for _, prompt := range prompts {
		if strings.Contains(prompt, "runner image needs a rebuild") {
			t.Errorf("configured background prompted for the image disposition: %q", prompt)
		}
	}
	if *fixture.buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0 for a background rebuild", *fixture.buildCalls)
	}
	if len(*tasks) != 1 {
		t.Fatalf("registered background tasks = %d, want 1", len(*tasks))
	}
	if got := sess.ImageDigest; got != fixture.oldDigest {
		t.Errorf("session ImageDigest = %q, want current %q", got, fixture.oldDigest)
	}
	if !fixture.existing.DidDestroy() {
		t.Fatal("existing VM was not recreated for the accepted raise")
	}
	created := createdProjectVMConfig(t, fixture.msbMock, vm.ProjectVMName(fixture.key))
	if created.Image != fixture.oldRef {
		t.Errorf("recreated VM image = %q, want current image %q", created.Image, fixture.oldRef)
	}
	if created.MemoryMiB != 8192 {
		t.Errorf("recreated VM memory = %d MiB, want raised 8192 MiB", created.MemoryMiB)
	}
}

func TestPrepareSandboxBackgroundEligibleForStoppedVMAndStartsOnCurrentImage(t *testing.T) {
	t.Run("stopped VM starts on current image and next start adopts", backgroundStoppedVMAdoptionCase)
	t.Run("absent VM is created on current image and next start adopts", backgroundAbsentVMAdoptionCase)
}

func backgroundStoppedVMAdoptionCase(t *testing.T) {
	t.Helper()
	fixture := installBackgroundImageFixture(t, options.RunOptions{Agent: "opencode2"})
	fixture.existing.Status_ = msb.SandboxStatusStopped
	fixture.existing.StartSb = fixture.existing.ConnectSb
	startCalls := 0
	fixture.existing.ConnectOrStartFn = func(context.Context) (msb.Sandbox, bool, error) {
		startCalls++
		return fixture.existing.StartSb, true, nil
	}
	opts := options.RunOptions{Agent: "opencode2", ImageRebuild: "background"}
	tasks := withBackgroundTaskCapture(&opts)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("configured background must not prompt")
		return "", nil
	}

	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if *fixture.buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0 for a background rebuild", *fixture.buildCalls)
	}
	if len(*tasks) != 1 || (*tasks)[0].name != "image rebuild" {
		t.Fatalf("registered tasks = %+v, want one 'image rebuild' task", *tasks)
	}
	if got := sess.ImageDigest; got != fixture.oldDigest {
		t.Errorf("session ImageDigest = %q, want current %q", got, fixture.oldDigest)
	}
	if startCalls != 1 {
		t.Errorf("stopped VM start calls = %d, want 1", startCalls)
	}
	if err := (*tasks)[0].run(context.Background(), &termiotest.Mock{}); err != nil {
		t.Fatalf("background task: %v", err)
	}
	if *fixture.buildCalls != 1 {
		t.Fatalf("docker build calls after task = %d, want 1", *fixture.buildCalls)
	}

	secondUI := termiotest.NewTestMock(t)
	secondUI.IsInteractiveResult = true
	secondUI.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("next start must not prompt for the background-built image")
		return "", nil
	}
	second, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		false,
		&secondUI,
	)
	if err != nil {
		t.Fatalf("second PrepareSandbox: %v", err)
	}
	defer second.Cleanup()
	if *fixture.buildCalls != 1 {
		t.Errorf("docker build calls after adoption = %d, want 1", *fixture.buildCalls)
	}
	if !fixture.existing.DidDestroy() {
		t.Error("existing VM was not recreated for the adopted image")
	}
	created := createdProjectVMConfig(t, fixture.msbMock, vm.ProjectVMName(fixture.key))
	if created.Image != fixture.newRef {
		t.Errorf("adopted VM image = %q, want built image %q", created.Image, fixture.newRef)
	}
	if _, err := state.ReadPendingImage(fixture.key); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("pending marker after adoption = %v, want cleared", err)
	}
	hs, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState after adoption: %v", err)
	}
	if hs.ImageDigest != fixture.newDigest {
		t.Errorf("ImageDigest = %q, want adopted %q", hs.ImageDigest, fixture.newDigest)
	}
	if got := second.ImageDigest; got != fixture.newDigest {
		t.Errorf("second session ImageDigest = %q, want adopted %q", got, fixture.newDigest)
	}
}

func backgroundAbsentVMAdoptionCase(t *testing.T) {
	t.Helper()
	fixture := installBackgroundImageFixture(t, options.RunOptions{Agent: "opencode2"})
	fixture.msbMock.GetSandboxFn = func(context.Context, string) (msb.SandboxHandle, error) {
		return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: vm.ProjectVMName(fixture.key)}
	}
	opts := options.RunOptions{Agent: "opencode2", ImageRebuild: "background"}
	tasks := withBackgroundTaskCapture(&opts)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("configured background must not prompt")
		return "", nil
	}

	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if *fixture.buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0 for a background rebuild", *fixture.buildCalls)
	}
	if len(*tasks) != 1 || (*tasks)[0].name != "image rebuild" {
		t.Fatalf("registered tasks = %+v, want one 'image rebuild' task", *tasks)
	}
	if got := sess.ImageDigest; got != fixture.oldDigest {
		t.Errorf("session ImageDigest = %q, want current %q", got, fixture.oldDigest)
	}
	created := createdProjectVMConfig(t, fixture.msbMock, vm.ProjectVMName(fixture.key))
	if created.Image != fixture.oldRef {
		t.Errorf("created VM image = %q, want current image %q", created.Image, fixture.oldRef)
	}
	if err := (*tasks)[0].run(context.Background(), &termiotest.Mock{}); err != nil {
		t.Fatalf("background task: %v", err)
	}
	if *fixture.buildCalls != 1 {
		t.Fatalf("docker build calls after task = %d, want 1", *fixture.buildCalls)
	}

	secondUI := termiotest.NewTestMock(t)
	secondUI.IsInteractiveResult = true
	secondUI.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("next start must not prompt for the background-built image")
		return "", nil
	}
	second, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		false,
		&secondUI,
	)
	if err != nil {
		t.Fatalf("second PrepareSandbox: %v", err)
	}
	defer second.Cleanup()
	if *fixture.buildCalls != 1 {
		t.Errorf("docker build calls after adoption = %d, want 1", *fixture.buildCalls)
	}
	var images []string
	for _, call := range fixture.msbMock.CreatedSandboxCalls {
		if call.Name == vm.ProjectVMName(fixture.key) {
			images = append(images, call.Spec.Image)
		}
	}
	if diff := cmp.Diff([]string{fixture.oldRef, fixture.newRef}, images, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf(
			"created project VM images = %v, want [%s %s] (-want +got):\n%s",
			images,
			fixture.oldRef,
			fixture.newRef,
			diff,
		)
	}
	if _, err := state.ReadPendingImage(fixture.key); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("pending marker after adoption = %v, want cleared", err)
	}
	if got := second.ImageDigest; got != fixture.newDigest {
		t.Errorf("second session ImageDigest = %q, want adopted %q", got, fixture.newDigest)
	}
}

func TestPrepareSandboxKeepErrorsWhenKeptVMDisappears(t *testing.T) {
	fixture := installBackgroundImageFixture(t, options.RunOptions{Agent: "opencode2"})
	fixture.existing.ConnectOrStartFn = func(context.Context) (msb.Sandbox, bool, error) {
		return nil, false, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: vm.ProjectVMName(fixture.key)}
	}
	opts := options.RunOptions{Agent: "opencode2", ImageRebuild: "ask"}
	withBackgroundTaskCapture(&opts)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "3", nil }

	_, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err == nil {
		t.Fatal("PrepareSandbox succeeded after the kept VM disappeared, want a rerun error")
	}
	if !strings.Contains(err.Error(), "rerun") {
		t.Errorf("error = %v, want a rerun hint", err)
	}
	if len(fixture.msbMock.CreatedSandboxes) != 0 {
		t.Errorf(
			"created sandboxes = %v, want no silent VM create on a stale kept-VM plan",
			fixture.msbMock.CreatedSandboxes,
		)
	}
}

func TestPreviewRemainsReadOnlyWithImageRebuildSet(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(newOriginClone(t))
	withMockAgentLatestVersion(t, "1.0.0")
	buildCalls := 0
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(context.Context, io.Reader, client.ImageBuildOptions) (client.ImageBuildResult, error) {
			buildCalls++
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			if ref == "docker.io/library/debian:trixie-slim" {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			return client.ImageInspectResult{
				ID: "sha256:" + strings.Repeat("1", 64),
				Config: &dockerspec.DockerOCIImageConfig{
					Env: []string{"PATH=/usr/bin"},
					Labels: map[string]string{
						"org.agents-sandbox.dockerfile-id":          "stale-dockerfile-id",
						"org.agents-sandbox.identity.agent-version": "1.0.0",
						guestHelperLabel:                            guestHelperCapability,
					},
				},
			}, nil
		},
	})
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{
		Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	})

	registerCalled := false
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("preview must not prompt")
		return "", nil
	}
	opts := sandboxRunOptions(t, options.RunOptions{
		Agent:               "opencode2",
		ImageRebuild:        "background",
		RegisterMaintenance: func(string, func(context.Context, termio.Reporter) error) { registerCalled = true },
	})
	preview, err := PreviewSandbox(context.Background(), opts, &ui)
	if err != nil {
		t.Fatalf("PreviewSandbox: %v", err)
	}
	if !preview.BuildImage {
		t.Error("PreviewSandbox BuildImage = false, want the stale build decision reported")
	}
	if buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0 in preview", buildCalls)
	}
	if registerCalled {
		t.Error("preview registered background maintenance")
	}
	if len(ui.ConfirmCalls) != 0 {
		t.Errorf("preview confirmed prompts: %v", ui.ConfirmCalls)
	}
	if _, err := state.ReadPendingImage(
		state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"},
	); !errors.Is(
		err,
		state.ErrPendingImageNotFound,
	) {
		t.Errorf("preview wrote pending marker: %v", err)
	}
}

func TestPrepareSandboxDryRunVMBackgroundPolicyBuildsNowWithoutRegistration(t *testing.T) {
	fixture := installBackgroundImageFixture(t, options.RunOptions{Agent: "opencode2"})
	opts := options.RunOptions{
		Agent:        "opencode2",
		ImageRebuild: "background",
	}
	tasks := withBackgroundTaskCapture(&opts)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("--dry-run-vm must build now without prompting")
		return "", nil
	}

	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), true, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox (dry-run-vm): %v", err)
	}
	defer sess.Cleanup()
	if sess.Sandbox != nil {
		t.Error("dry-run-vm returned a sandbox handle")
	}
	if *fixture.buildCalls != 1 {
		t.Errorf("docker build calls = %d, want 1 (explicit now path)", *fixture.buildCalls)
	}
	if len(*tasks) != 0 {
		t.Errorf("registered background tasks = %d, want none under dry-run-vm", len(*tasks))
	}
	if _, err := state.ReadPendingImage(fixture.key); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("dry-run-vm wrote a pending marker: %v", err)
	}
}

func TestPrepareSandboxBackgroundTaskWaitsAfterSessionAndCancels(t *testing.T) {
	fixture := installBackgroundImageFixture(t, options.RunOptions{Agent: "opencode2"})
	buildStarted := make(chan struct{})
	fixture.dockerMock.ImageBuildFn = func(ctx context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
		close(buildStarted)
		<-ctx.Done()
		return client.ImageBuildResult{}, ctx.Err()
	}
	ui := termiotest.NewTestMock(t)
	group := maintenance.New(&ui)
	opts := options.RunOptions{
		Agent:               "opencode2",
		ImageRebuild:        "background",
		RegisterMaintenance: group.RegisterOutliving,
		StartMaintenance:    group.Start,
	}
	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if group.Started() {
		t.Fatal("maintenance group started during PrepareSandbox, want it started by the session")
	}
	// The session prepares, then starts maintenance and attaches; the task
	// continues past the attach until Drain cancels it.
	group.Start(context.Background())
	select {
	case <-buildStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("background task did not start after StartMaintenance")
	}
	drainCtx, cancelDrain := context.WithCancel(context.Background())
	cancelDrain()
	group.Drain(drainCtx)

	if !contains(joinStrings(ui.OutCalls), "background maintenance still running: image rebuild") {
		t.Errorf("OutCalls = %v, want the still-running notice", ui.OutCalls)
	}
	if !contains(joinStrings(ui.WarnCalls), "maintenance: image rebuild cancelled; kept current image") {
		t.Errorf("WarnCalls = %v, want the non-fatal cancellation warning", ui.WarnCalls)
	}
	if _, err := state.ReadPendingImage(fixture.key); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("cancelled background task left marker: %v", err)
	}
	if len(fixture.msbMock.LoadedImages) != 0 {
		t.Errorf("loaded images = %v, want none after a cancelled build", fixture.msbMock.LoadedImages)
	}
	if fixture.existing.DidDestroy() {
		t.Error("cancelled background task touched the running VM")
	}
}

func TestPrepareSandboxBackgroundRegistersWhenRecreateRequiredWithoutPrompt(t *testing.T) {
	fixture := installBackgroundImageFixture(t, options.RunOptions{Agent: "opencode2"})
	// An empty NetworkState counts as changed against the live VM, so the plan
	// on the current image requires a recreate; background applies it on the
	// current image this run.
	if err := seedHomeState(fixture.key, state.HomeState{
		HomeVolume:   "home-vol",
		ImageDigest:  fixture.oldDigest,
		AgentVersion: "1.0.0",
		AgentSource:  state.AgentSourceTool,
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	opts := options.RunOptions{
		Agent:        "opencode2",
		ImageRebuild: "background",
	}
	tasks := withBackgroundTaskCapture(&opts)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("configured background must not prompt for image disposition")
		return "", nil
	}
	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if *fixture.buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0 for a background rebuild", *fixture.buildCalls)
	}
	if len(*tasks) != 1 {
		t.Fatalf("registered background tasks = %d, want 1", len(*tasks))
	}
	if !fixture.existing.DidDestroy() {
		t.Error("existing VM was not recreated for the reconfig change")
	}
	created := createdProjectVMConfig(t, fixture.msbMock, vm.ProjectVMName(fixture.key))
	if created.Image != fixture.oldRef {
		t.Errorf("recreated VM image = %q, want current image %q", created.Image, fixture.oldRef)
	}
	if got := sess.ImageDigest; got != fixture.oldDigest {
		t.Errorf("session ImageDigest = %q, want current %q", got, fixture.oldDigest)
	}
}

func TestPrepareSandboxConfiguredImageRebuildReportsFinalOutcomeOnce(t *testing.T) {
	linesNamingKey := func(ui termiotest.Mock) []string {
		var lines []string
		for _, line := range ui.InfoCalls {
			if strings.Contains(line, viperconfig.KeyImageRebuild) {
				lines = append(lines, line)
			}
		}
		return lines
	}

	t.Run("configured background eligible reports background", func(t *testing.T) {
		fixture := installBackgroundImageFixture(t, options.RunOptions{Agent: "opencode2"})
		opts := options.RunOptions{
			Agent:        "opencode2",
			ImageRebuild: "background",
		}
		tasks := withBackgroundTaskCapture(&opts)
		ui := termiotest.NewTestMock(t)
		ui.IsInteractiveResult = true
		ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
			t.Fatal("configured background must not prompt")
			return "", nil
		}
		sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
		if err != nil {
			t.Fatalf("PrepareSandbox: %v", err)
		}
		defer sess.Cleanup()
		lines := linesNamingKey(ui)
		if len(lines) != 1 || !strings.Contains(lines[0], "image.rebuild: background") {
			t.Errorf("key info lines = %v, want one background line", lines)
		}
		if *fixture.buildCalls != 0 || len(*tasks) != 1 {
			t.Errorf("buildCalls=%d tasks=%d, want 0 and 1", *fixture.buildCalls, len(*tasks))
		}
	})

	t.Run("configured background without registrar reports final now", func(t *testing.T) {
		fixture := installBackgroundImageFixture(t, options.RunOptions{Agent: "opencode2"})
		opts := options.RunOptions{Agent: "opencode2", ImageRebuild: "background"}
		ui := termiotest.NewTestMock(t)
		ui.IsInteractiveResult = true
		ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
			t.Fatal("fallback must not prompt")
			return "", nil
		}
		sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
		if err != nil {
			t.Fatalf("PrepareSandbox: %v", err)
		}
		defer sess.Cleanup()
		lines := linesNamingKey(ui)
		if len(lines) != 1 || !strings.Contains(lines[0], "image.rebuild: now") ||
			strings.Contains(lines[0], "background") {
			t.Errorf("key info lines = %v, want one final now line", lines)
		}
		if *fixture.buildCalls != 1 {
			t.Errorf("buildCalls = %d, want 1 after fallback", *fixture.buildCalls)
		}
	})

	for _, answer := range []string{"background", "now"} {
		t.Run("ineligible configured "+answer+" reports final now once", func(t *testing.T) {
			fixture := installBackgroundImageFixture(t, options.RunOptions{Agent: "opencode2"})
			release, acquired, lockErr := state.TryAcquirePendingImageJobLock(fixture.key)
			if lockErr != nil || !acquired {
				t.Fatalf("AcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, lockErr)
			}
			defer release()
			opts := options.RunOptions{
				Agent:        "opencode2",
				ImageRebuild: answer,
			}
			tasks := withBackgroundTaskCapture(&opts)
			ui := termiotest.NewTestMock(t)
			ui.IsInteractiveResult = true
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
				t.Fatal("ineligible disposition must not prompt")
				return "", nil
			}
			sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
			if err != nil {
				t.Fatalf("PrepareSandbox: %v", err)
			}
			defer sess.Cleanup()
			lines := linesNamingKey(ui)
			if len(lines) != 1 || !strings.Contains(lines[0], "image.rebuild: now") ||
				strings.Contains(lines[0], "background") {
				t.Errorf("key info lines = %v, want one final now line", lines)
			}
			if *fixture.buildCalls != 1 || len(*tasks) != 0 {
				t.Errorf("buildCalls=%d tasks=%d, want 1 and 0", *fixture.buildCalls, len(*tasks))
			}
		})
	}
}

func TestPrepareSandboxFreshStateNowRecordsFinalImageDigest(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(newOriginClone(t))
	withMockAgentLatestVersion(t, "1.0.0")
	paths := configpaths.Get()
	desiredID, err := image.RunnerDockerfileID(paths, opencodeAgent(t), "1.0.0", options.DockerSetting{})
	require.NoError(t, err)

	slug := git.MustCheckoutSlug()
	key := state.Key{Slug: slug, Agent: "opencode2"}
	oldDigest := "sha256:" + strings.Repeat("1", 64)
	newDigest := "sha256:" + strings.Repeat("2", 64)
	newRef := naming.ContentImageRef(slug, "opencode2", strings.TrimPrefix(newDigest, "sha256:")[:16])
	built := false
	buildCalls := 0
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			buildCalls++
			built = true
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			if ref == "docker.io/library/debian:trixie-slim" {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			digest, dockerfileID := oldDigest, "stale-dockerfile-id"
			if built {
				digest, dockerfileID = newDigest, desiredID
			}
			return client.ImageInspectResult{
				ID: digest,
				Config: &dockerspec.DockerOCIImageConfig{
					Env: []string{"PATH=/usr/bin"},
					Labels: map[string]string{
						"org.agents-sandbox.dockerfile-id":          dockerfileID,
						"org.agents-sandbox.identity.agent-version": "1.0.0",
						guestHelperLabel:                            guestHelperCapability,
					},
				},
			}, nil
		},
	})

	created := &msbtest.MockSandbox{
		Name_:    vm.ProjectVMName(key),
		FSValue_: newPrepareTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	mock := &msbtest.MockMsbClient{
		ImageGetFn:     func(context.Context, string) error { return nil },
		CreatedSandbox: created,
	}
	msbtest.WithMsbMock(t, mock)

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if buildCalls != 1 {
		t.Fatalf("docker build calls = %d, want 1", buildCalls)
	}
	hs, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.ImageDigest != newDigest {
		t.Errorf("ImageDigest = %q, want final target %q (not the pre-build current image)", hs.ImageDigest, newDigest)
	}
	if hs.AgentVersion != "1.0.0" {
		t.Errorf("AgentVersion = %q, want 1.0.0", hs.AgentVersion)
	}
	createdVM := createdProjectVMConfig(t, mock, vm.ProjectVMName(key))
	if createdVM.Image != newRef {
		t.Errorf("project VM image = %q, want final target ref %q", createdVM.Image, newRef)
	}
	var prefillImages []string
	for _, call := range mock.CreatedSandboxCalls {
		if naming.ParseVMName(call.Name).Task {
			prefillImages = append(prefillImages, call.Spec.Image)
		}
	}
	if len(prefillImages) != 1 || prefillImages[0] != newRef {
		t.Errorf("home prefill images = %v, want the built target ref %q", prefillImages, newRef)
	}
	if got := sess.ImageDigest; got != newDigest {
		t.Errorf("session ImageDigest = %q, want %q", got, newDigest)
	}
}

func TestPrepareSandboxNoRebuildLogsSkippedBuildReasons(t *testing.T) {
	fixture := installBackgroundImageFixture(t, options.RunOptions{Agent: "opencode2"})
	opts := options.RunOptions{Agent: "opencode2", NoRebuild: true}
	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if *fixture.buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0 under --no-rebuild", *fixture.buildCalls)
	}
	info := joinStrings(ui.InfoCalls)
	if !contains(info, "despite changes (--no-rebuild):") {
		t.Errorf("InfoCalls = %v, want the --no-rebuild skipped-reasons notice", ui.InfoCalls)
	}
}

func TestPrepareSandboxFreshHomeUpgradeRebuildBuildsUpgradeTargetBeforePrefill(t *testing.T) {
	fixture := installFreshHomeStaleImageFixture(t, "2.0.0")
	withExistingAgentVersionValue(t, "1.0.0")
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	var prompt string
	ui.SelectFn = func(gotPrompt string, _ []termio.Choice, _ string) (string, error) {
		prompt = gotPrompt
		return "1", nil
	}

	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if !strings.Contains(prompt, "agent 1.0.0 → 2.0.0") {
		t.Errorf("prompt = %q, want the upgrade cause named", prompt)
	}
	if *fixture.buildCalls != 1 || *fixture.builtVersion != "2.0.0" {
		t.Errorf("build calls = %d, version = %q; want one 2.0.0 build",
			*fixture.buildCalls, *fixture.builtVersion)
	}
	if got := fixture.prefillImages(); !slices.Equal(got, []string{fixture.upgradeRef}) {
		t.Errorf("home prefill images = %v, want upgrade target %q", got, fixture.upgradeRef)
	}
	hs, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.ImageDigest != fixture.upgradeDigest || hs.AgentVersion != "2.0.0" {
		t.Errorf("HomeState digest/version = (%q, %q), want (%q, 2.0.0)",
			hs.ImageDigest, hs.AgentVersion, fixture.upgradeDigest)
	}
	if got := sess.ImageDigest; got != fixture.upgradeDigest {
		t.Errorf("session ImageDigest = %q, want upgrade target %q", got, fixture.upgradeDigest)
	}
}

func TestPrepareSandboxFreshHomeHonorsBackgroundDisposition(t *testing.T) {
	fixture := installFreshHomeStaleImageFixture(t, "1.0.0")
	opts := options.RunOptions{
		Agent:        "opencode2",
		ImageRebuild: "background",
	}
	tasks := withBackgroundTaskCapture(&opts)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("image.rebuild=background must not prompt")
		return "", nil
	}

	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if *fixture.buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0 for a deferred background rebuild", *fixture.buildCalls)
	}
	if len(*tasks) != 1 || (*tasks)[0].name != "image rebuild" {
		t.Fatalf("registered tasks = %+v, want one 'image rebuild' task", *tasks)
	}
	if got := fixture.prefillImages(); !slices.Equal(got, []string{fixture.oldRef}) {
		t.Errorf("home prefill images = %v, want kept current image %q", got, fixture.oldRef)
	}
	hs, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.ImageDigest != fixture.oldDigest {
		t.Errorf("HomeState ImageDigest = %q, want kept %q", hs.ImageDigest, fixture.oldDigest)
	}
	if got := sess.ImageDigest; got != fixture.oldDigest {
		t.Errorf("session ImageDigest = %q, want kept current %q", got, fixture.oldDigest)
	}
}

func TestPrepareSandboxFreshHomePreHelperImageRebuildsInsteadOfDeferring(t *testing.T) {
	fixture := installFreshHomeStaleImageFixture(t, "1.0.0", true)
	opts := options.RunOptions{
		Agent:        "opencode2",
		ImageRebuild: "background",
	}
	tasks := withBackgroundTaskCapture(&opts)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("image.rebuild=background must not prompt")
		return "", nil
	}

	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if *fixture.buildCalls != 1 || *fixture.builtVersion != "1.0.0" {
		t.Errorf("build calls = %d, version = %q; want one synchronous 1.0.0 build",
			*fixture.buildCalls, *fixture.builtVersion)
	}
	if len(*tasks) != 0 {
		t.Errorf("registered tasks = %+v, want no deferred rebuild for a pre-helper image", *tasks)
	}
	if got := fixture.prefillImages(); !slices.Equal(got, []string{fixture.currentRef}) {
		t.Errorf("home prefill images = %v, want rebuilt target %q", got, fixture.currentRef)
	}
	hs, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.ImageDigest != fixture.currentDigest {
		t.Errorf("HomeState ImageDigest = %q, want rebuilt %q", hs.ImageDigest, fixture.currentDigest)
	}
	if got := sess.ImageDigest; got != fixture.currentDigest {
		t.Errorf("session ImageDigest = %q, want rebuilt %q", got, fixture.currentDigest)
	}
	if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), "lacks the guest helper") {
		t.Errorf("VerboseCalls = %v, want the pre-helper rebuild reason", ui.VerboseCalls)
	}
}

func TestPrepareSandboxNoRebuildRejectsPreHelperImageBeforePrefill(t *testing.T) {
	fixture := installFreshHomeStaleImageFixture(t, "1.0.0", true)
	opts := options.RunOptions{Agent: "opencode2", NoRebuild: true}
	ui := termiotest.NewTestMock(t)

	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err == nil {
		if sess != nil {
			sess.Cleanup()
		}
		t.Fatal("PrepareSandbox succeeded on a pre-helper image with --no-rebuild")
	}
	if !strings.Contains(err.Error(), "--no-rebuild") || !strings.Contains(err.Error(), "guest helper") {
		t.Errorf("PrepareSandbox error = %v, want --no-rebuild and guest-helper guidance", err)
	}
	if *fixture.buildCalls != 0 {
		t.Errorf("docker build calls = %d, want none under --no-rebuild", *fixture.buildCalls)
	}
	if got := fixture.prefillImages(); len(got) != 0 {
		t.Errorf("home prefill images = %v, want none before the image is usable", got)
	}
}

func TestPrepareSandboxFreshHomeAskNowBuildsBeforePrefill(t *testing.T) {
	fixture := installFreshHomeStaleImageFixture(t, "1.0.0")
	opts := options.RunOptions{Agent: "opencode2", ImageRebuild: "ask"}
	withBackgroundTaskCapture(&opts)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	dispositionPrompted := false
	ui.SelectFn = func(prompt string, choices []termio.Choice, _ string) (string, error) {
		if !strings.Contains(prompt, "runner image needs a rebuild") {
			t.Fatalf("unexpected prompt %q", prompt)
		}
		dispositionPrompted = true
		for _, choice := range choices {
			if choice.Key == "2" && strings.Contains(choice.Label, "background") {
				return "1", nil
			}
		}
		t.Fatalf("image disposition choices = %+v, want a background choice", choices)
		return "", nil
	}

	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if !dispositionPrompted {
		t.Fatal("image disposition prompt was not shown")
	}
	if *fixture.buildCalls != 1 || *fixture.builtVersion != "1.0.0" {
		t.Errorf("build calls = %d, version = %q; want one current-version build",
			*fixture.buildCalls, *fixture.builtVersion)
	}
	if got := fixture.prefillImages(); !slices.Equal(got, []string{fixture.currentRef}) {
		t.Errorf("home prefill images = %v, want rebuilt target %q", got, fixture.currentRef)
	}
	hs, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.ImageDigest != fixture.currentDigest {
		t.Errorf("HomeState ImageDigest = %q, want rebuilt %q", hs.ImageDigest, fixture.currentDigest)
	}
	if got := sess.ImageDigest; got != fixture.currentDigest {
		t.Errorf("session ImageDigest = %q, want rebuilt %q", got, fixture.currentDigest)
	}
}

func TestPrepareSandboxFreshHomeMigrationPendingFailsBeforeBuild(t *testing.T) {
	fixture := installFreshHomeStaleImageFixture(t, "1.0.0")
	opts := sandboxRunOptions(t, options.RunOptions{
		Agent: "opencode2",
		Seams: options.Seams{
			RuntimeHomeMigrationOffer: func(context.Context, msb.Client, options.RuntimeHomeMigrationUI) error {
				return runtimemigration.ErrMigrationPending
			},
		},
	})
	ui := termiotest.NewTestMock(t)
	_, err := PrepareSandbox(context.Background(), opts, false, &ui)
	if !errors.Is(err, runtimemigration.ErrMigrationPending) {
		t.Fatalf("PrepareSandbox error = %v, want ErrMigrationPending", err)
	}
	if *fixture.buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0 when a home blocker aborts first", *fixture.buildCalls)
	}
	if len(fixture.prefillImages()) != 0 {
		t.Errorf("home prefill ran despite the pending migration: %v", fixture.prefillImages())
	}
	if _, readErr := state.ReadState(fixture.key); !errors.Is(readErr, state.ErrStateNotFound) {
		t.Errorf("ReadState after blocked prepare = %v, want ErrStateNotFound", readErr)
	}
}

func TestPrepareSandboxFreshHomeAssessmentFailureFailsBeforeBuild(t *testing.T) {
	fixture := installFreshHomeStaleImageFixture(t, "1.0.0")
	testutil.WriteFile(t, configpaths.Get().ProjectConfigDir(), "config.yaml",
		"home:\n  .tool/x:\n    source: 123\n")
	ui := termiotest.NewTestMock(t)
	if _, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		false,
		&ui,
	); err == nil {
		t.Fatal("PrepareSandbox succeeded despite the malformed home manifest")
	}
	if *fixture.buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0 when assessment aborts first", *fixture.buildCalls)
	}
	if len(fixture.prefillImages()) != 0 {
		t.Errorf("home prefill ran despite the assessment failure: %v", fixture.prefillImages())
	}
}

// upgradeBackgroundFixture is a project whose current runner image holds agent
// version 1.0.0 and whose running VM can be kept. Building moves the Docker tag
// to a 2.0.0 image so a background agent upgrade and its adoption are
// observable.
type upgradeBackgroundFixture struct {
	key          state.Key
	oldDigest    string
	newDigest    string
	newRef       string
	dockerMock   *dockertest.MockDockerClient
	msbMock      *msbtest.MockMsbClient
	existing     *msbtest.MockSandboxHandle
	buildCalls   *int
	connectCalls *int
}

func installUpgradeBackgroundFixture(t *testing.T) *upgradeBackgroundFixture {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(newOriginClone(t))
	withMockAgentLatestVersion(t, "2.0.0")

	paths := configpaths.Get()
	desiredCurrentID, err := image.RunnerDockerfileID(paths, opencodeAgent(t), "1.0.0", options.DockerSetting{})
	require.NoError(t, err)
	desiredUpgradeID, err := image.RunnerDockerfileID(paths, opencodeAgent(t), "2.0.0", options.DockerSetting{})
	require.NoError(t, err)

	slug := git.MustCheckoutSlug()
	key := state.Key{Slug: slug, Agent: "opencode2"}
	oldDigest := "sha256:" + strings.Repeat("1", 64)
	newDigest := "sha256:" + strings.Repeat("2", 64)
	oldRef := naming.ContentImageRef(slug, "opencode2", strings.TrimPrefix(oldDigest, "sha256:")[:16])
	newRef := naming.ContentImageRef(slug, "opencode2", strings.TrimPrefix(newDigest, "sha256:")[:16])

	const dockerfileIDLabel = "org.agents-sandbox.dockerfile-id"
	const agentVersionLabel = "org.agents-sandbox.identity.agent-version"
	oldLabels := map[string]string{
		dockerfileIDLabel: desiredCurrentID,
		agentVersionLabel: "1.0.0",
		guestHelperLabel:  guestHelperCapability,
	}
	newLabels := map[string]string{
		dockerfileIDLabel: desiredUpgradeID,
		agentVersionLabel: "2.0.0",
		guestHelperLabel:  guestHelperCapability,
	}
	var built atomic.Bool
	buildCalls := 0
	dockerMock := &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			buildCalls++
			built.Store(true)
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			if ref == "docker.io/library/debian:trixie-slim" {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			digest, labels := oldDigest, oldLabels
			if built.Load() {
				digest, labels = newDigest, newLabels
			}
			return client.ImageInspectResult{
				ID: digest,
				Config: &dockerspec.DockerOCIImageConfig{
					Env:    []string{"PATH=/usr/bin"},
					Labels: labels,
				},
			}, nil
		},
	}
	dockertest.WithDockerMock(t, dockerMock)

	origExisting := existingAgentVersion
	existingAgentVersion = func(context.Context, docker.Client, string, string) (string, bool) {
		if built.Load() {
			return "2.0.0", true
		}
		return "1.0.0", true
	}
	t.Cleanup(func() { existingAgentVersion = origExisting })

	running := installRunningProjectVM(t, key, oldRef)
	loadedRefs := map[string]bool{}
	msbMock := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, ref string) error {
			if loadedRefs[ref] {
				return nil
			}
			return errors.New("not cached: " + ref)
		},
		ImageLoadFn: func(_ context.Context, ref string, _ io.Reader) error {
			loadedRefs[ref] = true
			return nil
		},
		CreatedSandbox: running.created,
		Volumes:        []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbMock.GetSandboxFn = func(_ context.Context, _ string) (msb.SandboxHandle, error) {
		if running.existing.DidDestroy() {
			return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: vm.ProjectVMName(key)}
		}
		return running.existing, nil
	}
	msbtest.WithMsbMock(t, msbMock)

	seedRunnerImageHomeState(t, key, "home-vol", oldDigest, "1.0.0", options.RunOptions{Agent: "opencode2"})

	return &upgradeBackgroundFixture{
		key:          key,
		oldDigest:    oldDigest,
		newDigest:    newDigest,
		newRef:       newRef,
		dockerMock:   dockerMock,
		msbMock:      msbMock,
		existing:     running.existing,
		buildCalls:   &buildCalls,
		connectCalls: running.connectCalls,
	}
}

func TestPrepareSandboxUpgradeBackgroundChoice(t *testing.T) {
	fixture := installUpgradeBackgroundFixture(t)
	opts := options.RunOptions{
		Agent: "opencode2",
	}
	tasks := withBackgroundTaskCapture(&opts)
	var promptChoices []termio.Choice
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(prompt string, choices []termio.Choice, _ string) (string, error) {
		if !strings.Contains(prompt, "agent 1.0.0 → 2.0.0") {
			t.Fatalf("unexpected prompt %q", prompt)
		}
		promptChoices = choices
		return "2", nil
	}

	first, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("first PrepareSandbox: %v", err)
	}
	defer first.Cleanup()
	if !slices.ContainsFunc(promptChoices, func(c termio.Choice) bool { return c.Key == "2" }) {
		t.Errorf("dialog choices = %+v, want the background choice", promptChoices)
	}
	if *fixture.buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0 before the background task runs", *fixture.buildCalls)
	}
	if got := first.ImageDigest; got != fixture.oldDigest {
		t.Errorf("first session ImageDigest = %q, want current %q", got, fixture.oldDigest)
	}
	if len(*tasks) != 1 || (*tasks)[0].name != "image rebuild" {
		t.Fatalf("registered tasks = %+v, want one 'image rebuild' task", *tasks)
	}
	require.Contains(t, strings.Join(ui.VerboseCalls, "\n"), "rebuild deferred to background")
	hs, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.Offered("2.0.0") {
		t.Errorf("offered versions = %v, want no offered mark for a background rebuild", hs.OfferedVersions)
	}
	if hs.AgentVersion != "1.0.0" {
		t.Errorf("AgentVersion = %q, want current 1.0.0 for the running session", hs.AgentVersion)
	}
	if _, err := state.ReadPendingImage(fixture.key); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("pending marker before task = %v, want not found", err)
	}

	origLatest := agentLatestVersion
	agentLatestVersion = func(context.Context, agent.Agent) (string, error) {
		t.Error("background upgrade task resolved the latest version over the network")
		return "", errors.New("unexpected release lookup")
	}
	taskErr := (*tasks)[0].run(context.Background(), &termiotest.Mock{})
	agentLatestVersion = origLatest
	if taskErr != nil {
		t.Fatalf("background task: %v", taskErr)
	}
	if *fixture.buildCalls != 1 {
		t.Errorf("docker build calls after task = %d, want 1", *fixture.buildCalls)
	}
	if len(fixture.msbMock.LoadedImages) != 1 {
		t.Errorf("msb image loads after task = %d, want 1", len(fixture.msbMock.LoadedImages))
	}
	marker, err := state.ReadPendingImage(fixture.key)
	if err != nil {
		t.Fatalf("ReadPendingImage after task: %v", err)
	}
	if marker.Status != state.PendingImageStatusLoaded ||
		marker.AgentVersion != "2.0.0" || marker.Digest != fixture.newDigest || marker.Ref != fixture.newRef {
		t.Errorf("pending marker = %+v, want loaded 2.0.0 upgrade target", marker)
	}

	secondUI := termiotest.NewTestMock(t)
	secondUI.IsInteractiveResult = true
	secondUI.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("next start must not re-prompt for the background-built upgrade")
		return "", nil
	}
	second, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &secondUI)
	if err != nil {
		t.Fatalf("second PrepareSandbox: %v", err)
	}
	defer second.Cleanup()
	if got := second.ImageDigest; got != fixture.newDigest {
		t.Errorf("second session ImageDigest = %q, want adopted %q", got, fixture.newDigest)
	}
	if *fixture.buildCalls != 1 {
		t.Errorf("docker build calls after adoption = %d, want 1", *fixture.buildCalls)
	}
	if !fixture.existing.DidDestroy() {
		t.Error("existing VM was not recreated for the new image")
	}
	hsAfterAdoption, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState after adoption: %v", err)
	}
	if hsAfterAdoption.AgentVersion != "2.0.0" || hsAfterAdoption.ImageDigest != fixture.newDigest {
		t.Errorf("adopted HomeState = %+v, want 2.0.0 on %s", hsAfterAdoption, fixture.newDigest)
	}
	if hsAfterAdoption.Offered("2.0.0") {
		t.Errorf("offered versions = %v, want no offered mark", hsAfterAdoption.OfferedVersions)
	}
	if _, err := state.ReadPendingImage(fixture.key); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("pending marker after adoption = %v, want cleared", err)
	}
}

func TestPrepareSandboxUpgradeBackgroundPrepareFailureWritesNoOfferedMark(t *testing.T) {
	fixture := installUpgradeBackgroundFixture(t)
	fixture.existing.ConnectOrStartFn = func(context.Context) (msb.Sandbox, bool, error) {
		return nil, false, errors.New("connect boom")
	}
	opts := options.RunOptions{
		Agent: "opencode2",
	}
	tasks := withBackgroundTaskCapture(&opts)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		if !strings.Contains(prompt, "agent 1.0.0 → 2.0.0") {
			t.Fatalf("unexpected prompt %q", prompt)
		}
		return "2", nil
	}

	_, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err == nil || !strings.Contains(err.Error(), "connect boom") {
		t.Fatalf("PrepareSandbox error = %v, want the ensure-vm failure", err)
	}
	if len(*tasks) != 1 {
		t.Fatalf("registered tasks = %d, want the background job registered before the failure", len(*tasks))
	}
	hs, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.Offered("2.0.0") {
		t.Errorf("offered versions = %v, want no offered mark after prepare failed", hs.OfferedVersions)
	}
	if _, err := state.ReadPendingImage(fixture.key); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("pending marker after prepare failure = %v, want not found", err)
	}
	release, acquired, lockErr := state.TryAcquirePendingImageJobLock(fixture.key)
	if lockErr != nil || !acquired {
		t.Fatalf(
			"TryAcquirePendingImageJobLock after prepare failure = (acquired %v, %v), want released",
			acquired,
			lockErr,
		)
	}
	release()

	secondUI := termiotest.NewTestMock(t)
	secondUI.IsInteractiveResult = true
	secondUI.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Error("resolveBuildVersion must not prompt")
		return "", nil
	}
	again, err := resolveBuildVersion(
		context.Background(), docker.Get(), fixture.key,
		opencodeResolved(t), false, &secondUI, options.RunOptions{Agent: "opencode2"},
	)
	if err != nil {
		t.Fatalf("second resolveBuildVersion: %v", err)
	}
	if again.upgrade == nil || again.upgrade.target != "2.0.0" {
		t.Errorf("second resolveBuildVersion = %+v, want 2.0.0 offered again", again)
	}
}

func TestPrepareSandboxUpgradeBackgroundFallbackBuildsWhenTagDisappears(t *testing.T) {
	fixture := installUpgradeBackgroundFixture(t)
	origInspect := fixture.dockerMock.ImageInspectFn
	origBuild := fixture.dockerMock.ImageBuildFn
	var runnerInspects atomic.Int32
	var built atomic.Bool
	fixture.dockerMock.ImageInspectFn = func(
		ctx context.Context, ref string, opts ...client.ImageInspectOption,
	) (client.ImageInspectResult, error) {
		if ref == "docker.io/library/debian:trixie-slim" {
			return origInspect(ctx, ref, opts...)
		}
		if !built.Load() && runnerInspects.Add(1) > 1 {
			return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
		}
		return origInspect(ctx, ref, opts...)
	}
	fixture.dockerMock.ImageBuildFn = func(
		ctx context.Context, r io.Reader, opts client.ImageBuildOptions,
	) (client.ImageBuildResult, error) {
		result, err := origBuild(ctx, r, opts)
		if err == nil {
			built.Store(true)
		}
		return result, err
	}

	opts := options.RunOptions{Agent: "opencode2"}
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		if !strings.Contains(prompt, "agent 1.0.0 → 2.0.0") {
			t.Fatalf("unexpected prompt %q", prompt)
		}
		return "1", nil
	}

	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if *fixture.buildCalls != 1 {
		t.Errorf("docker build calls = %d, want 1 for the no-registrar fallback", *fixture.buildCalls)
	}
	if got := sess.ImageDigest; got != fixture.newDigest {
		t.Errorf("session ImageDigest = %q, want the synchronously built %q", got, fixture.newDigest)
	}
	hs, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.AgentVersion != "2.0.0" {
		t.Errorf("AgentVersion = %q, want the synchronously built 2.0.0", hs.AgentVersion)
	}
	if hs.Offered("2.0.0") {
		t.Errorf("OfferedVersions = %v, want no offered mark", hs.OfferedVersions)
	}
}

func TestPrepareSandboxUpgradeBackgroundEligibility(t *testing.T) {
	t.Run("accepted raise still offers background choice", upgradeBackgroundRaiseStillOffersBackgroundCase)
	t.Run("no registrar falls back to now", upgradeBackgroundNoRegistrarFallbackCase)
	t.Run("stopped VM offers background and registers it", upgradeBackgroundStoppedVMCase)
	t.Run("no-rebuild keeps current image and skips the upgrade check", upgradeBackgroundNoRebuildCase)
	t.Run("VM disappearing at disposition builds now when the user picks now", upgradeBackgroundVMGoneFallbackCase)
	t.Run("VM stopped during the dialog still registers background", upgradeBackgroundStoppedAtDispositionFallbackCase)
}

func upgradeBackgroundRaiseStillOffersBackgroundCase(t *testing.T) {
	t.Helper()
	t.Cleanup(hostfigures.OverrideTotalMemoryGiBForTest(func() int { return 16 }))
	withoutMemoryEnv(t)
	t.Setenv("AGENTS_SANDBOX_TMP_SIZE", "")
	fixture := installUpgradeBackgroundFixture(t)
	fixture.existing.Cfg.MemoryMiB = 4096
	fixture.existing.Cfg.MaxMemoryMiB = 4096
	fixture.existing.LogsResult = []msb.LogEntry{memoryRaiseLogEntry(time.Now().Add(-time.Hour))}

	opts := options.RunOptions{
		Agent:  "opencode2",
		Memory: "4G",
	}
	tasks := withBackgroundTaskCapture(&opts)
	var upgradeChoices []termio.Choice
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(prompt string, choices []termio.Choice, _ string) (string, error) {
		switch {
		case strings.Contains(prompt, "agent 1.0.0 → 2.0.0"):
			upgradeChoices = choices
			return "1", nil
		case strings.Contains(prompt, "runner image needs a rebuild"):
			t.Errorf("stale-only image disposition prompted alongside the upgrade dialog: %q", prompt)
			return "1", nil
		default:
			return "raise", nil
		}
	}
	ui.InputFn = func(string, string) (string, error) { return "8G", nil }

	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if !slices.ContainsFunc(upgradeChoices, func(c termio.Choice) bool { return c.Key == "2" }) {
		t.Errorf(
			"dialog choices = %+v, want the background choice even when reconfig requires recreate",
			upgradeChoices,
		)
	}
	if *fixture.buildCalls != 1 {
		t.Errorf("docker build calls = %d, want 1", *fixture.buildCalls)
	}
	if len(*tasks) != 0 {
		t.Errorf("registered background tasks = %d, want none", len(*tasks))
	}
	if got := sess.ImageDigest; got != fixture.newDigest {
		t.Errorf("session ImageDigest = %q, want the synchronously built %q", got, fixture.newDigest)
	}
	hs, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.AgentVersion != "2.0.0" {
		t.Errorf("AgentVersion = %q, want the synchronously built 2.0.0", hs.AgentVersion)
	}
	if hs.Offered("2.0.0") {
		t.Errorf("OfferedVersions = %v, want no offered mark", hs.OfferedVersions)
	}
}

func upgradeBackgroundNoRegistrarFallbackCase(t *testing.T) {
	t.Helper()
	fixture := installUpgradeBackgroundFixture(t)
	var choices []termio.Choice
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(prompt string, gotChoices []termio.Choice, _ string) (string, error) {
		if !strings.Contains(prompt, "agent 1.0.0 → 2.0.0") {
			t.Fatalf("unexpected prompt %q", prompt)
		}
		choices = gotChoices
		return "1", nil
	}

	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if slices.ContainsFunc(choices, func(c termio.Choice) bool {
		return strings.Contains(c.Label, "background")
	}) {
		t.Errorf("dialog choices = %+v, want no background choice without a registrar", choices)
	}
	if *fixture.buildCalls != 1 {
		t.Errorf("docker build calls = %d, want 1 (fallback to now without a registrar)", *fixture.buildCalls)
	}
	if got := sess.ImageDigest; got != fixture.newDigest {
		t.Errorf("session ImageDigest = %q, want built %q", got, fixture.newDigest)
	}
	hs, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.AgentVersion != "2.0.0" {
		t.Errorf("AgentVersion = %q, want 2.0.0", hs.AgentVersion)
	}
	if _, err := state.ReadPendingImage(fixture.key); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("pending marker after now fallback = %v, want not found", err)
	}
}

func upgradeBackgroundStoppedVMCase(t *testing.T) {
	t.Helper()
	fixture := installUpgradeBackgroundFixture(t)
	fixture.existing.Status_ = msb.SandboxStatusStopped
	fixture.existing.StartSb = fixture.existing.ConnectSb
	opts := options.RunOptions{
		Agent: "opencode2",
	}
	tasks := withBackgroundTaskCapture(&opts)
	var upgradeChoices []termio.Choice
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(prompt string, choices []termio.Choice, _ string) (string, error) {
		if !strings.Contains(prompt, "agent 1.0.0 → 2.0.0") {
			t.Fatalf("unexpected prompt %q", prompt)
		}
		upgradeChoices = choices
		return "2", nil
	}

	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if !slices.ContainsFunc(upgradeChoices, func(c termio.Choice) bool { return c.Key == "2" }) {
		t.Errorf("dialog choices = %+v, want the background choice for a stopped VM", upgradeChoices)
	}
	if *fixture.buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0 for a background rebuild", *fixture.buildCalls)
	}
	if len(*tasks) != 1 {
		t.Errorf("registered background tasks = %d, want 1", len(*tasks))
	}
	if got := sess.ImageDigest; got != fixture.oldDigest {
		t.Errorf("session ImageDigest = %q, want current %q", got, fixture.oldDigest)
	}
}

func upgradeBackgroundNoRebuildCase(t *testing.T) {
	t.Helper()
	fixture := installUpgradeBackgroundFixture(t)
	opts := options.RunOptions{
		Agent:     "opencode2",
		NoRebuild: true,
	}
	tasks := withBackgroundTaskCapture(&opts)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("--no-rebuild must not prompt for the skipped upgrade check")
		return "", nil
	}

	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if *fixture.buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0", *fixture.buildCalls)
	}
	if len(*tasks) != 0 {
		t.Errorf("registered background tasks = %d, want none", len(*tasks))
	}
	if got := sess.ImageDigest; got != fixture.oldDigest {
		t.Errorf("session ImageDigest = %q, want current %q", got, fixture.oldDigest)
	}
	hs, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.AgentVersion != "1.0.0" || hs.Offered("2.0.0") {
		t.Errorf("HomeState = %+v, want current 1.0.0 with no offered version", hs)
	}
}

func upgradeBackgroundVMGoneFallbackCase(t *testing.T) {
	t.Helper()
	fixture := installUpgradeBackgroundFixture(t)
	origGet := fixture.msbMock.GetSandboxFn
	lookups := 0
	fixture.msbMock.GetSandboxFn = func(ctx context.Context, name string) (msb.SandboxHandle, error) {
		lookups++
		if lookups == 1 {
			return origGet(ctx, name)
		}
		return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: name}
	}
	opts := options.RunOptions{
		Agent: "opencode2",
	}
	tasks := withBackgroundTaskCapture(&opts)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		if !strings.Contains(prompt, "agent 1.0.0 → 2.0.0") {
			t.Fatalf("unexpected prompt %q", prompt)
		}
		return "1", nil
	}
	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if *fixture.buildCalls != 1 {
		t.Errorf("docker build calls = %d, want 1", *fixture.buildCalls)
	}
	if len(*tasks) != 0 {
		t.Errorf("registered background tasks = %d, want none", len(*tasks))
	}
	if got := sess.ImageDigest; got != fixture.newDigest {
		t.Errorf("session ImageDigest = %q, want built %q", got, fixture.newDigest)
	}
	hs, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.AgentVersion != "2.0.0" {
		t.Errorf("AgentVersion = %q, want 2.0.0", hs.AgentVersion)
	}
}

func TestPrepareSandboxStaleAskWithoutRegistrarBuildsNowWithoutPromptOrRemember(t *testing.T) {
	fixture := installBackgroundImageFixture(t, options.RunOptions{Agent: "opencode2"})
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.ConfirmResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("ask without a background registrar must fall back to now without prompting")
		return "", nil
	}
	opts := options.RunOptions{Agent: "opencode2", ImageRebuild: "ask"}
	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if *fixture.buildCalls != 1 {
		t.Errorf("docker build calls = %d, want 1 after ineligible ask fallback", *fixture.buildCalls)
	}
	if len(ui.ConfirmCalls) != 0 {
		t.Errorf("ConfirmCalls = %v, want no remember offer on the fallback", ui.ConfirmCalls)
	}
	if value, ok := viperconfig.SettingValue(configpaths.Get(), fixture.key.Slug, viperconfig.KeyImageRebuild); ok {
		t.Errorf("%s = %q, want nothing remembered after fallback", viperconfig.KeyImageRebuild, value)
	}
}

func TestPrepareSandboxReconcilesSupersededPendingImage(t *testing.T) {
	fixture := installBackgroundImageFixture(t, options.RunOptions{Agent: "opencode2"})
	if err := state.WritePendingImage(fixture.key, state.PendingImage{
		Status:          state.PendingImageStatusBuilt,
		SourceSignature: "old-source",
		Digest:          "sha256:old",
		Ref:             "old-ref",
		CreatedAt:       time.Now(),
	}); err != nil {
		t.Fatalf("WritePendingImage: %v", err)
	}
	ui := termiotest.NewTestMock(t)
	opts := options.RunOptions{Agent: "opencode2", ImageRebuild: "now"}
	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if _, err := state.ReadPendingImage(fixture.key); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("ReadPendingImage = %v, want superseded marker cleared", err)
	}
}

func TestPrepareSandboxClearsDeadBuildingMarkerWithoutTouchingOfferedVersions(t *testing.T) {
	fixture := installUpgradeBackgroundFixture(t)
	if err := state.WithHomeState(fixture.key, func(hs *state.HomeState, _ bool) (bool, error) {
		hs.OfferedVersions = []string{"2.0.0"}
		return true, nil
	}); err != nil {
		t.Fatalf("seed offered versions: %v", err)
	}
	desiredID, err := image.RunnerDockerfileID(
		configpaths.Get(), opencodeAgent(t), "1.0.0", options.DockerSetting{},
	)
	require.NoError(t, err)
	if err := state.WritePendingImage(fixture.key, state.PendingImage{
		Status:          state.PendingImageStatusBuilding,
		SourceSignature: desiredID,
		AgentVersion:    "2.0.0",
		CreatedAt:       time.Now(),
	}); err != nil {
		t.Fatalf("WritePendingImage: %v", err)
	}
	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if _, err := state.ReadPendingImage(fixture.key); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("ReadPendingImage = %v, want dead building marker cleared", err)
	}
	hs, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if !hs.Offered("2.0.0") {
		t.Errorf("OfferedVersions = %v, want offered version untouched", hs.OfferedVersions)
	}
	if *fixture.buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0", *fixture.buildCalls)
	}
}

func TestPrepareSandboxAssessmentFailureBeforeUpgradeDecisionWritesNoOfferedMark(t *testing.T) {
	fixture := installUpgradeBackgroundFixture(t)
	testutil.WriteFile(t, configpaths.Get().ProjectConfigDir(), configpaths.EnvSecretFileName,
		"TOKEN=value@user.example.com\n")
	opts := options.RunOptions{
		Agent: "opencode2",
		Network: network.Policy{
			Profiles:     []network.Profile{network.ProfileNone},
			InterceptTLS: network.InterceptOff,
		},
	}
	tasks := withBackgroundTaskCapture(&opts)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Error("assessment failure must abort before any dialog")
		return "", nil
	}
	_, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if !errors.Is(err, network.ErrInterceptOffWithSecrets) {
		t.Fatalf("PrepareSandbox error = %v, want ErrInterceptOffWithSecrets", err)
	}
	if want := "TOKEN from " + configpaths.Get().ProjectConfigDir(); !strings.Contains(err.Error(), want) {
		t.Errorf("PrepareSandbox error = %q, want it to contain %q", err, want)
	}
	if len(*tasks) != 0 {
		t.Errorf("registered tasks = %d, want none before disposition", len(*tasks))
	}
	hs, readErr := state.ReadState(fixture.key)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if hs.Offered("2.0.0") {
		t.Errorf("OfferedVersions = %v, want no offered mark", hs.OfferedVersions)
	}
	if _, err := state.ReadPendingImage(fixture.key); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("pending marker after failure = %v, want not found", err)
	}
}

func TestPrepareSandboxRecoversUnparsableStateAsFreshForImageAlignment(t *testing.T) {
	fixture := installBackgroundImageFixture(t, options.RunOptions{Agent: "opencode2"})
	statePath := filepath.Join(state.KeyDir(fixture.key), "state.yaml")
	if err := os.WriteFile(statePath, []byte("schema: 1\n{ corrupted: [\n"), 0o600); err != nil {
		t.Fatalf("write corrupt state: %v", err)
	}
	ui := termiotest.NewTestMock(t)
	opts := options.RunOptions{Agent: "opencode2", ImageRebuild: "now"}
	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if *fixture.buildCalls != 1 {
		t.Fatalf("docker build calls = %d, want 1", *fixture.buildCalls)
	}
	hs, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.ImageDigest != fixture.newDigest {
		t.Errorf("ImageDigest = %q, want fresh-state alignment to final target %q", hs.ImageDigest, fixture.newDigest)
	}
	warns := strings.Join(ui.WarnCalls, "\n")
	for _, unexpected := range []string{
		"could not update the home image digest",
		"could not persist the agent version",
	} {
		if strings.Contains(warns, unexpected) {
			t.Errorf("WarnCalls = %v, want no deferred fresh-home alignment warning %q", ui.WarnCalls, unexpected)
		}
	}
}

func TestPrepareSandboxRememberImageChoiceWritesUserConfig(t *testing.T) {
	t.Setenv("AGENTS_SANDBOX_IMAGE_REBUILD", "")
	fixture := installBackgroundImageFixture(t, options.RunOptions{Agent: "opencode2"})
	opts := options.RunOptions{
		Agent:        "opencode2",
		ImageRebuild: "ask",
	}
	withBackgroundTaskCapture(&opts)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.ConfirmResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "1", nil }
	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if len(ui.ConfirmCalls) != 1 {
		t.Errorf("ConfirmCalls = %v, want one remember offer", ui.ConfirmCalls)
	}
	if !strings.Contains(strings.Join(ui.InfoCalls, "\n"), "saved "+viperconfig.KeyImageRebuild+": now in ") {
		t.Errorf("InfoCalls = %v, want saved notice", ui.InfoCalls)
	}
	if *fixture.buildCalls != 1 {
		t.Errorf("docker build calls = %d, want 1", *fixture.buildCalls)
	}
}

func TestPrepareSandboxImagePromptFailureAborts(t *testing.T) {
	fixture := installBackgroundImageFixture(t, options.RunOptions{Agent: "opencode2"})
	opts := options.RunOptions{
		Agent:        "opencode2",
		ImageRebuild: "ask",
	}
	withBackgroundTaskCapture(&opts)
	promptErr := errors.New("prompt boom")
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "", promptErr }
	_, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if !errors.Is(err, promptErr) {
		t.Fatalf("PrepareSandbox error = %v, want %v", err, promptErr)
	}
	if *fixture.buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0 after prompt error", *fixture.buildCalls)
	}
}

func upgradeBackgroundStoppedAtDispositionFallbackCase(t *testing.T) {
	t.Helper()
	fixture := installUpgradeBackgroundFixture(t)
	opts := options.RunOptions{
		Agent: "opencode2",
	}
	tasks := withBackgroundTaskCapture(&opts)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		if !strings.Contains(prompt, "agent 1.0.0 → 2.0.0") {
			t.Fatalf("unexpected prompt %q", prompt)
		}
		fixture.existing.Status_ = msb.SandboxStatusStopped
		return "2", nil
	}
	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if *fixture.buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0 for a deferred background rebuild", *fixture.buildCalls)
	}
	if len(*tasks) != 1 {
		t.Errorf("registered background tasks = %d, want 1", len(*tasks))
	}
	if got := sess.ImageDigest; got != fixture.oldDigest {
		t.Errorf("session ImageDigest = %q, want current %q", got, fixture.oldDigest)
	}
}

func TestPrepareSandboxPolicyNowDoesNotOfferRemember(t *testing.T) {
	fixture := installBackgroundImageFixture(t, options.RunOptions{Agent: "opencode2"})
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.ConfirmResult = true
	opts := options.RunOptions{Agent: "opencode2", ImageRebuild: "now"}
	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if len(ui.ConfirmCalls) != 0 {
		t.Errorf("ConfirmCalls = %v, want no remember prompt for configured now", ui.ConfirmCalls)
	}
	if value, ok := viperconfig.SettingValue(configpaths.Get(), fixture.key.Slug, viperconfig.KeyImageRebuild); ok {
		t.Errorf("%s = %q, want nothing written for configured now", viperconfig.KeyImageRebuild, value)
	}
	if *fixture.buildCalls != 1 {
		t.Errorf("docker build calls = %d, want 1", *fixture.buildCalls)
	}
}

// liveFlowFingerprints computes the desired config fingerprints for a prepare
// flow test from the current host config paths and options, as ensureHomeStage
// does.
func liveFlowFingerprints(t *testing.T, opts options.RunOptions) state.Fingerprints {
	t.Helper()
	if opts.ConfigSlug == "" {
		opts.ConfigSlug = testConfigSlug
	}
	ui := termiotest.NewTestMock(t)
	_, fingerprints, err := loadEnvFingerprints(context.Background(), opts, opts.Mounts, &ui)
	if err != nil {
		t.Fatalf("loadEnvFingerprints: %v", err)
	}
	return fingerprints
}

// getSandboxSequence returns the supplied handles in order, then reports the
// sandbox absent so a fallback's post-destroy re-check sees a free name.
func getSandboxSequence(handles ...msb.SandboxHandle) func(context.Context, string) (msb.SandboxHandle, error) {
	next := 0
	return func(context.Context, string) (msb.SandboxHandle, error) {
		if next < len(handles) {
			handle := handles[next]
			next++
			return handle, nil
		}
		return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: "not found"}
	}
}

// liveFlowMountRuntimeDefaults mirrors the concrete defaults the runtime persists
// for mounts whose stat virtualization and host permissions were left unset.
func liveFlowMountRuntimeDefaults(readonly bool) msb.MountOptions {
	return msb.MountOptions{
		Readonly:           readonly,
		StatVirtualization: msb.StatVirtualizationStrict,
		HostPermissions:    msb.HostPermissionsPrivate,
	}
}

// liveFlowMounts builds the live mount map the launcher creates: the managed
// home, workspace and tmp mounts plus the extra configured bind mounts.
func liveFlowMounts(extra mounts.Mounts) map[string]msb.MountConfig {
	configs := map[string]msb.MountConfig{
		mounts.VMHomeDir:          msb.Mount.Named("home-vol", liveFlowMountRuntimeDefaults(false)),
		mounts.WorkspaceMountPath: msb.Mount.Bind("/host/repo", liveFlowMountRuntimeDefaults(false)),
		mounts.TmpMountPath:       msb.Mount.Tmpfs(msb.TmpfsOptions{}),
	}
	for target, extraMount := range extra {
		configs[target] = msb.Mount.Bind(
			extraMount.Source,
			liveFlowMountRuntimeDefaults(extraMount.Readonly),
		)
	}
	return configs
}

// prepareLiveFixture builds the common config paths, image stub, fingerprints,
// seeded home state, mock client, and PrepareSandbox launch for the live-modify
// flow tests.
type prepareLiveFixture struct {
	key          state.Key
	opts         options.RunOptions
	fingerprints state.Fingerprints
	seeded       state.HomeState
}

func newPrepareLiveFixture(
	t *testing.T,
	opts options.RunOptions,
	envFile string,
	imageEnv []string,
	startupHook bool,
	mutate func(*state.HomeState),
) *prepareLiveFixture {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(testutil.InitRepo(t))
	if envFile != "" {
		testutil.WriteFile(t, configpaths.Get().UserConfigDir(), configpaths.EnvFileName, envFile)
	}
	if startupHook {
		cp := configpaths.Get()
		testutil.WritePath(t, filepath.Join(cp.ProjectConfigDir(), "connect.sh"), "#!/bin/sh\necho hook\n")
		testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml",
			"home:\n"+
				"  .vpn/connect.sh:\n"+
				"    source: connect.sh\n"+
				"    hook: startup\n"+
				"    root: true\n")
	}
	stubPrepareSandboxImageWithEnv(t, "sha256:abc123", imageEnv)
	k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	resolved := sandboxRunOptions(t, opts)
	fingerprints := liveFlowFingerprints(t, resolved)
	seeded := state.HomeState{
		HomeVolume:   "home-vol",
		ImageDigest:  "sha256:abc123",
		AgentVersion: "1.5.0",
		AgentSource:  state.AgentSourceTool,
		DockerSource: "docker.io/library/alpine:3.20",
		EnvState:     fingerprints.Env,
		SecretState:  fingerprints.Secret,
		NetworkState: fingerprints.Network,
		MountState:   fingerprints.Mount,
	}
	if mutate != nil {
		mutate(&seeded)
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	return &prepareLiveFixture{
		key:          k,
		opts:         resolved,
		fingerprints: fingerprints,
		seeded:       seeded,
	}
}

func (f *prepareLiveFixture) client(handles ...msb.SandboxHandle) *msbtest.MockMsbClient {
	return &msbtest.MockMsbClient{
		ImageGetFn:   func(context.Context, string) error { return nil },
		GetSandboxFn: getSandboxSequence(handles...),
		Volumes:      []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
}

func (f *prepareLiveFixture) prepare(t *testing.T, mock *msbtest.MockMsbClient) (*Session, *termiotest.Mock) {
	t.Helper()
	return f.prepareWithUI(t, mock, nil)
}

func (f *prepareLiveFixture) prepareWithUI(
	t *testing.T,
	mock *msbtest.MockMsbClient,
	configureUI func(*termiotest.Mock),
) (*Session, *termiotest.Mock) {
	t.Helper()
	msbtest.WithMsbMock(t, mock)
	ui := termiotest.NewTestMock(t)
	if configureUI != nil {
		configureUI(&ui)
	}
	sess, err := PrepareSandbox(context.Background(), f.opts, false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	if sess == nil {
		t.Fatal("expected a non-nil session")
	}
	t.Cleanup(sess.Cleanup)
	return sess, &ui
}

// TestPrepareSandboxLiveEnvModifyUpdatesRunningVM pins the end-to-end env-only
// live path: a running VM receives a NoRestart Modify with only the env diff
// (image ENV winning over host env), no destroy/create occurs, the daemon is
// force-restarted, and only EnvState changes in state.yaml.
func TestPrepareSandboxLiveEnvModifyUpdatesRunningVM(t *testing.T) {
	f := newPrepareLiveFixture(
		t,
		options.RunOptions{Agent: "opencode2"},
		"HOST_ENV=new\nIMAGE_DEFINED=host-loses\n",
		[]string{"PATH=/usr/bin", "IMAGE_DEFINED=from-image"},
		false,
		func(hs *state.HomeState) {
			hs.EnvState = state.EnvState{
				Hash:    "old-env",
				Entries: []string{"GONE", "HOST_ENV", "IMAGE_DEFINED", "PATH"},
			}
			hs.OfferedVersions = []string{"1.0.0"}
		},
	)

	name := vm.ProjectVMName(f.key)
	existing := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-live-env",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: newPrepareTestFS(nil)},
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   name,
		ID_:     "vm-live-env",
		Status_: msb.SandboxStatusRunning,
		Env: map[string]string{
			"GONE": "x", "HOST_ENV": "old", "IMAGE_DEFINED": "from-image", "PATH": "/usr/bin",
		},
	}
	daemonCalls := &[]msbtest.MockDetachedCall{}
	wantSB := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          newPrepareTestFS(nil),
		ExecDetachedCalls: daemonCalls,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	post := &msbtest.MockSandboxHandle{
		Name_:   name,
		ID_:     "vm-live-env",
		Status_: msb.SandboxStatusRunning,
		Env: map[string]string{
			"HOST_ENV": "new", "IMAGE_DEFINED": "from-image", "PATH": "/usr/bin",
		},
		ConnectSb: wantSB,
	}
	mock := f.client(existing, pre, post)
	_, ui := f.prepare(t, mock)

	if len(mock.CreatedSandboxes) != 0 {
		t.Errorf("created sandboxes = %v, want none", mock.CreatedSandboxes)
	}
	if existing.DidDestroy() || pre.DidDestroy() {
		t.Error("the live env modify destroyed the existing VM")
	}
	if len(pre.ModifiedOptions) != 1 {
		t.Fatalf("Modify calls = %+v, want one", pre.ModifiedOptions)
	}
	modify := pre.ModifiedOptions[0]
	if modify.Policy != msb.ModificationPolicyNoRestart {
		t.Errorf("Modify policy = %q, want %q", modify.Policy, msb.ModificationPolicyNoRestart)
	}
	if want := map[string]string{"HOST_ENV": "new"}; !reflect.DeepEqual(modify.Env, want) {
		t.Errorf("Modify Env = %v, want %v (image-defined keys preserved and unchanged keys omitted)", modify.Env, want)
	}
	if diff := cmp.Diff([]string{"GONE"}, modify.EnvRemove); diff != "" {
		t.Errorf("Modify EnvRemove = %v, want %v (-want +got):\n%s", modify.EnvRemove, []string{"GONE"}, diff)
	}
	if len(*daemonCalls) != 1 {
		t.Fatalf("daemon launches = %d, want one force-restart launch", len(*daemonCalls))
	}
	assertDetachedHelperLaunch(t, *daemonCalls, opencodeProvider(t).DaemonCommand(false).Binary)
	if !contains(joinStrings(ui.InfoCalls), "serve restarting") {
		t.Errorf("infos = %v, want the daemon restart notice", ui.InfoCalls)
	}
	got, err := state.ReadState(f.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := f.seeded
	want.EnvState = f.fingerprints.Env
	if diff := cmp.Diff(want, *got); diff != "" {
		t.Errorf(
			"state = %+v, want only EnvState updated to %+v and pending record cleared (-want +got):\n%s",
			*got,
			want,
			diff,
		)
	}
}

// TestPrepareSandboxLiveEnvModifyAbortsWhenStateChangesBeforeLock pins the
// TOCTOU guard between planning and the exclusive live-apply lock: when another
// launch commits a newer env fingerprint before this launch takes the lock, the
// live env modify fails closed without minting a pending record, changing the
// VM, or overwriting the newer EnvState.
func TestPrepareSandboxLiveEnvModifyAbortsWhenStateChangesBeforeLock(t *testing.T) {
	f := newPrepareLiveFixture(
		t,
		options.RunOptions{Agent: "opencode2"},
		"HOST_ENV=new\nIMAGE_DEFINED=host-loses\n",
		[]string{"PATH=/usr/bin", "IMAGE_DEFINED=from-image"},
		false,
		func(hs *state.HomeState) {
			hs.EnvState = state.EnvState{
				Hash:    "old-env",
				Entries: []string{"GONE", "HOST_ENV", "IMAGE_DEFINED", "PATH"},
			}
		},
	)
	newer := state.EnvState{
		Hash:    "newer-env-from-other-launch",
		Entries: []string{"HOST_ENV", "OTHER_LAUNCH"},
	}
	name := vm.ProjectVMName(f.key)
	existing := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-live-env",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: newPrepareTestFS(nil)},
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   name,
		ID_:     "vm-live-env",
		Status_: msb.SandboxStatusRunning,
		Env: map[string]string{
			"GONE": "x", "HOST_ENV": "old", "IMAGE_DEFINED": "from-image", "PATH": "/usr/bin",
		},
	}
	daemonCalls := &[]msbtest.MockDetachedCall{}
	wantSB := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          newPrepareTestFS(nil),
		ExecDetachedCalls: daemonCalls,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	post := &msbtest.MockSandboxHandle{
		Name_:   name,
		ID_:     "vm-live-env",
		Status_: msb.SandboxStatusRunning,
		Env: map[string]string{
			"HOST_ENV": "new", "IMAGE_DEFINED": "from-image", "PATH": "/usr/bin",
		},
		ConnectSb: wantSB,
	}
	var commitErr error
	f.opts.Seams.ProjectVMLock = func(options.ProjectVMKey) (func(), error) {
		commitErr = state.WithHomeState(f.key, func(cur *state.HomeState, exists bool) (bool, error) {
			if !exists {
				return false, nil
			}
			cur.EnvState = newer
			cur.PendingLiveModify = nil
			return true, nil
		})
		return func() {}, nil
	}
	mock := f.client(existing, pre, post)
	msbtest.WithMsbMock(t, mock)
	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(context.Background(), f.opts, false, &ui)
	if err == nil {
		if sess != nil {
			sess.Cleanup()
		}
		t.Fatal("PrepareSandbox succeeded after the persisted state changed since planning, want a fail-closed error")
	}
	if commitErr != nil {
		t.Fatalf("simulated newer state commit: %v", commitErr)
	}
	if !strings.Contains(err.Error(), "changed since planning") {
		t.Errorf("error = %v, want it to name the stale planning state", err)
	}
	if len(pre.ModifiedOptions) != 0 {
		t.Errorf("Modify calls = %+v, want none after a state change since planning", pre.ModifiedOptions)
	}
	if len(mock.CreatedSandboxes) != 0 || existing.DidDestroy() || pre.DidDestroy() {
		t.Error("the stale live env modify recreated or destroyed the existing VM")
	}
	got, readErr := state.ReadState(f.key)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	want := f.seeded
	want.EnvState = newer
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("state = %+v, want the newer launch state %+v", *got, want)
	}
}

// TestPrepareSandboxLiveMountModifyRestartsRunningVM pins the end-to-end
// mount-only live path: a running VM receives a Restart Modify with only the
// extra-mount patch, no destroy/create occurs, the booted VM runs startup
// hooks and daemon setup, and only MountState changes in state.yaml.
func TestPrepareSandboxLiveMountModifyRestartsRunningVM(t *testing.T) {
	oldSource := t.TempDir()
	newSource := t.TempDir()
	addedSource := t.TempDir()
	removedSource := t.TempDir()
	desired := mounts.Mounts{
		"/data":  {Source: newSource},
		"/added": {Source: addedSource},
	}
	previous := mounts.Mounts{
		"/data":    {Source: oldSource},
		"/removed": {Source: removedSource},
	}

	var healthProbes []guest.HTTPRequest
	opts := options.RunOptions{Agent: "opencode2", Mounts: desired}
	opts.Seams.DaemonHealth = func(_ context.Context, _ msb.Sandbox, req guest.HTTPRequest) (string, int, error) {
		healthProbes = append(healthProbes, req)
		if agenttest.IsOpencode2DaemonHealthRequest(req) {
			return `{"healthy":true,"version":"test"}`, 0, nil
		}
		return "", 0, nil
	}
	f := newPrepareLiveFixture(t, opts, "", nil, true, func(hs *state.HomeState) {
		hs.MountState = state.BuildMountState(previous)
	})

	name := vm.ProjectVMName(f.key)
	existing := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-live-mount",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: newPrepareTestFS(nil)},
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   name,
		ID_:     "vm-live-mount",
		Status_: msb.SandboxStatusRunning,
		Mounts:  liveFlowMounts(previous),
	}
	wantSB := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: newPrepareTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	post := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-live-mount",
		Status_:   msb.SandboxStatusRunning,
		Mounts:    liveFlowMounts(desired),
		ConnectSb: wantSB,
	}
	mock := f.client(existing, pre, post)
	_, _ = f.prepare(t, mock)

	if len(mock.CreatedSandboxes) != 0 {
		t.Errorf("created sandboxes = %v, want none", mock.CreatedSandboxes)
	}
	if existing.DidDestroy() || pre.DidDestroy() {
		t.Error("the live mount modify destroyed the existing VM")
	}
	if len(pre.ModifiedOptions) != 1 {
		t.Fatalf("Modify calls = %+v, want one", pre.ModifiedOptions)
	}
	modify := pre.ModifiedOptions[0]
	if modify.Policy != msb.ModificationPolicyRestart {
		t.Errorf("Modify policy = %q, want %q", modify.Policy, msb.ModificationPolicyRestart)
	}
	wantMounts := map[string]msb.MountConfig{
		"/data":  msb.Mount.Bind(newSource, msb.MountOptions{}),
		"/added": msb.Mount.Bind(addedSource, msb.MountOptions{}),
	}
	if diff := cmp.Diff(wantMounts, modify.Mounts); diff != "" {
		t.Errorf("Modify Mounts = %+v, want %+v (-want +got):\n%s", modify.Mounts, wantMounts, diff)
	}
	if diff := cmp.Diff([]string{"/removed"}, modify.MountsRemove); diff != "" {
		t.Errorf("Modify MountsRemove = %v, want %v (-want +got):\n%s", modify.MountsRemove, []string{"/removed"}, diff)
	}
	if wantSB.ExecStreamUser != "root" || wantSB.ExecStreamCmd != "/home/dev/.vpn/connect.sh" {
		t.Errorf(
			"startup hook ran as %q via %q, want root via /home/dev/.vpn/connect.sh",
			wantSB.ExecStreamUser,
			wantSB.ExecStreamCmd,
		)
	}
	if !slices.ContainsFunc(healthProbes, agenttest.IsOpencode2DaemonHealthRequest) {
		t.Errorf("daemon health probes = %v, want daemon setup to run on the booted VM", healthProbes)
	}
	got, err := state.ReadState(f.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := f.seeded
	want.MountState = f.fingerprints.Mount
	if diff := cmp.Diff(want, *got); diff != "" {
		t.Errorf(
			"state = %+v, want only MountState updated to %+v and pending record cleared (-want +got):\n%s",
			*got,
			want,
			diff,
		)
	}
}

// TestPrepareSandboxMixedEnvAndMountChangesRecreateVM pins that a mixed env and
// mount change keeps the recreate path and persists all desired fingerprints on
// VM creation.
func TestPrepareSandboxMixedEnvAndMountChangesRecreateVM(t *testing.T) {
	oldSource := t.TempDir()
	newSource := t.TempDir()
	desired := mounts.Mounts{"/data": {Source: newSource}}
	previous := mounts.Mounts{"/data": {Source: oldSource}}

	f := newPrepareLiveFixture(
		t,
		options.RunOptions{Agent: "opencode2", Mounts: desired},
		"HOST_ENV=new\n",
		nil,
		false,
		func(hs *state.HomeState) {
			hs.EnvState = state.EnvState{Hash: "old-env", Entries: []string{"HOST_ENV"}}
			hs.MountState = state.BuildMountState(previous)
			hs.PendingLiveModify = &state.PendingLiveModifyState{
				Kind: state.PendingLiveModifyMount, Token: "stale-mount-token",
			}
		},
	)

	name := vm.ProjectVMName(f.key)
	existing := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-mixed",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: newPrepareTestFS(nil)},
	}
	createdSb := &msbtest.MockSandbox{
		Name_:    name,
		FSValue_: newPrepareTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	mock := f.client()
	mock.CreatedSandbox = createdSb
	mock.GetSandboxFn = func(_ context.Context, _ string) (msb.SandboxHandle, error) {
		if existing.DidDestroy() {
			return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: name}
		}
		return existing, nil
	}
	_, ui := f.prepare(t, mock)

	if !existing.DidDestroy() {
		t.Error("expected the mixed env+mount change to destroy the existing VM")
	}
	if len(mock.CreatedSandboxes) != 1 {
		t.Fatalf("expected the VM to be recreated once, got %d creations", len(mock.CreatedSandboxes))
	}
	if len(existing.ModifiedOptions) != 0 {
		t.Errorf("Modify calls = %+v, want none on the recreate path", existing.ModifiedOptions)
	}
	if !contains(joinStrings(ui.WarnCalls), "rebuilding the project VM") {
		t.Errorf("warnings = %v, want the recreate warning", ui.WarnCalls)
	}
	createdSpec := createdProjectVMConfig(t, mock, name)
	if got := createdSpec.Env["HOST_ENV"]; got != "new" {
		t.Errorf("created VM env HOST_ENV = %q, want new", got)
	}
	if got := createdSpec.Mounts["/data"].Bind; got != newSource {
		t.Errorf("created VM /data bind = %q, want %q", got, newSource)
	}
	got, err := state.ReadState(f.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := f.seeded
	want.EnvState = f.fingerprints.Env
	want.SecretState = f.fingerprints.Secret
	want.NetworkState = f.fingerprints.Network
	want.MountState = f.fingerprints.Mount
	want.PendingLiveModify = nil
	if diff := cmp.Diff(want, *got); diff != "" {
		t.Errorf(
			"state = %+v, want all desired fingerprints persisted and pending record cleared: %+v (-want +got):\n%s",
			*got,
			want,
			diff,
		)
	}
}

// TestPrepareSandboxFailedLiveEnvModifyFallsBackToRecreate pins that an
// unattended live env modify failure falls back to recreating the VM and
// persists all desired fingerprints on the created VM.
func TestPrepareSandboxFailedLiveEnvModifyFallsBackToRecreate(t *testing.T) {
	f := newPrepareLiveFixture(
		t,
		options.RunOptions{Agent: "opencode2"},
		"HOST_ENV=new\n",
		nil,
		false,
		func(hs *state.HomeState) {
			hs.EnvState = state.EnvState{Hash: "old-env", Entries: []string{"HOST_ENV"}}
		},
	)

	name := vm.ProjectVMName(f.key)
	existing := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-env-fallback",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: newPrepareTestFS(nil)},
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-env-fallback",
		Status_:   msb.SandboxStatusRunning,
		Env:       map[string]string{"HOST_ENV": "old"},
		ModifyErr: errors.New("modify failed"),
	}
	createdSb := &msbtest.MockSandbox{
		Name_:    name,
		FSValue_: newPrepareTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	mock := f.client(existing, pre)
	mock.CreatedSandbox = createdSb
	_, ui := f.prepare(t, mock)

	if !existing.DidDestroy() {
		t.Error("expected the failed live modify to destroy the existing VM for the fallback recreate")
	}
	if pre.DidDestroy() {
		t.Error("the freshly looked-up handle was destroyed; the held existing handle must be the one replaced")
	}
	if len(mock.CreatedSandboxes) != 1 {
		t.Fatalf("created sandboxes = %v, want one replacement", mock.CreatedSandboxes)
	}
	if len(pre.ModifiedOptions) != 1 {
		t.Errorf("Modify calls = %+v, want one failed attempt", pre.ModifiedOptions)
	}
	warnings := joinStrings(ui.WarnCalls)
	if !contains(warnings, "live env update failed") || !contains(warnings, "recreating the project VM") {
		t.Errorf("warnings = %v, want the live env failure and recreate fallback", ui.WarnCalls)
	}
	got, err := state.ReadState(f.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := f.seeded
	want.EnvState = f.fingerprints.Env
	want.SecretState = f.fingerprints.Secret
	want.NetworkState = f.fingerprints.Network
	want.MountState = f.fingerprints.Mount
	if diff := cmp.Diff(want, *got); diff != "" {
		t.Errorf(
			"state = %+v, want all desired fingerprints persisted after recreate: %+v (-want +got):\n%s",
			*got,
			want,
			diff,
		)
	}
}

// TestPrepareSandboxFailedFreshFingerprintWriteKeepsPendingRecordForSetup pins
// that when the fresh-VM fingerprint write fails after a fallback recreate, the
// in-memory pending record is kept so setup retries the completion commit.
func TestPrepareSandboxFailedFreshFingerprintWriteKeepsPendingRecordForSetup(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(testutil.InitRepo(t))
	testutil.WriteFile(t, configpaths.Get().UserConfigDir(), configpaths.EnvFileName, "HOST_ENV=new\n")
	stubPrepareSandboxImage(t)

	k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	opts := sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"})
	fingerprints := liveFlowFingerprints(t, opts)
	seeded := state.HomeState{
		HomeVolume:   "home-vol",
		ImageDigest:  "sha256:abc123",
		AgentVersion: "1.5.0",
		AgentSource:  state.AgentSourceTool,
		DockerSource: "docker.io/library/alpine:3.20",
		EnvState:     state.EnvState{Hash: "old-env", Entries: []string{"HOST_ENV"}},
		SecretState:  fingerprints.Secret,
		NetworkState: fingerprints.Network,
		MountState:   fingerprints.Mount,
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	name := vm.ProjectVMName(k)
	existing := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-fingerprint-fallback",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: newPrepareTestFS(nil)},
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-fingerprint-fallback",
		Status_:   msb.SandboxStatusRunning,
		Env:       map[string]string{"HOST_ENV": "old"},
		ModifyErr: errors.New("modify failed"),
	}
	createdSb := &msbtest.MockSandbox{
		Name_:    name,
		FSValue_: newPrepareTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	mock := &msbtest.MockMsbClient{
		ImageGetFn:     func(context.Context, string) error { return nil },
		CreatedSandbox: createdSb,
		GetSandboxFn:   getSandboxSequence(existing, pre),
		Volumes:        []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbtest.WithMsbMock(t, mock)

	fingerprintWriteAttempts := 0
	restoreWrites := state.OverrideStateWriteForTest(func(path string, data []byte) error {
		if strings.Contains(string(data), fingerprints.Env.Hash) {
			fingerprintWriteAttempts++
			if fingerprintWriteAttempts == 1 {
				return errors.New("fingerprint save failed")
			}
		}
		return atomicwrite.WriteFile(path, data)
	})
	defer restoreWrites()

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(context.Background(), opts, false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()

	if len(mock.CreatedSandboxes) != 1 {
		t.Fatalf("created sandboxes = %v, want one replacement", mock.CreatedSandboxes)
	}
	if fingerprintWriteAttempts < 2 {
		t.Errorf(
			"fingerprint write attempts = %d, want the failed creation write then a retried completion",
			fingerprintWriteAttempts,
		)
	}
	warnings := joinStrings(ui.WarnCalls)
	if !contains(warnings, "persisting config fingerprints on VM creation") ||
		!contains(warnings, "fingerprint save failed") {
		t.Errorf("warnings = %v, want the fresh-fingerprint persistence failure warning", ui.WarnCalls)
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := seeded
	want.EnvState = fingerprints.Env
	want.SecretState = fingerprints.Secret
	want.NetworkState = fingerprints.Network
	want.MountState = fingerprints.Mount
	want.PendingLiveModify = nil
	if diff := cmp.Diff(want, *got); diff != "" {
		t.Errorf("state = %+v, want retried completion committing fingerprints %+v (-want +got):\n%s", *got, want, diff)
	}
}

// TestPrepareSandboxAttachedLiveEnvFailureDefersWithoutRestart pins the
// attached-client env failure path end to end: after the user chose "Restart
// server", a failed live env modify warns, clears the restart action so setup
// does not restart the daemon, writes no fingerprint, and leaves the VM alone.
func TestPrepareSandboxAttachedLiveEnvFailureDefersWithoutRestart(t *testing.T) {
	f := newPrepareLiveFixture(
		t,
		options.RunOptions{Agent: "opencode2"},
		"HOST_ENV=new\n",
		nil,
		false,
		func(hs *state.HomeState) {
			hs.EnvState = state.EnvState{Hash: "old-env", Entries: []string{"HOST_ENV"}}
			hs.DockerSource = ""
		},
	)
	release, err := state.AcquireClientLease(f.key)
	if err != nil {
		t.Fatalf("AcquireClientLease: %v", err)
	}
	defer release()

	name := vm.ProjectVMName(f.key)
	daemonCalls := &[]msbtest.MockDetachedCall{}
	wantSB := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          newPrepareTestFS(nil),
		ExecDetachedCalls: daemonCalls,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	existing := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-attached-env",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: wantSB,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-attached-env",
		Status_:   msb.SandboxStatusRunning,
		Env:       map[string]string{"HOST_ENV": "old"},
		ModifyErr: errors.New("modify failed"),
	}
	mock := f.client(existing, pre)

	prompted := false
	_, ui := f.prepareWithUI(t, mock, func(ui *termiotest.Mock) {
		ui.IsInteractiveResult = true
		ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
			if strings.Contains(prompt, "restarting the server") {
				prompted = true
				return "r", nil
			}
			return "k", nil
		}
	})

	if !prompted {
		t.Error("expected the attached-client server restart prompt")
	}
	if existing.DidDestroy() || pre.DidDestroy() {
		t.Error("an attached env modify failure must not destroy the existing VM")
	}
	if len(mock.CreatedSandboxes) != 0 {
		t.Errorf("created sandboxes = %v, want none", mock.CreatedSandboxes)
	}
	if len(pre.ModifiedOptions) != 1 {
		t.Errorf("Modify calls = %+v, want one failed attempt", pre.ModifiedOptions)
	}
	warnings := joinStrings(ui.WarnCalls)
	if !contains(warnings, "live env update failed") || !contains(warnings, "deferring the change") {
		t.Errorf("warnings = %v, want the live env failure and deferral", ui.WarnCalls)
	}
	if contains(warnings, "recreating the project VM") {
		t.Errorf("warnings = %v, must not recreate with fallback disabled", ui.WarnCalls)
	}
	if len(*daemonCalls) != 0 {
		t.Errorf("daemon launches = %+v, want none after deferral cleared the restart", *daemonCalls)
	}
	if contains(joinStrings(ui.InfoCalls), "serve restarting") {
		t.Errorf("infos = %v, must not report a daemon restart", ui.InfoCalls)
	}
	got, err := state.ReadState(f.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.PendingLiveModify == nil || got.PendingLiveModify.Kind != state.PendingLiveModifyEnv ||
		got.PendingLiveModify.Token == "" {
		t.Errorf(
			"state pending record = %+v, want a durable env record after deferred live modify",
			got.PendingLiveModify,
		)
	}
	want := f.seeded
	want.PendingLiveModify = got.PendingLiveModify
	if diff := cmp.Diff(want, *got); diff != "" {
		t.Errorf("state = %+v, want old fingerprints with durable env record %+v (-want +got):\n%s", *got, want, diff)
	}
}

// TestPrepareSandboxStaleLiveFingerprintRepairedWithoutModify pins that a
// stale stored fingerprint whose live VM config already matches skips the
// recreate and the live Modify, repairs only that fingerprint, and does not
// stop/start the VM.
func TestPrepareSandboxStaleLiveFingerprintRepairedWithoutModify(t *testing.T) {
	t.Run("env", func(t *testing.T) {
		f := newPrepareLiveFixture(
			t,
			options.RunOptions{Agent: "opencode2"},
			"HOST_ENV=new\n",
			nil,
			true,
			func(hs *state.HomeState) {
				hs.EnvState = state.EnvState{Hash: "old-env", Entries: []string{"HOST_ENV"}}
				hs.DockerSource = ""
			},
		)

		name := vm.ProjectVMName(f.key)
		existing := &msbtest.MockSandboxHandle{
			Name_:     name,
			ID_:       "vm-stale-env",
			Status_:   msb.SandboxStatusRunning,
			Cfg:       &msb.SandboxConfig{},
			ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: newConnectedPrepareTestFS()},
		}
		pre := &msbtest.MockSandboxHandle{
			Name_:   name,
			ID_:     "vm-stale-env",
			Status_: msb.SandboxStatusRunning,
			Env:     map[string]string{"HOST_ENV": "new"},
		}
		wantSB := &msbtest.MockSandbox{
			Name_:    "vm",
			FSValue_: newConnectedPrepareTestFS(),
			ShellOut: map[string]msb.ShellResult{
				dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
			},
		}
		post := &msbtest.MockSandboxHandle{
			Name_:     name,
			ID_:       "vm-stale-env",
			Status_:   msb.SandboxStatusRunning,
			Env:       map[string]string{"HOST_ENV": "new"},
			ConnectSb: wantSB,
		}
		mock := f.client(existing, pre, post)
		_, _ = f.prepare(t, mock)

		if len(pre.ModifiedOptions) != 0 {
			t.Errorf("Modify calls = %+v, want none when live env already matches", pre.ModifiedOptions)
		}
		if len(mock.CreatedSandboxes) != 0 || existing.DidDestroy() {
			t.Errorf("created %v, destroyed %v; want no recreate", mock.CreatedSandboxes, existing.DidDestroy())
		}
		if wantSB.ExecStreamCmd != "" {
			t.Errorf("startup hook ran (%q); want the running VM connected without a boot", wantSB.ExecStreamCmd)
		}
		got, err := state.ReadState(f.key)
		if err != nil {
			t.Fatalf("ReadState: %v", err)
		}
		want := f.seeded
		want.EnvState = f.fingerprints.Env
		if diff := cmp.Diff(want, *got); diff != "" {
			t.Errorf(
				"state = %+v, want the stale EnvState repaired to %+v and the rest preserved (-want +got):\n%s",
				*got,
				want,
				diff,
			)
		}
	})

	t.Run("mounts", func(t *testing.T) {
		source := t.TempDir()
		desired := mounts.Mounts{"/data": {Source: source}}
		previous := mounts.Mounts{"/data": {Source: "/host/old"}}
		f := newPrepareLiveFixture(
			t,
			options.RunOptions{Agent: "opencode2", Mounts: desired},
			"",
			nil,
			true,
			func(hs *state.HomeState) {
				hs.MountState = state.BuildMountState(previous)
				hs.DockerSource = ""
			},
		)

		name := vm.ProjectVMName(f.key)
		existing := &msbtest.MockSandboxHandle{
			Name_:     name,
			ID_:       "vm-stale-mount",
			Status_:   msb.SandboxStatusRunning,
			Cfg:       &msb.SandboxConfig{},
			ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: newConnectedPrepareTestFS()},
		}
		daemonCalls := &[]msbtest.MockDetachedCall{}
		wantSB := &msbtest.MockSandbox{
			Name_:             "vm",
			FSValue_:          newConnectedPrepareTestFS(),
			ExecDetachedCalls: daemonCalls,
			ShellOut: map[string]msb.ShellResult{
				dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
			},
		}
		pre := &msbtest.MockSandboxHandle{
			Name_:     name,
			ID_:       "vm-stale-mount",
			Status_:   msb.SandboxStatusRunning,
			Mounts:    liveFlowMounts(desired),
			ConnectSb: wantSB,
		}
		mock := f.client(existing, pre)
		_, ui := f.prepare(t, mock)

		if len(pre.ModifiedOptions) != 0 {
			t.Errorf("Modify calls = %+v, want none when live mounts already match", pre.ModifiedOptions)
		}
		if len(mock.CreatedSandboxes) != 0 || existing.DidDestroy() {
			t.Errorf("created %v, destroyed %v; want no recreate", mock.CreatedSandboxes, existing.DidDestroy())
		}
		if wantSB.ExecStreamCmd != "" {
			t.Errorf("startup hook ran (%q); want the running VM connected without a boot", wantSB.ExecStreamCmd)
		}
		if len(*daemonCalls) != 0 || contains(joinStrings(ui.InfoCalls), "serve restarting") {
			t.Errorf(
				"daemon launches = %+v, infos = %v; want no daemon restart",
				*daemonCalls,
				ui.InfoCalls,
			)
		}
		got, err := state.ReadState(f.key)
		if err != nil {
			t.Fatalf("ReadState: %v", err)
		}
		want := f.seeded
		want.MountState = f.fingerprints.Mount
		if diff := cmp.Diff(want, *got); diff != "" {
			t.Errorf(
				"state = %+v, want the stale MountState repaired to %+v and the rest preserved (-want +got):\n%s",
				*got,
				want,
				diff,
			)
		}
	})
}

// prepareVMForKeepAlive arranges a running mocked project VM so PrepareSandbox
// reaches setup-sandbox and returns a ready session.
func prepareVMForKeepAlive(t *testing.T, shellErr error) *msbtest.MockSandbox {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	stubPrepareSandboxImage(t)
	k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	connectSb := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: newPrepareTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
		ShellErr: shellErr,
	}
	sh := &msbtest.MockSandboxHandle{
		Name_:     vm.ProjectVMName(k),
		Status_:   msb.SandboxStatusRunning,
		ConnectSb: connectSb,
		Cfg:       &msb.SandboxConfig{},
	}
	mock := preparedImageMsbMock()
	mock.SetGotSandbox(sh)
	msbtest.WithMsbMock(t, mock)
	seedMatchingHomeState(t, k)
	return connectSb
}

// TestPrepareSandboxHoldsVMAliveUntilSessionRelease pins the startup keeper:
// PrepareSandbox starts it with the run's idle timeout once ensure-vm yields a
// VM, keeps it running through setup-sandbox and after returning, and releases
// it idempotently through Session.ReleaseStartupKeepAlive.
func TestPrepareSandboxHoldsVMAliveUntilSessionRelease(t *testing.T) {
	connectSb := prepareVMForKeepAlive(t, nil)
	var kept msb.SandboxActivity
	var gotIdleTimeout time.Duration
	stops := 0
	orig := startStartupKeepAlive
	startStartupKeepAlive = func(_ context.Context, sb msb.SandboxActivity, idleTimeout time.Duration) (func() error, error) {
		kept = sb
		gotIdleTimeout = idleTimeout
		return func() error {
			stops++
			return nil
		}, nil
	}
	t.Cleanup(func() { startStartupKeepAlive = orig })

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", IdleTimeout: 7 * time.Second}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()

	if kept != connectSb {
		t.Errorf("keepalive started for %v, want the project VM %v", kept, connectSb)
	}
	if gotIdleTimeout != 7*time.Second {
		t.Errorf("keepalive idle timeout = %v, want 7s", gotIdleTimeout)
	}
	if stops != 0 {
		t.Errorf("keepalive stops after prepare = %d, want 0 before session release", stops)
	}
	if err := sess.ReleaseStartupKeepAlive(); err != nil {
		t.Fatalf("ReleaseStartupKeepAlive: %v", err)
	}
	if stops != 1 {
		t.Errorf("keepalive stops after release = %d, want 1", stops)
	}
	if err := sess.ReleaseStartupKeepAlive(); err != nil {
		t.Fatalf("second ReleaseStartupKeepAlive: %v", err)
	}
	if stops != 1 {
		t.Errorf("keepalive stops after second release = %d, want 1", stops)
	}
}

// TestPrepareSandboxReportsStartupKeepAliveFailure pins that a failed keepalive
// start fails prepare with an error that names the held project VM and wraps
// the keeper's cause.
func TestPrepareSandboxReportsStartupKeepAliveFailure(t *testing.T) {
	prepareVMForKeepAlive(t, nil)
	boom := errors.New("first touch boom")
	orig := startStartupKeepAlive
	startStartupKeepAlive = func(context.Context, msb.SandboxActivity, time.Duration) (func() error, error) {
		return nil, boom
	}
	t.Cleanup(func() { startStartupKeepAlive = orig })

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		false,
		&ui,
	)
	if sess != nil {
		t.Fatalf("PrepareSandbox session = %v, want nil on keepalive failure", sess)
	}
	if !errors.Is(err, boom) {
		t.Errorf("PrepareSandbox error = %v, want it to wrap %v", err, boom)
	}
	wantName := vm.ProjectVMName(state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"})
	if want := `hold project VM "` + wantName + `" alive`; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("PrepareSandbox error = %v, want it to contain %q", err, want)
	}
}

// TestPrepareSandboxLogsKeepAliveStopErrorOnSetupFailure pins that a setup
// failure still stops the startup keeper and reports its last touch error at
// Verbose without masking the setup error.
func TestPrepareSandboxLogsKeepAliveStopErrorOnSetupFailure(t *testing.T) {
	prepareVMForKeepAlive(t, errors.New("shell boom"))
	stopBoom := errors.New("later touch boom")
	stops := 0
	orig := startStartupKeepAlive
	startStartupKeepAlive = func(context.Context, msb.SandboxActivity, time.Duration) (func() error, error) {
		return func() error {
			stops++
			return stopBoom
		}, nil
	}
	t.Cleanup(func() { startStartupKeepAlive = orig })

	ui := termiotest.NewTestMock(t)
	_, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		false,
		&ui,
	)
	if err == nil || !strings.Contains(err.Error(), "docker startup") {
		t.Fatalf("PrepareSandbox error = %v, want the setup failure", err)
	}
	if stops != 1 {
		t.Errorf("keepalive stops after failed prepare = %d, want 1", stops)
	}
	wantLog := "vm keepalive touch failed: " + stopBoom.Error()
	if !slices.ContainsFunc(ui.VerboseCalls, func(line string) bool {
		return strings.Contains(line, wantLog)
	}) {
		t.Errorf("verbose calls = %v, want a line containing %q", ui.VerboseCalls, wantLog)
	}
}

func TestBackgroundUpgradeFailureReoffersUpgrade(t *testing.T) {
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
	t.Run("successful build with failed load writes no offered mark", runBackgroundUpgradeLoadFailureCase)
}

func runBackgroundUpgradeFailureCase(t *testing.T, cancel bool) {
	t.Helper()
	fixture := installUpgradeBackgroundFixture(t)
	opts := options.RunOptions{
		Agent: "opencode2",
	}
	tasks := withBackgroundTaskCapture(&opts)
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		if !strings.Contains(prompt, "agent 1.0.0 → 2.0.0") {
			t.Fatalf("unexpected prompt %q", prompt)
		}
		return "2", nil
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
	if before.Offered("2.0.0") {
		t.Fatalf("offered versions before task = %v, want no offered mark", before.OfferedVersions)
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
		t.Errorf("offered versions = %v, want no offered mark after failure", after.OfferedVersions)
	}
	want := *before
	want.OfferedVersions = nil
	if diff := cmp.Diff(want, *after); diff != "" {
		t.Errorf("failed background task changed state:\n got %+v\nwant %+v (-want +got):\n%s", *after, want, diff)
	}
	if _, err := state.ReadPendingImage(fixture.key); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("pending marker after failed build = %v, want not found", err)
	}

	secondUI := &termiotest.Mock{IsInteractiveResult: true}
	secondUI.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Error("resolveBuildVersion must not prompt")
		return "", nil
	}
	again, err := resolveBuildVersion(
		context.Background(), docker.Get(), fixture.key,
		opencodeResolved(t), false, secondUI, options.RunOptions{Agent: "opencode2"},
	)
	if err != nil {
		t.Fatalf("second resolveBuildVersion: %v", err)
	}
	if again.upgrade == nil || again.upgrade.target != "2.0.0" {
		t.Errorf("second resolveBuildVersion = %+v, want 2.0.0 offered again", again)
	}
	if again.buildVersion != "1.0.0" {
		t.Errorf("second resolveBuildVersion = %+v, want current version kept", again)
	}
}

func runBackgroundUpgradeLoadFailureCase(t *testing.T) {
	t.Helper()
	fixture := installUpgradeBackgroundFixture(t)
	fixture.msbMock.ImageLoadFn = func(context.Context, string, io.Reader) error {
		return errors.New("load failed")
	}
	opts := options.RunOptions{
		Agent: "opencode2",
	}
	tasks := withBackgroundTaskCapture(&opts)
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		if !strings.Contains(prompt, "agent 1.0.0 → 2.0.0") {
			t.Fatalf("unexpected prompt %q", prompt)
		}
		return "2", nil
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
	if hs.Offered("2.0.0") {
		t.Errorf("offered versions = %v, want no offered mark", hs.OfferedVersions)
	}
	marker, err := state.ReadPendingImage(fixture.key)
	if err != nil {
		t.Fatalf("ReadPendingImage: %v", err)
	}
	if marker.Status != state.PendingImageStatusBuilt ||
		marker.AgentVersion != "2.0.0" {
		t.Errorf("pending marker = %+v, want built upgrade marker kept for lazy load", marker)
	}
}

func TestBackgroundUpgradeSuccessAdoptsOnNextStart(t *testing.T) {
	fixture := installUpgradeBackgroundFixture(t)
	opts := options.RunOptions{
		Agent: "opencode2",
	}
	tasks := withBackgroundTaskCapture(&opts)
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		if !strings.Contains(prompt, "agent 1.0.0 → 2.0.0") {
			t.Fatalf("unexpected prompt %q", prompt)
		}
		return "2", nil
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
	if hsAfterTask.Offered("2.0.0") {
		t.Errorf("offered versions after success = %v, want no offered mark", hsAfterTask.OfferedVersions)
	}
	if hsAfterTask.AgentVersion != "1.0.0" || hsAfterTask.ImageDigest != fixture.oldDigest {
		t.Errorf("background task changed HomeState to %+v, want current version/digest untouched", hsAfterTask)
	}
	marker, err := state.ReadPendingImage(fixture.key)
	if err != nil {
		t.Fatalf("ReadPendingImage after task: %v", err)
	}
	if marker.Status != state.PendingImageStatusLoaded ||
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
	if got := second.ImageDigest; got != fixture.newDigest {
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
	if hsAfterAdoption.Offered("2.0.0") {
		t.Errorf("offered versions = %v, want no offered mark", hsAfterAdoption.OfferedVersions)
	}
	if _, err := state.ReadPendingImage(fixture.key); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("pending marker after adoption = %v, want cleared", err)
	}
}

func TestPrepareSandboxSyncUpgradeFailureBeforeBuildWritesNoOfferedMark(t *testing.T) {
	fixture := installUpgradeBackgroundFixture(t)
	testutil.WriteFile(t, configpaths.Get().ProjectConfigDir(), configpaths.EnvSecretFileName,
		"TOKEN=value@user.example.com\n")
	opts := options.RunOptions{
		Agent: "opencode2",
		Network: network.Policy{
			Profiles:     []network.Profile{network.ProfileNone},
			InterceptTLS: network.InterceptOff,
		},
	}
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Error("assessment failure must abort before any dialog")
		return "", nil
	}
	_, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if !errors.Is(err, network.ErrInterceptOffWithSecrets) {
		t.Fatalf("PrepareSandbox error = %v, want ErrInterceptOffWithSecrets", err)
	}
	if *fixture.buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0", *fixture.buildCalls)
	}
	hs, readErr := state.ReadState(fixture.key)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if hs.Offered("2.0.0") {
		t.Errorf("OfferedVersions = %v, want no offered mark", hs.OfferedVersions)
	}
}

func TestPrepareSandboxSyncUpgradeBuiltBeforeLaterFailureLeavesNoOfferedMark(t *testing.T) {
	fixture := installUpgradeBackgroundFixture(t)
	fixture.msbMock.CreateSandboxFn = func(context.Context, string, msb.SandboxSpec) (msb.Sandbox, error) {
		return nil, errors.New("create boom")
	}
	opts := options.RunOptions{Agent: "opencode2"}
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		if !strings.Contains(prompt, "agent 1.0.0 → 2.0.0") {
			t.Fatalf("unexpected prompt %q", prompt)
		}
		return "1", nil
	}
	_, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err == nil || !strings.Contains(err.Error(), "create boom") {
		t.Fatalf("PrepareSandbox error = %v, want the ensure-vm failure", err)
	}
	if *fixture.buildCalls != 1 {
		t.Errorf("docker build calls = %d, want 1 successful target build", *fixture.buildCalls)
	}
	hs, readErr := state.ReadState(fixture.key)
	if readErr != nil {
		t.Fatalf("ReadState: %v", readErr)
	}
	if hs.Offered("2.0.0") {
		t.Errorf("OfferedVersions = %v, want no offered mark after acceptance", hs.OfferedVersions)
	}
	if _, err := state.ReadPendingImage(fixture.key); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("pending marker after prepare failure = %v, want not found", err)
	}
}

func TestPrepareSandboxUpgradePromptSuppressesConfiguredRebuildReport(t *testing.T) {
	fixture := installUpgradeBackgroundFixture(t)
	opts := options.RunOptions{
		Agent:        "opencode2",
		ImageRebuild: "background",
	}
	tasks := withBackgroundTaskCapture(&opts)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		if !strings.Contains(prompt, "agent 1.0.0 → 2.0.0") {
			t.Fatalf("unexpected prompt %q", prompt)
		}
		return "1", nil
	}
	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if *fixture.buildCalls != 1 {
		t.Errorf("docker build calls = %d, want 1", *fixture.buildCalls)
	}
	if len(*tasks) != 0 {
		t.Errorf("registered tasks = %d, want 0", len(*tasks))
	}
	for _, line := range ui.InfoCalls {
		if strings.Contains(line, viperconfig.KeyImageRebuild) {
			t.Errorf(
				"InfoCalls = %v, want no configured image.rebuild report when an upgrade prompt drove the choice",
				ui.InfoCalls,
			)
		}
	}
}

func TestPrepareSandboxForcedRebuildUpgradeDeclineRebuildsCurrentAndMarksOffered(t *testing.T) {
	fixture := installUpgradeBackgroundFixture(t)
	var builtVersion string
	origBuild := fixture.dockerMock.ImageBuildFn
	fixture.dockerMock.ImageBuildFn = func(ctx context.Context, r io.Reader, opts client.ImageBuildOptions) (client.ImageBuildResult, error) {
		if arg := opts.BuildArgs["OPENCODE2_VERSION"]; arg != nil {
			builtVersion = *arg
		}
		return origBuild(ctx, r, opts)
	}
	opts := options.RunOptions{Agent: "opencode2", Rebuild: true}
	tasks := withBackgroundTaskCapture(&opts)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	var keyLabels []string
	ui.SelectFn = func(prompt string, choices []termio.Choice, _ string) (string, error) {
		if !strings.Contains(prompt, "agent 1.0.0 → 2.0.0") {
			t.Fatalf("unexpected prompt %q", prompt)
		}
		for _, c := range choices {
			keyLabels = append(keyLabels, c.Key+":"+c.Label)
		}
		return "2", nil
	}
	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if len(keyLabels) != 2 {
		t.Fatalf("forced dialog choices = %v, want exactly two choices", keyLabels)
	}
	if *fixture.buildCalls != 1 || builtVersion != "1.0.0" {
		t.Errorf("build calls = %d, version = %q; want one current 1.0.0 build", *fixture.buildCalls, builtVersion)
	}
	if len(*tasks) != 0 {
		t.Errorf("registered tasks = %d, want 0", len(*tasks))
	}
	hs, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if !hs.Offered("2.0.0") {
		t.Errorf("offered versions = %v, want the declined 2.0.0 marked offered", hs.OfferedVersions)
	}
}

func TestPrepareSandboxExistingHomeDontOfferPersistsOfferedMark(t *testing.T) {
	fixture := installUpgradeBackgroundFixture(t)
	opts := options.RunOptions{Agent: "opencode2"}
	tasks := withBackgroundTaskCapture(&opts)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		if !strings.Contains(prompt, "agent 1.0.0 → 2.0.0") {
			t.Fatalf("unexpected prompt %q", prompt)
		}
		return "4", nil
	}
	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if *fixture.buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0 for a skipped dont-offer choice", *fixture.buildCalls)
	}
	if len(*tasks) != 0 {
		t.Errorf("registered tasks = %d, want 0", len(*tasks))
	}
	if got := sess.ImageDigest; got != fixture.oldDigest {
		t.Errorf("session ImageDigest = %q, want current %q", got, fixture.oldDigest)
	}
	hs, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if !hs.Offered("2.0.0") {
		t.Errorf("offered versions = %v, want 2.0.0 persisted after ensure-image/home settlement", hs.OfferedVersions)
	}
	if hs.AgentVersion != "1.0.0" {
		t.Errorf("AgentVersion = %q, want current 1.0.0", hs.AgentVersion)
	}
}

func TestPrepareSandboxSkipVMNeverWritesOfferedVersion(t *testing.T) {
	fixture := installUpgradeBackgroundFixture(t)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return "3", nil
	}
	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		true,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	hs, err := state.ReadState(fixture.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.Offered("2.0.0") {
		t.Errorf("offered versions = %v, want no offered mark written when skipVM", hs.OfferedVersions)
	}
}

// TestPrepareSandboxStaleMountFingerprintWithAgentConfigChangeRestartsDaemon
// pins the agent-config restart alongside a live mount decision: the live
// mounts already match (empty delta, no Modify), but the stale MountState and
// changed agent config still restart the daemon on the connected VM so the new
// config takes effect.
func TestPrepareSandboxStaleMountFingerprintWithAgentConfigChangeRestartsDaemon(t *testing.T) {
	source := t.TempDir()
	desired := mounts.Mounts{"/data": {Source: source}}
	previous := mounts.Mounts{"/data": {Source: "/host/old"}}
	var healthProbes []guest.HTTPRequest
	opts := options.RunOptions{Agent: "opencode2", Mounts: desired}
	opts.Seams.DaemonHealth = func(_ context.Context, _ msb.Sandbox, req guest.HTTPRequest) (string, int, error) {
		healthProbes = append(healthProbes, req)
		if agenttest.IsOpencode2DaemonHealthRequest(req) {
			return `{"healthy":true,"version":"test"}`, 0, nil
		}
		return "", 0, nil
	}
	f := newPrepareLiveFixture(t, opts, "", nil, false, func(hs *state.HomeState) {
		hs.MountState = state.BuildMountState(previous)
		hs.DockerSource = ""
	})
	cp := configpaths.Get()
	snippet := filepath.Join(
		configpathstest.CreateDir(filepath.Join(cp.UserConfigDir(), "opencode2")),
		"opencode-x.json5",
	)
	testutil.WritePath(t, snippet, `{"model":"new"}`)

	name := vm.ProjectVMName(f.key)
	oldFS := newPrepareTestFS(map[string][]byte{
		"/home/dev/.config/opencode/opencode.jsonc": []byte(`{"model":"old"}`),
	})
	existing := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-stale-agent",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: oldFS},
	}
	daemonCalls := &[]msbtest.MockDetachedCall{}
	wantSB := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          newPrepareTestFS(nil),
		ExecDetachedCalls: daemonCalls,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-stale-agent",
		Status_:   msb.SandboxStatusRunning,
		Mounts:    liveFlowMounts(desired),
		ConnectSb: wantSB,
	}
	mock := f.client(existing, pre)
	_, ui := f.prepare(t, mock)

	if len(pre.ModifiedOptions) != 0 {
		t.Errorf("Modify calls = %+v, want none when live mounts already match", pre.ModifiedOptions)
	}
	if len(mock.CreatedSandboxes) != 0 || existing.DidDestroy() {
		t.Errorf("created %v, destroyed %v; want no recreate", mock.CreatedSandboxes, existing.DidDestroy())
	}
	if len(*daemonCalls) != 1 {
		t.Fatalf("daemon launches = %+v, want one restart for the changed agent config", *daemonCalls)
	}
	if len(healthProbes) == 0 {
		t.Error("daemon health was never probed")
	}
	if !contains(joinStrings(ui.InfoCalls), "serve restarting") {
		t.Errorf("infos = %v, want the daemon restart notice", ui.InfoCalls)
	}
	got, err := state.ReadState(f.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := f.seeded
	want.MountState = f.fingerprints.Mount
	if diff := cmp.Diff(want, *got); diff != "" {
		t.Errorf(
			"state = %+v, want only MountState repaired to %+v and no pending live-modify record (-want +got):\n%s",
			*got,
			want,
			diff,
		)
	}
}

// TestPrepareSandboxPendingEnvRecordResumesLiveRestart pins that a persisted
// pending env record with current fingerprints reconciles through the normal
// live env path, runs the owed daemon restart even when the live env already
// matches, and commits the verified EnvState while clearing the record.
func TestPrepareSandboxPendingEnvRecordResumesLiveRestart(t *testing.T) {
	f := newPrepareLiveFixture(t, options.RunOptions{Agent: "opencode2"}, "HOST_ENV=new\n", nil, false,
		func(hs *state.HomeState) {
			hs.PendingLiveModify = &state.PendingLiveModifyState{
				Kind: state.PendingLiveModifyEnv, Token: "old-env-token",
			}
		},
	)

	daemonCalls := &[]msbtest.MockDetachedCall{}
	wantSB := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          newPrepareTestFS(nil),
		ExecDetachedCalls: daemonCalls,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	name := vm.ProjectVMName(f.key)
	existing := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-pending-env",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: wantSB,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   name,
		ID_:     "vm-pending-env",
		Status_: msb.SandboxStatusRunning,
		Env:     map[string]string{"HOST_ENV": "new"},
	}
	post := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-pending-env",
		Status_:   msb.SandboxStatusRunning,
		Env:       map[string]string{"HOST_ENV": "new"},
		ConnectSb: wantSB,
	}
	mock := f.client(existing, pre, post)
	_, _ = f.prepare(t, mock)

	if len(pre.ModifiedOptions) != 0 {
		t.Errorf("Modify calls = %+v, want none when live env already matches", pre.ModifiedOptions)
	}
	if len(mock.CreatedSandboxes) != 0 || existing.DidDestroy() {
		t.Errorf("created %v, destroyed %v; want no recreate", mock.CreatedSandboxes, existing.DidDestroy())
	}
	if len(*daemonCalls) != 1 {
		t.Fatalf("daemon launches = %+v, want one resumed daemon restart", *daemonCalls)
	}
	got, err := state.ReadState(f.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := f.seeded
	want.PendingLiveModify = nil
	if diff := cmp.Diff(want, *got); diff != "" {
		t.Errorf("state = %+v, want %+v after resumed restart cleared the record (-want +got):\n%s", *got, want, diff)
	}
}

// TestPrepareSandboxMountReconnectFailureLeavesPendingRecord pins that the
// pre-mutation mount record is durable before a Modify can restart the VM, and
// the verified MountState is not committed when reconnecting fails. A later
// launch with already-matching live mounts still runs boot setup, commits, and
// clears the record.
func TestPrepareSandboxMountReconnectFailureLeavesPendingRecord(t *testing.T) {
	oldSource := t.TempDir()
	newSource := t.TempDir()
	desired := mounts.Mounts{"/data": {Source: newSource}}
	previous := mounts.Mounts{"/data": {Source: oldSource}}
	f := newPrepareLiveFixture(t, options.RunOptions{Agent: "opencode2", Mounts: desired}, "", nil, true,
		func(hs *state.HomeState) {
			hs.MountState = state.BuildMountState(previous)
		},
	)

	name := vm.ProjectVMName(f.key)
	existing := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-mount-reconnect",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: newPrepareTestFS(nil)},
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   name,
		ID_:     "vm-mount-reconnect",
		Status_: msb.SandboxStatusRunning,
		Mounts:  liveFlowMounts(previous),
	}
	connectErr := errors.New("reconnect failed")
	post := &msbtest.MockSandboxHandle{
		Name_:      name,
		ID_:        "vm-mount-reconnect",
		Status_:    msb.SandboxStatusRunning,
		Mounts:     liveFlowMounts(desired),
		ConnectErr: connectErr,
	}
	mock := f.client(existing, pre, post)
	msbtest.WithMsbMock(t, mock)
	ui := termiotest.NewTestMock(t)
	if _, err := PrepareSandbox(context.Background(), f.opts, false, &ui); !errors.Is(err, connectErr) {
		t.Fatalf("PrepareSandbox error = %v, want reconnect failure %v", err, connectErr)
	}
	if existing.DidDestroy() || len(mock.CreatedSandboxes) != 0 {
		t.Errorf("destroyed=%v created=%v; want the existing VM kept", existing.DidDestroy(), mock.CreatedSandboxes)
	}
	got, err := state.ReadState(f.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.PendingLiveModify == nil || got.PendingLiveModify.Kind != state.PendingLiveModifyMount ||
		got.PendingLiveModify.Token == "" {
		t.Fatalf(
			"state pending record = %+v, want a durable mount record after reconnect failure",
			got.PendingLiveModify,
		)
	}
	if diff := cmp.Diff(f.seeded.MountState, got.MountState); diff != "" {
		t.Errorf(
			"MountState = %+v, want old verified %+v before setup completes (-want +got):\n%s",
			got.MountState,
			f.seeded.MountState,
			diff,
		)
	}

	// Second launch: live mounts already match desired, but the pending record
	// still runs boot-scoped setup and commits MountState before clearing it.
	daemonCalls := &[]msbtest.MockDetachedCall{}
	wantSB := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          newPrepareTestFS(nil),
		ExecDetachedCalls: daemonCalls,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	existingNext := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-mount-reconnect",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: wantSB,
	}
	preNext := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-mount-reconnect",
		Status_:   msb.SandboxStatusRunning,
		Mounts:    liveFlowMounts(desired),
		ConnectSb: wantSB,
	}
	mockNext := f.client(existingNext, preNext)
	_, _ = f.prepare(t, mockNext)
	if len(preNext.ModifiedOptions) != 0 {
		t.Errorf("second launch Modify calls = %+v, want none for matching mounts", preNext.ModifiedOptions)
	}
	if wantSB.ExecStreamCmd != "/home/dev/.vpn/connect.sh" {
		t.Errorf(
			"second launch startup hook command = %q, want the pending record to run boot setup",
			wantSB.ExecStreamCmd,
		)
	}
	got, err = state.ReadState(f.key)
	if err != nil {
		t.Fatalf("ReadState after second launch: %v", err)
	}
	want := f.seeded
	want.MountState = f.fingerprints.Mount
	want.PendingLiveModify = nil
	if diff := cmp.Diff(want, *got); diff != "" {
		t.Errorf("state after second launch = %+v, want %+v (-want +got):\n%s", *got, want, diff)
	}
}

// TestPrepareSandboxConnectedLaunchHonorsPendingMountRecord pins that a
// persisted pending mount record runs boot-scoped setup (startup hooks, dockerd,
// daemon) on a later connected launch even when the VM is running and its mount
// fingerprint is current, then commits and clears the record.
func TestPrepareSandboxConnectedLaunchHonorsPendingMountRecord(t *testing.T) {
	source := t.TempDir()
	desired := mounts.Mounts{"/data": {Source: source}}
	var healthProbes []guest.HTTPRequest
	opts := options.RunOptions{Agent: "opencode2", Mounts: desired}
	opts.Seams.DaemonHealth = func(_ context.Context, _ msb.Sandbox, req guest.HTTPRequest) (string, int, error) {
		healthProbes = append(healthProbes, req)
		if agenttest.IsOpencode2DaemonHealthRequest(req) {
			return `{"healthy":true,"version":"test"}`, 0, nil
		}
		return "", 0, nil
	}
	f := newPrepareLiveFixture(t, opts, "", nil, true, func(hs *state.HomeState) {
		hs.PendingLiveModify = &state.PendingLiveModifyState{
			Kind: state.PendingLiveModifyMount, Token: "old-mount-token",
		}
	})

	name := vm.ProjectVMName(f.key)
	wantSB := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: newPrepareTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	existing := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-pending-mount",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: wantSB,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-pending-mount",
		Status_:   msb.SandboxStatusRunning,
		Mounts:    liveFlowMounts(desired),
		ConnectSb: wantSB,
	}
	mock := f.client(existing, pre)
	_, _ = f.prepare(t, mock)

	if len(pre.ModifiedOptions) != 0 {
		t.Errorf("Modify calls = %+v, want none when live mounts match", pre.ModifiedOptions)
	}
	if len(mock.CreatedSandboxes) != 0 || existing.DidDestroy() {
		t.Errorf("created %v, destroyed %v; want no recreate", mock.CreatedSandboxes, existing.DidDestroy())
	}
	if wantSB.ExecStreamCmd != "/home/dev/.vpn/connect.sh" {
		t.Errorf(
			"startup hook command = %q, want the pending mount record to run hooks on a connected VM",
			wantSB.ExecStreamCmd,
		)
	}
	if !slices.ContainsFunc(healthProbes, agenttest.IsOpencode2DaemonHealthRequest) {
		t.Errorf("daemon health probes = %v, want daemon setup on pending mount record", healthProbes)
	}
	got, err := state.ReadState(f.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := f.seeded
	want.PendingLiveModify = nil
	if diff := cmp.Diff(want, *got); diff != "" {
		t.Errorf("state = %+v, want %+v after pending mount setup completed (-want +got):\n%s", *got, want, diff)
	}
}

// TestPrepareSandboxMountRevertedConfigReconcilesDespiteMatchingFingerprint pins
// the P1 mount-revert recovery: an applied mount change whose fingerprint save
// failed leaves the pre-mutation record; reverting the host config makes the
// persisted fingerprint match the desired mounts again, yet the pending record
// forces the next launch to compare live mounts, restore the old mount, run boot
// setup, and commit the fingerprint + clear the record.
func TestPrepareSandboxMountRevertedConfigReconcilesDespiteMatchingFingerprint(t *testing.T) {
	oldSource := t.TempDir()
	newSource := t.TempDir()
	desired := mounts.Mounts{"/data": {Source: newSource}}
	previous := mounts.Mounts{"/data": {Source: oldSource}}
	optsReverted := sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", Mounts: previous})
	f := newPrepareLiveFixture(t, optsReverted, "", nil, true, func(hs *state.HomeState) {
		hs.MountState = state.BuildMountState(previous)
	})
	optsDesired := sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", Mounts: desired})
	name := vm.ProjectVMName(f.key)

	// Launch 1: apply the new mount; allow the pre-mutation pending record but
	// fail the state save that would install the new MountState + clear it.
	pendingRecordWritten := false
	restoreWrites := state.OverrideStateWriteForTest(func(path string, data []byte) error {
		text := string(data)
		if strings.Contains(text, "pending_live_modify:") && strings.Contains(text, "kind: mount") {
			pendingRecordWritten = true
			return atomicwrite.WriteFile(path, data)
		}
		if pendingRecordWritten && strings.Contains(text, newSource) {
			return errors.New("state save failed after live mount modify")
		}
		return atomicwrite.WriteFile(path, data)
	})
	wantSB1 := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: newPrepareTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	existing1 := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-mount-revert",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: newPrepareTestFS(nil)},
	}
	pre1 := &msbtest.MockSandboxHandle{
		Name_:   name,
		ID_:     "vm-mount-revert",
		Status_: msb.SandboxStatusRunning,
		Mounts:  liveFlowMounts(previous),
	}
	post1 := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-mount-revert",
		Status_:   msb.SandboxStatusRunning,
		Mounts:    liveFlowMounts(desired),
		ConnectSb: wantSB1,
	}
	mock1 := f.client(existing1, pre1, post1)
	msbtest.WithMsbMock(t, mock1)
	ui1 := termiotest.NewTestMock(t)
	sess1, err := PrepareSandbox(context.Background(), optsDesired, false, &ui1)
	restoreWrites()
	if err != nil {
		t.Fatalf("launch 1 PrepareSandbox: %v", err)
	}
	sess1.Cleanup()
	if !pendingRecordWritten {
		t.Fatal("launch 1 did not write the pre-mutation pending record")
	}
	if len(pre1.ModifiedOptions) != 1 {
		t.Fatalf("launch 1 Modify calls = %+v, want one mount modify", pre1.ModifiedOptions)
	}
	if !contains(joinStrings(ui1.WarnCalls), "persisting live mount state") {
		t.Errorf("launch 1 warnings = %v, want the commit failure warning", ui1.WarnCalls)
	}
	after1, err := state.ReadState(f.key)
	if err != nil {
		t.Fatalf("ReadState after launch 1: %v", err)
	}
	if after1.PendingLiveModify == nil || after1.PendingLiveModify.Kind != state.PendingLiveModifyMount {
		t.Fatalf("state after launch 1 pending = %+v, want durable mount record", after1.PendingLiveModify)
	}
	if diff := cmp.Diff(f.seeded.MountState, after1.MountState); diff != "" {
		t.Fatalf(
			"MountState after failed save = %+v, want old %+v (-want +got):\n%s",
			after1.MountState,
			f.seeded.MountState,
			diff,
		)
	}

	// Launch 2: config reverted to the old mounts, so the persisted fingerprint
	// matches desired. The pending record forces live comparison and restores the
	// old mount, runs boot setup, and commits MountState + clears the record.
	daemonCalls := &[]msbtest.MockDetachedCall{}
	wantSB2 := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          newPrepareTestFS(nil),
		ExecDetachedCalls: daemonCalls,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	existing2 := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-mount-revert",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: wantSB2,
	}
	pre2 := &msbtest.MockSandboxHandle{
		Name_:   name,
		ID_:     "vm-mount-revert",
		Status_: msb.SandboxStatusRunning,
		Mounts:  liveFlowMounts(desired),
	}
	post2 := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-mount-revert",
		Status_:   msb.SandboxStatusRunning,
		Mounts:    liveFlowMounts(previous),
		ConnectSb: wantSB2,
	}
	mock2 := f.client(existing2, pre2, post2)
	_, _ = f.prepare(t, mock2)
	if len(pre2.ModifiedOptions) != 1 {
		t.Fatalf(
			"launch 2 Modify calls = %+v, want the mount restored despite matching fingerprint",
			pre2.ModifiedOptions,
		)
	}
	gotMount := pre2.ModifiedOptions[0].Mounts["/data"]
	if gotMount.Bind != oldSource {
		t.Errorf("launch 2 restored /data bind = %q, want %q", gotMount.Bind, oldSource)
	}
	if wantSB2.ExecStreamCmd != "/home/dev/.vpn/connect.sh" {
		t.Errorf(
			"launch 2 startup hook command = %q, want boot setup to run on the reconciled VM",
			wantSB2.ExecStreamCmd,
		)
	}
	after2, err := state.ReadState(f.key)
	if err != nil {
		t.Fatalf("ReadState after launch 2: %v", err)
	}
	want2 := f.seeded
	want2.PendingLiveModify = nil
	if diff := cmp.Diff(want2, *after2); diff != "" {
		t.Errorf("state after launch 2 = %+v, want %+v (-want +got):\n%s", *after2, want2, diff)
	}
}

// TestPrepareSandboxEnvRevertedConfigReconcilesAndRestartsDaemon pins the env
// counterpart of the revert recovery: a live env change whose verified
// fingerprint save fails leaves the pending env record; reverting the host env
// makes the persisted EnvState match desired again, but the next launch still
// reconciles live env back to old and restarts the daemon before clearing.
func TestPrepareSandboxEnvRevertedConfigReconcilesAndRestartsDaemon(t *testing.T) {
	f := newPrepareLiveFixture(t, options.RunOptions{Agent: "opencode2"}, "HOST_ENV=old\n", nil, false, nil)
	envPath := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, envPath, configpaths.EnvFileName, "HOST_ENV=new\n")
	name := vm.ProjectVMName(f.key)

	// Launch 1: Modify env to new, run the daemon restart, but fail the commit
	// that would write the new EnvState and clear the pending record.
	newFingerprints := liveFlowFingerprints(t, f.opts)
	pendingRecordWritten := false
	restoreWrites := state.OverrideStateWriteForTest(func(path string, data []byte) error {
		text := string(data)
		if strings.Contains(text, "pending_live_modify:") && strings.Contains(text, "kind: env") {
			pendingRecordWritten = true
			return atomicwrite.WriteFile(path, data)
		}
		if pendingRecordWritten && strings.Contains(text, newFingerprints.Env.Hash) {
			return errors.New("state save failed after live env modify")
		}
		return atomicwrite.WriteFile(path, data)
	})
	daemonCalls1 := &[]msbtest.MockDetachedCall{}
	wantSB1 := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          newPrepareTestFS(nil),
		ExecDetachedCalls: daemonCalls1,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	existing1 := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-env-revert",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: wantSB1,
	}
	pre1 := &msbtest.MockSandboxHandle{
		Name_:   name,
		ID_:     "vm-env-revert",
		Status_: msb.SandboxStatusRunning,
		Env:     map[string]string{"HOST_ENV": "old"},
	}
	post1 := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-env-revert",
		Status_:   msb.SandboxStatusRunning,
		Env:       map[string]string{"HOST_ENV": "new"},
		ConnectSb: wantSB1,
	}
	mock1 := f.client(existing1, pre1, post1)
	msbtest.WithMsbMock(t, mock1)
	ui1 := termiotest.NewTestMock(t)
	sess1, err := PrepareSandbox(context.Background(), f.opts, false, &ui1)
	restoreWrites()
	if err != nil {
		t.Fatalf("launch 1 PrepareSandbox: %v", err)
	}
	sess1.Cleanup()
	if !pendingRecordWritten {
		t.Fatal("launch 1 did not write the pre-mutation pending env record")
	}
	if len(pre1.ModifiedOptions) != 1 {
		t.Fatalf("launch 1 Modify calls = %+v, want one live env modify", pre1.ModifiedOptions)
	}
	if !contains(joinStrings(ui1.WarnCalls), "persisting live env state") {
		t.Errorf("launch 1 warnings = %v, want the commit failure warning", ui1.WarnCalls)
	}
	after1, err := state.ReadState(f.key)
	if err != nil {
		t.Fatalf("ReadState after launch 1: %v", err)
	}
	if after1.PendingLiveModify == nil || after1.PendingLiveModify.Kind != state.PendingLiveModifyEnv {
		t.Fatalf("state after launch 1 pending = %+v, want durable env record", after1.PendingLiveModify)
	}
	if diff := cmp.Diff(f.fingerprints.Env, after1.EnvState); diff != "" {
		t.Fatalf(
			"EnvState after failed save = %+v, want old %+v (-want +got):\n%s",
			after1.EnvState,
			f.fingerprints.Env,
			diff,
		)
	}

	// Revert the host env back to old so the persisted EnvState matches desired.
	testutil.WriteFile(t, envPath, configpaths.EnvFileName, "HOST_ENV=old\n")
	daemonCalls2 := &[]msbtest.MockDetachedCall{}
	wantSB2 := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          newPrepareTestFS(nil),
		ExecDetachedCalls: daemonCalls2,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	existing2 := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-env-revert",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: wantSB2,
	}
	pre2 := &msbtest.MockSandboxHandle{
		Name_:   name,
		ID_:     "vm-env-revert",
		Status_: msb.SandboxStatusRunning,
		Env:     map[string]string{"HOST_ENV": "new"},
	}
	post2 := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-env-revert",
		Status_:   msb.SandboxStatusRunning,
		Env:       map[string]string{"HOST_ENV": "old"},
		ConnectSb: wantSB2,
	}
	mock2 := f.client(existing2, pre2, post2)
	_, _ = f.prepare(t, mock2)
	if len(pre2.ModifiedOptions) != 1 {
		t.Fatalf("launch 2 Modify calls = %+v, want env reconciled despite matching fingerprint", pre2.ModifiedOptions)
	}
	if want := map[string]string{"HOST_ENV": "old"}; !reflect.DeepEqual(pre2.ModifiedOptions[0].Env, want) {
		t.Errorf("launch 2 Modify Env = %v, want %v", pre2.ModifiedOptions[0].Env, want)
	}
	if len(*daemonCalls2) != 1 {
		t.Errorf("launch 2 daemon launches = %+v, want one daemon restart", *daemonCalls2)
	}
	after2, err := state.ReadState(f.key)
	if err != nil {
		t.Fatalf("ReadState after launch 2: %v", err)
	}
	want2 := f.seeded
	want2.PendingLiveModify = nil
	if diff := cmp.Diff(want2, *after2); diff != "" {
		t.Errorf("state after launch 2 = %+v, want %+v (-want +got):\n%s", *after2, want2, diff)
	}
}

// TestPrepareSandboxFailedProvisioningLeavesPendingRecordAndOldFingerprint pins
// that a failed setup provisioning after a verified live modify does not commit
// the fingerprint or clear the pending record for the next launch.
func TestPrepareSandboxFailedProvisioningLeavesPendingRecordAndOldFingerprint(t *testing.T) {
	f := newPrepareLiveFixture(
		t,
		options.RunOptions{Agent: "opencode2"},
		"HOST_ENV=new\n",
		nil,
		false,
		func(hs *state.HomeState) {
			hs.EnvState = state.EnvState{Hash: "old-env", Entries: []string{"HOST_ENV"}}
		},
	)
	snippet := filepath.Join(
		configpathstest.CreateDir(filepath.Join(configpaths.Get().UserConfigDir(), "opencode2")),
		"opencode-x.json5",
	)
	testutil.WritePath(t, snippet, `{"model":"new"}`)

	name := vm.ProjectVMName(f.key)
	daemonCalls := &[]msbtest.MockDetachedCall{}
	fs := newConnectedPrepareTestFS()
	fs.WriteErr = errors.New("write denied")
	wantSB := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          fs,
		ExecDetachedCalls: daemonCalls,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	existing := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-provision-fail",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: wantSB,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   name,
		ID_:     "vm-provision-fail",
		Status_: msb.SandboxStatusRunning,
		Env:     map[string]string{"HOST_ENV": "old"},
	}
	post := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-provision-fail",
		Status_:   msb.SandboxStatusRunning,
		Env:       map[string]string{"HOST_ENV": "new"},
		ConnectSb: wantSB,
	}
	mock := f.client(existing, pre, post)
	_, _ = f.prepare(t, mock)
	if len(pre.ModifiedOptions) != 1 {
		t.Fatalf("Modify calls = %+v, want one live env modify", pre.ModifiedOptions)
	}
	if len(*daemonCalls) != 0 {
		t.Errorf("daemon launches = %+v, want none after provisioning failed", *daemonCalls)
	}
	got, err := state.ReadState(f.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.PendingLiveModify == nil || got.PendingLiveModify.Kind != state.PendingLiveModifyEnv ||
		got.PendingLiveModify.Token == "" {
		t.Fatalf("state pending record = %+v, want durable env record after provisioning failed", got.PendingLiveModify)
	}
	if diff := cmp.Diff(f.seeded.EnvState, got.EnvState); diff != "" {
		t.Errorf(
			"EnvState = %+v, want old verified %+v after provisioning failed (-want +got):\n%s",
			got.EnvState,
			f.seeded.EnvState,
			diff,
		)
	}
}

// TestPrepareSandboxFailedDaemonRestartLeavesPendingRecordAndOldFingerprint
// pins that a failed daemon restart after a verified live env modify does not
// commit EnvState or clear the pending record, so the next launch retries.
func TestPrepareSandboxFailedDaemonRestartLeavesPendingRecordAndOldFingerprint(t *testing.T) {
	f := newPrepareLiveFixture(
		t,
		options.RunOptions{Agent: "opencode2"},
		"HOST_ENV=new\n",
		nil,
		false,
		func(hs *state.HomeState) {
			hs.EnvState = state.EnvState{Hash: "old-env", Entries: []string{"HOST_ENV"}}
		},
	)

	name := vm.ProjectVMName(f.key)
	daemonErr := errors.New("daemon launch failed")
	wantSB := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: newConnectedPrepareTestFS(),
		ExecDetachedFn: func(context.Context, string, []string, msb.JobSpec) (msb.Job, error) {
			return nil, daemonErr
		},
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	existing := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-daemon-fail",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: wantSB,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   name,
		ID_:     "vm-daemon-fail",
		Status_: msb.SandboxStatusRunning,
		Env:     map[string]string{"HOST_ENV": "old"},
	}
	post := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-daemon-fail",
		Status_:   msb.SandboxStatusRunning,
		Env:       map[string]string{"HOST_ENV": "new"},
		ConnectSb: wantSB,
	}
	mock := f.client(existing, pre, post)
	_, ui := f.prepare(t, mock)
	if len(pre.ModifiedOptions) != 1 {
		t.Fatalf("Modify calls = %+v, want one live env modify", pre.ModifiedOptions)
	}
	if !contains(joinStrings(ui.WarnCalls), "daemon restart failed") {
		t.Errorf("warnings = %v, want the daemon restart failure warning", ui.WarnCalls)
	}
	got, err := state.ReadState(f.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.PendingLiveModify == nil || got.PendingLiveModify.Kind != state.PendingLiveModifyEnv ||
		got.PendingLiveModify.Token == "" {
		t.Fatalf("state pending record = %+v, want durable env record after failed restart", got.PendingLiveModify)
	}
	if diff := cmp.Diff(f.seeded.EnvState, got.EnvState); diff != "" {
		t.Errorf(
			"EnvState = %+v, want old verified %+v after failed restart (-want +got):\n%s",
			got.EnvState,
			f.seeded.EnvState,
			diff,
		)
	}
}

// TestPrepareSandboxPendingRecordWriteFailureDefersWithoutMutation pins that a
// failed pre-mutation pending-record write aborts before Modify or any daemon
// restart and follows the attached-env defer rule with no VM mutation.
func TestPrepareSandboxPendingRecordWriteFailureDefersWithoutMutation(t *testing.T) {
	f := newPrepareLiveFixture(
		t,
		options.RunOptions{Agent: "opencode2"},
		"HOST_ENV=new\n",
		nil,
		false,
		func(hs *state.HomeState) {
			hs.EnvState = state.EnvState{Hash: "old-env", Entries: []string{"HOST_ENV"}}
		},
	)
	release, err := state.AcquireClientLease(f.key)
	if err != nil {
		t.Fatalf("AcquireClientLease: %v", err)
	}
	defer release()

	restoreWrites := state.OverrideStateWriteForTest(func(path string, data []byte) error {
		text := string(data)
		if strings.Contains(text, "pending_live_modify:") && strings.Contains(text, "kind: env") {
			return errors.New("pending record write failed")
		}
		return atomicwrite.WriteFile(path, data)
	})
	defer restoreWrites()

	name := vm.ProjectVMName(f.key)
	daemonCalls := &[]msbtest.MockDetachedCall{}
	wantSB := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          newPrepareTestFS(nil),
		ExecDetachedCalls: daemonCalls,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	existing := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-record-fail",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: wantSB,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   name,
		ID_:     "vm-record-fail",
		Status_: msb.SandboxStatusRunning,
		Env:     map[string]string{"HOST_ENV": "old"},
	}
	mock := f.client(existing, pre)
	_, ui := f.prepareWithUI(t, mock, func(ui *termiotest.Mock) {
		ui.IsInteractiveResult = true
		ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
			if strings.Contains(prompt, "restarting the server") {
				return "r", nil
			}
			return "k", nil
		}
	})
	if len(pre.ModifiedOptions) != 0 {
		t.Errorf("Modify calls = %+v, want none after pending-record write failure", pre.ModifiedOptions)
	}
	if len(mock.CreatedSandboxes) != 0 || existing.DidDestroy() {
		t.Errorf("created %v destroyed %v; want no VM mutation", mock.CreatedSandboxes, existing.DidDestroy())
	}
	if len(*daemonCalls) != 0 {
		t.Errorf("daemon launches = %+v, want none after pending-record write failure", *daemonCalls)
	}
	warnings := joinStrings(ui.WarnCalls)
	if !contains(warnings, "record pending live env modify") || !contains(warnings, "pending record write failed") {
		t.Errorf("warnings = %v, want pending-record failure warning", ui.WarnCalls)
	}
	if !contains(warnings, "deferring the change") || contains(warnings, "recreating the project VM") {
		t.Errorf("warnings = %v, want deferral without recreate", ui.WarnCalls)
	}
	got, err := state.ReadState(f.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if diff := cmp.Diff(f.seeded, *got); diff != "" {
		t.Errorf("state = %+v, want unchanged %+v after failed record write (-want +got):\n%s", *got, f.seeded, diff)
	}
}

func TestPrepareSandboxBackgroundLockTakenDuringDialogFallsBackToNow(t *testing.T) {
	fixture := installUpgradeBackgroundFixture(t)
	opts := options.RunOptions{
		Agent:        "opencode2",
		ImageRebuild: "ask",
	}
	tasks := withBackgroundTaskCapture(&opts)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.ConfirmResult = true
	var jobLockRelease func()
	t.Cleanup(func() {
		if jobLockRelease != nil {
			jobLockRelease()
		}
	})
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		if !strings.Contains(prompt, "agent 1.0.0 → 2.0.0") {
			t.Fatalf("unexpected prompt %q", prompt)
		}
		release, acquired, err := state.TryAcquirePendingImageJobLock(fixture.key)
		if err != nil || !acquired {
			t.Fatalf("TryAcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
		}
		jobLockRelease = release
		return "2", nil
	}

	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if len(*tasks) != 0 {
		t.Errorf("registered background tasks = %d, want 0 after lock loss", len(*tasks))
	}
	if *fixture.buildCalls != 1 {
		t.Errorf("docker build calls = %d, want 1 for the synchronous now fallback", *fixture.buildCalls)
	}
	if got := sess.ImageDigest; got != fixture.newDigest {
		t.Errorf("session ImageDigest = %q, want synchronously built %q", got, fixture.newDigest)
	}
	if len(ui.ConfirmCalls) != 0 {
		t.Errorf("ConfirmCalls = %v, want no remember offer after fallback", ui.ConfirmCalls)
	}
	if value, ok := viperconfig.SettingValue(configpaths.Get(), fixture.key.Slug, viperconfig.KeyImageRebuild); ok {
		t.Errorf("saved %s = %q, want no persisted background choice", viperconfig.KeyImageRebuild, value)
	}
}

func TestPrepareSandboxBackgroundLockHeldBeforeTaskStarts(t *testing.T) {
	fixture := installBackgroundImageFixture(t, options.RunOptions{Agent: "opencode2"})
	opts := options.RunOptions{
		Agent:        "opencode2",
		ImageRebuild: "background",
	}
	tasks := withBackgroundTaskCapture(&opts)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if len(*tasks) != 1 {
		t.Fatalf("registered tasks = %d, want 1", len(*tasks))
	}
	release, acquired, err := state.TryAcquirePendingImageJobLock(fixture.key)
	if err != nil {
		t.Fatalf("TryAcquirePendingImageJobLock: %v", err)
	}
	if acquired {
		release()
		t.Fatal("background job lock was free before the task started, want held for handoff")
	}
	if err := (*tasks)[0].run(context.Background(), &termiotest.Mock{}); err != nil {
		t.Fatalf("background task: %v", err)
	}
	release, acquired, err = state.TryAcquirePendingImageJobLock(fixture.key)
	if err != nil || !acquired {
		t.Fatalf("TryAcquirePendingImageJobLock after task = (acquired %v, %v), want released", acquired, err)
	}
	release()
}

func TestPrepareSandboxBackgroundRegistrationFailureFallsBackToNow(t *testing.T) {
	fixture := installUpgradeBackgroundFixture(t)
	originalRegister := registerBackgroundTask
	registerBackgroundTask = func(options.RunOptions, docker.Client, msb.ImageStore, image.BackgroundJob, func()) bool {
		return false
	}
	t.Cleanup(func() { registerBackgroundTask = originalRegister })
	opts := options.RunOptions{
		Agent:        "opencode2",
		ImageRebuild: "ask",
	}
	tasks := withBackgroundTaskCapture(&opts)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.ConfirmResult = true
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		if !strings.Contains(prompt, "agent 1.0.0 → 2.0.0") {
			t.Fatalf("unexpected prompt %q", prompt)
		}
		return "2", nil
	}
	sess, err := PrepareSandbox(context.Background(), sandboxRunOptions(t, opts), false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if len(*tasks) != 0 {
		t.Errorf("registered background tasks = %d, want 0 after registration failure", len(*tasks))
	}
	if *fixture.buildCalls != 1 {
		t.Errorf("docker build calls = %d, want 1 for the now fallback", *fixture.buildCalls)
	}
	if got := sess.ImageDigest; got != fixture.newDigest {
		t.Errorf("session ImageDigest = %q, want synchronously built %q", got, fixture.newDigest)
	}
	release, acquired, lockErr := state.TryAcquirePendingImageJobLock(fixture.key)
	if lockErr != nil || !acquired {
		t.Fatalf(
			"TryAcquirePendingImageJobLock after registration failure = (acquired %v, %v), want released",
			acquired,
			lockErr,
		)
	}
	release()
}

type flowHomeMergeSandbox struct {
	*msbtest.MockSandbox

	onMerge func(msb.ExecRequest) msb.ShellResult
}

func (s *flowHomeMergeSandbox) Exec(
	ctx context.Context,
	command string,
	args []string,
	req msb.ExecRequest,
) (msb.ShellResult, error) {
	if command == guest.HelperPath && len(args) > 0 && args[0] == "home-merge" {
		return s.onMerge(req), nil
	}
	return s.MockSandbox.Exec(ctx, command, args, req)
}

// TestPrepareSandboxNoVMKeepMergeAppliesHomeActionBeforeCreate pins the
// missing-VM case end to end: an existing home volume over a changed image with
// no project VM runs the keep merge under the project-VM lock before creating
// the new VM, records the new digest and manifest only on success, and leaves
// state unchanged and creates no VM when the merge fails.
func TestPrepareSandboxNoVMKeepMergeAppliesHomeActionBeforeCreate(t *testing.T) {
	for _, testCase := range []struct {
		name        string
		mergeResult msb.ShellResult
		wantErr     string
	}{
		{
			name:        "merge succeeds",
			mergeResult: msbtest.NewTestResult(true, 0, `{"conflicts":[],"kept":0}`, "", nil),
		},
		{
			name:        "merge fails leaves digest unadvanced",
			mergeResult: msbtest.NewTestResult(false, 1, "", "merge boom", nil),
			wantErr:     "home merge failed (exit 1): merge boom",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			t.Chdir(testutil.InitRepo(t))
			withMockAgentLatestVersion(t, "1.5.0")

			key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
			base := homemanifest.Manifest{Version: homemanifest.Version}
			baseEncoded, err := base.Encode()
			require.NoError(t, err)
			theirs := homemanifest.Manifest{
				Version: homemanifest.Version,
				Entries: []homemanifest.Entry{{
					Path: "new.txt", Kind: homemanifest.KindFile, Mode: 0o644,
					Size: 1, MtimeUnixNano: 1, Digest: strings.Repeat("a", 64),
				}},
			}
			theirsEncoded, err := theirs.Encode()
			require.NoError(t, err)
			require.NoError(t, seedHomeState(key, state.HomeState{
				HomeVolume:   "home-vol",
				ImageDigest:  "sha256:old",
				HomeManifest: string(baseEncoded),
				AgentVersion: "1.5.0",
				AgentSource:  state.AgentSourceTool,
			}))

			dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
				ImageBuildFn: func(context.Context, io.Reader, client.ImageBuildOptions) (client.ImageBuildResult, error) {
					return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
				},
				ImageInspectFn: func(
					_ context.Context, _ string, _ ...client.ImageInspectOption,
				) (client.ImageInspectResult, error) {
					return client.ImageInspectResult{
						ID:     "sha256:abc123",
						Config: opencodeImageConfig("PATH=/usr/bin"),
					}, nil
				},
				ReadImageFileFn: func(_ context.Context, _, path string) ([]byte, error) {
					if path != image.HomeManifestPath {
						t.Errorf("ReadImageFile path = %q, want %q", path, image.HomeManifestPath)
					}
					return theirsEncoded, nil
				},
			})

			createdSandbox := &msbtest.MockSandbox{
				Name_:    vm.ProjectVMName(key),
				FSValue_: newPrepareTestFS(nil),
				ShellOut: map[string]msb.ShellResult{
					dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
				},
			}
			lockHeld := false
			lockCalls := 0
			mergeRuns := 0
			mergeRanUnderLock := false
			mergeRanAsRoot := false
			mergeSandbox := &flowHomeMergeSandbox{
				MockSandbox: &msbtest.MockSandbox{Name_: "merge"},
				onMerge: func(req msb.ExecRequest) msb.ShellResult {
					mergeRuns++
					mergeRanUnderLock = lockHeld
					mergeRanAsRoot = req.User == guest.RootUser
					return testCase.mergeResult
				},
			}

			mock := preparedImageMsbMock()
			mock.CreateSandboxFn = func(
				_ context.Context, _ string, spec msb.SandboxSpec,
			) (msb.Sandbox, error) {
				if _, ok := spec.Mounts["/mnt/home"]; ok {
					return mergeSandbox, nil
				}
				return createdSandbox, nil
			}
			msbtest.WithMsbMock(t, mock)

			opts := sandboxRunOptions(t, options.RunOptions{
				Agent:                   "opencode2",
				HomeVolumeOnImageChange: "keep",
			})
			opts.Seams.ProjectVMLock = func(options.ProjectVMKey) (func(), error) {
				lockCalls++
				lockHeld = true
				return func() { lockHeld = false }, nil
			}
			ui := termiotest.NewTestMock(t)
			sess, err := PrepareSandbox(context.Background(), opts, false, &ui)
			if testCase.wantErr != "" {
				require.ErrorContains(t, err, testCase.wantErr)
				require.Nil(t, sess)
				require.Equal(t, 1, mergeRuns)
				require.True(t, mergeRanUnderLock)
				require.True(t, mergeRanAsRoot)
				require.NotZero(t, lockCalls)
				require.Empty(t, createdProjectVMNames(mock))
				st, readErr := state.ReadState(key)
				require.NoError(t, readErr)
				require.Equal(t, "sha256:old", st.ImageDigest)
				require.Equal(t, string(baseEncoded), st.HomeManifest)
				return
			}

			require.NoError(t, err)
			defer sess.Cleanup()
			require.Equal(t, 1, mergeRuns)
			require.True(t, mergeRanUnderLock)
			require.True(t, mergeRanAsRoot)
			require.NotZero(t, lockCalls)
			require.Equal(t, []string{vm.ProjectVMName(key)}, createdProjectVMNames(mock))
			created := createdProjectVMConfig(t, mock, vm.ProjectVMName(key))
			require.Equal(t, "home-vol", created.Mounts[mounts.VMHomeDir].Named)
			st, readErr := state.ReadState(key)
			require.NoError(t, readErr)
			require.Equal(t, "sha256:abc123", st.ImageDigest)
			require.Equal(t, string(theirsEncoded), st.HomeManifest)
			require.Equal(t, "home-vol", st.HomeVolume)
			require.False(t, lockHeld)
		})
	}
}

// TestPrepareSandboxMergesPendingSyncFromReusedRetainedReplacement pins the
// normal-launch recovery of a retained replacement seeded from image A and then
// reused while image B is current: the reuse records A's seed manifest beside
// B's digest with PendingHomeSync set, and the next PrepareSandbox run merges
// B's home changes against that seed and clears the pending record only after
// the merge succeeds.
func TestPrepareSandboxMergesPendingSyncFromReusedRetainedReplacement(t *testing.T) {
	for _, testCase := range []struct {
		name        string
		mergeResult msb.ShellResult
		wantErr     string
	}{
		{
			name:        "next launch merges and converges",
			mergeResult: msbtest.NewTestResult(true, 0, `{"conflicts":[],"kept":0}`, "", nil),
		},
		{
			name:        "failed merge keeps pending sync",
			mergeResult: msbtest.NewTestResult(false, 1, "", "merge boom", nil),
			wantErr:     "home merge failed (exit 1): merge boom",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			t.Chdir(testutil.InitRepo(t))
			withMockAgentLatestVersion(t, "1.5.0")

			key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
			base := homemanifest.Manifest{Version: homemanifest.Version}
			baseEncoded, err := base.Encode()
			require.NoError(t, err)
			theirs := homemanifest.Manifest{
				Version: homemanifest.Version,
				Entries: []homemanifest.Entry{{
					Path: "new.txt", Kind: homemanifest.KindFile, Mode: 0o644,
					Size: 1, MtimeUnixNano: 1, Digest: strings.Repeat("a", 64),
				}},
			}
			theirsEncoded, err := theirs.Encode()
			require.NoError(t, err)
			const retained = "retained-replacement"
			require.NoError(t, seedHomeState(key, state.HomeState{
				HomeVolume:                  "recorded-vol",
				ImageDigest:                 "sha256:old",
				RetainedHomeVolumes:         []string{retained},
				RetainedHomeVolumeManifests: map[string]string{retained: string(baseEncoded)},
				AgentVersion:                "1.5.0",
				AgentSource:                 state.AgentSourceTool,
			}))

			dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
				ImageBuildFn: func(context.Context, io.Reader, client.ImageBuildOptions) (client.ImageBuildResult, error) {
					return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
				},
				ImageInspectFn: func(
					_ context.Context, _ string, _ ...client.ImageInspectOption,
				) (client.ImageInspectResult, error) {
					return client.ImageInspectResult{
						ID:     "sha256:abc123",
						Config: opencodeImageConfig("PATH=/usr/bin"),
					}, nil
				},
				ReadImageFileFn: func(_ context.Context, _, path string) ([]byte, error) {
					if path != image.HomeManifestPath {
						t.Errorf("ReadImageFile path = %q, want %q", path, image.HomeManifestPath)
					}
					return theirsEncoded, nil
				},
			})

			lockHeld := false
			mergeRuns := 0
			mergeRanUnderLock := false
			var mergeStdin []byte
			mergeSandbox := &flowHomeMergeSandbox{
				MockSandbox: &msbtest.MockSandbox{Name_: "merge"},
				onMerge: func(req msb.ExecRequest) msb.ShellResult {
					mergeRuns++
					mergeRanUnderLock = lockHeld
					mergeStdin = append([]byte(nil), req.StdinBytes...)
					return testCase.mergeResult
				},
			}
			createdSandbox := &msbtest.MockSandbox{
				Name_:    vm.ProjectVMName(key),
				FSValue_: newPrepareTestFS(nil),
				ShellOut: map[string]msb.ShellResult{
					dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
				},
			}
			mock := preparedImageMsbMock()
			mock.Volumes = []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: retained}}
			mock.CreateSandboxFn = func(
				_ context.Context, _ string, spec msb.SandboxSpec,
			) (msb.Sandbox, error) {
				if _, ok := spec.Mounts["/mnt/home"]; ok {
					return mergeSandbox, nil
				}
				if _, ok := spec.Mounts[mounts.VMHomeDir]; ok {
					return createdSandbox, nil
				}
				return &msbtest.MockSandbox{}, nil
			}
			msbtest.WithMsbMock(t, mock)

			editUI := termiotest.NewTestMock(t)
			editUI.HasTerminalResult = true
			editUI.IsInteractiveResult = true
			editUI.ConfirmResult = true
			info := image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc123"}
			require.NoError(t, volume.CmdEdit(
				context.Background(), docker.Get(), key, "", info, false, false, &editUI,
			))
			reusedState, err := state.ReadState(key)
			require.NoError(t, err)
			require.Equal(t, retained, reusedState.HomeVolume)
			require.Equal(t, "sha256:abc123", reusedState.ImageDigest)
			require.Equal(t, string(baseEncoded), reusedState.HomeManifest)
			require.True(t, reusedState.PendingHomeSync)

			opts := sandboxRunOptions(t, options.RunOptions{
				Agent:                   "opencode2",
				HomeVolumeOnImageChange: "keep",
			})
			opts.Seams.ProjectVMLock = func(options.ProjectVMKey) (func(), error) {
				lockHeld = true
				return func() { lockHeld = false }, nil
			}
			ui := termiotest.NewTestMock(t)
			sess, err := PrepareSandbox(context.Background(), opts, false, &ui)
			if testCase.wantErr != "" {
				require.ErrorContains(t, err, testCase.wantErr)
				require.Nil(t, sess)
				require.Equal(t, 1, mergeRuns)
				require.True(t, mergeRanUnderLock)
				var request homemanifest.MergeRequest
				require.NoError(t, json.Unmarshal(mergeStdin, &request))
				require.NotNil(t, request.Base)
				require.Equal(t, base, *request.Base)
				require.Equal(t, theirs, request.Theirs)
				require.Empty(t, createdProjectVMNames(mock))
				st, readErr := state.ReadState(key)
				require.NoError(t, readErr)
				require.Equal(t, retained, st.HomeVolume)
				require.Equal(t, "sha256:abc123", st.ImageDigest)
				require.Equal(t, string(baseEncoded), st.HomeManifest)
				require.True(t, st.PendingHomeSync)
				return
			}

			require.NoError(t, err)
			defer sess.Cleanup()
			require.Equal(t, 1, mergeRuns)
			require.True(t, mergeRanUnderLock)
			var request homemanifest.MergeRequest
			require.NoError(t, json.Unmarshal(mergeStdin, &request))
			require.NotNil(t, request.Base)
			require.Equal(t, base, *request.Base)
			require.Equal(t, theirs, request.Theirs)
			require.Equal(t, []string{vm.ProjectVMName(key)}, createdProjectVMNames(mock))
			st, readErr := state.ReadState(key)
			require.NoError(t, readErr)
			require.Equal(t, retained, st.HomeVolume)
			require.Equal(t, "sha256:abc123", st.ImageDigest)
			require.Equal(t, string(theirsEncoded), st.HomeManifest)
			require.False(t, st.PendingHomeSync)
		})
	}
}
