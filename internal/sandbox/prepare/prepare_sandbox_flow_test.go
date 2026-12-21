package prepare

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/require"
	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/agent/agenttest"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/hostfigures"
	"github.com/inoio/agents-sandbox/internal/maintenance"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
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
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/sandbox/vm"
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

// TestPrepareSandboxReusesStoredOpenCodeVersion verifies that a normal run
// falls back to the opencode version recorded in updater.yaml instead of
// re-resolving "latest" from the network. Passing the stored version keeps the
// image identity (and thus the microsandbox load decision) stable across runs.
func TestPrepareSandboxReusesStoredOpenCodeVersion(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	// The resolver records the requested version and returns it, so the test
	// observes exactly what PrepareSandbox passed instead of a network lookup.
	var requested string
	withMockBuildVersionResolver(t, func(_ context.Context, _ agent.Agent, req string) (string, error) {
		requested = req
		return req, nil
	})
	origUpgradeInfo := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.5.0", nil }
	t.Cleanup(func() { agentLatestVersion = origUpgradeInfo })

	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, _ string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{
				ID: "sha256:abc123",
				Config: &dockerspec.DockerOCIImageConfig{
					Env:    []string{"PATH=/usr/bin"},
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode2"},
				},
			}, nil
		},
	})

	slug := git.MustCheckoutSlug()
	vmFS := msbtest.NewTestFS(nil)
	connectSb := &msbtest.MockSandbox{Name_: "vm", FSValue_: vmFS, ShellOut: map[string]msb.ShellResult{
		dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
	}}
	sh := &msbtest.MockSandboxHandle{
		Name_:     vm.ProjectVMName(state.Key{Slug: slug, Agent: "opencode2"}),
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
		state.Key{Slug: slug, Agent: "opencode2"},
		state.HomeState{
			HomeVolume:   "home-vol",
			ImageDigest:  "sha256:abc123",
			AgentVersion: "1.5.0",
			AgentSource:  state.AgentSourceTool,
		},
	)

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

	if requested != "1.5.0" {
		t.Errorf("resolver requested = %q, want stored version %q", requested, "1.5.0")
	}
}

