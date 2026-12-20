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
	"testing"
	"time"

	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/require"
	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/agent/agenttest"
	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/learn"
	"github.com/inoio/agents-sandbox/internal/sandbox/lifecycle"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/ports"
	"github.com/inoio/agents-sandbox/internal/sandbox/runtimemigration"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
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
			AgentVersion: "1.0.0",
			AgentSource:  state.AgentSourceTool,
		},
	)

	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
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

	if !contains(joinStrings(ui.VerboseCalls), "runner image rebuilt with a newer opencode2 version") {
		t.Errorf("expected a 'rebuilt with newer opencode2' verbose, got %v", ui.VerboseCalls)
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
	k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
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
		image.ImageInfo{}, "", true, options.RunOptions{}, &ui,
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
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("state = %+v, want fresh fingerprints and cleared pending record %+v", *got, want)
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
				withMockAgentLatestVersion(t, "1.9.6")
				return arrangement{
					opts: sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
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
					opts: sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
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
					opts: sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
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
					opts: sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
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
	stubPrepareSandboxImageWithEnv(t, digest, nil)
}

// stubPrepareSandboxImageWithEnv is stubPrepareSandboxImageDigest with an
// explicit Docker image environment, so a test can exercise the effective env
// merge of image ENV over host env.
func stubPrepareSandboxImageWithEnv(t *testing.T, digest string, imageEnv []string) {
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
					Env:    imageEnv,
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
	if err := run.RecordManagedBaseline(k, files, true, generation, policy); err != nil {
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

// liveFlowFingerprints computes the desired config fingerprints for a prepare
// flow test from the current host config paths and options, as ensureHomeStage
// does.
func liveFlowFingerprints(t *testing.T, opts options.RunOptions) state.Fingerprints {
	t.Helper()
	ui := termiotest.NewTestMock(t)
	_, fingerprints, err := loadEnvFingerprints(opts, &ui)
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

// TestPrepareSandboxLiveEnvModifyUpdatesRunningVM pins the end-to-end env-only
// live path: a running VM receives a NoRestart Modify with only the env diff
// (image ENV winning over host env), no destroy/create occurs, the daemon is
// force-restarted, and only EnvState changes in state.yaml.
func TestPrepareSandboxLiveEnvModifyUpdatesRunningVM(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(testutil.InitRepo(t))
	testutil.WriteFile(
		t,
		configpaths.Get().UserConfigDir(),
		configpaths.EnvFileName,
		"HOST_ENV=new\nIMAGE_DEFINED=host-loses\n",
	)
	stubPrepareSandboxImageWithEnv(t, "sha256:abc123", []string{"PATH=/usr/bin", "IMAGE_DEFINED=from-image"})

	k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	opts := sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"})
	fingerprints := liveFlowFingerprints(t, opts)
	seeded := state.HomeState{
		HomeVolume:      "home-vol",
		ImageDigest:     "sha256:abc123",
		AgentVersion:    "1.5.0",
		AgentSource:     state.AgentSourceTool,
		DockerSource:    "docker.io/library/alpine:3.20",
		OfferedVersions: []string{"1.0.0"},
		EnvState: state.EnvState{
			Hash:    "old-env",
			Entries: []string{"GONE", "HOST_ENV", "IMAGE_DEFINED", "PATH"},
		},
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
		ID_:       "vm-live-env",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: msbtest.NewTestFS(nil)},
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
		FSValue_:          msbtest.NewTestFS(nil),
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
	mock := &msbtest.MockMsbClient{
		ImageGetFn: func(context.Context, string) error { return nil },
		// liveHomeVolume and readLiveProjectVM both look up the held VM; the
		// live modify then re-resolves the fresh pre/post handles.
		GetSandboxFn: getSandboxSequence(existing, existing, pre, post),
		Volumes:      []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbtest.WithMsbMock(t, mock)

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(context.Background(), opts, false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	if sess == nil {
		t.Fatal("expected a non-nil session")
	}
	defer sess.Cleanup()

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
	if want := []string{"GONE"}; !slices.Equal(modify.EnvRemove, want) {
		t.Errorf("Modify EnvRemove = %v, want %v", modify.EnvRemove, want)
	}
	if len(*daemonCalls) != 1 {
		t.Fatalf("daemon launches = %d, want one force-restart launch", len(*daemonCalls))
	}
	assertDetachedHelperLaunch(t, *daemonCalls, opencodeProvider(t).DaemonCommand(false).Binary)
	if !contains(joinStrings(ui.InfoCalls), "serve restarting") {
		t.Errorf("infos = %v, want the daemon restart notice", ui.InfoCalls)
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := seeded
	want.EnvState = fingerprints.Env
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("state = %+v, want only EnvState updated to %+v and pending record cleared", *got, want)
	}
}

// TestPrepareSandboxLiveMountModifyRestartsRunningVM pins the end-to-end
// mount-only live path: a running VM receives a Restart Modify with only the
// extra-mount patch, no destroy/create occurs, the booted VM runs startup
// hooks and daemon setup, and only MountState changes in state.yaml.
func TestPrepareSandboxLiveMountModifyRestartsRunningVM(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(testutil.InitRepo(t))
	cp := configpaths.Get()
	testutil.WritePath(t, filepath.Join(cp.ProjectConfigDir(), "connect.sh"), "#!/bin/sh\necho hook\n")
	testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml",
		"home:\n"+
			"  .vpn/connect.sh:\n"+
			"    source: connect.sh\n"+
			"    hook: startup\n"+
			"    root: true\n")
	stubPrepareSandboxImage(t)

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

	k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	var healthProbes []guest.HTTPRequest
	opts := options.RunOptions{Agent: "opencode2", Mounts: desired}
	opts.Seams.DaemonHealth = func(_ context.Context, _ msb.Sandbox, req guest.HTTPRequest) (string, int, error) {
		healthProbes = append(healthProbes, req)
		if agenttest.IsOpencode2DaemonHealthRequest(req) {
			return `{"healthy":true,"version":"test"}`, 0, nil
		}
		return "", 0, nil
	}
	opts = sandboxRunOptions(t, opts)
	fingerprints := liveFlowFingerprints(t, opts)
	seeded := state.HomeState{
		HomeVolume:   "home-vol",
		ImageDigest:  "sha256:abc123",
		AgentVersion: "1.5.0",
		AgentSource:  state.AgentSourceTool,
		DockerSource: "docker.io/library/alpine:3.20",
		EnvState:     fingerprints.Env,
		SecretState:  fingerprints.Secret,
		NetworkState: fingerprints.Network,
		MountState:   state.BuildMountState(previous),
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	name := vm.ProjectVMName(k)
	existing := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-live-mount",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: msbtest.NewTestFS(nil)},
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   name,
		ID_:     "vm-live-mount",
		Status_: msb.SandboxStatusRunning,
		Mounts:  liveFlowMounts(previous),
	}
	wantSB := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: msbtest.NewTestFS(nil),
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
	mock := &msbtest.MockMsbClient{
		ImageGetFn:   func(context.Context, string) error { return nil },
		GetSandboxFn: getSandboxSequence(existing, existing, pre, post),
		Volumes:      []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbtest.WithMsbMock(t, mock)

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(context.Background(), opts, false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	if sess == nil {
		t.Fatal("expected a non-nil session")
	}
	defer sess.Cleanup()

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
	if !reflect.DeepEqual(modify.Mounts, wantMounts) {
		t.Errorf("Modify Mounts = %+v, want %+v", modify.Mounts, wantMounts)
	}
	if want := []string{"/removed"}; !slices.Equal(modify.MountsRemove, want) {
		t.Errorf("Modify MountsRemove = %v, want %v", modify.MountsRemove, want)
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
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := seeded
	want.MountState = fingerprints.Mount
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("state = %+v, want only MountState updated to %+v and pending record cleared", *got, want)
	}
}

// TestPrepareSandboxMixedEnvAndMountChangesRecreateVM pins that a mixed env and
// mount change keeps the recreate path and persists all desired fingerprints on
// VM creation.
func TestPrepareSandboxMixedEnvAndMountChangesRecreateVM(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(testutil.InitRepo(t))
	testutil.WriteFile(t, configpaths.Get().UserConfigDir(), configpaths.EnvFileName, "HOST_ENV=new\n")
	stubPrepareSandboxImage(t)

	oldSource := t.TempDir()
	newSource := t.TempDir()
	desired := mounts.Mounts{"/data": {Source: newSource}}
	previous := mounts.Mounts{"/data": {Source: oldSource}}

	k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	opts := sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", Mounts: desired})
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
		MountState:   state.BuildMountState(previous),
		PendingLiveModify: &state.PendingLiveModifyState{
			Kind: state.PendingLiveModifyMount, Token: "stale-mount-token",
		},
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	name := vm.ProjectVMName(k)
	existing := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-mixed",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: msbtest.NewTestFS(nil)},
	}
	createdSb := &msbtest.MockSandbox{
		Name_:    name,
		FSValue_: msbtest.NewTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	mock := &msbtest.MockMsbClient{
		ImageGetFn:     func(context.Context, string) error { return nil },
		CreatedSandbox: createdSb,
		Volumes:        []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
		GetSandboxFn: func(_ context.Context, _ string) (msb.SandboxHandle, error) {
			if existing.DidDestroy() {
				return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: name}
			}
			return existing, nil
		},
	}
	msbtest.WithMsbMock(t, mock)

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(context.Background(), opts, false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	if sess == nil {
		t.Fatal("expected a non-nil session")
	}
	defer sess.Cleanup()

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
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("state = %+v, want all desired fingerprints persisted and pending record cleared: %+v", *got, want)
	}
}

// TestPrepareSandboxFailedLiveEnvModifyFallsBackToRecreate pins that an
// unattended live env modify failure falls back to recreating the VM and
// persists all desired fingerprints on the created VM.
func TestPrepareSandboxFailedLiveEnvModifyFallsBackToRecreate(t *testing.T) {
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
		ID_:       "vm-env-fallback",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: msbtest.NewTestFS(nil)},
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
		FSValue_: msbtest.NewTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	mock := &msbtest.MockMsbClient{
		ImageGetFn:     func(context.Context, string) error { return nil },
		CreatedSandbox: createdSb,
		GetSandboxFn:   getSandboxSequence(existing, existing, pre),
		Volumes:        []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbtest.WithMsbMock(t, mock)

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(context.Background(), opts, false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	if sess == nil {
		t.Fatal("expected a non-nil session")
	}
	defer sess.Cleanup()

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
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := seeded
	want.EnvState = fingerprints.Env
	want.SecretState = fingerprints.Secret
	want.NetworkState = fingerprints.Network
	want.MountState = fingerprints.Mount
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("state = %+v, want all desired fingerprints persisted after recreate: %+v", *got, want)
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
		ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: msbtest.NewTestFS(nil)},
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
		FSValue_: msbtest.NewTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	mock := &msbtest.MockMsbClient{
		ImageGetFn:     func(context.Context, string) error { return nil },
		CreatedSandbox: createdSb,
		GetSandboxFn:   getSandboxSequence(existing, existing, pre),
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
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("state = %+v, want retried completion committing fingerprints %+v", *got, want)
	}
}

// TestPrepareSandboxAttachedLiveEnvFailureDefersWithoutRestart pins the
// attached-client env failure path end to end: after the user chose "Restart
// server", a failed live env modify warns, clears the restart action so setup
// does not restart the daemon, writes no fingerprint, and leaves the VM alone.
func TestPrepareSandboxAttachedLiveEnvFailureDefersWithoutRestart(t *testing.T) {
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
		EnvState:     state.EnvState{Hash: "old-env", Entries: []string{"HOST_ENV"}},
		SecretState:  fingerprints.Secret,
		NetworkState: fingerprints.Network,
		MountState:   fingerprints.Mount,
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	release, err := state.AcquireClientLease(k)
	if err != nil {
		t.Fatalf("AcquireClientLease: %v", err)
	}
	defer release()

	name := vm.ProjectVMName(k)
	daemonCalls := &[]msbtest.MockDetachedCall{}
	wantSB := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          msbtest.NewTestFS(nil),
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
	mock := &msbtest.MockMsbClient{
		ImageGetFn:   func(context.Context, string) error { return nil },
		GetSandboxFn: getSandboxSequence(existing, existing, pre),
		Volumes:      []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbtest.WithMsbMock(t, mock)

	prompted := false
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		if strings.Contains(prompt, "restarting the server") {
			prompted = true
			return "r", nil
		}
		return "k", nil
	}

	sess, err := PrepareSandbox(context.Background(), opts, false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	if sess == nil {
		t.Fatal("expected a non-nil session")
	}
	defer sess.Cleanup()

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
	got, err := state.ReadState(k)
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
	want := seeded
	want.PendingLiveModify = got.PendingLiveModify
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("state = %+v, want old fingerprints with durable env record %+v", *got, want)
	}
}

// TestPrepareSandboxStaleLiveFingerprintRepairedWithoutModify pins that a
// stale stored fingerprint whose live VM config already matches skips the
// recreate and the live Modify, repairs only that fingerprint, and does not
// stop/start the VM.
func TestPrepareSandboxStaleLiveFingerprintRepairedWithoutModify(t *testing.T) {
	t.Run("env", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		t.Chdir(testutil.InitRepo(t))
		testutil.WriteFile(t, configpaths.Get().UserConfigDir(), configpaths.EnvFileName, "HOST_ENV=new\n")
		cp := configpaths.Get()
		testutil.WritePath(t, filepath.Join(cp.ProjectConfigDir(), "connect.sh"), "#!/bin/sh\necho hook\n")
		testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml",
			"home:\n"+
				"  .vpn/connect.sh:\n"+
				"    source: connect.sh\n"+
				"    hook: startup\n"+
				"    root: true\n")
		stubPrepareSandboxImage(t)

		k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
		opts := sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"})
		fingerprints := liveFlowFingerprints(t, opts)
		seeded := state.HomeState{
			HomeVolume:   "home-vol",
			ImageDigest:  "sha256:abc123",
			AgentVersion: "1.5.0",
			AgentSource:  state.AgentSourceTool,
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
			ID_:       "vm-stale-env",
			Status_:   msb.SandboxStatusRunning,
			Cfg:       &msb.SandboxConfig{},
			ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: msbtest.NewTestFS(nil)},
		}
		pre := &msbtest.MockSandboxHandle{
			Name_:   name,
			ID_:     "vm-stale-env",
			Status_: msb.SandboxStatusRunning,
			Env:     map[string]string{"HOST_ENV": "new"},
		}
		wantSB := &msbtest.MockSandbox{
			Name_:    "vm",
			FSValue_: msbtest.NewTestFS(nil),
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
		mock := &msbtest.MockMsbClient{
			ImageGetFn:   func(context.Context, string) error { return nil },
			GetSandboxFn: getSandboxSequence(existing, existing, pre, post),
			Volumes:      []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
		}
		msbtest.WithMsbMock(t, mock)

		ui := termiotest.NewTestMock(t)
		sess, err := PrepareSandbox(context.Background(), opts, false, &ui)
		if err != nil {
			t.Fatalf("PrepareSandbox: %v", err)
		}
		if sess == nil {
			t.Fatal("expected a non-nil session")
		}
		defer sess.Cleanup()

		if len(pre.ModifiedOptions) != 0 {
			t.Errorf("Modify calls = %+v, want none when live env already matches", pre.ModifiedOptions)
		}
		if len(mock.CreatedSandboxes) != 0 || existing.DidDestroy() {
			t.Errorf("created %v, destroyed %v; want no recreate", mock.CreatedSandboxes, existing.DidDestroy())
		}
		if wantSB.ExecStreamCmd != "" {
			t.Errorf("startup hook ran (%q); want the running VM connected without a boot", wantSB.ExecStreamCmd)
		}
		got, err := state.ReadState(k)
		if err != nil {
			t.Fatalf("ReadState: %v", err)
		}
		want := seeded
		want.EnvState = fingerprints.Env
		if !reflect.DeepEqual(*got, want) {
			t.Errorf("state = %+v, want the stale EnvState repaired to %+v and the rest preserved", *got, want)
		}
	})

	t.Run("mounts", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		t.Chdir(testutil.InitRepo(t))
		cp := configpaths.Get()
		testutil.WritePath(t, filepath.Join(cp.ProjectConfigDir(), "connect.sh"), "#!/bin/sh\necho hook\n")
		testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml",
			"home:\n"+
				"  .vpn/connect.sh:\n"+
				"    source: connect.sh\n"+
				"    hook: startup\n"+
				"    root: true\n")
		stubPrepareSandboxImage(t)

		source := t.TempDir()
		desired := mounts.Mounts{"/data": {Source: source}}
		previous := mounts.Mounts{"/data": {Source: "/host/old"}}
		k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
		opts := sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", Mounts: desired})
		fingerprints := liveFlowFingerprints(t, opts)
		seeded := state.HomeState{
			HomeVolume:   "home-vol",
			ImageDigest:  "sha256:abc123",
			AgentVersion: "1.5.0",
			AgentSource:  state.AgentSourceTool,
			EnvState:     fingerprints.Env,
			SecretState:  fingerprints.Secret,
			NetworkState: fingerprints.Network,
			MountState:   state.BuildMountState(previous),
		}
		if err := seedHomeState(k, seeded); err != nil {
			t.Fatalf("seedHomeState: %v", err)
		}

		name := vm.ProjectVMName(k)
		existing := &msbtest.MockSandboxHandle{
			Name_:     name,
			ID_:       "vm-stale-mount",
			Status_:   msb.SandboxStatusRunning,
			Cfg:       &msb.SandboxConfig{},
			ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: msbtest.NewTestFS(nil)},
		}
		daemonCalls := &[]msbtest.MockDetachedCall{}
		wantSB := &msbtest.MockSandbox{
			Name_:             "vm",
			FSValue_:          msbtest.NewTestFS(nil),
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
		mock := &msbtest.MockMsbClient{
			ImageGetFn:   func(context.Context, string) error { return nil },
			GetSandboxFn: getSandboxSequence(existing, existing, pre),
			Volumes:      []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
		}
		msbtest.WithMsbMock(t, mock)

		ui := termiotest.NewTestMock(t)
		sess, err := PrepareSandbox(context.Background(), opts, false, &ui)
		if err != nil {
			t.Fatalf("PrepareSandbox: %v", err)
		}
		if sess == nil {
			t.Fatal("expected a non-nil session")
		}
		defer sess.Cleanup()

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
		got, err := state.ReadState(k)
		if err != nil {
			t.Fatalf("ReadState: %v", err)
		}
		want := seeded
		want.MountState = fingerprints.Mount
		if !reflect.DeepEqual(*got, want) {
			t.Errorf("state = %+v, want the stale MountState repaired to %+v and the rest preserved", *got, want)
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

// TestPrepareSandboxStaleMountFingerprintWithAgentConfigChangeRestartsDaemon
// pins the agent-config restart alongside a live mount decision: the live
// mounts already match (empty delta, no Modify), but the stale MountState and
// changed agent config still restart the daemon on the connected VM so the new
// config takes effect.
func TestPrepareSandboxStaleMountFingerprintWithAgentConfigChangeRestartsDaemon(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(testutil.InitRepo(t))
	cp := configpaths.Get()
	snippet := filepath.Join(
		configpathstest.CreateDir(filepath.Join(cp.UserConfigDir(), "opencode2")),
		"opencode-x.json5",
	)
	testutil.WritePath(t, snippet, `{"model":"new"}`)
	stubPrepareSandboxImage(t)

	source := t.TempDir()
	desired := mounts.Mounts{"/data": {Source: source}}
	previous := mounts.Mounts{"/data": {Source: "/host/old"}}
	k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	var healthProbes []guest.HTTPRequest
	opts := options.RunOptions{Agent: "opencode2", Mounts: desired}
	opts.Seams.DaemonHealth = func(_ context.Context, _ msb.Sandbox, req guest.HTTPRequest) (string, int, error) {
		healthProbes = append(healthProbes, req)
		if agenttest.IsOpencode2DaemonHealthRequest(req) {
			return `{"healthy":true,"version":"test"}`, 0, nil
		}
		return "", 0, nil
	}
	opts = sandboxRunOptions(t, opts)
	fingerprints := liveFlowFingerprints(t, opts)
	seeded := state.HomeState{
		HomeVolume:   "home-vol",
		ImageDigest:  "sha256:abc123",
		AgentVersion: "1.5.0",
		AgentSource:  state.AgentSourceTool,
		EnvState:     fingerprints.Env,
		SecretState:  fingerprints.Secret,
		NetworkState: fingerprints.Network,
		MountState:   state.BuildMountState(previous),
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	name := vm.ProjectVMName(k)
	oldFS := msbtest.NewTestFS(map[string][]byte{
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
		FSValue_:          msbtest.NewTestFS(nil),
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
	mock := &msbtest.MockMsbClient{
		ImageGetFn:   func(context.Context, string) error { return nil },
		GetSandboxFn: getSandboxSequence(existing, existing, pre),
		Volumes:      []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbtest.WithMsbMock(t, mock)

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(context.Background(), opts, false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	if sess == nil {
		t.Fatal("expected a non-nil session")
	}
	defer sess.Cleanup()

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
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := seeded
	want.MountState = fingerprints.Mount
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("state = %+v, want only MountState repaired to %+v and no pending live-modify record", *got, want)
	}
}

// TestPrepareSandboxPendingEnvRecordResumesLiveRestart pins that a persisted
// pending env record with current fingerprints reconciles through the normal
// live env path, runs the owed daemon restart even when the live env already
// matches, and commits the verified EnvState while clearing the record.
func TestPrepareSandboxPendingEnvRecordResumesLiveRestart(t *testing.T) {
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
		EnvState:     fingerprints.Env,
		SecretState:  fingerprints.Secret,
		NetworkState: fingerprints.Network,
		MountState:   fingerprints.Mount,
		PendingLiveModify: &state.PendingLiveModifyState{
			Kind: state.PendingLiveModifyEnv, Token: "old-env-token",
		},
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	daemonCalls := &[]msbtest.MockDetachedCall{}
	wantSB := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          msbtest.NewTestFS(nil),
		ExecDetachedCalls: daemonCalls,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	name := vm.ProjectVMName(k)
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
	mock := &msbtest.MockMsbClient{
		ImageGetFn:   func(context.Context, string) error { return nil },
		GetSandboxFn: getSandboxSequence(existing, existing, pre, post),
		Volumes:      []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbtest.WithMsbMock(t, mock)

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(context.Background(), opts, false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	if sess == nil {
		t.Fatal("expected a non-nil session")
	}
	defer sess.Cleanup()

	if len(pre.ModifiedOptions) != 0 {
		t.Errorf("Modify calls = %+v, want none when live env already matches", pre.ModifiedOptions)
	}
	if len(mock.CreatedSandboxes) != 0 || existing.DidDestroy() {
		t.Errorf("created %v, destroyed %v; want no recreate", mock.CreatedSandboxes, existing.DidDestroy())
	}
	if len(*daemonCalls) != 1 {
		t.Fatalf("daemon launches = %+v, want one resumed daemon restart", *daemonCalls)
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := seeded
	want.PendingLiveModify = nil
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("state = %+v, want %+v after resumed restart cleared the record", *got, want)
	}
}

// TestPrepareSandboxMountReconnectFailureLeavesPendingRecord pins that the
// pre-mutation mount record is durable before a Modify can restart the VM, and
// the verified MountState is not committed when reconnecting fails. A later
// launch with already-matching live mounts still runs boot setup, commits, and
// clears the record.
func TestPrepareSandboxMountReconnectFailureLeavesPendingRecord(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(testutil.InitRepo(t))
	cp := configpaths.Get()
	testutil.WritePath(t, filepath.Join(cp.ProjectConfigDir(), "connect.sh"), "#!/bin/sh\necho hook\n")
	testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml",
		"home:\n"+
			"  .vpn/connect.sh:\n"+
			"    source: connect.sh\n"+
			"    hook: startup\n"+
			"    root: true\n")
	stubPrepareSandboxImage(t)

	oldSource := t.TempDir()
	newSource := t.TempDir()
	desired := mounts.Mounts{"/data": {Source: newSource}}
	previous := mounts.Mounts{"/data": {Source: oldSource}}
	k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	opts := sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", Mounts: desired})
	fingerprints := liveFlowFingerprints(t, opts)
	seeded := state.HomeState{
		HomeVolume:   "home-vol",
		ImageDigest:  "sha256:abc123",
		AgentVersion: "1.5.0",
		AgentSource:  state.AgentSourceTool,
		DockerSource: "docker.io/library/alpine:3.20",
		EnvState:     fingerprints.Env,
		SecretState:  fingerprints.Secret,
		NetworkState: fingerprints.Network,
		MountState:   state.BuildMountState(previous),
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	name := vm.ProjectVMName(k)
	existing := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-mount-reconnect",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: msbtest.NewTestFS(nil)},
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
	mock := &msbtest.MockMsbClient{
		ImageGetFn:   func(context.Context, string) error { return nil },
		GetSandboxFn: getSandboxSequence(existing, existing, pre, post),
		Volumes:      []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbtest.WithMsbMock(t, mock)

	ui := termiotest.NewTestMock(t)
	if _, err := PrepareSandbox(context.Background(), opts, false, &ui); !errors.Is(err, connectErr) {
		t.Fatalf("PrepareSandbox error = %v, want reconnect failure %v", err, connectErr)
	}
	if existing.DidDestroy() || len(mock.CreatedSandboxes) != 0 {
		t.Errorf("destroyed=%v created=%v; want the existing VM kept", existing.DidDestroy(), mock.CreatedSandboxes)
	}
	got, err := state.ReadState(k)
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
	if !reflect.DeepEqual(got.MountState, seeded.MountState) {
		t.Errorf("MountState = %+v, want old verified %+v before setup completes", got.MountState, seeded.MountState)
	}

	// Second launch: live mounts already match desired, but the pending record
	// still runs boot-scoped setup and commits MountState before clearing it.
	daemonCalls := &[]msbtest.MockDetachedCall{}
	wantSB := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          msbtest.NewTestFS(nil),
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
	mockNext := &msbtest.MockMsbClient{
		ImageGetFn:   func(context.Context, string) error { return nil },
		GetSandboxFn: getSandboxSequence(existingNext, existingNext, preNext),
		Volumes:      []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbtest.WithMsbMock(t, mockNext)
	uiNext := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(context.Background(), opts, false, &uiNext)
	if err != nil {
		t.Fatalf("second launch PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if len(preNext.ModifiedOptions) != 0 {
		t.Errorf("second launch Modify calls = %+v, want none for matching mounts", preNext.ModifiedOptions)
	}
	if wantSB.ExecStreamCmd != "/home/dev/.vpn/connect.sh" {
		t.Errorf(
			"second launch startup hook command = %q, want the pending record to run boot setup",
			wantSB.ExecStreamCmd,
		)
	}
	got, err = state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState after second launch: %v", err)
	}
	want := seeded
	want.MountState = fingerprints.Mount
	want.PendingLiveModify = nil
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("state after second launch = %+v, want %+v", *got, want)
	}
}

// TestPrepareSandboxConnectedLaunchHonorsPendingMountRecord pins that a
// persisted pending mount record runs boot-scoped setup (startup hooks, dockerd,
// daemon) on a later connected launch even when the VM is running and its mount
// fingerprint is current, then commits and clears the record.
func TestPrepareSandboxConnectedLaunchHonorsPendingMountRecord(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(testutil.InitRepo(t))
	cp := configpaths.Get()
	testutil.WritePath(t, filepath.Join(cp.ProjectConfigDir(), "connect.sh"), "#!/bin/sh\necho hook\n")
	testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml",
		"home:\n"+
			"  .vpn/connect.sh:\n"+
			"    source: connect.sh\n"+
			"    hook: startup\n"+
			"    root: true\n")
	stubPrepareSandboxImage(t)

	source := t.TempDir()
	desired := mounts.Mounts{"/data": {Source: source}}
	k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	var healthProbes []guest.HTTPRequest
	opts := options.RunOptions{Agent: "opencode2", Mounts: desired}
	opts.Seams.DaemonHealth = func(_ context.Context, _ msb.Sandbox, req guest.HTTPRequest) (string, int, error) {
		healthProbes = append(healthProbes, req)
		if agenttest.IsOpencode2DaemonHealthRequest(req) {
			return `{"healthy":true,"version":"test"}`, 0, nil
		}
		return "", 0, nil
	}
	opts = sandboxRunOptions(t, opts)
	fingerprints := liveFlowFingerprints(t, opts)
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
		PendingLiveModify: &state.PendingLiveModifyState{
			Kind: state.PendingLiveModifyMount, Token: "old-mount-token",
		},
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	name := vm.ProjectVMName(k)
	wantSB := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: msbtest.NewTestFS(nil),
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
	mock := &msbtest.MockMsbClient{
		ImageGetFn:   func(context.Context, string) error { return nil },
		GetSandboxFn: getSandboxSequence(existing, existing, pre),
		Volumes:      []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbtest.WithMsbMock(t, mock)

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(context.Background(), opts, false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	if sess == nil {
		t.Fatal("expected a non-nil session")
	}
	defer sess.Cleanup()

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
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := seeded
	want.PendingLiveModify = nil
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("state = %+v, want %+v after pending mount setup completed", *got, want)
	}
}

// TestPrepareSandboxMountRevertedConfigReconcilesDespiteMatchingFingerprint pins
// the P1 mount-revert recovery: an applied mount change whose fingerprint save
// failed leaves the pre-mutation record; reverting the host config makes the
// persisted fingerprint match the desired mounts again, yet the pending record
// forces the next launch to compare live mounts, restore the old mount, run boot
// setup, and commit the fingerprint + clear the record.
func TestPrepareSandboxMountRevertedConfigReconcilesDespiteMatchingFingerprint(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(testutil.InitRepo(t))
	cp := configpaths.Get()
	testutil.WritePath(t, filepath.Join(cp.ProjectConfigDir(), "connect.sh"), "#!/bin/sh\necho hook\n")
	testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml",
		"home:\n"+
			"  .vpn/connect.sh:\n"+
			"    source: connect.sh\n"+
			"    hook: startup\n"+
			"    root: true\n")
	stubPrepareSandboxImage(t)

	oldSource := t.TempDir()
	newSource := t.TempDir()
	desired := mounts.Mounts{"/data": {Source: newSource}}
	previous := mounts.Mounts{"/data": {Source: oldSource}}
	k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	optsReverted := sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", Mounts: previous})
	optsDesired := sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", Mounts: desired})
	fingerprints := liveFlowFingerprints(t, optsReverted)
	seeded := state.HomeState{
		HomeVolume:   "home-vol",
		ImageDigest:  "sha256:abc123",
		AgentVersion: "1.5.0",
		AgentSource:  state.AgentSourceTool,
		DockerSource: "docker.io/library/alpine:3.20",
		EnvState:     fingerprints.Env,
		SecretState:  fingerprints.Secret,
		NetworkState: fingerprints.Network,
		MountState:   state.BuildMountState(previous),
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	name := vm.ProjectVMName(k)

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
		FSValue_: msbtest.NewTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	existing1 := &msbtest.MockSandboxHandle{
		Name_:     name,
		ID_:       "vm-mount-revert",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{},
		ConnectSb: &msbtest.MockSandbox{Name_: "vm", FSValue_: msbtest.NewTestFS(nil)},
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
	mock1 := &msbtest.MockMsbClient{
		ImageGetFn:   func(context.Context, string) error { return nil },
		GetSandboxFn: getSandboxSequence(existing1, existing1, pre1, post1),
		Volumes:      []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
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
	after1, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState after launch 1: %v", err)
	}
	if after1.PendingLiveModify == nil || after1.PendingLiveModify.Kind != state.PendingLiveModifyMount {
		t.Fatalf("state after launch 1 pending = %+v, want durable mount record", after1.PendingLiveModify)
	}
	if !reflect.DeepEqual(after1.MountState, seeded.MountState) {
		t.Fatalf("MountState after failed save = %+v, want old %+v", after1.MountState, seeded.MountState)
	}

	// Launch 2: config reverted to the old mounts, so the persisted fingerprint
	// matches desired. The pending record forces live comparison and restores the
	// old mount, runs boot setup, and commits MountState + clears the record.
	daemonCalls := &[]msbtest.MockDetachedCall{}
	wantSB2 := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          msbtest.NewTestFS(nil),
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
	mock2 := &msbtest.MockMsbClient{
		ImageGetFn:   func(context.Context, string) error { return nil },
		GetSandboxFn: getSandboxSequence(existing2, existing2, pre2, post2),
		Volumes:      []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbtest.WithMsbMock(t, mock2)
	ui2 := termiotest.NewTestMock(t)
	sess2, err := PrepareSandbox(context.Background(), optsReverted, false, &ui2)
	if err != nil {
		t.Fatalf("launch 2 PrepareSandbox: %v", err)
	}
	defer sess2.Cleanup()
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
	after2, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState after launch 2: %v", err)
	}
	want2 := seeded
	want2.PendingLiveModify = nil
	if !reflect.DeepEqual(*after2, want2) {
		t.Errorf("state after launch 2 = %+v, want %+v", *after2, want2)
	}
}

// TestPrepareSandboxEnvRevertedConfigReconcilesAndRestartsDaemon pins the env
// counterpart of the revert recovery: a live env change whose verified
// fingerprint save fails leaves the pending env record; reverting the host env
// makes the persisted EnvState match desired again, but the next launch still
// reconciles live env back to old and restarts the daemon before clearing.
func TestPrepareSandboxEnvRevertedConfigReconcilesAndRestartsDaemon(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(testutil.InitRepo(t))
	stubPrepareSandboxImage(t)

	envPath := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, envPath, configpaths.EnvFileName, "HOST_ENV=old\n")
	k := state.Key{Slug: git.MustCheckoutSlug(), Agent: "opencode2"}
	baseOpts := sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"})
	oldFingerprints := liveFlowFingerprints(t, baseOpts)
	testutil.WriteFile(t, envPath, configpaths.EnvFileName, "HOST_ENV=new\n")
	seeded := state.HomeState{
		HomeVolume:   "home-vol",
		ImageDigest:  "sha256:abc123",
		AgentVersion: "1.5.0",
		AgentSource:  state.AgentSourceTool,
		DockerSource: "docker.io/library/alpine:3.20",
		EnvState:     oldFingerprints.Env,
		SecretState:  oldFingerprints.Secret,
		NetworkState: oldFingerprints.Network,
		MountState:   oldFingerprints.Mount,
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	name := vm.ProjectVMName(k)

	// Launch 1: Modify env to new, run the daemon restart, but fail the commit
	// that would write the new EnvState and clear the pending record.
	newFingerprints := liveFlowFingerprints(t, baseOpts)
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
		FSValue_:          msbtest.NewTestFS(nil),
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
	mock1 := &msbtest.MockMsbClient{
		ImageGetFn:   func(context.Context, string) error { return nil },
		GetSandboxFn: getSandboxSequence(existing1, existing1, pre1, post1),
		Volumes:      []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbtest.WithMsbMock(t, mock1)
	ui1 := termiotest.NewTestMock(t)
	sess1, err := PrepareSandbox(context.Background(), baseOpts, false, &ui1)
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
	after1, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState after launch 1: %v", err)
	}
	if after1.PendingLiveModify == nil || after1.PendingLiveModify.Kind != state.PendingLiveModifyEnv {
		t.Fatalf("state after launch 1 pending = %+v, want durable env record", after1.PendingLiveModify)
	}
	if !reflect.DeepEqual(after1.EnvState, oldFingerprints.Env) {
		t.Fatalf("EnvState after failed save = %+v, want old %+v", after1.EnvState, oldFingerprints.Env)
	}

	// Revert the host env back to old so the persisted EnvState matches desired.
	testutil.WriteFile(t, envPath, configpaths.EnvFileName, "HOST_ENV=old\n")
	daemonCalls2 := &[]msbtest.MockDetachedCall{}
	wantSB2 := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          msbtest.NewTestFS(nil),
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
	mock2 := &msbtest.MockMsbClient{
		ImageGetFn:   func(context.Context, string) error { return nil },
		GetSandboxFn: getSandboxSequence(existing2, existing2, pre2, post2),
		Volumes:      []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbtest.WithMsbMock(t, mock2)
	ui2 := termiotest.NewTestMock(t)
	sess2, err := PrepareSandbox(context.Background(), baseOpts, false, &ui2)
	if err != nil {
		t.Fatalf("launch 2 PrepareSandbox: %v", err)
	}
	defer sess2.Cleanup()
	if len(pre2.ModifiedOptions) != 1 {
		t.Fatalf("launch 2 Modify calls = %+v, want env reconciled despite matching fingerprint", pre2.ModifiedOptions)
	}
	if want := map[string]string{"HOST_ENV": "old"}; !reflect.DeepEqual(pre2.ModifiedOptions[0].Env, want) {
		t.Errorf("launch 2 Modify Env = %v, want %v", pre2.ModifiedOptions[0].Env, want)
	}
	if len(*daemonCalls2) != 1 {
		t.Errorf("launch 2 daemon launches = %+v, want one daemon restart", *daemonCalls2)
	}
	after2, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState after launch 2: %v", err)
	}
	want2 := seeded
	want2.PendingLiveModify = nil
	if !reflect.DeepEqual(*after2, want2) {
		t.Errorf("state after launch 2 = %+v, want %+v", *after2, want2)
	}
}

// TestPrepareSandboxFailedProvisioningLeavesPendingRecordAndOldFingerprint pins
// that a failed setup provisioning after a verified live modify does not commit
// the fingerprint or clear the pending record for the next launch.
func TestPrepareSandboxFailedProvisioningLeavesPendingRecordAndOldFingerprint(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(testutil.InitRepo(t))
	testutil.WriteFile(t, configpaths.Get().UserConfigDir(), configpaths.EnvFileName, "HOST_ENV=new\n")
	snippet := filepath.Join(
		configpathstest.CreateDir(filepath.Join(configpaths.Get().UserConfigDir(), "opencode2")),
		"opencode-x.json5",
	)
	testutil.WritePath(t, snippet, `{"model":"new"}`)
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
	daemonCalls := &[]msbtest.MockDetachedCall{}
	fs := msbtest.NewTestFS(nil)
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
	mock := &msbtest.MockMsbClient{
		ImageGetFn:   func(context.Context, string) error { return nil },
		GetSandboxFn: getSandboxSequence(existing, existing, pre, post),
		Volumes:      []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbtest.WithMsbMock(t, mock)
	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(context.Background(), opts, false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if len(pre.ModifiedOptions) != 1 {
		t.Fatalf("Modify calls = %+v, want one live env modify", pre.ModifiedOptions)
	}
	if len(*daemonCalls) != 0 {
		t.Errorf("daemon launches = %+v, want none after provisioning failed", *daemonCalls)
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.PendingLiveModify == nil || got.PendingLiveModify.Kind != state.PendingLiveModifyEnv ||
		got.PendingLiveModify.Token == "" {
		t.Fatalf("state pending record = %+v, want durable env record after provisioning failed", got.PendingLiveModify)
	}
	if !reflect.DeepEqual(got.EnvState, seeded.EnvState) {
		t.Errorf("EnvState = %+v, want old verified %+v after provisioning failed", got.EnvState, seeded.EnvState)
	}
}

// TestPrepareSandboxFailedDaemonRestartLeavesPendingRecordAndOldFingerprint
// pins that a failed daemon restart after a verified live env modify does not
// commit EnvState or clear the pending record, so the next launch retries.
func TestPrepareSandboxFailedDaemonRestartLeavesPendingRecordAndOldFingerprint(t *testing.T) {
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
	daemonErr := errors.New("daemon launch failed")
	wantSB := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: msbtest.NewTestFS(nil),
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
	mock := &msbtest.MockMsbClient{
		ImageGetFn:   func(context.Context, string) error { return nil },
		GetSandboxFn: getSandboxSequence(existing, existing, pre, post),
		Volumes:      []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbtest.WithMsbMock(t, mock)
	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(context.Background(), opts, false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
	if len(pre.ModifiedOptions) != 1 {
		t.Fatalf("Modify calls = %+v, want one live env modify", pre.ModifiedOptions)
	}
	if !contains(joinStrings(ui.WarnCalls), "daemon restart failed") {
		t.Errorf("warnings = %v, want the daemon restart failure warning", ui.WarnCalls)
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.PendingLiveModify == nil || got.PendingLiveModify.Kind != state.PendingLiveModifyEnv ||
		got.PendingLiveModify.Token == "" {
		t.Fatalf("state pending record = %+v, want durable env record after failed restart", got.PendingLiveModify)
	}
	if !reflect.DeepEqual(got.EnvState, seeded.EnvState) {
		t.Errorf("EnvState = %+v, want old verified %+v after failed restart", got.EnvState, seeded.EnvState)
	}
}

// TestPrepareSandboxPendingRecordWriteFailureDefersWithoutMutation pins that a
// failed pre-mutation pending-record write aborts before Modify or any daemon
// restart and follows the attached-env defer rule with no VM mutation.
func TestPrepareSandboxPendingRecordWriteFailureDefersWithoutMutation(t *testing.T) {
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
	release, err := state.AcquireClientLease(k)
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

	name := vm.ProjectVMName(k)
	daemonCalls := &[]msbtest.MockDetachedCall{}
	wantSB := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          msbtest.NewTestFS(nil),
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
	mock := &msbtest.MockMsbClient{
		ImageGetFn:   func(context.Context, string) error { return nil },
		GetSandboxFn: getSandboxSequence(existing, existing, pre),
		Volumes:      []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: "home-vol"}},
	}
	msbtest.WithMsbMock(t, mock)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		if strings.Contains(prompt, "restarting the server") {
			return "r", nil
		}
		return "k", nil
	}
	sess, err := PrepareSandbox(context.Background(), opts, false, &ui)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()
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
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if !reflect.DeepEqual(*got, seeded) {
		t.Errorf("state = %+v, want unchanged %+v after failed record write", *got, seeded)
	}
}
