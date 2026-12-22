package prepare

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/hostfigures"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/ports"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/runtimemigration"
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

	if _, err := planReconfigStage(
		context.Background(), configpaths.Get(), session, image.ImageInfo{}, home, false,
		options.RunOptions{Agent: "opencode2"}, &ui,
	); err != nil {
		t.Fatalf("planReconfigStage: %v", err)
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

	_, err := planReconfigStage(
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
		t.Fatalf("planReconfigStage error = %v, want %v", err, lookupErr)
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

	_, err := planReconfigStage(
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
		t.Fatalf("planReconfigStage error = %v, want ErrInterceptOffWithSecrets", err)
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

	_, err := planReconfigStage(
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
		t.Fatalf("planReconfigStage rejected off without secrets: %v", err)
	}
	if !errors.Is(err, lookupErr) {
		t.Fatalf("planReconfigStage error = %v, want the VM read error %v", err, lookupErr)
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

	plan, err := planReconfigStage(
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
		t.Fatalf("planReconfigStage: %v", err)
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
		existingVM: existing,
		homeVolume: "vol",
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
	if !reflect.DeepEqual(got.EnvState, seeded.EnvState) {
		t.Errorf("EnvState = %+v, want the last verified %+v before setup completes", got.EnvState, seeded.EnvState)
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
		existingVM: existing,
		homeVolume: "vol",
		decision:   reconfigDecision{ModifyMounts: true},
	}
	home := preparedHome{
		client:       client,
		fingerprints: state.Fingerprints{Mount: wantMountState},
	}

	sb, boot, err := ensureVMStage(
		context.Background(),
		sessionIdentity{key: k, agent: opencodeResolved(t)},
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
	if !reflect.DeepEqual(got.MountState, wantMountState) {
		t.Errorf("MountState = %+v, want untouched %+v", got.MountState, wantMountState)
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
		existingVM: existing,
		homeVolume: "vol",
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
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("state = %+v, want %+v (old fingerprint and durable env record)", *got, want)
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
					existingVM: existing,
					homeVolume: "vol",
					decision:   decision,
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
					if !reflect.DeepEqual(*got, seeded) {
						t.Errorf("state = %+v, want rejected defer to preserve %+v", *got, seeded)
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
				if !reflect.DeepEqual(*got, want) {
					t.Errorf("state after fallback recreate = %+v, want fresh fingerprints %+v", *got, want)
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
				FSValue_:          msbtest.NewTestFS(nil),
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
				configFiles: &reprovision.ConfigFiles{},
				existingVM:  existing,
				homeVolume:  "vol",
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

			if _, _, err := setupSandboxStage(
				context.Background(), session, sb, boot, plan, image.ImageInfo{}, opts, &ui,
			); err != nil {
				t.Fatalf("setupSandboxStage: %v", err)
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
			if !reflect.DeepEqual(*got, want) {
				t.Errorf("state = %+v, want stale EnvState and newer record %+v untouched", *got, want)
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
		sessionIdentity{key: testVMKey(), agent: opencodeResolved(t)},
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

// TestEnsureImageStagePassesTheSessionBindRoot pins the run/shell path wiring:
// the image build receives the resolved session identity's bind root, so the CA
// containment check sees the /workspace tree rather than a subdirectory.
func TestEnsureImageStagePassesTheSessionBindRoot(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	var got image.BuildOptions
	orig := ensureImageHook
	ensureImageHook = func(
		_ context.Context,
		_ docker.Client,
		_ configpaths.ConfigPaths,
		_ agent.Agent,
		_ string,
		_ []byte,
		opts image.BuildOptions,
		_ image.BuildUI,
	) (image.ImageInfo, error) {
		got = opts
		return image.ImageInfo{AgentVersion: "9.9.9"}, nil
	}
	t.Cleanup(func() { ensureImageHook = orig })

	session := sessionIdentity{identity: git.Identity{BindRoot: "/the/bind/root"}}
	if _, err := ensureImageStage(
		context.Background(),
		docker.Get(),
		configpaths.Get(),
		session,
		versionDecision{buildVersion: "9.9.9"},
		options.RunOptions{},
		&termiotest.Mock{},
	); err != nil {
		t.Fatalf("ensureImageStage: %v", err)
	}
	if got.ProjectRoot != "/the/bind/root" {
		t.Errorf("ProjectRoot = %q, want the session bind root", got.ProjectRoot)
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
				got, _, _, err := resolveBuildVersion(
					context.Background(),
					docker.Get(),
					k,
					opencodeResolved(t),
					&termiotest.Mock{},
					options.RunOptions{NoRebuild: true},
				)
				if err != nil {
					t.Fatalf("resolveBuildVersion: %v", err)
				}
				if got != "1.2.3" {
					t.Fatalf("resolveBuildVersion = %q, want 1.2.3", got)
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
		existingVM: existing,
		homeVolume: "home-vol",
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
	opts := options.RunOptions{
		ServeOnly:          true,
		Worktree:           options.WorktreeSpec{Name: "wt", Base: "main"},
		DockerReadyTimeout: 7 * time.Second,
		DaemonReadyTimeout: 11 * time.Second,
		Seams: options.Seams{
			HookInteractive: func() bool { return true },
			DaemonHealth:    health,
		},
	}
	guardCalled := false
	guard := vm.ProvisionGuard(func(provision func()) {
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
	setup.GuardProvisioning(func() {})
	if !guardCalled {
		t.Error("GuardProvisioning did not call the stage guard")
	}
	if setup.Seams.HookInteractive == nil || !setup.Seams.HookInteractive() {
		t.Error("HookInteractive seam not mapped")
	}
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
		options.RunOptions{},
		reconfigPlan{bootMaxMemoryMiB: 8192},
		vm.VMBootConnected,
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
		options.RunOptions{},
		reconfigPlan{bootMaxMemoryMiB: 8192},
		vm.VMBootCreated,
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
		options.RunOptions{},
		reconfigPlan{},
		vm.VMBootConnected,
	)
	if got, want := fallback.BootMaxMemoryMiB, uint32(32*1024); got != want {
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
	if got := plain.Resizer; got != nil {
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
	if provisioned := newWith(configFiles).HomeProvisioned; provisioned {
		t.Error("HomeProvisioned reports a home no provisioning wrote")
	}
	sb := &msbtest.MockSandbox{FSValue_: msbtest.NewTestFS(nil), ShellCalls: &[]string{}, ExecCalls: &[]string{}}
	if err := reprovision.Provision(context.Background(), sb, configFiles, &termiotest.Mock{}); err != nil {
		t.Fatalf("Provision: %v", err)
	}

	provisionedSession := newWith(configFiles)
	files, provisioned := provisionedSession.LauncherHomeFiles, provisionedSession.HomeProvisioned

	want := map[string][]byte{"/home/dev/.config/opencode/opencode.jsonc": []byte(`{"share":"manual"}`)}
	if !provisioned || !reflect.DeepEqual(files, want) {
		t.Errorf("LauncherHomeFiles = %q, %v; want %q, true", files, provisioned, want)
	}
	if empty := newWith(nil); empty.LauncherHomeFiles != nil || empty.HomeProvisioned {
		t.Errorf(
			"LauncherHomeFiles = %q, %v without config files, want none",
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
		options.RunOptions{},
		reconfigPlan{bootMaxMemoryMiB: 8192},
		vm.VMBootCreated,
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
	if got := s.AppliedLimits; got != want {
		t.Errorf("AppliedLimits() = %+v, want the plan's %+v, not the configured values", got, want)
	}
	if got := s.ImageDigest; got != "sha256:runner" {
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

			plan, err := planReconfigStage(
				context.Background(), configpaths.Get(), session, image.ImageInfo{}, home, false, opts, ui,
			)
			if err != nil {
				t.Fatalf("planReconfigStage: %v", err)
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

	plan, err := planReconfigStage(
		context.Background(), configpaths.Get(), session, image.ImageInfo{}, home, false, opts, ui,
	)
	if err != nil {
		t.Fatalf("planReconfigStage: %v", err)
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

	plan, err := planReconfigStage(
		context.Background(), configpaths.Get(), session, image.ImageInfo{}, home, false, opts, ui,
	)
	if err != nil {
		t.Fatalf("planReconfigStage: %v", err)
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

	if _, err := planReconfigStage(
		context.Background(),
		configpaths.Get(),
		session,
		image.ImageInfo{},
		home,
		true,
		opts,
		ui,
	); err != nil {
		t.Fatalf("skipVM planReconfigStage: %v", err)
	}
	if selects != 0 {
		t.Fatalf("selects=%d on a skipVM prepare, want 0 (a dry run must not prompt)", selects)
	}

	// The same prepare without skipVM offers the recorded hit.
	if _, err := planReconfigStage(
		context.Background(),
		configpaths.Get(),
		session,
		image.ImageInfo{},
		home,
		false,
		opts,
		ui,
	); err != nil {
		t.Fatalf("planReconfigStage: %v", err)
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
		context.Context, docker.Client, configpaths.ConfigPaths, sessionIdentity, versionDecision, options.RunOptions, opsUI,
	) (image.ImageInfo, error)](ensureImageStage)
	assertAssignable[func(
		context.Context, sessionIdentity, msb.Sandbox, vm.VMBoot, reconfigPlan, image.ImageInfo, options.RunOptions, vm.SetUpUI,
	) (string, uint64, error)](setupSandboxStage)
	assertAssignable[func(promptUI, agent.Agent, string, string) (bool, error)](promptUpgrade)
	assertAssignable[func(
		context.Context, sessionIdentity, image.ImageInfo, preparedHome, *reconfigPlan, bool, options.RunOptions, opsUI,
	) (msb.Sandbox, vm.VMBoot, func() error, error)](ensureVMStageWithKeepAlive)
	assertAssignable[func(
		context.Context, docker.Client, sessionIdentity, options.RunOptions, promptUI,
	) (versionDecision, error)](resolveVersionStage)
	assertAssignable[func(
		context.Context, msb.Client, docker.Client, state.Key, image.ImageInfo, string, bool, options.RunOptions, homeUI,
	) (preparedHome, error)](ensureHomeStage)
	assertAssignable[func(
		context.Context, configpaths.ConfigPaths, sessionIdentity, image.ImageInfo, preparedHome, bool, options.RunOptions, homeUI,
	) (reconfigPlan, error)](planReconfigStage)
	assertAssignable[func(
		context.Context, sessionIdentity, image.ImageInfo, preparedHome, *reconfigPlan, bool, options.RunOptions, opsUI,
	) (msb.Sandbox, vm.VMBoot, error)](ensureVMStage)
	assertAssignable[func(
		context.Context, msb.Client, docker.Client, state.Key, image.ImageInfo, bool, state.Fingerprints, homeUI,
		func(context.Context, msb.Client, runtimemigration.UI) error,
	) (*volume.Manager, string, state.HomeState, error)](prepareHomeVolume)
	assertAssignable[func(
		context.Context, *volume.Manager, state.Key, options.RunOptions, image.ImageInfo, string, state.HomeState,
		*reprovision.ConfigFiles, envsecret.EnvSecrets, liveProjectVM, volume.ImageChangePolicy, promptUI,
	) (reconfigDecision, error)](resolveReconfigDecision)
	assertAssignable[func(
		context.Context, liveProjectVM, state.Key, options.RunOptions, state.HomeState, configpaths.ConfigPaths, promptUI,
	) (string, bool, string)](detectAndOfferMemoryRaise)
	assertAssignable[func(
		context.Context, msb.Client, *volume.Manager, state.Key, string, image.ImageInfo, bool, reconfigDecision, opsUI,
	) (string, error)](applyReconfigHomeAction)
	assertAssignable[func(
		state.Key, options.RunOptions, state.HomeState, configpaths.ConfigPaths, promptUI,
	) options.RunOptions](detectAndOfferDiskRaise)
	assertAssignable[func(
		context.Context, docker.Client, state.Key, agent.Resolved, promptUI, options.RunOptions,
	) (string, bool, string, error)](resolveBuildVersion)
	assertAssignable[func(options.Seams) func(context.Context, msb.Client, runtimemigration.UI) error](
		runtimeHomeMigrationOffer,
	)
	assertAssignable[func(context.Context, msb.Client, runtimemigration.UI) error](offerRuntimeHomeMigration)
}
