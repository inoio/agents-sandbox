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
	"sync"
	"testing"
	"time"

	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/require"
	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/hostlock"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/lifecycle"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/runtimemigration"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretbinding"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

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
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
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
		Name_:     vm.ProjectVMName(state.Key{Slug: slug, Agent: "opencode"}),
		Status_:   msb.SandboxStatusRunning,
		ConnectSb: connectSb,
	}
	mock := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error { return nil },
		ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{
				Env:    []string{"PATH=/usr/bin"},
				Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
			}, nil
		},
		Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	mock.SetGotSandbox(sh)
	msbtest.WithMsbMock(t, mock)

	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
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
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode"}),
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

// TestPrepareSandboxUpgradeRebuildsImage pins that an accepted agent upgrade
// force-rebuilds the image and that the run reports the newer version being
// baked in.
func TestPrepareSandboxUpgradeRebuildsImage(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	origUpgradeInfo := agentLatestVersion
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) { return "1.9.6", nil }
	t.Cleanup(func() { agentLatestVersion = origUpgradeInfo })

	// The upgrade prompt accepts the rebuild, so shallUpgrade is true.
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(_ string, _ []termio.Choice, _ string) (string, error) {
			return "r", nil
		},
	}

	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageBuildFn: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
		ImageInspectFn: func(_ context.Context, _ string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{
				ID: "sha256:abc123",
				Config: &dockerspec.DockerOCIImageConfig{
					Env:    []string{"PATH=/usr/bin"},
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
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
		Name_:     vm.ProjectVMName(state.Key{Slug: slug, Agent: "opencode"}),
		Status_:   msb.SandboxStatusRunning,
		ConnectSb: connectSb,
	}
	mock := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error { return nil },
		ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{
				Env:    []string{"PATH=/usr/bin"},
				Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
			}, nil
		},
		Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	mock.SetGotSandbox(sh)
	msbtest.WithMsbMock(t, mock)

	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{
			HomeVolume:   "home-vol",
			ImageDigest:  "sha256:abc123",
			AgentVersion: "1.0.0",
			AgentSource:  state.AgentSourceTool,
		},
	)

	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode"}),
		false,
		ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	if sess == nil {
		t.Fatal("expected a non-nil session")
	}
	defer sess.Cleanup()

	if !contains(joinStrings(ui.VerboseCalls), "runner image rebuilt with a newer opencode version") {
		t.Errorf("expected a 'rebuilt with newer opencode' verbose, got %v", ui.VerboseCalls)
	}
}

// TestPrepareSandboxRecordsTheOfferedUpgradeOnAFreshProject pins that an
// upgrade offered before the project has any state is remembered once home
// resolution creates the state, so the next run does not offer the same
// release again.
func TestPrepareSandboxRecordsTheOfferedUpgradeOnAFreshProject(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(newOriginClone(t))
	installPrepareSandboxDockerMock(t)
	installPrepareSandboxMSBMock(t)
	withExistingAgentVersionValue(t, "1.0.0")
	withMockAgentLatestVersion(t, "1.9.6")
	k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode"}
	ui := termiotest.NewTestMock(t)

	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode"}),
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
		t.Errorf("offered versions = %v, want 1.9.6 recorded", hs.OfferedVersions)
	}
}

// TestPrepareSandboxLoadsHomeYamlOnce verifies that a full startup loads the
// home manifests exactly once: a missing host source is warned about a
// single time. This guards against the regression where config files were
// loaded twice (once in resolveReconfigDecision and once in vm.SetUpSandbox), which made
// the warning (and the underlying BuildHomeFilesWithModes computation) run twice.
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
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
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
		Name_:     vm.ProjectVMName(state.Key{Slug: slug, Agent: "opencode"}),
		Status_:   msb.SandboxStatusRunning,
		ConnectSb: connectSb,
	}
	mock := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error { return nil },
		ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{
				Env:    []string{"PATH=/usr/bin"},
				Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
			}, nil
		},
		Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	mock.SetGotSandbox(sh)
	msbtest.WithMsbMock(t, mock)

	// Seed home state so ResolveHomeVolume reuses the existing volume and
	// digest matches (no image-change home-volume prompt).
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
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
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode"}),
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
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
				},
			}, nil
		},
	})

	slug := git.MustCheckoutSlug()
	vmFS := msbtest.NewTestFS(nil)
	createdSb := &msbtest.MockSandbox{
		Name_:    vm.ProjectVMName(state.Key{Slug: slug, Agent: "opencode"}),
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

	if err := seedHomeState(state.Key{Slug: slug, Agent: "opencode"}, state.HomeState{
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
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode"}),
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
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
				},
			}, nil
		},
	})

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode"}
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
			Agent: "opencode",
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

