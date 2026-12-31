package vm

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/homeconfig"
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

// SetUpSandbox consumes the run's already-resolved agent capabilities (the
// caller holds them) instead of re-resolving opts.Agent. The mismatched
// opts.Agent ("does-not-exist") is deliberate: production always passes the pair
// produced together at the run boundary, and this contradictory pair is the only
// way to prove SetUpSandbox reads the threaded value rather than opts.Agent —
// were it still resolving opts.Agent, an unknown name would fail here.
func TestSetUpSandboxUsesTheThreadedResolvedAgent(t *testing.T) {
	seams := healthyOpencodeDaemon(t)
	configpathstest.WithMockConfigPaths(t)
	sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: msbtest.NewTestFS(nil)}
	ui := termiotest.NewTestMock(t)

	if _, err := SetUpSandbox(
		context.Background(),
		testVMKey(),
		sb,
		opencodeResolved(t),
		withTestReadiness(options.RunOptions{Agent: "does-not-exist"}),
		seams,
		&reprovision.ConfigFiles{},
		&ui,
		false,
		VMBootConnected,
		"",
		mounts.WorkspaceMountPath,
	); err != nil {
		t.Fatalf("SetUpSandbox with a threaded resolved agent error = %v", err)
	}
}

// TestSetUpSandboxContinuesWhenProvisioningFails pins that a failed config
// write is a warning, not a setup failure: provisioning is non-disruptive.
func TestSetUpSandboxContinuesWhenProvisioningFails(t *testing.T) {
	seams := options.Seams{DaemonHealth: func(_ context.Context, _ msb.Sandbox, command string) (string, int, error) {
		if command == opencodeProvider(t).DaemonHealthCmd() {
			return `{"healthy":true,"version":"test"}`, 0, nil
		}
		return "", 0, nil
	}}

	configpathstest.WithMockConfigPaths(t)

	ui := termiotest.NewTestMock(t)
	fs := msbtest.NewTestFS(nil)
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
	if _, err := SetUpSandbox(
		context.Background(),
		testVMKey(),
		sb,
		opencodeResolved(t),
		withTestReadiness(options.RunOptions{Agent: "opencode"}),
		seams,
		cfs,
		&ui,
		false,
		VMBootStarted,
		"",
		mounts.WorkspaceMountPath,
	); err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}

	if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "provision failed") {
		t.Errorf("expected a provision-failure warning, got %v", ui.WarnCalls)
	}
}

// TestSetUpSandboxStopsWhenPathResolutionFails pins the answerless-resolution
// case: without an answer nothing can be checked against the mounts, so setup
// stops like a mount conflict instead of the provision-failed warning — and
// before the boot pipeline, so not even an answering boot hook can run scripts
// that already sit in the home.
func TestSetUpSandboxStopsWhenPathResolutionFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	seams := healthyOpencodeDaemon(t)
	seams.HookInteractive = func() bool { return false }
	streamCalls := 0
	calls := &[]msbtest.MockDetachedCall{}
	stale := "/home/dev/.config/opencode/stale.json"
	fs := msbtest.NewTestFS(map[string][]byte{stale: []byte("old")})
	sb := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          fs,
		ExecErr:           errors.New("resolve failed: could not check /home/dev: boom"),
		ExecDetachedCalls: calls,
		ExecStreamFn: func(context.Context, string, []string, msb.ExecRequest) (msb.StreamHandle, error) {
			streamCalls++
			return msbtest.NewScriptedStreamHandle(msb.StreamEvent{Kind: msb.StreamEventExited}), nil
		},
	}
	ui := termiotest.NewTestMock(t)
	cfs := &reprovision.ConfigFiles{
		Remove:     []string{stale},
		HomeFiles:  map[string][]byte{"/home/dev/.config/opencode/new.json": []byte("new")},
		MergedPath: "/home/dev/.config/opencode/opencode.jsonc",
		Hooks: []homeconfig.HookSpec{
			{Target: "/home/dev/.startup.sh", Source: "x", HasShebang: true},
		},
	}

	target, err := SetUpSandbox(
		context.Background(),
		testVMKey(),
		sb,
		opencodeResolved(t),
		withTestReadiness(options.RunOptions{Agent: "opencode"}),
		seams,
		cfs,
		&ui,
		false,
		VMBootStarted,
		"",
		mounts.WorkspaceMountPath,
	)
	if !errors.Is(err, reprovision.ErrPathResolution) {
		t.Fatalf("SetUpSandbox error = %v, want the failed-path-resolution failure", err)
	}
	for _, want := range []string{
		"provisioning paths could not be checked against the mounts",
		"resolve failed: could not check /home/dev: boom",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("SetUpSandbox error %q missing %q", err, want)
		}
	}
	if target != "" {
		t.Errorf("SetUpSandbox target = %q, want none before the failed resolution", target)
	}
	if len(fs.Writes) != 0 || len(fs.Mkdirs) != 0 {
		t.Errorf("SetUpSandbox provisioned the VM: writes %v, mkdirs %v", fs.Writes, fs.Mkdirs)
	}
	if streamCalls != 0 {
		t.Errorf("ExecStream calls = %d, want no boot hook after a failed resolution", streamCalls)
	}
	if len(*calls) != 0 {
		t.Errorf("detached calls = %+v, want no boot hook after a failed resolution", *calls)
	}
	if strings.Contains(strings.Join(ui.WarnCalls, "\n"), "provision failed") {
		t.Errorf(
			"warnings = %v, want no provision-failed warning for a failed resolution",
			ui.WarnCalls,
		)
	}
}

