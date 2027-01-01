package prepare

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/google/go-cmp/cmp"
	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/require"
	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/docslink"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/hostfigures"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/image/guestcmd/homemanifest"
	"github.com/inoio/agents-sandbox/internal/sandbox/learn"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/ports"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/resourceproposal"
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

// withGroupConfigScopes builds a real-path project under $HOME/group and
// returns the group's and project's absolute .agents-sandbox directories. The
// workspace-root locator reports the project root, so group discovery anchors
// there exactly as it does in production.
func withGroupConfigScopes(t *testing.T) (groupConfigDir, projectConfigDir string) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("EvalSymlinks(home): %v", err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	configpathstest.WithRealConfigPaths(t)

	groupRoot := filepath.Join(home, "group")
	groupConfigDir = filepath.Join(groupRoot, configpaths.ProjectConfigDir)
	projectRoot := filepath.Join(groupRoot, "proj")
	projectConfigDir = filepath.Join(projectRoot, configpaths.ProjectConfigDir)
	for _, dir := range []string{groupConfigDir, projectConfigDir} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("MkdirAll(%q): %v", dir, err)
		}
	}
	t.Chdir(projectRoot)
	configpathstest.WithWorkspaceRootLocator(t, func(string) (string, bool) {
		return projectRoot, true
	})
	return groupConfigDir, projectConfigDir
}

// TestLoadEnvFingerprintsIncludesGroupEnvAndSecrets pins the run-side env
// load: group env and secrets merge between generic user and project, and flow
// into the fingerprint the recreate path compares.
func TestLoadEnvFingerprintsIncludesGroupEnvAndSecrets(t *testing.T) {
	groupConfigDir, projectConfigDir := withGroupConfigScopes(t)
	testutil.WritePath(t, filepath.Join(groupConfigDir, configpaths.EnvFileName), "GROUP_ONLY=group\nSHARED=group\n")
	testutil.WritePath(
		t,
		filepath.Join(groupConfigDir, configpaths.EnvSecretFileName+".yaml"),
		"GROUP_SECRET:\n  value: group-secret\n  host: api.example.com\n",
	)
	testutil.WritePath(
		t,
		filepath.Join(projectConfigDir, configpaths.EnvFileName),
		"PROJECT_ONLY=project\nSHARED=project\n",
	)
	testutil.WritePath(
		t,
		filepath.Join(projectConfigDir, configpaths.EnvSecretFileName+".yaml"),
		"PROJECT_SECRET:\n  value: project-secret\n  host: api.example.com\n",
	)

	ui := termiotest.NewTestMock(t)
	env, fingerprints, err := loadEnvFingerprints(
		context.Background(),
		options.RunOptions{ConfigSlug: "widget-abc"},
		nil,
		&ui,
	)
	require.NoError(t, err)

	require.Equal(t, "group", env.Vars["GROUP_ONLY"])
	require.Equal(t, "project", env.Vars["SHARED"])
	require.Equal(t, "project", env.Vars["PROJECT_ONLY"])
	secrets := make(map[string]msb.SecretEntry, len(env.Secrets))
	for _, secret := range env.Secrets {
		secrets[secret.EnvVar] = secret
	}
	require.Equal(t, "group-secret", secrets["GROUP_SECRET"].Value)
	require.Equal(t, "project-secret", secrets["PROJECT_SECRET"].Value)
	require.Equal(t, state.BuildEnvState(env.Vars).Hash, fingerprints.Env.Hash)
	require.Equal(t, state.BuildSecretState(env.Secrets).Hash, fingerprints.Secret.Hash)
}

// TestLoadEnvFingerprintsKeepsGroupEnvAndSecretsWithoutProjectLayer pins that
// an unapproved project layer drops only the project scope; the group env and
// secrets still load.
func TestLoadEnvFingerprintsKeepsGroupEnvAndSecretsWithoutProjectLayer(t *testing.T) {
	groupConfigDir, projectConfigDir := withGroupConfigScopes(t)
	testutil.WritePath(t, filepath.Join(groupConfigDir, configpaths.EnvFileName), "GROUP_ONLY=group\n")
	testutil.WritePath(
		t,
		filepath.Join(groupConfigDir, configpaths.EnvSecretFileName+".yaml"),
		"GROUP_SECRET:\n  value: group-secret\n  host: api.example.com\n",
	)
	testutil.WritePath(t, filepath.Join(projectConfigDir, configpaths.EnvFileName), "PROJECT_ONLY=project\n")
	testutil.WritePath(
		t,
		filepath.Join(projectConfigDir, configpaths.EnvSecretFileName+".yaml"),
		"PROJECT_SECRET:\n  value: project-secret\n  host: api.example.com\n",
	)
	restore := configpaths.Use(func() configpaths.ConfigPaths {
		return configpaths.WithoutProjectLayer(configpaths.NewRealConfigPaths())
	})
	t.Cleanup(restore)

	ui := termiotest.NewTestMock(t)
	env, _, err := loadEnvFingerprints(context.Background(), options.RunOptions{ConfigSlug: "widget-abc"}, nil, &ui)
	require.NoError(t, err)
	require.Equal(t, "group", env.Vars["GROUP_ONLY"])
	require.NotContains(t, env.Vars, "PROJECT_ONLY")
	names := make(map[string]struct{}, len(env.Secrets))
	for _, secret := range env.Secrets {
		names[secret.EnvVar] = struct{}{}
	}
	require.Contains(t, names, "GROUP_SECRET")
	require.NotContains(t, names, "PROJECT_SECRET")
}

// TestLoadEnvFingerprintsHoldsTheSecretReadLockAroundReadAndDerive pins that
// the launch read takes the per-slug lock the automatic secret writers hold,
// keeps it through the env/secret load and fingerprint derivation, and releases
// it before returning.
func TestLoadEnvFingerprintsHoldsTheSecretReadLockAroundReadAndDerive(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	slug := "widget-abc"
	testutil.WriteFile(
		t,
		configpaths.Get().UserSlugConfigDir(slug),
		configpaths.EnvSecretFileName+".yaml",
		"TOKEN:\n  value: token-value\n  host: api.example.com\n",
	)
	var locked []string
	held := false
	released := false
	derivedWhileHeld := false
	restore := acquireSecretReadLock
	t.Cleanup(func() { acquireSecretReadLock = restore })
	acquireSecretReadLock = func(_ context.Context, slug, name string, _ func()) (func(), error) {
		locked = append(locked, slug+"/"+name)
		held = true
		return func() {
			held = false
			released = true
		}, nil
	}

	opts := options.RunOptions{
		ConfigSlug: slug,
		Seams: options.Seams{
			HostEnvDefaults: func([]configpaths.ConfigScope) map[string]string {
				derivedWhileHeld = held
				return nil
			},
		},
	}
	ui := termiotest.NewTestMock(t)
	env, fingerprints, err := loadEnvFingerprints(context.Background(), opts, nil, &ui)
	require.NoError(t, err)

	require.Equal(t, []string{slug + "/" + secretbinding.LockName}, locked)
	require.True(t, derivedWhileHeld, "the env/secret read and fingerprint derivation ran under the lock")
	require.True(t, released, "the lock was released after deriving the fingerprints")
	require.False(t, held)
	require.Equal(t, state.BuildSecretState(env.Secrets).Hash, fingerprints.Secret.Hash)
}

// TestLoadEnvFingerprintsSaysWhyItWaitsForTheSecretReadLock pins that the
// launch read shows the shared wait notice through its UI when another
// launcher holds the slug lock.
func TestLoadEnvFingerprintsSaysWhyItWaitsForTheSecretReadLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	slug := "widget-abc"
	restore := acquireSecretReadLock
	t.Cleanup(func() { acquireSecretReadLock = restore })
	acquireSecretReadLock = func(_ context.Context, _, _ string, onWait func()) (func(), error) {
		onWait()
		return func() {}, nil
	}

	ui := termiotest.NewTestMock(t)
	_, _, err := loadEnvFingerprints(context.Background(), options.RunOptions{ConfigSlug: slug}, nil, &ui)
	require.NoError(t, err)

	require.Equal(t, []string{secretbinding.LockWaitNotice(slug)}, ui.InfoCalls)
}

// TestLoadEnvFingerprintsReleasesTheSecretReadLockOnALoadFailure pins that a
// secret load failure still releases the lock it acquired.
func TestLoadEnvFingerprintsReleasesTheSecretReadLockOnALoadFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	slug := "widget-abc"
	secretFile := filepath.Join(
		configpaths.Get().UserSlugConfigDir(slug), configpaths.EnvSecretFileName+".yaml",
	)
	testutil.WritePath(t, secretFile, "API_KEY: [\n")
	released := 0
	restore := acquireSecretReadLock
	t.Cleanup(func() { acquireSecretReadLock = restore })
	acquireSecretReadLock = func(_ context.Context, _, _ string, _ func()) (func(), error) {
		return func() { released++ }, nil
	}

	ui := termiotest.NewTestMock(t)
	_, _, err := loadEnvFingerprints(context.Background(), options.RunOptions{ConfigSlug: slug}, nil, &ui)
	require.ErrorContains(t, err, secretFile)
	require.Equal(t, 1, released, "the lock was released after the failed load")
}

// TestLoadEnvFingerprintsFailsBeforeReadingWhenTheSecretReadLockFails pins that
// a lock acquisition failure fails the read instead of falling back to an
// unlocked read of the secret files.
func TestLoadEnvFingerprintsFailsBeforeReadingWhenTheSecretReadLockFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	slug := "widget-abc"
	secretFile := filepath.Join(
		configpaths.Get().UserSlugConfigDir(slug), configpaths.EnvSecretFileName+".yaml",
	)
	testutil.WritePath(t, secretFile, "API_KEY: [\n")
	lockErr := errors.New("lock unavailable")
	restore := acquireSecretReadLock
	t.Cleanup(func() { acquireSecretReadLock = restore })
	acquireSecretReadLock = func(_ context.Context, _, _ string, _ func()) (func(), error) {
		return nil, lockErr
	}

	ui := termiotest.NewTestMock(t)
	_, _, err := loadEnvFingerprints(context.Background(), options.RunOptions{ConfigSlug: slug}, nil, &ui)
	require.ErrorIs(t, err, lockErr)
	require.NotContains(t, err.Error(), secretFile, "the secret file was read after the lock failure")
}

// TestPrepareSandboxValidatesGroupSecretFiles pins the run-side preflight:
// a malformed group secret file fails before any lifecycle stage names the
// file, with or without the project layer.
func TestPrepareSandboxValidatesGroupSecretFiles(t *testing.T) {
	t.Run("with project layer", func(t *testing.T) {
		groupConfigDir, _ := withGroupConfigScopes(t)
		broken := filepath.Join(groupConfigDir, configpaths.EnvSecretFileName+".yaml")
		testutil.WritePath(t, broken, "API_KEY: [\n")
		dockertest.WithDockerMock(t, &dockertest.MockDockerClient{})
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
		ui := termiotest.NewTestMock(t)

		_, err := PrepareSandbox(
			context.Background(), options.RunOptions{ConfigSlug: "widget-abc"}, false, &ui,
		)
		require.Error(t, err)
		require.Contains(t, err.Error(), broken)
	})

	t.Run("without project layer", func(t *testing.T) {
		groupConfigDir, _ := withGroupConfigScopes(t)
		broken := filepath.Join(groupConfigDir, configpaths.EnvSecretFileName+".yaml")
		testutil.WritePath(t, broken, "API_KEY: [\n")
		restore := configpaths.Use(func() configpaths.ConfigPaths {
			return configpaths.WithoutProjectLayer(configpaths.NewRealConfigPaths())
		})
		t.Cleanup(restore)
		dockertest.WithDockerMock(t, &dockertest.MockDockerClient{})
		msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
		ui := termiotest.NewTestMock(t)

		_, err := PrepareSandbox(
			context.Background(), options.RunOptions{ConfigSlug: "widget-abc"}, false, &ui,
		)
		require.Error(t, err)
		require.Contains(t, err.Error(), broken)
	})
}

// TestRuntimeHomeMigrationOfferSeamResolution pins the seam contract: a nil
// options.Seams.RuntimeHomeMigrationOffer uses the production default
// (offerRuntimeHomeMigration), while a set field is used as-is.
func TestRuntimeHomeMigrationOfferSeamResolution(t *testing.T) {
	orig := offerRuntimeHomeMigration
	t.Cleanup(func() { offerRuntimeHomeMigration = orig })

	defaultErr := errors.New("production default offer")
	offerRuntimeHomeMigration = func(context.Context, msb.Client, runtimemigration.UI) error { return defaultErr }
	if err := runtimeHomeMigrationOffer(options.Seams{})(
		context.Background(), nil, &termiotest.Mock{},
	); !errors.Is(err, defaultErr) {
		t.Errorf("nil seam offer error = %v, want the production default %v", err, defaultErr)
	}

	seamErr := errors.New("injected offer")
	seam := func(context.Context, msb.Client, options.RuntimeHomeMigrationUI) error { return seamErr }
	if err := runtimeHomeMigrationOffer(options.Seams{RuntimeHomeMigrationOffer: seam})(
		context.Background(), nil, &termiotest.Mock{},
	); !errors.Is(err, seamErr) {
		t.Errorf("set seam offer error = %v, want %v", err, seamErr)
	}
}

// TestPlanReconfigStageWarnsAboutUnprovisionedConfigDirDependencies pins that
// plan-reconfig warns when the host opencode config dir declares dependencies
// the drop-in copy leaves behind (#288).
func TestPlanReconfigStageWarnsAboutUnprovisionedConfigDirDependencies(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	hostHome, err := configpaths.Get().UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	configDir := filepath.Join(hostHome, ".config", "opencode")
	if err := os.MkdirAll(configDir, 0o750); err != nil {
		t.Fatalf("create %s: %v", configDir, err)
	}
	manifest := filepath.Join(configDir, "package.json")
	if err := os.WriteFile(manifest, []byte(`{"dependencies": {"zod": "4.1.8"}}`), 0o600); err != nil {
		t.Fatalf("write %s: %v", manifest, err)
	}
	ui := termiotest.NewTestMock(t)
	client := &msbtest.MockMsbClient{}
	msbtest.WithMsbMock(t, client)
	session := sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)}
	home := preparedHome{
		client:     client,
		volumes:    volume.NewManager(docker.Get()),
		homeVolume: "vol",
		homeState:  state.HomeState{HomeVolume: "vol"},
	}

	if _, err := planReconfigForTest(t,
		context.Background(), configpaths.Get(), session, image.ImageInfo{}, home, false,
		options.RunOptions{Agent: "opencode2"}, &ui,
	); err != nil {
		t.Fatalf("planReconfigForTest: %v", err)
	}

	warned := false
	for _, warning := range ui.WarnCalls {
		if strings.Contains(warning, manifest) {
			warned = true
		}
	}
	if !warned {
		t.Errorf("no warning mentions %s; got: %v", manifest, ui.WarnCalls)
	}
}

// TestPlanReconfigStageLiveVMReadError pins the fail-closed lookup through the
// stage: a lookup error aborts plan-reconfig instead of planning against "no VM".
func TestPlanReconfigStageLiveVMReadError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	lookupErr := errors.New("msb unreachable")
	client := (&msbtest.MockMsbClient{}).SetGetSandboxErr(lookupErr)
	msbtest.WithMsbMock(t, client)
	provisionHostConfig := false
	opts := options.RunOptions{Agent: "opencode2", ProvisionHostConfig: &provisionHostConfig}
	session := sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)}
	home := preparedHome{client: client, volumes: volume.NewManager(docker.Get()), homeVolume: "vol"}

	_, err := planReconfigForTest(t,
		context.Background(),
		configpaths.Get(),
		session,
		image.ImageInfo{},
		home,
		false,
		opts,
		&ui,
	)
	if !errors.Is(err, lookupErr) {
		t.Fatalf("planReconfigForTest error = %v, want %v", err, lookupErr)
	}
}

// TestPlanReconfigStageRejectsOffWithSecrets pins that the unexpressible
// `intercept-tls: off` + secrets combination fails plan-reconfig before any VM
// lookup or recreate prompt, so the user is never prompted for a doomed recreate.
func TestPlanReconfigStageRejectsOffWithSecrets(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	lookups := 0
	client := &msbtest.MockMsbClient{GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
		lookups++
		return nil, errors.New("unexpected lookup")
	}}
	msbtest.WithMsbMock(t, client)
	provisionHostConfig := false
	opts := options.RunOptions{
		Agent:               "opencode2",
		ProvisionHostConfig: &provisionHostConfig,
		Network: network.Policy{
			Profiles:     []network.Profile{network.ProfileNone},
			InterceptTLS: network.InterceptOff,
		},
	}
	session := sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)}
	home := preparedHome{
		client:     client,
		volumes:    volume.NewManager(docker.Get()),
		homeVolume: "vol",
		env:        envsecret.EnvSecrets{Secrets: []msb.SecretEntry{{EnvVar: "TOKEN", Value: "v"}}},
	}

	_, err := planReconfigForTest(t,
		context.Background(),
		configpaths.Get(),
		session,
		image.ImageInfo{},
		home,
		false,
		opts,
		&ui,
	)
	if !errors.Is(err, network.ErrInterceptOffWithSecrets) {
		t.Fatalf("planReconfigForTest error = %v, want ErrInterceptOffWithSecrets", err)
	}
	if lookups != 0 {
		t.Errorf("plan-reconfig looked up the VM %d times, want none before the rejection", lookups)
	}
}

// TestPlanReconfigStageAllowsOffWithoutSecrets pins that the pre-touch rejection
// is specific to a configured secret: `intercept-tls: off` with no secret passes
// the gate and reaches the VM read, rather than being refused for a combination
// the runtime can honour.
func TestPlanReconfigStageAllowsOffWithoutSecrets(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	lookupErr := errors.New("msb unreachable")
	client := (&msbtest.MockMsbClient{}).SetGetSandboxErr(lookupErr)
	msbtest.WithMsbMock(t, client)
	provisionHostConfig := false
	opts := options.RunOptions{
		Agent:               "opencode2",
		ProvisionHostConfig: &provisionHostConfig,
		Network: network.Policy{
			Profiles:     []network.Profile{network.ProfileNone},
			InterceptTLS: network.InterceptOff,
		},
	}
	session := sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)}
	home := preparedHome{client: client, volumes: volume.NewManager(docker.Get()), homeVolume: "vol"}

	_, err := planReconfigForTest(t,
		context.Background(),
		configpaths.Get(),
		session,
		image.ImageInfo{},
		home,
		false,
		opts,
		&ui,
	)
	if errors.Is(err, network.ErrInterceptOffWithSecrets) {
		t.Fatalf("planReconfigForTest rejected off without secrets: %v", err)
	}
	if !errors.Is(err, lookupErr) {
		t.Fatalf("planReconfigForTest error = %v, want the VM read error %v", err, lookupErr)
	}
}

// TestPlanAndEnsureVMLookUpProjectVMOnce pins the single lookup of #341: the
// handle plan-reconfig read the decision from is the one ensure-vm attaches to.
func TestPlanAndEnsureVMLookUpProjectVMOnce(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	connected := &msbtest.MockSandbox{}
	handle := &msbtest.MockSandboxHandle{Name_: "vm", Status_: msb.SandboxStatusRunning, ConnectSb: connected}
	lookups := 0
	client := &msbtest.MockMsbClient{GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
		lookups++
		return handle, nil
	}}
	msbtest.WithMsbMock(t, client)
	provisionHostConfig := false
	opts := options.RunOptions{Agent: "opencode2", ProvisionHostConfig: &provisionHostConfig}
	session := sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)}
	home := preparedHome{
		client:     client,
		volumes:    volume.NewManager(docker.Get()),
		homeVolume: "vol",
		homeState:  state.HomeState{HomeVolume: "vol"},
	}

	plan, err := planReconfigForTest(t,
		context.Background(),
		configpaths.Get(),
		session,
		image.ImageInfo{},
		home,
		false,
		opts,
		&ui,
	)
	if err != nil {
		t.Fatalf("planReconfigForTest: %v", err)
	}
	sb, boot, err := ensureVMStage(context.Background(), session, image.ImageInfo{}, home, &plan, false, opts, &ui)
	if err != nil {
		t.Fatalf("ensureVMStage: %v", err)
	}
	if sb != connected || boot != vm.VMBootConnected {
		t.Errorf("ensureVMStage = (%v, %v), want the running VM connected", sb, boot)
	}
	if lookups != 1 {
		t.Errorf("project VM looked up %d times, want once", lookups)
	}
}

// TestEnsureVMStageAppliesThePlannedMemory pins that ensure-vm applies the
// plan's memory, which carries a raise accepted while planning, rather than the
// run's configured memory.
func TestEnsureVMStageAppliesThePlannedMemory(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	handle := &msbtest.MockSandboxHandle{
		Name_:         "vm",
		Status_:       msb.SandboxStatusRunning,
		ConnectSb:     &msbtest.MockSandbox{},
		Cfg:           &msb.SandboxConfig{MemoryMiB: 4096, MaxMemoryMiB: 16384},
		MetricsResult: &msb.Metrics{MemoryLimitBytes: 8192 << 20},
		Plan:          &msb.SandboxModificationPlan{},
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
		return handle, nil
	}}
	msbtest.WithMsbMock(t, client)

	plan := reconfigPlan{existingVM: handle, homeVolume: "vol", limits: plannedLimits{memory: "8G"}}
	_, _, err := ensureVMStage(
		context.Background(),
		sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)},
		image.ImageInfo{},
		preparedHome{client: client, homeVolume: "vol"},
		&plan,
		false,
		options.RunOptions{Agent: "opencode2", Memory: "4G"},
		&ui,
	)
	if err != nil {
		t.Fatalf("ensureVMStage: %v", err)
	}
	if len(handle.ModifiedOptions) != 1 || handle.ModifiedOptions[0].MemoryMiB != 8192 {
		t.Errorf("modifications = %+v, want the planned 8192 MiB applied", handle.ModifiedOptions)
	}
}

// TestPlannedLimitsOfPinsTheRunsLimits checks that the plan's limits are taken
// from the run's configured values before accepted raises.
func TestPlannedLimitsOfPinsTheRunsLimits(t *testing.T) {
	opts := options.RunOptions{
		Agent: "opencode2", Memory: "8192M", DiskSize: "6144M", WorkspaceQuota: "24576M",
		TmpSize: "3072M", MemoryAutogrowEnabled: true, MemoryAutogrowMax: "12288M",
	}
	want := plannedLimits{
		memory: "8192M", diskSize: "6144M", workspaceQuota: "24576M", tmpSize: "3072M",
		autogrowEnabled: true, autogrowMax: "12288M",
	}
	if got := plannedLimitsOf(opts); got != want {
		t.Errorf("plannedLimitsOf = %+v, want %+v", got, want)
	}
}

// TestProjectVMCreationForReadsThePlansValues pins that VM creation takes the
// recreate decision, serve port, applied limits, and mounts from the plan and
// resolved session rather than the run options.
func TestProjectVMCreationForReadsThePlansValues(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	identity := sessionIdentity{
		key:      testVMKey(),
		identity: git.Identity{BindRoot: "/repo", RepoSlug: "repo-slug"},
		mounts:   mounts.Mounts{"/workspace-git": {Source: "/srv/repo/.git"}},
	}
	plan := reconfigPlan{
		homeVolume:    "home-vol",
		serveHostPort: 4096,
		decision:      reconfigDecision{Recreate: true},
		limits: plannedLimits{
			memory: "8G", diskSize: "40G", workspaceQuota: "2G", tmpSize: "1G",
		},
	}
	opts := options.RunOptions{
		Recreate:       false,
		Memory:         "4G",
		DiskSize:       "20G",
		WorkspaceQuota: "1G",
		TmpSize:        "512M",
		Mounts:         mounts.Mounts{"/other": {Source: "/host/other"}},
		ServeHostPort:  1234,
	}

	got := projectVMCreationFor(identity, image.ImageInfo{}, preparedHome{}, &plan, true, opts, &ui)

	if !got.Config.Recreate {
		t.Error("Config.Recreate = false, want the plan's recreate decision")
	}
	if got.Config.Memory != "8G" || got.Config.DiskSize != "40G" ||
		got.Config.WorkspaceQuota != "2G" || got.Config.TmpSize != "1G" {
		t.Errorf(
			"Config limits = memory %q disk %q workspace %q tmp %q, want the plan's limits",
			got.Config.Memory, got.Config.DiskSize, got.Config.WorkspaceQuota, got.Config.TmpSize,
		)
	}
	if got.Config.ServeHostPort != 4096 {
		t.Errorf("Config.ServeHostPort = %d, want the plan's resolved 4096", got.Config.ServeHostPort)
	}
	if diff := cmp.Diff(identity.mounts, got.Config.Mounts); diff != "" {
		t.Errorf("Config.Mounts = %+v, want the session's mounts %+v (-want +got):\n%s",
			got.Config.Mounts, identity.mounts, diff)
	}
}

