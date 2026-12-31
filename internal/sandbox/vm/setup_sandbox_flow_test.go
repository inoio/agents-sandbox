package vm

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/agent/agenttest"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/homeconfig"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper"
	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper/guesthelpertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// SetUpSandbox consumes the already-resolved agent capabilities from its setup
// request rather than resolving an agent name again.
func TestSetUpSandboxUsesTheThreadedResolvedAgent(t *testing.T) {
	seams := healthyOpencodeDaemon(t)
	configpathstest.WithMockConfigPaths(t)
	sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: newSetupTestFS(nil)}
	ui := termiotest.NewTestMock(t)

	if _, _, err := SetUpSandbox(
		context.Background(),
		SandboxSetup{
			Key:                testVMKey(),
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        &reprovision.ConfigFiles{},
			UI:                 &ui,
			Restart:            false,
			Boot:               VMBootConnected,
			ImageDigest:        "",
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              seams,
		},
	); err != nil {
		t.Fatalf("SetUpSandbox with a threaded resolved agent error = %v", err)
	}
}

// TestSetUpSandboxContinuesWhenProvisioningFails pins that a failed config
// write is a warning, not a setup failure, on a run that owes no boot setup
// (an ordinary connect): provisioning is non-disruptive there. A boot-scoped
// run fails instead (TestSetUpSandboxFailsBeforeTheBootHooksWhenProvisioningFails).
func TestSetUpSandboxContinuesWhenProvisioningFails(t *testing.T) {
	seams := SetupSeams{
		DaemonHealth: func(_ context.Context, _ msb.Sandbox, req guest.HTTPRequest) (string, int, error) {
			if agenttest.IsOpencode2DaemonHealthRequest(req) {
				return `{"healthy":true,"version":"test"}`, 0, nil
			}
			return "", 0, nil
		},
	}

	configpathstest.WithMockConfigPaths(t)

	ui := termiotest.NewTestMock(t)
	fs := newSetupTestFS(nil)
	fs.WriteErr = errors.New("write denied")
	sb := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: fs,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}

	cfs := &reprovision.ConfigFiles{
		HasSnippets: true, Merged: []byte(`{"model":"x"}`), MergedPath: "/home/dev/.config/opencode/opencode.jsonc",
	}
	_, outcome, err := SetUpSandbox(
		context.Background(),
		SandboxSetup{
			Key:                testVMKey(),
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        cfs,
			UI:                 &ui,
			Restart:            false,
			Boot:               VMBootConnected,
			ImageDigest:        "",
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              seams,
		},
	)
	if err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}

	if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "provision failed") {
		t.Errorf("expected a provision-failure warning, got %v", ui.WarnCalls)
	}
	if outcome.HomeProvisioned || outcome.LauncherHomeFiles != nil || outcome.UnappliedHomeFiles != nil {
		t.Errorf("outcome = %+v, want the zero outcome after a failed provisioning", outcome)
	}
}

// newSetupTestFS builds a sandbox filesystem with the guest helper installed,
// so setup tests exercise the post-preflight path.
func newSetupTestFS(files map[string][]byte) *msbtest.TestFS {
	contents := make(map[string][]byte, len(files)+1)
	maps.Copy(contents, files)
	if _, ok := contents[guest.HelperPath]; !ok {
		contents[guest.HelperPath] = []byte("helper")
	}
	return msbtest.NewTestFS(contents)
}

// TestSetUpSandboxStopsBeforeProvisioningWhenGuestHelperIsMissing pins that a
// retained pre-helper VM fails with recreation guidance before any stale path
// is removed or config is written.
func TestSetUpSandboxStopsBeforeProvisioningWhenGuestHelperIsMissing(t *testing.T) {
	seams := healthyOpencodeDaemon(t)
	configpathstest.WithMockConfigPaths(t)

	stale := "/home/dev/.config/opencode/stale.json"
	fs := msbtest.NewTestFS(map[string][]byte{stale: []byte("old")})
	sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: fs}
	ui := termiotest.NewTestMock(t)
	cfs := &reprovision.ConfigFiles{
		Remove:     []string{stale},
		HomeFiles:  map[string][]byte{"/home/dev/.config/opencode/new.json": []byte("new")},
		MergedPath: "/home/dev/.config/opencode/opencode.jsonc",
	}

	_, _, err := SetUpSandbox(
		context.Background(),
		SandboxSetup{
			Key:                testVMKey(),
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        cfs,
			UI:                 &ui,
			Restart:            false,
			Boot:               VMBootConnected,
			ImageDigest:        "",
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              seams,
		},
	)
	if !errors.Is(err, guesthelper.ErrHelperMissing) {
		t.Fatalf("SetUpSandbox error = %v, want helper-missing failure", err)
	}
	if !strings.Contains(err.Error(), "recreate the VM") {
		t.Errorf("SetUpSandbox error = %v, want recreation guidance", err)
	}
	if len(fs.Writes) != 0 || len(fs.Mkdirs) != 0 || len(fs.Removed) != 0 {
		t.Errorf("SetUpSandbox mutated state without the helper: writes %v, mkdirs %v, removed %v",
			fs.Writes, fs.Mkdirs, fs.Removed)
	}
}

// TestSetUpSandboxReportsADaemonThatCannotStart pins that an unhealthy daemon
// that cannot be started fails the setup with the start's cause.
func TestSetUpSandboxReportsADaemonThatCannotStart(t *testing.T) {
	startFailed := errors.New("daemon start failed")
	seams := SetupSeams{
		DaemonHealth: func(_ context.Context, _ msb.Sandbox, _ guest.HTTPRequest) (string, int, error) {
			return "", 0, errors.New("daemon shell failed")
		},
	}

	ui := termiotest.NewTestMock(t)
	sb := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: newSetupTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
		ExecDetachedFn: func(context.Context, string, []string, msb.JobSpec) (msb.Job, error) {
			return nil, startFailed
		},
	}

	configpathstest.WithMockConfigPaths(t)
	cfs := &reprovision.ConfigFiles{}
	_, _, err := SetUpSandbox(
		context.Background(),
		SandboxSetup{
			Key:                testVMKey(),
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        cfs,
			UI:                 &ui,
			Restart:            false,
			Boot:               VMBootConnected,
			ImageDigest:        "",
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              seams,
		},
	)
	if !errors.Is(err, startFailed) {
		t.Fatalf("SetUpSandbox error = %v, want it to wrap %v", err, startFailed)
	}
}

// TestSetUpSandboxProvisionsEachConfigKind pins that each kind of config file
// alone is enough to trigger provisioning.
func TestSetUpSandboxProvisionsEachConfigKind(t *testing.T) {
	const path = "/home/dev/.config/example"
	for _, tc := range []struct {
		name        string
		cfs         *reprovision.ConfigFiles
		provisioned func(fs *msbtest.TestFS) bool
	}{
		{
			name:        "home files",
			cfs:         &reprovision.ConfigFiles{HomeFiles: map[string][]byte{path: []byte("x")}},
			provisioned: func(fs *msbtest.TestFS) bool { return fs.Writes[path] != nil },
		},
		{
			name:        "drop-in files",
			cfs:         &reprovision.ConfigFiles{Provisioned: map[string][]byte{path: []byte("x")}},
			provisioned: func(fs *msbtest.TestFS) bool { return fs.Writes[path] != nil },
		},
		{
			name:        "mirror files",
			cfs:         &reprovision.ConfigFiles{Mirror: map[string][]byte{path: []byte("x")}},
			provisioned: func(fs *msbtest.TestFS) bool { return fs.Writes[path] != nil },
		},
		{
			name:        "stale files to remove",
			cfs:         &reprovision.ConfigFiles{Remove: []string{path}},
			provisioned: func(fs *msbtest.TestFS) bool { return slices.Contains(fs.Removed, path) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seams := healthyOpencodeDaemon(t)
			configpathstest.WithMockConfigPaths(t)
			fs := newSetupTestFS(map[string][]byte{path: []byte("old")})
			sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: fs}
			ui := termiotest.NewTestMock(t)

			if err := setUpOpencodeSandbox(t, sb, tc.cfs, &ui, VMBootConnected, seams); err != nil {
				t.Fatalf("SetUpSandbox: %v", err)
			}
			if !tc.provisioned(fs) {
				t.Errorf("config was not provisioned; writes %v, removed %v", fs.Writes, fs.Removed)
			}
		})
	}
}

// TestSetUpSandboxProvisionsThroughTheGuard pins that a guard runs the home's
// provisioning itself, so whatever it holds around it holds around the writes.
func TestSetUpSandboxProvisionsThroughTheGuard(t *testing.T) {
	const path = "/home/dev/.config/example"
	seams := healthyOpencodeDaemon(t)
	configpathstest.WithMockConfigPaths(t)
	fs := newSetupTestFS(nil)
	sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: fs}
	ui := termiotest.NewTestMock(t)
	writtenInsideTheGuard := false
	var guardedOutcome reprovision.ProvisionOutcome
	guard := func(provision func() reprovision.ProvisionOutcome) {
		guardedOutcome = provision()
		writtenInsideTheGuard = fs.Writes[path] != nil
	}

	_, outcome, err := SetUpSandbox(
		context.Background(),
		SandboxSetup{
			Key:                testVMKey(),
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        &reprovision.ConfigFiles{HomeFiles: map[string][]byte{path: []byte("x")}},
			UI:                 &ui,
			Restart:            false,
			Boot:               VMBootConnected,
			ImageDigest:        "",
			GuestCWD:           mounts.WorkspaceMountPath,
			GuardProvisioning:  guard,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              seams,
		},
	)
	if err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}
	if !writtenInsideTheGuard {
		t.Error("the home was not provisioned inside the guard")
	}
	if !outcome.HomeProvisioned || string(outcome.LauncherHomeFiles[path]) != "x" ||
		len(outcome.UnappliedHomeFiles) != 0 {
		t.Errorf("outcome = %+v, want the provisioned home with %s", outcome, path)
	}
	if diff := cmp.Diff(guardedOutcome, outcome); diff != "" {
		t.Errorf("guard outcome differs from SetUpSandbox's outcome (-guard +returned):\n%s", diff)
	}
}

// TestSetUpSandboxRecordsProvenanceOnlyOnBoot pins that the image's install
// provenance is recorded when this run booted the VM, and left alone when it
// merely connected to a running one.
func TestSetUpSandboxRecordsProvenanceOnlyOnBoot(t *testing.T) {
	for _, tc := range []struct {
		name       string
		boot       VMBoot
		wantSource string
	}{
		{name: "connected", boot: VMBootConnected, wantSource: state.AgentSourceTool},
		{name: "started", boot: VMBootStarted, wantSource: state.AgentSourceUser},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seams := healthyOpencodeDaemon(t)
			configpathstest.WithMockConfigPaths(t)
			if err := seedHomeState(testVMKey(), state.HomeState{AgentSource: state.AgentSourceTool}); err != nil {
				t.Fatalf("seed home state: %v", err)
			}
			fs := newSetupTestFS(map[string][]byte{agentSourcePath: []byte(state.AgentSourceUser + "\n")})
			sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: fs}
			ui := termiotest.NewTestMock(t)

			if err := setUpOpencodeSandbox(t, sb, &reprovision.ConfigFiles{}, &ui, tc.boot, seams); err != nil {
				t.Fatalf("SetUpSandbox: %v", err)
			}
			hs, err := state.ReadState(testVMKey())
			if err != nil {
				t.Fatalf("ReadState: %v", err)
			}
			if hs.AgentSource != tc.wantSource {
				t.Errorf("agent source = %q, want %q", hs.AgentSource, tc.wantSource)
			}
		})
	}
}

// TestSetUpSandboxStopsWhenDockerdCannotStart pins that a dockerd startup
// failure ends the setup with its cause, before the agent daemon is started.
func TestSetUpSandboxStopsWhenDockerdCannotStart(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	shellErr := errors.New("dockerd binary check failed")
	calls := &[]msbtest.MockDetachedCall{}
	sb := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          newSetupTestFS(nil),
		ShellErr:          shellErr,
		ExecDetachedCalls: calls,
	}
	ui := termiotest.NewTestMock(t)
	// An unhealthy daemon would be probed and launched if the setup went on.
	probes := 0
	seams := SetupSeams{DaemonHealth: func(context.Context, msb.Sandbox, guest.HTTPRequest) (string, int, error) {
		probes++
		return "", 1, nil
	}}

	err := setUpOpencodeSandbox(t, sb, &reprovision.ConfigFiles{}, &ui, VMBootConnected, seams)
	if !errors.Is(err, shellErr) || !strings.Contains(err.Error(), "docker startup") {
		t.Fatalf("SetUpSandbox error = %v, want the docker startup failure wrapping %v", err, shellErr)
	}
	if probes != 0 || len(*calls) != 0 {
		t.Errorf("daemon probed %d times and launched %+v, want neither after dockerd failed", probes, *calls)
	}
}

// TestSetUpSandboxReportsWhatItDoes pins the messages a user sees while the
// sandbox is set up: the expected config files, each startup hook, and a
// daemon restart.
func TestSetUpSandboxReportsWhatItDoes(t *testing.T) {
	seams := healthyOpencodeDaemon(t)
	seams.HookInteractive = func() bool { return false }
	configpathstest.WithMockConfigPaths(t)
	sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: newSetupTestFS(nil)}
	ui := termiotest.NewTestMock(t)
	cfs := &reprovision.ConfigFiles{
		Keys:  []string{"/home/dev/.config/example"},
		Hooks: []homeconfig.HookSpec{{Target: "/home/dev/.hello.sh", Source: "x", HasShebang: true}},
	}

	if err := setUpOpencodeSandbox(t, sb, cfs, &ui, VMBootStarted, seams); err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}
	if _, _, err := SetUpSandbox(
		context.Background(),
		SandboxSetup{
			Key:                testVMKey(),
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        cfs,
			UI:                 &ui,
			Restart:            true,
			Boot:               VMBootConnected,
			ImageDigest:        "",
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              seams,
		},
	); err != nil {
		t.Fatalf("SetUpSandbox (restart): %v", err)
	}

	for _, want := range []struct {
		calls   []string
		message string
	}{
		{ui.VerboseCalls, "expected config files: [/home/dev/.config/example]"},
		{ui.InfoCalls, "running startup hook /home/dev/.hello.sh (as dev, via /home/dev/.hello.sh)"},
		{ui.InfoCalls, "opencode2 serve restarting…"},
	} {
		if !slices.ContainsFunc(want.calls, func(call string) bool { return strings.Contains(call, want.message) }) {
			t.Errorf("missing message %q in %v", want.message, want.calls)
		}
	}
}

// TestSetUpSandboxProvisionsTheMergedConfig pins that the merged agent config
// from the host snippets is written to a VM whose config dir is empty, and that
// the agent starts in the workspace.
func TestSetUpSandboxProvisionsTheMergedConfig(t *testing.T) {
	setUpSandboxProvisionsConfig(t)
}

// TestSetUpSandboxStartsDaemonInsteadOfRestartingOnStartedVM pins that a
// restart decided for a VM that was running when the plan read it does not
// apply to a VM this run booted: the boot owes the VM its startup hooks,
// dockerd, and a fresh daemon start, and the restart path's forced relaunch
// would skip the health pre-check while never running either.
func TestSetUpSandboxStartsDaemonInsteadOfRestartingOnStartedVM(t *testing.T) {
	probes := 0
	seams := SetupSeams{
		DaemonHealth: func(_ context.Context, _ msb.Sandbox, req guest.HTTPRequest) (string, int, error) {
			if !agenttest.IsOpencode2DaemonHealthRequest(req) {
				return "", 0, nil
			}
			probes++
			if probes == 1 {
				return "", 1, nil // a fresh boot has no daemon yet
			}
			return `{"healthy":true,"version":"test"}`, 0, nil
		},
	}
	seams.HookInteractive = func() bool { return false }

	var shellCalls []string
	calls := &[]msbtest.MockDetachedCall{}
	// The readiness probe after a launch would make a plain "was the health
	// command ever run" check pass on the restart path too, so record whether
	// the launch followed a pre-check.
	launchedAfterPreCheck := false
	sb := &msbtest.MockSandbox{
		Name_:             "test-vm",
		FSValue_:          newSetupTestFS(nil),
		ShellCalls:        &shellCalls,
		ExecDetachedCalls: calls,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
		ExecDetachedFn: func(context.Context, string, []string, msb.JobSpec) (msb.Job, error) {
			launchedAfterPreCheck = probes > 0
			return &msbtest.MockJob{}, nil
		},
	}
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	cfs := &reprovision.ConfigFiles{
		Hooks: []homeconfig.HookSpec{{Target: "/home/dev/.hello.sh", Source: "x", HasShebang: true}},
	}

	if _, _, err := SetUpSandbox(
		context.Background(),
		SandboxSetup{
			Key:                testVMKey(),
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        cfs,
			UI:                 &ui,
			Restart:            true,
			Boot:               VMBootStarted, // the plan asked for a daemon restart
			ImageDigest:        "",
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              seams,
		},
	); err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}

	if sb.ExecStreamCmd == "" {
		t.Error("expected the startup hook to run on a VM this run booted")
	}
	if !slices.Contains(shellCalls, dockerdBinaryCheckCmd) {
		t.Errorf("dockerd presence was not checked (shell calls %v): the boot path skipped Docker startup", shellCalls)
	}
	if !launchedAfterPreCheck {
		t.Error("the daemon was launched without a health pre-check; that is the restart path's forced relaunch")
	}
	if len(*calls) != 1 {
		t.Fatalf("detached calls = %+v, want one daemon start", *calls)
	}
	if (*calls)[0].Cmd != "opencode2" {
		t.Errorf("launched %q, want the opencode2 daemon", (*calls)[0].Cmd)
	}
	if slices.ContainsFunc(ui.InfoCalls, func(call string) bool { return strings.Contains(call, "serve restarting") }) {
		t.Errorf("a VM this run booted reported a daemon restart: %v", ui.InfoCalls)
	}
}

func TestSetUpSandboxRestartsDaemonsOnReuseDecision(t *testing.T) {
	seams := SetupSeams{
		DaemonHealth: func(_ context.Context, _ msb.Sandbox, _ guest.HTTPRequest) (string, int, error) {
			return `{"healthy":true,"version":"x"}`, 0, nil
		},
	}

	var shellCalls []string
	calls := &[]msbtest.MockDetachedCall{}
	fs := newSetupTestFS(nil)
	sb := &msbtest.MockSandbox{
		Name_:             "test-vm",
		FSValue_:          fs,
		ShellCalls:        &shellCalls,
		ExecDetachedCalls: calls,
	}
	ui := termiotest.NewTestMock(t)

	configpathstest.WithMockConfigPaths(t)

	// SetUpSandbox's signature is
	//   (ctx, k, sb, opts, seams, cfs, ui, restart, boot, imageDigest, guestCWD).
	// Pass restart=true on a VM that was already running: the daemon runs on
	// stale provisioned config, so only it is restarted.
	cfs, err := reprovision.LoadConfigFilesForHost(
		opencodeResolved(t),
		"",
		t.TempDir(),
		reprovision.VMHomeDir,
		&ui,
		true,
	)
	if err != nil {
		t.Fatalf("LoadConfigFiles: %v", err)
	}
	target, _, err := SetUpSandbox(
		context.Background(),
		SandboxSetup{
			Key:                testVMKey(),
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        cfs,
			UI:                 &ui,
			Restart:            true,
			Boot:               VMBootConnected,
			ImageDigest:        "",
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              seams,
		},
	)
	if err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}
	if target == "" {
		t.Error("expected a resolved target")
	}
	if len(*calls) != 1 {
		t.Errorf("expected opencode2 serve restart on restartDaemons=true, got %+v", *calls)
	}
	assertDetachedHelperLaunch(t, *calls, "opencode2")
	// Only the daemon is restarted: the boot guard already keeps startup hooks
	// off a connected VM (TestSetUpSandboxRunsHooksOnlyOnBoot), while a restart
	// branch that fell through to the boot path would start Docker here.
	if slices.Contains(shellCalls, dockerdBinaryCheckCmd) {
		t.Errorf("Docker startup was attempted on the daemon restart path (shell calls %v)", shellCalls)
	}
}

