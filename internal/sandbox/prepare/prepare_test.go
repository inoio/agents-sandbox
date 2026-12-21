package prepare

import (
	"context"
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

	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/require"
	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/hostfigures"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/ports"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/sandbox/volume"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// TestRuntimeHomeMigrationOfferSeamResolution pins the seam contract: a nil
// options.Seams.RuntimeHomeMigrationOffer uses the production default
// (offerRuntimeHomeMigration), while a set field is used as-is.
func TestRuntimeHomeMigrationOfferSeamResolution(t *testing.T) {
	orig := offerRuntimeHomeMigration
	t.Cleanup(func() { offerRuntimeHomeMigration = orig })

	defaultErr := errors.New("production default offer")
	offerRuntimeHomeMigration = func(context.Context, msb.Client, termio.UI) error { return defaultErr }
	if err := runtimeHomeMigrationOffer(options.Seams{})(
		context.Background(), nil, &termiotest.Mock{},
	); !errors.Is(err, defaultErr) {
		t.Errorf("nil seam offer error = %v, want the production default %v", err, defaultErr)
	}

	seamErr := errors.New("injected offer")
	seam := func(context.Context, msb.Client, termio.UI) error { return seamErr }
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
	sb, boot, err := ensureVMStage(context.Background(), session, image.ImageInfo{}, home, plan, false, opts, &ui)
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

	_, _, err := ensureVMStage(
		context.Background(),
		sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)},
		image.ImageInfo{},
		preparedHome{client: client, homeVolume: "vol"},
		reconfigPlan{existingVM: handle, homeVolume: "vol", limits: plannedLimits{memory: "8G"}},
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

// TestPlannedLimitsApplyToTheRun pins that ensure-vm uses the limits the plan
// carries, which include raises accepted while planning.
func TestPlannedLimitsApplyToTheRun(t *testing.T) {
	limits := plannedLimits{
		memory: "8192M", diskSize: "6144M", workspaceQuota: "24576M", tmpSize: "3072M",
		autogrowEnabled: true, autogrowMax: "12288M",
	}
	opts := limits.applyTo(options.RunOptions{Agent: "opencode2", Memory: "4G", TmpSize: "2G"})
	if opts.Memory != "8192M" || opts.DiskSize != "6144M" || opts.WorkspaceQuota != "24576M" ||
		opts.TmpSize != "3072M" || opts.Agent != "opencode2" ||
		!opts.MemoryAutogrowEnabled || opts.MemoryAutogrowMax != "12288M" {
		t.Errorf("applyTo = %+v, want the planned limits and the rest kept", opts)
	}
	if got := plannedLimitsOf(opts); got != limits {
		t.Errorf("plannedLimitsOf = %+v, want %+v", got, limits)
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

	sb, _, err := ensureVMStage(
		context.Background(),
		sessionIdentity{key: k},
		image.ImageInfo{},
		preparedHome{client: &msbtest.MockMsbClient{}},
		reconfigPlan{homeVolume: "home-vol"},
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

// TestResolveIdentityStageErrorsWhenIdentityUnresolvable pins #354 on the run
// path: a cwd whose git dir cannot be resolved aborts before any VM work.
func TestResolveIdentityStageErrorsWhenIdentityUnresolvable(t *testing.T) {
	t.Chdir(unresolvableIdentityDir(t))
	_, err := resolveIdentityStage(context.Background(), options.RunOptions{ResolvedAgent: opencodeResolved(t)})
	if err == nil {
		t.Fatal("resolveIdentityStage succeeded with an unresolvable identity, want an error")
	}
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
	if !reflect.DeepEqual(got.BuildCACertificates, want) {
		t.Errorf("BuildCACertificates = %v, want %v", got.BuildCACertificates, want)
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
			return client.ImageInspectResult{}, errors.New("No such image")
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
		versionDecision{buildVersion: "1.0.0"},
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
		{"rel error falls back to mount path", "relative/bind", "/repo", mounts.WorkspaceMountPath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := guestWorkspacePath(tc.bindRoot, tc.cwd); got != tc.want {
				t.Errorf("guestWorkspacePath(%q, %q) = %q, want %q", tc.bindRoot, tc.cwd, got, tc.want)
			}
		})
	}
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
	offerRuntimeHomeMigration = func(_ context.Context, _ msb.Client, _ termio.UI) error {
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
	offerRuntimeHomeMigration = func(_ context.Context, _ msb.Client, _ termio.UI) error {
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
	offerRuntimeHomeMigration = func(_ context.Context, _ msb.Client, _ termio.UI) error { return nil }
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
	offerRuntimeHomeMigration = func(_ context.Context, _ msb.Client, _ termio.UI) error { return nil }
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
			name: "recoverAgentVersion",
			run: func(t *testing.T, k state.Key) {
				t.Helper()
				orig := existingAgentVersion
				existingAgentVersion = func(context.Context, docker.Client, string, string) (string, bool) { return "1.2.3", true }
				t.Cleanup(func() { existingAgentVersion = orig })
				// The recorded baseline disagrees, so the image label wins.
				got, present := recoverAgentVersion(
					context.Background(),
					docker.Get(),
					k,
					"0.0.0",
					&termiotest.Mock{},
				)
				if got != "1.2.3" {
					t.Fatalf("recoverAgentVersion = %q, want 1.2.3", got)
				}
				if !present {
					t.Fatal("recoverAgentVersion present = false, want existing image reported")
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
				func(context.Context, msb.Client, termio.UI) error { return nil },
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

func TestProvisionHostConfig(t *testing.T) {
	truePtr := true
	falsePtr := false
	cases := []struct {
		name string
		opts options.RunOptions
		want bool
	}{
		{name: "nil enables by default", opts: options.RunOptions{Agent: "opencode2"}, want: true},
		{name: "explicit true", opts: options.RunOptions{ProvisionHostConfig: &truePtr}, want: true},
		{name: "explicit false", opts: options.RunOptions{ProvisionHostConfig: &falsePtr}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := provisionHostConfig(tc.opts); got != tc.want {
				t.Errorf("provisionHostConfig(%+v) = %v, want %v", tc.opts, got, tc.want)
			}
		})
	}
}

func TestSessionServeHostPort(t *testing.T) {
	s := &Session{serveHostPort: 4096, servePortDeferred: true}
	if got := s.ServeHostPort(); got != 4096 {
		t.Errorf("ServeHostPort() = %d, want 4096", got)
	}
	if !s.ServePortDeferred() {
		t.Error("ServePortDeferred() = false, want true")
	}
	if (&Session{}).ServePortDeferred() {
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
	s := &Session{sb: sb, name: "vm-name", target: "/tmp/target", cwd: "/workspace", homeVolume: "home-vol"}
	if got := s.HomeVolume(); got != "home-vol" {
		t.Errorf("HomeVolume() = %q, want home-vol", got)
	}
	if got := s.Sandbox(); got != sb {
		t.Errorf("Sandbox() = %v, want the stored sandbox", got)
	}
	if got := s.Target(); got != "/tmp/target" {
		t.Errorf("Target() = %q, want /tmp/target", got)
	}
	s.Cleanup()
	if !detached {
		t.Error("Cleanup() did not detach the sandbox")
	}

	nilSession := &Session{}
	if got := nilSession.Sandbox(); got != nil {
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
		options.RunOptions{},
		reconfigPlan{bootMaxMemoryMiB: 8192},
		vm.VMBootConnected,
	)
	if kept.Resizer() == nil {
		t.Error("Resizer() = nil, want the sandbox as a msb.SandboxResizer")
	}
	if got := kept.BootMaxMemoryMiB(); got != 8192 {
		t.Errorf("BootMaxMemoryMiB() = %d, want the plan's 8192", got)
	}
	// A kept VM offers up to the current host figure so a host RAM increase can
	// still suggest a raise the next launch's recreate honours.
	if got, want := kept.OfferBootMaxMemoryMiB(), uint32(32*1024); got != want {
		t.Errorf("OfferBootMaxMemoryMiB() = %d, want the host figure %d", got, want)
	}

	// A VM recreated in this run takes the new VM's maximum, not the
	// pre-recreate plan value.
	recreated := newSession(
		sb,
		identity,
		"/target",
		"",
		options.RunOptions{},
		reconfigPlan{bootMaxMemoryMiB: 8192},
		vm.VMBootCreated,
	)
	if got, want := recreated.BootMaxMemoryMiB(), uint32(32*1024); got != want {
		t.Errorf("BootMaxMemoryMiB(recreated) = %d, want the created VM's %d", got, want)
	}
	if got, want := recreated.OfferBootMaxMemoryMiB(), uint32(32*1024); got != want {
		t.Errorf("OfferBootMaxMemoryMiB(recreated) = %d, want the created VM's %d", got, want)
	}

	fallback := newSession(
		sb,
		identity,
		"/target",
		"",
		options.RunOptions{},
		reconfigPlan{},
		vm.VMBootConnected,
	)
	if got, want := fallback.BootMaxMemoryMiB(), uint32(32*1024); got != want {
		t.Errorf("BootMaxMemoryMiB() = %d, want the host fallback %d", got, want)
	}

	plain := newSession(
		&msbtest.MockSandbox{Name_: "vm"},
		identity,
		"/target",
		"",
		options.RunOptions{},
		reconfigPlan{},
		vm.VMBootConnected,
	)
	if got := plain.Resizer(); got != nil {
		t.Errorf("Resizer() = %v for a sandbox without live resize, want nil", got)
	}
}

func TestNewSessionExposesTheLauncherHomeFiles(t *testing.T) {
	t.Cleanup(hostfigures.OverrideTotalMemoryGiBForTest(func() int { return 32 }))
	identity := sessionIdentity{key: state.Key{Slug: "s", Agent: "opencode2"}}
	newWith := func(configFiles *reprovision.ConfigFiles) *Session {
		return newSession(&msbtest.MockSandbox{Name_: "vm"}, identity, "/target", "", options.RunOptions{},
			reconfigPlan{configFiles: configFiles}, vm.VMBootConnected)
	}
	//exhaustruct:ignore // only the provisioned files matter here
	configFiles := &reprovision.ConfigFiles{
		MergedPath: "/home/dev/.config/opencode/opencode.jsonc", Merged: []byte(`{"share":"manual"}`),
		HasSnippets: true,
	}
	if _, provisioned := newWith(configFiles).LauncherHomeFiles(); provisioned {
		t.Error("LauncherHomeFiles() reports a home no provisioning wrote")
	}
	sb := &msbtest.MockSandbox{FSValue_: msbtest.NewTestFS(nil), ShellCalls: &[]string{}, ExecCalls: &[]string{}}
	if err := reprovision.Provision(context.Background(), sb, configFiles, &termiotest.Mock{}); err != nil {
		t.Fatalf("Provision: %v", err)
	}

	files, provisioned := newWith(configFiles).LauncherHomeFiles()

	want := map[string][]byte{"/home/dev/.config/opencode/opencode.jsonc": []byte(`{"share":"manual"}`)}
	if !provisioned || !reflect.DeepEqual(files, want) {
		t.Errorf("LauncherHomeFiles() = %q, %v; want %q, true", files, provisioned, want)
	}
	if got, provisioned := newWith(nil).LauncherHomeFiles(); got != nil || provisioned {
		t.Errorf("LauncherHomeFiles() = %q, %v without config files, want none", got, provisioned)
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
		options.RunOptions{},
		reconfigPlan{bootMaxMemoryMiB: 8192},
		vm.VMBootCreated,
	)
	if got := session.BootMaxMemoryMiB(); got != 8192 {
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
	s := &Session{guestCWD: "/workspace/sub"}
	if got := s.GuestCWD(); got != "/workspace/sub" {
		t.Errorf("GuestCWD() = %q, want %q", got, "/workspace/sub")
	}
}

// TestNewSessionExposesThePlanLimitsNotTheConfigured pins that the prepared
// session carries the plan's applied limits, which include raises accepted while
// planning, not the run's CLI-resolved values: the post-attach offers build on
// AppliedLimits, and the two differ after a same-run raise.
func TestNewSessionExposesThePlanLimitsNotTheConfigured(t *testing.T) {
	t.Cleanup(hostfigures.OverrideTotalMemoryGiBForTest(func() int { return 16 }))
	opts := options.RunOptions{
		Agent: "opencode2", Memory: "4G", DiskSize: "2G", WorkspaceQuota: "8G", TmpSize: "1G",
		ServeHostPort: 4096,
	}
	plan := reconfigPlan{limits: plannedLimits{
		memory: "12G", diskSize: "4G", workspaceQuota: "16G", tmpSize: "2G",
		autogrowEnabled: true,
	}}

	s := newSession(
		nil,
		sessionIdentity{key: state.Key{Slug: "s", Agent: "opencode2"}},
		"/target",
		"sha256:runner",
		opts,
		plan,
		vm.VMBootConnected,
	)

	want := AppliedLimits{
		Memory: "12G", DiskSize: "4G", WorkspaceQuota: "16G", TmpSize: "2G", AutogrowEnabled: true,
	}
	if got := s.AppliedLimits(); got != want {
		t.Errorf("AppliedLimits() = %+v, want the plan's %+v, not the configured values", got, want)
	}
	if got := s.ImageDigest(); got != "sha256:runner" {
		t.Errorf("ImageDigest() = %q, want the runner image digest", got)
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

func TestGuardWriteBackBaselineReportsACheckItCannotMake(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	lockPath := filepath.Join(state.ProjectVMLockDir(k), "managed-baseline.lock", "blocked")
	if err := os.MkdirAll(lockPath, 0o700); err != nil {
		t.Fatal(err)
	}
	ui := termiotest.NewTestMock(t)

	provisioned := false

	guardWriteBackBaseline(k, nil, func() { provisioned = true }, &ui)

	if !provisioned {
		t.Error("the home was not provisioned without the baseline lock")
	}

	if len(ui.WarnCalls) != 1 || !strings.Contains(ui.WarnCalls[0], "checking the managed config baseline failed") {
		t.Errorf("warnings = %v, want the failed check reported", ui.WarnCalls)
	}
}

func TestGuardWriteBackBaselineOnlyProvisionsForAnAgentWithoutAPolicy(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	provisioned := false

	generation := guardWriteBackBaseline(state.Key{Slug: "proj", Agent: "opencode"}, nil,
		func() { provisioned = true }, &ui)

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
				context.Background(), docker.Get(), session, versionDecision{},
				&tc.decision, assessment, &home, false, &ui,
			)
			if err != nil {
				t.Fatalf("materializeImageDecision error = %v, want early no-build return", err)
			}
			if !reflect.DeepEqual(tc.decision.RunInfo, wantRunInfo) {
				t.Errorf("RunInfo = %+v, want unchanged %+v on the early-return branch",
					tc.decision.RunInfo, wantRunInfo)
			}
			if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), want) {
				t.Errorf("VerboseCalls = %v, want %q", ui.VerboseCalls, want)
			}
		})
	}
}

func TestMaterializeImageDecisionEarlyBranchSkipsBackgroundUpgradePersistence(t *testing.T) {
	cases := []struct {
		name     string
		decision imageDecision
	}{
		{
			name: "background disposition is not treated as fallback adoption",
			decision: imageDecision{
				Plan:        image.ImagePlan{Tag: "runner:tag", NeedsBuild: false},
				RunInfo:     image.ImageInfo{Digest: "sha256:new", Ref: "new-ref", AgentVersion: "2.0.0"},
				Disposition: imageDispositionBackground,
			},
		},
		{
			name: "materialized target skips early adoption",
			decision: imageDecision{
				Plan:         image.ImagePlan{Tag: "runner:tag", NeedsBuild: false},
				RunInfo:      image.ImageInfo{Digest: "sha256:new", Ref: "new-ref", AgentVersion: "2.0.0"},
				Materialized: true,
				Disposition:  imageDispositionNow,
			},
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
				homeState:  state.HomeState{HomeVolume: "home-vol", ImageDigest: "sha256:old"},
				freshState: true,
			}
			ui := termiotest.NewTestMock(t)
			err := materializeImageDecision(
				context.Background(), docker.Get(),
				sessionIdentity{key: k, agent: opencodeResolved(t)},
				versionDecision{
					offeredVersion: "2.0.0",
					accepted: &acceptedUpgrade{
						targetVersion: "2.0.0",
						background:    true,
						claim:         newUpgradeClaim(k, "2.0.0"),
					},
				},
				&tc.decision, reconfigAssessment{}, &home, false, &ui,
			)
			if err != nil {
				t.Fatalf("materializeImageDecision: %v", err)
			}
			hs, err := state.ReadState(k)
			if err != nil {
				t.Fatal(err)
			}
			if hs.AgentVersion != "1.0.0" {
				t.Errorf("AgentVersion = %q, want 1.0.0 unchanged", hs.AgentVersion)
			}
			if hs.ImageDigest != "sha256:old" {
				t.Errorf("ImageDigest = %q, want sha256:old unchanged", hs.ImageDigest)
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
		Plan:        image.ImagePlan{Tag: "runner:tag", NeedsBuild: false},
		RunInfo:     image.ImageInfo{Digest: "sha256:new", Ref: "new-ref", AgentVersion: "2.0.0"},
		Disposition: imageDispositionNow,
	}
	home := preparedHome{freshState: true, pendingHomeCreate: true}
	ui := termiotest.NewTestMock(t)
	err := materializeImageDecision(
		context.Background(), docker.Get(), sessionIdentity{key: k, agent: opencodeResolved(t)},
		versionDecision{
			offeredVersion: "2.0.0",
			accepted: &acceptedUpgrade{
				targetVersion: "2.0.0",
				background:    true,
				claim:         newUpgradeClaim(k, "2.0.0"),
			},
		},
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

func TestMaterializeImageDecisionBuildFailureReleasesBackgroundUpgradeClaim(t *testing.T) {
	for _, tc := range []struct {
		name       string
		background bool
	}{
		{name: "synchronous accepted upgrade"},
		{name: "background upgrade fallback", background: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := testVMKey()
			seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
			if err := state.WithHomeState(k, func(hs *state.HomeState, _ bool) (bool, error) {
				hs.OfferedVersions = []string{"2.0.0"}
				return true, nil
			}); err != nil {
				t.Fatal(err)
			}
			dockerErr := errors.New("docker unavailable")
			dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
				ImageInspectFn: func(context.Context, string, ...client.ImageInspectOption) (client.ImageInspectResult, error) {
					return client.ImageInspectResult{}, dockerErr
				},
				ImageBuildFn: func(context.Context, io.Reader, client.ImageBuildOptions) (client.ImageBuildResult, error) {
					return client.ImageBuildResult{}, dockerErr
				},
			})
			decision := imageDecision{
				Plan: image.ImagePlan{
					Tag: "runner:tag", AgentName: "opencode2", DockerfileID: "id",
					NeedsBuild: true,
				},
				RunInfo:     image.ImageInfo{Ref: "old-ref", Digest: "sha256:old"},
				Disposition: imageDispositionNow,
			}
			version := versionDecision{
				offeredVersion: "2.0.0",
				accepted: &acceptedUpgrade{
					targetVersion: "2.0.0",
					background:    tc.background,
					claim:         newUpgradeClaim(k, "2.0.0"),
				},
			}
			ui := termiotest.NewTestMock(t)
			home := preparedHome{}
			assessment := reconfigAssessment{}
			err := materializeImageDecision(
				context.Background(), docker.Get(), sessionIdentity{key: k, agent: opencodeResolved(t)},
				version, &decision, assessment, &home, false, &ui,
			)
			if err == nil {
				t.Fatal("materializeImageDecision error = nil, want build failure")
			}
			hs, readErr := state.ReadState(k)
			if readErr != nil {
				t.Fatalf("ReadState: %v", readErr)
			}
			if hs.Offered("2.0.0") {
				t.Errorf("OfferedVersions = %v, want 2.0.0 released after build failure", hs.OfferedVersions)
			}
		})
	}
}

func TestMaterializeImageDecisionAdoptedBackgroundUpgradePersistsAgentVersion(t *testing.T) {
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
		RunInfo:     image.ImageInfo{Digest: "sha256:new", Ref: "new-ref", AgentVersion: "2.0.0"},
		Disposition: imageDispositionNow,
	}
	home := preparedHome{
		homeState:  state.HomeState{HomeVolume: "home-vol", ImageDigest: "sha256:old", AgentVersion: "1.0.0"},
		freshState: true,
	}
	assessment := reconfigAssessment{}
	ui := termiotest.NewTestMock(t)
	err := materializeImageDecision(
		context.Background(), docker.Get(), sessionIdentity{key: k, agent: opencodeResolved(t)},
		versionDecision{
			offeredVersion: "2.0.0",
			accepted: &acceptedUpgrade{
				targetVersion: "2.0.0",
				background:    true,
				claim:         newUpgradeClaim(k, "2.0.0"),
			},
		},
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
		t.Errorf("AgentVersion = %q, want adopted 2.0.0 persisted", hs.AgentVersion)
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
				Plan:        image.ImagePlan{Tag: "runner:tag", NeedsBuild: false, HasCurrent: true},
				RunInfo:     image.ImageInfo{Digest: "sha256:new", Ref: "new-ref", AgentVersion: "2.0.0"},
				Disposition: imageDispositionNow,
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
				versionDecision{
					offeredVersion: "2.0.0",
					accepted: &acceptedUpgrade{
						targetVersion: "2.0.0",
						background:    true,
						claim:         newUpgradeClaim(k, "2.0.0"),
					},
				},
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

func TestImageDeferralEligibleEarlyRejections(t *testing.T) {
	running := &msbtest.MockSandboxHandle{Status_: msb.SandboxStatusRunning}
	stopped := &msbtest.MockSandboxHandle{Status_: msb.SandboxStatusStopped}
	cases := []struct {
		name   string
		skipVM bool
		live   liveProjectVM
		want   bool
	}{
		{name: "skipVM", skipVM: true, live: liveProjectVM{handle: running}, want: false},
		{name: "no handle", live: liveProjectVM{}, want: false},
		{name: "stopped handle", live: liveProjectVM{handle: stopped}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := imageDeferralEligible(
				reconfigAssessment{live: tc.live},
				image.ImageInfo{},
				preparedHome{},
				tc.skipVM,
			)
			if got != tc.want {
				t.Errorf("imageDeferralEligible = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestImageDeferralEligiblePendingFreshHome(t *testing.T) {
	running := &msbtest.MockSandboxHandle{Status_: msb.SandboxStatusRunning}
	opts := options.RunOptions{}
	homeState := desiredFingerprints(opts, envsecret.EnvSecrets{}).Apply(state.NewHomeState("", ""))
	cases := []struct {
		name   string
		config *msb.SandboxConfig
		want   bool
	}{
		{
			name: "pending fresh home with mounted home",
			config: &msb.SandboxConfig{Volumes: map[string]msb.MountConfig{
				mounts.VMHomeDir: {Named: "agents-sandbox-home-proj-old"},
			}},
			want: false,
		},
		{
			name:   "pending fresh home without home mount",
			config: &msb.SandboxConfig{},
			want:   true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := imageDeferralEligible(
				reconfigAssessment{opts: opts, live: liveProjectVM{handle: running, config: tc.config}},
				image.ImageInfo{},
				preparedHome{homeVolume: "", homeState: homeState, pendingHomeCreate: true},
				false,
			)
			if got != tc.want {
				t.Errorf("imageDeferralEligible = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestResolveBackgroundUpgradeDispositionBranches(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a := opencodeResolved(t)
	session := sessionIdentity{
		key:   testVMKey(),
		agent: a,
	}
	paths := configpaths.Get()

	t.Run("missing current image already materialized waits for ensure-image", func(t *testing.T) {
		decision := imageDecision{Plan: image.ImagePlan{HasCurrent: false, NeedsBuild: true}}
		version := versionDecision{
			accepted: &acceptedUpgrade{
				targetVersion: "2.0.0",
				background:    true,
				claim:         newUpgradeClaim(session.key, "2.0.0"),
			},
		}
		ui := termiotest.NewTestMock(t)
		err := resolveBackgroundUpgradeDisposition(
			context.Background(), paths, nil, session, version, &decision,
			reconfigAssessment{}, preparedHome{}, false, &ui,
		)
		if err != nil {
			t.Fatalf("resolveBackgroundUpgradeDisposition: %v", err)
		}
		if decision.Disposition != imageDispositionNow {
			t.Errorf("Disposition = %v, want now", decision.Disposition)
		}
	})

	t.Run("rebuild flag makes background ineligible", func(t *testing.T) {
		dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
			ImageInspectFn: func(ctx context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
				if ref == "docker.io/library/debian:trixie-slim" {
					return client.ImageInspectResult{ID: "sha256:base"}, nil
				}
				return client.ImageInspectResult{}, errors.New("No such image")
			},
		})
		registered := false
		assessment := reconfigAssessment{opts: options.RunOptions{
			Agent:   "opencode2",
			Rebuild: true,
			RegisterMaintenance: func(string, func(context.Context, termio.Reporter) error) {
				registered = true
			},
		}}
		decision := imageDecision{
			Plan:        image.ImagePlan{HasCurrent: true, NeedsBuild: true, Tag: "runner:tag"},
			RunInfo:     image.ImageInfo{Digest: "sha256:old", Ref: "old-ref"},
			Disposition: imageDispositionNow,
		}
		version := versionDecision{
			accepted: &acceptedUpgrade{
				targetVersion: "2.0.0",
				background:    true,
				claim:         newUpgradeClaim(session.key, "2.0.0"),
			},
		}
		ui := termiotest.NewTestMock(t)
		err := resolveBackgroundUpgradeDisposition(
			context.Background(), paths, docker.Get(), session, version, &decision,
			assessment, preparedHome{client: &msbtest.MockMsbClient{}}, false, &ui,
		)
		if err != nil {
			t.Fatalf("resolveBackgroundUpgradeDisposition: %v", err)
		}
		if registered {
			t.Error("background upgrade registered despite --rebuild making it ineligible")
		}
		if decision.Disposition != imageDispositionNow {
			t.Errorf("Disposition = %v, want now fallback", decision.Disposition)
		}
		if decision.RunInfo.AgentVersion != "" || decision.RunInfo.Digest != "sha256:old" {
			t.Errorf(
				"RunInfo = %+v, want old current unchanged while the upgrade plan still needs a build",
				decision.RunInfo,
			)
		}
	})

	t.Run("already built upgrade target becomes run info", func(t *testing.T) {
		desiredID, err := image.RunnerDockerfileID(paths, opencodeAgent(t), "2.0.0", options.DockerSetting{})
		if err != nil {
			t.Fatal(err)
		}
		newDigest := "sha256:" + strings.Repeat("2", 64)
		dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
			ImageInspectFn: func(ctx context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
				if ref == "docker.io/library/debian:trixie-slim" {
					return client.ImageInspectResult{ID: "sha256:base"}, nil
				}
				return client.ImageInspectResult{
					ID: newDigest,
					Config: &dockerspec.DockerOCIImageConfig{
						Env: []string{"PATH=/usr/bin"},
						Labels: map[string]string{
							"org.agents-sandbox.dockerfile-id":          desiredID,
							"org.agents-sandbox.identity.agent-version": "2.0.0",
						},
					},
				}, nil
			},
		})
		decision := imageDecision{
			Plan:        image.ImagePlan{HasCurrent: true, NeedsBuild: true, Tag: "runner:tag"},
			RunInfo:     image.ImageInfo{Digest: "sha256:old", Ref: "old-ref"},
			Disposition: imageDispositionNow,
		}
		version := versionDecision{
			accepted: &acceptedUpgrade{
				targetVersion: "2.0.0",
				background:    true,
				claim:         newUpgradeClaim(session.key, "2.0.0"),
			},
		}
		ui := termiotest.NewTestMock(t)
		err = resolveBackgroundUpgradeDisposition(
			context.Background(), paths, docker.Get(), session, version, &decision,
			reconfigAssessment{opts: options.RunOptions{Agent: "opencode2"}}, preparedHome{}, true, &ui,
		)
		if err != nil {
			t.Fatalf("resolveBackgroundUpgradeDisposition: %v", err)
		}
		if decision.Disposition != imageDispositionNow {
			t.Errorf("Disposition = %v, want now", decision.Disposition)
		}
		if decision.Plan.NeedsBuild || !decision.Plan.HasCurrent {
			t.Fatalf("planned upgrade target = %+v, want the already-built current target", decision.Plan)
		}
		if decision.RunInfo.AgentVersion != "2.0.0" || decision.RunInfo.Digest != newDigest {
			t.Errorf("RunInfo = %+v, want already-built 2.0.0 target", decision.RunInfo)
		}
	})

	t.Run("materialized decision with current plan returns early as now", func(t *testing.T) {
		planErr := errors.New("must not re-plan a materialized decision")
		withMockBuildVersionResolver(t, func(context.Context, agent.Agent, string) (string, error) {
			return "", planErr
		})
		decision := imageDecision{
			Plan:         image.ImagePlan{HasCurrent: true, NeedsBuild: true, Tag: "runner:tag"},
			RunInfo:      image.ImageInfo{Digest: "sha256:built", Ref: "built-ref"},
			Materialized: true,
			Disposition:  imageDispositionBackground,
		}
		version := versionDecision{
			accepted: &acceptedUpgrade{
				targetVersion: "2.0.0",
				background:    true,
				claim:         newUpgradeClaim(session.key, "2.0.0"),
			},
		}
		ui := termiotest.NewTestMock(t)
		err := resolveBackgroundUpgradeDisposition(
			context.Background(), paths, docker.Get(), session, version, &decision,
			reconfigAssessment{opts: options.RunOptions{Agent: "opencode2"}}, preparedHome{}, false, &ui,
		)
		if err != nil {
			t.Fatalf("resolveBackgroundUpgradeDisposition: %v, want early materialized return", err)
		}
		if decision.Disposition != imageDispositionNow {
			t.Errorf("Disposition = %v, want now", decision.Disposition)
		}
	})

	t.Run("materialized decision without current image resets disposition to now", func(t *testing.T) {
		decision := imageDecision{
			Plan:         image.ImagePlan{HasCurrent: false, NeedsBuild: true},
			Materialized: true,
			Disposition:  imageDispositionBackground,
		}
		version := versionDecision{
			accepted: &acceptedUpgrade{
				targetVersion: "2.0.0",
				background:    true,
				claim:         newUpgradeClaim(session.key, "2.0.0"),
			},
		}
		ui := termiotest.NewTestMock(t)
		err := resolveBackgroundUpgradeDisposition(
			context.Background(), paths, nil, session, version, &decision,
			reconfigAssessment{}, preparedHome{}, false, &ui,
		)
		if err != nil {
			t.Fatalf("resolveBackgroundUpgradeDisposition: %v", err)
		}
		if decision.Disposition != imageDispositionNow {
			t.Errorf("Disposition = %v, want now", decision.Disposition)
		}
	})

	t.Run("plan error wraps ensuring image", func(t *testing.T) {
		planErr := errors.New("target plan boom")
		withMockBuildVersionResolver(t, func(_ context.Context, _ agent.Agent, requested string) (string, error) {
			if requested == "2.0.0" {
				return "", planErr
			}
			return requested, nil
		})
		decision := imageDecision{
			Plan:        image.ImagePlan{HasCurrent: true, NeedsBuild: true, Tag: "runner:tag"},
			RunInfo:     image.ImageInfo{Digest: "sha256:old", Ref: "old-ref"},
			Disposition: imageDispositionNow,
		}
		version := versionDecision{
			accepted: &acceptedUpgrade{
				targetVersion: "2.0.0",
				background:    true,
				claim:         newUpgradeClaim(session.key, "2.0.0"),
			},
		}
		ui := termiotest.NewTestMock(t)
		err := resolveBackgroundUpgradeDisposition(
			context.Background(), paths, docker.Get(), session, version, &decision,
			reconfigAssessment{opts: options.RunOptions{Agent: "opencode2"}}, preparedHome{}, false, &ui,
		)
		if err == nil || !errors.Is(err, planErr) || !strings.Contains(err.Error(), "ensuring image failed") {
			t.Fatalf("resolveBackgroundUpgradeDisposition error = %v, want ensuring image failure wrapping %v",
				err, planErr)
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
		versionDecision{buildVersion: "1.0.0"}, options.RunOptions{Agent: "opencode2"}, &ui,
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
					return client.ImageInspectResult{}, errors.New("No such image")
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
			versionDecision{buildVersion: "1.0.0"}, options.RunOptions{Agent: "opencode2"}, &ui,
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
					return client.ImageInspectResult{}, errors.New("No such image")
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
				buildVersion:   "1.0.0",
				offeredVersion: "2.0.0",
				accepted: &acceptedUpgrade{
					targetVersion: "2.0.0",
					background:    true,
					claim:         newUpgradeClaim(session.key, "2.0.0"),
				},
			},
			options.RunOptions{Agent: "opencode2"}, &ui,
		)
		if err != nil {
			t.Fatalf("planImageStage: %v", err)
		}
		if buildCalls != 1 || !decision.Materialized {
			t.Errorf("decision = %+v (builds %d), want 1 materialized build", decision, buildCalls)
		}
		if decision.Plan.AgentVersion != "2.0.0" || decision.RunInfo.AgentVersion != "2.0.0" {
			t.Errorf("plan/run agent version = (%q, %q), want accepted background target 2.0.0",
				decision.Plan.AgentVersion, decision.RunInfo.AgentVersion)
		}
		if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), "runner image rebuilt with a newer") {
			t.Errorf("VerboseCalls = %v, want newer-version log", ui.VerboseCalls)
		}
	})

	t.Run("build failure releases accepted upgrade claim", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := testVMKey()
		seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
		if err := state.WithHomeState(k, func(hs *state.HomeState, _ bool) (bool, error) {
			hs.OfferedVersions = []string{"2.0.0"}
			return true, nil
		}); err != nil {
			t.Fatal(err)
		}
		buildErr := errors.New("build boom")
		dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
			ImageInspectFn: func(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
				if ref == "docker.io/library/debian:trixie-slim" {
					return client.ImageInspectResult{ID: "sha256:base"}, nil
				}
				return client.ImageInspectResult{}, errors.New("No such image")
			},
			ImageBuildFn: func(context.Context, io.Reader, client.ImageBuildOptions) (client.ImageBuildResult, error) {
				return client.ImageBuildResult{}, buildErr
			},
		})
		session := sessionIdentity{key: k, agent: opencodeResolved(t)}
		ui := termiotest.NewTestMock(t)
		_, err := planImageStage(
			context.Background(), docker.Get(), configpaths.Get(), session,
			versionDecision{
				buildVersion:   "2.0.0",
				offeredVersion: "2.0.0",
				accepted: &acceptedUpgrade{
					targetVersion: "2.0.0",
					background:    false,
					claim:         newUpgradeClaim(k, "2.0.0"),
				},
			},
			options.RunOptions{Agent: "opencode2"}, &ui,
		)
		if !errors.Is(err, buildErr) {
			t.Fatalf("planImageStage error = %v, want %v", err, buildErr)
		}
		hs, readErr := state.ReadState(k)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if hs.Offered("2.0.0") {
			t.Errorf("OfferedVersions = %v, want 2.0.0 released after plan-image build failure", hs.OfferedVersions)
		}
	})

	t.Run("background target plan error releases claim", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := testVMKey()
		seedAgentState(t, k, "1.0.0", state.AgentSourceTool)
		if err := state.WithHomeState(k, func(hs *state.HomeState, _ bool) (bool, error) {
			hs.OfferedVersions = []string{"2.0.0"}
			return true, nil
		}); err != nil {
			t.Fatal(err)
		}
		planErr := errors.New("target plan boom")
		withMockBuildVersionResolver(t, func(_ context.Context, _ agent.Agent, requested string) (string, error) {
			if requested == "2.0.0" {
				return "", planErr
			}
			return requested, nil
		})
		dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
			ImageInspectFn: func(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
				if ref == "docker.io/library/debian:trixie-slim" {
					return client.ImageInspectResult{ID: "sha256:base"}, nil
				}
				return client.ImageInspectResult{}, errors.New("No such image")
			},
		})
		session := sessionIdentity{key: k, agent: opencodeResolved(t)}
		ui := termiotest.NewTestMock(t)
		_, err := planImageStage(
			context.Background(), docker.Get(), configpaths.Get(), session,
			versionDecision{
				buildVersion:   "1.0.0",
				offeredVersion: "2.0.0",
				accepted: &acceptedUpgrade{
					targetVersion: "2.0.0",
					background:    true,
					claim:         newUpgradeClaim(session.key, "2.0.0"),
				},
			},
			options.RunOptions{Agent: "opencode2"}, &ui,
		)
		if !errors.Is(err, planErr) {
			t.Fatalf("planImageStage error = %v, want %v", err, planErr)
		}
		hs, readErr := state.ReadState(k)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if hs.Offered("2.0.0") {
			t.Errorf("OfferedVersions = %v, want 2.0.0 released after target plan failure", hs.OfferedVersions)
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
						return client.ImageInspectResult{}, errors.New("No such image")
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
				versionDecision{
					offeredVersion: "2.0.0",
					accepted: &acceptedUpgrade{
						targetVersion: "2.0.0",
						background:    true,
						claim:         newUpgradeClaim(k, "2.0.0"),
					},
				},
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
	s := &Session{startupKeepAlive: func() error {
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
	failing := &Session{startupKeepAlive: func() error {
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
		RuntimeHomeMigrationOffer: func(context.Context, msb.Client, termio.UI) error { return nil },
	}

	t.Run("unparseable secret file fails before home resolution", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		secretFile := configpaths.ConfigScopes(configpaths.Get(), "")[0].EnvSecretYAMLFile()
		testutil.WritePath(t, secretFile, "API_KEY: [\n")
		ui := termiotest.NewTestMock(t)

		_, err := ensureHomeForRun(
			context.Background(), nil, nil,
			sessionIdentity{key: state.Key{Slug: "slug", Agent: "opencode2"}},
			versionDecision{}, &imageDecision{}, false,
			options.RunOptions{Seams: noopMigration}, &ui,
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
			sessionIdentity{key: key}, versionDecision{},
			&imageDecision{RunInfo: image.ImageInfo{Digest: "sha256:target"}}, false,
			options.RunOptions{Seams: noopMigration}, &ui,
		)
		if err == nil || !errors.Is(err, cause) || !strings.Contains(err.Error(), "plan home volume") {
			t.Fatalf("ensureHomeForRun error = %v, want wrapped plan home volume error %v", err, cause)
		}
	})

	t.Run("resolve error after successful preview", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "resolveerr", Agent: "opencode2"}
		if err := seedHomeState(key, state.HomeState{HomeVolume: "vol-home"}); err != nil {
			t.Fatalf("seedHomeState: %v", err)
		}
		cause := errors.New("volume lookup raced")
		calls := 0
		client := &msbtest.MockMsbClient{
			GetVolumeFn: func(_ context.Context, name string) (msb.VolumeHandle, error) {
				calls++
				if calls == 1 {
					return &msbtest.MockVolumeHandle{Name_: name}, nil
				}
				return nil, cause
			},
		}
		ui := termiotest.NewTestMock(t)

		_, err := ensureHomeForRun(
			context.Background(), client, docker.Get(),
			sessionIdentity{key: key}, versionDecision{},
			&imageDecision{RunInfo: image.ImageInfo{Digest: "sha256:target"}}, false,
			options.RunOptions{Seams: noopMigration}, &ui,
		)
		if err == nil || !errors.Is(err, cause) || !strings.Contains(err.Error(), "volume setup failed") {
			t.Fatalf("ensureHomeForRun error = %v, want wrapped volume setup error %v", err, cause)
		}
		if calls != 2 {
			t.Errorf("GetVolume calls = %d, want 2 (preview then resolve)", calls)
		}
	})
}

func TestPlanImageStageForegroundAcceptedUpgradeDoesNotReplan(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const newDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	resolverCalls := 0
	withMockBuildVersionResolver(t, func(_ context.Context, _ agent.Agent, requested string) (string, error) {
		resolverCalls++
		return requested, nil
	})
	built := false
	buildCalls := 0
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			if ref == "docker.io/library/debian:trixie-slim" {
				return client.ImageInspectResult{ID: "sha256:base"}, nil
			}
			if !built {
				return client.ImageInspectResult{}, errors.New("No such image")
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
		versionDecision{
			buildVersion:   "2.0.0",
			offeredVersion: "2.0.0",
			accepted: &acceptedUpgrade{
				targetVersion: "2.0.0",
				background:    false,
				claim:         newUpgradeClaim(session.key, "2.0.0"),
			},
		},
		options.RunOptions{Agent: "opencode2"}, &ui,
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

func TestFinishNoBuildImageDecisionReuseAndCommit(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	session := sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)}
	cases := []struct {
		name          string
		decision      imageDecision
		wantReuseLog  bool
		wantCommitted bool
	}{
		{
			name: "reused current commits accepted upgrade",
			decision: imageDecision{
				Plan:        image.ImagePlan{Tag: "runner:tag", AgentName: "opencode2", NeedsBuild: false},
				RunInfo:     image.ImageInfo{Digest: "sha256:old", Ref: "old-ref"},
				Disposition: imageDispositionNow,
			},
			wantReuseLog:  true,
			wantCommitted: true,
		},
		{
			name: "materialized target does not log reuse or commit",
			decision: imageDecision{
				Plan:         image.ImagePlan{Tag: "runner:tag", AgentName: "opencode2", NeedsBuild: false},
				RunInfo:      image.ImageInfo{Digest: "sha256:built", Ref: "built-ref"},
				Materialized: true,
				Disposition:  imageDispositionNow,
			},
			wantReuseLog:  false,
			wantCommitted: false,
		},
		{
			name: "plan still needing build does not reuse or commit",
			decision: imageDecision{
				Plan:        image.ImagePlan{Tag: "runner:tag", AgentName: "opencode2", NeedsBuild: true},
				RunInfo:     image.ImageInfo{Digest: "sha256:old", Ref: "old-ref"},
				Disposition: imageDispositionNow,
			},
			wantReuseLog:  false,
			wantCommitted: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			claim := newUpgradeClaim(session.key, "2.0.0")
			version := versionDecision{
				offeredVersion: "2.0.0",
				accepted: &acceptedUpgrade{
					targetVersion: "2.0.0",
					background:    false,
					claim:         claim,
				},
			}
			ui := termiotest.NewTestMock(t)
			home := preparedHome{pendingHomeCreate: true}
			finishNoBuildImageDecision(
				session, version, &tc.decision, reconfigAssessment{}, &home, true, &ui,
			)
			if claim.committed != tc.wantCommitted {
				t.Errorf("claim committed = %v, want %v", claim.committed, tc.wantCommitted)
			}
			gotReuse := strings.Contains(strings.Join(ui.VerboseCalls, "\n"), "reusing runner image")
			if gotReuse != tc.wantReuseLog {
				t.Errorf("VerboseCalls = %v, reuse logged %v, want %v", ui.VerboseCalls, gotReuse, tc.wantReuseLog)
			}
		})
	}
}

func TestMaterializeImageDecisionForegroundAcceptedReuseSkipsRecordImageUse(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	if err := seedHomeState(k, state.HomeState{
		HomeVolume: "home-vol", ImageDigest: "sha256:old", AgentVersion: "1.0.0",
		AgentSource: state.AgentSourceTool,
	}); err != nil {
		t.Fatal(err)
	}
	decision := imageDecision{
		Plan:        image.ImagePlan{Tag: "runner:tag", NeedsBuild: false, HasCurrent: true},
		RunInfo:     image.ImageInfo{Digest: "sha256:new", Ref: "new-ref", AgentVersion: "2.0.0"},
		Disposition: imageDispositionNow,
	}
	home := preparedHome{
		homeState:  state.HomeState{HomeVolume: "home-vol", ImageDigest: "sha256:old"},
		freshState: true,
	}
	claim := newUpgradeClaim(k, "2.0.0")
	ui := termiotest.NewTestMock(t)
	err := materializeImageDecision(
		context.Background(), docker.Get(), sessionIdentity{key: k, agent: opencodeResolved(t)},
		versionDecision{
			offeredVersion: "2.0.0",
			accepted: &acceptedUpgrade{
				targetVersion: "2.0.0",
				background:    false,
				claim:         claim,
			},
		},
		&decision, reconfigAssessment{}, &home, false, &ui,
	)
	if err != nil {
		t.Fatalf("materializeImageDecision: %v", err)
	}
	if !claim.committed {
		t.Error("claim committed = false, want the current reused image to commit the accepted upgrade")
	}
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatal(err)
	}
	if hs.AgentVersion != "1.0.0" || hs.ImageDigest != "sha256:old" {
		t.Errorf("HomeState version/digest = (%q, %q), want foreground acceptance to skip recordImageUse",
			hs.AgentVersion, hs.ImageDigest)
	}
}

func TestEnsureHomeForRunPersistsVersionsForExistingHome(t *testing.T) {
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
		versionDecision{offeredVersion: "2.0.0"},
		&imageDecision{RunInfo: image.ImageInfo{Digest: "sha256:target", AgentVersion: "2.0.0"}},
		false,
		options.RunOptions{Seams: options.Seams{
			RuntimeHomeMigrationOffer: func(context.Context, msb.Client, termio.UI) error { return nil },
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
	if !hs.Offered("2.0.0") {
		t.Errorf("OfferedVersions = %v, want 2.0.0 recorded", hs.OfferedVersions)
	}
	if hs.AgentVersion != "2.0.0" {
		t.Errorf("AgentVersion = %q, want 2.0.0 recorded", hs.AgentVersion)
	}
}

func TestCommitPendingFreshHomePopulatesPreparedHome(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "freshhome", Agent: "opencode2"}
	dockertest.WithNoopDockerMock(t)
	created := &msbtest.MockSandbox{
		Name_:    "prefill",
		FSValue_: msbtest.NewTestFS(nil),
	}
	mock := &msbtest.MockMsbClient{
		ImageGetFn:     func(context.Context, string) error { return nil },
		CreatedSandbox: created,
		GetSandboxFn: func(context.Context, string) (msb.SandboxHandle, error) {
			return nil, &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: "no vm"}
		},
	}
	home := preparedHome{
		client:            mock,
		dclient:           docker.Get(),
		fingerprints:      state.Fingerprints{},
		homeState:         state.HomeState{ImageDigest: "sha256:old"},
		freshState:        true,
		pendingHomeCreate: true,
	}
	ui := termiotest.NewTestMock(t)
	info := image.ImageInfo{
		DockerTag: "img:tag", Ref: "img-ref", Digest: "sha256:target", AgentVersion: "2.0.0",
	}
	if err := commitPendingFreshHome(
		context.Background(), mock, k, info, "2.0.0", &home, &ui,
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
	if !hs.Offered("2.0.0") || hs.AgentVersion != "2.0.0" {
		t.Errorf("persisted offered/agent version = (%v, %q), want (2.0.0 present, 2.0.0)",
			hs.OfferedVersions, hs.AgentVersion)
	}
}

func TestLoadHomeInputsFreshStateClassification(t *testing.T) {
	t.Run("missing state is fresh", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ui := termiotest.NewTestMock(t)
		_, _, fresh, err := loadHomeInputs(state.Key{Slug: "missing", Agent: "opencode2"}, options.RunOptions{}, &ui)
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
		_, _, fresh, err := loadHomeInputs(k, options.RunOptions{}, &ui)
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
		_, _, fresh, err := loadHomeInputs(k, options.RunOptions{}, &ui)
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
		_, _, fresh, err := loadHomeInputs(k, options.RunOptions{}, &ui)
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
			state.Key{Slug: "envfail", Agent: "opencode2"}, options.RunOptions{}, &ui,
		)
		if err == nil {
			t.Fatal("loadHomeInputs error = nil, want secret load failure")
		}
		if fresh {
			t.Error("loadHomeInputs fresh = true on env error, want false")
		}
	})
}

func TestResolveImageDispositionStageForegroundAcceptedUsesNormalPath(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	planErr := errors.New("must not plan a background upgrade target")
	withMockBuildVersionResolver(t, func(_ context.Context, _ agent.Agent, requested string) (string, error) {
		if requested == "2.0.0" {
			return "", planErr
		}
		return requested, nil
	})
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
	dockertest.WithNoopDockerMock(t)
	key := testVMKey()
	session := sessionIdentity{key: key, agent: opencodeResolved(t)}
	decision := imageDecision{
		Plan: image.ImagePlan{
			Tag: "runner:tag", AgentName: "opencode2", HasCurrent: true, NeedsBuild: true,
			Current: image.ImageInfo{Digest: "sha256:old", Ref: "old-ref"},
		},
		RunInfo:     image.ImageInfo{Digest: "sha256:old", Ref: "old-ref"},
		Disposition: imageDispositionNow,
	}
	version := versionDecision{
		buildVersion:   "2.0.0",
		offeredVersion: "2.0.0",
		accepted: &acceptedUpgrade{
			targetVersion: "2.0.0",
			background:    false,
			claim:         newUpgradeClaim(key, "2.0.0"),
		},
	}
	ui := termiotest.NewTestMock(t)
	_, err := resolveImageDispositionStage(
		context.Background(), configpaths.Get(), docker.Get(), session, version,
		&decision, preparedHome{client: &msbtest.MockMsbClient{}}, true,
		options.RunOptions{Agent: "opencode2"}, &ui,
	)
	if err != nil {
		t.Fatalf(
			"resolveImageDispositionStage: %v, want normal foreground path without background upgrade planning",
			err,
		)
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