func TestProjectVMCreationForApplyHomeActionStopsOnlyForRealKeeps(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	stopErr := errors.New("stop probe")
	createErr := errors.New("create probe")
	action := func(a volume.VolumeAction, recreate bool) reconfigDecision {
		return reconfigDecision{Recreate: recreate, HomeAction: &a}
	}
	tests := []struct {
		name     string
		decision reconfigDecision
		skipVM   bool
		wantStop bool
	}{
		{
			name:     "recreate keep stops the running VM",
			decision: action(volume.ActionKeep, true),
			wantStop: true,
		},
		{
			name:     "no home action does not stop",
			decision: reconfigDecision{Recreate: true},
		},
		{
			name:     "recreate non-keep action does not stop",
			decision: action(volume.ActionMigrate, true),
		},
		{
			name:     "recreate false keep does not stop",
			decision: action(volume.ActionKeep, false),
		},
		{
			name:     "dry run keep does not stop",
			decision: action(volume.ActionKeep, true),
			skipVM:   true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mock := &msbtest.MockMsbClient{}
			stopCalls := 0
			mock.GetSandboxFn = func(context.Context, string) (msb.SandboxHandle, error) {
				stopCalls++
				return nil, stopErr
			}
			mock.CreateVolumeFn = func(context.Context, string, msb.VolumeSpec) (msb.VolumeHandle, error) {
				return nil, createErr
			}
			ui := termiotest.NewTestMock(t)
			plan := reconfigPlan{
				homeVolume: "home-vol",
				existingVM: existingProjectVMHandle(testVMKey()),
				decision:   tc.decision,
			}
			home := preparedHome{
				client:  mock,
				dclient: docker.Get(),
				volumes: volume.NewManager(docker.Get()),
			}
			creation := projectVMCreationFor(
				sessionIdentity{key: testVMKey()},
				image.ImageInfo{Digest: "sha256:new"},
				home,
				&plan,
				tc.skipVM,
				options.RunOptions{Agent: "opencode2"},
				&ui,
			)
			_, err := creation.ApplyHomeAction(context.Background())
			if tc.wantStop {
				if stopCalls != 1 {
					t.Errorf("stop calls = %d, want 1", stopCalls)
				}
				if !errors.Is(err, stopErr) {
					t.Errorf("ApplyHomeAction error = %v, want the stop failure", err)
				}
				return
			}
			if stopCalls != 0 {
				t.Errorf("stop calls = %d, want 0", stopCalls)
			}
			if tc.decision.HomeAction != nil && *tc.decision.HomeAction == volume.ActionMigrate {
				if !errors.Is(err, createErr) {
					t.Errorf("ApplyHomeAction error = %v, want the create failure", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ApplyHomeAction: %v", err)
			}
		})
	}
}

// TestEnsureVMStageFailureSkipsFingerprints pins the ensure-vm error path: a
// failed per-project flock acquisition is returned with no sandbox, and the
// fingerprints are not persisted, since no VM was created.
func TestEnsureVMStageFailureSkipsFingerprints(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	lockErr := errors.New("flock boom")
	seams := options.Seams{ProjectVMLock: func(options.ProjectVMKey) (func(), error) { return nil, lockErr }}
	k := state.Key{Slug: "proj-1mjusbm3wikhb0", Agent: "opencode2"}
	ui := termiotest.NewTestMock(t)

	plan := reconfigPlan{homeVolume: "home-vol"}
	sb, _, err := ensureVMStage(
		context.Background(),
		sessionIdentity{key: k},
		image.ImageInfo{},
		preparedHome{client: &msbtest.MockMsbClient{}},
		&plan,
		false,
		options.RunOptions{Seams: seams},
		&ui,
	)
	if !errors.Is(err, lockErr) {
		t.Fatalf("ensureVMStage error = %v, want %v", err, lockErr)
	}
	if sb != nil {
		t.Errorf("ensureVMStage sandbox = %v, want nil on failure", sb)
	}
	if statePresent(t, k) {
		t.Error("a failed ensure-vm persisted state")
	}
}

// TestEnsureVMStageLiveEnvModifyRecordsPendingRecord pins the live env wiring:
// ensure-vm writes the durable pre-mutation record before Modify, leaves the
// persisted EnvState at its last verified value, and hands the owned record to
// setup for completion after the daemon restart succeeds.
func TestEnsureVMStageLiveEnvModifyRecordsPendingRecord(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	seeded := state.HomeState{
		HomeVolume:   "vol",
		ImageDigest:  "sha256:existing",
		EnvState:     state.EnvState{Hash: "old-env", Entries: []string{"OLD"}},
		SecretState:  state.SecretState{Hash: "secret", Entries: []string{"PASS"}},
		NetworkState: state.NetworkState{Hash: "network", Entries: []string{"none"}},
		MountState:   state.MountState{Hash: "mount", Entries: []string{"/old ← /host/old"}},
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	desiredEnv := map[string]string{"HOST": "new", "ADDED": "new"}
	wantedEnvState := state.BuildEnvState(desiredEnv)
	wantSB := &msbtest.MockSandbox{Name_: vm.ProjectVMName(k)}
	existing := &msbtest.MockSandboxHandle{
		Name_:     vm.ProjectVMName(k),
		ID_:       "vm-running",
		Status_:   msb.SandboxStatusRunning,
		ConnectSb: wantSB,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:   vm.ProjectVMName(k),
		ID_:     "vm-running",
		Status_: msb.SandboxStatusRunning,
		Env:     map[string]string{"HOST": "old", "GONE": "x"},
	}
	post := &msbtest.MockSandboxHandle{
		Name_:     vm.ProjectVMName(k),
		ID_:       "vm-running",
		Status_:   msb.SandboxStatusRunning,
		Env:       desiredEnv,
		ConnectSb: wantSB,
	}
	handles := []msb.SandboxHandle{pre, post}
	client := &msbtest.MockMsbClient{GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
		if len(handles) == 0 {
			t.Fatal("unexpected extra project VM lookup")
		}
		handle := handles[0]
		handles = handles[1:]
		return handle, nil
	}}
	ui := termiotest.NewTestMock(t)
	plan := reconfigPlan{
		existingVM:      existing,
		homeVolume:      "vol",
		liveModifyBasis: liveModifyBasisOf(seeded),
		decision: reconfigDecision{
			ModifyEnv:        true,
			Restart:          true,
			FallbackRecreate: true,
		},
	}
	home := preparedHome{
		client: client,
		env:    envsecret.EnvSecrets{Vars: desiredEnv},
		fingerprints: state.Fingerprints{
			Env:    wantedEnvState,
			Secret: state.SecretState{Hash: "must-not-write"},
			Mount:  state.MountState{Hash: "must-not-write"},
		},
	}

	sb, boot, err := ensureVMStage(
		context.Background(),
		sessionIdentity{key: k, agent: opencodeResolved(t)},
		image.ImageInfo{},
		home,
		&plan,
		false,
		options.RunOptions{Agent: "opencode2"},
		&ui,
	)
	if err != nil {
		t.Fatalf("ensureVMStage: %v", err)
	}
	if sb != wantSB || boot != vm.VMBootConnected {
		t.Errorf("ensureVMStage = (%v, %v), want the modified VM connected", sb, boot)
	}
	if len(pre.ModifiedOptions) != 1 {
		t.Fatalf("Modify calls = %+v, want one live env modify", pre.ModifiedOptions)
	}
	if pre.ModifiedOptions[0].Policy != msb.ModificationPolicyNoRestart {
		t.Errorf("Modify policy = %q, want %q", pre.ModifiedOptions[0].Policy, msb.ModificationPolicyNoRestart)
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.PendingLiveModify == nil || got.PendingLiveModify.Kind != state.PendingLiveModifyEnv ||
		got.PendingLiveModify.Token == "" {
		t.Fatalf("state pending record = %+v, want a fresh env record", got.PendingLiveModify)
	}
	if diff := cmp.Diff(seeded.EnvState, got.EnvState); diff != "" {
		t.Errorf(
			"EnvState = %+v, want the last verified %+v before setup completes (-want +got):\n%s",
			got.EnvState,
			seeded.EnvState,
			diff,
		)
	}
	if plan.pendingLiveModify == nil || plan.pendingLiveModify.Kind != vm.LiveModifyEnv ||
		plan.pendingLiveModify.Token != got.PendingLiveModify.Token {
		t.Errorf(
			"plan pending live modify = %+v, want the persisted env record %+v",
			plan.pendingLiveModify,
			got.PendingLiveModify,
		)
	}
	if !plan.decision.Restart {
		t.Error("Restart cleared on a successful live env modify")
	}
}

// TestEnsureVMStageLiveMountNoOpRefreshesPendingMountRecord pins that a launch
// resuming a pending mount record with already-matching live mounts mints its
// own fresh token, leaves the mount fingerprint untouched, and hands the new
// record to setup so boot-scoped setup still runs.
func TestEnsureVMStageLiveMountNoOpRefreshesPendingMountRecord(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	source := t.TempDir()
	desiredMounts := mounts.Mounts{"/data": {Source: source}}
	wantMountState := state.BuildMountState(desiredMounts)
	seeded := state.HomeState{
		HomeVolume:  "vol",
		ImageDigest: "sha256:existing",
		EnvState:    state.EnvState{Hash: "env"},
		MountState:  wantMountState,
		PendingLiveModify: &state.PendingLiveModifyState{
			Kind: state.PendingLiveModifyMount, Token: "persisted-boot-token",
		},
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	wantSB := &msbtest.MockSandbox{Name_: vm.ProjectVMName(k)}
	existing := &msbtest.MockSandboxHandle{
		Name_:     vm.ProjectVMName(k),
		ID_:       "vm-mount-noop",
		Status_:   msb.SandboxStatusRunning,
		ConnectSb: wantSB,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:     vm.ProjectVMName(k),
		ID_:       "vm-mount-noop",
		Status_:   msb.SandboxStatusRunning,
		Mounts:    map[string]msb.MountConfig{"/data": msb.Mount.Bind(source, msb.MountOptions{})},
		ConnectSb: wantSB,
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
		return pre, nil
	}}
	ui := termiotest.NewTestMock(t)
	plan := reconfigPlan{
		existingVM:      existing,
		homeVolume:      "vol",
		liveModifyBasis: liveModifyBasisOf(seeded),
		decision:        reconfigDecision{ModifyMounts: true},
	}
	home := preparedHome{
		client:       client,
		fingerprints: state.Fingerprints{Mount: wantMountState},
	}

	sb, boot, err := ensureVMStage(
		context.Background(),
		sessionIdentity{key: k, agent: opencodeResolved(t), mounts: desiredMounts},
		image.ImageInfo{},
		home,
		&plan,
		false,
		options.RunOptions{
			Agent: "opencode2", ResolvedAgent: opencodeResolved(t), Mounts: desiredMounts,
		},
		&ui,
	)
	if err != nil {
		t.Fatalf("ensureVMStage: %v", err)
	}
	if sb != wantSB || boot != vm.VMBootConnected {
		t.Errorf("ensureVMStage = (%v, %v), want the existing VM connected", sb, boot)
	}
	if len(pre.ModifiedOptions) != 0 {
		t.Errorf("Modify calls = %+v, want none for matching live mounts", pre.ModifiedOptions)
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.PendingLiveModify == nil || got.PendingLiveModify.Kind != state.PendingLiveModifyMount ||
		got.PendingLiveModify.Token == "" || got.PendingLiveModify.Token == "persisted-boot-token" {
		t.Fatalf("state pending record = %+v, want a fresh mount token replacing the old one", got.PendingLiveModify)
	}
	if diff := cmp.Diff(wantMountState, got.MountState); diff != "" {
		t.Errorf("MountState = %+v, want untouched %+v (-want +got):\n%s", got.MountState, wantMountState, diff)
	}
	if plan.pendingLiveModify == nil || plan.pendingLiveModify.Kind != vm.LiveModifyMounts ||
		plan.pendingLiveModify.Token != got.PendingLiveModify.Token {
		t.Errorf(
			"plan pending live modify = %+v, want the persisted mount record %+v",
			plan.pendingLiveModify,
			got.PendingLiveModify,
		)
	}
}

// TestEnsureVMStageLiveEnvModifyDeferredLeavesRecordAndClearsRestart pins the
// deferred path: when a live env modify fails without recreate fallback, the
// pre-mutation pending record stays durable for the next launch, the old
// fingerprint is untouched, the restart action is cleared, and this launch does
// not hand setup an obligation to complete it.
func TestEnsureVMStageLiveEnvModifyDeferredLeavesRecordAndClearsRestart(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	seeded := state.HomeState{
		HomeVolume:  "vol",
		ImageDigest: "sha256:existing",
		EnvState:    state.EnvState{Hash: "old-env", Entries: []string{"OLD"}},
	}
	if err := seedHomeState(k, seeded); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	wantSB := &msbtest.MockSandbox{Name_: vm.ProjectVMName(k)}
	existing := &msbtest.MockSandboxHandle{
		Name_:     vm.ProjectVMName(k),
		ID_:       "vm-deferred",
		Status_:   msb.SandboxStatusRunning,
		ConnectSb: wantSB,
	}
	pre := &msbtest.MockSandboxHandle{
		Name_:     vm.ProjectVMName(k),
		ID_:       "vm-deferred",
		Status_:   msb.SandboxStatusRunning,
		Env:       map[string]string{"HOST": "old"},
		ModifyErr: errors.New("modify failed"),
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
		return pre, nil
	}}
	ui := termiotest.NewTestMock(t)
	plan := reconfigPlan{
		existingVM:      existing,
		homeVolume:      "vol",
		liveModifyBasis: liveModifyBasisOf(seeded),
		decision: reconfigDecision{
			ModifyEnv: true,
			Restart:   true,
		},
	}
	home := preparedHome{
		client:       client,
		env:          envsecret.EnvSecrets{Vars: map[string]string{"HOST": "new"}},
		fingerprints: state.Fingerprints{Env: state.BuildEnvState(map[string]string{"HOST": "new"})},
	}

	sb, boot, err := ensureVMStage(
		context.Background(),
		sessionIdentity{key: k, agent: opencodeResolved(t)},
		image.ImageInfo{},
		home,
		&plan,
		false,
		options.RunOptions{Agent: "opencode2"},
		&ui,
	)
	if err != nil {
		t.Fatalf("ensureVMStage: %v", err)
	}
	if sb != wantSB || boot != vm.VMBootConnected {
		t.Errorf("ensureVMStage = (%v, %v), want the current VM connected", sb, boot)
	}
	if plan.decision.Restart {
		t.Error("Restart = true after a deferred live env modify; want cleared")
	}
	if plan.pendingLiveModify != nil {
		t.Errorf("plan pending live modify = %+v, want nil after a deferred live action", plan.pendingLiveModify)
	}
	if !strings.Contains(joinStrings(ui.WarnCalls), "deferring the change") {
		t.Errorf("warnings = %v, want the live modify deferral warning", ui.WarnCalls)
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.PendingLiveModify == nil || got.PendingLiveModify.Kind != state.PendingLiveModifyEnv ||
		got.PendingLiveModify.Token == "" {
		t.Errorf(
			"state pending record = %+v, want a durable env record after failed live modify",
			got.PendingLiveModify,
		)
	}
	want := seeded
	want.PendingLiveModify = got.PendingLiveModify
	if diff := cmp.Diff(want, *got); diff != "" {
		t.Errorf("state = %+v, want %+v (old fingerprint and durable env record) (-want +got):\n%s", *got, want, diff)
	}
}

// TestEnsureVMStageRejectsOppositeKindPendingRecord pins that a live action
// whose requested kind differs from the unfinished pending record fails closed
// in the state transaction: it mutates neither VM nor existing record and
// follows the existing defer/fallback path without a live Modify or follow-up.
func TestEnsureVMStageRejectsOppositeKindPendingRecord(t *testing.T) {
	for _, tc := range []struct {
		name      string
		pending   state.PendingLiveModifyKind
		decision  reconfigDecision
		configure func(*testing.T, *options.RunOptions, *preparedHome, *msbtest.MockSandboxHandle)
	}{
		{
			name:     "env pending rejects mount",
			pending:  state.PendingLiveModifyEnv,
			decision: reconfigDecision{ModifyMounts: true},
			configure: func(t *testing.T, opts *options.RunOptions, home *preparedHome, pre *msbtest.MockSandboxHandle) {
				t.Helper()
				oldSource := t.TempDir()
				newSource := t.TempDir()
				desired := mounts.Mounts{"/data": {Source: newSource}}
				opts.Mounts = desired
				home.fingerprints.Mount = state.BuildMountState(desired)
				pre.Mounts = map[string]msb.MountConfig{
					"/data": msb.Mount.Bind(oldSource, msb.MountOptions{}),
				}
			},
		},
		{
			name:     "mount pending rejects env",
			pending:  state.PendingLiveModifyMount,
			decision: reconfigDecision{ModifyEnv: true, Restart: true},
			configure: func(_ *testing.T, _ *options.RunOptions, home *preparedHome, pre *msbtest.MockSandboxHandle) {
				home.env = envsecret.EnvSecrets{Vars: map[string]string{"HOST": "new"}}
				home.fingerprints.Env = state.BuildEnvState(map[string]string{"HOST": "new"})
				pre.Env = map[string]string{"HOST": "old"}
			},
		},
	} {
		for _, fallback := range []bool{false, true} {
			name := tc.name + "/defer"
			if fallback {
				name = tc.name + "/fallback"
			}
			t.Run(name, func(t *testing.T) {
				configpathstest.WithMockConfigPaths(t)
				k := state.Key{
					Slug: "opposite-" + string(
						tc.pending,
					) + map[bool]string{false: "-defer", true: "-fallback"}[fallback],
					Agent: "opencode2",
				}
				seeded := state.HomeState{
					HomeVolume:   "vol",
					ImageDigest:  "sha256:existing",
					EnvState:     state.EnvState{Hash: "old-env", Entries: []string{"OLD"}},
					MountState:   state.MountState{Hash: "old-mount", Entries: []string{"/old ← /host/old"}},
					SecretState:  state.SecretState{Hash: "secret", Entries: []string{"PASS"}},
					NetworkState: state.NetworkState{Hash: "network", Entries: []string{"none"}},
					PendingLiveModify: &state.PendingLiveModifyState{
						Kind: tc.pending, Token: "existing-token",
					},
				}
				if err := seedHomeState(k, seeded); err != nil {
					t.Fatalf("seedHomeState: %v", err)
				}
				name := vm.ProjectVMName(k)
				wantSB := &msbtest.MockSandbox{Name_: name}
				existing := &msbtest.MockSandboxHandle{
					Name_:     name,
					ID_:       "vm-opposite",
					Status_:   msb.SandboxStatusRunning,
					ConnectSb: wantSB,
				}
				pre := &msbtest.MockSandboxHandle{
					Name_:   name,
					ID_:     "vm-opposite",
					Status_: msb.SandboxStatusRunning,
				}
				created := &msbtest.MockSandbox{Name_: name}
				client := &msbtest.MockMsbClient{
					GetSandboxFn:   getSandboxSequence(pre),
					CreatedSandbox: created,
					ImageInspectFn: func(context.Context, string) (*msb.ImageConfig, error) {
						return &msb.ImageConfig{Digest: "sha256:img"}, nil
					},
				}
				ui := termiotest.NewTestMock(t)
				opts := options.RunOptions{Agent: "opencode2"}
				home := preparedHome{
					client: client,
					fingerprints: state.Fingerprints{
						Secret:  seeded.SecretState,
						Network: seeded.NetworkState,
						Mount:   seeded.MountState,
					},
				}
				tc.configure(t, &opts, &home, pre)
				decision := tc.decision
				decision.FallbackRecreate = fallback
				plan := reconfigPlan{
					existingVM:      existing,
					homeVolume:      "vol",
					liveModifyBasis: liveModifyBasisOf(seeded),
					decision:        decision,
				}

				sb, boot, err := ensureVMStage(
					context.Background(),
					sessionIdentity{key: k, agent: opencodeResolved(t)},
					image.ImageInfo{DockerTag: "img:tag", Ref: "img:ref", Digest: "sha256:img"},
					home,
					&plan,
					false,
					opts,
					&ui,
				)
				if err != nil {
					t.Fatalf("ensureVMStage: %v", err)
				}
				if len(pre.ModifiedOptions) != 0 {
					t.Errorf("Modify calls = %+v, want none after opposite-kind rejection", pre.ModifiedOptions)
				}
				if plan.pendingLiveModify != nil {
					t.Errorf("plan pending live modify = %+v, want nil after rejection", plan.pendingLiveModify)
				}
				warnings := joinStrings(ui.WarnCalls)
				if !contains(warnings, "pending live") || !contains(warnings, "unfinished") {
					t.Errorf("warnings = %v, want opposite-kind rejection warning", ui.WarnCalls)
				}
				got, err := state.ReadState(k)
				if err != nil {
					t.Fatalf("ReadState: %v", err)
				}
				if !fallback {
					if plan.decision.Restart {
						t.Error("Restart = true after deferred rejection; want cleared")
					}
					if sb != wantSB || boot != vm.VMBootConnected {
						t.Errorf("ensureVMStage = (%v, %v), want the existing VM connected", sb, boot)
					}
					if !contains(warnings, "deferring the change") {
						t.Errorf("warnings = %v, want deferral warning", ui.WarnCalls)
					}
					if diff := cmp.Diff(seeded, *got); diff != "" {
						t.Errorf(
							"state = %+v, want rejected defer to preserve %+v (-want +got):\n%s",
							*got,
							seeded,
							diff,
						)
					}
					return
				}
				if sb == nil || boot != vm.VMBootCreated {
					t.Errorf("ensureVMStage = (%v, %v), want a recreated VM", sb, boot)
				}
				if !existing.DidDestroy() || len(client.CreatedSandboxes) != 1 {
					t.Errorf("destroyed=%v created=%v, want fallback recreate",
						existing.DidDestroy(), client.CreatedSandboxes)
				}
				if !contains(warnings, "recreating the project VM") {
					t.Errorf("warnings = %v, want recreate fallback warning", ui.WarnCalls)
				}
				want := seeded
				want.EnvState = home.fingerprints.Env
				want.SecretState = home.fingerprints.Secret
				want.NetworkState = home.fingerprints.Network
				want.MountState = home.fingerprints.Mount
				want.PendingLiveModify = nil
				if diff := cmp.Diff(want, *got); diff != "" {
					t.Errorf(
						"state after fallback recreate = %+v, want fresh fingerprints %+v (-want +got):\n%s",
						*got,
						want,
						diff,
					)
				}
			})
		}
	}
}

// TestSetupSandboxStageSkipsLiveFollowUpWhenPendingRecordReplaced pins the
// ownership check wiring: after ensure-vm records its pending env token, a later
// launch replacing or completing that record makes this launch's setup skip the
// forced daemon restart and never complete/commit its stale fingerprint.
func TestSetupSandboxStageSkipsLiveFollowUpWhenPendingRecordReplaced(t *testing.T) {
	for _, tc := range []struct {
		name   string
		record *state.PendingLiveModifyState
	}{
		{
			name:   "replaced by newer token",
			record: &state.PendingLiveModifyState{Kind: state.PendingLiveModifyEnv, Token: "newer-token"},
		},
		{name: "completed and cleared", record: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := testVMKey()
			seeded := state.HomeState{
				HomeVolume:  "vol",
				ImageDigest: "sha256:existing",
				EnvState:    state.EnvState{Hash: "old-env", Entries: []string{"OLD"}},
			}
			if err := seedHomeState(k, seeded); err != nil {
				t.Fatalf("seedHomeState: %v", err)
			}
			desiredEnv := map[string]string{"HOST": "new"}
			wantedEnvState := state.BuildEnvState(desiredEnv)
			daemonCalls := &[]msbtest.MockDetachedCall{}
			wantSB := &msbtest.MockSandbox{
				Name_:             vm.ProjectVMName(k),
				FSValue_:          newPrepareTestFS(nil),
				ExecDetachedCalls: daemonCalls,
				ShellOut: map[string]msb.ShellResult{
					dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
				},
			}
			existing := &msbtest.MockSandboxHandle{
				Name_:     vm.ProjectVMName(k),
				ID_:       "vm-owner",
				Status_:   msb.SandboxStatusRunning,
				ConnectSb: wantSB,
			}
			pre := &msbtest.MockSandboxHandle{
				Name_:   vm.ProjectVMName(k),
				ID_:     "vm-owner",
				Status_: msb.SandboxStatusRunning,
				Env:     map[string]string{"HOST": "old"},
			}
			post := &msbtest.MockSandboxHandle{
				Name_:     vm.ProjectVMName(k),
				ID_:       "vm-owner",
				Status_:   msb.SandboxStatusRunning,
				Env:       desiredEnv,
				ConnectSb: wantSB,
			}
			client := &msbtest.MockMsbClient{GetSandboxFn: getSandboxSequence(pre, post)}
			ui := termiotest.NewTestMock(t)
			opts := options.RunOptions{
				Agent:         "opencode2",
				ResolvedAgent: opencodeResolved(t),
				Seams: options.Seams{
					DaemonHealth:    daemonHealthSeams(t).DaemonHealth,
					HookInteractive: func() bool { return false },
				},
			}
			plan := reconfigPlan{
				configFiles:     &reprovision.ConfigFiles{},
				existingVM:      existing,
				homeVolume:      "vol",
				liveModifyBasis: liveModifyBasisOf(seeded),
				decision: reconfigDecision{
					ModifyEnv: true,
					Restart:   true,
				},
			}
			home := preparedHome{
				client:       client,
				env:          envsecret.EnvSecrets{Vars: desiredEnv},
				fingerprints: state.Fingerprints{Env: wantedEnvState},
			}
			session := sessionIdentity{key: k, agent: opencodeResolved(t)}

			sb, boot, err := ensureVMStage(
				context.Background(), session, image.ImageInfo{}, home, &plan, false, opts, &ui,
			)
			if err != nil {
				t.Fatalf("ensureVMStage: %v", err)
			}
			if plan.pendingLiveModify == nil {
				t.Fatal("ensureVMStage did not install the owned pending record")
			}
			if err := state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
				if !exists {
					t.Fatal("state vanished before simulating the later launch")
				}
				cur.PendingLiveModify = tc.record
				return true, nil
			}); err != nil {
				t.Fatalf("simulate later launch: %v", err)
			}

			if _, _, outcome, err := setupSandboxStage(
				context.Background(), session, sb, boot, plan, image.ImageInfo{}, opts, &ui,
			); err != nil {
				t.Fatalf("setupSandboxStage: %v", err)
			} else if diff := cmp.Diff(reprovision.ProvisionOutcome{}, outcome); diff != "" {
				t.Errorf("superseded run outcome (-want +got):\n%s", diff)
			}
			if len(*daemonCalls) != 0 {
				t.Errorf(
					"daemon launches = %d, want no forced restart after losing pending ownership",
					len(*daemonCalls),
				)
			}
			if contains(joinStrings(ui.InfoCalls), "serve restarting") {
				t.Errorf("infos = %v, want no daemon restart after losing pending ownership", ui.InfoCalls)
			}
			if !contains(joinStrings(ui.WarnCalls), "no longer owned") {
				t.Errorf("warnings = %v, want the lost-ownership warning", ui.WarnCalls)
			}
			got, err := state.ReadState(k)
			if err != nil {
				t.Fatalf("ReadState: %v", err)
			}
			want := seeded
			want.PendingLiveModify = tc.record
			if diff := cmp.Diff(want, *got); diff != "" {
				t.Errorf(
					"state = %+v, want stale EnvState and newer record %+v untouched (-want +got):\n%s",
					*got,
					want,
					diff,
				)
			}
		})
	}
}