// TestPrepareSandboxUpgradeRebuildsImage pins that the unified dialog rebuilds
// the upgrade target now when the user chooses it, after one dialog at
// disposition, and records no offered mark.
func TestPrepareSandboxUpgradeRebuildsImage(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	origUpgradeInfo := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.9.6", nil }
	t.Cleanup(func() { agentLatestVersion = origUpgradeInfo })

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
					},
				},
			}, nil
		},
	})

	slug := git.MustCheckoutSlug()
	key := state.Key{Slug: slug, Agent: "opencode2"}
	vmFS := msbtest.NewTestFS(nil)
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
	if got := sess.ImageDigest(); got != digest {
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
	origUpgradeInfo := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.0.0", nil }
	t.Cleanup(func() { agentLatestVersion = origUpgradeInfo })

	// Docker build + inspect are mocked so EnsureImage can "build" the runner
	// image and produce a deterministic digest.
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, _ string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{
				ID: "sha256:abc123",
				Config: &dockerspec.DockerOCIImageConfig{
					Env:    []string{"PATH=/usr/bin"},
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode2"},
				},
			}, nil
		},
	})

	slug := git.MustCheckoutSlug()

	// The msb image cache already holds the digest image (ImageGet succeeds),
	// so EnsureImage short-circuits before exporting/loading anything. The
	// image carries the pinned opencode version label.
	vmFS := msbtest.NewTestFS(nil)
	connectSb := &msbtest.MockSandbox{Name_: "vm", FSValue_: vmFS, ShellOut: map[string]msb.ShellResult{
		dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
	}}
	sh := &msbtest.MockSandboxHandle{
		Name_:     vm.ProjectVMName(state.Key{Slug: slug, Agent: "opencode2"}),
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

	// Seed home state so ResolveHomeVolume reuses the existing volume and
	// digest matches (no image-change home-volume prompt).
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode2"},
		state.HomeState{
			HomeVolume:   "home-vol",
			ImageDigest:  "sha256:abc123",
			AgentVersion: "1.0.0",
			AgentSource:  state.AgentSourceTool,
		},
	)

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

	origUpgradeInfo := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.5.0", nil }
	t.Cleanup(func() { agentLatestVersion = origUpgradeInfo })

	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, _ string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{
				ID: "sha256:abc123",
				Config: &dockerspec.DockerOCIImageConfig{
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode2"},
				},
			}, nil
		},
	})

	slug := git.MustCheckoutSlug()
	vmFS := msbtest.NewTestFS(nil)
	createdSb := &msbtest.MockSandbox{
		Name_:    vm.ProjectVMName(state.Key{Slug: slug, Agent: "opencode2"}),
		FSValue_: vmFS,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	// No sandbox handle is registered, so GetSandbox reports "not found" and
	// PrepareSandbox takes the create path, which is what used to read the env
	// and secret files a third time.
	mock := &msbtest.MockMsbClient{
		ImageGetFn:     func(_ context.Context, _ string) error { return nil },
		CreatedSandbox: createdSb,
		Volumes:        []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbtest.WithMsbMock(t, mock)

	if err := seedHomeState(state.Key{Slug: slug, Agent: "opencode2"}, state.HomeState{
		HomeVolume:   "home-vol",
		ImageDigest:  "sha256:abc123",
		AgentVersion: "1.5.0",
		AgentSource:  state.AgentSourceTool,
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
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

	origUpgradeInfo := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.5.0", nil }
	t.Cleanup(func() { agentLatestVersion = origUpgradeInfo })

	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, _ string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{
				ID: "sha256:abc123",
				Config: &dockerspec.DockerOCIImageConfig{
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode2"},
				},
			}, nil
		},
	})

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	createdSb := &msbtest.MockSandbox{
		Name_:    vm.ProjectVMName(key),
		FSValue_: msbtest.NewTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	// No sandbox handle is registered, so GetSandbox reports "not found" and
	// PrepareSandbox creates the VM this run.
	mock := &msbtest.MockMsbClient{
		ImageGetFn:     func(_ context.Context, _ string) error { return nil },
		CreatedSandbox: createdSb,
		Volumes:        []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbtest.WithMsbMock(t, mock)

	if err := seedHomeState(key, state.HomeState{
		HomeVolume:   "home-vol",
		ImageDigest:  "sha256:abc123",
		AgentVersion: "1.5.0",
		AgentSource:  state.AgentSourceTool,
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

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
	if !reflect.DeepEqual(loaded, spec.Secrets) {
		t.Errorf("handed-over secrets = %#v, want the ones the VM is created with", loaded)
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
	env, fingerprints, err := loadEnvFingerprints(options.RunOptions{}, &ui)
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
		context.Background(), nil, nil, state.Key{Slug: "slug", Agent: "opencode2"},
		image.ImageInfo{}, true, options.RunOptions{}, &ui,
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
	_, _, err := loadEnvFingerprints(opts, &ui)
	require.NoError(t, err)

	want := configpaths.ConfigScopes(configpaths.Get(), opts.ConfigSlug)
	if !slices.Equal(got, want) {
		t.Errorf("host defaults received scopes %#v, want %#v", got, want)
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

	origUpgradeInfo := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.5.0", nil }
	t.Cleanup(func() { agentLatestVersion = origUpgradeInfo })

	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, _ string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{
				ID: "sha256:abc123",
				Config: &dockerspec.DockerOCIImageConfig{
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode2"},
				},
			}, nil
		},
	})

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	createdSb := &msbtest.MockSandbox{
		Name_:    vm.ProjectVMName(key),
		FSValue_: msbtest.NewTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	mock := &msbtest.MockMsbClient{
		ImageGetFn:     func(_ context.Context, _ string) error { return nil },
		CreatedSandbox: createdSb,
		Volumes:        []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbtest.WithMsbMock(t, mock)

	if err := seedHomeState(key, state.HomeState{
		HomeVolume:   "home-vol",
		ImageDigest:  "sha256:abc123",
		AgentVersion: "1.5.0",
		AgentSource:  state.AgentSourceTool,
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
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
	origUpgradeInfo := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.0.0", nil }
	t.Cleanup(func() { agentLatestVersion = origUpgradeInfo })

	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, _ string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{
				ID: "sha256:abc123",
				Config: &dockerspec.DockerOCIImageConfig{
					Env:    []string{"PATH=/usr/bin"},
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode2"},
				},
			}, nil
		},
	})

	slug := git.MustCheckoutSlug()
	vmFS := msbtest.NewTestFS(nil)
	connectSb := &msbtest.MockSandbox{Name_: "vm", FSValue_: vmFS, ShellOut: map[string]msb.ShellResult{
		dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
	}}
	sh := &msbtest.MockSandboxHandle{
		Name_:     vm.ProjectVMName(state.Key{Slug: slug, Agent: "opencode2"}),
		Status_:   msb.SandboxStatusStopped,
		ConnectSb: connectSb,
		StartSb:   connectSb,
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
		state.Key{Slug: slug, Agent: "opencode2"},
		state.HomeState{
			HomeVolume:   "home-vol",
			ImageDigest:  "sha256:abc123",
			AgentVersion: "1.0.0",
			AgentSource:  state.AgentSourceTool,
		},
	)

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

	origUpgradeInfo := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.5.0", nil }
	t.Cleanup(func() { agentLatestVersion = origUpgradeInfo })

	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, _ string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{
				ID: "sha256:abc123",
				Config: &dockerspec.DockerOCIImageConfig{
					Env:    []string{"PATH=/usr/bin"},
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode2"},
				},
			}, nil
		},
	})

	slug := git.MustCheckoutSlug()
	vmFS := msbtest.NewTestFS(nil)
	connectSb := &msbtest.MockSandbox{Name_: "vm", FSValue_: vmFS, ShellOut: map[string]msb.ShellResult{
		dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
	}}
	sh := &msbtest.MockSandboxHandle{
		Name_:     vm.ProjectVMName(state.Key{Slug: slug, Agent: "opencode2"}),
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
	resolutions := msbtest.WithCountingMsbMock(t, mock)

	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode2"},
		state.HomeState{
			HomeVolume:   "home-vol",
			ImageDigest:  "sha256:abc123",
			AgentVersion: "1.5.0",
			AgentSource:  state.AgentSourceTool,
		},
	)

	var offeredWith msb.Client
	origOffer := offerRuntimeHomeMigration
	offerRuntimeHomeMigration = func(_ context.Context, c msb.Client, _ termio.UI) error {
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

	origUpgradeInfo := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.5.0", nil }
	t.Cleanup(func() { agentLatestVersion = origUpgradeInfo })

	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, _ string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{
				ID: "sha256:abc123",
				Config: &dockerspec.DockerOCIImageConfig{
					Env:    []string{"PATH=/usr/bin"},
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode2"},
				},
			}, nil
		},
	})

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
	offerRuntimeHomeMigration = func(_ context.Context, _ msb.Client, _ termio.UI) error {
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

	origUpgradeInfo := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.5.0", nil }
	t.Cleanup(func() { agentLatestVersion = origUpgradeInfo })

	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, _ string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{
				ID: "sha256:abc123",
				Config: &dockerspec.DockerOCIImageConfig{
					Env:    []string{"PATH=/usr/bin"},
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode2"},
				},
			}, nil
		},
	})

	slug := git.MustCheckoutSlug()
	vmFS := msbtest.NewTestFS(nil)
	connectSb := &msbtest.MockSandbox{Name_: "vm", FSValue_: vmFS, ShellOut: map[string]msb.ShellResult{
		dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
	}}
	sh := &msbtest.MockSandboxHandle{
		Name_:     vm.ProjectVMName(state.Key{Slug: slug, Agent: "opencode2"}),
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
		state.Key{Slug: slug, Agent: "opencode2"},
		state.HomeState{
			HomeVolume:   "home-vol",
			ImageDigest:  "sha256:abc123",
			AgentVersion: "1.5.0",
			AgentSource:  state.AgentSourceTool,
		},
	)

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
// process CWD, and an outside worktree whose .git records an absolute shared git
// dir would add the shared-git-dir bind, so the recorded mount set would depend
// on where the suite runs.
func TestPrepareSandboxPersistsMountFingerprintOnVMCreation(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(testutil.InitRepo(t))

	origUpgradeInfo := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.5.0", nil }
	t.Cleanup(func() { agentLatestVersion = origUpgradeInfo })

	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, _ string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{
				ID: "sha256:abc123",
				Config: &dockerspec.DockerOCIImageConfig{
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode2"},
				},
			}, nil
		},
	})

	slug := git.MustCheckoutSlug()
	vmFS := msbtest.NewTestFS(nil)
	createdSb := &msbtest.MockSandbox{
		Name_:    vm.ProjectVMName(state.Key{Slug: slug, Agent: "opencode2"}),
		FSValue_: vmFS,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	// No sandbox handle is registered, so GetSandbox reports "not found" and
	// PrepareSandbox takes the create path (boot == vm.VMBootCreated).
	mock := &msbtest.MockMsbClient{
		ImageGetFn:     func(_ context.Context, _ string) error { return nil },
		CreatedSandbox: createdSb,
		Volumes:        []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbtest.WithMsbMock(t, mock)

	if err := seedHomeState(state.Key{Slug: slug, Agent: "opencode2"}, state.HomeState{
		HomeVolume:   "home-vol",
		ImageDigest:  "sha256:abc123",
		AgentVersion: "1.5.0",
		AgentSource:  state.AgentSourceTool,
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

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

	st, err := state.ReadState(state.Key{Slug: slug, Agent: "opencode2"})
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if st.MountState.Hash != mounts.Fingerprint(mnts) {
		t.Errorf("MountState.Hash = %q, want %q", st.MountState.Hash, mounts.Fingerprint(mnts))
	}
	if !slices.Equal(st.MountState.Entries, mounts.Describe(mnts)) {
		t.Errorf("MountState.Entries = %v, want %v", st.MountState.Entries, mounts.Describe(mnts))
	}
}

// TestPrepareSandboxRecordsBakedAgentVersion verifies that a run records the
// release baked into the runner image as this project's upgrade baseline. The
// image label is the authority: the resolver's own release deliberately differs,
// so a baseline taken from the build resolution would record the wrong value.
// This is the writer of record for profiles without an in-VM version probe
// (opencode2), whose boot-time provenance cannot fill the baseline.
func TestPrepareSandboxRecordsBakedAgentVersion(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	withMockBuildVersionResolver(t, func(_ context.Context, _ agent.Agent, _ string) (string, error) {
		return "9.9.9", nil
	})
	origUpgradeInfo := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "", nil }
	t.Cleanup(func() { agentLatestVersion = origUpgradeInfo })

	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, _ string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{
				ID: "sha256:abc123",
				Config: &dockerspec.DockerOCIImageConfig{
					Labels: map[string]string{"org.agents-sandbox.identity.agent-version": "2.0.0"},
				},
			}, nil
		},
	})

	slug := git.MustCheckoutSlug()
	vmFS := msbtest.NewTestFS(nil)
	createdSb := &msbtest.MockSandbox{
		Name_:    vm.ProjectVMName(state.Key{Slug: slug, Agent: "opencode2"}),
		FSValue_: vmFS,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	mock := &msbtest.MockMsbClient{
		ImageGetFn:     func(_ context.Context, _ string) error { return nil },
		CreatedSandbox: createdSb,
		Volumes:        []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbtest.WithMsbMock(t, mock)

	k := state.Key{Slug: slug, Agent: "opencode2"}
	// No agent_version recorded: recording must fill it from the baked image.
	if err := seedHomeState(k, state.HomeState{HomeVolume: "home-vol", ImageDigest: "sha256:abc123"}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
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

	origUpgradeInfo := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.5.0", nil }
	t.Cleanup(func() { agentLatestVersion = origUpgradeInfo })

	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, _ string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{
				ID: "sha256:abc123",
				Config: &dockerspec.DockerOCIImageConfig{
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode2"},
				},
			}, nil
		},
	})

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
		ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: msbtest.NewTestFS(nil), ShellOut: shellOut},
		Mounts: map[string]msb.MountConfig{
			mounts.TmpMountPath: msb.Mount.Tmpfs(msb.TmpfsOptions{SizeMiB: 1024}),
			mounts.WorkspaceMountPath: msb.Mount.Bind(
				"/host/repo",
				msb.MountOptions{QuotaMiB: options.DefaultWorkspaceQuotaMiB},
			),
			mounts.VMHomeDir: msb.Mount.Named("home-vol", msb.MountOptions{}),
		},
	}
	createdSb := &msbtest.MockSandbox{Name_: vm.ProjectVMName(k), FSValue_: msbtest.NewTestFS(nil), ShellOut: shellOut}
	mock := &msbtest.MockMsbClient{
		ImageGetFn:     func(_ context.Context, _ string) error { return nil },
		CreatedSandbox: createdSb,
		Volumes:        []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	// After the VM is destroyed, GetSandbox must report it gone so the create path
	// runs; a static handle would leave the mock attaching to the old VM.
	mock.GetSandboxFn = func(_ context.Context, _ string) (msb.SandboxHandle, error) {
		if existing.DidDestroy() {
			return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: vm.ProjectVMName(k)}
		}
		return existing, nil
	}
	msbtest.WithMsbMock(t, mock)

	opts := options.RunOptions{Agent: "opencode2", TmpSize: "2G"}
	seedUI := termiotest.NewTestMock(t)
	_, fingerprints, err := loadEnvFingerprints(opts, &seedUI)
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
	existing.ConnectSb = &msbtest.MockSandbox{Name_: "vm", FSValue_: msbtest.NewTestFS(nil), ShellOut: shellOut}
	createdSb := &msbtest.MockSandbox{Name_: vm.ProjectVMName(k), FSValue_: msbtest.NewTestFS(nil), ShellOut: shellOut}
	mock := &msbtest.MockMsbClient{
		ImageGetFn:     func(_ context.Context, _ string) error { return nil },
		CreatedSandbox: createdSb,
		Volumes:        []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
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
	if got := kept.ImageDigest(); got != "sha256:old" {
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
	if got := recreated.ImageDigest(); got != "sha256:new" {
		t.Errorf("ImageDigest() after recreating the VM = %q, want the planned sha256:new", got)
	}
	if !existing.DidDestroy() {
		t.Error("the existing VM was not destroyed for the confirmed image change")
	}
	persisted, err = state.ReadState(k)
	require.NoError(t, err)
	require.Nil(t, persisted.Learn)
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
	if got := firstSession.Key(); got != firstKey {
		t.Errorf("first session key = %+v, want %+v", got, firstKey)
	}
	if got := secondSession.Key(); got != secondKey {
		t.Errorf("second session key = %+v, want %+v", got, secondKey)
	}
}

func TestPrepareSandboxDryRunVMSkipsTheVM(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(testutil.InitRepo(t))

	origUpgradeInfo := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.5.0", nil }
	t.Cleanup(func() { agentLatestVersion = origUpgradeInfo })

	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, _ string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{
				ID: "sha256:abc123",
				Config: &dockerspec.DockerOCIImageConfig{
					Env:    []string{"PATH=/usr/bin"},
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode2"},
				},
			}, nil
		},
	})

	slug := git.MustCheckoutSlug()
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
	msbtest.WithMsbMock(t, mock)

	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode2"},
		state.HomeState{
			HomeVolume:   "home-vol",
			ImageDigest:  "sha256:abc123",
			AgentVersion: "1.5.0",
			AgentSource:  state.AgentSourceTool,
		},
	)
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
	if sess.Sandbox() != nil {
		t.Error("expected a nil sandbox for dry-run-vm")
	}
	if sess.Target() != "/workspace" {
		t.Errorf("expected default target /workspace, got %q", sess.Target())
	}
	if sess.GuestCWD() != "/workspace" {
		t.Errorf("expected guest CWD /workspace, got %q", sess.GuestCWD())
	}
	if generation := sess.ProvisioningGeneration(); generation != 0 {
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

	origUpgradeInfo := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.5.0", nil }
	t.Cleanup(func() { agentLatestVersion = origUpgradeInfo })

	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, _ string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{
				ID: "sha256:abc123",
				Config: &dockerspec.DockerOCIImageConfig{
					Env:    []string{"PATH=/usr/bin"},
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode2"},
				},
			}, nil
		},
	})

	mock := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error { return nil },
		ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{
				Env:    []string{"PATH=/usr/bin"},
				Labels: map[string]string{"org.agents-sandbox.agent": "opencode2"},
			}, nil
		},
		CreateVolumeFn: func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
			t.Errorf("dry-run-vm created home volume %q", name)
			return &msbtest.MockVolumeHandle{Name_: name}, nil
		},
	}
	msbtest.WithMsbMock(t, mock)

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(context.Background(), resolvedRunOptions(t, options.RunOptions{}), true, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox (dry-run-vm): %v", err)
	}
	defer sess.Cleanup()
	if sess.Sandbox() != nil {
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

	slug := git.MustCheckoutSlug()
	k := state.Key{Slug: slug, Agent: "opencode2"}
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
	msbtest.WithMsbMock(t, mock)

	if err := seedHomeState(k, state.HomeState{
		HomeVolume:   "home-vol",
		ImageDigest:  "sha256:abc123",
		AgentVersion: "1.5.0",
		AgentSource:  state.AgentSourceTool,
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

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
	if sess.ServeHostPort() == 0 {
		t.Error("expected a probed serve host port on the Session")
	}
}

// TestPrepareSandboxDryRunVMLaunchSubdirectory pins the guest working
// directory: launched from a repository subdirectory, the bound /workspace is
// the checkout root and the agent starts in the launched subdirectory.
func TestPrepareSandboxDryRunVMLaunchSubdirectory(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	origUpgradeInfo := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.5.0", nil }
	t.Cleanup(func() { agentLatestVersion = origUpgradeInfo })

	repo := testutil.InitRepo(t)
	sub := filepath.Join(repo, "internal", "foo")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", sub, err)
	}
	t.Chdir(sub)

	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, _ string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{
				ID: "sha256:abc123",
				Config: &dockerspec.DockerOCIImageConfig{
					Env:    []string{"PATH=/usr/bin"},
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode2"},
				},
			}, nil
		},
	})

	slug := git.MustCheckoutSlug()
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
	msbtest.WithMsbMock(t, mock)

	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode2"},
		state.HomeState{
			HomeVolume:   "home-vol",
			ImageDigest:  "sha256:abc123",
			AgentVersion: "1.5.0",
			AgentSource:  state.AgentSourceTool,
		},
	)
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
	if sess.Target() != "/workspace/internal/foo" {
		t.Errorf("expected target /workspace/internal/foo, got %q", sess.Target())
	}
	if sess.GuestCWD() != "/workspace/internal/foo" {
		t.Errorf("expected guest CWD /workspace/internal/foo, got %q", sess.GuestCWD())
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
				withMockBuildVersionResolver(
					t,
					func(context.Context, agent.Agent, string) (string, error) { return "", cause },
				)
				return arrangement{
					opts: sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
					ui:   nonInteractiveUI(t),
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
			wantLastStage: lifecycle.PlanReconfig,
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
				mock := &msbtest.MockMsbClient{
					ImageGetFn: func(context.Context, string) error { return nil },
					Volumes:    []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
				}
				mock.SetGotSandbox(&msbtest.MockSandboxHandle{
					Name_:     vm.ProjectVMName(k),
					Status_:   msb.SandboxStatusRunning,
					ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: msbtest.NewTestFS(nil), ShellErr: cause},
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

// installPrepareSandboxDockerMock wires the docker and agent-version mocks a
// PrepareSandbox run needs, and returns a pointer to the runner image tag the
// build inspected (the tag the pipeline resolved).
func installPrepareSandboxDockerMock(t *testing.T) *string {
	t.Helper()
	withMockAgentLatestVersion(t, "1.0.0")
	origUpgradeInfo := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.0.0", nil }
	t.Cleanup(func() { agentLatestVersion = origUpgradeInfo })

	inspectedTag := new(string)
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			*inspectedTag = ref
			return client.ImageInspectResult{
				ID: "sha256:abc123",
				Config: &dockerspec.DockerOCIImageConfig{
					Env:    []string{"PATH=/usr/bin"},
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode2"},
				},
			}, nil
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
					},
				},
			}, nil
		},
	})
	return &calls, &version, digest
}