// TestSetUpSandboxReportsARestartPathResolveFailure pins that the restart path
// returns ResolveTarget's error together with the provisioning outcome.
func TestSetUpSandboxReportsARestartPathResolveFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	fs := newSetupTestFS(nil)
	worktreeAgent := &recordingWorktreeAgent{badProject: true}
	sb := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: fs,
		ExecOut: map[string]msb.ShellResult{
			guesthelpertest.ExecKey(recordingResolveRequest): guesthelpertest.IncludedResponse(200, `{}`),
		},
	}

	target, outcome, err := SetUpSandbox(
		context.Background(),
		SandboxSetup{
			Key:         testVMKey(),
			Sandbox:     sb,
			Agent:       agent.Resolve(worktreeAgent),
			ConfigFiles: &reprovision.ConfigFiles{},
			UI:          &ui,
			Restart:     true,
			Boot:        VMBootConnected,
			GuestCWD:    mounts.WorkspaceMountPath,
			Worktree:    options.WorktreeSpec{Name: "feat-x"},
			Seams:       SetupSeams{ProjectVMLock: noProjectVMLock},
		},
	)

	if err == nil || !strings.Contains(err.Error(), `worktree "feat-x"`) {
		t.Errorf("SetUpSandbox error = %v, want the resolve failure", err)
	}
	if target != "" {
		t.Errorf("SetUpSandbox target = %q, want empty on a resolve failure", target)
	}
	if !outcome.HomeProvisioned {
		t.Error("SetUpSandbox lost the provisioning outcome on a resolve failure")
	}
}

// TestSetUpSandboxSkipsRestartOnProvisionError verifies that when a daemon
// restart is warranted (restart=true) but provisioning the updated config
// fails, the running daemon is preserved: restartDaemons is not called and no
// daemon commands are issued, but a target is still returned.
func TestSetUpSandboxSkipsRestartOnProvisionError(t *testing.T) {
	var commands []string
	seams := SetupSeams{
		DaemonHealth: func(_ context.Context, _ msb.Sandbox, req guest.HTTPRequest) (string, int, error) {
			commands = append(commands, req.URL)
			if agenttest.IsOpencode2DaemonHealthRequest(req) {
				return `{"healthy":true,"version":"x"}`, 0, nil
			}
			return "", 0, nil
		},
	}

	configpathstest.WithMockConfigPaths(t)

	ui := termiotest.NewTestMock(t)
	fs := newSetupTestFS(nil)
	fs.WriteErr = errors.New("write denied")
	sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: fs}

	cfs := &reprovision.ConfigFiles{
		HasSnippets: true, Merged: []byte(`{"model":"x"}`), MergedPath: "/home/dev/.config/opencode/opencode.jsonc",
	}
	target, _, err := SetUpSandbox(
		context.Background(),
		SandboxSetup{
			Key:                testVMKey(),
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        cfs,
			UI:                 &ui,
			Restart:            true,
			Boot:               VMBootConnected,
			ImageDigest:        "",
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              seams,
		},
	)
	if err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}
	if target == "" {
		t.Error("expected a resolved target even when provisioning failed")
	}

	joined := strings.Join(commands, "\n")
	if len(commands) > 0 {
		t.Errorf("expected no daemon commands on provision failure (daemon preserved), got %q", joined)
	}
	if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "provision failed") {
		t.Errorf("expected a provision-failure warning, got %v", ui.WarnCalls)
	}
}

// TestSetUpSandboxBootsDespiteARestartPlan pins the booted arm of the restart
// guard: a restart decided for a VM that was running when the plan read it
// does not short-circuit a VM this run booted. The boot still runs its startup
// hooks, starts dockerd, and takes the non-forced daemon start.
func TestSetUpSandboxBootsDespiteARestartPlan(t *testing.T) {
	healthProbes := 0
	seams := SetupSeams{
		DaemonHealth: func(_ context.Context, _ msb.Sandbox, req guest.HTTPRequest) (string, int, error) {
			if !agenttest.IsOpencode2DaemonHealthRequest(req) {
				return "", 0, nil
			}
			healthProbes++
			return `{"healthy":true,"version":"x"}`, 0, nil
		},
	}
	seams.HookInteractive = func() bool { return false }

	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	fs := newSetupTestFS(nil)
	var shellCalls []string
	sb := &msbtest.MockSandbox{
		Name_:      "vm",
		FSValue_:   fs,
		ShellCalls: &shellCalls,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}

	cfs := &reprovision.ConfigFiles{
		Hooks:       []homeconfig.HookSpec{{Target: "/home/dev/.hello.sh", Source: "x", HasShebang: true}},
		HasSnippets: true, Merged: []byte(`{"model":"x"}`), MergedPath: "/home/dev/.config/opencode/opencode.jsonc",
	}
	if _, _, err := SetUpSandbox(
		context.Background(),
		SandboxSetup{
			Key:                testVMKey(),
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        cfs,
			UI:                 &ui,
			Restart:            true,
			Boot:               VMBootStarted, // the plan asked for a daemon restart
			ImageDigest:        "",
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              seams,
		},
	); err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}

	if sb.ExecStreamCmd == "" {
		t.Error("the startup hook did not run: the restart branch returned before the boot path")
	}
	if !slices.Contains(shellCalls, dockerdBinaryCheckCmd) {
		t.Errorf("dockerd presence was not checked (shell calls %v): the boot path was skipped", shellCalls)
	}
	if healthProbes == 0 {
		t.Error("the daemon health was never probed: the boot path's non-forced daemon start was skipped")
	}
	if slices.ContainsFunc(ui.InfoCalls, func(call string) bool { return strings.Contains(call, "serve restarting") }) {
		t.Errorf("a VM this run booted reported a daemon restart: %v", ui.InfoCalls)
	}
}

func TestSetUpSandboxProvisionsUpdatedConfigOnKeep(t *testing.T) {
	seams := healthyOpencodeDaemon(t)

	// The VM already contains an OLD opencode.json (content differs from desired).
	// This simulates attaching to a running VM and choosing "keep": no daemon
	// restart, but the updated config must still be provisioned so the next
	// daemon start picks it up.
	ocPath := opencodeMergedConfigPath
	fs := newSetupTestFS(map[string][]byte{
		ocPath: []byte(`{"model":"old"}`),
	})
	sb := &msbtest.MockSandbox{Name_: "test-vm", FSValue_: fs}

	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	snippet := filepath.Join(
		configpathstest.CreateDir(filepath.Join(cp.UserConfigDir(), opencodeAgent(t).ConfigDirName())),
		"opencode-x.json5",
	)
	if err := os.MkdirAll(filepath.Dir(snippet), 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WritePath(t, snippet, `{"model":"new"}`)

	ui := &termiotest.Mock{}
	cfs, err := reprovision.LoadConfigFilesForHost(
		opencodeResolved(t),
		"",
		t.TempDir(),
		reprovision.VMHomeDir,
		ui,
		true,
	)
	if err != nil {
		t.Fatalf("LoadConfigFiles: %v", err)
	}
	_, _, err = SetUpSandbox(
		context.Background(),
		SandboxSetup{
			Key:                testVMKey(),
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        cfs,
			UI:                 ui,
			Restart:            false,
			Boot:               VMBootStarted, // restart=false (user chose "keep")
			ImageDigest:        "",
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              seams,
		},
	)
	if err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}

	wrote := fs.Writes != nil && fs.Writes[ocPath] != nil
	if !wrote {
		t.Error("expected updated opencode.json to be provisioned even when daemon restart is deferred (keep)")
	}
}

// TestSetUpSandboxRunsHooksOnlyOnBoot verifies that startup hooks run only
// when the VM transitioned to running this run (started/created), and are
// skipped when the VM was already running and merely connected to.
func TestSetUpSandboxRunsHooksOnlyOnBoot(t *testing.T) {
	seams := healthyOpencodeDaemon(t)
	seams.HookInteractive = func() bool { return false }

	fs := newSetupTestFS(nil)
	sb := &msbtest.MockSandbox{Name_: "test-vm", FSValue_: fs}
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	cfs := &reprovision.ConfigFiles{
		Hooks: []homeconfig.HookSpec{
			{Target: "/home/dev/.hello.sh", Source: "x", HasShebang: true},
		},
	}

	for _, tc := range []struct {
		name   string
		boot   VMBoot
		expect bool
	}{
		{"connected VM skips hooks", VMBootConnected, false},
		{"started VM runs hooks", VMBootStarted, true},
		{"created VM runs hooks", VMBootCreated, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sb.ExecStreamCmd = ""
			sb.ExecStreamUser = ""
			_, _, err := SetUpSandbox(
				context.Background(),
				SandboxSetup{
					Key:                testVMKey(),
					Sandbox:            sb,
					Agent:              opencodeResolved(t),
					ConfigFiles:        cfs,
					UI:                 ui,
					Restart:            false,
					Boot:               tc.boot,
					ImageDigest:        "",
					GuestCWD:           mounts.WorkspaceMountPath,
					DockerReadyTimeout: testReadinessTimeout,
					DaemonReadyTimeout: testReadinessTimeout,
					Seams:              seams,
				},
			)
			if err != nil {
				t.Fatalf("SetUpSandbox: %v", err)
			}
			ran := sb.ExecStreamCmd != ""
			if ran != tc.expect {
				t.Errorf("hook ran = %v, want %v", ran, tc.expect)
			}
			if sb.AttachCmd != "" {
				t.Errorf("hook attached %q, want the non-interactive streaming exec", sb.AttachCmd)
			}
		})
	}
}

// A run that executes the boot hooks writes their scripts again, whatever a
// record on the VM's /tmp says: an interrupted setup left it, or the agent did.
func TestSetUpSandboxWritesHookScriptsWheneverItRunsBootHooks(t *testing.T) {
	const script = "/home/dev/.hello.sh"
	for name, tc := range map[string]struct {
		boot    VMBoot
		pending LiveModifyPending
		writes  bool
	}{
		"connected VM keeps the file": {boot: VMBootConnected},
		"started VM":                  {boot: VMBootStarted, writes: true},
		"pending mount record": {
			boot:    VMBootConnected,
			pending: ownedPendingLiveModify(LiveModifyMounts, "mount-token", func() error { return nil }),
			writes:  true,
		},
		"created VM with a superseded mount record": {
			boot: VMBootCreated,
			pending: LiveModifyPending{
				Kind:       LiveModifyMounts,
				Token:      "mount-token",
				StillOwner: func() (bool, error) { return false, nil },
			},
			writes: true,
		},
		"superseded mount record": {
			boot: VMBootConnected,
			pending: LiveModifyPending{
				Kind:       LiveModifyMounts,
				Token:      "mount-token",
				StillOwner: func() (bool, error) { return false, nil },
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			seams := healthyOpencodeDaemon(t)
			seams.HookInteractive = func() bool { return false }
			configpathstest.WithMockConfigPaths(t)
			fs := newSetupTestFS(map[string][]byte{"/tmp/agents-sandbox-home-files.json": []byte("{}")})
			ui := &termiotest.Mock{}

			if _, _, err := SetUpSandbox(context.Background(), SandboxSetup{
				Key:     testVMKey(),
				Sandbox: &msbtest.MockSandbox{Name_: "vm", FSValue_: fs},
				Agent:   opencodeResolved(t),
				ConfigFiles: &reprovision.ConfigFiles{
					HomeFiles: map[string][]byte{script: []byte("#!/bin/sh")},
					Hooks:     []homeconfig.HookSpec{{Target: script, Source: "x", HasShebang: true}},
				},
				UI:                 ui,
				Boot:               tc.boot,
				Pending:            tc.pending,
				GuestCWD:           mounts.WorkspaceMountPath,
				DockerReadyTimeout: testReadinessTimeout,
				DaemonReadyTimeout: testReadinessTimeout,
				Seams:              seams,
			}); err != nil {
				t.Fatalf("SetUpSandbox: %v", err)
			}

			if _, wrote := fs.Writes[script]; wrote != tc.writes {
				t.Errorf("wrote the hook script = %v, want %v", wrote, tc.writes)
			}
		})
	}
}

type removeFailingFS struct{ *msbtest.TestFS }

var errRemoveBoom = errors.New("remove boom")

func (removeFailingFS) Remove(context.Context, string) error { return errRemoveBoom }

// Provisioning over a record that cannot be removed would skip the hook scripts.
func TestSetUpSandboxFailsWhenItCannotForgetTheWrittenHomeFiles(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	fs := newSetupTestFS(map[string][]byte{"/tmp/agents-sandbox-home-files.json": []byte("{}")})
	ui := &termiotest.Mock{}

	_, _, err := SetUpSandbox(context.Background(), SandboxSetup{
		Key:         testVMKey(),
		Sandbox:     &msbtest.MockSandbox{Name_: "vm", FSValue_: removeFailingFS{fs}},
		Agent:       opencodeResolved(t),
		ConfigFiles: &reprovision.ConfigFiles{HomeFiles: map[string][]byte{"/home/dev/.a": []byte("a")}},
		UI:          ui,
		Boot:        VMBootStarted,
		GuestCWD:    mounts.WorkspaceMountPath,
		Seams:       healthyOpencodeDaemon(t),
	})

	if !errors.Is(err, errRemoveBoom) {
		t.Errorf("SetUpSandbox error = %v, want the failed removal", err)
	}
	if len(fs.Writes) != 0 {
		t.Errorf("writes = %q, want none", fs.Writes)
	}
}

// TestSetUpSandboxRunsHooksNonInteractivelyUnderServeOnly pins that serve-only
// opts out of interactive hooks: its stdin is owned by the stop watcher, so a
// prompt could not reach a reader and the hook must run without input.
func TestSetUpSandboxRunsHooksNonInteractivelyUnderServeOnly(t *testing.T) {
	seams := healthyOpencodeDaemon(t)
	seams.HookInteractive = func() bool { return true }

	fs := newSetupTestFS(nil)
	sb := &msbtest.MockSandbox{Name_: "test-vm", FSValue_: fs}
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	cfs := &reprovision.ConfigFiles{
		Hooks: []homeconfig.HookSpec{
			{Target: "/home/dev/.hello.sh", Source: "x", HasShebang: true},
		},
	}

	if _, _, err := SetUpSandbox(
		context.Background(),
		SandboxSetup{
			Key:                testVMKey(),
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        cfs,
			UI:                 ui,
			Restart:            false,
			Boot:               VMBootStarted,
			ImageDigest:        "",
			GuestCWD:           mounts.WorkspaceMountPath,
			ServeOnly:          true,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              seams,
		},
	); err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}
	if sb.ExecStreamCmd == "" {
		t.Errorf("serve-only hook did not stream; AttachCmd = %q", sb.AttachCmd)
	}
	if sb.AttachCmd != "" {
		t.Errorf("serve-only hook attached %q, want the non-interactive streaming exec", sb.AttachCmd)
	}
}

// TestSetUpSandboxAbortsTheRunOnInterruptedHook pins that an interrupt during an
// interactive hook stops the run with the SIGINT exit code, rather than
// proceeding to dockerd, the daemon and the attach after the user cancelled a
// prerequisite.
func TestSetUpSandboxAbortsTheRunOnInterruptedHook(t *testing.T) {
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, os.Interrupt)
	defer signal.Stop(guard)

	var bootLockHeld, bootLockHeldDuringHook atomic.Bool
	seams := healthyOpencodeDaemon(t)
	seams.HookInteractive = func() bool { return true }
	seams.BootSetupLock = func(context.Context, options.ProjectVMKey, func()) (func(), error) {
		bootLockHeld.Store(true)
		return func() { bootLockHeld.Store(false) }, nil
	}
	configpathstest.WithMockConfigPaths(t)
	sb := &msbtest.MockSandbox{
		Name_:    "test-vm",
		FSValue_: newSetupTestFS(nil),
		AttachFn: func(ctx context.Context) (int, error) {
			bootLockHeldDuringHook.Store(bootLockHeld.Load())
			//testenv:allow sends SIGINT to this process to exercise the signal scope
			if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
				return 0, err
			}
			select {
			case <-ctx.Done():
				return 0, nil
			case <-time.After(5 * time.Second):
				// A missing signal handler would otherwise hang the test; fail
				// the assertions below instead.
				return 0, errors.New("SIGINT did not cancel the attach")
			}
		},
	}
	ui := &termiotest.Mock{}
	cfs := &reprovision.ConfigFiles{
		Hooks: []homeconfig.HookSpec{
			{Target: "/home/dev/.hello.sh", Source: "x", HasShebang: true},
		},
	}

	_, _, err := SetUpSandbox(
		context.Background(),
		SandboxSetup{
			Key:                testVMKey(),
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        cfs,
			UI:                 ui,
			Restart:            false,
			Boot:               VMBootStarted,
			ImageDigest:        "",
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              seams,
		},
	)
	var exitErr *ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("SetUpSandbox error = %v, want an *ExitError", err)
	}
	if exitErr.Code != 130 {
		t.Errorf("exit code = %d, want 130", exitErr.Code)
	}
	if !bootLockHeldDuringHook.Load() {
		t.Error("the boot-setup lock was not held while the hook ran")
	}
	if bootLockHeld.Load() {
		t.Error("the boot-setup lock is still held after the interrupted hook aborted the run")
	}
}

// attachInterruptedBySIGINT returns an Attach callback that counts its call and
// cancels the attach with SIGINT, so a flow test can exercise the interactive
// hook interrupt path.
func attachInterruptedBySIGINT(t *testing.T, onAttach func()) func(context.Context) (int, error) {
	t.Helper()
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, os.Interrupt)
	t.Cleanup(func() { signal.Stop(guard) })
	return func(ctx context.Context) (int, error) {
		if onAttach != nil {
			onAttach()
		}
		//testenv:allow sends SIGINT to this process to exercise the signal scope
		if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
			return 0, err
		}
		select {
		case <-ctx.Done():
			return 0, nil
		case <-time.After(5 * time.Second):
			return 0, errors.New("SIGINT did not cancel the attach")
		}
	}
}