// TestLiveModifyKindMapping pins the decision-to-request mapping the ensure-vm
// stage passes to the VM lifecycle.
func TestLiveModifyKindMapping(t *testing.T) {
	for _, tc := range []struct {
		name     string
		decision reconfigDecision
		want     vm.LiveModifyKind
	}{
		{name: "env", decision: reconfigDecision{ModifyEnv: true}, want: vm.LiveModifyEnv},
		{name: "mounts", decision: reconfigDecision{ModifyMounts: true}, want: vm.LiveModifyMounts},
		{name: "none", decision: reconfigDecision{}, want: vm.LiveModifyNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := liveModifyKind(tc.decision); got != tc.want {
				t.Errorf("liveModifyKind = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestLiveModifyCallbacksRejectUnknownKind pins that the plan's live-modify
// callbacks reject an unsupported kind before touching state.
func TestLiveModifyCallbacksRejectUnknownKind(t *testing.T) {
	for _, kind := range []vm.LiveModifyKind{vm.LiveModifyNone, vm.LiveModifyKind(99)} {
		t.Run(fmt.Sprintf("kind %d", kind), func(t *testing.T) {
			plan := reconfigPlan{}
			token, resumed, err := plan.beginLiveModify(testVMKey(), state.Fingerprints{}, kind)
			if err == nil {
				t.Errorf("beginLiveModify(%d) succeeded, want an error", kind)
			}
			if token != "" || resumed {
				t.Errorf("beginLiveModify(%d) = (%q, %v), want zero result", kind, token, resumed)
			}
			if err := plan.completeLiveModify(testVMKey(), state.Fingerprints{}, kind, "token"); err == nil {
				t.Errorf("completeLiveModify(%d) succeeded, want an error", kind)
			}
			if plan.pendingLiveModify != nil {
				t.Errorf("plan pending live modify = %+v, want nil after rejected callbacks", plan.pendingLiveModify)
			}
		})
	}
}

// TestPendingLiveModifyKindMapping pins the persisted-kind mapping and that
// unsupported live kinds are rejected.
func TestPendingLiveModifyKindMapping(t *testing.T) {
	if got, err := pendingLiveModifyKind(vm.LiveModifyEnv); err != nil || got != state.PendingLiveModifyEnv {
		t.Errorf("pendingLiveModifyKind(env) = (%q, %v), want env", got, err)
	}
	if got, err := pendingLiveModifyKind(vm.LiveModifyMounts); err != nil || got != state.PendingLiveModifyMount {
		t.Errorf("pendingLiveModifyKind(mounts) = (%q, %v), want mount", got, err)
	}
	for _, kind := range []vm.LiveModifyKind{vm.LiveModifyNone, vm.LiveModifyKind(99)} {
		if _, err := pendingLiveModifyKind(kind); err == nil {
			t.Errorf("pendingLiveModifyKind(%v) succeeded, want an error", kind)
		}
	}
}

// TestResolveIdentityStageErrorsWhenIdentityUnresolvable pins #354 on the run
// path: a cwd whose git dir cannot be resolved aborts before any VM work.
func TestResolveIdentityStageErrorsWhenIdentityUnresolvable(t *testing.T) {
	t.Chdir(unresolvableIdentityDir(t))
	_, err := resolveIdentityStage(
		context.Background(),
		options.RunOptions{ResolvedAgent: opencodeResolved(t)},
		&termiotest.Mock{},
	)
	if err == nil {
		t.Fatal("resolveIdentityStage succeeded with an unresolvable identity, want an error")
	}
}

// TestResolveIdentityStageRefusesAssessedWorkspaceBindChange pins the
// preflight guard: a bind root re-resolved after preflight must match the root
// the sensitive-bind policy assessed, or preparation stops before any VM work.
func TestResolveIdentityStageRefusesAssessedWorkspaceBindChange(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	identity, err := git.ResolveIdentity(".")
	if err != nil {
		t.Fatal(err)
	}
	opts := resolvedRunOptions(t, options.RunOptions{
		Agent:         "opencode2",
		WorkspaceBind: &options.AssessedWorkspaceBind{BindRoot: identity.BindRoot},
	})
	if _, err := resolveIdentityStage(context.Background(), opts, &termiotest.Mock{}); err != nil {
		t.Fatalf("resolveIdentityStage with matching assessment: %v", err)
	}
	opts.WorkspaceBind = &options.AssessedWorkspaceBind{
		BindRoot: filepath.Join(dir, "moved"),
	}
	_, err = resolveIdentityStage(context.Background(), opts, &termiotest.Mock{})
	if err == nil {
		t.Fatal("resolveIdentityStage succeeded after the bind root moved, want refusal")
	}
	if !strings.Contains(err.Error(), viperconfig.KeyWorkspaceOnSensitiveBind) {
		t.Errorf("error %q does not name %s", err, viperconfig.KeyWorkspaceOnSensitiveBind)
	}
}

// TestCheckAssessedWorkspaceBind covers the bind-root comparison and the bypass
// when no preflight assessment is carried.
func TestCheckAssessedWorkspaceBind(t *testing.T) {
	identity := git.Identity{BindRoot: "/work"}
	if err := checkAssessedWorkspaceBind(options.RunOptions{}, identity); err != nil {
		t.Fatalf("unassessed options refused: %v", err)
	}
	if err := checkAssessedWorkspaceBind(options.RunOptions{
		WorkspaceBind: &options.AssessedWorkspaceBind{BindRoot: "/work"},
	}, identity); err != nil {
		t.Fatalf("matching assessment refused: %v", err)
	}
	err := checkAssessedWorkspaceBind(options.RunOptions{
		WorkspaceBind: &options.AssessedWorkspaceBind{BindRoot: "/other"},
	}, identity)
	if err == nil || !strings.Contains(err.Error(), "/other") {
		t.Errorf("bind root change error = %v, want refusal naming assessed bind root", err)
	}
}

// TestResolveIdentityStageRefusesOutsideWorktree pins that an outside worktree
// is refused before any state or VM work, naming both roots and the
// bare-worktree layout recipe that the error points to.
func TestResolveIdentityStageRefusesOutsideWorktree(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	checkout, worktree := outsideWorktreeDir(t)
	t.Chdir(worktree)

	_, err := resolveIdentityStage(
		context.Background(),
		options.RunOptions{ResolvedAgent: opencodeResolved(t)},
		&termiotest.Mock{},
	)
	require.Error(t, err)
	require.Contains(t, err.Error(), "outside its checkout")
	require.Contains(t, err.Error(), worktree)
	require.Contains(t, err.Error(), checkout)
	require.Contains(t, err.Error(), docslink.PageURL("recipes/bare-worktrees"))
}

// TestResolveVersionStageLeavesLegacyUpdaterStateUntouched pins that preparation
// no longer folds the retired updater.yaml: the file's bytes stay as written and
// no legacy cadence reaches the root state. A pinned version short-circuits the
// upgrade decision before any network or docker call.
func TestResolveVersionStageLeavesLegacyUpdaterStateUntouched(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	legacyPath := filepath.Join(configpaths.Get().UserStateDir(), "updater.yaml")
	const legacy = "agents:\n  opencode:\n    last_checked: 2020-01-01T00:00:00Z\n"
	if err := os.MkdirAll(filepath.Dir(legacyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := resolveVersionStage(
		context.Background(),
		nil,
		sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)},
		false,
		options.RunOptions{AgentVersion: "1.2.3"},
		&termiotest.Mock{},
	); err != nil {
		t.Fatalf("resolveVersionStage: %v", err)
	}

	got, err := os.ReadFile(legacyPath)
	if err != nil {
		t.Fatalf("read legacy updater state: %v", err)
	}
	if string(got) != legacy {
		t.Fatalf("legacy updater state changed: %q", got)
	}
	root, err := state.ReadRootState()
	if err != nil {
		t.Fatalf("read root state: %v", err)
	}
	if !root.AgentCheck("opencode2").LastChecked.IsZero() {
		t.Fatal("legacy updater cadence reached the root state")
	}
}

func TestBuildOptionsCarriesNoRebuild(t *testing.T) {
	got := buildOptions(options.RunOptions{NoRebuild: true}, "1.0.0", false, false, "/checkout")
	if !got.NoRebuild {
		t.Error("buildOptions dropped NoRebuild")
	}
}

func TestBuildOptionsCarriesBuildCACertificates(t *testing.T) {
	want := []string{"/etc/ssl/certs/corp.pem"}
	got := buildOptions(options.RunOptions{BuildCACertificates: want}, "1.0.0", false, false, "/checkout")
	if diff := cmp.Diff(want, got.BuildCACertificates); diff != "" {
		t.Errorf("BuildCACertificates = %v, want %v (-want +got):\n%s", got.BuildCACertificates, want, diff)
	}
}

func TestBuildOptionsCarriesTheProjectBindRoot(t *testing.T) {
	got := buildOptions(options.RunOptions{}, "1.0.0", false, false, "/checkout")
	if got.ProjectRoot != "/checkout" {
		t.Errorf("ProjectRoot = %q, want the bind root", got.ProjectRoot)
	}
}

// TestPlanImageStagePassesTheSessionBindRootToBuildCAValidation pins that the
// plan-image stage forwards the session identity's bind root to the image
// build, not an empty or unrelated directory: a configured build CA inside that
// root must hit the containment rejection naming the root.
func TestPlanImageStagePassesTheSessionBindRootToBuildCAValidation(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	bindRoot := t.TempDir()
	realBindRoot, err := filepath.EvalSymlinks(bindRoot)
	if err != nil {
		t.Fatal(err)
	}
	caPath := filepath.Join(bindRoot, "corp.pem")
	if err := os.WriteFile(caPath, []byte("certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			if ref == "docker.io/library/debian:trixie-slim" {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
		},
	})
	session := sessionIdentity{
		key:      testVMKey(),
		agent:    opencodeResolved(t),
		identity: git.Identity{BindRoot: bindRoot},
	}
	ui := termiotest.NewTestMock(t)
	_, err = planImageStage(
		context.Background(), docker.Get(), configpaths.Get(), session,
		versionDecision{buildVersion: "1.0.0"}, false,
		options.RunOptions{Agent: "opencode2", BuildCACertificates: []string{caPath}},
		&ui,
	)
	if err == nil || !strings.Contains(err.Error(), "inside the /workspace bind root "+realBindRoot) {
		t.Fatalf("planImageStage error = %v, want a containment rejection naming bind root %s", err, realBindRoot)
	}
	if !strings.Contains(err.Error(), caPath) {
		t.Errorf("planImageStage error = %v, want it to name configured CA %s", err, caPath)
	}
}

func TestResolveWorkspaceDirResolvesSymlinkInCwd(t *testing.T) {
	realDir, linkDir := symlinkedDir(t)
	t.Chdir(linkDir)

	got, err := resolveWorkspaceDir()
	if err != nil {
		t.Fatalf("resolveWorkspaceDir() error = %v", err)
	}
	if got != realDir {
		t.Errorf("resolveWorkspaceDir() = %q, want %q", got, realDir)
	}
}

// TestResolveWorkspaceDirGetwdError pins that a working directory deleted while
// running is reported as a not-exist error the caller can recognize.
func TestResolveWorkspaceDirGetwdError(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.Remove(dir); err != nil {
		t.Skipf("cannot remove cwd: %v", err)
	}

	if _, err := resolveWorkspaceDir(); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("resolveWorkspaceDir error = %v, want fs.ErrNotExist", err)
	}
}

func TestResolveWorkspacePathResolvesSymlink(t *testing.T) {
	realDir, linkDir := symlinkedDir(t)

	got, err := resolveWorkspacePath(linkDir)
	if err != nil {
		t.Fatalf("resolveWorkspacePath() error = %v", err)
	}
	if got != realDir {
		t.Errorf("resolveWorkspacePath() = %q, want %q", got, realDir)
	}
}

// TestResolveWorkspacePathError pins that a missing path is reported as a
// not-exist error the caller can recognize.
func TestResolveWorkspacePathError(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist")

	if _, err := resolveWorkspacePath(missing); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("resolveWorkspacePath error = %v, want fs.ErrNotExist", err)
	}
}

func TestGuestWorkspacePath(t *testing.T) {
	for _, tc := range []struct {
		name     string
		bindRoot string
		cwd      string
		want     string
	}{
		{"cwd is bind root", "/workspace", "/workspace", "/workspace"},
		{"nested directory", "/repo", "/repo/internal/foo", "/workspace/internal/foo"},
		{"nested worktree root", "/root/wt", "/root/wt", "/workspace"},
		{"cwd ancestor of bind root", "/repo/internal", "/repo", mounts.WorkspaceMountPath},
		{"relative bind falls back to mount path", "relative/bind", "/repo", mounts.WorkspaceMountPath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := guestWorkspacePath(tc.bindRoot, tc.cwd); got != tc.want {
				t.Errorf("guestWorkspacePath(%q, %q) = %q, want %q", tc.bindRoot, tc.cwd, got, tc.want)
			}
		})
	}
	t.Run("mixed spelling aligns by component identity", func(t *testing.T) {
		base, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		realParent := filepath.Join(base, "RealParent")
		bindRoot := filepath.Join(realParent, "Checkout")
		if err := os.MkdirAll(filepath.Join(bindRoot, "wt"), 0o755); err != nil {
			t.Fatal(err)
		}
		aliasParent := filepath.Join(base, "alias-parent")
		if err := os.Symlink(realParent, aliasParent); err != nil {
			t.Fatal(err)
		}
		cwd := filepath.Join(aliasParent, "Checkout", "wt")
		if got := guestWorkspacePath(bindRoot, cwd); got != "/workspace/wt" {
			t.Errorf("guestWorkspacePath(%q, %q) = %q, want /workspace/wt", bindRoot, cwd, got)
		}
	})
	t.Run("sibling directories fall back to mount path", func(t *testing.T) {
		base, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		bindRoot := filepath.Join(base, "bind")
		sibling := filepath.Join(base, "sibling")
		for _, dir := range []string{bindRoot, sibling} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if got := guestWorkspacePath(bindRoot, sibling); got != mounts.WorkspaceMountPath {
			t.Errorf("guestWorkspacePath(%q, %q) = %q, want %q", bindRoot, sibling, got, mounts.WorkspaceMountPath)
		}
	})
}

// TestResolveServeHostPort pins the host port a run publishes the agent server
// on: none outside serve-only mode, the port the reconfig plan carried over
// from the existing VM, and otherwise a probed free port that no user port
// mapping claims. A probe range claimed entirely by user mappings fails.
func TestResolveServeHostPort(t *testing.T) {
	serveOnly := options.RunOptions{ServeOnly: true}

	t.Run("not serve-only", func(t *testing.T) {
		got, err := resolveServeHostPort(options.RunOptions{Agent: "opencode2"}, 0)
		if err != nil || got != 0 {
			t.Errorf("resolveServeHostPort = %d, %v; want 0, nil", got, err)
		}
	})
	t.Run("planned port is kept", func(t *testing.T) {
		// Not ServeOnlyBasePort, so probing for a free port instead would differ.
		planned := ports.ServeOnlyBasePort + 17
		got, err := resolveServeHostPort(serveOnly, planned)
		if err != nil || got != planned {
			t.Errorf("resolveServeHostPort(planned %d) = %d, %v; want %d, nil", planned, got, err, planned)
		}
	})
	t.Run("no planned port probes one", func(t *testing.T) {
		got, err := resolveServeHostPort(serveOnly, 0)
		if err != nil || got < ports.ServeOnlyBasePort {
			t.Errorf("resolveServeHostPort(planned 0) = %d, %v; want a probed port >= %d",
				got, err, ports.ServeOnlyBasePort)
		}
	})
	t.Run("probe skips user mappings", func(t *testing.T) {
		opts := options.RunOptions{
			ServeOnly: true,
			Ports:     []ports.PortMapping{{HostPort: ports.ServeOnlyBasePort, GuestPort: 3000}},
		}
		got, err := resolveServeHostPort(opts, 0)
		if err != nil || got == ports.ServeOnlyBasePort {
			t.Errorf("resolveServeHostPort = %d, %v; want a port no user mapping claims", got, err)
		}
	})
	t.Run("every probed port claimed", func(t *testing.T) {
		_, err := resolveServeHostPort(options.RunOptions{ServeOnly: true, Ports: exhaustedPortMappings()}, 0)
		if err == nil || !strings.Contains(err.Error(), "no free host port") {
			t.Errorf("error = %v, want no free host port", err)
		}
	})
}

// TestReportActivePorts pins that the published ports are reported when the
// VM is created or recreated, or kept with its ports unchanged, and not when a
// kept VM defers a port change or no ports are requested.
func TestReportActivePorts(t *testing.T) {
	requested := options.RunOptions{Ports: []ports.PortMapping{{HostPort: 3000, GuestPort: 3000}}}
	cases := []struct {
		name      string
		opts      options.RunOptions
		plan      reconfigPlan
		wantLines int
	}{
		{name: "fresh create", opts: requested, wantLines: 1},
		{
			name:      "recreate",
			opts:      requested,
			plan:      reconfigPlan{decision: reconfigDecision{Recreate: true}},
			wantLines: 1,
		},
		{
			name:      "kept with unchanged ports",
			opts:      requested,
			plan:      reconfigPlan{existingVM: &msbtest.MockSandboxHandle{}},
			wantLines: 1,
		},
		{
			name: "kept with deferred ports",
			opts: requested,
			plan: reconfigPlan{
				existingVM: &msbtest.MockSandboxHandle{},
				decision:   reconfigDecision{PortsChanged: true},
			},
		},
		{name: "nothing requested"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ui := &termiotest.Mock{}
			reportActivePorts(tc.opts, tc.plan, ui)
			if len(ui.InfoCalls) != tc.wantLines {
				t.Errorf("InfoCalls = %v, want %d published-port lines", ui.InfoCalls, tc.wantLines)
			}
		})
	}
}

// TestPrepareHomeVolumeAlwaysOffersRuntimeHomeMigration pins that the hub offers
// the legacy home copy on every prepare path (the --dry-run gate is gone; a
// preview never reaches the hub).
func TestPrepareHomeVolumeAlwaysOffersRuntimeHomeMigration(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	client := &msbtest.MockMsbClient{
		GetVolumeFn: func(_ context.Context, name string) (msb.VolumeHandle, error) {
			return &msbtest.MockVolumeHandle{Name_: name}, nil
		},
	}

	k := state.Key{Slug: "slug", Agent: "opencode2"}
	if err := seedHomeState(k, state.HomeState{HomeVolume: "home-vol", ImageDigest: "sha256:abc123"}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	offered := false
	origOffer := offerRuntimeHomeMigration
	offerRuntimeHomeMigration = func(_ context.Context, _ msb.Client, _ runtimemigration.UI) error {
		offered = true
		return nil
	}
	t.Cleanup(func() { offerRuntimeHomeMigration = origOffer })

	ui := termiotest.NewTestMock(t)
	if _, _, _, err := prepareHomeVolume(
		context.Background(), client, docker.Get(), k, image.ImageInfo{},
		true, /* skipVM */
		state.Fingerprints{},
		&ui,
		offerRuntimeHomeMigration,
	); err != nil {
		t.Fatalf("prepareHomeVolume() error = %v", err)
	}
	if !offered {
		t.Error("the migration offer must run on the prepare path")
	}
}

// TestPrepareHomeVolumeOfferErrorPropagates verifies that a failure from the
// runtime-home migration offer aborts volume setup with a wrapped error.
func TestPrepareHomeVolumeOfferErrorPropagates(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	k := state.Key{Slug: "slug", Agent: "opencode2"}
	wantErr := errors.New("offer boom")
	origOffer := offerRuntimeHomeMigration
	offerRuntimeHomeMigration = func(_ context.Context, _ msb.Client, _ runtimemigration.UI) error {
		return wantErr
	}
	t.Cleanup(func() { offerRuntimeHomeMigration = origOffer })

	ui := termiotest.NewTestMock(t)
	_, _, _, err := prepareHomeVolume(
		context.Background(),
		&msbtest.MockMsbClient{},
		docker.Get(),
		k,
		image.ImageInfo{},
		false,
		state.Fingerprints{},
		&ui,
		offerRuntimeHomeMigration,
	)
	if !errors.Is(err, wantErr) {
		t.Fatalf("prepareHomeVolume() error = %v, want %v", err, wantErr)
	}
}

// TestPrepareHomeVolumeRecoversLostStateFromLiveVM pins home-volume recovery
// after state loss: with no state file but a project VM that still mounts a
// home volume, the existing volume is reused (no duplicate created) and state
// is rewritten to point at it.
func TestPrepareHomeVolumeRecoversLostStateFromLiveVM(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	const recovered = "agents-sandbox-home-slug-20260101T000000"
	k := state.Key{Slug: "slug", Agent: "opencode2"}

	mock := &msbtest.MockMsbClient{
		GetSandboxFn: func(_ context.Context, _ string) (msb.SandboxHandle, error) {
			return &msbtest.MockSandboxHandle{
				Cfg: &msb.SandboxConfig{Image: "img:tag"},
				Mounts: map[string]msb.MountConfig{
					mounts.VMHomeDir: msb.Mount.Named(recovered, msb.MountOptions{}),
				},
			}, nil
		},
		GetVolumeFn: func(_ context.Context, name string) (msb.VolumeHandle, error) {
			if name == recovered {
				return &msbtest.MockVolumeHandle{Name_: name}, nil
			}
			return nil, fmt.Errorf("volume %s not found", name)
		},
		CreateVolumeFn: func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
			t.Fatalf("CreateVolume must not be called during recovery (got %q)", name)
			return nil, errors.New("unexpected CreateVolume")
		},
	}
	msbtest.WithMsbMock(t, mock)

	origOffer := offerRuntimeHomeMigration
	offerRuntimeHomeMigration = func(_ context.Context, _ msb.Client, _ runtimemigration.UI) error { return nil }
	t.Cleanup(func() { offerRuntimeHomeMigration = origOffer })

	ui := termiotest.NewTestMock(t)
	volumes, homeVol, homeState, err := prepareHomeVolume(
		context.Background(),
		mock,
		docker.Get(),
		k,
		image.ImageInfo{Digest: "sha256:def"},
		false,
		state.Fingerprints{},
		&ui,
		offerRuntimeHomeMigration,
	)
	if err != nil {
		t.Fatalf("prepareHomeVolume() error = %v", err)
	}
	if homeVol != recovered {
		t.Errorf("home volume = %q, want recovered %q", homeVol, recovered)
	}
	if volumes == nil {
		t.Error("volume manager = nil, want the manager the reconfig steps use")
	}
	if homeState.HomeVolume != recovered {
		t.Errorf("home state volume = %q, want recovered %q", homeState.HomeVolume, recovered)
	}
	persisted, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("state not rewritten: %v", err)
	}
	if persisted.HomeVolume != recovered {
		t.Errorf("persisted home volume = %q, want %q", persisted.HomeVolume, recovered)
	}
}

// TestPrepareHomeVolumeRecoversPersistedAdoptionVolume pins that a home volume
// adoption recorded in the checkout state, but never handed to this run in
// memory, is recovered from the state instead of a fresh one being created.
func TestPrepareHomeVolumeRecoversPersistedAdoptionVolume(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	const recovered = "agents-sandbox-home-widget-aaa-opencode-9"
	k := state.Key{Slug: "widget-bbb", Agent: "opencode2"}
	if err := seedHomeState(k, state.HomeState{RecoveredHomeVolume: recovered}); err != nil {
		t.Fatalf("seed adoption-recovered state: %v", err)
	}

	mock := &msbtest.MockMsbClient{
		GetSandboxFn: func(_ context.Context, _ string) (msb.SandboxHandle, error) {
			return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: "legacy VM already destroyed"}
		},
		GetVolumeFn: func(_ context.Context, name string) (msb.VolumeHandle, error) {
			if name == recovered {
				return &msbtest.MockVolumeHandle{Name_: name}, nil
			}
			return nil, fmt.Errorf("volume %s not found", name)
		},
		CreateVolumeFn: func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
			t.Fatalf("CreateVolume must not be called during recovery (got %q)", name)
			return nil, errors.New("unexpected CreateVolume")
		},
	}
	msbtest.WithMsbMock(t, mock)

	origOffer := offerRuntimeHomeMigration
	offerRuntimeHomeMigration = func(_ context.Context, _ msb.Client, _ runtimemigration.UI) error { return nil }
	t.Cleanup(func() { offerRuntimeHomeMigration = origOffer })

	ui := termiotest.NewTestMock(t)
	_, homeVol, _, err := prepareHomeVolume(
		context.Background(),
		mock,
		docker.Get(),
		k,
		image.ImageInfo{Digest: "sha256:def"},
		false,
		state.Fingerprints{},
		&ui,
		offerRuntimeHomeMigration,
	)
	if err != nil {
		t.Fatalf("prepareHomeVolume() error = %v", err)
	}
	if homeVol != recovered {
		t.Errorf("home volume = %q, want the adoption-recovered %q", homeVol, recovered)
	}
}

// TestPersistAgentVersionWarnsOnError verifies that a failure to record the
// baked agent version only warns: recording must never fail a run.
func TestAlignFreshHomeImageUpdatesFreshState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "freshproj", Agent: "opencode2"}
	if err := seedHomeState(k, state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:old"}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	home := preparedHome{
		homeState:  state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:old"},
		freshState: true,
	}
	ui := termiotest.NewTestMock(t)
	alignFreshHomeImage(k, "sha256:new", &home, &ui)
	if home.homeState.ImageDigest != "sha256:new" {
		t.Errorf("in-memory ImageDigest = %q, want sha256:new", home.homeState.ImageDigest)
	}
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.ImageDigest != "sha256:new" {
		t.Errorf("persisted ImageDigest = %q, want sha256:new", hs.ImageDigest)
	}

	// An empty digest is a no-op, and a missing state stays missing.
	empty := preparedHome{homeState: state.HomeState{ImageDigest: "sha256:old"}}
	alignFreshHomeImage(k, "", &empty, &ui)
	if empty.homeState.ImageDigest != "sha256:old" {
		t.Errorf("empty digest changed state to %q, want unchanged", empty.homeState.ImageDigest)
	}
}

func TestPersistAgentVersionWarnsOnError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	if err := os.MkdirAll(filepath.Join(state.KeyDir(k), "state.yaml"), 0o700); err != nil {
		t.Fatal(err)
	}

	ui := &termiotest.Mock{}
	persistAgentVersion(k, "2.0.0", ui)

	if !contains(joinStrings(ui.WarnCalls), "could not persist the agent version") {
		t.Errorf("expected a persist warning, got %v", ui.WarnCalls)
	}
}

func TestPersistOfferedVersionMarksExistingState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	if err := seedHomeState(k, state.HomeState{HomeVolume: "vol"}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	persistOfferedVersion(k, "2.0.0", &termiotest.Mock{})

	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if !hs.Offered("2.0.0") {
		t.Errorf("offered set not recorded: %+v", hs.OfferedVersions)
	}
}

func TestPersistOfferedVersionSkipsMissingState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}

	persistOfferedVersion(k, "2.0.0", &termiotest.Mock{})

	if _, err := state.ReadState(k); !errors.Is(err, state.ErrStateNotFound) {
		t.Fatalf("ReadState error = %v, want ErrStateNotFound (no state created)", err)
	}
}

func TestPersistOfferedVersionNoVersionIsNoop(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	if err := seedHomeState(k, state.HomeState{HomeVolume: "vol"}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	persistOfferedVersion(k, "", &termiotest.Mock{})

	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if len(hs.OfferedVersions) != 0 {
		t.Errorf("expected no offered versions, got %v", hs.OfferedVersions)
	}
}

func TestPersistOfferedVersionWarnsOnError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	if err := os.MkdirAll(filepath.Join(state.KeyDir(k), "state.yaml"), 0o700); err != nil {
		t.Fatal(err)
	}

	ui := &termiotest.Mock{}
	persistOfferedVersion(k, "2.0.0", ui)

	if !contains(joinStrings(ui.WarnCalls), "could not persist project state") {
		t.Errorf("expected a persist warning, got %v", ui.WarnCalls)
	}
}

// TestHomeWritersPreserveUnrelatedFields is a property guard over every HomeState
// writer of the run preparation: each writer owns a small set of fields and must leave every
// other field of the existing document untouched. Each case seeds a fully
// populated state, runs one writer, and compares the result against the seed
// with only the writer's owned fields advanced.
func TestHomeWritersPreserveUnrelatedFields(t *testing.T) {
	seed := func() state.HomeState {
		return state.HomeState{
			HomeVolume:      "vol",
			ImageDigest:     "d",
			AgentVersion:    "1.0.0",
			AgentSource:     state.AgentSourceTool,
			DockerSource:    state.AgentSourceTool,
			OfferedVersions: []string{"1.1.0"},
			EnvState:        state.EnvState{Hash: "e"},
			SecretState:     state.SecretState{Hash: "s"},
			NetworkState:    state.NetworkState{Hash: "n"},
			MountState:      state.MountState{Hash: "m"},
		}
	}

	cases := []struct {
		name string
		run  func(t *testing.T, k state.Key)
		want func() state.HomeState
	}{
		{
			name: "persistFingerprints",
			run: func(t *testing.T, k state.Key) {
				t.Helper()
				fingerprints := state.Fingerprints{
					Env:     state.EnvState{Hash: "e2"},
					Secret:  state.SecretState{Hash: "s2"},
					Network: state.NetworkState{Hash: "n2"},
					Mount:   state.MountState{Hash: "m2"},
				}
				if err := persistFingerprints(k, fingerprints); err != nil {
					t.Fatalf("persistFingerprints: %v", err)
				}
			},
			want: func() state.HomeState {
				w := seed()
				w.EnvState = state.EnvState{Hash: "e2"}
				w.SecretState = state.SecretState{Hash: "s2"}
				w.NetworkState = state.NetworkState{Hash: "n2"}
				w.MountState = state.MountState{Hash: "m2"}
				return w
			},
		},
		{
			name: "persistOfferedVersion",
			run: func(t *testing.T, k state.Key) {
				t.Helper()
				persistOfferedVersion(k, "2.0.0", &termiotest.Mock{})
			},
			want: func() state.HomeState {
				w := seed()
				w.OfferedVersions = []string{"1.1.0", "2.0.0"}
				return w
			},
		},
		{
			name: "resolveBuildVersion",
			run: func(t *testing.T, k state.Key) {
				t.Helper()
				orig := existingAgentVersion
				existingAgentVersion = func(context.Context, docker.Client, string, string) (string, bool) { return "1.2.3", true }
				t.Cleanup(func() { existingAgentVersion = orig })
				// The recorded baseline disagrees, so the image label wins.
				got, err := resolveBuildVersion(
					context.Background(),
					docker.Get(),
					k,
					opencodeResolved(t),
					false,
					&termiotest.Mock{},
					options.RunOptions{NoRebuild: true},
				)
				if err != nil {
					t.Fatalf("resolveBuildVersion: %v", err)
				}
				if got.buildVersion != "1.2.3" {
					t.Fatalf("resolveBuildVersion = %q, want 1.2.3", got.buildVersion)
				}
			},
			want: func() state.HomeState {
				w := seed()
				w.AgentVersion = "1.2.3"
				return w
			},
		},
		{
			name: "persistAgentVersion",
			run: func(t *testing.T, k state.Key) {
				t.Helper()
				persistAgentVersion(k, "2.0.0", &termiotest.Mock{})
			},
			want: func() state.HomeState {
				w := seed()
				w.AgentVersion = "2.0.0"
				return w
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := state.Key{Slug: "proj", Agent: "opencode2"}
			if err := seedHomeState(k, seed()); err != nil {
				t.Fatalf("seed home state: %v", err)
			}
			tc.run(t, k)
			got, err := state.ReadState(k)
			if err != nil {
				t.Fatalf("ReadState: %v", err)
			}
			if want := tc.want(); !reflect.DeepEqual(*got, want) {
				t.Errorf("writer changed unrelated fields:\n got %+v\nwant %+v", *got, want)
			}
		})
	}
}

func TestLiveHomeVolumeReturnsMountedVolume(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	k := state.Key{Slug: "slug", Agent: "opencode2"}
	mock := &msbtest.MockMsbClient{
		GetSandboxFn: func(_ context.Context, _ string) (msb.SandboxHandle, error) {
			return &msbtest.MockSandboxHandle{
				Cfg: &msb.SandboxConfig{Image: "img:tag"},
				Mounts: map[string]msb.MountConfig{
					mounts.VMHomeDir: msb.Mount.Named("home-vol", msb.MountOptions{}),
				},
			}, nil
		},
	}

	if got, err := liveHomeVolume(context.Background(), mock, k, &termiotest.Mock{}); got != "home-vol" || err != nil {
		t.Errorf("liveHomeVolume() = %q, %v; want %q and no error", got, err, "home-vol")
	}
}