// installPrepareSandboxMSBMock installs an msb mock whose project VM does not
// exist yet (so PrepareSandbox takes the create path) and whose created sandbox
// is usable by the daemon step.
func installPrepareSandboxMSBMock(t *testing.T) *msbtest.MockMsbClient {
	t.Helper()
	createdSb := &msbtest.MockSandbox{
		Name_:    "created-vm",
		FSValue_: msbtest.NewTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	mock := &msbtest.MockMsbClient{
		ImageGetFn:     func(_ context.Context, _ string) error { return nil },
		CreatedSandbox: createdSb,
		Volumes:        []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbtest.WithMsbMock(t, mock)
	return mock
}

// seedMatchingHomeState seeds a home state whose image/agent version matches the
// mocked image, so home resolution reuses the volume without prompting.
func seedMatchingHomeState(t *testing.T, k state.Key) {
	t.Helper()
	if err := seedHomeState(k, state.HomeState{
		HomeVolume:   "home-vol",
		ImageDigest:  "sha256:abc123",
		AgentVersion: "1.0.0",
		AgentSource:  state.AgentSourceTool,
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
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

	origUpgradeInfo := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.5.0", nil }
	t.Cleanup(func() { agentLatestVersion = origUpgradeInfo })

	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, _ string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{
				ID: digest,
				Config: &dockerspec.DockerOCIImageConfig{
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode2"},
				},
			}, nil
		},
	})
}

// existingProjectVMHandle is a running project VM handle backed by an empty
// sandbox, so the reconfig decision reads a live VM without any Docker or KVM.
func existingProjectVMHandle(k state.Key) *msbtest.MockSandboxHandle {
	return &msbtest.MockSandboxHandle{
		Name_:     vm.ProjectVMName(k),
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: msbtest.NewTestFS(nil)},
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

// withMockBuildVersionResolver overrides the release resolver PrepareSandbox
// injects into the image build, so a test can observe the requested version.
func withMockBuildVersionResolver(t *testing.T, resolve image.AgentVersionResolver) {
	t.Helper()
	orig := buildVersionResolver
	buildVersionResolver = resolve
	t.Cleanup(func() { buildVersionResolver = orig })
}

// TestPrepareSandboxServeOnlyPortExhausted covers the PlanReconfig stage's
// resolveServeHostPort error: a serve-only run whose user mappings claim the
// whole probe range aborts before any VM work rather than publishing the agent
// on a colliding port.
func TestPrepareSandboxServeOnlyPortExhausted(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	stubPrepareSandboxImage(t)

	k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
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
	msbtest.WithMsbMock(t, mock)

	if err := seedHomeState(k, state.HomeState{
		HomeVolume:   "home-vol",
		ImageDigest:  "sha256:abc123",
		AgentVersion: "1.5.0",
		AgentSource:  state.AgentSourceTool,
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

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
	_, generic, err := loadEnvFingerprints(options.RunOptions{}, &ui)
	require.NoError(t, err)
	_, withSlug, err := loadEnvFingerprints(options.RunOptions{ConfigSlug: "widget-bbb"}, &ui)
	require.NoError(t, err)

	if !reflect.DeepEqual(generic.Env, withSlug.Env) {
		t.Errorf("env fingerprint changed with an absent per-slug env file: %#v vs %#v", generic.Env, withSlug.Env)
	}
	if !reflect.DeepEqual(generic.Secret, withSlug.Secret) {
		t.Errorf(
			"secret fingerprint changed with absent per-slug secret files: %#v vs %#v",
			generic.Secret,
			withSlug.Secret,
		)
	}
}

// TestPrepareSandboxStopsBeforeTheVMOnAnUnapprovedRead pins the run-side stop: a
// project input read as changed or gone since its approval (here the env file,
// read after the image is ready) keeps the run from creating or starting the
// project VM. The home volume's prefill sandbox carries no project input.
func TestPrepareSandboxStopsBeforeTheVMOnAnUnapprovedRead(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withMockBuildVersionResolver(t, func(_ context.Context, _ agent.Agent, _ string) (string, error) {
		return "9.9.9", nil
	})
	origUpgradeInfo := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "", nil }
	t.Cleanup(func() { agentLatestVersion = origUpgradeInfo })
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, _ string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{ID: "sha256:abc123", Config: &dockerspec.DockerOCIImageConfig{}}, nil
		},
	})
	mock := &msbtest.MockMsbClient{
		ImageGetFn:     func(_ context.Context, _ string) error { return nil },
		CreatedSandbox: &msbtest.MockSandbox{FSValue_: msbtest.NewTestFS(nil)},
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
				sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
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
	generation, _ := learn.GuardProvisioning(k, policy, func() (map[string][]byte, bool) { return files, true })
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
				if generation := sess.ProvisioningGeneration(); generation == 0 || generation == seeded {
					t.Errorf("ProvisioningGeneration() = %d, want this run's new one", generation)
				}
				if sess.Target() == "" {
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
		ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: msbtest.NewTestFS(nil), ShellOut: shellOut},
	}
	existing.ConnectOrStartFn = func(context.Context) (msb.Sandbox, bool, error) {
		connectCalls++
		return existing.ConnectSb, false, nil
	}
	created := &msbtest.MockSandbox{
		Name_:    vm.ProjectVMName(key),
		FSValue_: msbtest.NewTestFS(nil),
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
	seedUI := termiotest.NewTestMock(t)
	_, fingerprints, err := loadEnvFingerprints(baseOpts, &seedUI)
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

func installBackgroundImageFixture(t *testing.T, baseOpts options.RunOptions) *backgroundImageFixture {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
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
	}
	newLabels := map[string]string{
		dockerfileIDLabel: desiredID,
		agentVersionLabel: "1.0.0",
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

func installFreshHomeStaleImageFixture(t *testing.T, latest string) *freshHomeStaleImageFixture {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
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
	}
	currentLabels := map[string]string{
		dockerfileIDLabel: desiredCurrentID,
		agentVersionLabel: "1.0.0",
	}
	upgradeLabels := map[string]string{
		dockerfileIDLabel: desiredUpgradeID,
		agentVersionLabel: "2.0.0",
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
	if got := sess.ImageDigest(); got != fixture.oldDigest {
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
		release, acquired, err := state.AcquirePendingImageJobLock(context.Background(), fixture.key)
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
		if got := sess.ImageDigest(); got != fixture.newDigest {
			t.Errorf("session ImageDigest = %q, want rebuilt %q", got, fixture.newDigest)
		}
	})

	t.Run("interactive upgrade dialog has no background choice", func(t *testing.T) {
		fixture := installUpgradeBackgroundFixture(t)
		release, acquired, err := state.AcquirePendingImageJobLock(context.Background(), fixture.key)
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
		if got := sess.ImageDigest(); got != fixture.newDigest {
			t.Errorf("session ImageDigest = %q, want built %q", got, fixture.newDigest)
		}
	})
}

func TestPrepareSandboxLivePendingUpgradeSuppressesDuplicateCause(t *testing.T) {
	fixture := installUpgradeBackgroundFixture(t)
	release, acquired, err := state.AcquirePendingImageJobLock(context.Background(), fixture.key)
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
	if got := sess.ImageDigest(); got != fixture.oldDigest {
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
	if sess.Sandbox() != nil {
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
	if got := sess.ImageDigest(); got != fixture.oldDigest {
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
	if sess.Sandbox() != nil {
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
	if got := sess.ImageDigest(); got != fixture.oldDigest {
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
	if got := sess.ImageDigest(); got != fixture.oldDigest {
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
	if got := sess.ImageDigest(); got != fixture.oldDigest {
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
	if got := second.ImageDigest(); got != fixture.newDigest {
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
	if got := sess.ImageDigest(); got != fixture.oldDigest {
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
	if !slices.Equal(images, []string{fixture.oldRef, fixture.newRef}) {
		t.Errorf("created project VM images = %v, want [%s %s]", images, fixture.oldRef, fixture.newRef)
	}
	if _, err := state.ReadPendingImage(fixture.key); !errors.Is(err, state.ErrPendingImageNotFound) {
		t.Errorf("pending marker after adoption = %v, want cleared", err)
	}
	if got := second.ImageDigest(); got != fixture.newDigest {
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
	if sess.Sandbox() != nil {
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
	if got := sess.ImageDigest(); got != fixture.oldDigest {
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
			release, acquired, lockErr := state.AcquirePendingImageJobLock(context.Background(), fixture.key)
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
					},
				},
			}, nil
		},
	})

	created := &msbtest.MockSandbox{
		Name_:    vm.ProjectVMName(key),
		FSValue_: msbtest.NewTestFS(nil),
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
	if got := sess.ImageDigest(); got != newDigest {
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
	if got := sess.ImageDigest(); got != fixture.upgradeDigest {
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
	if got := sess.ImageDigest(); got != fixture.oldDigest {
		t.Errorf("session ImageDigest = %q, want kept current %q", got, fixture.oldDigest)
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
	if got := sess.ImageDigest(); got != fixture.currentDigest {
		t.Errorf("session ImageDigest = %q, want rebuilt %q", got, fixture.currentDigest)
	}
}

func TestPrepareSandboxFreshHomeMigrationPendingFailsBeforeBuild(t *testing.T) {
	fixture := installFreshHomeStaleImageFixture(t, "1.0.0")
	opts := sandboxRunOptions(t, options.RunOptions{
		Agent: "opencode2",
		Seams: options.Seams{
			RuntimeHomeMigrationOffer: func(context.Context, msb.Client, termio.UI) error {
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
	oldLabels := map[string]string{dockerfileIDLabel: desiredCurrentID, agentVersionLabel: "1.0.0"}
	newLabels := map[string]string{dockerfileIDLabel: desiredUpgradeID, agentVersionLabel: "2.0.0"}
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
	if got := first.ImageDigest(); got != fixture.oldDigest {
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
	if got := second.ImageDigest(); got != fixture.newDigest {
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
	if got := sess.ImageDigest(); got != fixture.newDigest {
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
	if got := sess.ImageDigest(); got != fixture.newDigest {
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
	if got := sess.ImageDigest(); got != fixture.newDigest {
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
	if got := sess.ImageDigest(); got != fixture.oldDigest {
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
	if got := sess.ImageDigest(); got != fixture.oldDigest {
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
	if got := sess.ImageDigest(); got != fixture.newDigest {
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
	if got := sess.ImageDigest(); got != fixture.oldDigest {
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

// prepareVMForKeepAlive arranges a running mocked project VM so PrepareSandbox
// reaches setup-sandbox and returns a ready session.
func prepareVMForKeepAlive(t *testing.T, shellErr error) *msbtest.MockSandbox {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	stubPrepareSandboxImage(t)
	k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	connectSb := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: msbtest.NewTestFS(nil),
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

// TestPrepareSandboxReleasesKeepAliveOnSetupFailure pins that a failed
// setup-sandbox stops the startup keeper before PrepareSandbox returns its
// error, so no goroutine keeps touching a VM the run did not hand off.
func TestPrepareSandboxReleasesKeepAliveOnSetupFailure(t *testing.T) {
	prepareVMForKeepAlive(t, errors.New("shell boom"))
	stops := 0
	orig := startStartupKeepAlive
	startStartupKeepAlive = func(context.Context, msb.SandboxActivity, time.Duration) (func() error, error) {
		return func() error {
			stops++
			return nil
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
	if !reflect.DeepEqual(*after, want) {
		t.Errorf("failed background task changed state:\n got %+v\nwant %+v", *after, want)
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
	if got := sess.ImageDigest(); got != fixture.oldDigest {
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