// TestSetUpSandboxReportsADaemonThatCannotStart pins that an unhealthy daemon
// that cannot be started fails the setup with the start's cause.
func TestSetUpSandboxReportsADaemonThatCannotStart(t *testing.T) {
	startFailed := errors.New("daemon start failed")
	seams := options.Seams{DaemonHealth: func(_ context.Context, _ msb.Sandbox, _ string) (string, int, error) {
		return "", 0, errors.New("daemon shell failed")
	}}

	ui := termiotest.NewTestMock(t)
	sb := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: msbtest.NewTestFS(nil),
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
		ExecDetachedFn: func(context.Context, string, []string, msb.JobSpec) (msb.Job, error) {
			return nil, startFailed
		},
	}

	configpathstest.WithMockConfigPaths(t)
	cfs := &reprovision.ConfigFiles{}
	_, err := SetUpSandbox(
		context.Background(),
		testVMKey(),
		sb,
		opencodeResolved(t),
		withTestReadiness(options.RunOptions{Agent: "opencode"}),
		seams,
		cfs,
		&ui,
		false,
		VMBootConnected,
		"",
		mounts.WorkspaceMountPath,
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
			fs := msbtest.NewTestFS(map[string][]byte{path: []byte("old")})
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
			fs := msbtest.NewTestFS(map[string][]byte{agentSourcePath: []byte(state.AgentSourceUser + "\n")})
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
		FSValue_:          msbtest.NewTestFS(nil),
		ShellErr:          shellErr,
		ExecDetachedCalls: calls,
	}
	ui := termiotest.NewTestMock(t)
	// An unhealthy daemon would be probed and launched if the setup went on.
	probes := 0
	seams := options.Seams{DaemonHealth: func(context.Context, msb.Sandbox, string) (string, int, error) {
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
	sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: msbtest.NewTestFS(nil)}
	ui := termiotest.NewTestMock(t)
	cfs := &reprovision.ConfigFiles{
		Keys:  []string{"/home/dev/.config/example"},
		Hooks: []homeconfig.HookSpec{{Target: "/home/dev/.hello.sh", Source: "x", HasShebang: true}},
	}

	if err := setUpOpencodeSandbox(t, sb, cfs, &ui, VMBootStarted, seams); err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}
	if _, err := SetUpSandbox(
		context.Background(),
		testVMKey(),
		sb,
		opencodeResolved(t),
		withTestReadiness(options.RunOptions{Agent: "opencode"}),
		seams,
		cfs,
		&ui,
		true,
		VMBootConnected,
		"",
		mounts.WorkspaceMountPath,
	); err != nil {
		t.Fatalf("SetUpSandbox (restart): %v", err)
	}

	for _, want := range []struct {
		calls   []string
		message string
	}{
		{ui.VerboseCalls, "expected config files: [/home/dev/.config/example]"},
		{ui.InfoCalls, "running startup hook /home/dev/.hello.sh (as dev, via /home/dev/.hello.sh)"},
		{ui.InfoCalls, "opencode serve restarting…"},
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
	seams := options.Seams{DaemonHealth: func(_ context.Context, _ msb.Sandbox, command string) (string, int, error) {
		if command != opencodeProvider(t).DaemonHealthCmd() {
			return "", 0, nil
		}
		probes++
		if probes == 1 {
			return "", 1, nil // a fresh boot has no daemon yet
		}
		return `{"healthy":true,"version":"test"}`, 0, nil
	}}
	seams.HookInteractive = func() bool { return false }

	var shellCalls []string
	calls := &[]msbtest.MockDetachedCall{}
	// The readiness probe after a launch would make a plain "was the health
	// command ever run" check pass on the restart path too, so record whether
	// the launch followed a pre-check.
	launchedAfterPreCheck := false
	sb := &msbtest.MockSandbox{
		Name_:             "test-vm",
		FSValue_:          msbtest.NewTestFS(nil),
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

	if _, err := SetUpSandbox(
		context.Background(),
		testVMKey(),
		sb,
		opencodeResolved(t),
		withTestReadiness(options.RunOptions{Agent: "opencode"}),
		seams,
		cfs,
		&ui,
		true, // the plan asked for a daemon restart
		VMBootStarted,
		"",
		mounts.WorkspaceMountPath,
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
	if (*calls)[0].Cmd != "opencode" {
		t.Errorf("launched %q, want the opencode daemon", (*calls)[0].Cmd)
	}
	if slices.ContainsFunc(ui.InfoCalls, func(call string) bool { return strings.Contains(call, "serve restarting") }) {
		t.Errorf("a VM this run booted reported a daemon restart: %v", ui.InfoCalls)
	}
}

func TestSetUpSandboxRestartsDaemonsOnReuseDecision(t *testing.T) {
	seams := options.Seams{DaemonHealth: func(_ context.Context, _ msb.Sandbox, _ string) (string, int, error) {
		return `{"healthy":true,"version":"x"}`, 0, nil
	}}

	var shellCalls []string
	calls := &[]msbtest.MockDetachedCall{}
	fs := msbtest.NewTestFS(nil)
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
	target, err := SetUpSandbox(
		context.Background(),
		testVMKey(),
		sb,
		opencodeResolved(t),
		withTestReadiness(options.RunOptions{Agent: "opencode"}),
		seams,
		cfs,
		&ui,
		true,
		VMBootConnected,
		"",
		mounts.WorkspaceMountPath,
	)
	if err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}
	if target == "" {
		t.Error("expected a resolved target")
	}
	if len(*calls) != 1 {
		t.Errorf("expected opencode serve restart on restartDaemons=true, got %+v", *calls)
	}
	assertDetachedHelperLaunch(t, *calls, "opencode")
	// Only the daemon is restarted: the boot guard already keeps startup hooks
	// off a connected VM (TestSetUpSandboxRunsHooksOnlyOnBoot), while a restart
	// branch that fell through to the boot path would start Docker here.
	if slices.Contains(shellCalls, dockerdBinaryCheckCmd) {
		t.Errorf("Docker startup was attempted on the daemon restart path (shell calls %v)", shellCalls)
	}
}

// TestSetUpSandboxSkipsRestartOnProvisionError verifies that when a daemon
// restart is warranted (restart=true) but provisioning the updated config
// fails, the running daemon is preserved: restartDaemons is not called and no
// daemon commands are issued, but a target is still returned.
func TestSetUpSandboxSkipsRestartOnProvisionError(t *testing.T) {
	var commands []string
	seams := options.Seams{DaemonHealth: func(_ context.Context, _ msb.Sandbox, command string) (string, int, error) {
		commands = append(commands, command)
		if command == opencodeProvider(t).DaemonHealthCmd() {
			return `{"healthy":true,"version":"x"}`, 0, nil
		}
		return "", 0, nil
	}}

	configpathstest.WithMockConfigPaths(t)

	ui := termiotest.NewTestMock(t)
	fs := msbtest.NewTestFS(nil)
	fs.WriteErr = errors.New("write denied")
	sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: fs}

	cfs := &reprovision.ConfigFiles{
		HasSnippets: true, Merged: []byte(`{"model":"x"}`), MergedPath: "/home/dev/.config/opencode/opencode.jsonc",
	}
	target, err := SetUpSandbox(
		context.Background(),
		testVMKey(),
		sb,
		opencodeResolved(t),
		withTestReadiness(options.RunOptions{Agent: "opencode"}),
		seams,
		cfs,
		&ui,
		true,
		VMBootConnected,
		"",
		mounts.WorkspaceMountPath,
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

// TestSetUpSandboxBootsWhenProvisionFailsDespiteRestartPlan pins the booted arm
// of the restart guard: a restart decided for a VM that was running when the
// plan read it does not short-circuit a VM this run booted, even when the
// provision write fails. The boot still runs its startup hooks, starts dockerd,
// and takes the non-forced daemon start.
func TestSetUpSandboxBootsWhenProvisionFailsDespiteRestartPlan(t *testing.T) {
	healthProbes := 0
	seams := options.Seams{DaemonHealth: func(_ context.Context, _ msb.Sandbox, command string) (string, int, error) {
		if command != opencodeProvider(t).DaemonHealthCmd() {
			return "", 0, nil
		}
		healthProbes++
		return `{"healthy":true,"version":"x"}`, 0, nil
	}}
	seams.HookInteractive = func() bool { return false }

	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	fs := msbtest.NewTestFS(nil)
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

	cfs := &reprovision.ConfigFiles{
		Hooks:       []homeconfig.HookSpec{{Target: "/home/dev/.hello.sh", Source: "x", HasShebang: true}},
		HasSnippets: true, Merged: []byte(`{"model":"x"}`), MergedPath: "/home/dev/.config/opencode/opencode.jsonc",
	}
	if _, err := SetUpSandbox(
		context.Background(),
		testVMKey(),
		sb,
		opencodeResolved(t),
		withTestReadiness(options.RunOptions{Agent: "opencode"}),
		seams,
		cfs,
		&ui,
		true, // the plan asked for a daemon restart
		VMBootStarted,
		"",
		mounts.WorkspaceMountPath,
	); err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}

	if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "provision failed") {
		t.Errorf("expected a provision-failure warning, got %v", ui.WarnCalls)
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
	fs := msbtest.NewTestFS(map[string][]byte{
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
	_, err = SetUpSandbox(
		context.Background(),
		testVMKey(),
		sb,
		opencodeResolved(t),
		withTestReadiness(options.RunOptions{Agent: "opencode"}),
		seams,
		cfs,
		ui,
		false, // restart=false (user chose "keep")
		VMBootStarted,
		"",
		mounts.WorkspaceMountPath,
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

	fs := msbtest.NewTestFS(nil)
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
			_, err := SetUpSandbox(
				context.Background(),
				testVMKey(),
				sb,
				opencodeResolved(t),
				withTestReadiness(options.RunOptions{Agent: "opencode"}),
				seams,
				cfs,
				ui,
				false,
				tc.boot,
				"",
				mounts.WorkspaceMountPath,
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

// TestSetUpSandboxRunsHooksNonInteractivelyUnderServeOnly pins that serve-only
// opts out of interactive hooks: its stdin is owned by the stop watcher, so a
// prompt could not reach a reader and the hook must run without input.
func TestSetUpSandboxRunsHooksNonInteractivelyUnderServeOnly(t *testing.T) {
	seams := healthyOpencodeDaemon(t)
	seams.HookInteractive = func() bool { return true }

	fs := msbtest.NewTestFS(nil)
	sb := &msbtest.MockSandbox{Name_: "test-vm", FSValue_: fs}
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	cfs := &reprovision.ConfigFiles{
		Hooks: []homeconfig.HookSpec{
			{Target: "/home/dev/.hello.sh", Source: "x", HasShebang: true},
		},
	}

	if _, err := SetUpSandbox(
		context.Background(),
		testVMKey(),
		sb,
		opencodeResolved(t),
		withTestReadiness(options.RunOptions{Agent: "opencode", ServeOnly: true}),
		seams,
		cfs,
		ui,
		false,
		VMBootStarted,
		"",
		mounts.WorkspaceMountPath,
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

	seams := healthyOpencodeDaemon(t)
	seams.HookInteractive = func() bool { return true }
	configpathstest.WithMockConfigPaths(t)
	sb := &msbtest.MockSandbox{
		Name_:    "test-vm",
		FSValue_: msbtest.NewTestFS(nil),
		AttachFn: func(ctx context.Context) (int, error) {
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

	_, err := SetUpSandbox(
		context.Background(),
		testVMKey(),
		sb,
		opencodeResolved(t),
		withTestReadiness(options.RunOptions{Agent: "opencode"}),
		seams,
		cfs,
		ui,
		false,
		VMBootStarted,
		"",
		mounts.WorkspaceMountPath,
	)
	var exitErr *ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("SetUpSandbox error = %v, want an *ExitError", err)
	}
	if exitErr.Code != 130 {
		t.Errorf("exit code = %d, want 130", exitErr.Code)
	}
}

func TestSetUpSandboxReturnsGuestCWD(t *testing.T) {
	seams := healthyOpencodeDaemon(t)

	fs := msbtest.NewTestFS(nil)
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
	target, err := SetUpSandbox(
		context.Background(),
		testVMKey(),
		sb,
		opencodeResolved(t),
		withTestReadiness(options.RunOptions{Agent: "opencode"}),
		seams,
		cfs,
		ui,
		false,
		VMBootStarted,
		"",
		"/workspace/sub",
	)
	if err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}
	if target != "/workspace/sub" {
		t.Errorf("target = %q, want %q", target, "/workspace/sub")
	}
}

// TestSetUpSandboxOpensKVMOnlyWhenNestedVirtIsEnabled pins the call-site gate:
// the device step runs on any boot with nested-virt on — including a restart
// boot, whose VM may have been idle-stopped and started again — and not without
// it or on a mere attach to a running VM.
// healthyOpencodeDaemon returns options.Seams whose daemon health probe answers
// healthy, so SetUpSandbox finds the opencode daemon running and starts nothing.
func healthyOpencodeDaemon(t *testing.T) options.Seams {
	t.Helper()
	return options.Seams{DaemonHealth: func(_ context.Context, _ msb.Sandbox, command string) (string, int, error) {
		if command == opencodeProvider(t).DaemonHealthCmd() {
			return `{"healthy":true,"version":"test"}`, 0, nil
		}
		return "", 0, nil
	}}
}

func setUpOpencodeSandbox(
	t *testing.T,
	sb *msbtest.MockSandbox,
	cfs *reprovision.ConfigFiles,
	ui termio.UI,
	boot VMBoot,
	seams options.Seams,
) error {
	t.Helper()
	_, err := SetUpSandbox(
		context.Background(),
		testVMKey(),
		sb,
		opencodeResolved(t),
		withTestReadiness(options.RunOptions{Agent: "opencode"}),
		seams,
		cfs,
		ui,
		false,
		boot,
		"",
		mounts.WorkspaceMountPath,
	)
	return err
}

// opencodeMergedConfigPath is where the merged opencode config lands in the
// sandbox home (reprovision exposes it as ConfigFiles.MergedPath).
const opencodeMergedConfigPath = "/home/dev/.config/opencode/opencode.jsonc"

func setUpSandboxProvisionsConfig(t *testing.T) {
	t.Helper()
	seams := healthyOpencodeDaemon(t)

	fs := msbtest.NewTestFS(nil) // empty FS simulates a VM with empty config dir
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
	target, err := SetUpSandbox(
		context.Background(),
		testVMKey(),
		sb,
		opencodeResolved(t),
		withTestReadiness(options.RunOptions{Agent: "opencode"}),
		seams,
		cfs,
		ui,
		false,
		VMBootStarted,
		"",
		mounts.WorkspaceMountPath,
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
		sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: msbtest.NewTestFS(nil), ShellCalls: &[]string{}}
		cfs := &reprovision.ConfigFiles{SuggestedSnippetDir: "~/.config/agents-sandbox/opencode"}

		if _, err := SetUpSandbox(context.Background(), testVMKey(), sb, opencodeResolved(t),
			withTestReadiness(options.RunOptions{Agent: "opencode"}), healthyOpencodeDaemon(t), cfs, &ui, false, boot,
			"",
			mounts.WorkspaceMountPath); err != nil {
			t.Fatalf("boot %v: SetUpSandbox: %v", boot, err)
		}

		gotTip := strings.Contains(strings.Join(ui.InfoCalls, "\n"), "~/.config/agents-sandbox/opencode")
		if gotTip != wantTip {
			t.Errorf("boot %v: tip shown = %v, want %v (info: %v)", boot, gotTip, wantTip, ui.InfoCalls)
		}
	}
}

func TestSetUpSandboxShowsNoSnippetTipOnceAConfigDirExists(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: msbtest.NewTestFS(nil), ShellCalls: &[]string{}}

	if _, err := SetUpSandbox(
		context.Background(),
		testVMKey(),
		sb,
		opencodeResolved(t),
		withTestReadiness(
			options.RunOptions{Agent: "opencode"},
		),
		healthyOpencodeDaemon(t),
		&reprovision.ConfigFiles{},
		&ui,
		false,
		VMBootCreated,
		"",
		mounts.WorkspaceMountPath,
	); err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}

	if strings.Contains(strings.Join(ui.InfoCalls, "\n"), "Tip:") {
		t.Errorf("info = %v, want no tip when the agent already has a config dir", ui.InfoCalls)
	}
}

// symlinkedResolutionSandbox answers the provisioning path-resolution exec
// with the configured "<resolved>\x00<symlink>" answers, so a test can make a
// home path resolve into a mount without a real VM.
type symlinkedResolutionSandbox struct {
	*msbtest.MockSandbox

	resolutions map[string][2]string
}

func (s *symlinkedResolutionSandbox) Exec(
	ctx context.Context, command string, args []string, req msb.ExecRequest,
) (msb.ShellResult, error) {
	if !msbtest.IsPathResolutionExec(command, args) {
		return s.MockSandbox.Exec(ctx, command, args, req)
	}
	var reply strings.Builder
	for _, path := range msbtest.PathResolutionPaths(command, args) {
		pair, ok := s.resolutions[path]
		if !ok {
			pair = [2]string{path, ""}
		}
		reply.WriteString(pair[0] + "\x00" + pair[1] + "\x00")
	}
	return msbtest.NewTestResult(true, 0, reply.String(), "", nil), nil
}

// TestSetUpSandboxStopsAnAttachOnAMountConflict pins that an attach (no boot
// setup owed) still stops on a provisioning write that resolves into a mount,
// with the mount conflict's own error rather than the usual provision-failed
// warning.
func TestSetUpSandboxStopsAnAttachOnAMountConflict(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	homeFile := "/home/dev/.config/tool/cfg.toml"
	fs := msbtest.NewTestFS(map[string][]byte{})
	sb := &symlinkedResolutionSandbox{
		MockSandbox: &msbtest.MockSandbox{Name_: "vm", FSValue_: fs},
		resolutions: map[string][2]string{
			"/workspace":             {"/workspace", ""},
			"/home/dev/.config/tool": {"/workspace", "/home/dev/.config/tool"},
			homeFile: {
				"/workspace/host-data/cfg.toml",
				"/home/dev/.config/tool",
			},
		},
	}
	ui := termiotest.NewTestMock(t)

	target, err := SetUpSandbox(
		context.Background(),
		testVMKey(),
		sb,
		opencodeResolved(t),
		withTestReadiness(options.RunOptions{Agent: "opencode"}),
		options.Seams{HookInteractive: func() bool { return false }},
		&reprovision.ConfigFiles{HomeFiles: map[string][]byte{homeFile: []byte("new")}},
		&ui,
		false,
		VMBootConnected,
		"",
		mounts.WorkspaceMountPath,
	)
	if !errors.Is(err, reprovision.ErrMountConflict) {
		t.Fatalf("SetUpSandbox error = %v, want the mount conflict", err)
	}
	if target != "" {
		t.Errorf("SetUpSandbox target = %q, want none after the refused mount write", target)
	}
	if len(fs.Writes) != 0 {
		t.Errorf("SetUpSandbox wrote %v, want no writes after the refused mount write", fs.Writes)
	}
}