// TestKeptVMMountedHome pins the readable named home mount lookup a kept VM's
// session reports, including every way the mount can be unknown.
func TestKeptVMMountedHome(t *testing.T) {
	for name, testCase := range map[string]struct {
		handle msb.SandboxHandle
		want   string
	}{
		"nil handle":        {handle: nil, want: ""},
		"unreadable mounts": {handle: &msbtest.MockSandboxHandle{MountsErr: errors.New("mounts boom")}, want: ""},
		"no home mount": {handle: &msbtest.MockSandboxHandle{Mounts: map[string]msb.MountConfig{
			"/data": msb.Mount.Named("data", msb.MountOptions{}),
		}}, want: ""},
		"named home": {handle: &msbtest.MockSandboxHandle{Mounts: map[string]msb.MountConfig{
			mounts.VMHomeDir: msb.Mount.Named("mounted-home", msb.MountOptions{}),
		}}, want: "mounted-home"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := keptVMMountedHome(testCase.handle); got != testCase.want {
				t.Errorf("keptVMMountedHome() = %q, want %q", got, testCase.want)
			}
		})
	}
}

// TestPlanReconfigStageSkipVMKeepsTheHomeVolume pins that a dry run applies its
// migrate action without replacing the volume, logging the deferral instead.
func TestPlanReconfigStageSkipVMKeepsTheHomeVolume(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withoutMemoryEnv(t)
	handle := &msbtest.MockSandboxHandle{
		Name_:     "vm",
		Status_:   msb.SandboxStatusRunning,
		ConnectSb: &msbtest.MockSandbox{},
		Cfg:       &msb.SandboxConfig{Image: "img:old"},
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
		return handle, nil
	}}
	msbtest.WithMsbMock(t, client)
	ui := termiotest.NewTestMock(t)
	opts := options.RunOptions{Agent: "opencode2", HomeVolumeOnImageChange: "migrate"}
	session := sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)}
	home := preparedHome{
		client:     client,
		volumes:    volume.NewManager(docker.Get()),
		homeVolume: "vol",
		homeState:  state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:old"},
	}

	plan, err := planReconfigForTest(t,
		context.Background(),
		configpaths.Get(),
		session,
		image.ImageInfo{DockerTag: "img:new", Ref: "img:new", Digest: "sha256:new"},
		home,
		true,
		opts,
		&ui,
	)
	if err != nil {
		t.Fatalf("planReconfigForTest: %v", err)
	}
	if plan.homeVolume != "vol" {
		t.Errorf("plan homeVolume = %q, want the skipped dry run's vol", plan.homeVolume)
	}
	if plan.decision.HomeAction == nil || *plan.decision.HomeAction != volume.ActionMigrate {
		t.Errorf("plan HomeAction = %v, want migrate", plan.decision.HomeAction)
	}
	if !contains(joinStrings(ui.InfoCalls), "dry-run-vm: migrate deferred") {
		t.Errorf("infos = %v, want the migrate deferral notice", ui.InfoCalls)
	}
}

func TestLiveHomeVolumeNoVM(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	k := state.Key{Slug: "slug", Agent: "opencode2"}
	client := &msbtest.MockMsbClient{}
	if got, err := liveHomeVolume(context.Background(), client, k, &termiotest.Mock{}); got != "" || err != nil {
		t.Errorf("liveHomeVolume() = %q, %v; want empty and no error when no VM exists", got, err)
	}
}

// TestLiveHomeVolumeMountsError pins that unreadable mounts are not absence.
func TestLiveHomeVolumeMountsError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	k := state.Key{Slug: "slug", Agent: "opencode2"}
	mock := &msbtest.MockMsbClient{
		GetSandboxFn: func(_ context.Context, _ string) (msb.SandboxHandle, error) {
			return &msbtest.MockSandboxHandle{
				Cfg:       &msb.SandboxConfig{Image: "img:tag"},
				MountsErr: errors.New("mounts boom"),
			}, nil
		},
	}

	if got, err := liveHomeVolume(context.Background(), mock, k, &termiotest.Mock{}); got != "" || err == nil {
		t.Errorf("liveHomeVolume() = %q, %v; want empty with a mounts error", got, err)
	}
}

func TestLiveHomeVolumeLookupError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	k := state.Key{Slug: "slug", Agent: "opencode2"}
	mock := &msbtest.MockMsbClient{
		GetSandboxFn: func(_ context.Context, _ string) (msb.SandboxHandle, error) {
			return nil, errors.New("lookup boom")
		},
	}

	if got, err := liveHomeVolume(context.Background(), mock, k, &termiotest.Mock{}); got != "" || err == nil {
		t.Errorf("liveHomeVolume() = %q, %v; want empty with a lookup error", got, err)
	}
}

func TestRetireSupersededReviewRequiresAConfirmedReplacement(t *testing.T) {
	for _, mounted := range []string{"replacement", "review-home", ""} {
		t.Run(mounted, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			key := state.Key{Slug: "recovery", Agent: "opencode2"}
			review := &state.LearnSession{HomeVolume: "review-home", ArtefactPath: "capture.json"}
			require.NoError(t, seedHomeState(key, state.HomeState{HomeVolume: "replacement", Learn: review}))
			plan := reconfigPlan{
				homeVolume: "replacement",
				existingVM: &msbtest.MockSandboxHandle{Mounts: map[string]msb.MountConfig{
					mounts.VMHomeDir: msb.Mount.Named(mounted, msb.MountOptions{}),
				}},
			}
			retireSupersededReview(key, review, plan, vm.VMBootConnected, false, &termiotest.Mock{})
			persisted, err := state.ReadState(key)
			require.NoError(t, err)
			if mounted == "replacement" {
				require.Nil(t, persisted.Learn)
			} else {
				require.Equal(t, review, persisted.Learn)
			}
		})
	}
}

func TestPrepareHomeVolumeLeavesPendingReviewWhenTheLiveMountIsUnknown(t *testing.T) {
	for _, lookupError := range []error{nil, errors.New("mount lookup failed")} {
		t.Run(fmt.Sprintf("lookup error: %v", lookupError), func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			key := state.Key{Slug: "slug", Agent: "opencode2"}
			original := state.HomeState{
				HomeVolume: "missing-home",
				Learn:      &state.LearnSession{HomeVolume: "review-home", ArtefactPath: "capture.json"},
			}
			if err := seedHomeState(key, original); err != nil {
				t.Fatal(err)
			}
			client := &msbtest.MockMsbClient{
				GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
					return &msbtest.MockSandboxHandle{MountsErr: lookupError}, nil
				},
				CreateVolumeFn: func(context.Context, string, msb.VolumeSpec) (msb.VolumeHandle, error) {
					t.Fatal("an unknown live mount must not trigger a replacement home")
					return nil, errors.New("unexpected volume creation")
				},
			}
			_, _, _, err := prepareHomeVolume(
				t.Context(),
				client,
				docker.Get(),
				key,
				image.ImageInfo{},
				false,
				state.Fingerprints{},
				&termiotest.Mock{},
				func(context.Context, msb.Client, runtimemigration.UI) error { return nil },
			)
			if err == nil || !strings.Contains(err.Error(), "checking the project VM for home-volume recovery") {
				t.Fatalf("prepareHomeVolume error = %v, want the recovery lookup failure", err)
			}
			if persisted, err := state.ReadState(key); err != nil || !reflect.DeepEqual(&original, persisted) {
				t.Fatalf("state = %+v, %v; want unchanged state %+v", persisted, err, original)
			}
		})
	}
}

// TestLiveHomeVolumeNilHandle pins that a lookup returning no handle and no
// error yields no volume.
func TestLiveHomeVolumeNilHandle(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	k := state.Key{Slug: "slug", Agent: "opencode2"}
	mock := &msbtest.MockMsbClient{
		GetSandboxFn: func(_ context.Context, _ string) (msb.SandboxHandle, error) {
			return nil, nil //nolint:nilnil // exercises the defensive nil-handle branch
		},
	}

	if got, err := liveHomeVolume(context.Background(), mock, k, &termiotest.Mock{}); got != "" || err != nil {
		t.Errorf("liveHomeVolume() = %q, %v; want empty and no error for a nil handle", got, err)
	}
}

// TestPersistConfigHashesRecordsFingerprints pins that the desired fingerprints
// are persisted after a fresh VM creation.
func TestPersistConfigHashesRecordsFingerprints(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)

	slug := "hashproj"
	k := state.Key{Slug: slug, Agent: "opencode2"}
	if err := seedHomeState(k, state.NewHomeState("vol", "digest")); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	policy := network.Policy{Profiles: []network.Profile{network.ProfileNone}}

	persistConfigHashes(
		k,
		state.Fingerprints{
			Network: state.BuildNetworkState(policy),
			Mount:   state.BuildMountState(nil),
		},
		&ui,
	)

	st, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState after persistConfigHashes: %v", err)
	}
	if st.NetworkState.Hash == "" {
		t.Error("expected network state hash to be persisted")
	}
	if st.MountState.Hash == "" {
		t.Error("expected mount state hash to be persisted")
	}
}

// TestPersistConfigHashesWarnsOnError pins that a failure to persist the
// fingerprints (a corrupt state file) is a warning, not a run failure.
func TestPersistConfigHashesWarnsOnError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)

	slug := "corrupthashproj"
	sdir := filepath.Join(configpaths.Get().UserStateDir(), slug, "opencode2")
	if err := os.MkdirAll(sdir, 0o700); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, sdir, "state.yaml", "{ corrupted: yaml: [")

	persistConfigHashes(
		state.Key{Slug: slug, Agent: "opencode2"},
		state.Fingerprints{
			Network: state.BuildNetworkState(network.Policy{Profiles: []network.Profile{network.ProfileNone}}),
		},
		&ui,
	)

	if len(ui.WarnCalls) != 1 || !contains(ui.WarnCalls[0], "persisting config fingerprints") {
		t.Errorf("expected one warning about persisting config fingerprints, got %v", ui.WarnCalls)
	}
}

func TestProjectVMCreationMapsVMInputs(t *testing.T) {
	key := state.Key{Slug: "proj", Agent: "opencode2"}
	client := &msbtest.MockMsbClient{}
	dclient := &dockertest.MockDockerClient{}
	existing := &msbtest.MockSandboxHandle{Name_: "existing"}
	env := envsecret.EnvSecrets{Vars: map[string]string{"K": "V"}}
	ui := &termiotest.Mock{}
	var lockKey, startLockKey options.ProjectVMKey
	lock := func(k options.ProjectVMKey) (func(), error) {
		lockKey = k
		return func() {}, nil
	}
	startLock := func(k options.ProjectVMKey) (func(), error) {
		startLockKey = k
		return func() {}, nil
	}
	opts := options.RunOptions{
		Recreate:       true,
		Network:        network.Policy{DNSServers: []string{"1.1.1.1"}},
		Memory:         "4G",
		TmpSize:        "512M",
		DiskSize:       "20G",
		WorkspaceQuota: "1G",
		CPUs:           4,
		NestedVirt:     true,
		IdleTimeout:    5 * time.Minute,
		MaxLifetime:    2 * time.Hour,
		Ports:          []ports.PortMapping{{HostPort: 8080, GuestPort: 80}},
		Mounts: mounts.Mounts{
			"/data": mounts.BindMount{Source: "/host/data", Readonly: true},
		},
		ServeOnly:     true,
		ServeHostPort: 4096,
		Seams: options.Seams{
			ProjectVMLock:      lock,
			ProjectVMStartLock: startLock,
		},
	}
	plan := reconfigPlan{
		existingVM:    existing,
		homeVolume:    "home-vol",
		serveHostPort: 4096,
		decision:      reconfigDecision{Recreate: true},
		limits: plannedLimits{
			memory:          "8G",
			diskSize:        "40G",
			workspaceQuota:  "2G",
			tmpSize:         "1G",
			autogrowEnabled: true,
			autogrowMax:     "16G",
		},
	}
	imageInfo := image.ImageInfo{DockerTag: "img:tag", Ref: "img:ref", Digest: "sha256:runner"}
	identity := sessionIdentity{
		key:      key,
		identity: git.Identity{BindRoot: "/repo", RepoSlug: "repo-slug"},
		mounts:   opts.Mounts,
	}

	got := projectVMCreationFor(
		identity, imageInfo, preparedHome{client: client, dclient: dclient, env: env}, &plan, true, opts, ui,
	)

	if got.Client != client || got.DockerClient != dclient || !reflect.DeepEqual(got.Image, imageInfo) ||
		got.HomeVolume != "home-vol" || got.RepoPath != "/repo" || got.Key != key ||
		got.Existing != existing || got.RepoSlug != "repo-slug" || !got.SkipVM ||
		!reflect.DeepEqual(got.Env, env) || got.UI != ui {
		t.Errorf("identity/runtime fields not mapped: %+v", got)
	}
	wantConfig := vm.ProjectVMConfig{
		Recreate:       true,
		Network:        opts.Network,
		Memory:         "8G",
		TmpSize:        "1G",
		DiskSize:       "40G",
		WorkspaceQuota: "2G",
		CPUs:           4,
		NestedVirt:     true,
		IdleTimeout:    5 * time.Minute,
		MaxLifetime:    2 * time.Hour,
		Ports:          opts.Ports,
		Mounts:         opts.Mounts,
		ServeOnly:      true,
		ServeHostPort:  4096,
	}
	if !reflect.DeepEqual(got.Config, wantConfig) {
		t.Errorf("Config = %+v, want %+v", got.Config, wantConfig)
	}
	if got.Seams.ProjectVMLock == nil || got.Seams.ProjectVMStartLock == nil {
		t.Fatalf("seam callbacks not mapped: %+v", got.Seams)
	}
	release, err := got.Seams.ProjectVMLock(options.ProjectVMKey{Slug: "lock", Agent: "a"})
	if err != nil {
		t.Fatalf("ProjectVMLock seam: %v", err)
	}
	release()
	release, err = got.Seams.ProjectVMStartLock(options.ProjectVMKey{Slug: "start", Agent: "a"})
	if err != nil {
		t.Fatalf("ProjectVMStartLock seam: %v", err)
	}
	release()
	if lockKey != (options.ProjectVMKey{Slug: "lock", Agent: "a"}) ||
		startLockKey != (options.ProjectVMKey{Slug: "start", Agent: "a"}) {
		t.Errorf("seam callbacks mapped to wrong fields: lock=%+v start=%+v", lockKey, startLockKey)
	}
}

// bootSetupLockMapsContextKey and its sentinel mark the context the maps test
// passes to the BootSetupLock seam; the seam reads the sentinel, so the test
// recognizes the forwarded context without holding it.
type bootSetupLockMapsContextKey struct{}

const bootSetupLockMapsContextSentinel = "maps setup"

// bootSetupLockMapsRecord records what the maps-test BootSetupLock seam was
// invoked with and what it returned.
type bootSetupLockMapsRecord struct {
	calls        int
	contextValue any
	key          options.ProjectVMKey
	wait         func()
	released     bool
	lockErr      error
}

func (record *bootSetupLockMapsRecord) release() { record.released = true }

// bootSetupLockMapsSeam supplies a BootSetupLock seam that records its inputs
// and returns a fixed release function and error, so the test can check the
// context, key, wait callback, release function, and error are forwarded.
func bootSetupLockMapsSeam() (func(context.Context, options.ProjectVMKey, func()) (func(), error), *bootSetupLockMapsRecord) {
	record := &bootSetupLockMapsRecord{lockErr: errors.New("boot setup lock boom")}
	return func(ctx context.Context, key options.ProjectVMKey, onWait func()) (func(), error) {
		record.calls++
		record.contextValue = ctx.Value(bootSetupLockMapsContextKey{})
		record.key = key
		record.wait = onWait
		return record.release, record.lockErr
	}, record
}

// assertBootSetupLockSeamForwarded invokes the mapped BootSetupLock seam once
// and checks it got the context, key, and wait callback the test passed and
// returned the injected release function and error.
func assertBootSetupLockSeamForwarded(
	t *testing.T,
	seam func(context.Context, options.ProjectVMKey, func()) (func(), error),
	seen *bootSetupLockMapsRecord,
	key options.ProjectVMKey,
) {
	t.Helper()
	if seam == nil {
		t.Fatal("BootSetupLock seam not mapped")
	}
	waitInvoked := false
	lockContext := context.WithValue(
		context.Background(), bootSetupLockMapsContextKey{}, bootSetupLockMapsContextSentinel,
	)
	mappedRelease, mappedErr := seam(lockContext, key, func() { waitInvoked = true })
	if seen.calls != 1 {
		t.Fatalf("BootSetupLock seam invoked %d times, want 1", seen.calls)
	}
	if seen.contextValue != bootSetupLockMapsContextSentinel {
		t.Error("BootSetupLock seam did not get the context the test passed")
	}
	if seen.key != key {
		t.Errorf("BootSetupLock seam did not get the key the test passed: %+v", seen.key)
	}
	if seen.wait == nil {
		t.Error("BootSetupLock seam did not get the wait callback the test passed")
	} else {
		seen.wait()
		if !waitInvoked {
			t.Error("BootSetupLock seam stored a different wait callback than the test passed")
		}
	}
	if !errors.Is(mappedErr, seen.lockErr) {
		t.Errorf("BootSetupLock seam error = %v, want %v", mappedErr, seen.lockErr)
	}
	mappedRelease()
	if !seen.released {
		t.Error("BootSetupLock seam returned a release function other than the injected one")
	}
}

func TestSandboxSetupMapsSetupInputs(t *testing.T) {
	key := state.Key{Slug: "proj", Agent: "opencode2"}
	sb := &msbtest.MockSandbox{Name_: "vm"}
	resolved := opencodeResolved(t)
	cfs := &reprovision.ConfigFiles{Keys: []string{"/home/dev/.config/opencode/opencode.jsonc"}}
	ui := &termiotest.Mock{}
	identity := sessionIdentity{key: key, agent: resolved, guestCWD: "/workspace/sub"}
	plan := reconfigPlan{configFiles: cfs, decision: reconfigDecision{Restart: true}}
	imageInfo := image.ImageInfo{Digest: "sha256:runner"}
	var healthCalls int
	health := func(context.Context, msb.Sandbox, guest.HTTPRequest) (string, int, error) {
		healthCalls++
		return "ok", 0, nil
	}
	bootLockSeam, bootLockSeen := bootSetupLockMapsSeam()
	opts := options.RunOptions{
		ServeOnly:          true,
		Worktree:           options.WorktreeSpec{Name: "wt", Base: "main"},
		DockerReadyTimeout: 7 * time.Second,
		DaemonReadyTimeout: 11 * time.Second,
		Seams: options.Seams{
			ProjectVMLock:   func(k options.ProjectVMKey) (func(), error) { return func() {}, nil },
			BootSetupLock:   bootLockSeam,
			HookInteractive: func() bool { return true },
			DaemonHealth:    health,
		},
	}
	guardCalled := false
	guard := vm.ProvisionGuard(func(provision func() reprovision.ProvisionOutcome) {
		guardCalled = true
		provision()
	})

	setup := sandboxSetupFor(identity, sb, vm.VMBootStarted, plan, imageInfo, opts, ui, guard)

	if setup.Key != key || setup.Sandbox != sb || setup.Agent.Profile != resolved.Profile ||
		setup.ConfigFiles != cfs || setup.UI != ui || !setup.Restart ||
		setup.Boot != vm.VMBootStarted || setup.ImageDigest != "sha256:runner" ||
		setup.GuestCWD != "/workspace/sub" || !setup.ServeOnly ||
		setup.Worktree != opts.Worktree || setup.DockerReadyTimeout != 7*time.Second ||
		setup.DaemonReadyTimeout != 11*time.Second {
		t.Errorf("SandboxSetup fields not mapped: %+v", setup)
	}
	if setup.GuardProvisioning == nil {
		t.Fatal("GuardProvisioning is nil")
	}
	setup.GuardProvisioning(func() reprovision.ProvisionOutcome {
		return reprovision.ProvisionOutcome{}
	})
	if !guardCalled {
		t.Error("GuardProvisioning did not call the stage guard")
	}
	if setup.Seams.HookInteractive == nil || !setup.Seams.HookInteractive() {
		t.Error("HookInteractive seam not mapped")
	}
	if setup.Seams.ProjectVMLock == nil {
		t.Fatal("ProjectVMLock seam not mapped")
	}
	release, err := setup.Seams.ProjectVMLock(options.ProjectVMKey{Slug: "proj", Agent: "opencode2"})
	if err != nil {
		t.Fatalf("ProjectVMLock seam: %v", err)
	}
	release()
	assertBootSetupLockSeamForwarded(
		t, setup.Seams.BootSetupLock, bootLockSeen, options.ProjectVMKey{Slug: "proj", Agent: "opencode2"},
	)
	if setup.Seams.DaemonHealth == nil {
		t.Fatal("DaemonHealth seam not mapped")
	}
	if out, code, err := setup.Seams.DaemonHealth(context.Background(), sb, guest.HTTPRequest{}); err != nil ||
		out != "ok" || code != 0 || healthCalls != 1 {
		t.Errorf("DaemonHealth seam = (%q, %d, %v), calls %d; want (ok, 0, nil), calls 1", out, code, err, healthCalls)
	}
}

func TestSessionServeHostPort(t *testing.T) {
	s := &Session{ServeHostPort: 4096, ServePortDeferred: true}
	if got := s.ServeHostPort; got != 4096 {
		t.Errorf("ServeHostPort() = %d, want 4096", got)
	}
	if !s.ServePortDeferred {
		t.Error("ServePortDeferred() = false, want true")
	}
	if (&Session{}).ServePortDeferred {
		t.Error("ServePortDeferred() on a session without deferral = true, want false")
	}
}

// TestSessionAccessors pins the Session accessors and that Cleanup detaches
// the sandbox handle, and is a no-op on a session without one.
func TestSessionAccessors(t *testing.T) {
	detached := false
	sb := &msbtest.MockSandbox{DetachFn: func(context.Context) error {
		detached = true
		return nil
	}}
	s := &Session{Sandbox: sb, Target: "/tmp/target", HomeVolume: "home-vol"}
	if got := s.HomeVolume; got != "home-vol" {
		t.Errorf("HomeVolume() = %q, want home-vol", got)
	}
	if got := s.Sandbox; got != sb {
		t.Errorf("Sandbox() = %v, want the stored sandbox", got)
	}
	if got := s.Target; got != "/tmp/target" {
		t.Errorf("Target() = %q, want /tmp/target", got)
	}
	s.Cleanup()
	if !detached {
		t.Error("Cleanup() did not detach the sandbox")
	}

	nilSession := &Session{}
	if got := nilSession.Sandbox; got != nil {
		t.Errorf("Sandbox() on nil VM = %v, want nil", got)
	}
	nilSession.Cleanup()
}

// TestNewSessionExposesResizerAndBootMax pins the values the auto-grow
// supervisor and the repair offer read off the prepared session: the live
// sandbox as a msb.SandboxResizer, the VM's live boot maximum (the plan's for a
// reused VM, the freshly created VM's for a recreated one), and the offer
// ceiling a kept VM raises to the current host figure.
func TestNewSessionExposesResizerAndBootMax(t *testing.T) {
	// Pin the host figure so the fallback and offer assertions are deterministic.
	t.Cleanup(hostfigures.OverrideTotalMemoryGiBForTest(func() int { return 32 }))
	sb := &resizeTrackingSandbox{MockSandbox: &msbtest.MockSandbox{Name_: "vm"}}
	identity := sessionIdentity{key: state.Key{Slug: "s", Agent: "opencode2"}}

	kept := newSession(
		sb,
		identity,
		"/target",
		"",
		reconfigPlan{bootMaxMemoryMiB: 8192},
		vm.VMBootConnected,
		reprovision.ProvisionOutcome{},
	)
	if kept.Resizer == nil {
		t.Error("Resizer() = nil, want the sandbox as a msb.SandboxResizer")
	}
	if got := kept.BootMaxMemoryMiB; got != 8192 {
		t.Errorf("BootMaxMemoryMiB() = %d, want the plan's 8192", got)
	}
	// A kept VM offers up to the current host figure so a host RAM increase can
	// still suggest a raise the next launch's recreate honours.
	if got, want := kept.OfferBootMaxMemoryMiB, uint32(32*1024); got != want {
		t.Errorf("OfferBootMaxMemoryMiB() = %d, want the host figure %d", got, want)
	}

	// A VM recreated in this run takes the new VM's maximum, not the
	// pre-recreate plan value.
	recreated := newSession(
		sb,
		identity,
		"/target",
		"",
		reconfigPlan{bootMaxMemoryMiB: 8192},
		vm.VMBootCreated,
		reprovision.ProvisionOutcome{},
	)
	if got, want := recreated.BootMaxMemoryMiB, uint32(32*1024); got != want {
		t.Errorf("BootMaxMemoryMiB(recreated) = %d, want the created VM's %d", got, want)
	}
	if got, want := recreated.OfferBootMaxMemoryMiB, uint32(32*1024); got != want {
		t.Errorf("OfferBootMaxMemoryMiB(recreated) = %d, want the created VM's %d", got, want)
	}

	fallback := newSession(
		sb,
		identity,
		"/target",
		"",
		reconfigPlan{},
		vm.VMBootConnected,
		reprovision.ProvisionOutcome{},
	)
	if got, want := fallback.BootMaxMemoryMiB, uint32(32*1024); got != want {
		t.Errorf("BootMaxMemoryMiB() = %d, want the host fallback %d", got, want)
	}

	plain := newSession(
		&msbtest.MockSandbox{Name_: "vm"},
		identity,
		"/target",
		"",
		reconfigPlan{},
		vm.VMBootConnected,
		reprovision.ProvisionOutcome{},
	)
	if got := plain.Resizer; got != nil {
		t.Errorf("Resizer() = %v for a sandbox without live resize, want nil", got)
	}
}