// installOpencode2ReleaseImageMock stubs Docker's image build and inspect for
// a runner image running opencode2 with digest sha256:abc123.
func installOpencode2ReleaseImageMock(t *testing.T) {
	t.Helper()
	withMockAgentLatestVersion(t, "1.5.0")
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
}

// newReleaseCreatedProjectVMMock returns an msb mock with no existing project
// VM and a created sandbox the daemon step can use.
func newReleaseCreatedProjectVMMock(key state.Key) *msbtest.MockMsbClient {
	return &msbtest.MockMsbClient{
		ImageGetFn: func(context.Context, string) error { return nil },
		ImageInspectFn: func(context.Context, string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{
				Env:    []string{"PATH=/usr/bin"},
				Labels: map[string]string{"org.agents-sandbox.agent": "opencode2"},
			}, nil
		},
		CreatedSandbox: &msbtest.MockSandbox{
			Name_:    vm.ProjectVMName(key),
			FSValue_: msbtest.NewTestFS(nil),
			ShellOut: map[string]msb.ShellResult{
				dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
			},
		},
		Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
}

// seedReleasePrepareHomeState seeds the standard matching home state for a run.
func seedReleasePrepareHomeState(t *testing.T, key state.Key) {
	t.Helper()
	if err := seedHomeState(key, state.HomeState{
		HomeVolume:   "home-vol",
		ImageDigest:  "sha256:abc123",
		AgentVersion: "1.5.0",
		AgentSource:  state.AgentSourceTool,
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
}

// TestPrepareSandboxWaitsForTheInFlightSecretWriterAndReadsTheSettledState
// pins that a launch waits for a writer holding the slug lock and reads only
// the state the writer settles on.
func TestPrepareSandboxWaitsForTheInFlightSecretWriterAndReadsTheSettledState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	slug := git.MustRepoSlug()
	testutil.WriteFile(
		t,
		configpaths.Get().UserSlugConfigDir(slug),
		configpaths.EnvSecretFileName+".yaml",
		"TOKEN:\n  value: pre-seed\n  host: api.example.com\n",
	)
	installOpencode2ReleaseImageMock(t)

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	mock := newReleaseCreatedProjectVMMock(key)
	msbtest.WithMsbMock(t, mock)
	seedReleasePrepareHomeState(t, key)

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
			"TOKEN:\n  value: committed\n  host: api.example.com\n",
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
	require.Equal(t, "committed", spec.Secrets[0].Value)
}

// TestPrepareSandboxFailsBeforeStateOrVMMutationWhenTheSecretReadLockFails
// pins that a lock acquisition failure aborts the launch before any state
// write, home change, or VM mutation, and performs no unlocked read.
func TestPrepareSandboxFailsBeforeStateOrVMMutationWhenTheSecretReadLockFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withMockAgentLatestVersion(t, "1.5.0")
	installOpencode2ReleaseImageMock(t)

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	mock := newReleaseCreatedProjectVMMock(key)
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
	installOpencode2ReleaseImageMock(t)

	slug := git.MustRepoSlug()
	lockPath := filepath.Join(
		configpaths.Get().UserStateDir(), "locks", slug, secretbinding.LockName,
	)
	require.NoError(t, os.MkdirAll(filepath.Dir(lockPath), 0o700))
	holder, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Close() })
	require.NoError(t, hostlock.Exclusive(holder))

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	mock := newReleaseCreatedProjectVMMock(key)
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
// seed and the launch take the same per-slug lock sequentially.
func TestPrepareSandboxAcquiresTheSecretReadLockAfterASeedReleasesIt(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	slug := git.MustRepoSlug()
	installOpencode2ReleaseImageMock(t)

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	mock := newReleaseCreatedProjectVMMock(key)
	msbtest.WithMsbMock(t, mock)
	seedReleasePrepareHomeState(t, key)

	seedRelease, err := state.AcquireSlugLock(slug, secretbinding.LockName)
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
		context.Background(), nil, nil, state.Key{Slug: "slug", Agent: "opencode"},
		image.ImageInfo{}, "", true, options.RunOptions{ConfigSlug: testConfigSlug}, &ui,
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
	_, _, err := loadEnvFingerprints(context.Background(), opts, &ui)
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
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
				},
			}, nil
		},
	})

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode"}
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
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode"}),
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
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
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
		Name_:     vm.ProjectVMName(state.Key{Slug: slug, Agent: "opencode"}),
		Status_:   msb.SandboxStatusStopped,
		ConnectSb: connectSb,
		StartSb:   connectSb,
	}
	mock := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error { return nil },
		ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{
				Env:    []string{"PATH=/usr/bin"},
				Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
			}, nil
		},
		Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	mock.SetGotSandbox(sh)
	msbtest.WithMsbMock(t, mock)

	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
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
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode"}),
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
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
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
		Name_:     vm.ProjectVMName(state.Key{Slug: slug, Agent: "opencode"}),
		Status_:   msb.SandboxStatusRunning,
		ConnectSb: connectSb,
	}
	mock := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error { return nil },
		ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{
				Env:    []string{"PATH=/usr/bin"},
				Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
			}, nil
		},
		Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	mock.SetGotSandbox(sh)
	resolutions := msbtest.WithCountingMsbMock(t, mock)

	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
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
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode"}),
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
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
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
		state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode"},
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
		resolvedRunOptions(t, options.RunOptions{Agent: "opencode"}),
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
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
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
		Name_:     vm.ProjectVMName(state.Key{Slug: slug, Agent: "opencode"}),
		Status_:   msb.SandboxStatusRunning,
		ConnectSb: connectSb,
	}
	mock := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error { return nil },
		ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{
				Env:    []string{"PATH=/usr/bin"},
				Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
			}, nil
		},
		Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	mock.SetGotSandbox(sh)
	msbtest.WithMsbMock(t, mock)

	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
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
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode"}),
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
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
				},
			}, nil
		},
	})

	slug := git.MustCheckoutSlug()
	vmFS := msbtest.NewTestFS(nil)
	createdSb := &msbtest.MockSandbox{
		Name_:    vm.ProjectVMName(state.Key{Slug: slug, Agent: "opencode"}),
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

	if err := seedHomeState(state.Key{Slug: slug, Agent: "opencode"}, state.HomeState{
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
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode", Mounts: mnts}),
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

	st, err := state.ReadState(state.Key{Slug: slug, Agent: "opencode"})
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

func TestPrepareSandboxLeavesAgentConfigInConfiguredBindMountUntouched(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(testutil.InitRepo(t))

	installPrepareSandboxDockerMock(t)

	snippetDir := filepath.Join(configpaths.Get().UserConfigDir(), "opencode2")
	if err := os.MkdirAll(snippetDir, 0o750); err != nil {
		t.Fatalf("MkdirAll snippet dir: %v", err)
	}
	testutil.WritePath(t, filepath.Join(snippetDir, "opencode-test.jsonc"), `{"theme":"dark"}`)

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	mock := installPrepareSandboxMSBMock(t)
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
	fs := msbtest.NewTestFS(map[string][]byte{
		mainConfig:     []byte(mainContent),
		mainConfigBase: []byte(baseContent),
		siblingConfig:  []byte(siblingContent),
	})
	created.FSValue_ = fs
	seedMatchingHomeState(t, key)

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{
			Agent:  "opencode2",
			Mounts: mounts.Mounts{"/home/dev/.config/opencode": {Source: t.TempDir()}},
			Seams: options.Seams{DaemonHealth: func(
				_ context.Context, _ msb.Sandbox, _ string,
			) (string, int, error) {
				return `{"healthy":true,"version":"test"}`, 0, nil
			}},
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
		Name_:    vm.ProjectVMName(state.Key{Slug: slug, Agent: "opencode"}),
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

	k := state.Key{Slug: slug, Agent: "opencode"}
	// No agent_version recorded: recording must fill it from the baked image.
	if err := seedHomeState(k, state.HomeState{HomeVolume: "home-vol", ImageDigest: "sha256:abc123"}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode"}),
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
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
				},
			}, nil
		},
	})

	slug := git.MustCheckoutSlug()
	k := state.Key{Slug: slug, Agent: "opencode"}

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

	opts := options.RunOptions{Agent: "opencode", TmpSize: "2G", ConfigSlug: testConfigSlug}
	seedUI := termiotest.NewTestMock(t)
	_, fingerprints, err := loadEnvFingerprints(context.Background(), opts, &seedUI)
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
	k := state.Key{Slug: slug, Agent: "opencode"}
	shellOut := map[string]msb.ShellResult{dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil)}
	existing := existingProjectVMHandle(k)
	existing.Cfg = &msb.SandboxConfig{Image: "proj:opencode.old"}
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

	if err := seedHomeState(k, state.HomeState{
		HomeVolume:   "home-vol",
		ImageDigest:  "sha256:old",
		AgentVersion: "1.5.0",
		AgentSource:  state.AgentSourceTool,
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
	opts := sandboxRunOptions(t, options.RunOptions{Agent: "opencode", HomeVolumeOnImageChange: "keep"})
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
	k := state.Key{Slug: slug, Agent: "opencode"}
	shellOut := map[string]msb.ShellResult{dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil)}
	existing := existingProjectVMHandle(k)
	existing.Cfg = &msb.SandboxConfig{Image: "proj:opencode.old"}
	existing.Mounts = map[string]msb.MountConfig{
		mounts.VMHomeDir: msb.Mount.Named("home-vol", msb.MountOptions{}),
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

	if err := seedHomeState(k, state.HomeState{
		HomeVolume:   "home-vol",
		ImageDigest:  "sha256:old",
		AgentVersion: "1.5.0",
		AgentSource:  state.AgentSourceTool,
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	runOpts := sandboxRunOptions(t, options.RunOptions{
		Agent:                   "opencode",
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
	if first.ImageDigest() != "sha256:old" {
		t.Errorf("deferred session ImageDigest = %q, want the kept VM's sha256:old", first.ImageDigest())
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
	if second.ImageDigest() != "sha256:new" {
		t.Errorf("recreated session ImageDigest = %q, want sha256:new", second.ImageDigest())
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
	k := state.Key{Slug: slug, Agent: "opencode"}
	shellOut := map[string]msb.ShellResult{dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil)}
	existing := existingProjectVMHandle(k)
	existing.Cfg = &msb.SandboxConfig{Image: "proj:opencode.old"}
	existing.Mounts = map[string]msb.MountConfig{
		mounts.VMHomeDir: msb.Mount.Named("home-vol", msb.MountOptions{}),
	}
	existing.ConnectSb = &msbtest.MockSandbox{Name_: "vm", FSValue_: msbtest.NewTestFS(nil), ShellOut: shellOut}
	mock := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error { return nil },
		Volumes:    []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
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
		Agent:                   "opencode",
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
// state keeps the replacement volume so the next launch completes it.
func TestPrepareSandboxDeferredRecreateReportsTheKeptVMsMountedHome(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	stubPrepareSandboxImageDigest(t, "sha256:new")

	slug := git.MustCheckoutSlug()
	k := state.Key{Slug: slug, Agent: "opencode"}
	shellOut := map[string]msb.ShellResult{dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil)}
	existing := existingProjectVMHandle(k)
	existing.Cfg = &msb.SandboxConfig{Image: "proj:opencode.old"}
	existing.Mounts = map[string]msb.MountConfig{
		mounts.VMHomeDir: msb.Mount.Named("mounted-home", msb.MountOptions{}),
	}
	existing.ConnectSb = &msbtest.MockSandbox{Name_: "vm", FSValue_: msbtest.NewTestFS(nil), ShellOut: shellOut}
	createdSb := &msbtest.MockSandbox{Name_: vm.ProjectVMName(k), FSValue_: msbtest.NewTestFS(nil), ShellOut: shellOut}
	mock := &msbtest.MockMsbClient{
		ImageGetFn:     func(_ context.Context, _ string) error { return nil },
		CreatedSandbox: createdSb,
		Volumes: []msb.VolumeHandle{
			&msbtest.MockVolumeHandle{Name_: "recorded-home"},
			&msbtest.MockVolumeHandle{Name_: "mounted-home"},
		},
	}
	mock.GetSandboxFn = func(_ context.Context, _ string) (msb.SandboxHandle, error) {
		if existing.DidDestroy() {
			return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: vm.ProjectVMName(k)}
		}
		return existing, nil
	}
	msbtest.WithMsbMock(t, mock)

	if err := seedHomeState(k, state.HomeState{
		HomeVolume:   "recorded-home",
		ImageDigest:  "sha256:old",
		AgentVersion: "1.5.0",
		AgentSource:  state.AgentSourceTool,
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	runOpts := sandboxRunOptions(t, options.RunOptions{
		Agent:                   "opencode",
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
	if first.HomeVolume() != "mounted-home" {
		t.Errorf("deferred session HomeVolume = %q, want the kept VM's mounted-home", first.HomeVolume())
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
	if second.HomeVolume() != "recorded-home" {
		t.Errorf("recreated session HomeVolume = %q, want recorded-home", second.HomeVolume())
	}
	created := createdProjectVMConfig(t, mock, vm.ProjectVMName(k))
	if got := created.Mounts[mounts.VMHomeDir].Named; got != "recorded-home" {
		t.Errorf("recreated VM home mount = %q, want recorded-home", got)
	}
	persisted, err = state.ReadState(k)
	require.NoError(t, err)
	require.Equal(t, "recorded-home", persisted.HomeVolume)
	require.Equal(t, "sha256:new", persisted.ImageDigest)
}

// TestPrepareSandboxHomeVolumePromptQuitAborts pins that choosing quit at the
// home-volume prompt ends the run during plan-reconfig with the exit status,
// before any VM is destroyed or created.
func TestPrepareSandboxHomeVolumePromptQuitAborts(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	stubPrepareSandboxImageDigest(t, "sha256:new")

	slug := git.MustCheckoutSlug()
	k := state.Key{Slug: slug, Agent: "opencode"}
	shellOut := map[string]msb.ShellResult{dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil)}
	existing := existingProjectVMHandle(k)
	existing.Cfg = &msb.SandboxConfig{Image: "proj:opencode.old"}
	existing.Mounts = map[string]msb.MountConfig{
		mounts.VMHomeDir: msb.Mount.Named("home-vol", msb.MountOptions{}),
	}
	existing.ConnectSb = &msbtest.MockSandbox{Name_: "vm", FSValue_: msbtest.NewTestFS(nil), ShellOut: shellOut}
	mock := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error { return nil },
		Volumes:    []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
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
		Agent:                   "opencode",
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
	var commands []string
	healthProbes := 0
	opts := options.RunOptions{Seams: options.Seams{DaemonHealth: func(
		_ context.Context, _ msb.Sandbox, command string,
	) (string, int, error) {
		commands = append(commands, command)
		if command == provider.DaemonHealthCmd() {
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
	if !slices.Contains(commands, provider.DaemonHealthCmd()) {
		t.Errorf("default agent %q daemon health was not probed; commands = %v", agent.DefaultAgentName, commands)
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
	firstKey := state.Key{Slug: firstIdentity.CheckoutSlug, Agent: "opencode"}
	seedMatchingHomeState(t, firstKey)
	firstMock := installPrepareSandboxMSBMock(t)
	firstSession, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode"}),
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
	secondKey := state.Key{Slug: secondIdentity.CheckoutSlug, Agent: "opencode"}
	seedMatchingHomeState(t, secondKey)
	secondMock := installPrepareSandboxMSBMock(t)
	secondSession, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode"}),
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
	if firstTag != naming.DockerImageRef(firstIdentity.CheckoutSlug, "opencode") {
		t.Errorf("first clone image tag = %q, want the checkout-slug tag", firstTag)
	}
	if secondTag != naming.DockerImageRef(secondIdentity.CheckoutSlug, "opencode") {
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

// TestPrepareSandboxSkipVMKeepsLegacySlugWhileMigrationPending pins the
// read-only prepare: with the VM skipped, a pending migration prints the "would"
// notice and the rest of the pipeline keeps the legacy repo slug, so no
// post-migration artifact is presented as if the migration had run.
func TestPrepareSandboxSkipVMKeepsLegacySlugWhileMigrationPending(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	clone := newOriginClone(t)
	identity := mustIdentity(t, clone)
	if identity.RepoSlug == identity.CheckoutSlug {
		t.Fatalf("fixture must produce distinct repo/checkout slugs, both %q", identity.RepoSlug)
	}

	legacyKey := state.Key{Slug: identity.RepoSlug, Agent: "opencode"}
	seedMatchingHomeState(t, legacyKey)

	inspectedTag := installPrepareSandboxDockerMock(t)
	ui := termiotest.NewTestMock(t)
	t.Chdir(clone)
	installPrepareSandboxMSBMock(t)

	session, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode"}),
		true,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox (skip VM): %v", err)
	}
	defer session.Cleanup()

	notice := strings.Join(ui.WarnCalls, "\n")
	for _, want := range []string{
		"Would migrate this checkout to its own project identity",
		state.SlugDir(identity.RepoSlug),
		state.SlugDir(identity.CheckoutSlug),
	} {
		if !strings.Contains(notice, want) {
			t.Errorf("dry-run notice missing %q:\n%s", want, notice)
		}
	}
	if *inspectedTag != naming.DockerImageRef(identity.RepoSlug, "opencode") {
		t.Errorf("image tag = %q, want the legacy repo-slug tag %q",
			*inspectedTag, naming.DockerImageRef(identity.RepoSlug, "opencode"))
	}
	if session.Key().Slug != identity.RepoSlug {
		t.Errorf("session slug = %q, want the legacy repo slug %q", session.Key().Slug, identity.RepoSlug)
	}
	if statePresent(t, state.Key{Slug: identity.CheckoutSlug, Agent: "opencode"}) {
		t.Error("dry run moved state onto the checkout slug")
	}
}

// TestPrepareSandboxMigratesOnFirstRun pins the legacy-identity migration: with
// legacy state and a legacy VM present, the first run destroys the legacy VM,
// moves the state onto the checkout slug, and recreates the VM under the
// checkout name.
func TestPrepareSandboxMigratesOnFirstRun(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	clone := newOriginClone(t)
	identity := mustIdentity(t, clone)

	legacyKey := state.Key{Slug: identity.RepoSlug, Agent: "opencode"}
	checkoutKey := state.Key{Slug: identity.CheckoutSlug, Agent: "opencode"}
	seedMatchingHomeState(t, legacyKey)

	legacyHandle := &msbtest.MockSandboxHandle{
		Name_:     vm.ProjectVMName(legacyKey),
		Status_:   msb.SandboxStatusRunning,
		ConnectSb: msbtest.NewMockSandbox(msbtest.SandboxOpts{}),
	}
	inspectedTag := installPrepareSandboxDockerMock(t)
	ui := termiotest.NewTestMock(t)

	mock := installPrepareSandboxMSBMock(t)
	mock.GetSandboxFn = func(_ context.Context, name string) (msb.SandboxHandle, error) {
		if name == vm.ProjectVMName(legacyKey) {
			return legacyHandle, nil
		}
		return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: name}
	}

	t.Chdir(clone)
	session, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode"}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox (migrate): %v", err)
	}
	defer session.Cleanup()

	if !legacyHandle.Destroyed {
		t.Error("legacy origin-keyed VM was not destroyed")
	}
	if !statePresent(t, checkoutKey) {
		t.Error("state file did not arrive under the checkout slug")
	}
	if got := createdProjectVMNames(mock); len(got) != 1 || got[0] != vm.ProjectVMName(checkoutKey) {
		t.Errorf("created sandboxes = %v, want the checkout-slug name %q",
			got, vm.ProjectVMName(checkoutKey))
	}
	if *inspectedTag != naming.DockerImageRef(identity.CheckoutSlug, "opencode") {
		t.Errorf("image tag = %q, want the checkout-slug tag", *inspectedTag)
	}
	if session.Key() != checkoutKey {
		t.Errorf("session key = %+v, want %+v", session.Key(), checkoutKey)
	}
}

// TestPrepareSandboxRefusesAnUnparseableSecretFileBeforeAdoption pins that a
// secret file that cannot be parsed stops the run before the legacy-identity
// adoption destroys the legacy VM or moves its state.
func TestPrepareSandboxRefusesAnUnparseableSecretFileBeforeAdoption(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	clone := newOriginClone(t)
	identity := mustIdentity(t, clone)

	legacyKey := state.Key{Slug: identity.RepoSlug, Agent: "opencode"}
	seedMatchingHomeState(t, legacyKey)
	legacyHandle := &msbtest.MockSandboxHandle{
		Name_:     vm.ProjectVMName(legacyKey),
		Status_:   msb.SandboxStatusRunning,
		ConnectSb: msbtest.NewMockSandbox(msbtest.SandboxOpts{}),
	}
	installPrepareSandboxDockerMock(t)
	mock := installPrepareSandboxMSBMock(t)
	mock.GetSandboxFn = func(_ context.Context, name string) (msb.SandboxHandle, error) {
		if name == vm.ProjectVMName(legacyKey) {
			return legacyHandle, nil
		}
		return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: name}
	}
	secretFile := configpaths.ConfigScopes(configpaths.Get(), "")[0].EnvSecretYAMLFile()
	testutil.WritePath(t, secretFile, "API_KEY: [\n")

	t.Chdir(clone)
	ui := termiotest.NewTestMock(t)
	_, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode"}),
		false,
		&ui,
	)

	if err == nil || !strings.Contains(err.Error(), secretFile) {
		t.Fatalf("PrepareSandbox error = %v, want one naming %s", err, secretFile)
	}
	if legacyHandle.Destroyed {
		t.Error("legacy VM destroyed before the secret file was checked")
	}
	if !statePresent(t, legacyKey) {
		t.Error("legacy state moved before the secret file was checked")
	}
}

// TestPrepareSandboxAdoptionFailureReturnsError pins the fail-closed wiring on
// the run path: an unreadable legacy state aborts PrepareSandbox before it
// resolves a version, ensures an image, or creates a VM.
func TestPrepareSandboxAdoptionFailureReturnsError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	clone := newOriginClone(t)
	identity := mustIdentity(t, clone)
	t.Chdir(clone)
	installPrepareSandboxMSBMock(t)

	legacyDir := state.KeyDir(state.Key{Slug: identity.RepoSlug, Agent: "opencode"})
	if err := os.MkdirAll(legacyDir, 0o700); err != nil {
		t.Fatalf("create legacy state dir: %v", err)
	}
	testutil.WriteFile(t, legacyDir, "state.yaml", `": [`)

	ui := termiotest.NewTestMock(t)
	if _, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode"}),
		false,
		&ui,
	); err == nil ||
		!strings.Contains(err.Error(), "check for a pending legacy identity") {
		t.Fatalf(
			"PrepareSandbox with an unreadable legacy state: error = %v, want the fail-closed predicate error",
			err,
		)
	}
}

// TestPrepareSandboxDryRunVMSkipsTheVM pins that --dry-run-vm skips the VM
// lifecycle and attaches at the default workspace directory. It launches from a
// checkout root so the target is exactly /workspace regardless of where the
// test binary runs.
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
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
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
				Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
			}, nil
		},
		Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbtest.WithMsbMock(t, mock)

	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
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
	if sess.Sandbox() != nil {
		t.Error("expected a nil sandbox for dry-run-vm")
	}
	if sess.Target() != "/workspace" {
		t.Errorf("expected default target /workspace, got %q", sess.Target())
	}
	if sess.GuestCWD() != "/workspace" {
		t.Errorf("expected guest CWD /workspace, got %q", sess.GuestCWD())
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
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
				},
			}, nil
		},
	})

	mock := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error { return nil },
		ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{
				Env:    []string{"PATH=/usr/bin"},
				Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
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
	if sess.Sandbox() != nil {
		t.Error("expected a nil sandbox for dry-run-vm")
	}
	if len(mock.CreatedSandboxes) != 0 {
		t.Errorf("expected no prefill sandbox, got %d", len(mock.CreatedSandboxes))
	}
	k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode"}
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
	k := state.Key{Slug: slug, Agent: "opencode"}
	mock := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error { return nil },
		ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{
				Env:    []string{"PATH=/usr/bin"},
				Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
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
	opts := options.RunOptions{Agent: "opencode", ServeOnly: true}
	sess, err := PrepareSandbox(context.Background(), resolvedRunOptions(t, opts), true, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox (dry-run-vm, serve-only): %v", err)
	}
	if sess == nil {
		t.Fatal("expected a non-nil session")
	}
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
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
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
				Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
			}, nil
		},
		Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbtest.WithMsbMock(t, mock)

	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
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
		resolvedRunOptions(t, options.RunOptions{Agent: "opencode", Trace: trace}),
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
	projectKey := func() state.Key { return state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode"} }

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
					opts: sandboxRunOptions(t, options.RunOptions{Agent: "opencode"}),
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
				withMockAgentLatestVersion(t, "1.9.6")
				return arrangement{
					opts: sandboxRunOptions(t, options.RunOptions{Agent: "opencode"}),
					ui:   interactiveUI(t, func(string) (string, error) { return "", cause }),
				}
			},
			wantLastStage: lifecycle.ResolveVersion,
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
					opts: sandboxRunOptions(t, options.RunOptions{Agent: "opencode"}),
					ui:   nonInteractiveUI(t),
				}
			},
			wantLastStage: lifecycle.EnsureImage,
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
				// A real run: under skip-VM a fresh home volume is never created.
				return arrangement{
					opts: sandboxRunOptions(t, options.RunOptions{Agent: "opencode"}),
					ui:   nonInteractiveUI(t),
				}
			},
			wantLastStage: lifecycle.EnsureHome,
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
					opts: sandboxRunOptions(t, options.RunOptions{Agent: "opencode"}),
					ui:   nonInteractiveUI(t),
				}
			},
			wantLastStage: lifecycle.PlanReconfig,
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
					opts: sandboxRunOptions(t, options.RunOptions{Agent: "opencode"}),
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
						options.RunOptions{Agent: "opencode", HomeVolumeOnImageChange: "migrate"},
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
					opts: sandboxRunOptions(t, options.RunOptions{Agent: "opencode"}),
					ui:   nonInteractiveUI(t),
				}
			},
			wantLastStage: lifecycle.PlanReconfig,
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
					opts: sandboxRunOptions(t, options.RunOptions{Agent: "opencode", Seams: seams}),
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
					opts: sandboxRunOptions(t, options.RunOptions{Agent: "opencode"}),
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
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
				},
			}, nil
		},
	})
	return inspectedTag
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
					Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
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