// TestSetUpSandboxAbortsTheRunOnInterruptedDockerHook pins that an interrupt
// during an interactive docker-phase hook stops the run with the SIGINT exit
// code before daemon startup and any ready hook.
func TestSetUpSandboxAbortsTheRunOnInterruptedDockerHook(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	seams := healthyOpencodeDaemon(t)
	seams.HookInteractive = func() bool { return true }
	attaches := 0
	sb := &msbtest.MockSandbox{
		Name_:    "test-vm",
		FSValue_: newSetupTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
		AttachFn: attachInterruptedBySIGINT(t, func() { attaches++ }),
	}
	ui := termiotest.NewTestMock(t)
	cfs := &reprovision.ConfigFiles{Hooks: []homeconfig.HookSpec{
		{Target: "/home/dev/.docker-first.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseDocker},
		{Target: "/home/dev/.docker-second.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseDocker},
		{Target: "/home/dev/.ready.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseReady},
	}}

	err := setUpOpencodeSandbox(t, sb, cfs, &ui, VMBootStarted, seams)
	var exitErr *ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("SetUpSandbox error = %v, want an *ExitError", err)
	}
	if exitErr.Code != 130 {
		t.Errorf("exit code = %d, want 130", exitErr.Code)
	}
	if attaches != 1 {
		t.Errorf("attaches = %d, want only the interrupted docker hook to attach", attaches)
	}
}

// TestSetUpSandboxAbortsTheRunOnInterruptedReadyHook pins that an interrupt
// during an interactive ready-phase hook stops the run with the SIGINT exit
// code instead of resolving the target.
func TestSetUpSandboxAbortsTheRunOnInterruptedReadyHook(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	seams := healthyOpencodeDaemon(t)
	seams.HookInteractive = func() bool { return true }
	attaches := 0
	sb := &msbtest.MockSandbox{
		Name_:    "test-vm",
		FSValue_: newSetupTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
		AttachFn: attachInterruptedBySIGINT(t, func() { attaches++ }),
	}
	ui := termiotest.NewTestMock(t)
	cfs := &reprovision.ConfigFiles{Hooks: []homeconfig.HookSpec{
		{Target: "/home/dev/.ready-first.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseReady},
		{Target: "/home/dev/.ready-second.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseReady},
	}}

	err := setUpOpencodeSandbox(t, sb, cfs, &ui, VMBootStarted, seams)
	var exitErr *ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("SetUpSandbox error = %v, want an *ExitError", err)
	}
	if exitErr.Code != 130 {
		t.Errorf("exit code = %d, want 130", exitErr.Code)
	}
	if attaches != 1 {
		t.Errorf("attaches = %d, want only the interrupted ready hook to attach", attaches)
	}
}

func TestSetUpSandboxReturnsGuestCWD(t *testing.T) {
	seams := healthyOpencodeDaemon(t)

	fs := newSetupTestFS(nil)
	sb := &msbtest.MockSandbox{Name_: "test-vm", FSValue_: fs}
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	snippet := filepath.Join(
		configpathstest.CreateDir(filepath.Join(cp.UserConfigDir(), opencodeAgent(t).ConfigDirName())),
		"opencode-x.json5",
	)
	testutil.WritePath(t, snippet, `{"model":"x"}`)

	ui := &termiotest.Mock{}
	cfs, err := reprovision.LoadConfigFilesForHost(
		opencodeResolved(t),
		"",
		t.TempDir(),
		reprovision.VMHomeDir,
		ui,
		true,
	)
	if err != nil {
		t.Fatalf("LoadConfigFiles: %v", err)
	}
	target, _, err := SetUpSandbox(
		context.Background(),
		SandboxSetup{
			Key:                testVMKey(),
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        cfs,
			UI:                 ui,
			Restart:            false,
			Boot:               VMBootStarted,
			ImageDigest:        "",
			GuestCWD:           "/workspace/sub",
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              seams,
		},
	)
	if err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}
	if target != "/workspace/sub" {
		t.Errorf("target = %q, want %q", target, "/workspace/sub")
	}
}

// healthyOpencodeDaemon returns SetupSeams whose daemon health probe answers
// healthy, so SetUpSandbox finds the opencode daemon running and starts nothing.
func healthyOpencodeDaemon(t *testing.T) SetupSeams {
	t.Helper()
	return SetupSeams{
		DaemonHealth: func(_ context.Context, _ msb.Sandbox, req guest.HTTPRequest) (string, int, error) {
			if agenttest.IsOpencode2DaemonHealthRequest(req) {
				return `{"healthy":true,"version":"test"}`, 0, nil
			}
			return "", 0, nil
		},
	}
}

func setUpOpencodeSandbox(
	t *testing.T,
	sb msb.Sandbox,
	cfs *reprovision.ConfigFiles,
	ui termio.UI,
	boot VMBoot,
	seams SetupSeams,
) error {
	t.Helper()
	_, _, err := SetUpSandbox(
		context.Background(),
		SandboxSetup{
			Key:                testVMKey(),
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        cfs,
			UI:                 ui,
			Restart:            false,
			Boot:               boot,
			ImageDigest:        "",
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              seams,
		},
	)
	return err
}

// opencodeMergedConfigPath is where the merged opencode config lands in the
// sandbox home (reprovision exposes it as ConfigFiles.MergedPath).
const opencodeMergedConfigPath = "/home/dev/.config/opencode/opencode.jsonc"

func setUpSandboxProvisionsConfig(t *testing.T) {
	t.Helper()
	seams := healthyOpencodeDaemon(t)

	fs := newSetupTestFS(nil) // empty FS simulates a VM with empty config dir
	sb := &msbtest.MockSandbox{Name_: "test-vm", FSValue_: fs}
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	snippet := filepath.Join(
		configpathstest.CreateDir(filepath.Join(cp.UserConfigDir(), opencodeAgent(t).ConfigDirName())),
		"opencode-x.json5",
	)
	if err := os.MkdirAll(filepath.Dir(snippet), 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WritePath(t, snippet, `{"model":"x"}`)

	ui := &termiotest.Mock{}
	cfs, err := reprovision.LoadConfigFilesForHost(
		opencodeResolved(t),
		"",
		t.TempDir(),
		reprovision.VMHomeDir,
		ui,
		true,
	)
	if err != nil {
		t.Fatalf("LoadConfigFiles: %v", err)
	}
	target, _, err := SetUpSandbox(
		context.Background(),
		SandboxSetup{
			Key:                testVMKey(),
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        cfs,
			UI:                 ui,
			Restart:            false,
			Boot:               VMBootStarted,
			ImageDigest:        "",
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              seams,
		},
	)
	if err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}
	if target != defaultTargetDir {
		t.Errorf("target = %q, want %q", target, defaultTargetDir)
	}

	wroteConfig := fs.Writes != nil &&
		fs.Writes[opencodeMergedConfigPath] != nil
	if !wroteConfig {
		t.Error("expected the merged config to be provisioned, but it was never written")
	}
}

// TestSetUpSandboxShowsTheSnippetTipOnlyOnANewProjectVM pins #782: the tip
// naming where agent settings go appears on the run that creates the VM, not on
// every run.
func TestSetUpSandboxShowsTheSnippetTipOnlyOnANewProjectVM(t *testing.T) {
	for boot, wantTip := range map[VMBoot]bool{VMBootCreated: true, VMBootStarted: false, VMBootConnected: false} {
		configpathstest.WithMockConfigPaths(t)
		ui := termiotest.NewTestMock(t)
		sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: newSetupTestFS(nil), ShellCalls: &[]string{}}
		cfs := &reprovision.ConfigFiles{SuggestedSnippetDir: "~/.config/agents-sandbox/opencode2"}

		if _, _, err := SetUpSandbox(
			context.Background(),
			SandboxSetup{
				Key:                testVMKey(),
				Sandbox:            sb,
				Agent:              opencodeResolved(t),
				ConfigFiles:        cfs,
				UI:                 &ui,
				Restart:            false,
				Boot:               boot,
				ImageDigest:        "",
				GuestCWD:           mounts.WorkspaceMountPath,
				DockerReadyTimeout: testReadinessTimeout,
				DaemonReadyTimeout: testReadinessTimeout,
				Seams:              healthyOpencodeDaemon(t),
			},
		); err != nil {
			t.Fatalf("boot %v: SetUpSandbox: %v", boot, err)
		}

		gotTip := strings.Contains(strings.Join(ui.InfoCalls, "\n"), "~/.config/agents-sandbox/opencode2")
		if gotTip != wantTip {
			t.Errorf("boot %v: tip shown = %v, want %v (info: %v)", boot, gotTip, wantTip, ui.InfoCalls)
		}
	}
}

func TestSetUpSandboxShowsNoSnippetTipOnceAConfigDirExists(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: newSetupTestFS(nil), ShellCalls: &[]string{}}

	if _, _, err := SetUpSandbox(
		context.Background(),
		SandboxSetup{
			Key:                testVMKey(),
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        &reprovision.ConfigFiles{},
			UI:                 &ui,
			Restart:            false,
			Boot:               VMBootCreated,
			ImageDigest:        "",
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              healthyOpencodeDaemon(t),
		},
	); err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}

	if strings.Contains(strings.Join(ui.InfoCalls, "\n"), "Tip:") {
		t.Errorf("info = %v, want no tip when the agent already has a config dir", ui.InfoCalls)
	}
}

// TestSetUpSandboxInPlaceRestartCompletesPendingEnvOnlyOnSuccess pins the
// in-place env restart path: the completion callback commits and clears the
// pending record only after provisioning and the daemon restart succeed.
func TestSetUpSandboxInPlaceRestartCompletesPendingEnvOnlyOnSuccess(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := testVMKey()
		sb := &msbtest.MockSandbox{
			Name_:             "vm",
			FSValue_:          newSetupTestFS(nil),
			ExecDetachedCalls: &[]msbtest.MockDetachedCall{},
		}
		ui := termiotest.NewTestMock(t)
		completions := 0
		pending := ownedPendingLiveModify(LiveModifyEnv, "env-token", func() error {
			completions++
			return nil
		})
		if _, _, err := SetUpSandbox(
			context.Background(),
			SandboxSetup{
				Key:                k,
				Sandbox:            sb,
				Agent:              opencodeResolved(t),
				ConfigFiles:        &reprovision.ConfigFiles{},
				UI:                 &ui,
				Restart:            true,
				Boot:               VMBootConnected,
				Pending:            pending,
				ImageDigest:        "",
				GuestCWD:           mounts.WorkspaceMountPath,
				DockerReadyTimeout: testReadinessTimeout,
				DaemonReadyTimeout: testReadinessTimeout,
				Seams:              healthyOpencodeDaemon(t),
			},
		); err != nil {
			t.Fatalf("SetUpSandbox: %v", err)
		}
		if completions != 1 {
			t.Errorf("pending completion calls = %d, want 1 after successful restart", completions)
		}
	})

	t.Run("daemon restart failure", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		seams := SetupSeams{
			DaemonHealth: func(_ context.Context, _ msb.Sandbox, _ guest.HTTPRequest) (string, int, error) {
				return "", 1, nil
			},
		}
		sb := &msbtest.MockSandbox{
			Name_:    "vm",
			FSValue_: newSetupTestFS(nil),
			ExecDetachedFn: func(context.Context, string, []string, msb.JobSpec) (msb.Job, error) {
				return nil, errors.New("launch failed")
			},
		}
		ui := termiotest.NewTestMock(t)
		completions := 0
		pending := ownedPendingLiveModify(LiveModifyEnv, "env-token", func() error {
			completions++
			return nil
		})
		if _, _, err := SetUpSandbox(
			context.Background(),
			SandboxSetup{
				Key:                testVMKey(),
				Sandbox:            sb,
				Agent:              opencodeResolved(t),
				ConfigFiles:        &reprovision.ConfigFiles{},
				UI:                 &ui,
				Restart:            true,
				Boot:               VMBootConnected,
				Pending:            pending,
				ImageDigest:        "",
				GuestCWD:           mounts.WorkspaceMountPath,
				DockerReadyTimeout: testReadinessTimeout,
				DaemonReadyTimeout: testReadinessTimeout,
				Seams:              seams,
			},
		); err != nil {
			t.Fatalf("SetUpSandbox: %v", err)
		}
		if completions != 0 {
			t.Errorf("pending completion calls = %d, want none after a failed restart", completions)
		}
	})

	t.Run("provisioning failure", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		fs := newSetupTestFS(nil)
		fs.WriteErr = errors.New("write denied")
		sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: fs}
		ui := termiotest.NewTestMock(t)
		completions := 0
		pending := ownedPendingLiveModify(LiveModifyEnv, "env-token", func() error {
			completions++
			return nil
		})
		cfs := &reprovision.ConfigFiles{
			HasSnippets: true, Merged: []byte(`{"model":"x"}`), MergedPath: opencodeMergedConfigPath,
		}
		if _, _, err := SetUpSandbox(
			context.Background(),
			SandboxSetup{
				Key:                testVMKey(),
				Sandbox:            sb,
				Agent:              opencodeResolved(t),
				ConfigFiles:        cfs,
				UI:                 &ui,
				Restart:            true,
				Boot:               VMBootConnected,
				Pending:            pending,
				ImageDigest:        "",
				GuestCWD:           mounts.WorkspaceMountPath,
				DockerReadyTimeout: testReadinessTimeout,
				DaemonReadyTimeout: testReadinessTimeout,
				Seams:              healthyOpencodeDaemon(t),
			},
		); err != nil {
			t.Fatalf("SetUpSandbox: %v", err)
		}
		if completions != 0 {
			t.Errorf("pending completion calls = %d, want none after provisioning failed", completions)
		}
	})
}

// TestSetUpSandboxPendingMountRecordOnConnectedVMRunsBootSetupAndCompletes
// pins that a connected launch carrying a pending mount record runs the
// boot-scoped setup (startup hooks, dockerd, daemon) and commits only after it
// succeeds, even when restart was also requested.
func TestSetUpSandboxPendingMountRecordOnConnectedVMRunsBootSetupAndCompletes(t *testing.T) {
	seams := healthyOpencodeDaemon(t)
	seams.HookInteractive = func() bool { return false }
	configpathstest.WithMockConfigPaths(t)
	var shellCalls []string
	daemonCalls := &[]msbtest.MockDetachedCall{}
	sb := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          newSetupTestFS(nil),
		ShellCalls:        &shellCalls,
		ExecDetachedCalls: daemonCalls,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	ui := termiotest.NewTestMock(t)
	cfs := &reprovision.ConfigFiles{
		Hooks: []homeconfig.HookSpec{{Target: "/home/dev/.hello.sh", Source: "x", HasShebang: true}},
	}
	completions := 0
	pending := ownedPendingLiveModify(LiveModifyMounts, "mount-token", func() error {
		completions++
		return nil
	})
	if _, _, err := SetUpSandbox(
		context.Background(),
		SandboxSetup{
			Key:                testVMKey(),
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        cfs,
			UI:                 &ui,
			Restart:            true,
			Boot:               VMBootConnected,
			Pending:            pending,
			ImageDigest:        "",
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              seams,
		},
	); err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}
	if sb.ExecStreamCmd == "" {
		t.Error("startup hook did not run for a connected VM with a pending mount record")
	}
	if !slices.Contains(shellCalls, dockerdBinaryCheckCmd) {
		t.Errorf("dockerd was not checked for a pending mount record (shell calls %v)", shellCalls)
	}
	if !slices.ContainsFunc(
		ui.InfoCalls,
		func(call string) bool { return strings.Contains(call, "serve restarting") },
	) {
		t.Errorf("requested daemon restart was not applied during boot-scoped setup: %v", ui.InfoCalls)
	}
	if len(*daemonCalls) != 1 {
		t.Errorf("daemon launches = %d, want one forced restart", len(*daemonCalls))
	}
	if completions != 1 {
		t.Errorf("pending completion calls = %d, want 1 after boot setup succeeded", completions)
	}
}