func TestNewSessionExposesTheLauncherHomeFiles(t *testing.T) {
	t.Cleanup(hostfigures.OverrideTotalMemoryGiBForTest(func() int { return 32 }))
	identity := sessionIdentity{key: state.Key{Slug: "s", Agent: "opencode2"}}
	newWith := func(outcome reprovision.ProvisionOutcome) *Session {
		return newSession(&msbtest.MockSandbox{Name_: "vm"}, identity, "/target", "",
			reconfigPlan{}, vm.VMBootConnected, outcome)
	}
	//exhaustruct:ignore // only the provisioned files matter here
	configFiles := &reprovision.ConfigFiles{
		MergedPath: "/home/dev/.config/opencode/opencode.jsonc", Merged: []byte(`{"share":"manual"}`),
		HasSnippets: true,
	}
	if provisioned := newWith(reprovision.ProvisionOutcome{}).HomeProvisioned; provisioned {
		t.Error("HomeProvisioned reports a home no provisioning wrote")
	}
	sb := &msbtest.MockSandbox{FSValue_: newPrepareTestFS(nil), ShellCalls: &[]string{}, ExecCalls: &[]string{}}
	outcome, err := reprovision.Provision(context.Background(), sb, configFiles, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}

	provisionedSession := newWith(outcome)
	files, provisioned := provisionedSession.LauncherHomeFiles, provisionedSession.HomeProvisioned

	want := map[string][]byte{"/home/dev/.config/opencode/opencode.jsonc": []byte(`{"share":"manual"}`)}
	if !provisioned || !reflect.DeepEqual(files, want) {
		t.Errorf("LauncherHomeFiles = %q, %v; want %q, true", files, provisioned, want)
	}
	const gitconfig = "/home/dev/.gitconfig"
	//exhaustruct:ignore // only the home file matters here
	changed := &reprovision.ConfigFiles{HomeFiles: map[string][]byte{gitconfig: []byte("b")}}
	attached := &msbtest.MockSandbox{
		FSValue_: newPrepareTestFS(map[string][]byte{"/tmp/agents-sandbox-home-files.json": []byte("{}")}),
	}
	changedOutcome, err := reprovision.Provision(context.Background(), attached, changed, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if got := newWith(changedOutcome).UnappliedHomeFiles; !reflect.DeepEqual(got, []string{gitconfig}) {
		t.Errorf("UnappliedHomeFiles = %q, want the file the VM does not hold", got)
	}
	if empty := newWith(reprovision.ProvisionOutcome{}); empty.LauncherHomeFiles != nil || empty.HomeProvisioned {
		t.Errorf(
			"LauncherHomeFiles = %q, %v with a zero outcome, want none",
			empty.LauncherHomeFiles,
			empty.HomeProvisioned,
		)
	}
}

// TestNewSessionKeepsThePlanBootMaxWhenTheCreatedVMFigureIsUnknown pins the
// created-VM override: an unreadable created maximum must not overwrite the
// plan's recorded value.
func TestNewSessionKeepsThePlanBootMaxWhenTheCreatedVMFigureIsUnknown(t *testing.T) {
	t.Cleanup(hostfigures.OverrideTotalMemoryGiBForTest(func() int { return 0 }))
	sb := &resizeTrackingSandbox{MockSandbox: &msbtest.MockSandbox{Name_: "vm"}}

	session := newSession(
		sb,
		sessionIdentity{key: state.Key{Slug: "s", Agent: "opencode2"}},
		"/target",
		"",
		reconfigPlan{bootMaxMemoryMiB: 8192},
		vm.VMBootCreated,
		reprovision.ProvisionOutcome{},
	)
	if got := session.BootMaxMemoryMiB; got != 8192 {
		t.Errorf("BootMaxMemoryMiB() = %d; want the plan's 8192 when the created figure is unknown", got)
	}
}

// resizeTrackingSandbox is a msb.Sandbox that also implements
// msb.SandboxResizer, as the live project sandbox does.
type resizeTrackingSandbox struct {
	*msbtest.MockSandbox
}

func (s *resizeTrackingSandbox) ModifyWithResizeTracking(
	context.Context, msb.ModifyOptions,
) (*msb.SandboxModificationResult, error) {
	return &msb.SandboxModificationResult{}, nil
}

func (s *resizeTrackingSandbox) WaitForResizeOperations(
	context.Context, []msb.ResizeOperation, time.Duration,
) ([]msb.ResizeStatus, error) {
	return nil, nil
}

func TestSessionGuestCWD(t *testing.T) {
	s := &Session{GuestCWD: "/workspace/sub"}
	if got := s.GuestCWD; got != "/workspace/sub" {
		t.Errorf("GuestCWD() = %q, want %q", got, "/workspace/sub")
	}
}

// TestNewSessionExposesThePlanLimitsNotTheConfigured pins that the prepared
// session carries the plan's applied limits, which include raises accepted while
// planning, not the run's CLI-resolved values: the post-attach offers build on
// AppliedLimits, and the two differ after a same-run raise.
func TestNewSessionExposesThePlanLimitsNotTheConfigured(t *testing.T) {
	t.Cleanup(hostfigures.OverrideTotalMemoryGiBForTest(func() int { return 16 }))
	plan := reconfigPlan{
		serveHostPort: 4096,
		limits: plannedLimits{
			memory: "12G", diskSize: "4G", workspaceQuota: "16G", tmpSize: "2G",
			autogrowEnabled: true,
		},
	}

	s := newSession(
		nil,
		sessionIdentity{key: state.Key{Slug: "s", Agent: "opencode2"}},
		"/target",
		"sha256:runner",
		plan,
		vm.VMBootConnected,
		reprovision.ProvisionOutcome{},
	)

	want := AppliedLimits{
		Memory: "12G", DiskSize: "4G", WorkspaceQuota: "16G", TmpSize: "2G", AutogrowEnabled: true,
	}
	if got := s.AppliedLimits; got != want {
		t.Errorf("AppliedLimits() = %+v, want the plan's %+v, not the configured values", got, want)
	}
	if got := s.ImageDigest; got != "sha256:runner" {
		t.Errorf("ImageDigest() = %q, want the runner image digest", got)
	}
	if got := s.ServeHostPort; got != 4096 {
		t.Errorf("ServeHostPort() = %d, want the plan's resolved 4096", got)
	}
}

// TestConnectedImageDigest pins which image the session keys an image-scoped
// cache to: a VM this run created runs the planned image, a kept VM runs its
// recorded image, and an unrecorded kept VM leaves the digest unknown so the
// cache is bypassed.
func TestConnectedImageDigest(t *testing.T) {
	for _, tc := range []struct {
		name           string
		plannedDigest  string
		recordedDigest string
		liveImageRef   string
		boot           vm.VMBoot
		want           string
	}{
		{
			name:           "created VM runs the planned image",
			plannedDigest:  "sha256:new",
			recordedDigest: "sha256:old",
			liveImageRef:   "proj:opencode.old",
			boot:           vm.VMBootCreated,
			want:           "sha256:new",
		},
		{
			name:           "connected VM runs its recorded image",
			plannedDigest:  "sha256:new",
			recordedDigest: "sha256:old",
			liveImageRef:   "proj:opencode.old",
			boot:           vm.VMBootConnected,
			want:           "sha256:old",
		},
		{
			name:           "started VM runs its recorded image",
			plannedDigest:  "sha256:new",
			recordedDigest: "sha256:old",
			liveImageRef:   "proj:opencode.old",
			boot:           vm.VMBootStarted,
			want:           "sha256:old",
		},
		{
			name:           "connected VM already runs the planned image",
			plannedDigest:  "sha256:new",
			recordedDigest: "sha256:old",
			liveImageRef:   "proj:opencode.new",
			boot:           vm.VMBootConnected,
			want:           "sha256:new",
		},
		{
			name:           "unrecorded kept VM leaves the digest unknown",
			plannedDigest:  "sha256:new",
			recordedDigest: "",
			liveImageRef:   "",
			boot:           vm.VMBootConnected,
			want:           "",
		},
		{
			name:           "stale record leaves the digest unknown",
			plannedDigest:  "sha256:new",
			recordedDigest: "sha256:new",
			liveImageRef:   "proj:opencode.old",
			boot:           vm.VMBootConnected,
			want:           "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := connectedImageDigest(tc.plannedDigest, tc.recordedDigest, tc.liveImageRef, tc.boot)
			if got != tc.want {
				t.Errorf("connectedImageDigest(%q, %q, %q, %v) = %q, want %q",
					tc.plannedDigest, tc.recordedDigest, tc.liveImageRef, tc.boot, got, tc.want)
			}
		})
	}
}

func symlinkedDir(t *testing.T) (realDir, linkDir string) {
	t.Helper()
	realDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	linkDir = filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Skipf("symlinks not supported: %v", err)
	}
	return realDir, linkDir
}

// TestPlanReconfigStageAppliesAnAcceptedRaiseToThisRun pins that a raise
// accepted at launch applies to the VM this run creates or reconciles, not only
// to the next run: the launch right after an OOM kill would otherwise boot at the
// limit that was just hit, and a recorded disk hit accepted at launch likewise.
// A declined offer keeps the configured limits.
func TestPlanReconfigStageAppliesAnAcceptedRaiseToThisRun(t *testing.T) {
	tests := []struct {
		answer     string
		wantMemory string
		wantTmp    string
	}{
		{answer: "raise", wantMemory: "8192M", wantTmp: "6144M"},
		{answer: "keep", wantMemory: "4G", wantTmp: "2G"},
	}
	for _, tc := range tests {
		t.Run(tc.answer, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			withoutMemoryEnv(t)
			t.Setenv("AGENTS_SANDBOX_TMP_SIZE", "")
			handle := &msbtest.MockSandboxHandle{
				Name_:      "vm",
				Status_:    msb.SandboxStatusRunning,
				ConnectSb:  &msbtest.MockSandbox{},
				Cfg:        &msb.SandboxConfig{MemoryMiB: 4096, MaxMemoryMiB: 16384},
				LogsResult: []msb.LogEntry{memoryRaiseLogEntry(time.Now().Add(-time.Hour))},
			}
			client := &msbtest.MockMsbClient{GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
				return handle, nil
			}}
			msbtest.WithMsbMock(t, client)
			provisionHostConfig := false
			opts := options.RunOptions{
				Agent: "opencode2", Memory: "4G", TmpSize: "2G", ProvisionHostConfig: &provisionHostConfig,
			}
			session := sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)}
			ui := &termiotest.Mock{
				IsInteractiveResult: true,
				SelectFn:            func(string, []termio.Choice, string) (string, error) { return tc.answer, nil },
				InputFn: func(prompt, _ string) (string, error) {
					// A /tmp raise must stay below the memory limit, so it takes
					// a value below the boot maximum; the memory raise is free.
					if strings.Contains(prompt, "/tmp") {
						return "6G", nil
					}
					return "8G", nil
				},
			}
			home := preparedHome{
				client:     client,
				volumes:    volume.NewManager(docker.Get()),
				homeVolume: "vol",
				homeState: state.HomeState{HomeVolume: "vol", DiskPressure: map[string]state.DiskPressureState{
					"tmp": {SeenAt: time.Now().Add(-time.Hour), SizeKiB: 2 << 20, AvailKiB: 100 << 10},
				}},
			}

			plan, err := planReconfigForTest(t,
				context.Background(), configpaths.Get(), session, image.ImageInfo{}, home, false, opts, ui,
			)
			if err != nil {
				t.Fatalf("planReconfigForTest: %v", err)
			}
			if plan.limits.memory != tc.wantMemory || plan.limits.tmpSize != tc.wantTmp {
				t.Errorf("plan memory %q tmp %q, want %q and %q for this run",
					plan.limits.memory, plan.limits.tmpSize, tc.wantMemory, tc.wantTmp)
			}
		})
	}
}

// TestPlanReconfigStageAppliesAnAcceptedCeilingRaiseToThisRun pins that a
// memory-autogrow.max raise accepted at launch reaches the run's supervisor: the
// plan carries the persisted ceiling, not the CLI-resolved one it superseded.
func TestPlanReconfigStageAppliesAnAcceptedCeilingRaiseToThisRun(t *testing.T) {
	// Pin the host RAM the ceiling and boot-maximum offer derive from.
	t.Cleanup(hostfigures.OverrideTotalMemoryGiBForTest(func() int { return 16 }))
	configpathstest.WithMockConfigPaths(t)
	withoutMemoryEnv(t)
	t.Setenv("AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX", "")
	t.Setenv("AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED", "")
	handle := &msbtest.MockSandboxHandle{
		Name_:      "vm",
		Status_:    msb.SandboxStatusRunning,
		ConnectSb:  &msbtest.MockSandbox{},
		Cfg:        &msb.SandboxConfig{MemoryMiB: 6144, MaxMemoryMiB: 16384},
		LogsResult: []msb.LogEntry{memoryRaiseLogEntry(time.Now().Add(-time.Hour))},
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
		return handle, nil
	}}
	msbtest.WithMsbMock(t, client)
	provisionHostConfig := false
	opts := options.RunOptions{
		Agent:                 "opencode2",
		Memory:                "4G",
		MemoryAutogrowEnabled: true,
		MemoryAutogrowMax:     "6G",
		ProvisionHostConfig:   &provisionHostConfig,
	}
	session := sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)}
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn:             func(_, defaultValue string) (string, error) { return defaultValue, nil },
	}
	home := preparedHome{
		client:     client,
		volumes:    volume.NewManager(docker.Get()),
		homeVolume: "vol",
		homeState:  state.HomeState{HomeVolume: "vol"},
	}

	plan, err := planReconfigForTest(t,
		context.Background(), configpaths.Get(), session, image.ImageInfo{}, home, false, opts, ui,
	)
	if err != nil {
		t.Fatalf("planReconfigForTest: %v", err)
	}
	if plan.limits.autogrowMax != "8192M" {
		t.Errorf("plan auto-grow max = %q, want the accepted 8192M ceiling", plan.limits.autogrowMax)
	}
	if plan.limits.memory != "4G" {
		t.Errorf("plan memory = %q, want the unchanged 4G (a ceiling raise does not raise memory)", plan.limits.memory)
	}
	if !plan.limits.autogrowEnabled {
		t.Error("plan auto-grow enabled = false, want the already-enabled switch preserved")
	}
}

// TestPlanReconfigStageAppliesAnAcceptedAutogrowEnableToThisRun pins that
// enabling auto-grow at launch reaches the run's supervisor: the plan carries the
// switch for the session that accepted it, without waiting for the next launch.
func TestPlanReconfigStageAppliesAnAcceptedAutogrowEnableToThisRun(t *testing.T) {
	// Pin the host RAM the enable offer derives the ceiling from.
	t.Cleanup(hostfigures.OverrideTotalMemoryGiBForTest(func() int { return 16 }))
	configpathstest.WithMockConfigPaths(t)
	withoutMemoryEnv(t)
	t.Setenv("AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX", "")
	t.Setenv("AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED", "")
	handle := &msbtest.MockSandboxHandle{
		Name_:      "vm",
		Status_:    msb.SandboxStatusRunning,
		ConnectSb:  &msbtest.MockSandbox{},
		Cfg:        &msb.SandboxConfig{MemoryMiB: 4096, MaxMemoryMiB: 16384},
		LogsResult: []msb.LogEntry{memoryRaiseLogEntry(time.Now().Add(-time.Hour))},
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
		return handle, nil
	}}
	msbtest.WithMsbMock(t, client)
	provisionHostConfig := false
	opts := options.RunOptions{
		Agent: "opencode2", Memory: "4G", ProvisionHostConfig: &provisionHostConfig,
	}
	session := sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)}
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		// Decline the memory raise so the enable offer is the one answered.
		SelectFn:      func(string, []termio.Choice, string) (string, error) { return "keep", nil },
		ConfirmResult: true,
	}
	home := preparedHome{
		client:     client,
		volumes:    volume.NewManager(docker.Get()),
		homeVolume: "vol",
		homeState:  state.HomeState{HomeVolume: "vol"},
	}

	plan, err := planReconfigForTest(t,
		context.Background(), configpaths.Get(), session, image.ImageInfo{}, home, false, opts, ui,
	)
	if err != nil {
		t.Fatalf("planReconfigForTest: %v", err)
	}
	if !plan.limits.autogrowEnabled {
		t.Error("plan auto-grow enabled = false, want the accepted enable offer applied to this run")
	}
	if value, ok := viperconfig.SettingValue(
		configpaths.Get(), session.key.Slug, "memory-autogrow.enabled",
	); !ok || value != true {
		t.Errorf("memory-autogrow.enabled = %v (found %v), want true", value, ok)
	}
}

// TestPlanReconfigStageSkipVMSuppressesMemoryRaise pins the --dry-run-vm guard:
// a skipVM prepare must not prompt or persist a memory or disk raise, matching the
// deferred home action (specs/resources/resource-limit-proposal.md §1, §8).
func TestPlanReconfigStageSkipVMSuppressesMemoryRaise(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withoutMemoryEnv(t)
	kill := time.Now().Add(-time.Hour)
	handle := &msbtest.MockSandboxHandle{
		Name_:      "vm",
		Status_:    msb.SandboxStatusRunning,
		ConnectSb:  &msbtest.MockSandbox{},
		Cfg:        &msb.SandboxConfig{MemoryMiB: 4096, MaxMemoryMiB: 8192},
		LogsResult: []msb.LogEntry{memoryRaiseLogEntry(kill)},
	}
	client := &msbtest.MockMsbClient{GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
		return handle, nil
	}}
	msbtest.WithMsbMock(t, client)
	provisionHostConfig := false
	opts := options.RunOptions{Agent: "opencode2", ProvisionHostConfig: &provisionHostConfig}
	session := sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)}
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			selects++
			return "keep", nil
		},
		InputFn: func(_, defaultValue string) (string, error) { return defaultValue, nil },
	}
	home := preparedHome{
		client:     client,
		volumes:    volume.NewManager(docker.Get()),
		homeVolume: "vol",
		homeState: state.HomeState{HomeVolume: "vol", DiskPressure: map[string]state.DiskPressureState{
			"tmp": {SeenAt: kill, SizeKiB: 2 << 20, AvailKiB: 100 << 10},
		}},
	}

	if _, err := planReconfigForTest(t,
		context.Background(),
		configpaths.Get(),
		session,
		image.ImageInfo{},
		home,
		true,
		opts,
		ui,
	); err != nil {
		t.Fatalf("skipVM planReconfigForTest: %v", err)
	}
	if selects != 0 {
		t.Fatalf("selects=%d on a skipVM prepare, want 0 (a dry run must not prompt)", selects)
	}

	// The same prepare without skipVM offers the recorded hit.
	if _, err := planReconfigForTest(t,
		context.Background(),
		configpaths.Get(),
		session,
		image.ImageInfo{},
		home,
		false,
		opts,
		ui,
	); err != nil {
		t.Fatalf("planReconfigForTest: %v", err)
	}
	if selects != 2 {
		t.Fatalf("selects=%d on a real prepare, want 2 (the memory and the /tmp hit)", selects)
	}
}

func TestSetupSandboxStageSkipVMReturnsZeroProvisionOutcome(t *testing.T) {
	ui := termiotest.NewTestMock(t)

	target, generation, outcome, err := setupSandboxStage(
		context.Background(),
		sessionIdentity{guestCWD: "/workspace"},
		nil,
		vm.VMBootConnected,
		reconfigPlan{},
		image.ImageInfo{},
		options.RunOptions{},
		&ui,
	)
	if err != nil {
		t.Fatalf("setupSandboxStage: %v", err)
	}
	if target != "/workspace" || generation != 0 {
		t.Errorf("target, generation = %q, %d; want %q, 0", target, generation, "/workspace")
	}
	if outcome.HomeProvisioned || outcome.LauncherHomeFiles != nil || outcome.UnappliedHomeFiles != nil {
		t.Errorf("outcome = %+v, want the zero outcome", outcome)
	}
}

func TestSetupSandboxStageReturnsZeroResultsOnSetupError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	lockErr := errors.New("lock held elsewhere")
	opts := options.RunOptions{
		Seams: options.Seams{
			ProjectVMLock: func(options.ProjectVMKey) (func(), error) { return nil, lockErr },
		},
	}
	sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: newPrepareTestFS(nil)}
	session := sessionIdentity{key: state.Key{Slug: "proj", Agent: "opencode"}, agent: opencodeResolved(t)}

	target, generation, outcome, err := setupSandboxStage(
		context.Background(),
		session,
		sb,
		vm.VMBootConnected,
		reconfigPlan{configFiles: &reprovision.ConfigFiles{}},
		image.ImageInfo{},
		opts,
		&ui,
	)

	if !errors.Is(err, lockErr) {
		t.Fatalf("setupSandboxStage error = %v, want the lock failure", err)
	}
	if target != "" || generation != 0 {
		t.Errorf("target, generation = %q, %d; want empty and 0", target, generation)
	}
	if outcome.HomeProvisioned || outcome.LauncherHomeFiles != nil || outcome.UnappliedHomeFiles != nil {
		t.Errorf("outcome = %+v, want the zero outcome", outcome)
	}
}

func TestGuardWriteBackBaselineReportsACheckItCannotMake(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	lockPath := filepath.Join(state.ProjectVMLockDir(k), "managed-baseline.lock", "blocked")
	if err := os.MkdirAll(lockPath, 0o700); err != nil {
		t.Fatal(err)
	}
	ui := termiotest.NewTestMock(t)

	provisioned := false

	guardWriteBackBaseline(k, func() reprovision.ProvisionOutcome {
		provisioned = true
		return reprovision.ProvisionOutcome{}
	}, &ui)

	if !provisioned {
		t.Error("the home was not provisioned without the baseline lock")
	}

	if len(ui.WarnCalls) != 1 || !strings.Contains(ui.WarnCalls[0], "checking the managed config baseline failed") {
		t.Errorf("warnings = %v, want the failed check reported", ui.WarnCalls)
	}
}

// The baseline is judged against what this run provisioned, and only when it
// provisioned all of it.
func TestGuardWriteBackBaselineJudgesWhatTheRunProvisioned(t *testing.T) {
	const member = "/home/dev/.config/opencode/opencode.json"
	content := []byte(`{"model":"a/b"}`)
	for name, tc := range map[string]struct {
		baseline map[string][]byte
		writeErr error
		kept     bool
	}{
		"same content":        {baseline: map[string][]byte{member: content}, kept: true},
		"failed provisioning": {writeErr: errors.New("write boom")},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := state.Key{Slug: "proj", Agent: "opencode2"}
			policy, _ := transfer.WriteBackPolicyFor(k.Agent)
			generation, _ := learn.GuardProvisioning(k, policy, func() learn.ProvisionReport {
				return learn.ProvisionReport{LauncherFiles: nil, Complete: true, RefusedBeforeWrite: false}
			})
			err := (&learn.Run{}).RecordManagedBaseline(k, tc.baseline, true, generation, policy, nil)
			if err != nil {
				t.Fatalf("RecordManagedBaseline: %v", err)
			}
			configFiles := &reprovision.ConfigFiles{HomeFiles: map[string][]byte{member: content}}
			fs := msbtest.NewTestFS(map[string][]byte{guest.HelperPath: []byte("helper")})
			fs.WriteErr = tc.writeErr
			ui := termiotest.NewTestMock(t)

			guardWriteBackBaseline(k, func() reprovision.ProvisionOutcome {
				sb := &msbtest.MockSandbox{FSValue_: fs}
				outcome, err := reprovision.Provision(
					context.Background(),
					sb,
					configFiles,
					&ui,
				)
				if !errors.Is(err, tc.writeErr) {
					t.Fatalf("Provision error = %v, want %v", err, tc.writeErr)
				}
				return outcome
			}, &ui)

			if _, err := learn.ReadManagedBaseline(k); (err == nil) != tc.kept {
				t.Errorf("ReadManagedBaseline error = %v, want the baseline kept = %v", err, tc.kept)
			}
		})
	}
}

// A unit file added on the host leaves the provisioned effect as it was, but the
// running VM does not hold it, so a continued session's baseline is dropped.
func TestGuardWriteBackBaselineDropsTheBaselineOverAnUnappliedUnitFile(t *testing.T) {
	for target, kept := range map[string]bool{
		"/home/dev/.config/opencode/opencode.json": false,
		"/home/dev/.gitconfig":                     true,
	} {
		t.Run(target, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := state.Key{Slug: "proj", Agent: "opencode2"}
			policy, _ := transfer.WriteBackPolicyFor(k.Agent)
			generation, _ := learn.GuardProvisioning(k, policy, func() learn.ProvisionReport {
				return learn.ProvisionReport{LauncherFiles: nil, Complete: true, RefusedBeforeWrite: false}
			})
			if err := (&learn.Run{}).RecordManagedBaseline(k, nil, true, generation, policy, nil); err != nil {
				t.Fatalf("RecordManagedBaseline: %v", err)
			}
			configFiles := &reprovision.ConfigFiles{HomeFiles: map[string][]byte{target: []byte("{}")}}
			sb := &msbtest.MockSandbox{FSValue_: msbtest.NewTestFS(map[string][]byte{
				guest.HelperPath:                      []byte("helper"),
				"/tmp/agents-sandbox-home-files.json": []byte("{}"),
			})}
			ui := termiotest.NewTestMock(t)

			guardWriteBackBaseline(k, func() reprovision.ProvisionOutcome {
				outcome, err := reprovision.Provision(context.Background(), sb, configFiles, &ui)
				if err != nil {
					t.Fatalf("Provision: %v", err)
				}
				return outcome
			}, &ui)

			if _, err := learn.ReadManagedBaseline(k); (err == nil) != kept {
				t.Errorf("ReadManagedBaseline error = %v, want the baseline kept = %v", err, kept)
			}
		})
	}
}

// A unit file removed on the host leaves the VM holding its old content, which
// a baseline without the file would report as the session's change, so the
// baseline is dropped like a changed unit file's.
func TestGuardWriteBackBaselineDropsTheBaselineOverARemovedUnitFile(t *testing.T) {
	const member = "/home/dev/.config/opencode/opencode.json"
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	policy, _ := transfer.WriteBackPolicyFor(k.Agent)
	generation, _ := learn.GuardProvisioning(k, policy, func() learn.ProvisionReport {
		return learn.ProvisionReport{LauncherFiles: nil, Complete: true, RefusedBeforeWrite: false}
	})
	if err := (&learn.Run{}).RecordManagedBaseline(k, nil, true, generation, policy, nil); err != nil {
		t.Fatalf("RecordManagedBaseline: %v", err)
	}
	// The VM started holding the unit file; the host removed its home: entry.
	configFiles := &reprovision.ConfigFiles{}
	sb := &msbtest.MockSandbox{FSValue_: msbtest.NewTestFS(map[string][]byte{
		guest.HelperPath:                      []byte("helper"),
		"/tmp/agents-sandbox-home-files.json": []byte(`{"` + member + `":"written"}`),
	})}
	ui := termiotest.NewTestMock(t)

	guardWriteBackBaseline(k, func() reprovision.ProvisionOutcome {
		outcome, err := reprovision.Provision(context.Background(), sb, configFiles, &ui)
		if err != nil {
			t.Fatalf("Provision: %v", err)
		}
		return outcome
	}, &ui)

	if _, err := learn.ReadManagedBaseline(k); err == nil {
		t.Error("ReadManagedBaseline = nil, want the baseline dropped over a removed unit file")
	}
}

// The write-back baseline survives a provisioning the guest path resolution
// refused before its first write, like a mount conflict (#1572): nothing was
// written, so the home still holds what the baseline describes.
func TestGuardWriteBackBaselineKeepsTheBaselineOverARefusalBeforeAnyWrite(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	policy, _ := transfer.WriteBackPolicyFor(k.Agent)
	generation, _ := learn.GuardProvisioning(k, policy, func() learn.ProvisionReport {
		return learn.ProvisionReport{LauncherFiles: nil, Complete: true, RefusedBeforeWrite: false}
	})
	if err := (&learn.Run{}).RecordManagedBaseline(k, nil, true, generation, policy, nil); err != nil {
		t.Fatalf("RecordManagedBaseline: %v", err)
	}
	const member = "/home/dev/.config/opencode/opencode.json"
	configFiles := &reprovision.ConfigFiles{HomeFiles: map[string][]byte{member: []byte("{}")}}
	sb := &resolutionConflictSandbox{
		MockSandbox: &msbtest.MockSandbox{
			FSValue_: msbtest.NewTestFS(map[string][]byte{guest.HelperPath: []byte("helper")}),
		},
		resolutions: map[string]string{
			"/workspace":                          "/workspace\x00",
			member:                                "/workspace/host/cfg.json\x00/home/dev/.config/opencode",
			filepath.Dir(member):                  filepath.Dir(member) + "\x00",
			"/tmp/agents-sandbox-home-files.json": "/tmp/agents-sandbox-home-files.json\x00",
			"/tmp":                                "/tmp\x00",
		},
	}
	ui := termiotest.NewTestMock(t)

	guardWriteBackBaseline(k, func() reprovision.ProvisionOutcome {
		outcome, provisionErr := reprovision.Provision(context.Background(), sb, configFiles, &ui)
		if !errors.Is(provisionErr, reprovision.ErrMountConflict) {
			t.Fatalf("Provision error = %v, want the mount conflict refusal", provisionErr)
		}
		return outcome
	}, &ui)

	if len(ui.WarnCalls) != 0 {
		t.Errorf("warnings = %v, want none: a refusal before the first write keeps the baseline", ui.WarnCalls)
	}
	if _, err := learn.ReadManagedBaseline(k); err != nil {
		t.Errorf("ReadManagedBaseline error = %v, want the baseline kept", err)
	}
}

// resolutionConflictSandbox answers the provisioning path-resolution exec from
// resolutions, one "<resolved>\x00<symlink>" pair plus its terminator per
// requested path, NUL-delimited like the guest helper's answer, and delegates
// every other exec to the underlying mock.
type resolutionConflictSandbox struct {
	*msbtest.MockSandbox

	resolutions map[string]string
}

func (s *resolutionConflictSandbox) Exec(
	ctx context.Context, command string, args []string, req msb.ExecRequest,
) (msb.ShellResult, error) {
	if command == guest.HelperPath && len(args) == 1 && args[0] == msbtest.PathResolutionVerb {
		var reply bytes.Buffer
		for _, path := range msbtest.PathResolutionPaths(req.StdinBytes) {
			protocol, ok := s.resolutions[path]
			if !ok {
				return nil, fmt.Errorf("the resolution exec requested unmocked path %q", path)
			}
			reply.WriteString(protocol + "\x00")
		}
		return msbtest.NewTestResult(true, guest.ExitOK, reply.String(), "", nil), nil
	}
	return s.MockSandbox.Exec(ctx, command, args, req)
}