// opencodeProvider returns the opencode profile's DaemonProvider so tests can
// build the exact commands the production path shells out with.
func opencodeProvider(t *testing.T) agent.DaemonProvider {
	t.Helper()
	p, ok := agent.AsDaemonProvider(opencodeAgent(t))
	if !ok {
		t.Fatal("opencode agent does not implement DaemonProvider")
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
	commands := []string{opencodeProvider(t).DaemonHealthCmd()}
	if opencode2, ok := agent.Lookup("opencode2"); ok {
		if provider, ok := agent.AsDaemonProvider(opencode2); ok {
			commands = append(commands, provider.DaemonHealthCmd())
		}
	}
	return options.Seams{DaemonHealth: func(_ context.Context, _ msb.Sandbox, command string) (string, int, error) {
		if slices.Contains(commands, command) {
			return `{"healthy":true,"version":"test"}`, 0, nil
		}
		return "", 0, nil
	}}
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

	k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode"}
	mock := &msbtest.MockMsbClient{
		ImageGetFn: func(_ context.Context, _ string) error { return nil },
		ImageInspectFn: func(_ context.Context, _ string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{
				Env:    []string{"PATH=/usr/bin"},
				Labels: map[string]string{"org.agents-sandbox.agent": "opencode"},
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
	opts := options.RunOptions{Agent: "opencode", ServeOnly: true, Ports: exhaustedPortMappings()}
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
	_, generic, err := loadEnvFingerprints(context.Background(), options.RunOptions{ConfigSlug: testConfigSlug}, &ui)
	require.NoError(t, err)
	_, withSlug, err := loadEnvFingerprints(context.Background(), options.RunOptions{ConfigSlug: "widget-bbb"}, &ui)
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
				sandboxRunOptions(t, options.RunOptions{Agent: "opencode"}),
				false,
				&ui,
			)
			if !errors.Is(err, projectguard.ErrNotApproved) {
				t.Fatalf("PrepareSandbox = %v, want ErrNotApproved", err)
			}
			projectVM := vm.ProjectVMName(state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode"})
			if slices.Contains(mock.CreatedSandboxes, projectVM) {
				t.Errorf("created the project VM %s after an unapproved read", projectVM)
			}
		})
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

// TestPrepareSandboxRefusesProvisioningWriteUnderBindMount pins that a home
// entry at or beneath a configured bind mount aborts at resolve-identity,
// before any state is written or VM is stopped, recreated, or created.
func TestPrepareSandboxRefusesProvisioningWriteUnderBindMount(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(testutil.InitRepo(t))
	stubPrepareSandboxImage(t)

	key := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	seedMatchingHomeState(t, key)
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
	resolvedMounts := mounts.Mounts{
		"/home/dev/.m2": {Source: mountSource, ConfigFile: configFile},
	}

	connectSandbox := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: msbtest.NewTestFS(nil),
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
	if !reflect.DeepEqual(beforeState, afterState) {
		t.Errorf("state changed on a refused configuration: before = %+v, after = %+v", beforeState, afterState)
	}
}