// TestSetUpSandboxPendingMountProvisionFailureLeavesTheRecordForTheNextLaunch
// pins that on a connected VM with a pending mount record a failed provisioning
// aborts setup before the boot pipeline, so no daemon restart, engine check, or
// hook runs, and the pending record stays set: the next launch resumes it and
// reruns the boot-scoped setup.
func TestSetUpSandboxPendingMountProvisionFailureLeavesTheRecordForTheNextLaunch(t *testing.T) {
	healthProbes := 0
	seams := SetupSeams{
		DaemonHealth: func(_ context.Context, _ msb.Sandbox, req guest.HTTPRequest) (string, int, error) {
			if agenttest.IsOpencode2DaemonHealthRequest(req) {
				healthProbes++
				return `{"healthy":true,"version":"x"}`, 0, nil
			}
			return "", 0, nil
		},
	}
	seams.HookInteractive = func() bool { return false }
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	if err := seedHomeState(k, state.HomeState{
		HomeVolume:  "vol",
		ImageDigest: "sha256:existing",
		PendingLiveModify: &state.PendingLiveModifyState{
			Kind: state.PendingLiveModifyMount, Token: "mount-token",
		},
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	fs := newSetupTestFS(nil)
	fs.WriteErr = errors.New("write denied")
	var shellCalls []string
	sb := &msbtest.MockSandbox{
		Name_:      "vm",
		FSValue_:   fs,
		ShellCalls: &shellCalls,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	ui := termiotest.NewTestMock(t)
	cfs := &reprovision.ConfigFiles{
		HasSnippets: true, Merged: []byte(`{"model":"x"}`), MergedPath: opencodeMergedConfigPath,
	}
	completions := 0
	pending := ownedPendingLiveModify(LiveModifyMounts, "mount-token", func() error {
		completions++
		return state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
			if !exists || cur.PendingLiveModify == nil || cur.PendingLiveModify.Token != "mount-token" {
				return false, nil
			}
			cur.PendingLiveModify.Kind = ""
			cur.PendingLiveModify.Token = ""
			if cur.PendingLiveModify.BootSetupToken == "" {
				cur.PendingLiveModify = nil
			}
			return true, nil
		})
	})
	_, _, err := SetUpSandbox(
		context.Background(),
		SandboxSetup{
			Key:                k,
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        cfs,
			UI:                 &ui,
			Restart:            true,
			Boot:               VMBootConnected,
			Pending:            pending,
			ImageDigest:        "",
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              seams,
		},
	)
	if err == nil {
		t.Fatal("SetUpSandbox succeeded, want the boot-scoped provisioning failure")
	}
	if !strings.Contains(err.Error(), "provision failed") || !strings.Contains(err.Error(), "write denied") {
		t.Errorf("SetUpSandbox error = %v, want the provision cause and the boot-hooks guidance", err)
	}
	if sb.ExecStreamCmd != "" {
		t.Errorf("a hook ran on the aborted boot setup (exec %q)", sb.ExecStreamCmd)
	}
	if slices.Contains(shellCalls, dockerdBinaryCheckCmd) {
		t.Errorf("dockerd presence was checked on the aborted boot setup (shell calls %v)", shellCalls)
	}
	if healthProbes != 0 {
		t.Error("daemon health was probed on the aborted boot setup; the daemon start was not skipped")
	}
	if completions != 0 {
		t.Errorf("pending completion calls = %d, want none after provisioning failed", completions)
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.PendingLiveModify == nil || got.PendingLiveModify.Kind != state.PendingLiveModifyMount ||
		got.PendingLiveModify.Token != "mount-token" {
		t.Errorf(
			"state pending record = %+v, want the mount record still set after provisioning failed",
			got.PendingLiveModify,
		)
	}
	if got.PendingLiveModify == nil || got.PendingLiveModify.BootSetupToken == "" {
		t.Errorf(
			"state pending record = %+v, want the boot-setup obligation still set after provisioning failed",
			got.PendingLiveModify,
		)
	}
}

// hookWriteFailingFS fails the writes of one home-target path with its own
// injected cause and delegates the rest, so a provisioning failure in the hook
// script's own write leaves the other writes and the record decision
// observable, and the caller's error can be matched with errors.Is.
type hookWriteFailingFS struct {
	*msbtest.TestFS

	failPath string
	cause    error
}

func (f *hookWriteFailingFS) Write(ctx context.Context, path string, data []byte) error {
	if path == f.failPath {
		return f.cause
	}
	return f.TestFS.Write(ctx, path, data)
}

// TestSetUpSandboxFailsBeforeTheBootHooksWhenProvisioningFails pins the #1634
// flip: a run that owes the boot setup fails when provisioning fails, instead
// of warning and running them anyway. The failure happens before provenance,
// hooks, dockerd, and the daemon, leaves the VM home without a home-file record
// (the boot's forget removed the old record; the failed provisioning skips the
// new one) and without a provenance write, and leaves the host-side boot-setup
// obligation owed for the next run.
func TestSetUpSandboxFailsBeforeTheBootHooksWhenProvisioningFails(t *testing.T) {
	const hookScript = "/home/dev/.hello.sh"
	provisionDenied := errors.New("write denied")
	healthProbes := 0
	seams := SetupSeams{
		DaemonHealth: func(_ context.Context, _ msb.Sandbox, req guest.HTTPRequest) (string, int, error) {
			if agenttest.IsOpencode2DaemonHealthRequest(req) {
				healthProbes++
				return `{"healthy":true,"version":"x"}`, 0, nil
			}
			return "", 0, nil
		},
	}
	seams.HookInteractive = func() bool { return false }

	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	if err := seedHomeState(k, state.HomeState{HomeVolume: "vol"}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	fs := &hookWriteFailingFS{
		TestFS: newSetupTestFS(map[string][]byte{
			writtenHomeFilesRecordPath: []byte(`{}`),
			agentSourcePath:            []byte(state.AgentSourceUser),
		}),
		failPath: hookScript,
		cause:    provisionDenied,
	}
	var shellCalls []string
	sb := &msbtest.MockSandbox{
		Name_:      "vm",
		FSValue_:   fs,
		ShellCalls: &shellCalls,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	ui := termiotest.NewTestMock(t)
	cfs := &reprovision.ConfigFiles{
		Hooks:     []homeconfig.HookSpec{{Target: hookScript, Source: "x", HasShebang: true}},
		HomeFiles: map[string][]byte{hookScript: []byte("#!/bin/sh\necho boot\n")},
		Modes:     map[string]os.FileMode{hookScript: 0o700},
	}
	_, _, err := SetUpSandbox(
		context.Background(),
		SandboxSetup{
			Key:                k,
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        cfs,
			UI:                 &ui,
			Restart:            false,
			Boot:               VMBootStarted,
			ImageDigest:        "",
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              seams,
		},
	)
	if err == nil {
		t.Fatal("SetUpSandbox succeeded, want a fatal provisioning failure on the booted run")
	}
	if !strings.Contains(err.Error(), "provision failed") ||
		!strings.Contains(err.Error(), "write denied") ||
		!strings.Contains(err.Error(), "the boot hooks did not run") {
		t.Errorf("SetUpSandbox error = %v, want the provision cause and the boot-hooks guidance", err)
	}
	if !errors.Is(err, provisionDenied) {
		t.Errorf("SetUpSandbox error %v does not wrap the failed write, want it wrapped for callers", err)
	}
	if _, recorded := fs.Writes[writtenHomeFilesRecordPath]; recorded {
		t.Error("the failed provisioning wrote the written-home-files record")
	}
	if !slices.Contains(fs.TestFS.Removed, writtenHomeFilesRecordPath) {
		t.Errorf(
			"the boot did not forget the old record (removed %v): the next run would skip the home files",
			fs.TestFS.Removed,
		)
	}
	if wrote := fs.TestFS.Writes[hookScript]; len(wrote) != 0 {
		t.Errorf("the failed hook-script write landed (content %q)", wrote)
	}
	if sb.ExecStreamCmd != "" {
		t.Errorf("the boot hooks ran despite the failed provisioning (exec %q)", sb.ExecStreamCmd)
	}
	if slices.Contains(shellCalls, dockerdBinaryCheckCmd) {
		t.Errorf("dockerd was started despite the failed provisioning (shell calls %v)", shellCalls)
	}
	if healthProbes != 0 {
		t.Error("the agent daemon was probed despite the failed provisioning")
	}
	homeState, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if homeState.AgentSource != "" || homeState.DockerSource != "" {
		t.Errorf("recordImageProvenance recorded %q/%q before the fatal failure",
			homeState.AgentSource, homeState.DockerSource)
	}
	if homeState.PendingLiveModify == nil || homeState.PendingLiveModify.BootSetupToken == "" {
		t.Errorf("state pending record = %+v, want the boot-setup obligation left owed for the next run",
			homeState.PendingLiveModify)
	}
}

// TestSetUpSandboxOwedBootSetupRerunsOnTheNextConnect pins #1639: a host-side
// owed boot-setup record makes an ordinary connect to the still-running VM
// rerun the full boot pipeline (rewriting the home files including the hook
// scripts), prints one notice, and clears the owed record only after the ready
// hooks complete with an active context.
func TestSetUpSandboxOwedBootSetupRerunsOnTheNextConnect(t *testing.T) {
	const hookScript = "/home/dev/.hello.sh"
	var events []string
	seams := SetupSeams{
		DaemonHealth: func(_ context.Context, _ msb.Sandbox, req guest.HTTPRequest) (string, int, error) {
			if agenttest.IsOpencode2DaemonHealthRequest(req) {
				events = append(events, "daemon-health")
				return `{"healthy":true,"version":"x"}`, 0, nil
			}
			return "", 0, nil
		},
		HookInteractive: func() bool { return false },
	}
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	if err := seedHomeState(k, state.HomeState{
		HomeVolume: "vol",
		PendingLiveModify: &state.PendingLiveModifyState{
			Kind: state.PendingLiveModifyEnv, Token: "previous-live-token", BootSetupToken: "owed-token",
		},
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	fs := newSetupTestFS(map[string][]byte{
		writtenHomeFilesRecordPath: []byte(`{}`),
		hookScript:                 []byte("#!/bin/sh\necho old\n"),
	})
	sb := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: fs,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
		ExecStreamFn: func(_ context.Context, command string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
			if command == hookScript {
				events = append(events, "hook")
			}
			return msbtest.NewScriptedStreamHandle(msb.StreamEvent{Kind: msb.StreamEventExited}), nil
		},
	}
	ui := termiotest.NewTestMock(t)
	cfs := &reprovision.ConfigFiles{
		Hooks:     []homeconfig.HookSpec{{Target: hookScript, Source: "x", HasShebang: true}},
		HomeFiles: map[string][]byte{hookScript: []byte("#!/bin/sh\necho new\n")},
		Modes:     map[string]os.FileMode{hookScript: 0o700},
	}
	if _, _, err := SetUpSandbox(
		context.Background(),
		SandboxSetup{
			Key:                k,
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        cfs,
			UI:                 &ui,
			Restart:            false,
			Boot:               VMBootConnected,
			ImageDigest:        "",
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              seams,
		},
	); err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}
	if !slices.Contains(events, "hook") {
		t.Errorf("events = %v, want the boot hooks rerun for the owed connected VM", events)
	}
	if got, want := string(fs.Writes[hookScript]), "#!/bin/sh\necho new\n"; got != want {
		t.Errorf("hook script rewritten to %q, want %q", got, want)
	}
	if slices.ContainsFunc(fs.Removed, func(path string) bool { return path == writtenHomeFilesRecordPath }) == false {
		t.Errorf("the owed boot did not forget the written-home-files record (removed %v)", fs.Removed)
	}
	if !slices.ContainsFunc(ui.InfoCalls, func(call string) bool {
		return strings.Contains(call, "boot setup")
	}) {
		t.Errorf("info calls = %v, want one line saying the owed boot setup reruns", ui.InfoCalls)
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.PendingLiveModify == nil || got.PendingLiveModify.BootSetupToken != "" {
		t.Errorf("state pending record = %+v, want the boot-setup obligation cleared after success",
			got.PendingLiveModify)
	}
	if got.PendingLiveModify == nil || got.PendingLiveModify.Kind != state.PendingLiveModifyEnv ||
		got.PendingLiveModify.Token != "previous-live-token" {
		t.Errorf("state pending record = %+v, want the live-modify record untouched by boot completion",
			got.PendingLiveModify)
	}
}

// TestSetUpSandboxOwedBootSetupStaysOwedUntilReadyHooksComplete pins that a
// boot-scoped failure or a canceled ready hook leaves the owed record set so
// the next run retries it automatically.
func TestSetUpSandboxOwedBootSetupStaysOwedUntilReadyHooksComplete(t *testing.T) {
	t.Run("dockerd failure retains", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := testVMKey()
		if err := seedHomeState(k, state.HomeState{
			HomeVolume:        "vol",
			PendingLiveModify: &state.PendingLiveModifyState{BootSetupToken: "owed-token"},
		}); err != nil {
			t.Fatalf("seedHomeState: %v", err)
		}
		sb := &msbtest.MockSandbox{
			Name_:    "vm",
			FSValue_: newSetupTestFS(nil),
			ShellErr: errors.New("dockerd check failed"),
		}
		ui := termiotest.NewTestMock(t)
		_, _, err := SetUpSandbox(context.Background(), SandboxSetup{
			Key:                k,
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        &reprovision.ConfigFiles{},
			UI:                 &ui,
			Boot:               VMBootConnected,
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              SetupSeams{HookInteractive: func() bool { return false }},
		})
		if err == nil {
			t.Fatal("SetUpSandbox succeeded, want the dockerd failure")
		}
		got, readErr := state.ReadState(k)
		if readErr != nil {
			t.Fatalf("ReadState: %v", readErr)
		}
		if got.PendingLiveModify == nil || got.PendingLiveModify.BootSetupToken == "" {
			t.Errorf("state pending record = %+v, want the owed boot setup retained after failure",
				got.PendingLiveModify)
		}
	})

	t.Run("canceled ready hook retains", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := testVMKey()
		if err := seedHomeState(k, state.HomeState{
			HomeVolume:        "vol",
			PendingLiveModify: &state.PendingLiveModifyState{BootSetupToken: "owed-token"},
		}); err != nil {
			t.Fatalf("seedHomeState: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		seams := healthyOpencodeDaemon(t)
		seams.HookInteractive = func() bool { return false }
		sb := &msbtest.MockSandbox{
			Name_:    "vm",
			FSValue_: newSetupTestFS(nil),
			ShellOut: map[string]msb.ShellResult{
				dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
			},
			ExecStreamFn: func(context.Context, string, []string, msb.ExecRequest) (msb.StreamHandle, error) {
				cancel()
				return msbtest.NewScriptedStreamHandle(msb.StreamEvent{Kind: msb.StreamEventExited}), nil
			},
		}
		ui := termiotest.NewTestMock(t)
		cfs := &reprovision.ConfigFiles{Hooks: []homeconfig.HookSpec{
			{Target: "/home/dev/.ready.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseReady},
		}}
		_, _, err := SetUpSandbox(ctx, SandboxSetup{
			Key:                k,
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        cfs,
			UI:                 &ui,
			Boot:               VMBootConnected,
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              seams,
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("SetUpSandbox error = %v, want %v", err, context.Canceled)
		}
		got, readErr := state.ReadState(k)
		if readErr != nil {
			t.Fatalf("ReadState: %v", readErr)
		}
		if got.PendingLiveModify == nil || got.PendingLiveModify.BootSetupToken == "" {
			t.Errorf("state pending record = %+v, want the owed boot setup retained after cancellation",
				got.PendingLiveModify)
		}
	})
}

// TestSetUpSandboxBootSetupFailureLeavesPendingRecord pins that a boot-scoped
// setup failure leaves the pending record uncompleted.
func TestSetUpSandboxBootSetupFailureLeavesPendingRecord(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	shellErr := errors.New("dockerd check failed")
	sb := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: newSetupTestFS(nil),
		ShellErr: shellErr,
	}
	ui := termiotest.NewTestMock(t)
	completions := 0
	pending := ownedPendingLiveModify(LiveModifyMounts, "mount-token", func() error {
		completions++
		return nil
	})
	_, _, err := SetUpSandbox(
		context.Background(),
		SandboxSetup{
			Key:                testVMKey(),
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        &reprovision.ConfigFiles{},
			UI:                 &ui,
			Restart:            false,
			Boot:               VMBootConnected,
			Pending:            pending,
			ImageDigest:        "",
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              healthyOpencodeDaemon(t),
		},
	)
	if !errors.Is(err, shellErr) {
		t.Fatalf("SetUpSandbox error = %v, want docker failure %v", err, shellErr)
	}
	if completions != 0 {
		t.Errorf("pending completion calls = %d, want none after failed boot setup", completions)
	}
}

// TestSetUpSandboxBootSetupCompletionFailureWarns pins that a failed state
// transaction while clearing the boot-setup obligation warns and continues.
func TestSetUpSandboxBootSetupCompletionFailureWarns(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	if err := seedHomeState(k, state.HomeState{
		HomeVolume:        "vol",
		PendingLiveModify: &state.PendingLiveModifyState{BootSetupToken: "owed-token"},
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	calls := failStateWritesAfter(t, 1)
	seams := healthyOpencodeDaemon(t)
	seams.HookInteractive = func() bool { return false }
	fs := newSetupTestFS(nil)
	sb := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: fs,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	ui := termiotest.NewTestMock(t)
	if _, _, err := SetUpSandbox(context.Background(), SandboxSetup{
		Key:                k,
		Sandbox:            sb,
		Agent:              opencodeResolved(t),
		ConfigFiles:        &reprovision.ConfigFiles{},
		UI:                 &ui,
		Boot:               VMBootStarted,
		GuestCWD:           mounts.WorkspaceMountPath,
		DockerReadyTimeout: testReadinessTimeout,
		DaemonReadyTimeout: testReadinessTimeout,
		Seams:              seams,
	}); err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}
	if *calls < 2 {
		t.Errorf("state write calls = %d, want the claim and failed completion", *calls)
	}
	warnings := strings.Join(ui.WarnCalls, "\n")
	if !strings.Contains(warnings, "persisting boot setup state") ||
		!strings.Contains(warnings, errInjectedStateWrite.Error()) {
		t.Errorf("warnings = %v, want the boot-setup completion warning", ui.WarnCalls)
	}
}

// TestSetUpSandboxSupersededBootedMountWaiterKeepsBootSetup pins that a
// started mount waiter whose pending token was replaced while it provisioned
// still rewrites the home files and owes its boot setup: it runs its hooks,
// and a failed boot-obligation clear warns and continues.
func TestSetUpSandboxSupersededBootedMountWaiterKeepsBootSetup(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const script = "/home/dev/.hello.sh"
	k := testVMKey()
	if err := seedHomeState(k, state.HomeState{
		HomeVolume: "vol",
		PendingLiveModify: &state.PendingLiveModifyState{
			Kind: state.PendingLiveModifyMount, Token: "old-mount-token",
		},
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	// The claim writes once, and the obligation's clear fails on the second
	// write so the warning path is covered too.
	calls := failStateWritesAfter(t, 1)
	ownershipChecks := 0
	pending := LiveModifyPending{
		Kind:  LiveModifyMounts,
		Token: "old-mount-token",
		StillOwner: func() (bool, error) {
			ownershipChecks++
			return ownershipChecks == 1, nil
		},
		Complete: func() error { return nil },
	}
	seams := healthyOpencodeDaemon(t)
	seams.HookInteractive = func() bool { return false }
	seams.ProjectVMLock = noProjectVMLock
	fs := newSetupTestFS(map[string][]byte{writtenHomeFilesRecordPath: []byte(`{}`)})
	sb := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: fs,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	ui := termiotest.NewTestMock(t)
	if _, _, err := SetUpSandbox(context.Background(), SandboxSetup{
		Key:     k,
		Sandbox: sb,
		Agent:   opencodeResolved(t),
		ConfigFiles: &reprovision.ConfigFiles{
			HomeFiles: map[string][]byte{script: []byte("#!/bin/sh\n")},
			Hooks:     []homeconfig.HookSpec{{Target: script, Source: "x", HasShebang: true}},
		},
		UI:                 &ui,
		Restart:            false,
		Boot:               VMBootStarted,
		Pending:            pending,
		GuestCWD:           mounts.WorkspaceMountPath,
		DockerReadyTimeout: testReadinessTimeout,
		DaemonReadyTimeout: testReadinessTimeout,
		Seams:              seams,
	}); err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}
	if ownershipChecks < 2 {
		t.Errorf("pending ownership checks = %d, want entry and post-provisioning", ownershipChecks)
	}
	if diff := cmp.Diff([]byte("#!/bin/sh\n"), fs.Writes[script]); diff != "" {
		t.Errorf("rewritten home hook script (-want +got):\n%s", diff)
	}
	if sb.ExecStreamCmd != script {
		t.Errorf("startup hook = %q, want %q for the booted waiter's boot setup", sb.ExecStreamCmd, script)
	}
	if *calls < 2 {
		t.Errorf("state write calls = %d, want claim and failed clear", *calls)
	}
	if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "persisting boot setup state") {
		t.Errorf("warnings = %v, want the boot-clear warning", ui.WarnCalls)
	}
}

// TestSetUpSandboxSupersededMountWaiterWritesNothing pins the #1634 race: a
// connected run B holding a pending mount record waits for boot-setup.lock, a
// later run C replaces the record, gets the lock first and finishes, and B then
// gets the lock. B's under-lock ownership re-check must see the replaced record
// before it forgets the written-home record or writes its older home snapshot,
// so B writes nothing into C's VM home.
//
//nolint:gocyclo,cyclop // the choreography has explicit branches for each interleaving
func TestSetUpSandboxSupersededMountWaiterWritesNothing(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const (
		hookPath      = "/home/dev/.hook.sh"
		newerSnapshot = "#!/bin/sh\necho newer\n"
		olderSnapshot = "#!/bin/sh\necho older\n"
		oldMountToken = "old-mount-token"
		newMountToken = "new-mount-token"
	)
	k := testVMKey()
	if err := seedHomeState(k, state.HomeState{
		HomeVolume: "vol",
		PendingLiveModify: &state.PendingLiveModifyState{
			Kind: state.PendingLiveModifyMount, Token: oldMountToken,
		},
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}

	sharedFS := newSetupTestFS(nil)
	storage := new(sync.Mutex)
	var bWrites, bRemoved []string
	var bOwnershipUnderLock []bool
	var bProjectLockHeld atomic.Bool
	bFS := &recordHandoverFS{
		TestFS: sharedFS, mu: storage,
		onWrite:        func(path string) { bWrites = append(bWrites, path) },
		onRecordRemove: func() { bRemoved = append(bRemoved, writtenHomeFilesRecordPath) },
	}
	cFS := &recordHandoverFS{TestFS: sharedFS, mu: storage}

	ownsMount := func(token string) (bool, error) {
		cur, err := state.ReadState(k)
		if err != nil {
			return false, err
		}
		return cur.PendingLiveModify != nil &&
			cur.PendingLiveModify.Kind == state.PendingLiveModifyMount &&
			cur.PendingLiveModify.Token == token, nil
	}
	completeMount := func(token string) error {
		return state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
			if !exists || cur.PendingLiveModify == nil ||
				cur.PendingLiveModify.Kind != state.PendingLiveModifyMount ||
				cur.PendingLiveModify.Token != token {
				return false, nil
			}
			cur.PendingLiveModify.Kind = ""
			cur.PendingLiveModify.Token = ""
			if cur.PendingLiveModify.BootSetupToken == "" {
				cur.PendingLiveModify = nil
			}
			return true, nil
		})
	}

	var bootLockCalls atomic.Int32
	bWaiting := make(chan struct{})
	releaseBWait := make(chan struct{})
	var releaseBOnce sync.Once
	releaseB := func() { releaseBOnce.Do(func() { close(releaseBWait) }) }
	bootLock := func(ctx context.Context, _ options.ProjectVMKey, onWait func()) (func(), error) {
		if bootLockCalls.Add(1) == 1 {
			if onWait != nil {
				onWait()
			}
			close(bWaiting)
			select {
			case <-releaseBWait:
				return func() {}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return func() {}, nil
	}

	bSeams := healthyOpencodeDaemon(t)
	bSeams.HookInteractive = func() bool { return false }
	bSeams.BootSetupLock = bootLock
	bSeams.ProjectVMLock = func(options.ProjectVMKey) (func(), error) {
		bProjectLockHeld.Store(true)
		return func() { bProjectLockHeld.Store(false) }, nil
	}
	cSeams := healthyOpencodeDaemon(t)
	cSeams.HookInteractive = func() bool { return false }
	cSeams.BootSetupLock = bootLock
	cSeams.ProjectVMLock = noProjectVMLock

	const choreographyTimeout = 5 * time.Second
	bFailed, bSettled := make(chan error, 1), make(chan struct{})
	var bRuns sync.WaitGroup
	t.Cleanup(func() {
		releaseB()
		settled := make(chan struct{})
		go func() {
			bRuns.Wait()
			close(settled)
		}()
		select {
		case <-settled:
		case <-time.After(choreographyTimeout):
			t.Errorf(
				"B's SetUpSandbox did not settle within %s after the choreography released it",
				choreographyTimeout,
			)
		}
	})

	var bOutcome reprovision.ProvisionOutcome
	var bStreamCalls int
	bPending := LiveModifyPending{
		Kind:  LiveModifyMounts,
		Token: oldMountToken,
		StillOwner: func() (bool, error) {
			bOwnershipUnderLock = append(bOwnershipUnderLock, bProjectLockHeld.Load())
			return ownsMount(oldMountToken)
		},
		Complete: func() error { return completeMount(oldMountToken) },
	}
	bRuns.Go(func() {
		_, outcome, err := SetUpSandbox(context.Background(), SandboxSetup{
			Key: k,
			Sandbox: &msbtest.MockSandbox{
				Name_:    "vm",
				FSValue_: bFS,
				ExecStreamFn: func(
					context.Context, string, []string, msb.ExecRequest,
				) (msb.StreamHandle, error) {
					bStreamCalls++
					return msbtest.NewScriptedStreamHandle(
						msb.StreamEvent{Kind: msb.StreamEventExited},
					), nil
				},
			},
			Agent: opencodeResolved(t),
			ConfigFiles: &reprovision.ConfigFiles{
				HomeFiles: map[string][]byte{hookPath: []byte(olderSnapshot)},
				Hooks:     []homeconfig.HookSpec{{Target: hookPath, Source: "b", HasShebang: true}},
			},
			UI:                 &termiotest.Mock{},
			Boot:               VMBootConnected,
			Pending:            bPending,
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              bSeams,
		})
		bOutcome = outcome
		if err != nil {
			bFailed <- err
			return
		}
		close(bSettled)
	})

	select {
	case <-bWaiting:
	case err := <-bFailed:
		t.Fatalf("B's SetUpSandbox failed before waiting for the boot-setup lock: %v", err)
	case <-time.After(choreographyTimeout):
		t.Fatalf("B did not reach the boot-setup lock wait within %s", choreographyTimeout)
	}

	if err := state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
		if !exists {
			return false, nil
		}
		cur.PendingLiveModify = &state.PendingLiveModifyState{
			Kind: state.PendingLiveModifyMount, Token: newMountToken,
		}
		return true, nil
	}); err != nil {
		t.Fatalf("replace pending mount record: %v", err)
	}
	cSB := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: cFS,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	_, cOutcome, err := SetUpSandbox(context.Background(), SandboxSetup{
		Key:     k,
		Sandbox: cSB,
		Agent:   opencodeResolved(t),
		ConfigFiles: &reprovision.ConfigFiles{
			HomeFiles: map[string][]byte{hookPath: []byte(newerSnapshot)},
			Hooks:     []homeconfig.HookSpec{{Target: hookPath, Source: "c", HasShebang: true}},
			Modes:     map[string]os.FileMode{hookPath: 0o700},
		},
		UI:   &termiotest.Mock{},
		Boot: VMBootConnected,
		Pending: LiveModifyPending{
			Kind:       LiveModifyMounts,
			Token:      newMountToken,
			StillOwner: func() (bool, error) { return ownsMount(newMountToken) },
			Complete:   func() error { return completeMount(newMountToken) },
		},
		GuestCWD:           mounts.WorkspaceMountPath,
		DockerReadyTimeout: testReadinessTimeout,
		DaemonReadyTimeout: testReadinessTimeout,
		Seams:              cSeams,
	})
	if err != nil {
		t.Fatalf("C's SetUpSandbox: %v", err)
	}
	if !cOutcome.HomeProvisioned {
		t.Fatalf("C's provisioning outcome = %+v, want the newer home files provisioned", cOutcome)
	}
	releaseB()
	select {
	case err := <-bFailed:
		t.Fatalf("B's SetUpSandbox = %v, want nil", err)
	case <-bSettled:
	case <-time.After(choreographyTimeout):
		t.Fatalf("B's SetUpSandbox did not settle within %s", choreographyTimeout)
	}

	if diff := cmp.Diff([]string(nil), bWrites); diff != "" {
		t.Errorf("B wrote home files (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string(nil), bRemoved); diff != "" {
		t.Errorf("B removed the written-home record (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(reprovision.ProvisionOutcome{}, bOutcome); diff != "" {
		t.Errorf("B's provisioning outcome (-want +got):\n%s", diff)
	}
	if bStreamCalls != 0 {
		t.Errorf("B's hook stream calls = %d, want none", bStreamCalls)
	}
	if !slices.Contains(bOwnershipUnderLock, true) {
		t.Error("B did not re-check pending ownership under the project VM lock")
	}
	storage.Lock()
	gotHook := string(sharedFS.Contents[hookPath])
	storage.Unlock()
	if gotHook != newerSnapshot {
		t.Errorf("VM home hook script = %q, want C's newer snapshot %q", gotHook, newerSnapshot)
	}
	gotState, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if gotState.PendingLiveModify == nil || gotState.PendingLiveModify.BootSetupToken == "" ||
		gotState.PendingLiveModify.Kind != "" || gotState.PendingLiveModify.Token != "" {
		t.Errorf("state pending record after B = %+v, want only the boot-setup obligation retained",
			gotState.PendingLiveModify)
	}
}

// TestSetUpSandboxSupersededConnectedMountWaiterKeepsBootSetupOwed pins that a
// superseded connected mount waiter writes nothing and never discharges the
// boot-setup obligation: the token stays for the next run to rerun the boot
// setup.
func TestSetUpSandboxSupersededConnectedMountWaiterKeepsBootSetupOwed(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	if err := seedHomeState(k, state.HomeState{
		HomeVolume: "vol",
		PendingLiveModify: &state.PendingLiveModifyState{
			Kind: state.PendingLiveModifyMount, Token: "old-mount-token",
		},
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	calls := failStateWritesAfter(t, 1)
	checks := 0
	pending := LiveModifyPending{
		Kind:  LiveModifyMounts,
		Token: "old-mount-token",
		StillOwner: func() (bool, error) {
			checks++
			return checks == 1, nil
		},
		Complete: func() error { return nil },
	}
	seams := healthyOpencodeDaemon(t)
	seams.HookInteractive = func() bool { return false }
	seams.ProjectVMLock = noProjectVMLock
	fs := newSetupTestFS(nil)
	sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: fs}
	ui := termiotest.NewTestMock(t)
	if _, _, err := SetUpSandbox(context.Background(), SandboxSetup{
		Key:                k,
		Sandbox:            sb,
		Agent:              opencodeResolved(t),
		ConfigFiles:        &reprovision.ConfigFiles{},
		UI:                 &ui,
		Restart:            false,
		Boot:               VMBootConnected,
		Pending:            pending,
		GuestCWD:           mounts.WorkspaceMountPath,
		DockerReadyTimeout: testReadinessTimeout,
		DaemonReadyTimeout: testReadinessTimeout,
		Seams:              seams,
	}); err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}
	if checks < 2 {
		t.Errorf("pending ownership checks = %d, want entry and post-provisioning", checks)
	}
	if len(fs.Writes) != 0 || len(fs.Removed) != 0 {
		t.Errorf("superseded run wrote %v and removed %v, want neither", fs.Writes, fs.Removed)
	}
	if *calls != 1 {
		t.Errorf("state write calls = %d, want only the boot-setup claim", *calls)
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.PendingLiveModify == nil || got.PendingLiveModify.BootSetupToken == "" {
		t.Errorf("state pending record = %+v, want the boot-setup obligation retained",
			got.PendingLiveModify)
	}
	if strings.Contains(strings.Join(ui.WarnCalls, "\n"), "persisting boot setup state") {
		t.Errorf("warnings = %v, want no boot-setup clear attempt", ui.WarnCalls)
	}
}

// TestSetUpSandboxSupersededConnectedEnvRunKeepsBootSetupOwed pins the same
// rule for the env kind: a connected run whose pending env record was replaced
// before the locked ownership re-check writes nothing, skips the hooks, and
// leaves the boot-setup obligation owed so the next run reruns the boot setup.
func TestSetUpSandboxSupersededConnectedEnvRunKeepsBootSetupOwed(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const hookPath = "/home/dev/.hook.sh"
	k := testVMKey()
	if err := seedHomeState(k, state.HomeState{
		HomeVolume: "vol",
		PendingLiveModify: &state.PendingLiveModifyState{
			Kind: state.PendingLiveModifyEnv, Token: "env-token", BootSetupToken: "owed-token",
		},
	}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	var hookRuns []string
	sandbox := func() *msbtest.MockSandbox {
		return &msbtest.MockSandbox{
			Name_:    "vm",
			FSValue_: newSetupTestFS(nil),
			ShellOut: map[string]msb.ShellResult{
				dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
			},
			ExecStreamFn: func(_ context.Context, command string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
				hookRuns = append(hookRuns, command)
				return msbtest.NewScriptedStreamHandle(msb.StreamEvent{Kind: msb.StreamEventExited}), nil
			},
		}
	}
	seams := healthyOpencodeDaemon(t)
	seams.HookInteractive = func() bool { return false }
	seams.ProjectVMLock = noProjectVMLock
	cfs := &reprovision.ConfigFiles{
		HomeFiles: map[string][]byte{hookPath: []byte("#!/bin/sh\n")},
		Hooks:     []homeconfig.HookSpec{{Target: hookPath, Source: "x", HasShebang: true}},
	}
	checks := 0
	ui := termiotest.NewTestMock(t)
	if _, _, err := SetUpSandbox(context.Background(), SandboxSetup{
		Key:         k,
		Sandbox:     sandbox(),
		Agent:       opencodeResolved(t),
		ConfigFiles: cfs,
		UI:          &ui,
		Boot:        VMBootConnected,
		Pending: LiveModifyPending{
			Kind:  LiveModifyEnv,
			Token: "env-token",
			StillOwner: func() (bool, error) {
				checks++
				return checks == 1, nil
			},
			Complete: func() error { return nil },
		},
		GuestCWD:           mounts.WorkspaceMountPath,
		DockerReadyTimeout: testReadinessTimeout,
		DaemonReadyTimeout: testReadinessTimeout,
		Seams:              seams,
	}); err != nil {
		t.Fatalf("superseded SetUpSandbox: %v", err)
	}
	if len(hookRuns) != 0 {
		t.Errorf("superseded run ran hooks %v, want none", hookRuns)
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.PendingLiveModify == nil || got.PendingLiveModify.BootSetupToken == "" {
		t.Errorf("state pending record after superseded run = %+v, want the boot-setup obligation retained",
			got.PendingLiveModify)
	}
	nextUI := termiotest.NewTestMock(t)
	if _, _, err := SetUpSandbox(context.Background(), SandboxSetup{
		Key:                k,
		Sandbox:            sandbox(),
		Agent:              opencodeResolved(t),
		ConfigFiles:        cfs,
		UI:                 &nextUI,
		Boot:               VMBootConnected,
		GuestCWD:           mounts.WorkspaceMountPath,
		DockerReadyTimeout: testReadinessTimeout,
		DaemonReadyTimeout: testReadinessTimeout,
		Seams:              seams,
	}); err != nil {
		t.Fatalf("next SetUpSandbox: %v", err)
	}
	if diff := cmp.Diff([]string{hookPath}, hookRuns); diff != "" {
		t.Errorf("hook runs after the next connect (-want +got):\n%s", diff)
	}
	got, err = state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState after next connect: %v", err)
	}
	if got.PendingLiveModify == nil || got.PendingLiveModify.BootSetupToken != "" {
		t.Errorf("state pending record after next connect = %+v, want the boot-setup obligation cleared",
			got.PendingLiveModify)
	}
}

// TestSetUpSandboxPendingCompletionFailureWarns pins that a state transaction
// failure while committing a pending record warns and continues rather than
// failing an otherwise successful setup.
func TestSetUpSandboxPendingCompletionFailureWarns(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	sb := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          newSetupTestFS(nil),
		ExecDetachedCalls: &[]msbtest.MockDetachedCall{},
	}
	ui := termiotest.NewTestMock(t)
	pending := ownedPendingLiveModify(LiveModifyEnv, "env-token", func() error {
		return errors.New("state write failed")
	})
	if _, _, err := SetUpSandbox(
		context.Background(),
		SandboxSetup{
			Key:                testVMKey(),
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        &reprovision.ConfigFiles{},
			UI:                 &ui,
			Restart:            true,
			Boot:               VMBootConnected,
			Pending:            pending,
			ImageDigest:        "",
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              healthyOpencodeDaemon(t),
		},
	); err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}
	warnings := strings.Join(ui.WarnCalls, "\n")
	if !strings.Contains(warnings, "persisting live env state") || !strings.Contains(warnings, "state write failed") {
		t.Errorf("warnings = %v, want the pending-record completion failure warning", ui.WarnCalls)
	}
}

// TestSetUpSandboxCanceledReadyHookRetainsPendingRecord pins that a parent
// context cancellation during a ready hook returns the context error without
// committing the pending record, so the next launch retries unfinished setup.
func TestSetUpSandboxCanceledReadyHookRetainsPendingRecord(t *testing.T) {
	seams := healthyOpencodeDaemon(t)
	seams.HookInteractive = func() bool { return false }
	configpathstest.WithMockConfigPaths(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sb := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          newSetupTestFS(nil),
		ExecDetachedCalls: &[]msbtest.MockDetachedCall{},
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
		ExecStreamFn: func(context.Context, string, []string, msb.ExecRequest) (msb.StreamHandle, error) {
			cancel()
			return msbtest.NewScriptedStreamHandle(msb.StreamEvent{Kind: msb.StreamEventExited}), nil
		},
	}
	ui := termiotest.NewTestMock(t)
	cfs := &reprovision.ConfigFiles{Hooks: []homeconfig.HookSpec{
		{Target: "/home/dev/.ready.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseReady},
	}}
	completions := 0
	pending := ownedPendingLiveModify(LiveModifyMounts, "mount-token", func() error {
		completions++
		return nil
	})
	_, _, err := SetUpSandbox(
		ctx,
		SandboxSetup{
			Key:                testVMKey(),
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        cfs,
			UI:                 &ui,
			Restart:            false,
			Boot:               VMBootConnected,
			Pending:            pending,
			ImageDigest:        "",
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              seams,
		},
	)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("SetUpSandbox error = %v, want %v", err, context.Canceled)
	}
	if completions != 0 {
		t.Errorf("pending completion calls = %d, want none after a canceled ready hook", completions)
	}
}

// ownedPendingLiveModify builds a pending record whose ownership check succeeds
// for tests about the follow-up and completion paths.
func ownedPendingLiveModify(kind LiveModifyKind, token string, complete func() error) LiveModifyPending {
	return LiveModifyPending{
		Kind:       kind,
		Token:      token,
		StillOwner: func() (bool, error) { return true, nil },
		Complete:   complete,
	}
}

// TestSetUpSandboxSkipsLiveFollowUpWhenPendingOwnershipLost pins that a launch
// whose pending record was replaced or completed by a later launch skips the
// in-place daemon restart and boot-scoped live follow-up and never completes.
func TestSetUpSandboxSkipsLiveFollowUpWhenPendingOwnershipLost(t *testing.T) {
	t.Run("env restart lost", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		daemonCalls := &[]msbtest.MockDetachedCall{}
		sb := &msbtest.MockSandbox{
			Name_:             "vm",
			FSValue_:          newSetupTestFS(nil),
			ExecDetachedCalls: daemonCalls,
		}
		ui := termiotest.NewTestMock(t)
		completions := 0
		pending := LiveModifyPending{
			Kind:       LiveModifyEnv,
			Token:      "stale-env-token",
			StillOwner: func() (bool, error) { return false, nil },
			Complete:   func() error { completions++; return nil },
		}
		if _, _, err := SetUpSandbox(
			context.Background(),
			SandboxSetup{
				Key:                testVMKey(),
				Sandbox:            sb,
				Agent:              opencodeResolved(t),
				ConfigFiles:        &reprovision.ConfigFiles{},
				UI:                 &ui,
				Restart:            true,
				Boot:               VMBootConnected,
				Pending:            pending,
				ImageDigest:        "",
				GuestCWD:           mounts.WorkspaceMountPath,
				DockerReadyTimeout: testReadinessTimeout,
				DaemonReadyTimeout: testReadinessTimeout,
				Seams:              healthyOpencodeDaemon(t),
			},
		); err != nil {
			t.Fatalf("SetUpSandbox: %v", err)
		}
		if len(*daemonCalls) != 0 {
			t.Errorf("daemon launches = %d, want no forced restart for a lost pending record", len(*daemonCalls))
		}
		if slices.ContainsFunc(
			ui.InfoCalls,
			func(call string) bool { return strings.Contains(call, "serve restarting") },
		) {
			t.Errorf("lost pending record still reported a daemon restart: %v", ui.InfoCalls)
		}
		if completions != 0 {
			t.Errorf("pending completion calls = %d, want none after losing ownership", completions)
		}
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "no longer owned") {
			t.Errorf("warnings = %v, want the lost-ownership warning", ui.WarnCalls)
		}
	})

	t.Run("mount boot setup lost", func(t *testing.T) {
		seams := healthyOpencodeDaemon(t)
		seams.HookInteractive = func() bool { return false }
		configpathstest.WithMockConfigPaths(t)
		daemonCalls := &[]msbtest.MockDetachedCall{}
		sb := &msbtest.MockSandbox{
			Name_:             "vm",
			FSValue_:          newSetupTestFS(nil),
			ExecDetachedCalls: daemonCalls,
			ShellOut: map[string]msb.ShellResult{
				dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
			},
		}
		ui := termiotest.NewTestMock(t)
		cfs := &reprovision.ConfigFiles{
			Hooks: []homeconfig.HookSpec{{Target: "/home/dev/.hello.sh", Source: "x", HasShebang: true}},
		}
		completions := 0
		pending := LiveModifyPending{
			Kind:       LiveModifyMounts,
			Token:      "stale-mount-token",
			StillOwner: func() (bool, error) { return false, nil },
			Complete:   func() error { completions++; return nil },
		}
		if _, _, err := SetUpSandbox(
			context.Background(),
			SandboxSetup{
				Key:                testVMKey(),
				Sandbox:            sb,
				Agent:              opencodeResolved(t),
				ConfigFiles:        cfs,
				UI:                 &ui,
				Restart:            true,
				Boot:               VMBootStarted,
				Pending:            pending,
				ImageDigest:        "",
				GuestCWD:           mounts.WorkspaceMountPath,
				DockerReadyTimeout: testReadinessTimeout,
				DaemonReadyTimeout: testReadinessTimeout,
				Seams:              seams,
			},
		); err != nil {
			t.Fatalf("SetUpSandbox: %v", err)
		}
		if sb.ExecStreamCmd != "/home/dev/.hello.sh" {
			t.Errorf(
				"startup hook = %q, want the booted run to keep its boot setup after losing its pending mount record",
				sb.ExecStreamCmd,
			)
		}
		if len(*daemonCalls) != 0 {
			t.Errorf("daemon launches = %d, want no forced restart for a lost pending record", len(*daemonCalls))
		}
		if slices.ContainsFunc(
			ui.InfoCalls,
			func(call string) bool { return strings.Contains(call, "serve restarting") },
		) {
			t.Errorf("lost pending record still forced a daemon restart: %v", ui.InfoCalls)
		}
		if completions != 0 {
			t.Errorf("pending completion calls = %d, want none after losing ownership", completions)
		}
	})

	t.Run("ownership check error fails closed", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		sb := &msbtest.MockSandbox{
			Name_:             "vm",
			FSValue_:          newSetupTestFS(nil),
			ExecDetachedCalls: &[]msbtest.MockDetachedCall{},
		}
		ui := termiotest.NewTestMock(t)
		completions := 0
		pending := LiveModifyPending{
			Kind:       LiveModifyEnv,
			Token:      "env-token",
			StillOwner: func() (bool, error) { return false, errors.New("state unreadable") },
			Complete:   func() error { completions++; return nil },
		}
		if _, _, err := SetUpSandbox(
			context.Background(),
			SandboxSetup{
				Key:                testVMKey(),
				Sandbox:            sb,
				Agent:              opencodeResolved(t),
				ConfigFiles:        &reprovision.ConfigFiles{},
				UI:                 &ui,
				Restart:            true,
				Boot:               VMBootConnected,
				Pending:            pending,
				ImageDigest:        "",
				GuestCWD:           mounts.WorkspaceMountPath,
				DockerReadyTimeout: testReadinessTimeout,
				DaemonReadyTimeout: testReadinessTimeout,
				Seams:              healthyOpencodeDaemon(t),
			},
		); err != nil {
			t.Fatalf("SetUpSandbox: %v", err)
		}
		if completions != 0 {
			t.Errorf("pending completion calls = %d, want none after ownership check error", completions)
		}
		warnings := strings.Join(ui.WarnCalls, "\n")
		if !strings.Contains(warnings, "ownership check failed") || !strings.Contains(warnings, "state unreadable") {
			t.Errorf("warnings = %v, want the ownership check failure warning", ui.WarnCalls)
		}
	})

	t.Run("missing ownership check fails closed", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		sb := &msbtest.MockSandbox{
			Name_:             "vm",
			FSValue_:          newSetupTestFS(nil),
			ExecDetachedCalls: &[]msbtest.MockDetachedCall{},
		}
		ui := termiotest.NewTestMock(t)
		completions := 0
		pending := LiveModifyPending{
			Kind:     LiveModifyEnv,
			Token:    "env-token",
			Complete: func() error { completions++; return nil },
		}
		if _, _, err := SetUpSandbox(
			context.Background(),
			SandboxSetup{
				Key:                testVMKey(),
				Sandbox:            sb,
				Agent:              opencodeResolved(t),
				ConfigFiles:        &reprovision.ConfigFiles{},
				UI:                 &ui,
				Restart:            true,
				Boot:               VMBootConnected,
				Pending:            pending,
				ImageDigest:        "",
				GuestCWD:           mounts.WorkspaceMountPath,
				DockerReadyTimeout: testReadinessTimeout,
				DaemonReadyTimeout: testReadinessTimeout,
				Seams:              healthyOpencodeDaemon(t),
			},
		); err != nil {
			t.Fatalf("SetUpSandbox: %v", err)
		}
		if completions != 0 {
			t.Errorf("pending completion calls = %d, want none without an ownership check", completions)
		}
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "no ownership check configured") {
			t.Errorf("warnings = %v, want the missing ownership check warning", ui.WarnCalls)
		}
	})
}

// TestSetUpSandboxStartedVMBootSetupSurvivesLostEnvRecord pins that a launch
// that started the VM keeps its boot-scoped setup when another launch takes
// over the pending env record, since only a booted launch runs the hooks and
// Docker phases for an env change.
func TestSetUpSandboxStartedVMBootSetupSurvivesLostEnvRecord(t *testing.T) {
	run := func(t *testing.T, loseDuringStartup bool) {
		t.Helper()
		seams := healthyOpencodeDaemon(t)
		seams.HookInteractive = func() bool { return false }
		configpathstest.WithMockConfigPaths(t)
		daemonCalls := &[]msbtest.MockDetachedCall{}
		var events []string
		sb := &msbtest.MockSandbox{
			Name_:             "vm",
			FSValue_:          newSetupTestFS(nil),
			ExecDetachedCalls: daemonCalls,
			ShellOut: map[string]msb.ShellResult{
				dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
			},
			ExecStreamFn: func(_ context.Context, command string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
				events = append(events, command)
				return msbtest.NewScriptedStreamHandle(msb.StreamEvent{Kind: msb.StreamEventExited}), nil
			},
		}
		ui := termiotest.NewTestMock(t)
		cfs := &reprovision.ConfigFiles{Hooks: []homeconfig.HookSpec{
			{Target: "/home/dev/.startup.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseStartup},
			{Target: "/home/dev/.docker.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseDocker},
			{Target: "/home/dev/.ready.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseReady},
		}}
		completions := 0
		checks := 0
		pending := LiveModifyPending{
			Kind:  LiveModifyEnv,
			Token: "env-token",
			StillOwner: func() (bool, error) {
				checks++
				return loseDuringStartup && checks <= 2, nil
			},
			Complete: func() error { completions++; return nil },
		}
		if _, _, err := SetUpSandbox(
			context.Background(),
			SandboxSetup{
				Key:                testVMKey(),
				Sandbox:            sb,
				Agent:              opencodeResolved(t),
				ConfigFiles:        cfs,
				UI:                 &ui,
				Restart:            true,
				Boot:               VMBootStarted,
				Pending:            pending,
				ImageDigest:        "",
				GuestCWD:           mounts.WorkspaceMountPath,
				DockerReadyTimeout: testReadinessTimeout,
				DaemonReadyTimeout: testReadinessTimeout,
				Seams:              seams,
			},
		); err != nil {
			t.Fatalf("SetUpSandbox: %v", err)
		}
		want := []string{"/home/dev/.startup.sh", "/home/dev/.docker.sh", "/home/dev/.ready.sh"}
		if diff := cmp.Diff(want, events); diff != "" {
			t.Errorf("hook commands = %v, want %v (-want +got):\n%s", events, want, diff)
		}
		if slices.ContainsFunc(
			ui.InfoCalls,
			func(call string) bool { return strings.Contains(call, "serve restarting") },
		) {
			t.Errorf("lost pending env record still forced a daemon restart: %v", ui.InfoCalls)
		}
		if len(*daemonCalls) != 0 {
			t.Errorf("daemon launches = %d, want no forced restart for a lost pending env record", len(*daemonCalls))
		}
		if completions != 0 {
			t.Errorf("pending completion calls = %d, want none after losing ownership", completions)
		}
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "no longer owned") {
			t.Errorf("warnings = %v, want the lost-ownership warning", ui.WarnCalls)
		}
	}

	t.Run("lost before setup", func(t *testing.T) { run(t, false) })
	t.Run("lost during startup hook", func(t *testing.T) { run(t, true) })
}

// TestSetUpSandboxRechecksPendingOwnershipDuringSetup pins that a launch that
// starts owning a pending record still skips disruptive follow-up steps when a
// later launch replaces the record while setup is running.
func TestSetUpSandboxRechecksPendingOwnershipDuringSetup(t *testing.T) {
	t.Run("env in-place restart lost before restart", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		daemonCalls := &[]msbtest.MockDetachedCall{}
		sb := &msbtest.MockSandbox{
			Name_:             "vm",
			FSValue_:          newSetupTestFS(nil),
			ExecDetachedCalls: daemonCalls,
		}
		ui := termiotest.NewTestMock(t)
		completions := 0
		checks := 0
		pending := LiveModifyPending{
			Kind:  LiveModifyEnv,
			Token: "env-token",
			StillOwner: func() (bool, error) {
				checks++
				return checks <= 3, nil
			},
			Complete: func() error { completions++; return nil },
		}
		if _, _, err := SetUpSandbox(
			context.Background(),
			SandboxSetup{
				Key:                testVMKey(),
				Sandbox:            sb,
				Agent:              opencodeResolved(t),
				ConfigFiles:        &reprovision.ConfigFiles{},
				UI:                 &ui,
				Restart:            true,
				Boot:               VMBootConnected,
				Pending:            pending,
				ImageDigest:        "",
				GuestCWD:           mounts.WorkspaceMountPath,
				DockerReadyTimeout: testReadinessTimeout,
				DaemonReadyTimeout: testReadinessTimeout,
				Seams:              healthyOpencodeDaemon(t),
			},
		); err != nil {
			t.Fatalf("SetUpSandbox: %v", err)
		}
		if len(*daemonCalls) != 0 {
			t.Errorf("daemon launches = %d, want no restart after losing pending ownership", len(*daemonCalls))
		}
		if slices.ContainsFunc(
			ui.InfoCalls,
			func(call string) bool { return strings.Contains(call, "serve restarting") },
		) {
			t.Errorf("lost pending record still reported a daemon restart: %v", ui.InfoCalls)
		}
		if completions != 0 {
			t.Errorf("pending completion calls = %d, want none after losing ownership", completions)
		}
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "no longer owned") {
			t.Errorf("warnings = %v, want the lost-ownership warning", ui.WarnCalls)
		}
	})

	t.Run("mount boot setup loses ownership during startup hook", func(t *testing.T) {
		seams := healthyOpencodeDaemon(t)
		seams.HookInteractive = func() bool { return false }
		configpathstest.WithMockConfigPaths(t)
		daemonCalls := &[]msbtest.MockDetachedCall{}
		var events []string
		sb := &msbtest.MockSandbox{
			Name_:             "vm",
			FSValue_:          newSetupTestFS(nil),
			ExecDetachedCalls: daemonCalls,
			ShellOut: map[string]msb.ShellResult{
				dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
			},
			ExecStreamFn: func(_ context.Context, command string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
				events = append(events, command)
				return msbtest.NewScriptedStreamHandle(msb.StreamEvent{Kind: msb.StreamEventExited}), nil
			},
		}
		ui := termiotest.NewTestMock(t)
		cfs := &reprovision.ConfigFiles{Hooks: []homeconfig.HookSpec{
			{Target: "/home/dev/.startup.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseStartup},
			{Target: "/home/dev/.docker.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseDocker},
			{Target: "/home/dev/.ready.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseReady},
		}}
		completions := 0
		checks := 0
		pending := LiveModifyPending{
			Kind:  LiveModifyMounts,
			Token: "mount-token",
			StillOwner: func() (bool, error) {
				checks++
				return checks <= 3, nil
			},
			Complete: func() error { completions++; return nil },
		}
		if _, _, err := SetUpSandbox(
			context.Background(),
			SandboxSetup{
				Key:                testVMKey(),
				Sandbox:            sb,
				Agent:              opencodeResolved(t),
				ConfigFiles:        cfs,
				UI:                 &ui,
				Restart:            true,
				Boot:               VMBootConnected,
				Pending:            pending,
				ImageDigest:        "",
				GuestCWD:           mounts.WorkspaceMountPath,
				DockerReadyTimeout: testReadinessTimeout,
				DaemonReadyTimeout: testReadinessTimeout,
				Seams:              seams,
			},
		); err != nil {
			t.Fatalf("SetUpSandbox: %v", err)
		}
		if diff := cmp.Diff([]string{"/home/dev/.startup.sh"}, events); diff != "" {
			t.Errorf(
				"hook commands = %v, want only %v after losing ownership (-want +got):\n%s",
				events,
				[]string{"/home/dev/.startup.sh"},
				diff,
			)
		}
		if len(*daemonCalls) != 0 {
			t.Errorf("daemon launches = %d, want no forced restart after losing pending ownership", len(*daemonCalls))
		}
		if slices.ContainsFunc(
			ui.InfoCalls,
			func(call string) bool { return strings.Contains(call, "serve restarting") },
		) {
			t.Errorf("lost pending record still reported a daemon restart: %v", ui.InfoCalls)
		}
		if completions != 0 {
			t.Errorf("pending completion calls = %d, want none after losing ownership", completions)
		}
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "no longer owned") {
			t.Errorf("warnings = %v, want the lost-ownership warning", ui.WarnCalls)
		}
	})

	t.Run("mount boot setup loses ownership during docker hook", func(t *testing.T) {
		seams := healthyOpencodeDaemon(t)
		seams.HookInteractive = func() bool { return false }
		configpathstest.WithMockConfigPaths(t)
		daemonCalls := &[]msbtest.MockDetachedCall{}
		var events []string
		owned := true
		sb := &msbtest.MockSandbox{
			Name_:             "vm",
			FSValue_:          newSetupTestFS(nil),
			ExecDetachedCalls: daemonCalls,
			ShellOut: map[string]msb.ShellResult{
				dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
			},
			ExecStreamFn: func(_ context.Context, command string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
				events = append(events, command)
				if command == "/home/dev/.docker.sh" {
					owned = false
				}
				return msbtest.NewScriptedStreamHandle(msb.StreamEvent{Kind: msb.StreamEventExited}), nil
			},
		}
		ui := termiotest.NewTestMock(t)
		cfs := &reprovision.ConfigFiles{Hooks: []homeconfig.HookSpec{
			{Target: "/home/dev/.docker.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseDocker},
			{Target: "/home/dev/.ready.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseReady},
		}}
		completions := 0
		pending := LiveModifyPending{
			Kind:  LiveModifyMounts,
			Token: "mount-token",
			StillOwner: func() (bool, error) {
				return owned, nil
			},
			Complete: func() error { completions++; return nil },
		}
		if _, _, err := SetUpSandbox(
			context.Background(),
			SandboxSetup{
				Key:                testVMKey(),
				Sandbox:            sb,
				Agent:              opencodeResolved(t),
				ConfigFiles:        cfs,
				UI:                 &ui,
				Restart:            true,
				Boot:               VMBootConnected,
				Pending:            pending,
				ImageDigest:        "",
				GuestCWD:           mounts.WorkspaceMountPath,
				DockerReadyTimeout: testReadinessTimeout,
				DaemonReadyTimeout: testReadinessTimeout,
				Seams:              seams,
			},
		); err != nil {
			t.Fatalf("SetUpSandbox: %v", err)
		}
		if diff := cmp.Diff([]string{"/home/dev/.docker.sh"}, events); diff != "" {
			t.Errorf(
				"hook commands = %v, want only %v after losing ownership in the docker hook (-want +got):\n%s",
				events,
				[]string{"/home/dev/.docker.sh"},
				diff,
			)
		}
		if len(*daemonCalls) != 0 {
			t.Errorf(
				"daemon launches = %d, want no forced restart after losing pending ownership in the docker hook",
				len(*daemonCalls),
			)
		}
		if slices.ContainsFunc(
			ui.InfoCalls,
			func(call string) bool { return strings.Contains(call, "serve restarting") },
		) {
			t.Errorf("lost pending record still reported a daemon restart: %v", ui.InfoCalls)
		}
		if completions != 0 {
			t.Errorf("pending completion calls = %d, want none after losing ownership", completions)
		}
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "no longer owned") {
			t.Errorf("warnings = %v, want the lost-ownership warning", ui.WarnCalls)
		}
	})

	t.Run("mount boot setup loses ownership before ready hooks", func(t *testing.T) {
		seams := healthyOpencodeDaemon(t)
		seams.HookInteractive = func() bool { return false }
		configpathstest.WithMockConfigPaths(t)
		daemonCalls := &[]msbtest.MockDetachedCall{}
		var events []string
		sb := &msbtest.MockSandbox{
			Name_:             "vm",
			FSValue_:          newSetupTestFS(nil),
			ExecDetachedCalls: daemonCalls,
			ShellOut: map[string]msb.ShellResult{
				dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
			},
			ExecStreamFn: func(_ context.Context, command string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
				events = append(events, command)
				return msbtest.NewScriptedStreamHandle(msb.StreamEvent{Kind: msb.StreamEventExited}), nil
			},
		}
		ui := termiotest.NewTestMock(t)
		cfs := &reprovision.ConfigFiles{Hooks: []homeconfig.HookSpec{
			{Target: "/home/dev/.ready.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseReady},
		}}
		completions := 0
		checks := 0
		pending := LiveModifyPending{
			Kind:  LiveModifyMounts,
			Token: "mount-token",
			StillOwner: func() (bool, error) {
				checks++
				return checks <= 5, nil
			},
			Complete: func() error { completions++; return nil },
		}
		if _, _, err := SetUpSandbox(
			context.Background(),
			SandboxSetup{
				Key:                testVMKey(),
				Sandbox:            sb,
				Agent:              opencodeResolved(t),
				ConfigFiles:        cfs,
				UI:                 &ui,
				Restart:            true,
				Boot:               VMBootConnected,
				Pending:            pending,
				ImageDigest:        "",
				GuestCWD:           mounts.WorkspaceMountPath,
				DockerReadyTimeout: testReadinessTimeout,
				DaemonReadyTimeout: testReadinessTimeout,
				Seams:              seams,
			},
		); err != nil {
			t.Fatalf("SetUpSandbox: %v", err)
		}
		if len(events) != 0 {
			t.Errorf("hook commands = %v, want no ready hook after losing ownership", events)
		}
		if len(*daemonCalls) != 1 {
			t.Errorf("daemon launches = %d, want one forced restart before ownership was lost", len(*daemonCalls))
		}
		if completions != 0 {
			t.Errorf("pending completion calls = %d, want none after losing ownership", completions)
		}
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "no longer owned") {
			t.Errorf("warnings = %v, want the lost-ownership warning", ui.WarnCalls)
		}
	})
}

// bootEventSandbox records the Docker Shell probes in the shared event stream
// so a flow test can assert the boot-stage ordering.
type bootEventSandbox struct {
	*msbtest.MockSandbox

	events *[]string
}

func (s bootEventSandbox) Shell(
	ctx context.Context, command string, req msb.ExecRequest,
) (msb.ShellResult, error) {
	if command == dockerdBinaryCheckCmd {
		*s.events = append(*s.events, "dockerd-check")
	}
	return s.MockSandbox.Shell(ctx, command, req)
}

func (s bootEventSandbox) Exec(
	ctx context.Context, command string, args []string, req msb.ExecRequest,
) (msb.ShellResult, error) {
	if command == guest.HelperPath && slices.Contains(args, "http://localhost/_ping") {
		*s.events = append(*s.events, "docker-ready-probe")
	}
	return s.MockSandbox.Exec(ctx, command, args, req)
}

// TestSetUpSandboxRunsHookPhasesInBootOrder pins the boot pipeline insertion
// points: startup hooks before dockerd, docker hooks after the engine probe and
// before the daemon, and ready hooks after the daemon probe.
func TestSetUpSandboxRunsHookPhasesInBootOrder(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	var events []string
	seams := SetupSeams{
		DaemonHealth: func(_ context.Context, _ msb.Sandbox, req guest.HTTPRequest) (string, int, error) {
			if agenttest.IsOpencode2DaemonHealthRequest(req) {
				events = append(events, "daemon-health")
				return `{"healthy":true,"version":"test"}`, 0, nil
			}
			return "", 0, nil
		},
	}
	seams.HookInteractive = func() bool { return false }
	sb := &bootEventSandbox{
		MockSandbox: &msbtest.MockSandbox{
			Name_:    "vm",
			FSValue_: newSetupTestFS(nil),
			ShellOut: map[string]msb.ShellResult{
				dockerdBinaryCheckCmd: msbtest.NewTestResult(true, 0, "", "", nil),
			},
			ExecStreamFn: func(_ context.Context, command string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
				switch command {
				case "/home/dev/.startup.sh":
					events = append(events, "startup-hook")
				case "/home/dev/.docker.sh":
					events = append(events, "docker-hook")
				case "/home/dev/.ready.sh":
					events = append(events, "ready-hook")
				}
				return msbtest.NewScriptedStreamHandle(msb.StreamEvent{Kind: msb.StreamEventExited}), nil
			},
		},
		events: &events,
	}
	ui := termiotest.NewTestMock(t)
	cfs := &reprovision.ConfigFiles{Hooks: []homeconfig.HookSpec{
		{Target: "/home/dev/.startup.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseStartup},
		{Target: "/home/dev/.docker.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseDocker},
		{Target: "/home/dev/.ready.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseReady},
	}}

	if err := setUpOpencodeSandbox(t, sb, cfs, &ui, VMBootStarted, seams); err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}
	want := []string{
		"startup-hook",
		"dockerd-check",
		"docker-ready-probe",
		"docker-hook",
		"daemon-health",
		"ready-hook",
	}
	if diff := cmp.Diff(want, events); diff != "" {
		t.Errorf("events = %v, want %v (-want +got):\n%s", events, want, diff)
	}
}

// TestSetUpSandboxWarnsAndRunsDockerHookWhenDockerIsOff pins that an image
// without dockerd still runs docker-phase hooks, each preceded by a warning
// naming the missing engine.
func TestSetUpSandboxWarnsAndRunsDockerHookWhenDockerIsOff(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	seams := healthyOpencodeDaemon(t)
	seams.HookInteractive = func() bool { return false }
	sb := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: newSetupTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	ui := termiotest.NewTestMock(t)
	cfs := &reprovision.ConfigFiles{Hooks: []homeconfig.HookSpec{
		{Target: "/home/dev/.docker.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseDocker},
	}}

	if err := setUpOpencodeSandbox(t, sb, cfs, &ui, VMBootStarted, seams); err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}
	if sb.ExecStreamCmd != "/home/dev/.docker.sh" {
		t.Errorf("docker hook ExecStreamCmd = %q, want the docker hook to run without Docker", sb.ExecStreamCmd)
	}
	wantWarn := "docker hook /home/dev/.docker.sh: the runner image has no Docker engine; running it anyway"
	if !slices.Contains(ui.WarnCalls, wantWarn) {
		t.Errorf("warnings = %v, want %q", ui.WarnCalls, wantWarn)
	}
}

// TestSetUpSandboxSkipsDockerPhaseHooksWhenDockerdFails pins that a dockerd
// startup failure aborts setup before any docker- or ready-phase hook runs.
func TestSetUpSandboxSkipsDockerPhaseHooksWhenDockerdFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	shellErr := errors.New("dockerd binary check failed")
	calls := &[]msbtest.MockDetachedCall{}
	sb := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          newSetupTestFS(nil),
		ShellErr:          shellErr,
		ExecDetachedCalls: calls,
	}
	ui := termiotest.NewTestMock(t)
	cfs := &reprovision.ConfigFiles{Hooks: []homeconfig.HookSpec{
		{Target: "/home/dev/.docker.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseDocker},
		{Target: "/home/dev/.ready.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseReady},
	}}

	err := setUpOpencodeSandbox(t, sb, cfs, &ui, VMBootStarted, SetupSeams{
		HookInteractive: func() bool { return false },
	})
	if !errors.Is(err, shellErr) || !strings.Contains(err.Error(), "docker startup") {
		t.Fatalf("SetUpSandbox error = %v, want the docker startup failure wrapping %v", err, shellErr)
	}
	if sb.ExecStreamCmd != "" {
		t.Errorf("hook ran after dockerd failed: %q", sb.ExecStreamCmd)
	}
	if len(*calls) != 0 {
		t.Errorf("detached calls = %+v, want none after dockerd failed", *calls)
	}
}

// TestSetUpSandboxSkipsReadyPhaseHooksWhenDaemonFails pins that a daemon start
// failure aborts setup before any ready-phase hook runs.
func TestSetUpSandboxSkipsReadyPhaseHooksWhenDaemonFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	startFailed := errors.New("daemon start failed")
	seams := SetupSeams{
		DaemonHealth: func(context.Context, msb.Sandbox, guest.HTTPRequest) (string, int, error) {
			return "", 0, errors.New("daemon shell failed")
		},
		HookInteractive: func() bool { return false },
	}
	sb := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: newSetupTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
		ExecDetachedFn: func(context.Context, string, []string, msb.JobSpec) (msb.Job, error) {
			return nil, startFailed
		},
	}
	ui := termiotest.NewTestMock(t)
	cfs := &reprovision.ConfigFiles{Hooks: []homeconfig.HookSpec{
		{Target: "/home/dev/.ready.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseReady},
	}}

	err := setUpOpencodeSandbox(t, sb, cfs, &ui, VMBootStarted, seams)
	if !errors.Is(err, startFailed) {
		t.Fatalf("SetUpSandbox error = %v, want it to wrap %v", err, startFailed)
	}
	if sb.ExecStreamCmd != "" {
		t.Errorf("ready hook ran after the daemon failed: %q", sb.ExecStreamCmd)
	}
}

// TestSetUpSandboxSkipsAllHookPhasesOnConnectedVM pins that connecting to an
// already-running VM runs no hook of any phase, detached included.
func TestSetUpSandboxSkipsAllHookPhasesOnConnectedVM(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	seams := healthyOpencodeDaemon(t)
	seams.HookInteractive = func() bool { return false }
	streamCalls := 0
	calls := &[]msbtest.MockDetachedCall{}
	sb := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          newSetupTestFS(nil),
		ExecDetachedCalls: calls,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
		ExecStreamFn: func(context.Context, string, []string, msb.ExecRequest) (msb.StreamHandle, error) {
			streamCalls++
			return msbtest.NewScriptedStreamHandle(msb.StreamEvent{Kind: msb.StreamEventExited}), nil
		},
	}
	ui := termiotest.NewTestMock(t)
	cfs := &reprovision.ConfigFiles{Hooks: []homeconfig.HookSpec{
		{Target: "/home/dev/.startup.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseStartup},
		{Target: "/home/dev/.docker.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseDocker},
		{
			Target:     "/home/dev/.ready.sh",
			Source:     "x",
			HasShebang: true,
			Phase:      homeconfig.HookPhaseReady,
			Detached:   true,
		},
	}}

	if err := setUpOpencodeSandbox(t, sb, cfs, &ui, VMBootConnected, seams); err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}
	if streamCalls != 0 {
		t.Errorf("ExecStream calls = %d, want no hook stream on a connected VM", streamCalls)
	}
	if len(*calls) != 0 {
		t.Errorf("detached calls = %+v, want no hook launch on a connected VM", *calls)
	}
}

// TestSetUpSandboxLaunchesDetachedHookAndContinues pins that a booted VM
// launches a detached hook as a closed-handle runtime job and then reaches the
// daemon and target-resolution stages.
func TestSetUpSandboxLaunchesDetachedHookAndContinues(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	daemonProbes := 0
	seams := SetupSeams{
		DaemonHealth: func(_ context.Context, _ msb.Sandbox, req guest.HTTPRequest) (string, int, error) {
			if agenttest.IsOpencode2DaemonHealthRequest(req) {
				daemonProbes++
				return `{"healthy":true,"version":"test"}`, 0, nil
			}
			return "", 0, nil
		},
	}
	seams.HookInteractive = func() bool { return false }
	calls := &[]msbtest.MockDetachedCall{}
	job := &msbtest.MockJob{}
	streamCalls := 0
	sb := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: newSetupTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
		ExecDetachedCalls: calls,
		ExecDetachedFn: func(context.Context, string, []string, msb.JobSpec) (msb.Job, error) {
			return job, nil
		},
		ExecStreamFn: func(context.Context, string, []string, msb.ExecRequest) (msb.StreamHandle, error) {
			streamCalls++
			return msbtest.NewScriptedStreamHandle(msb.StreamEvent{Kind: msb.StreamEventExited}), nil
		},
	}
	ui := termiotest.NewTestMock(t)
	cfs := &reprovision.ConfigFiles{Hooks: []homeconfig.HookSpec{
		{
			Target:     "/home/dev/.vpn.sh",
			Source:     "x",
			HasShebang: true,
			Phase:      homeconfig.HookPhaseStartup,
			Detached:   true,
		},
	}}

	target, _, err := SetUpSandbox(
		context.Background(),
		SandboxSetup{
			Key:                testVMKey(),
			Sandbox:            sb,
			Agent:              opencodeResolved(t),
			ConfigFiles:        cfs,
			UI:                 &ui,
			Restart:            false,
			Boot:               VMBootStarted,
			ImageDigest:        "",
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              seams,
		},
	)
	if err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}
	if target != mounts.WorkspaceMountPath {
		t.Errorf("target = %q, want %q", target, mounts.WorkspaceMountPath)
	}
	if streamCalls != 0 {
		t.Errorf("ExecStream calls = %d, want the detached hook to skip streaming", streamCalls)
	}
	if len(*calls) != 1 {
		t.Fatalf("detached calls = %+v, want one hook launch", *calls)
	}
	got := (*calls)[0]
	if got.Cmd != "/home/dev/.vpn.sh" || !got.Spec.StdinNull {
		t.Errorf("hook launch = %+v, want %q with StdinNull", got, "/home/dev/.vpn.sh")
	}
	if !job.DidClose || job.DidKill {
		t.Errorf("job DidClose=%v DidKill=%v, want closed and not killed", job.DidClose, job.DidKill)
	}
	if daemonProbes == 0 {
		t.Error("daemon health was never probed after the detached hook")
	}
}

// writtenHomeFilesRecordPath is the record of the VM start's provisioned home
// files; the record-handover tests below pull its three operations (remove,
// read, write) apart.
const writtenHomeFilesRecordPath = "/tmp/agents-sandbox-home-files.json"

// recordHandoverFS shares one mocked sandbox filesystem between two
// SetUpSandbox invocations: both wrappers hold the same TestFS behind one
// mutex, and provisioning writes reach Contents, so a read sees what the other
// client wrote. The record's remove, read, and write fire their hooks with the
// mutex released, so a hook may park on a channel and block its own client's
// operation without stapling the other client. The read hook fires before both
// Exists and Read of the record path, since deciding the home files probes the
// path before reading it.
type recordHandoverFS struct {
	*msbtest.TestFS

	mu             *sync.Mutex
	onRecordRemove func()
	onRecordRead   func()
	onRecordWrite  func()
	onWrite        func(path string)
}

func (f *recordHandoverFS) Exists(ctx context.Context, path string) (bool, error) {
	f.mu.Lock()
	if path == writtenHomeFilesRecordPath && f.onRecordRead != nil {
		hook := f.onRecordRead
		f.mu.Unlock()
		hook()
		f.mu.Lock()
	}
	defer f.mu.Unlock()
	return f.TestFS.Exists(ctx, path)
}

func (f *recordHandoverFS) ReadString(ctx context.Context, path string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.TestFS.ReadString(ctx, path)
}

func (f *recordHandoverFS) Mkdir(ctx context.Context, path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.TestFS.Mkdir(ctx, path)
}

func (f *recordHandoverFS) Read(ctx context.Context, path string) ([]byte, error) {
	f.mu.Lock()
	if path == writtenHomeFilesRecordPath && f.onRecordRead != nil {
		hook := f.onRecordRead
		f.mu.Unlock()
		hook()
		f.mu.Lock()
	}
	defer f.mu.Unlock()
	return f.TestFS.Read(ctx, path)
}

func (f *recordHandoverFS) Write(ctx context.Context, path string, data []byte) error {
	f.mu.Lock()
	f.Contents[path] = data
	err := f.TestFS.Write(ctx, path, data)
	f.mu.Unlock()
	if err == nil && f.onWrite != nil {
		f.onWrite(path)
	}
	if path == writtenHomeFilesRecordPath && err == nil && f.onRecordWrite != nil {
		f.onRecordWrite()
	}
	return err
}

func (f *recordHandoverFS) List(ctx context.Context, path string) ([]msb.FsEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.TestFS.List(ctx, path)
}

func (f *recordHandoverFS) Remove(ctx context.Context, path string) error {
	f.mu.Lock()
	err := f.TestFS.Remove(ctx, path)
	f.mu.Unlock()
	if path == writtenHomeFilesRecordPath && err == nil && f.onRecordRemove != nil {
		f.onRecordRemove()
	}
	return err
}

func (f *recordHandoverFS) RemoveDir(ctx context.Context, path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.TestFS.RemoveDir(ctx, path)
}

func (f *recordHandoverFS) Rename(ctx context.Context, source, destination string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.TestFS.Rename(ctx, source, destination)
}

func (f *recordHandoverFS) CopyFromHost(ctx context.Context, hostPath, guestPath string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.TestFS.CopyFromHost(ctx, hostPath, guestPath)
}

func (f *recordHandoverFS) CopyToHost(ctx context.Context, guestPath, hostPath string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.TestFS.CopyToHost(ctx, guestPath, hostPath)
}

// TestSetUpSandboxWritesTheBootingRunHomeFilesWhenASecondClientAttaches pins
// the written-home-files record race: a client that attaches while another one
// boots the VM drives its own provisioning, and without mutual exclusion it
// writes the record in between the boot's removal of it and the boot's
// provisioning read — the boot then skips its home files and runs its hooks
// against the attaching client's host snapshot. The exclusive per-project lock
// closes that window: the choreography below lets the booting run park in its
// record removal and catch out only two possible interleavings — either the
// attaching client waits at the lock while the boot's window is open (the
// fixed order), or its record write landed in the window and its snapshot
// ended up in the VM home (the race), which the assertions make the test fail
// on. The choreography's waits also fail with either run's setup error or a
// bounded timeout instead of hanging, and its cleanup releases both parked
// runs and waits (bounded) for their SetUpSandbox calls to return, so no run
// can outlive the test's fixtures.
func TestSetUpSandboxWritesTheBootingRunHomeFilesWhenASecondClientAttaches(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	const hookPath = "/home/dev/.hook.sh"
	const bootingSnapshot = "#!/bin/sh\necho booting-$HOST\n"
	const attachingSnapshot = "#!/bin/sh\necho attaching-client-snapshot\n"

	sharedFS := newSetupTestFS(nil)
	storage := new(sync.Mutex)
	bootUI := termiotest.NewTestMock(t)
	attachUI := termiotest.NewTestMock(t)

	var lockHeld atomic.Bool
	var acquisitions atomic.Int32
	var forgetHeldUnderLock, readHeldUnderLock, writeHeldUnderLock bool

	forgetIssued := make(chan struct{})       // the boot removed the record; its provisioning read has not happened yet
	resumeProvisioning := make(chan struct{}) // the boot edged out of its removal park
	bootRecorded := make(chan struct{})       // the booting run's record write completed
	attachRecorded := make(chan struct{})     // the attaching client's record write completed
	attachStalled := make(chan struct{})      // the attaching client's provisioning waits at the per-project lock
	attachProceed := make(chan struct{})      // the boot freed the lock; the attaching client may provision
	bootLockReleased := make(chan struct{})
	var releaseBootLockOnce sync.Once

	bootFS := &recordHandoverFS{
		TestFS: sharedFS, mu: storage,
		onRecordRemove: func() {
			forgetHeldUnderLock = lockHeld.Load()
			close(forgetIssued)
			<-resumeProvisioning
		},
		onRecordRead: func() { readHeldUnderLock = lockHeld.Load() },
		onRecordWrite: func() {
			writeHeldUnderLock = lockHeld.Load()
			close(bootRecorded)
		},
	}
	attachFS := &recordHandoverFS{
		TestFS: sharedFS, mu: storage,
		onRecordWrite: func() { close(attachRecorded) },
	}

	lockSeam := func(options.ProjectVMKey) (func(), error) {
		if acquisitions.Add(1) > 1 {
			// The attaching client: it must not get past the lock while the
			// booting run's removal-to-read window is open.
			close(attachStalled)
			<-attachProceed
		}
		lockHeld.Store(true)
		return func() {
			lockHeld.Store(false)
			releaseBootLockOnce.Do(func() { close(bootLockReleased) })
		}, nil
	}

	bootSeams := healthyOpencodeDaemon(t)
	bootSeams.HookInteractive = func() bool { return false }
	bootSeams.ProjectVMLock = lockSeam
	attachSeams := healthyOpencodeDaemon(t)
	attachSeams.ProjectVMLock = lockSeam

	bootFailed, bootSettled := make(chan error, 1), make(chan struct{})
	attachFailed, attachSettled := make(chan error, 1), make(chan struct{})

	// The choreography must not hang on a failing run: every wait also watches
	// the runs' failure channels and carries a timeout, and the cleanup
	// releases both parked runs and waits (bounded) for both SetUpSandbox
	// calls to return, so a reported failure cannot leave a goroutine running
	// past the fixture restoration. A run reports a failure through its failed
	// channel or closes its settled channel on success, never both, so no wait
	// can mistake them.
	const choreographyTimeout = 5 * time.Second
	var unparkBoot, unparkAttach sync.Once
	var setupRuns sync.WaitGroup
	t.Cleanup(func() {
		unparkBoot.Do(func() { close(resumeProvisioning) })
		unparkAttach.Do(func() { close(attachProceed) })
		settled := make(chan struct{})
		go func() {
			setupRuns.Wait()
			close(settled)
		}()
		select {
		case <-settled:
		case <-time.After(choreographyTimeout):
			t.Errorf(
				"the two SetUpSandbox runs did not settle within %s after the choreography released them, so their goroutines may race the fixture restoration",
				choreographyTimeout,
			)
		}
	})
	awaitStep := func(step <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-step:
		case err := <-bootFailed:
			t.Fatalf("the booting run's SetUpSandbox failed (%v) while the choreography awaited %s", err, what)
		case err := <-attachFailed:
			t.Fatalf("the attaching client's SetUpSandbox failed (%v) while the choreography awaited %s", err, what)
		case <-time.After(choreographyTimeout):
			t.Fatalf("the choreography did not reach %s within %s", what, choreographyTimeout)
		}
	}
	awaitResult := func(failed chan error, settled chan struct{}, run string) error {
		t.Helper()
		select {
		case err := <-failed:
			return err
		case <-settled:
			return nil
		case <-time.After(choreographyTimeout):
			t.Fatalf("%s's SetUpSandbox did not settle within %s", run, choreographyTimeout)
			return nil
		}
	}

	setupRuns.Go(func() {
		_, _, err := SetUpSandbox(context.Background(), SandboxSetup{
			Key:     testVMKey(),
			Sandbox: &msbtest.MockSandbox{Name_: "vm", FSValue_: bootFS},
			Agent:   opencodeResolved(t),
			ConfigFiles: &reprovision.ConfigFiles{
				HomeFiles: map[string][]byte{hookPath: []byte(bootingSnapshot)},
				Hooks:     []homeconfig.HookSpec{{Target: hookPath, Source: "boot", HasShebang: true}},
			},
			UI:                 &bootUI,
			Boot:               VMBootStarted,
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              bootSeams,
		})
		if err != nil {
			bootFailed <- err
			return
		}
		close(bootSettled)
	})

	awaitStep(forgetIssued, "the booting run's record removal")

	setupRuns.Go(func() {
		_, _, err := SetUpSandbox(context.Background(), SandboxSetup{
			Key:     testVMKey(),
			Sandbox: &msbtest.MockSandbox{Name_: "vm", FSValue_: attachFS},
			Agent:   opencodeResolved(t),
			ConfigFiles: &reprovision.ConfigFiles{
				HomeFiles: map[string][]byte{hookPath: []byte(attachingSnapshot)},
			},
			UI:                 &attachUI,
			Boot:               VMBootConnected,
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              attachSeams,
		})
		if err != nil {
			attachFailed <- err
			return
		}
		close(attachSettled)
	})

	raceReproduced := false
	select {
	case <-attachStalled: // the boot's window was defended: the attaching client never entered the record region
		unparkBoot.Do(func() { close(resumeProvisioning) })
		// The boot rewrote the record inside its own open window and freed the
		// per-project lock first; only then may the attaching client proceed.
		awaitStep(bootRecorded, "the booting run's record write")
		awaitStep(bootLockReleased, "the booting run's release of the project lock")
		unparkAttach.Do(func() { close(attachProceed) })
	case <-attachRecorded: // the race: a record write landed inside the boot's open window
		raceReproduced = true
		unparkBoot.Do(func() { close(resumeProvisioning) })
	case err := <-bootFailed:
		t.Fatalf(
			"the booting run's SetUpSandbox failed (%v) before the choreography reached the attaching client's lock park or its record write",
			err,
		)
	case err := <-attachFailed:
		t.Fatalf(
			"the attaching client's SetUpSandbox failed (%v) before the choreography reached its lock park or its record write",
			err,
		)
	case <-time.After(choreographyTimeout):
		t.Fatalf(
			"the choreography did not reach the attaching client's lock park or its record write within %s",
			choreographyTimeout,
		)
	}

	if err := awaitResult(bootFailed, bootSettled, "the booting run"); err != nil {
		t.Errorf("the booting run's SetUpSandbox = %v, want nil", err)
	}
	if err := awaitResult(attachFailed, attachSettled, "the attaching client"); err != nil {
		t.Errorf("the attaching client's SetUpSandbox = %v, want nil", err)
	}

	if raceReproduced {
		t.Errorf(
			"the attaching client wrote the written-home-files record while the booting run was parked between its removal and its provisioning read, so the booting run skipped its own home files and runs its hooks against the attaching client's host snapshot",
		)
	}
	if !forgetHeldUnderLock || !readHeldUnderLock || !writeHeldUnderLock {
		t.Errorf(
			"the written-home-files handover did not run under the per-project lock; removal/read/write held = %v/%v/%v, want all true",
			forgetHeldUnderLock,
			readHeldUnderLock,
			writeHeldUnderLock,
		)
	}
	if lockHeld.Load() {
		t.Error("the project lock is still held after both SetUpSandbox calls returned")
	}
	if got := string(sharedFS.Writes[hookPath]); got != bootingSnapshot {
		t.Errorf("the VM home hook script = %q, want the booting run's snapshot %q", got, bootingSnapshot)
	}
}

// TestSetUpSandboxFailsWhenTheProjectLockCannotBeAcquired pins the fail-closed
// guard: a failed per-project flock acquisition fails the setup and provisions
// nothing, so the written-home-files handover never runs without the lock.
func TestSetUpSandboxFailsWhenTheProjectLockCannotBeAcquired(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	lockErr := errors.New("lock held elsewhere")
	fs := newSetupTestFS(nil)
	seams := healthyOpencodeDaemon(t)
	seams.ProjectVMLock = func(options.ProjectVMKey) (func(), error) { return nil, lockErr }

	_, _, err := SetUpSandbox(context.Background(), SandboxSetup{
		Key:         testVMKey(),
		Sandbox:     &msbtest.MockSandbox{Name_: "vm", FSValue_: fs},
		Agent:       opencodeResolved(t),
		ConfigFiles: &reprovision.ConfigFiles{HomeFiles: map[string][]byte{"/home/dev/.a": []byte("a")}},
		UI:          &termiotest.Mock{},
		Boot:        VMBootConnected,
		GuestCWD:    mounts.WorkspaceMountPath,
		Seams:       seams,
	})

	if !errors.Is(err, lockErr) || !strings.Contains(err.Error(), "acquire project flock") {
		t.Errorf("SetUpSandbox error = %v, want the wrapped lock acquire failure", err)
	}
	if len(fs.Writes) != 0 {
		t.Errorf("writes = %q, want the provisioning to be skipped", fs.Writes)
	}
}

// placement of the same contract: the record's removal (a boot-scoped run
// starts rewriting every home file), the provisioning's read of the record
// that decides them, and the provisioning's write of the record at the end
// each run while the exclusive per-project lock is held, so a client
// attaching during another's boot cannot write the record in between
// (TestSetUpSandboxWritesTheBootingRunHomeFilesWhenASecondClientAttaches).
func TestSetUpSandboxProvisionsTheWrittenHomeFilesUnderTheProjectLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	const hookPath = "/home/dev/.hook.sh"
	const snapshot = "#!/bin/sh"

	ui := termiotest.NewTestMock(t)
	var lockHeld atomic.Bool
	heldAt := map[string]bool{}
	fs := &recordHandoverFS{
		TestFS: newSetupTestFS(nil), mu: new(sync.Mutex),
		onRecordRemove: func() { heldAt["remove"] = lockHeld.Load() },
		onRecordRead:   func() { heldAt["read"] = lockHeld.Load() },
		onRecordWrite:  func() { heldAt["write"] = lockHeld.Load() },
	}
	seams := healthyOpencodeDaemon(t)
	seams.HookInteractive = func() bool { return false }
	seams.ProjectVMLock = func(options.ProjectVMKey) (func(), error) {
		lockHeld.Store(true)
		return func() { lockHeld.Store(false) }, nil
	}

	if _, _, err := SetUpSandbox(context.Background(), SandboxSetup{
		Key:     testVMKey(),
		Sandbox: &msbtest.MockSandbox{Name_: "vm", FSValue_: fs},
		Agent:   opencodeResolved(t),
		ConfigFiles: &reprovision.ConfigFiles{
			HomeFiles: map[string][]byte{hookPath: []byte(snapshot)},
			Hooks:     []homeconfig.HookSpec{{Target: hookPath, Source: "x", HasShebang: true}},
		},
		UI:                 &ui,
		Boot:               VMBootStarted,
		GuestCWD:           mounts.WorkspaceMountPath,
		DockerReadyTimeout: testReadinessTimeout,
		DaemonReadyTimeout: testReadinessTimeout,
		Seams:              seams,
	}); err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}

	for _, op := range []string{"remove", "read", "write"} {
		if !heldAt[op] {
			t.Errorf("the written-home-files record %s ran outside the exclusive per-project lock", op)
		}
	}
	if lockHeld.Load() {
		t.Error("the project lock is still held after SetUpSandbox returned")
	}
	if string(fs.Writes[hookPath]) != snapshot {
		t.Errorf("the VM home hook script = %q, want %q", fs.Writes[hookPath], snapshot)
	}
}

// TestSetUpSandboxSerializesBootSetupRuns pins the #1633 race: two runs that
// owe the boot setup must not rewrite the provisioned hook scripts while the
// first is still running its hooks. The first run parks inside its first
// startup hook; the second must block at the boot-setup lock before it forgets
// or rewrites the home files, printing one wait note. Without that lock the
// second run rewrites the shared VM home, so the first run's second hook
// executes the second run's snapshot.
//
//nolint:gocyclo,cyclop // the choreography has explicit branches for each interleaving
func TestSetUpSandboxSerializesBootSetupRuns(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	const (
		firstHook      = "/home/dev/.01-first.sh"
		secondHook     = "/home/dev/.02-second.sh"
		firstSnapshot  = "#!/bin/sh\necho first\n"
		secondSnapshot = "#!/bin/sh\necho second\n"
		waitNotice     = "Waiting for another agents-sandbox run to finish the project VM's boot setup…"
	)

	sharedFS := newSetupTestFS(nil)
	storage := new(sync.Mutex)
	bootFS := &recordHandoverFS{TestFS: sharedFS, mu: storage}
	secondFS := &recordHandoverFS{TestFS: sharedFS, mu: storage}
	readScript := func(path string) string {
		storage.Lock()
		defer storage.Unlock()
		return string(sharedFS.Contents[path])
	}

	firstHookStarted := make(chan struct{})
	releaseFirstHook := make(chan struct{})
	secondHookStarted := make(chan struct{})
	var releaseFirstOnce sync.Once
	releaseFirst := func() { releaseFirstOnce.Do(func() { close(releaseFirstHook) }) }

	var firstExecutedSecond, secondExecutedFirst string
	firstSB := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: bootFS,
		ExecStreamFn: func(_ context.Context, command string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
			if command == firstHook {
				close(firstHookStarted)
				<-releaseFirstHook
			}
			if command == secondHook {
				firstExecutedSecond = readScript(secondHook)
			}
			return msbtest.NewScriptedStreamHandle(msb.StreamEvent{Kind: msb.StreamEventExited}), nil
		},
	}
	var secondHookOnce sync.Once
	secondSB := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: secondFS,
		ExecStreamFn: func(_ context.Context, command string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
			if command == firstHook {
				secondExecutedFirst = readScript(firstHook)
				secondHookOnce.Do(func() { close(secondHookStarted) })
			}
			return msbtest.NewScriptedStreamHandle(msb.StreamEvent{Kind: msb.StreamEventExited}), nil
		},
	}

	bootLockToken := make(chan struct{}, 1)
	bootLockToken <- struct{}{}
	secondWait := make(chan struct{})
	var secondWaitOnce sync.Once
	lockSeam := func(ctx context.Context, _ options.ProjectVMKey, onWait func()) (func(), error) {
		select {
		case <-bootLockToken:
			return func() { bootLockToken <- struct{}{} }, nil
		default:
		}
		if onWait != nil {
			onWait()
		}
		secondWaitOnce.Do(func() { close(secondWait) })
		select {
		case <-bootLockToken:
			return func() { bootLockToken <- struct{}{} }, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	bootSeams := healthyOpencodeDaemon(t)
	bootSeams.HookInteractive = func() bool { return false }
	bootSeams.ProjectVMLock = noProjectVMLock
	bootSeams.BootSetupLock = lockSeam
	secondSeams := healthyOpencodeDaemon(t)
	secondSeams.HookInteractive = func() bool { return false }
	secondSeams.ProjectVMLock = noProjectVMLock
	secondSeams.BootSetupLock = lockSeam

	configFor := func(snapshot string) *reprovision.ConfigFiles {
		return &reprovision.ConfigFiles{
			HomeFiles: map[string][]byte{
				firstHook:  []byte(snapshot),
				secondHook: []byte(snapshot),
			},
			Hooks: []homeconfig.HookSpec{
				{Target: firstHook, Source: "x", HasShebang: true},
				{Target: secondHook, Source: "x", HasShebang: true},
			},
			Modes: map[string]os.FileMode{firstHook: 0o700, secondHook: 0o700},
		}
	}
	bootUI := termiotest.NewTestMock(t)
	secondUI := termiotest.NewTestMock(t)

	firstFailed, firstSettled := make(chan error, 1), make(chan struct{})
	secondFailed, secondSettled := make(chan error, 1), make(chan struct{})
	var runs sync.WaitGroup
	const choreographyTimeout = 5 * time.Second
	t.Cleanup(func() {
		releaseFirst()
		settled := make(chan struct{})
		go func() {
			runs.Wait()
			close(settled)
		}()
		select {
		case <-settled:
		case <-time.After(choreographyTimeout):
			t.Errorf(
				"the two SetUpSandbox runs did not settle within %s after the choreography released them",
				choreographyTimeout,
			)
		}
	})

	runs.Go(func() {
		_, _, err := SetUpSandbox(context.Background(), SandboxSetup{
			Key:                testVMKey(),
			Sandbox:            firstSB,
			Agent:              opencodeResolved(t),
			ConfigFiles:        configFor(firstSnapshot),
			UI:                 &bootUI,
			Boot:               VMBootStarted,
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              bootSeams,
		})
		if err != nil {
			firstFailed <- err
			return
		}
		close(firstSettled)
	})

	select {
	case <-firstHookStarted:
	case err := <-firstFailed:
		t.Fatalf("the first run's SetUpSandbox failed before its first hook: %v", err)
	case <-time.After(choreographyTimeout):
		t.Fatalf("the first run did not reach its first startup hook within %s", choreographyTimeout)
	}

	runs.Go(func() {
		_, _, err := SetUpSandbox(context.Background(), SandboxSetup{
			Key:                testVMKey(),
			Sandbox:            secondSB,
			Agent:              opencodeResolved(t),
			ConfigFiles:        configFor(secondSnapshot),
			UI:                 &secondUI,
			Boot:               VMBootStarted,
			GuestCWD:           mounts.WorkspaceMountPath,
			DockerReadyTimeout: testReadinessTimeout,
			DaemonReadyTimeout: testReadinessTimeout,
			Seams:              secondSeams,
		})
		if err != nil {
			secondFailed <- err
			return
		}
		close(secondSettled)
	})

	raceReproduced := false
	select {
	case <-secondWait:
		if got := readScript(secondHook); got != firstSnapshot {
			t.Errorf(
				"the waiting run rewrote the hook script before acquiring the boot-setup lock: %q, want %q",
				got,
				firstSnapshot,
			)
		}
	case <-secondHookStarted:
		raceReproduced = true
	case err := <-firstFailed:
		t.Fatalf("the first run's SetUpSandbox failed while the second started: %v", err)
	case err := <-secondFailed:
		t.Fatalf("the second run's SetUpSandbox failed before it waited or ran a hook: %v", err)
	case <-time.After(choreographyTimeout):
		t.Fatalf(
			"the second run neither waited for the boot-setup lock nor started its hook within %s",
			choreographyTimeout,
		)
	}

	releaseFirst()
	await := func(failed chan error, settled chan struct{}, run string) error {
		t.Helper()
		select {
		case err := <-failed:
			return err
		case <-settled:
			return nil
		case <-time.After(choreographyTimeout):
			t.Fatalf("%s's SetUpSandbox did not settle within %s", run, choreographyTimeout)
			return nil
		}
	}
	if err := await(firstFailed, firstSettled, "the first run"); err != nil {
		t.Errorf("the first run's SetUpSandbox = %v, want nil", err)
	}
	if err := await(secondFailed, secondSettled, "the second run"); err != nil {
		t.Errorf("the second run's SetUpSandbox = %v, want nil", err)
	}

	if raceReproduced {
		t.Errorf(
			"the second boot-owing run rewrote the hook scripts while the first was still running its hooks, so the first run's next hook executed the second run's snapshot",
		)
	}
	if got, want := firstExecutedSecond, firstSnapshot; got != want {
		t.Errorf("the first run's second hook executed %q, want its own snapshot %q", got, want)
	}
	if got, want := secondExecutedFirst, secondSnapshot; got != want {
		t.Errorf("the second run's hook executed %q, want its own snapshot %q", got, want)
	}
	waitNotes := 0
	for _, call := range secondUI.InfoCalls {
		if call == waitNotice {
			waitNotes++
		}
	}
	if waitNotes != 1 {
		t.Errorf(
			"the second run printed the boot-setup wait note %d times, want once (info calls %v)",
			waitNotes,
			secondUI.InfoCalls,
		)
	}
}

// TestSetUpSandboxHoldsTheBootSetupLockThroughReadyHooksAndProvisioning pins
// that a boot-scoped run takes the boot-setup lock before the written-home-files
// handover (before the ensure-vm lock it nests inside) and keeps it through the
// ready hooks, releasing it when setup returns.
func TestSetUpSandboxHoldsTheBootSetupLockThroughReadyHooksAndProvisioning(t *testing.T) {
	const hookPath = "/home/dev/.ready.sh"
	for name, tc := range map[string]struct {
		boot    VMBoot
		pending LiveModifyPending
	}{
		"booted VM": {boot: VMBootStarted},
		"pending mount record": {
			boot: VMBootConnected,
			pending: ownedPendingLiveModify(
				LiveModifyMounts, "mount-token", func() error { return nil },
			),
		},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			var lockHeld atomic.Bool
			var acquired, released atomic.Int32
			var forgetHeld, writeHeld, hookWriteHeld, readyHookHeld, projectLockSawBootLock bool
			fs := &recordHandoverFS{
				TestFS: newSetupTestFS(nil),
				mu:     new(sync.Mutex),
				onRecordRemove: func() {
					forgetHeld = lockHeld.Load()
				},
				onRecordWrite: func() {
					writeHeld = lockHeld.Load()
				},
				onWrite: func(path string) {
					if path == hookPath {
						hookWriteHeld = lockHeld.Load()
					}
				},
			}
			seams := healthyOpencodeDaemon(t)
			seams.HookInteractive = func() bool { return false }
			seams.BootSetupLock = func(context.Context, options.ProjectVMKey, func()) (func(), error) {
				acquired.Add(1)
				lockHeld.Store(true)
				return func() {
					released.Add(1)
					lockHeld.Store(false)
				}, nil
			}
			seams.ProjectVMLock = func(options.ProjectVMKey) (func(), error) {
				projectLockSawBootLock = lockHeld.Load()
				return func() {}, nil
			}
			sb := &msbtest.MockSandbox{
				Name_:    "vm",
				FSValue_: fs,
				ExecStreamFn: func(
					_ context.Context, command string, _ []string, _ msb.ExecRequest,
				) (msb.StreamHandle, error) {
					if command == hookPath {
						readyHookHeld = lockHeld.Load()
					}
					return msbtest.NewScriptedStreamHandle(
						msb.StreamEvent{Kind: msb.StreamEventExited},
					), nil
				},
			}
			ui := termiotest.NewTestMock(t)
			if _, _, err := SetUpSandbox(context.Background(), SandboxSetup{
				Key:     testVMKey(),
				Sandbox: sb,
				Agent:   opencodeResolved(t),
				ConfigFiles: &reprovision.ConfigFiles{
					HomeFiles: map[string][]byte{hookPath: []byte("#!/bin/sh\n")},
					Hooks: []homeconfig.HookSpec{{
						Target:     hookPath,
						Source:     "x",
						HasShebang: true,
						Phase:      homeconfig.HookPhaseReady,
					}},
					Modes: map[string]os.FileMode{hookPath: 0o700},
				},
				UI:                 &ui,
				Boot:               tc.boot,
				Pending:            tc.pending,
				GuestCWD:           mounts.WorkspaceMountPath,
				DockerReadyTimeout: testReadinessTimeout,
				DaemonReadyTimeout: testReadinessTimeout,
				Seams:              seams,
			}); err != nil {
				t.Fatalf("SetUpSandbox: %v", err)
			}

			if acquired.Load() != 1 || released.Load() != 1 {
				t.Errorf("boot-setup lock acquired/released = %d/%d, want 1/1", acquired.Load(), released.Load())
			}
			if lockHeld.Load() {
				t.Error("the boot-setup lock is still held after SetUpSandbox returned")
			}
			for operation, held := range map[string]bool{
				"record removal":         forgetHeld,
				"hook script write":      hookWriteHeld,
				"written-home record":    writeHeld,
				"ready hook":             readyHookHeld,
				"ensure-vm lock acquire": projectLockSawBootLock,
			} {
				if !held {
					t.Errorf("%s ran without the boot-setup lock held", operation)
				}
			}
		})
	}
}