func TestGuardWriteBackBaselineOnlyProvisionsForAnAgentWithoutAPolicy(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	provisioned := false

	generation := guardWriteBackBaseline(state.Key{Slug: "proj", Agent: "opencode"},
		func() reprovision.ProvisionOutcome {
			provisioned = true
			return reprovision.ProvisionOutcome{}
		}, &ui)

	if !provisioned || generation != 0 {
		t.Errorf("provisioned = %v, generation = %d; want provisioned at generation 0", provisioned, generation)
	}
}

func TestAlignFreshHomeImageSkipsSameDigestAndMissingState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "freshproj", Agent: "opencode2"}
	ui := termiotest.NewTestMock(t)

	same := preparedHome{homeState: state.HomeState{ImageDigest: "sha256:same"}, freshState: true}
	alignFreshHomeImage(k, "sha256:same", &same, &ui)
	if len(ui.WarnCalls) != 0 {
		t.Errorf("WarnCalls = %v, want none for same digest", ui.WarnCalls)
	}
	if _, err := state.ReadState(k); !errors.Is(err, state.ErrStateNotFound) {
		t.Fatalf("ReadState error = %v, want missing state left missing", err)
	}

	missing := preparedHome{homeState: state.HomeState{ImageDigest: "sha256:old"}, freshState: true}
	alignFreshHomeImage(k, "sha256:new", &missing, &ui)
	if missing.homeState.ImageDigest != "sha256:new" {
		t.Errorf(
			"in-memory ImageDigest = %q, want updated even when persisted state is missing",
			missing.homeState.ImageDigest,
		)
	}
	if _, err := state.ReadState(k); !errors.Is(err, state.ErrStateNotFound) {
		t.Fatalf("ReadState error = %v, want align not to create missing state", err)
	}
}

func TestAlignFreshHomeImageWarnsOnWriteError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "freshproj", Agent: "opencode2"}
	if err := seedHomeState(k, state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:old"}); err != nil {
		t.Fatal(err)
	}
	writeErr := errors.New("write boom")
	restore := state.OverrideStateWriteForTest(func(string, []byte) error { return writeErr })
	defer restore()
	home := preparedHome{homeState: state.HomeState{ImageDigest: "sha256:old"}, freshState: true}
	ui := termiotest.NewTestMock(t)
	alignFreshHomeImage(k, "sha256:new", &home, &ui)
	if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "could not update the home image digest") {
		t.Errorf("WarnCalls = %v, want update failure warning", ui.WarnCalls)
	}
	if home.homeState.ImageDigest != "sha256:old" {
		t.Errorf("in-memory digest changed despite write failure: %q", home.homeState.ImageDigest)
	}
}

func TestMaterializeImageDecisionEarlyReturnConditions(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	session := sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)}
	cases := []struct {
		name     string
		decision imageDecision
	}{
		{
			name: "background disposition keeps current",
			decision: imageDecision{
				Plan:        image.ImagePlan{Tag: "runner:tag", NeedsBuild: true},
				RunInfo:     image.ImageInfo{Ref: "current-ref", Digest: "sha256:current"},
				Disposition: imageDispositionBackground,
			},
		},
		{
			name: "keep disposition keeps current",
			decision: imageDecision{
				Plan:        image.ImagePlan{Tag: "runner:tag", NeedsBuild: true},
				RunInfo:     image.ImageInfo{Ref: "current-ref", Digest: "sha256:current"},
				Disposition: imageDispositionKeep,
			},
		},
		{
			name: "materialized plan-image target is not rebuilt",
			decision: imageDecision{
				Plan:         image.ImagePlan{Tag: "runner:tag", NeedsBuild: true},
				RunInfo:      image.ImageInfo{Ref: "built-ref", Digest: "sha256:built"},
				Materialized: true,
				Disposition:  imageDispositionNow,
			},
		},
		{
			name: "current plan needs no build",
			decision: imageDecision{
				Plan:        image.ImagePlan{Tag: "runner:tag", NeedsBuild: false},
				RunInfo:     image.ImageInfo{Ref: "current-ref", Digest: "sha256:current"},
				Disposition: imageDispositionNow,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dockertest.WithNoopDockerMock(t)
			ui := termiotest.NewTestMock(t)
			home := preparedHome{}
			assessment := reconfigAssessment{}
			wantRunInfo := tc.decision.RunInfo
			want := "Using image '" + wantRunInfo.Ref + "' (digest=" + wantRunInfo.Digest + ")"
			err := materializeImageDecision(
				context.Background(), docker.Get(), session,
				&tc.decision, assessment, &home, false, &ui,
			)
			if err != nil {
				t.Fatalf("materializeImageDecision error = %v, want early no-build return", err)
			}
			if diff := cmp.Diff(wantRunInfo, tc.decision.RunInfo); diff != "" {
				t.Errorf(
					"RunInfo = %+v, want unchanged %+v on the early-return branch (-want +got):\n%s",
					tc.decision.RunInfo,
					wantRunInfo,
					diff,
				)
			}
			if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), want) {
				t.Errorf("VerboseCalls = %v, want %q", ui.VerboseCalls, want)
			}
		})
	}
}

func TestMaterializeImageDecisionSkipsFreshHomeWritesWhilePendingCreate(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	statePath := filepath.Join(state.KeyDir(k), "state.yaml")
	if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, []byte("schema: 1\n{ corrupted: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	decision := imageDecision{
		Plan:           image.ImagePlan{Tag: "runner:tag", NeedsBuild: false},
		RunInfo:        image.ImageInfo{Digest: "sha256:new", Ref: "new-ref", AgentVersion: "2.0.0"},
		Materialized:   false,
		Disposition:    imageDispositionNow,
		OfferedVersion: "",
	}
	home := preparedHome{freshState: true, pendingHomeCreate: true}
	ui := termiotest.NewTestMock(t)
	err := materializeImageDecision(
		context.Background(), docker.Get(), sessionIdentity{key: k, agent: opencodeResolved(t)},
		&decision, reconfigAssessment{}, &home, false, &ui,
	)
	if err != nil {
		t.Fatalf("materializeImageDecision: %v", err)
	}
	warns := strings.Join(ui.WarnCalls, "\n")
	for _, unexpected := range []string{
		"could not update the home image digest",
		"could not persist the agent version",
	} {
		if strings.Contains(warns, unexpected) {
			t.Errorf("WarnCalls = %v, want no pre-commit warning %q", ui.WarnCalls, unexpected)
		}
	}
}

func TestMaterializeImageDecisionPersistsReusedRunInfoAgentVersion(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
	if err := seedHomeState(k, state.HomeState{
		HomeVolume: "home-vol", ImageDigest: "sha256:old", AgentVersion: "1.0.0",
		AgentSource: state.AgentSourceTool,
	}); err != nil {
		t.Fatal(err)
	}
	decision := imageDecision{
		Plan: image.ImagePlan{
			Tag: "runner:tag", NeedsBuild: false, HasCurrent: true,
			Current: image.ImageInfo{Digest: "sha256:new", Ref: "new-ref", AgentVersion: "2.0.0"},
		},
		RunInfo:        image.ImageInfo{Digest: "sha256:new", Ref: "new-ref", AgentVersion: "2.0.0"},
		Materialized:   false,
		Disposition:    imageDispositionNow,
		OfferedVersion: "",
	}
	home := preparedHome{
		homeState:  state.HomeState{HomeVolume: "home-vol", ImageDigest: "sha256:old", AgentVersion: "1.0.0"},
		freshState: true,
	}
	assessment := reconfigAssessment{}
	ui := termiotest.NewTestMock(t)
	err := materializeImageDecision(
		context.Background(), docker.Get(), sessionIdentity{key: k, agent: opencodeResolved(t)},
		&decision, assessment, &home, false, &ui,
	)
	if err != nil {
		t.Fatalf("materializeImageDecision: %v", err)
	}
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.AgentVersion != "2.0.0" {
		t.Errorf("AgentVersion = %q, want persisted 2.0.0", hs.AgentVersion)
	}
	if hs.ImageDigest != "sha256:new" {
		t.Errorf("ImageDigest = %q, want fresh home aligned to %q", hs.ImageDigest, "sha256:new")
	}
}

func TestMaterializeImageDecisionFreshHomeAlignmentConditions(t *testing.T) {
	cases := []struct {
		name      string
		skipVM    bool
		fresh     bool
		live      bool
		wantAlign bool
	}{
		{name: "fresh vmless run aligns", fresh: true, wantAlign: true},
		{name: "skipVM does not align", skipVM: true, fresh: true, wantAlign: false},
		{name: "existing state does not align", fresh: false, wantAlign: false},
		{name: "live handle does not align", fresh: true, live: true, wantAlign: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := testVMKey()
			if err := seedHomeState(k, state.HomeState{
				HomeVolume: "home-vol", ImageDigest: "sha256:old", AgentVersion: "1.0.0",
				AgentSource: state.AgentSourceTool,
			}); err != nil {
				t.Fatal(err)
			}
			decision := imageDecision{
				Plan:           image.ImagePlan{Tag: "runner:tag", NeedsBuild: false, HasCurrent: true},
				RunInfo:        image.ImageInfo{Digest: "sha256:new", Ref: "new-ref", AgentVersion: "2.0.0"},
				Materialized:   false,
				Disposition:    imageDispositionNow,
				OfferedVersion: "",
			}
			home := preparedHome{
				homeState:  state.HomeState{HomeVolume: "home-vol", ImageDigest: "sha256:old"},
				freshState: tc.fresh,
			}
			assessment := reconfigAssessment{}
			if tc.live {
				assessment.live.handle = &msbtest.MockSandboxHandle{Status_: msb.SandboxStatusRunning}
			}
			ui := termiotest.NewTestMock(t)
			err := materializeImageDecision(
				context.Background(), docker.Get(), sessionIdentity{key: k, agent: opencodeResolved(t)},
				&decision, assessment, &home, tc.skipVM, &ui,
			)
			if err != nil {
				t.Fatalf("materializeImageDecision: %v", err)
			}
			hs, err := state.ReadState(k)
			if err != nil {
				t.Fatalf("ReadState: %v", err)
			}
			if tc.wantAlign && hs.ImageDigest != "sha256:new" {
				t.Errorf("ImageDigest = %q, want aligned sha256:new", hs.ImageDigest)
			}
			if !tc.wantAlign && hs.ImageDigest != "sha256:old" {
				t.Errorf("ImageDigest = %q, want unchanged sha256:old", hs.ImageDigest)
			}
			if hs.AgentVersion != "2.0.0" {
				t.Errorf("AgentVersion = %q, want 2.0.0 persisted", hs.AgentVersion)
			}
		})
	}
}

func TestBackgroundRebuildEligibleEarlyRejections(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dockertest.WithNoopDockerMock(t)
	registrar := func(string, func(context.Context, termio.Reporter) error) {}
	currentDecision := imageDecision{
		Plan:    image.ImagePlan{HasCurrent: true},
		RunInfo: image.ImageInfo{Digest: "sha256:old"},
	}
	cases := []struct {
		name     string
		opts     options.RunOptions
		dclient  docker.Client
		home     preparedHome
		decision imageDecision
		skipVM   bool
		want     bool
	}{
		{
			name:     "eligible base case",
			opts:     options.RunOptions{RegisterMaintenance: registrar},
			dclient:  docker.Get(),
			home:     preparedHome{client: &msbtest.MockMsbClient{}},
			decision: currentDecision,
			want:     true,
		},
		{
			name:     "skipVM",
			opts:     options.RunOptions{RegisterMaintenance: registrar},
			dclient:  docker.Get(),
			home:     preparedHome{client: &msbtest.MockMsbClient{}},
			decision: currentDecision,
			skipVM:   true,
			want:     false,
		},
		{
			name:     "materialized",
			opts:     options.RunOptions{RegisterMaintenance: registrar},
			dclient:  docker.Get(),
			home:     preparedHome{client: &msbtest.MockMsbClient{}},
			decision: imageDecision{Plan: currentDecision.Plan, RunInfo: currentDecision.RunInfo, Materialized: true},
			want:     false,
		},
		{
			name:     "no current image",
			opts:     options.RunOptions{RegisterMaintenance: registrar},
			dclient:  docker.Get(),
			home:     preparedHome{client: &msbtest.MockMsbClient{}},
			decision: imageDecision{},
			want:     false,
		},
		{
			name:     "run info without plan current counts as current",
			opts:     options.RunOptions{RegisterMaintenance: registrar},
			dclient:  docker.Get(),
			home:     preparedHome{client: &msbtest.MockMsbClient{}},
			decision: imageDecision{RunInfo: image.ImageInfo{Digest: "sha256:old"}},
			want:     true,
		},
		{
			name:     "plan current without run info counts as current",
			opts:     options.RunOptions{RegisterMaintenance: registrar},
			dclient:  docker.Get(),
			home:     preparedHome{client: &msbtest.MockMsbClient{}},
			decision: imageDecision{Plan: image.ImagePlan{HasCurrent: true}},
			want:     true,
		},
		{
			name:    "pre-helper stale image",
			opts:    options.RunOptions{RegisterMaintenance: registrar},
			dclient: docker.Get(),
			home:    preparedHome{client: &msbtest.MockMsbClient{}},
			decision: imageDecision{
				Plan: image.ImagePlan{
					HasCurrent: true,
					NeedsBuild: true,
					Current:    image.ImageInfo{Digest: "sha256:old"},
				},
				RunInfo: image.ImageInfo{Digest: "sha256:old"},
			},
			want: false,
		},
		{
			name:     "no registrar",
			opts:     options.RunOptions{},
			dclient:  docker.Get(),
			home:     preparedHome{client: &msbtest.MockMsbClient{}},
			decision: currentDecision,
			want:     false,
		},
		{
			name:     "nil docker client",
			opts:     options.RunOptions{RegisterMaintenance: registrar},
			dclient:  nil,
			home:     preparedHome{client: &msbtest.MockMsbClient{}},
			decision: currentDecision,
			want:     false,
		},
		{
			name:     "no background image store",
			opts:     options.RunOptions{RegisterMaintenance: registrar},
			dclient:  docker.Get(),
			home:     preparedHome{},
			decision: currentDecision,
			want:     false,
		},
		{
			name:     "explicit rebuild",
			opts:     options.RunOptions{RegisterMaintenance: registrar, Rebuild: true},
			dclient:  docker.Get(),
			home:     preparedHome{client: &msbtest.MockMsbClient{}},
			decision: currentDecision,
			want:     false,
		},
		{
			name:    "changed explicit agent version",
			opts:    options.RunOptions{RegisterMaintenance: registrar, AgentVersion: "2.0.0"},
			dclient: docker.Get(),
			home:    preparedHome{client: &msbtest.MockMsbClient{}},
			decision: imageDecision{
				Plan:    image.ImagePlan{HasCurrent: true, Current: image.ImageInfo{AgentVersion: "1.0.0"}},
				RunInfo: image.ImageInfo{Digest: "sha256:old", AgentVersion: "1.0.0"},
			},
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := backgroundRebuildEligible(
				testVMKey(), tc.opts, tc.dclient, tc.home, tc.decision, tc.skipVM, &termiotest.Mock{},
			)
			if got != tc.want {
				t.Errorf("backgroundRebuildEligible = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestBackgroundRebuildEligibleProbesAndReleasesJobLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dockertest.WithNoopDockerMock(t)
	originalAcquire := tryAcquirePendingImageJobLock
	t.Cleanup(func() { tryAcquirePendingImageJobLock = originalAcquire })
	key := testVMKey()
	decision := imageDecision{
		Plan:    image.ImagePlan{HasCurrent: true},
		RunInfo: image.ImageInfo{Digest: "sha256:old"},
	}
	opts := options.RunOptions{RegisterMaintenance: func(string, func(context.Context, termio.Reporter) error) {}}
	home := preparedHome{client: &msbtest.MockMsbClient{}}

	t.Run("free lock is released", func(t *testing.T) {
		calls, releases := 0, 0
		tryAcquirePendingImageJobLock = func(state.Key) (func(), bool, error) {
			calls++
			return func() { releases++ }, true, nil
		}
		ui := termiotest.NewTestMock(t)
		if !backgroundRebuildEligible(key, opts, docker.Get(), home, decision, false, &ui) {
			t.Fatal("backgroundRebuildEligible = false, want true for a free job lock")
		}
		if calls != 1 || releases != 1 {
			t.Errorf("job lock acquire calls = %d, releases = %d, want 1 and 1", calls, releases)
		}
		if len(ui.WarnCalls) != 0 {
			t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
		}
	})

	t.Run("contended lock is ineligible", func(t *testing.T) {
		tryAcquirePendingImageJobLock = func(state.Key) (func(), bool, error) {
			return nil, false, nil
		}
		ui := termiotest.NewTestMock(t)
		if backgroundRebuildEligible(key, opts, docker.Get(), home, decision, false, &ui) {
			t.Error("backgroundRebuildEligible = true, want false for a held job lock")
		}
		if len(ui.WarnCalls) != 0 {
			t.Errorf("WarnCalls = %v, want no warning on plain contention", ui.WarnCalls)
		}
	})

	t.Run("lock error warns and is ineligible", func(t *testing.T) {
		tryAcquirePendingImageJobLock = func(state.Key) (func(), bool, error) {
			return nil, false, errors.New("lock boom")
		}
		ui := termiotest.NewTestMock(t)
		if backgroundRebuildEligible(key, opts, docker.Get(), home, decision, false, &ui) {
			t.Error("backgroundRebuildEligible = true, want false on a job-lock error")
		}
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "could not check background image job liveness") {
			t.Errorf("WarnCalls = %v, want the job-liveness warning", ui.WarnCalls)
		}
	})
}

type ignoredWorktreeConfigPaths struct {
	configpaths.ConfigPaths

	ignoredDir string
}

func (p ignoredWorktreeConfigPaths) IgnoredWorktreeConfigDir() string { return p.ignoredDir }

func TestPlanImageStageWarnsOnIgnoredProjectConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := ignoredWorktreeConfigPaths{
		ConfigPaths: configpaths.Get(),
		ignoredDir:  "/repo/worktree/.agents-sandbox",
	}
	desiredID, err := image.RunnerDockerfileID(paths, opencodeAgent(t), "1.0.0", options.DockerSetting{})
	if err != nil {
		t.Fatal(err)
	}
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(ctx context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			if ref == "docker.io/library/debian:trixie-slim" {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			return client.ImageInspectResult{
				ID: "sha256:current",
				Config: &dockerspec.DockerOCIImageConfig{
					Env: []string{"PATH=/usr/bin"},
					Labels: map[string]string{
						"org.agents-sandbox.dockerfile-id":          desiredID,
						"org.agents-sandbox.identity.agent-version": "1.0.0",
					},
				},
			}, nil
		},
	})
	session := sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)}
	ui := termiotest.NewTestMock(t)
	if _, err := planImageStage(
		context.Background(), docker.Get(), paths, session,
		versionDecision{buildVersion: "1.0.0"}, false, options.RunOptions{Agent: "opencode2"}, &ui,
	); err != nil {
		t.Fatalf("planImageStage: %v", err)
	}
	if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), paths.ignoredDir) {
		t.Errorf("WarnCalls = %v, want ignored project config warning naming %s", ui.WarnCalls, paths.ignoredDir)
	}
}

func assertMaterializedImagePlan(t *testing.T, decision imageDecision, digest string) {
	t.Helper()
	if !decision.Plan.HasCurrent || decision.Plan.NeedsBuild ||
		decision.Plan.Current.Digest != digest || len(decision.Plan.Reasons) != 0 {
		t.Errorf("decision.Plan = %+v, want current materialized target %s with no pending build",
			decision.Plan, digest)
	}
}

func TestPlanImageStageMaterializesMissingImageAndBackgroundFallback(t *testing.T) {
	t.Run("missing image materializes target", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		const newDigest = "sha256:0123456789abcdef000000000000000000000000000000000000000000000000"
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
					ID: newDigest,
					Config: &dockerspec.DockerOCIImageConfig{
						Env:    []string{"PATH=/usr/bin"},
						Labels: map[string]string{"org.agents-sandbox.identity.agent-version": "1.0.0"},
					},
				}, nil
			},
			ImageBuildFn: func(context.Context, io.Reader, client.ImageBuildOptions) (client.ImageBuildResult, error) {
				buildCalls++
				built = true
				return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
			},
		})
		session := sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)}
		ui := termiotest.NewTestMock(t)
		decision, err := planImageStage(
			context.Background(), docker.Get(), configpaths.Get(), session,
			versionDecision{buildVersion: "1.0.0"}, false, options.RunOptions{Agent: "opencode2"}, &ui,
		)
		if err != nil {
			t.Fatalf("planImageStage: %v", err)
		}
		if buildCalls != 1 || !decision.Materialized || decision.RunInfo.Digest != newDigest {
			t.Errorf("decision = %+v (builds %d), want materialized %s", decision, buildCalls, newDigest)
		}
		if decision.Disposition != imageDispositionNow {
			t.Errorf("Disposition = %v, want now", decision.Disposition)
		}
		assertMaterializedImagePlan(t, decision, newDigest)
	})

	t.Run("background upgrade with vanished current builds accepted version", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		const newDigest = "sha256:fedcba9876543210000000000000000000000000000000000000000000000000"
		built := false
		buildCalls := 0
		var builtAgentVersion string
		dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
			ImageInspectFn: func(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
				if ref == "docker.io/library/debian:trixie-slim" {
					return client.ImageInspectResult{ID: "sha256:base"}, nil
				}
				if !built {
					return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
				}
				return client.ImageInspectResult{
					ID: newDigest,
					Config: &dockerspec.DockerOCIImageConfig{
						Env:    []string{"PATH=/usr/bin"},
						Labels: map[string]string{"org.agents-sandbox.identity.agent-version": builtAgentVersion},
					},
				}, nil
			},
			ImageBuildFn: func(_ context.Context, _ io.Reader, opts client.ImageBuildOptions) (client.ImageBuildResult, error) {
				buildCalls++
				built = true
				if version := opts.BuildArgs["OPENCODE2_VERSION"]; version != nil {
					builtAgentVersion = *version
				}
				return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
			},
		})
		session := sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)}
		ui := termiotest.NewTestMock(t)
		decision, err := planImageStage(
			context.Background(), docker.Get(), configpaths.Get(), session,
			versionDecision{
				buildVersion: "1.0.0",
				upgrade:      &agentUpgrade{current: "1.0.0", target: "2.0.0"},
			}, false,
			options.RunOptions{Agent: "opencode2"}, &ui,
		)
		if err != nil {
			t.Fatalf("planImageStage: %v", err)
		}
		if buildCalls != 1 || !decision.Materialized {
			t.Errorf("decision = %+v (builds %d), want 1 materialized build", decision, buildCalls)
		}
		if decision.Plan.AgentVersion != "1.0.0" || decision.RunInfo.AgentVersion != "1.0.0" {
			t.Errorf("plan/run agent version = (%q, %q), want current 1.0.0 built non-interactively",
				decision.Plan.AgentVersion, decision.RunInfo.AgentVersion)
		}
		if decision.OfferedVersion != "" {
			t.Errorf("OfferedVersion = %q, want no mark from a non-interactive build", decision.OfferedVersion)
		}
		if !strings.Contains(strings.Join(ui.InfoCalls, "\n"), "opencode2 2.0.0 available (image has 1.0.0)") {
			t.Errorf("InfoCalls = %v, want the upgrade availability line", ui.InfoCalls)
		}
	})

	t.Run("build failure returns ensuring image error without offered mark", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := testVMKey()
		seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
		buildErr := errors.New("build boom")
		dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
			ImageInspectFn: func(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
				if ref == "docker.io/library/debian:trixie-slim" {
					return client.ImageInspectResult{ID: "sha256:base"}, nil
				}
				return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
			},
			ImageBuildFn: func(context.Context, io.Reader, client.ImageBuildOptions) (client.ImageBuildResult, error) {
				return client.ImageBuildResult{}, buildErr
			},
		})
		session := sessionIdentity{key: k, agent: opencodeResolved(t)}
		ui := termiotest.NewTestMock(t)
		_, err := planImageStage(
			context.Background(), docker.Get(), configpaths.Get(), session,
			versionDecision{buildVersion: "2.0.0"}, false,
			options.RunOptions{Agent: "opencode2"}, &ui,
		)
		if !errors.Is(err, buildErr) || !strings.Contains(err.Error(), "ensuring image failed") {
			t.Fatalf("planImageStage error = %v, want ensuring image failure wrapping %v", err, buildErr)
		}
		hs, readErr := state.ReadState(k)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if hs.Offered("2.0.0") {
			t.Errorf("OfferedVersions = %v, want no offered mark on build failure", hs.OfferedVersions)
		}
	})
}

func TestRecordImageUsePersistsVersionAndAlignsFreshHome(t *testing.T) {
	cases := []struct {
		name              string
		skipVM            bool
		freshState        bool
		live              bool
		pendingHomeCreate bool
		wantAgentVersion  string
		wantImageDigest   string
	}{
		{
			name:       "fresh vmless run aligns",
			freshState: true, wantAgentVersion: "2.0.0", wantImageDigest: "sha256:new",
		},
		{
			name:   "skipVM persists version without aligning",
			skipVM: true, freshState: true, wantAgentVersion: "2.0.0", wantImageDigest: "sha256:old",
		},
		{
			name:       "existing state persists version without aligning",
			freshState: false, wantAgentVersion: "2.0.0", wantImageDigest: "sha256:old",
		},
		{
			name:       "live handle persists version without aligning",
			freshState: true, live: true, wantAgentVersion: "2.0.0", wantImageDigest: "sha256:old",
		},
		{
			name:       "pending fresh home skips writes",
			freshState: true, pendingHomeCreate: true,
			wantAgentVersion: "1.0.0", wantImageDigest: "sha256:old",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := testVMKey()
			if err := seedHomeState(k, state.HomeState{
				HomeVolume: "home-vol", ImageDigest: "sha256:old", AgentVersion: "1.0.0",
				AgentSource: state.AgentSourceTool,
			}); err != nil {
				t.Fatal(err)
			}
			home := preparedHome{
				homeState:         state.HomeState{HomeVolume: "home-vol", ImageDigest: "sha256:old"},
				freshState:        tc.freshState,
				pendingHomeCreate: tc.pendingHomeCreate,
			}
			assessment := reconfigAssessment{}
			if tc.live {
				assessment.live.handle = &msbtest.MockSandboxHandle{Status_: msb.SandboxStatusRunning}
			}
			ui := termiotest.NewTestMock(t)
			recordImageUse(
				k, image.ImageInfo{Digest: "sha256:new", AgentVersion: "2.0.0"},
				&home, assessment, tc.skipVM, &ui,
			)
			hs, err := state.ReadState(k)
			if err != nil {
				t.Fatal(err)
			}
			if hs.AgentVersion != tc.wantAgentVersion || hs.ImageDigest != tc.wantImageDigest {
				t.Errorf(
					"HomeState version/digest = (%q, %q), want (%q, %q)",
					hs.AgentVersion, hs.ImageDigest, tc.wantAgentVersion, tc.wantImageDigest,
				)
			}
		})
	}
}

func TestAlignFreshHomeImageSameDigestDoesNotWrite(t *testing.T) {
	t.Run("in-memory digest matches target", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := state.Key{Slug: "freshproj", Agent: "opencode2"}
		if err := seedHomeState(k, state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:same"}); err != nil {
			t.Fatal(err)
		}
		writes := 0
		restore := state.OverrideStateWriteForTest(func(path string, data []byte) error {
			writes++
			return atomicwrite.WriteFile(path, data)
		})
		defer restore()
		home := preparedHome{homeState: state.HomeState{ImageDigest: "sha256:same"}, freshState: true}
		ui := termiotest.NewTestMock(t)
		alignFreshHomeImage(k, "sha256:same", &home, &ui)
		if writes != 0 {
			t.Errorf("state writes = %d, want 0 when digest already matches", writes)
		}
	})

	t.Run("in-memory digest matches but persisted state differs stays untouched", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := state.Key{Slug: "freshproj", Agent: "opencode2"}
		if err := seedHomeState(k, state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:old"}); err != nil {
			t.Fatal(err)
		}
		writes := 0
		restore := state.OverrideStateWriteForTest(func(path string, data []byte) error {
			writes++
			return atomicwrite.WriteFile(path, data)
		})
		defer restore()
		home := preparedHome{homeState: state.HomeState{ImageDigest: "sha256:same"}, freshState: true}
		ui := termiotest.NewTestMock(t)
		alignFreshHomeImage(k, "sha256:same", &home, &ui)
		if writes != 0 {
			t.Errorf("state writes = %d, want 0 when the in-memory digest already matches", writes)
		}
		hs, err := state.ReadState(k)
		if err != nil {
			t.Fatal(err)
		}
		if hs.ImageDigest != "sha256:old" {
			t.Errorf("persisted ImageDigest = %q, want unchanged sha256:old", hs.ImageDigest)
		}
	})

	t.Run("persisted digest already matches target stays untouched", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := state.Key{Slug: "freshproj", Agent: "opencode2"}
		if err := seedHomeState(k, state.HomeState{HomeVolume: "vol", ImageDigest: "sha256:new"}); err != nil {
			t.Fatal(err)
		}
		writes := 0
		restore := state.OverrideStateWriteForTest(func(path string, data []byte) error {
			writes++
			return atomicwrite.WriteFile(path, data)
		})
		defer restore()
		home := preparedHome{homeState: state.HomeState{ImageDigest: "sha256:old"}, freshState: true}
		ui := termiotest.NewTestMock(t)
		alignFreshHomeImage(k, "sha256:new", &home, &ui)
		if writes != 0 {
			t.Errorf("state writes = %d, want 0 when persisted state already has the target digest", writes)
		}
		if home.homeState.ImageDigest != "sha256:new" {
			t.Errorf("in-memory ImageDigest = %q, want sha256:new", home.homeState.ImageDigest)
		}
	})
}