// TestSetUpSandboxOrdinaryConnectDoesNotTakeTheBootSetupLock pins that a run
// that owes no boot setup never touches boot-setup.lock, so it neither blocks
// behind a booting run nor fails when that lock is unavailable.
func TestSetUpSandboxOrdinaryConnectDoesNotTakeTheBootSetupLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	seams := healthyOpencodeDaemon(t)
	bootLockCalled := false
	seams.BootSetupLock = func(context.Context, options.ProjectVMKey, func()) (func(), error) {
		bootLockCalled = true
		return nil, errors.New("ordinary connect must not take the boot-setup lock")
	}
	sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: newSetupTestFS(nil)}
	ui := termiotest.NewTestMock(t)
	if _, _, err := SetUpSandbox(context.Background(), SandboxSetup{
		Key:                testVMKey(),
		Sandbox:            sb,
		Agent:              opencodeResolved(t),
		ConfigFiles:        &reprovision.ConfigFiles{HomeFiles: map[string][]byte{"/home/dev/.a": []byte("a")}},
		UI:                 &ui,
		Boot:               VMBootConnected,
		GuestCWD:           mounts.WorkspaceMountPath,
		DockerReadyTimeout: testReadinessTimeout,
		DaemonReadyTimeout: testReadinessTimeout,
		Seams:              seams,
	}); err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}
	if bootLockCalled {
		t.Error("an ordinary connect took the boot-setup lock")
	}
}