func TestMaterializeImageDecisionBuildPathAlignmentConditions(t *testing.T) {
	cases := []struct {
		name      string
		skipVM    bool
		fresh     bool
		live      bool
		wantAlign bool
	}{
		{name: "fresh vmless run aligns", fresh: true, wantAlign: true},
		{name: "skipVM does not align", skipVM: true, fresh: true, wantAlign: false},
		{name: "existing state does not align", fresh: false, wantAlign: false},
		{name: "live handle does not align", fresh: true, live: true, wantAlign: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := testVMKey()
			oldDigest := "sha256:old"
			if err := seedHomeState(k, state.HomeState{
				HomeVolume: "home-vol", ImageDigest: oldDigest, AgentVersion: "1.0.0",
				AgentSource: state.AgentSourceTool,
			}); err != nil {
				t.Fatal(err)
			}
			const newDigest = "sha256:0123456789abcdef000000000000000000000000000000000000000000000000"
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
						ID: newDigest,
						Config: &dockerspec.DockerOCIImageConfig{
							Env:    []string{"PATH=/usr/bin"},
							Labels: map[string]string{"org.agents-sandbox.identity.agent-version": "2.0.0"},
						},
					}, nil
				},
				ImageBuildFn: func(context.Context, io.Reader, client.ImageBuildOptions) (client.ImageBuildResult, error) {
					built = true
					return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
				},
			})
			session := sessionIdentity{key: k, agent: opencodeResolved(t)}
			plan, err := image.PlanImage(
				context.Background(), docker.Get(), opencodeAgent(t), nil, k.Slug,
				image.BuildOptions{AgentVersion: "2.0.0"}, &termiotest.Mock{},
			)
			if err != nil {
				t.Fatalf("PlanImage: %v", err)
			}
			decision := imageDecision{
				Plan:        plan,
				RunInfo:     image.ImageInfo{Digest: oldDigest, Ref: "old-ref", AgentVersion: "1.0.0"},
				Disposition: imageDispositionNow,
			}
			home := preparedHome{
				homeState:  state.HomeState{HomeVolume: "home-vol", ImageDigest: oldDigest},
				freshState: tc.fresh,
			}
			assessment := reconfigAssessment{}
			if tc.live {
				assessment.live.handle = &msbtest.MockSandboxHandle{Status_: msb.SandboxStatusRunning}
			}
			ui := termiotest.NewTestMock(t)
			err = materializeImageDecision(
				context.Background(), docker.Get(), session,
				&decision, assessment, &home, tc.skipVM, &ui,
			)
			if err != nil {
				t.Fatalf("materializeImageDecision: %v", err)
			}
			if decision.RunInfo.Digest != newDigest {
				t.Errorf("decision.RunInfo.Digest = %q, want built %q", decision.RunInfo.Digest, newDigest)
			}
			wantUse := "Using image '" + decision.RunInfo.Ref + "' (digest=" + newDigest + ")"
			if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), wantUse) {
				t.Errorf("VerboseCalls = %v, want %q", ui.VerboseCalls, wantUse)
			}
			hs, err := state.ReadState(k)
			if err != nil {
				t.Fatalf("ReadState: %v", err)
			}
			if hs.AgentVersion != "2.0.0" {
				t.Errorf("AgentVersion = %q, want 2.0.0 persisted after build", hs.AgentVersion)
			}
			if tc.wantAlign && hs.ImageDigest != newDigest {
				t.Errorf("ImageDigest = %q, want aligned %q", hs.ImageDigest, newDigest)
			}
			if !tc.wantAlign && hs.ImageDigest != oldDigest {
				t.Errorf("ImageDigest = %q, want unchanged %q", hs.ImageDigest, oldDigest)
			}
		})
	}
}

// TestSessionReleaseStartupKeepAlive pins the session handoff: the release
// runs the keeper stop once, reports its error, and Cleanup remains a safe
// fallback that does not call the stop a second time.
func TestSessionReleaseStartupKeepAlive(t *testing.T) {
	stops := 0
	s := &Session{StartupKeepAlive: func() error {
		stops++
		return nil
	}}
	if err := s.ReleaseStartupKeepAlive(); err != nil {
		t.Fatalf("ReleaseStartupKeepAlive() = %v, want nil", err)
	}
	if err := s.ReleaseStartupKeepAlive(); err != nil {
		t.Fatalf("second ReleaseStartupKeepAlive() = %v, want nil", err)
	}
	s.Cleanup()
	if stops != 1 {
		t.Errorf("keeper stops = %d, want once", stops)
	}

	boom := errors.New("keepalive stop failed")
	failingStops := 0
	failing := &Session{StartupKeepAlive: func() error {
		failingStops++
		return boom
	}}
	if err := failing.ReleaseStartupKeepAlive(); !errors.Is(err, boom) {
		t.Errorf("ReleaseStartupKeepAlive() = %v, want %v", err, boom)
	}
	failing.Cleanup()
	if failingStops != 1 {
		t.Errorf("failing keeper stops = %d, want once", failingStops)
	}
}

// TestEnsureHomeForRunFailurePaths pins the fresh-home blockers and
// home-resolution errors surfaced before a provisional fresh home is returned.
func TestEnsureHomeForRunFailurePaths(t *testing.T) {
	noopMigration := options.Seams{
		RuntimeHomeMigrationOffer: func(context.Context, msb.Client, options.RuntimeHomeMigrationUI) error { return nil },
	}

	t.Run("unparseable secret file fails before home resolution", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		secretFile := configpaths.ConfigScopes(configpaths.Get(), "")[0].EnvSecretYAMLFile()
		testutil.WritePath(t, secretFile, "API_KEY: [\n")
		ui := termiotest.NewTestMock(t)

		_, err := ensureHomeForRun(
			context.Background(), nil, nil,
			sessionIdentity{key: state.Key{Slug: "slug", Agent: "opencode2"}},
			&imageDecision{}, false,
			options.RunOptions{ConfigSlug: testConfigSlug, Seams: noopMigration}, &ui,
		)
		if err == nil || !strings.Contains(err.Error(), secretFile) {
			t.Fatalf("ensureHomeForRun error = %v, want one naming %s", err, secretFile)
		}
	})

	t.Run("preview lookup error wraps plan context", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "previewerr", Agent: "opencode2"}
		if err := seedHomeState(key, state.HomeState{HomeVolume: "vol-home"}); err != nil {
			t.Fatalf("seedHomeState: %v", err)
		}
		cause := errors.New("daemon unavailable")
		client := &msbtest.MockMsbClient{
			GetVolumeFn: func(context.Context, string) (msb.VolumeHandle, error) {
				return nil, cause
			},
		}
		ui := termiotest.NewTestMock(t)

		_, err := ensureHomeForRun(
			context.Background(), client, docker.Get(),
			sessionIdentity{key: key},
			&imageDecision{RunInfo: image.ImageInfo{Digest: "sha256:target"}}, false,
			options.RunOptions{ConfigSlug: testConfigSlug, Seams: noopMigration}, &ui,
		)
		if err == nil || !errors.Is(err, cause) || !strings.Contains(err.Error(), "plan home volume") {
			t.Fatalf("ensureHomeForRun error = %v, want wrapped plan home volume error %v", err, cause)
		}
	})

	t.Run("gone recorded volume plans a deferred fresh home once", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "gonevol", Agent: "opencode2"}
		if err := seedHomeState(key, state.HomeState{HomeVolume: "vol-home"}); err != nil {
			t.Fatalf("seedHomeState: %v", err)
		}
		calls := 0
		client := &msbtest.MockMsbClient{
			GetVolumeFn: func(_ context.Context, name string) (msb.VolumeHandle, error) {
				calls++
				return nil, &msbSdk.Error{Kind: msbSdk.ErrVolumeNotFound, Message: name + " not found"}
			},
			CreateVolumeFn: func(context.Context, string, msb.VolumeSpec) (msb.VolumeHandle, error) {
				t.Error("ensureHomeForRun created a fresh volume before the final image was settled")
				return nil, errors.New("unexpected volume creation")
			},
		}
		ui := termiotest.NewTestMock(t)

		home, err := ensureHomeForRun(
			context.Background(), client, docker.Get(),
			sessionIdentity{key: key},
			&imageDecision{RunInfo: image.ImageInfo{Digest: "sha256:target"}}, false,
			options.RunOptions{ConfigSlug: testConfigSlug, Seams: noopMigration}, &ui,
		)
		if err != nil {
			t.Fatalf("ensureHomeForRun: %v", err)
		}
		if calls != 1 {
			t.Errorf("GetVolume calls = %d, want 1 (one home-volume plan)", calls)
		}
		if !home.pendingHomeCreate || home.homeVolume != "" ||
			home.homeState.ImageDigest != "sha256:target" {
			t.Errorf("home = %+v, want a deferred fresh home prefilled from the target image", home)
		}
	})

	t.Run("commit error after plan wraps volume setup", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "resolveerr", Agent: "opencode2"}
		if err := seedHomeState(key, state.HomeState{RecoveredHomeVolume: "recovered-vol"}); err != nil {
			t.Fatalf("seedHomeState: %v", err)
		}
		client := &msbtest.MockMsbClient{
			GetVolumeFn: func(_ context.Context, name string) (msb.VolumeHandle, error) {
				if err := seedHomeState(key, state.HomeState{RecoveredHomeVolume: "other-vol"}); err != nil {
					t.Fatalf("seed concurrent state: %v", err)
				}
				return &msbtest.MockVolumeHandle{Name_: name}, nil
			},
		}
		ui := termiotest.NewTestMock(t)

		_, err := ensureHomeForRun(
			context.Background(), client, docker.Get(),
			sessionIdentity{key: key},
			&imageDecision{RunInfo: image.ImageInfo{Digest: "sha256:target"}}, false,
			options.RunOptions{ConfigSlug: testConfigSlug, Seams: noopMigration}, &ui,
		)
		if err == nil || !strings.Contains(err.Error(), "volume setup failed") ||
			!strings.Contains(err.Error(), "home volume changed concurrently") {
			t.Fatalf("ensureHomeForRun error = %v, want wrapped concurrent home-volume error", err)
		}
	})
}

func TestPlanImageStageMaterializesMissingImageWithoutReplan(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const newDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	resolverCalls := 0
	latest := func(context.Context, agent.Agent) (string, error) {
		resolverCalls++
		return "2.0.0", nil
	}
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
				ID: newDigest,
				Config: &dockerspec.DockerOCIImageConfig{
					Env:    []string{"PATH=/usr/bin"},
					Labels: map[string]string{"org.agents-sandbox.identity.agent-version": "2.0.0"},
				},
			}, nil
		},
		ImageBuildFn: func(context.Context, io.Reader, client.ImageBuildOptions) (client.ImageBuildResult, error) {
			buildCalls++
			built = true
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
	})
	session := sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)}
	ui := termiotest.NewTestMock(t)
	decision, err := planImageStage(
		context.Background(), docker.Get(), configpaths.Get(), session,
		versionDecision{}, false,
		options.RunOptions{
			Agent: "opencode2",
			Seams: options.Seams{AgentLatestVersion: latest},
		}, &ui,
	)
	if err != nil {
		t.Fatalf("planImageStage: %v", err)
	}
	if resolverCalls != 1 {
		t.Errorf("agent version resolver calls = %d, want 1 plan without a foreground re-plan", resolverCalls)
	}
	if buildCalls != 1 || !decision.Materialized || decision.Plan.AgentVersion != "2.0.0" {
		t.Errorf("decision = %+v (builds %d, resolver calls %d), want one materialized 2.0.0 build",
			decision, buildCalls, resolverCalls)
	}
}

func TestFinishNoBuildImageDecisionReuseAndRecord(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	session := sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)}
	seedAgentState(t, session.key, "1.0.0", state.AgentSourceTool)
	cases := []struct {
		name         string
		decision     imageDecision
		wantReuseLog bool
		wantVersion  string
	}{
		{
			name: "reused current logs reuse and records its version",
			decision: imageDecision{
				Plan:           image.ImagePlan{Tag: "runner:tag", AgentName: "opencode2", NeedsBuild: false},
				RunInfo:        image.ImageInfo{Digest: "sha256:old", Ref: "old-ref", AgentVersion: "2.0.0"},
				Materialized:   false,
				Disposition:    imageDispositionNow,
				OfferedVersion: "",
			},
			wantReuseLog: true,
			wantVersion:  "2.0.0",
		},
		{
			name: "materialized target does not log reuse but records its version",
			decision: imageDecision{
				Plan:           image.ImagePlan{Tag: "runner:tag", AgentName: "opencode2", NeedsBuild: false},
				RunInfo:        image.ImageInfo{Digest: "sha256:built", Ref: "built-ref", AgentVersion: "2.0.0"},
				Materialized:   true,
				Disposition:    imageDispositionNow,
				OfferedVersion: "",
			},
			wantReuseLog: false,
			wantVersion:  "2.0.0",
		},
		{
			name: "plan still needing build does not reuse",
			decision: imageDecision{
				Plan:           image.ImagePlan{Tag: "runner:tag", AgentName: "opencode2", NeedsBuild: true},
				RunInfo:        image.ImageInfo{Digest: "sha256:old", Ref: "old-ref", AgentVersion: "2.0.0"},
				Materialized:   false,
				Disposition:    imageDispositionNow,
				OfferedVersion: "",
			},
			wantReuseLog: false,
			wantVersion:  "1.0.0",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := seedHomeState(session.key, state.HomeState{
				HomeVolume: "vol", ImageDigest: "sha256:old", AgentVersion: "1.0.0",
				AgentSource: state.AgentSourceTool,
			}); err != nil {
				t.Fatal(err)
			}
			ui := termiotest.NewTestMock(t)
			home := preparedHome{}
			finishNoBuildImageDecision(
				session, &tc.decision, reconfigAssessment{}, &home, true, &ui,
			)
			gotReuse := strings.Contains(strings.Join(ui.VerboseCalls, "\n"), "reusing runner image")
			if gotReuse != tc.wantReuseLog {
				t.Errorf("VerboseCalls = %v, reuse logged %v, want %v", ui.VerboseCalls, gotReuse, tc.wantReuseLog)
			}
			hs, err := state.ReadState(session.key)
			if err != nil {
				t.Fatal(err)
			}
			if hs.AgentVersion != tc.wantVersion {
				t.Errorf("AgentVersion = %q, want %q", hs.AgentVersion, tc.wantVersion)
			}
		})
	}
}

func TestMaterializeImageDecisionReusedCurrentRecordsRunInfo(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	if err := seedHomeState(k, state.HomeState{
		HomeVolume: "home-vol", ImageDigest: "sha256:old", AgentVersion: "1.0.0",
		AgentSource: state.AgentSourceTool,
	}); err != nil {
		t.Fatal(err)
	}
	decision := imageDecision{
		Plan:           image.ImagePlan{Tag: "runner:tag", NeedsBuild: false, HasCurrent: true},
		RunInfo:        image.ImageInfo{Digest: "sha256:new", Ref: "new-ref", AgentVersion: "2.0.0"},
		Materialized:   false,
		Disposition:    imageDispositionNow,
		OfferedVersion: "",
	}
	home := preparedHome{
		homeState:  state.HomeState{HomeVolume: "home-vol", ImageDigest: "sha256:old"},
		freshState: true,
	}
	ui := termiotest.NewTestMock(t)
	err := materializeImageDecision(
		context.Background(), docker.Get(), sessionIdentity{key: k, agent: opencodeResolved(t)},
		&decision, reconfigAssessment{}, &home, false, &ui,
	)
	if err != nil {
		t.Fatalf("materializeImageDecision: %v", err)
	}
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatal(err)
	}
	if hs.AgentVersion != "2.0.0" || hs.ImageDigest != "sha256:new" {
		t.Errorf("HomeState version/digest = (%q, %q), want (2.0.0, sha256:new) recorded from RunInfo",
			hs.AgentVersion, hs.ImageDigest)
	}
}

func TestEnsureHomeForRunPersistsAgentVersionWithoutOfferedMark(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "existinghome", Agent: "opencode2"}
	if err := seedHomeState(key, state.HomeState{
		HomeVolume: "vol-home", AgentVersion: "1.0.0", AgentSource: state.AgentSourceTool,
	}); err != nil {
		t.Fatal(err)
	}
	client := &msbtest.MockMsbClient{
		GetVolumeFn: func(_ context.Context, name string) (msb.VolumeHandle, error) {
			return &msbtest.MockVolumeHandle{Name_: name}, nil
		},
	}
	ui := termiotest.NewTestMock(t)
	home, err := ensureHomeForRun(
		context.Background(), client, docker.Get(),
		sessionIdentity{key: key},
		&imageDecision{RunInfo: image.ImageInfo{Digest: "sha256:target", AgentVersion: "2.0.0"}},
		false,
		options.RunOptions{ConfigSlug: testConfigSlug, Seams: options.Seams{
			RuntimeHomeMigrationOffer: func(context.Context, msb.Client, options.RuntimeHomeMigrationUI) error { return nil },
		}},
		&ui,
	)
	if err != nil {
		t.Fatalf("ensureHomeForRun: %v", err)
	}
	if home.homeVolume != "vol-home" || home.pendingHomeCreate {
		t.Errorf("home volume=%q pending=%v, want resolved vol-home", home.homeVolume, home.pendingHomeCreate)
	}
	hs, err := state.ReadState(key)
	if err != nil {
		t.Fatal(err)
	}
	if hs.AgentVersion != "2.0.0" {
		t.Errorf("AgentVersion = %q, want 2.0.0 recorded", hs.AgentVersion)
	}
	if hs.Offered("2.0.0") {
		t.Errorf("OfferedVersions = %v, want no offered mark persisted by ensure-home", hs.OfferedVersions)
	}
}

func TestCommitPendingFreshHomePopulatesPreparedHome(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "freshhome", Agent: "opencode2"}
	dockertest.WithNoopDockerMock(t)
	created := &msbtest.MockSandbox{
		Name_:    "prefill",
		FSValue_: newPrepareTestFS(nil),
	}
	mock := &msbtest.MockMsbClient{
		ImageGetFn:     func(context.Context, string) error { return nil },
		CreatedSandbox: created,
		GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
			return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: "no vm"}
		},
	}
	homePlan, err := volume.PlanHomeVolume(
		context.Background(), mock, k, func() (string, error) { return "", nil },
	)
	if err != nil {
		t.Fatalf("PlanHomeVolume: %v", err)
	}
	home := preparedHome{
		client:            mock,
		dclient:           docker.Get(),
		volumes:           volume.NewManager(docker.Get()),
		fingerprints:      state.Fingerprints{},
		homeState:         state.HomeState{ImageDigest: "sha256:old"},
		freshState:        true,
		pendingHomeCreate: true,
		pendingHomePlan:   homePlan,
	}
	ui := termiotest.NewTestMock(t)
	info := image.ImageInfo{
		DockerTag: "img:tag", Ref: "img-ref", Digest: "sha256:target", AgentVersion: "2.0.0",
	}
	if err := commitPendingFreshHome(
		context.Background(), mock, k, info, &home, &ui,
	); err != nil {
		t.Fatalf("commitPendingFreshHome: %v", err)
	}
	if home.pendingHomeCreate {
		t.Error("pendingHomeCreate = true, want cleared after commit")
	}
	if home.volumes == nil {
		t.Error("home.volumes = nil, want the committed volume manager")
	}
	if home.homeVolume == "" || home.homeState.HomeVolume != home.homeVolume {
		t.Errorf("homeVolume = %q, homeState.HomeVolume = %q, want the committed volume name",
			home.homeVolume, home.homeState.HomeVolume)
	}
	if home.homeState.ImageDigest != "sha256:target" {
		t.Errorf("homeState.ImageDigest = %q, want sha256:target", home.homeState.ImageDigest)
	}
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.HomeVolume != home.homeVolume {
		t.Errorf("persisted HomeVolume = %q, want %q", hs.HomeVolume, home.homeVolume)
	}
	if hs.AgentVersion != "2.0.0" {
		t.Errorf("AgentVersion = %q, want 2.0.0", hs.AgentVersion)
	}
	if hs.Offered("2.0.0") {
		t.Errorf("OfferedVersions = %v, want no offered mark persisted by commitPendingFreshHome", hs.OfferedVersions)
	}
}

func TestLoadHomeInputsFreshStateClassification(t *testing.T) {
	t.Run("missing state is fresh", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ui := termiotest.NewTestMock(t)
		_, _, fresh, err := loadHomeInputs(
			context.Background(),
			state.Key{Slug: "missing", Agent: "opencode2"},
			options.RunOptions{ConfigSlug: testConfigSlug},
			nil,
			&ui,
		)
		if err != nil || !fresh {
			t.Errorf("loadHomeInputs(missing) = (fresh %v, err %v), want (true, nil)", fresh, err)
		}
	})
	t.Run("unparsable state is fresh", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := state.Key{Slug: "corrupt", Agent: "opencode2"}
		if err := os.MkdirAll(state.KeyDir(k), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(state.KeyDir(k), "state.yaml"),
			[]byte("schema: 1\nhome_volume: [\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		ui := termiotest.NewTestMock(t)
		_, _, fresh, err := loadHomeInputs(
			context.Background(),
			k,
			options.RunOptions{ConfigSlug: testConfigSlug},
			nil,
			&ui,
		)
		if err != nil || !fresh {
			t.Errorf("loadHomeInputs(unparsable) = (fresh %v, err %v), want (true, nil)", fresh, err)
		}
	})
	t.Run("existing state is not fresh", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := state.Key{Slug: "existing", Agent: "opencode2"}
		if err := seedHomeState(k, state.HomeState{HomeVolume: "vol"}); err != nil {
			t.Fatal(err)
		}
		ui := termiotest.NewTestMock(t)
		_, _, fresh, err := loadHomeInputs(
			context.Background(),
			k,
			options.RunOptions{ConfigSlug: testConfigSlug},
			nil,
			&ui,
		)
		if err != nil || fresh {
			t.Errorf("loadHomeInputs(existing) = (fresh %v, err %v), want (false, nil)", fresh, err)
		}
	})
	t.Run("unreadable state is not fresh", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := state.Key{Slug: "unreadable", Agent: "opencode2"}
		if err := os.MkdirAll(filepath.Join(state.KeyDir(k), "state.yaml"), 0o700); err != nil {
			t.Fatal(err)
		}
		ui := termiotest.NewTestMock(t)
		_, _, fresh, err := loadHomeInputs(
			context.Background(),
			k,
			options.RunOptions{ConfigSlug: testConfigSlug},
			nil,
			&ui,
		)
		if err != nil || fresh {
			t.Errorf("loadHomeInputs(unreadable) = (fresh %v, err %v), want (false, nil)", fresh, err)
		}
	})
	t.Run("env load error returns not fresh", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		secretFile := configpaths.ConfigScopes(configpaths.Get(), "")[0].EnvSecretYAMLFile()
		testutil.WritePath(t, secretFile, "API_KEY: [\n")
		ui := termiotest.NewTestMock(t)
		_, _, fresh, err := loadHomeInputs(
			context.Background(),
			state.Key{Slug: "envfail", Agent: "opencode2"}, options.RunOptions{ConfigSlug: testConfigSlug}, nil, &ui,
		)
		if err == nil {
			t.Fatal("loadHomeInputs error = nil, want secret load failure")
		}
		if fresh {
			t.Error("loadHomeInputs fresh = true on env error, want false")
		}
	})
}

func TestResolveImageDispositionStageSkipVMFallsBackToNow(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
	dockertest.WithNoopDockerMock(t)
	key := testVMKey()
	session := sessionIdentity{key: key, agent: opencodeResolved(t)}
	decision := imageDecision{
		Plan: image.ImagePlan{
			Tag: "runner:tag", AgentName: "opencode2", HasCurrent: true, NeedsBuild: true,
			Current: image.ImageInfo{Digest: "sha256:old", Ref: "old-ref"},
		},
		RunInfo:        image.ImageInfo{Digest: "sha256:old", Ref: "old-ref"},
		Materialized:   false,
		Disposition:    imageDispositionNow,
		OfferedVersion: "",
	}
	version := versionDecision{buildVersion: "1.0.0"}
	ui := termiotest.NewTestMock(t)
	_, release, err := resolveImageDispositionStage(
		context.Background(), configpaths.Get(), docker.Get(), session, version,
		&decision, preparedHome{client: &msbtest.MockMsbClient{}}, true,
		options.RunOptions{Agent: "opencode2"}, &ui,
	)
	if release != nil {
		defer release()
	}
	if err != nil {
		t.Fatalf("resolveImageDispositionStage: %v", err)
	}
	if decision.Disposition != imageDispositionNow {
		t.Errorf("Disposition = %v, want now", decision.Disposition)
	}
}

// TestResolveImageDispositionStageUpToDateDoesNotProbeJobLock pins that an
// up-to-date run with no upgrade cause never creates or probes the
// background-job lock (so a probe failure cannot emit a spurious warning).
func TestResolveImageDispositionStageUpToDateDoesNotProbeJobLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
	dockertest.WithNoopDockerMock(t)
	originalAcquire := tryAcquirePendingImageJobLock
	t.Cleanup(func() { tryAcquirePendingImageJobLock = originalAcquire })
	probes := 0
	tryAcquirePendingImageJobLock = func(state.Key) (func(), bool, error) {
		probes++
		return nil, false, errors.New("probe boom")
	}
	key := testVMKey()
	session := sessionIdentity{key: key, agent: opencodeResolved(t)}
	decision := imageDecision{
		Plan: image.ImagePlan{
			Tag: "runner:tag", AgentName: "opencode2", HasCurrent: true, NeedsBuild: false,
			Current: image.ImageInfo{Digest: "sha256:current", Ref: "current-ref"},
		},
		RunInfo:        image.ImageInfo{Digest: "sha256:current", Ref: "current-ref"},
		Disposition:    imageDispositionNow,
		OfferedVersion: "",
	}
	version := versionDecision{buildVersion: "1.0.0"}
	ui := termiotest.NewTestMock(t)
	opts := options.RunOptions{
		Agent:               "opencode2",
		RegisterMaintenance: func(string, func(context.Context, termio.Reporter) error) {},
	}
	_, release, err := resolveImageDispositionStage(
		context.Background(), configpaths.Get(), docker.Get(), session, version,
		&decision, preparedHome{client: &msbtest.MockMsbClient{}}, false,
		opts, &ui,
	)
	if release != nil {
		defer release()
	}
	if err != nil {
		t.Fatalf("resolveImageDispositionStage: %v", err)
	}
	if probes != 0 {
		t.Errorf("job lock probes = %d, want 0 for an up-to-date run", probes)
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
	}
	if decision.Disposition != imageDispositionNow {
		t.Errorf("Disposition = %v, want now", decision.Disposition)
	}
}

func TestRetireSupersededReviewDefersWithoutAKnownMount(t *testing.T) {
	for name, plan := range map[string]reconfigPlan{
		"no VM handle": {homeVolume: "replacement"},
		"VM to recreate": {
			homeVolume: "replacement",
			decision:   reconfigDecision{Recreate: true},
			existingVM: &msbtest.MockSandboxHandle{Mounts: map[string]msb.MountConfig{
				mounts.VMHomeDir: msb.Mount.Named("replacement", msb.MountOptions{}),
			}},
		},
		"mounts unreadable": {
			homeVolume: "replacement",
			existingVM: &msbtest.MockSandboxHandle{MountsErr: errors.New("mount lookup failed")},
		},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			key := state.Key{Slug: "recovery", Agent: "opencode2"}
			review := &state.LearnSession{HomeVolume: "review-home"}
			require.NoError(t, seedHomeState(key, state.HomeState{HomeVolume: "replacement", Learn: review}))

			retireSupersededReview(key, review, plan, vm.VMBootConnected, false, &termiotest.Mock{})

			persisted, err := state.ReadState(key)
			require.NoError(t, err)
			require.Equal(t, review, persisted.Learn)
		})
	}
}

func TestRetireSupersededReviewReportsTheOutcome(t *testing.T) {
	review := &state.LearnSession{HomeVolume: "review-home"}
	plan := reconfigPlan{homeVolume: "replacement"}

	t.Run("discarded", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "recovery", Agent: "opencode2"}
		require.NoError(t, seedHomeState(key, state.HomeState{HomeVolume: "replacement", Learn: review}))
		ui := &termiotest.Mock{}

		retireSupersededReview(key, review, plan, vm.VMBootCreated, false, ui)

		require.Len(t, ui.InfoCalls, 1)
		require.Contains(t, ui.InfoCalls[0], "discarded its record")
		require.Empty(t, ui.WarnCalls)
	})
	t.Run("state unreadable", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "recovery", Agent: "opencode2"}
		require.NoError(t, os.MkdirAll(
			filepath.Join(configpaths.Get().UserStateDir(), key.Slug, key.Agent, "state.yaml"), 0o700))
		ui := &termiotest.Mock{}

		retireSupersededReview(key, review, plan, vm.VMBootCreated, false, ui)

		require.Len(t, ui.WarnCalls, 1)
		require.Contains(t, ui.WarnCalls[0], "retiring the learning session")
		require.Empty(t, ui.InfoCalls)
	})
}

func TestRetireSupersededReviewLeavesTheReviewWhenNoVMStarted(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "recovery", Agent: "opencode2"}
	review := &state.LearnSession{HomeVolume: "review-home"}
	require.NoError(t, seedHomeState(key, state.HomeState{HomeVolume: "replacement", Learn: review}))

	retireSupersededReview(key, review, reconfigPlan{homeVolume: "replacement"}, vm.VMBootCreated, true,
		&termiotest.Mock{})

	persisted, err := state.ReadState(key)
	require.NoError(t, err)
	require.Equal(t, review, persisted.Learn)
}

func TestLiveHomeVolumeReportsWhyItIsUnknown(t *testing.T) {
	for name, testCase := range map[string]struct {
		handle *msbtest.MockSandboxHandle
		want   string
	}{
		"no home mount":     {handle: &msbtest.MockSandboxHandle{}, want: "no readable named home mount"},
		"unreadable mounts": {handle: &msbtest.MockSandboxHandle{MountsErr: errors.New("mount boom")}, want: "mount boom"},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			client := &msbtest.MockMsbClient{
				GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) { return testCase.handle, nil },
			}
			ui := &termiotest.Mock{}

			volume, err := liveHomeVolume(t.Context(), client, state.Key{Slug: "slug", Agent: "opencode2"}, ui)

			require.Empty(t, volume)
			require.ErrorContains(t, err, testCase.want)
			require.Len(t, ui.VerboseCalls, 1)
			require.Contains(t, ui.VerboseCalls[0], testCase.want)
		})
	}
}

func writeProjectDockerfileForTest(t *testing.T, content string) {
	t.Helper()
	path := configpaths.Get().ProjectDockerfile()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("MkdirAll(%s): %v", filepath.Dir(path), err)
	}
	testutil.WritePath(t, path, content)
}

func TestPlanImageStageAbsentImageUpgradePromptError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	buildCalls := 0
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			if ref == "docker.io/library/debian:trixie-slim" {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
		},
		ImageBuildFn: func(context.Context, io.Reader, client.ImageBuildOptions) (client.ImageBuildResult, error) {
			buildCalls++
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
		},
	})
	promptErr := errors.New("prompt boom")
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "", promptErr }

	_, err := planImageStage(
		context.Background(), docker.Get(), configpaths.Get(),
		sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)},
		versionDecision{
			buildVersion: "1.0.0",
			upgrade:      &agentUpgrade{current: "1.0.0", target: "2.0.0"},
		},
		false, options.RunOptions{Agent: "opencode2"}, &ui,
	)
	if !errors.Is(err, promptErr) {
		t.Fatalf("planImageStage error = %v, want prompt error %v", err, promptErr)
	}
	if buildCalls != 0 {
		t.Errorf("docker build calls = %d, want 0 after a prompt error", buildCalls)
	}
}

func TestChooseAbsentImageUpgradePlanTargetPlanError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dockertest.WithNoopDockerMock(t)
	writeProjectDockerfileForTest(t, "FROM ubuntu:24.04 AS agents-sandbox-base\n")
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "1", nil }

	_, _, err := chooseAbsentImageUpgradePlan(
		context.Background(), docker.Get(), configpaths.Get(),
		sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)},
		versionDecision{buildVersion: "1.0.0", upgrade: &agentUpgrade{current: "1.0.0", target: "2.0.0"}},
		image.ImagePlan{Reasons: []string{"runner image not present locally"}},
		false, options.RunOptions{Agent: "opencode2"}, &ui,
	)
	if err == nil || !strings.Contains(err.Error(), "ensuring image failed") ||
		!strings.Contains(err.Error(), "render Dockerfile") {
		t.Fatalf("chooseAbsentImageUpgradePlan error = %v, want wrapped render error", err)
	}
}

func TestResolveImageDispositionStageUpgradePlanError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
	dockertest.WithNoopDockerMock(t)
	writeProjectDockerfileForTest(t, "FROM ubuntu:24.04 AS agents-sandbox-base\n")
	decision := imageDecision{
		Plan: image.ImagePlan{
			Tag: "runner:tag", AgentName: "opencode2", HasCurrent: true, NeedsBuild: false,
			Current: image.ImageInfo{Digest: "sha256:current", Ref: "current-ref"},
		},
		RunInfo:     image.ImageInfo{Digest: "sha256:current", Ref: "current-ref"},
		Disposition: imageDispositionNow,
	}
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "1", nil }

	_, release, err := resolveImageDispositionStage(
		context.Background(), configpaths.Get(), docker.Get(),
		sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)},
		versionDecision{buildVersion: "1.0.0", upgrade: &agentUpgrade{current: "1.0.0", target: "2.0.0"}},
		&decision, preparedHome{client: &msbtest.MockMsbClient{}}, false,
		options.RunOptions{Agent: "opencode2"}, &ui,
	)
	if release != nil {
		defer release()
	}
	if err == nil || !strings.Contains(err.Error(), "ensuring image failed") ||
		!strings.Contains(err.Error(), "render Dockerfile") {
		t.Fatalf("resolveImageDispositionStage error = %v, want wrapped render error", err)
	}
}

func TestResolveImageDispositionStageSkipDoesNotPlanUpgradeTarget(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
	dockertest.WithNoopDockerMock(t)
	writeProjectDockerfileForTest(t, "FROM ubuntu:24.04 AS agents-sandbox-base\n")
	decision := imageDecision{
		Plan: image.ImagePlan{
			Tag: "runner:tag", AgentName: "opencode2", HasCurrent: true, NeedsBuild: false,
			Current: image.ImageInfo{Digest: "sha256:current", Ref: "current-ref"},
		},
		RunInfo:     image.ImageInfo{Digest: "sha256:current", Ref: "current-ref"},
		Disposition: imageDispositionNow,
	}
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(prompt string, choices []termio.Choice, _ string) (string, error) {
		if !strings.Contains(prompt, "agent 1.0.0 → 2.1.0") {
			t.Fatalf("unexpected prompt %q", prompt)
		}
		for _, choice := range choices {
			if strings.Contains(choice.Label, "Skip") {
				return choice.Key, nil
			}
		}
		t.Fatalf("choices = %+v, want a skip choice", choices)
		return "", nil
	}

	_, release, err := resolveImageDispositionStage(
		context.Background(), configpaths.Get(), docker.Get(),
		sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)},
		versionDecision{buildVersion: "1.0.0", upgrade: &agentUpgrade{current: "1.0.0", target: "2.1.0"}},
		&decision, preparedHome{client: &msbtest.MockMsbClient{}}, false,
		options.RunOptions{Agent: "opencode2"}, &ui,
	)
	if release != nil {
		defer release()
	}
	if err != nil {
		t.Fatalf("resolveImageDispositionStage with skip error = %v, want no target-plan error", err)
	}
	if decision.Disposition != imageDispositionKeep {
		t.Errorf("Disposition = %v, want keep", decision.Disposition)
	}
}

func TestResolveImageDispositionStageReplansUnpinnedBaselineError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
	dockertest.WithNoopDockerMock(t)
	writeProjectDockerfileForTest(t, "FROM ubuntu:24.04 AS agents-sandbox-base\nRUN true\n")
	decision := imageDecision{
		Plan: image.ImagePlan{
			Tag: "runner:tag", AgentName: "opencode2", AgentVersion: "1.0.0",
			HasCurrent: true, NeedsBuild: true,
			Current: image.ImageInfo{
				Digest: "sha256:current", Ref: "current-ref", AgentVersion: "2.0.0",
			},
		},
		RunInfo: image.ImageInfo{
			Digest: "sha256:current", Ref: "current-ref", AgentVersion: "2.0.0",
		},
		Disposition: imageDispositionNow,
	}
	ui := termiotest.NewTestMock(t)
	_, release, err := resolveImageDispositionStage(
		context.Background(), configpaths.Get(), docker.Get(),
		sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)},
		versionDecision{buildVersion: "1.0.0", upgrade: &agentUpgrade{current: "1.0.0", target: "2.0.0"}},
		&decision, preparedHome{client: &msbtest.MockMsbClient{}}, false,
		options.RunOptions{Agent: "opencode2"}, &ui,
	)
	if release != nil {
		defer release()
	}
	if err == nil || !strings.Contains(err.Error(), "ensuring image failed") ||
		!strings.Contains(err.Error(), "render Dockerfile") {
		t.Fatalf("resolveImageDispositionStage error = %v, want wrapped replan render error", err)
	}
}

func TestApplyUpgradeTargetRunInfoTable(t *testing.T) {
	targetCurrent := image.ImageInfo{Digest: "sha256:target", Ref: "target-ref"}
	for _, tc := range []struct {
		name              string
		disposition       imageDisposition
		targetNeedsBuild  bool
		wantRunInfoDigest string
	}{
		{
			name:        "now target needs build keeps current run info",
			disposition: imageDispositionNow, targetNeedsBuild: true, wantRunInfoDigest: "sha256:old",
		},
		{
			name:        "now current target runs its current image",
			disposition: imageDispositionNow, targetNeedsBuild: false, wantRunInfoDigest: "sha256:target",
		},
		{
			name:        "background target needs build keeps current run info",
			disposition: imageDispositionBackground, targetNeedsBuild: true, wantRunInfoDigest: "sha256:old",
		},
		{
			name:        "background current target keeps current run info",
			disposition: imageDispositionBackground, targetNeedsBuild: false, wantRunInfoDigest: "sha256:old",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decision := &imageDecision{
				Plan:           image.ImagePlan{Tag: "old-tag", AgentName: "opencode2", NeedsBuild: true},
				RunInfo:        image.ImageInfo{Digest: "sha256:old", Ref: "old-ref"},
				Disposition:    tc.disposition,
				OfferedVersion: "",
			}
			targetPlan := image.ImagePlan{
				Tag: "target-tag", AgentName: "opencode2", NeedsBuild: tc.targetNeedsBuild,
				Current: targetCurrent, HasCurrent: true,
			}
			got := applyUpgradeTarget(
				decision,
				imageDispositionDecision{disposition: tc.disposition, useUpgrade: true},
				&agentUpgrade{current: "1.0.0", target: "2.0.0"},
				targetPlan,
			)
			if got != tc.disposition {
				t.Errorf("disposition = %v, want %v", got, tc.disposition)
			}
			if decision.Plan.Tag != "target-tag" {
				t.Errorf("Plan.Tag = %q, want target-tag", decision.Plan.Tag)
			}
			if decision.RunInfo.Digest != tc.wantRunInfoDigest {
				t.Errorf("RunInfo.Digest = %q, want %q", decision.RunInfo.Digest, tc.wantRunInfoDigest)
			}
		})
	}
}

// assertAssignable fails to compile unless its argument's type is assignable to
// the explicitly given type parameter.
func assertAssignable[T any](_ T) {}

var (
	_ UI = struct {
		termio.Logger
		termio.Prompter
		termio.SpinnerFactory
		termio.Streams
	}{}
	_ promptUI = struct {
		termio.Logger
		termio.Prompter
	}{}
	_ opsUI = struct {
		termio.Logger
		termio.SpinnerFactory
	}{}
	_ homeUI = struct {
		termio.Logger
		termio.SpinnerFactory
		termio.Prompter
	}{}
)

func TestNarrowRoleSurfaces(t *testing.T) {
	assertAssignable[func(context.Context, options.RunOptions, bool, UI) (*Session, error)](PrepareSandbox)
	assertAssignable[func(
		context.Context, sessionIdentity, msb.Sandbox, vm.VMBoot, reconfigPlan, image.ImageInfo, options.RunOptions, vm.SetUpUI,
	) (string, uint64, reprovision.ProvisionOutcome, error)](setupSandboxStage)
	assertAssignable[func(
		context.Context, docker.Client, sessionIdentity, bool, options.RunOptions, promptUI,
	) (versionDecision, error)](resolveVersionStage)
	assertAssignable[func(
		context.Context, sessionIdentity, image.ImageInfo, preparedHome, *reconfigPlan, bool, options.RunOptions, opsUI,
	) (msb.Sandbox, vm.VMBoot, func() error, error)](ensureVMStageWithKeepAlive)
	assertAssignable[func(
		context.Context, msb.Client, docker.Client, state.Key, mounts.Mounts, image.ImageInfo, bool, options.RunOptions, homeUI,
	) (preparedHome, error)](ensureHomeStage)
	assertAssignable[func(
		context.Context, configpaths.ConfigPaths, docker.Client, sessionIdentity, versionDecision, *imageDecision, preparedHome, bool, options.RunOptions, homeUI,
	) (reconfigAssessment, func(), error)](resolveImageDispositionStage)
	assertAssignable[func(
		context.Context, sessionIdentity, image.ImageInfo, preparedHome, *reconfigPlan, bool, options.RunOptions, opsUI,
	) (msb.Sandbox, vm.VMBoot, error)](ensureVMStage)
	assertAssignable[func(
		context.Context, msb.Client, docker.Client, state.Key, image.ImageInfo, bool, state.Fingerprints, homeUI,
		func(context.Context, msb.Client, runtimemigration.UI) error,
	) (*volume.Manager, string, state.HomeState, error)](prepareHomeVolume)
	assertAssignable[func(
		context.Context, *volume.Manager, state.Key, options.RunOptions, mounts.Mounts, image.ImageInfo, string, state.HomeState,
		*reprovision.ConfigFiles, envsecret.EnvSecrets, liveProjectVM, volume.ImageChangePolicy, promptUI,
	) (reconfigDecision, error)](resolveReconfigDecision)
	assertAssignable[func(
		context.Context, liveProjectVM, state.Key, options.RunOptions, state.HomeState, configpaths.ConfigPaths, promptUI,
	) resourceproposal.MemoryRaiseOutcome](detectAndOfferMemoryRaise)
	assertAssignable[func(
		context.Context, msb.Client, *volume.Manager, state.Key, string, image.ImageInfo, bool, reconfigDecision, opsUI,
	) (string, error)](applyReconfigHomeAction)
	assertAssignable[func(
		state.Key, options.RunOptions, state.HomeState, configpaths.ConfigPaths, promptUI,
	) options.RunOptions](detectAndOfferDiskRaise)
	assertAssignable[func(
		context.Context, docker.Client, state.Key, agent.Resolved, bool, promptUI, options.RunOptions,
	) (versionDecision, error)](resolveBuildVersion)
	assertAssignable[func(options.Seams) func(context.Context, msb.Client, runtimemigration.UI) error](
		runtimeHomeMigrationOffer,
	)
	assertAssignable[func(context.Context, msb.Client, runtimemigration.UI) error](offerRuntimeHomeMigration)
}

func TestSettleBackgroundDispositionFallsBackWhenUnsupported(t *testing.T) {
	outcome := imageDispositionDecision{
		disposition: imageDispositionBackground,
		remember:    true,
		markOffered: "2.0.0",
		prompted:    true,
		useUpgrade:  true,
	}
	release := settleBackgroundDisposition(
		&outcome,
		state.Key{Slug: "widget-abc", Agent: "opencode2"},
		options.RunOptions{},
		docker.Get(),
		preparedHome{},
		imageDecision{},
		false,
		&termiotest.Mock{},
	)
	if release != nil {
		defer release()
		t.Error("settleBackgroundDisposition returned a release for an unsupported background disposition")
	}
	if outcome.disposition != imageDispositionNow {
		t.Errorf("disposition = %v, want now", outcome.disposition)
	}
	if outcome.remember {
		t.Error("remember = true, want cleared on fallback")
	}
	if outcome.markOffered != "2.0.0" || !outcome.prompted || !outcome.useUpgrade {
		t.Errorf("outcome = %+v, want unrelated fields preserved", outcome)
	}
}

func TestAcquireBackgroundRebuildJobLockWarnsOnProbeError(t *testing.T) {
	wantErr := errors.New("lock probe boom")
	originalAcquire := tryAcquirePendingImageJobLock
	tryAcquirePendingImageJobLock = func(state.Key) (func(), bool, error) {
		return nil, false, wantErr
	}
	t.Cleanup(func() { tryAcquirePendingImageJobLock = originalAcquire })
	ui := termiotest.NewTestMock(t)

	release, acquired := acquireBackgroundRebuildJobLock(
		state.Key{Slug: "widget-abc", Agent: "opencode2"}, &ui,
	)
	if release != nil || acquired {
		t.Fatalf(
			"acquireBackgroundRebuildJobLock = (release %v, acquired %v), want (nil, false)",
			release != nil,
			acquired,
		)
	}
	if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "could not acquire background image job lock") {
		t.Errorf("WarnCalls = %v, want lock acquisition warning", ui.WarnCalls)
	}
}

func TestMaterializeImageDecisionMaterializedAbsentImageRecordsRunInfo(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	if err := seedHomeState(k, state.HomeState{
		HomeVolume: "home-vol", ImageDigest: "sha256:old", AgentVersion: "1.0.0",
		AgentSource: state.AgentSourceTool,
	}); err != nil {
		t.Fatal(err)
	}
	decision := imageDecision{
		Plan: image.ImagePlan{
			Tag: "runner:tag", NeedsBuild: false, HasCurrent: true,
			Current: image.ImageInfo{Digest: "sha256:new", Ref: "new-ref", AgentVersion: "2.0.0"},
		},
		RunInfo:        image.ImageInfo{Digest: "sha256:new", Ref: "new-ref", AgentVersion: "2.0.0"},
		Materialized:   true,
		Disposition:    imageDispositionNow,
		OfferedVersion: "",
	}
	home := preparedHome{
		homeState:  state.HomeState{HomeVolume: "home-vol", ImageDigest: "sha256:old", AgentVersion: "1.0.0"},
		freshState: false,
	}
	ui := termiotest.NewTestMock(t)
	if err := materializeImageDecision(
		context.Background(), docker.Get(), sessionIdentity{key: k, agent: opencodeResolved(t)},
		&decision, reconfigAssessment{}, &home, false, &ui,
	); err != nil {
		t.Fatalf("materializeImageDecision: %v", err)
	}
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatal(err)
	}
	if hs.AgentVersion != "2.0.0" || hs.ImageDigest != "sha256:old" {
		t.Errorf(
			"HomeState version/digest = (%q, %q), want (2.0.0, sha256:old): the digest advances only with the home action",
			hs.AgentVersion,
			hs.ImageDigest,
		)
	}
	if len(ui.VerboseCalls) == 0 {
		t.Error("VerboseCalls empty, want Using image log")
	}
}

// TestLoadConfigFilesForMountCheckPropagatesAConfigLoadError pins that a
// malformed home manifest still fails through the early mount check rather than
// being swallowed.
func TestLoadConfigFilesForMountCheckPropagatesAConfigLoadError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteFile(t, configpaths.Get().ProjectConfigDir(), "config.yaml",
		"home:\n  .tool/x:\n    source: 123\n")

	_, err := loadConfigFilesForMountCheck(
		opencodeResolved(t),
		options.RunOptions{Agent: "opencode2"},
		mounts.Mounts{"/home/dev/.x": {Source: "/host/x"}},
		&termiotest.Mock{},
	)
	if err == nil || !strings.Contains(err.Error(), "source must be a string") {
		t.Fatalf("loadConfigFilesForMountCheck error = %v, want the home manifest failure", err)
	}
}

func TestLoadConfigFilesForMountCheckReturnsLoadedConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	cf, err := loadConfigFilesForMountCheck(
		opencodeResolved(t),
		options.RunOptions{Agent: "opencode2"},
		mounts.Mounts{"/home/dev/.x": {Source: "/host/x"}},
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("loadConfigFilesForMountCheck error = %v", err)
	}
	if cf == nil {
		t.Fatal("loadConfigFilesForMountCheck = nil, want the loaded config")
	}
}

type keepMergeOrderSandbox struct {
	*msbtest.MockSandbox

	oldVMStopped    func() bool
	mergeRan        bool
	stoppedAtMerge  bool
	chownAfterMerge bool
}

func (s *keepMergeOrderSandbox) Exec(
	_ context.Context,
	command string,
	args []string,
	req msb.ExecRequest,
) (msb.ShellResult, error) {
	if len(args) == 0 {
		return msbtest.NewTestResult(true, 0, "", "", nil), nil
	}
	switch args[0] {
	case "home-merge":
		s.mergeRan = true
		s.stoppedAtMerge = s.oldVMStopped()
		return msbtest.NewTestResult(true, 0, `{"conflicts":[],"kept":0}`, "", nil), nil
	case "chown":
		s.chownAfterMerge = s.mergeRan
		return msbtest.NewTestResult(true, 0, "", "", nil), nil
	default:
		return msbtest.NewTestResult(true, 0, "", "", nil), nil
	}
}

type keepMergeTestSetup struct {
	key           state.Key
	handle        *msbtest.MockSandboxHandle
	mergeSandbox  *keepMergeOrderSandbox
	home          preparedHome
	session       sessionIdentity
	opts          options.RunOptions
	ui            termiotest.Mock
	imageInfo     image.ImageInfo
	theirsEncoded []byte
}

func setupKeepMergeTest(t *testing.T, stopErr error) keepMergeTestSetup {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	key := testVMKey()
	oldVolume := "agents-sandbox-home-testproj-old"
	baseEncoded, err := (homemanifest.Manifest{Version: homemanifest.Version}).Encode()
	if err != nil {
		t.Fatalf("encode base manifest: %v", err)
	}
	theirsEncoded, err := (homemanifest.Manifest{
		Version: homemanifest.Version,
		Entries: []homemanifest.Entry{{
			Path: "new.txt", Kind: homemanifest.KindFile, Mode: 0o644,
			Size: 1, MtimeUnixNano: 1, Digest: strings.Repeat("a", 64),
		}},
	}).Encode()
	if err != nil {
		t.Fatalf("encode image manifest: %v", err)
	}
	if err := seedHomeState(key, state.HomeState{
		HomeVolume:   oldVolume,
		ImageDigest:  "sha256:old",
		HomeManifest: string(baseEncoded),
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ReadImageFileFn: func(context.Context, string, string) ([]byte, error) {
			return theirsEncoded, nil
		},
	})
	stopped := false
	handle := &msbtest.MockSandboxHandle{
		Name_:     "testproj-opencode2",
		Status_:   msb.SandboxStatusRunning,
		Cfg:       &msb.SandboxConfig{Image: "img:old", CPUs: 4, MemoryMiB: 4096},
		ConnectSb: &msbtest.MockSandbox{},
		StopErr:   stopErr,
	}
	handle.OnStop = func() { stopped = true }
	mergeSandbox := &keepMergeOrderSandbox{
		MockSandbox:  &msbtest.MockSandbox{Name_: "merge"},
		oldVMStopped: func() bool { return stopped },
	}
	client := &msbtest.MockMsbClient{
		GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
			return handle, nil
		},
		ImageInspectFn: func(context.Context, string) (*msb.ImageConfig, error) {
			return &msb.ImageConfig{Digest: "sha256:new"}, nil
		},
		CreateSandboxFn: func(context.Context, string, msb.SandboxSpec) (msb.Sandbox, error) {
			return mergeSandbox, nil
		},
	}
	msbtest.WithMsbMock(t, client)

	provisionHostConfig := false
	opts := options.RunOptions{
		Agent:                   "opencode2",
		ProvisionHostConfig:     &provisionHostConfig,
		HomeVolumeOnImageChange: "keep",
	}
	session := sessionIdentity{key: key, agent: opencodeResolved(t)}
	ui := termiotest.NewTestMock(t)
	home := preparedHome{
		client:     client,
		volumes:    volume.NewManager(docker.Get()),
		homeVolume: oldVolume,
		homeState: state.HomeState{
			HomeVolume:   oldVolume,
			ImageDigest:  "sha256:old",
			HomeManifest: string(baseEncoded),
		},
	}
	return keepMergeTestSetup{
		key:           key,
		handle:        handle,
		mergeSandbox:  mergeSandbox,
		home:          home,
		session:       session,
		opts:          opts,
		ui:            ui,
		imageInfo:     image.ImageInfo{DockerTag: "img:new", Ref: "img:new", Digest: "sha256:new"},
		theirsEncoded: theirsEncoded,
	}
}

func TestEnsureVMStopsProjectVMBeforeKeepMerge(t *testing.T) {
	setup := setupKeepMergeTest(t, nil)

	plan, err := planReconfigForTest(
		t, context.Background(), configpaths.Get(), setup.session, setup.imageInfo, setup.home, false,
		setup.opts, &setup.ui,
	)
	if err != nil {
		t.Fatalf("planReconfigForTest: %v", err)
	}
	if setup.handle.DidStop || setup.mergeSandbox.mergeRan {
		t.Fatal("plan stage stopped the VM or ran the keep merge before the recreate is confirmed")
	}
	if _, _, err := ensureVMStage(
		context.Background(), setup.session, setup.imageInfo, setup.home, &plan, false, setup.opts, &setup.ui,
	); err != nil {
		t.Fatalf("ensureVMStage: %v", err)
	}
	if !setup.handle.DidStop {
		t.Error("project VM was not stopped before the keep merge")
	}
	if !setup.mergeSandbox.mergeRan {
		t.Fatal("home merge did not run")
	}
	if !setup.mergeSandbox.stoppedAtMerge {
		t.Error("home merge ran while the old project VM was still running")
	}
	if !setup.mergeSandbox.chownAfterMerge {
		t.Error("home merge result was not chowned after the merge")
	}
	if plan.homeVolume != setup.home.homeVolume {
		t.Errorf("plan.homeVolume = %q, want %q", plan.homeVolume, setup.home.homeVolume)
	}
	st, err := state.ReadState(setup.key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if st.ImageDigest != "sha256:new" || st.HomeManifest != string(setup.theirsEncoded) {
		t.Errorf("state digest/manifest = %q/%q, want recorded new image", st.ImageDigest, st.HomeManifest)
	}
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

func TestEnsureVMKeepMergeStopFailureAbortsMerge(t *testing.T) {
	setup := setupKeepMergeTest(t, errors.New("stop boom"))

	plan, err := planReconfigForTest(
		t, context.Background(), configpaths.Get(), setup.session, setup.imageInfo, setup.home, false,
		setup.opts, &setup.ui,
	)
	if err != nil {
		t.Fatalf("planReconfigForTest: %v", err)
	}
	if _, _, err := ensureVMStage(
		context.Background(), setup.session, setup.imageInfo, setup.home, &plan, false, setup.opts, &setup.ui,
	); err == nil || !strings.Contains(err.Error(), "stop boom") {
		t.Fatalf("ensureVMStage error = %v, want stop failure", err)
	}
	if setup.mergeSandbox.mergeRan {
		t.Error("home merge ran after the project VM stop failed")
	}
}