// TestSetUpSandboxStopsWaitingForTheBootSetupLockWhenCanceled pins the
// interruptible wait: a run canceled while waiting for boot-setup.lock prints
// one note and fails before provisioning anything.
func TestSetUpSandboxStopsWaitingForTheBootSetupLockWhenCanceled(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	seams := healthyOpencodeDaemon(t)
	seams.BootSetupLock = func(
		lockCtx context.Context, _ options.ProjectVMKey, onWait func(),
	) (func(), error) {
		onWait()
		cancel()
		<-lockCtx.Done()
		return nil, lockCtx.Err()
	}
	fs := newSetupTestFS(nil)
	ui := termiotest.NewTestMock(t)
	_, _, err := SetUpSandbox(ctx, SandboxSetup{
		Key:                testVMKey(),
		Sandbox:            &msbtest.MockSandbox{Name_: "vm", FSValue_: fs},
		Agent:              opencodeResolved(t),
		ConfigFiles:        &reprovision.ConfigFiles{HomeFiles: map[string][]byte{"/home/dev/.a": []byte("a")}},
		UI:                 &ui,
		Boot:               VMBootStarted,
		GuestCWD:           mounts.WorkspaceMountPath,
		DockerReadyTimeout: testReadinessTimeout,
		DaemonReadyTimeout: testReadinessTimeout,
		Seams:              seams,
	})
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "acquire boot setup lock") {
		t.Fatalf("SetUpSandbox error = %v, want the wrapped context cancellation", err)
	}
	if len(fs.Writes) != 0 || len(fs.Removed) != 0 {
		t.Errorf("provisioning ran after the canceled wait: writes %v removed %v", fs.Writes, fs.Removed)
	}
	waitNotes := slices.DeleteFunc(slices.Clone(ui.InfoCalls), func(call string) bool {
		return call != bootSetupLockWaitNotice
	})
	if len(waitNotes) != 1 {
		t.Errorf("wait notes = %v, want one %q", ui.InfoCalls, bootSetupLockWaitNotice)
	}
}

// TestSetUpSandboxReleasesTheBootSetupLockOnSetupError pins that a setup error
// after acquiring the lock releases it.
func TestSetUpSandboxReleasesTheBootSetupLockOnSetupError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	seams := healthyOpencodeDaemon(t)
	var lockHeld atomic.Bool
	var releases atomic.Int32
	seams.BootSetupLock = func(context.Context, options.ProjectVMKey, func()) (func(), error) {
		lockHeld.Store(true)
		return func() {
			releases.Add(1)
			lockHeld.Store(false)
		}, nil
	}
	seams.ProjectVMLock = noProjectVMLock
	fs := removeFailingFS{newSetupTestFS(map[string][]byte{writtenHomeFilesRecordPath: []byte("{}")})}
	ui := termiotest.NewTestMock(t)
	_, _, err := SetUpSandbox(context.Background(), SandboxSetup{
		Key:                testVMKey(),
		Sandbox:            &msbtest.MockSandbox{Name_: "vm", FSValue_: fs},
		Agent:              opencodeResolved(t),
		ConfigFiles:        &reprovision.ConfigFiles{HomeFiles: map[string][]byte{"/home/dev/.a": []byte("a")}},
		UI:                 &ui,
		Boot:               VMBootStarted,
		GuestCWD:           mounts.WorkspaceMountPath,
		DockerReadyTimeout: testReadinessTimeout,
		DaemonReadyTimeout: testReadinessTimeout,
		Seams:              seams,
	})
	if !errors.Is(err, errRemoveBoom) {
		t.Fatalf("SetUpSandbox error = %v, want the failed home-record removal", err)
	}
	if releases.Load() != 1 || lockHeld.Load() {
		t.Errorf(
			"boot-setup lock releases=%d held=%v, want 1/false after a setup error",
			releases.Load(),
			lockHeld.Load(),
		)
	}
}
