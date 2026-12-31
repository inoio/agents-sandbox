package vm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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
	sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: newConnectedSetupFS(nil)}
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
	fs := newConnectedSetupFS(nil)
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

// bootSetupDoneRecordPath is the guest marker that this VM start's boot setup
// finished. It lives on the /tmp tmpfs next to the written-home-files record.
const bootSetupDoneRecordPath = "/tmp/agents-sandbox-boot-setup-done"

// newConnectedSetupFS builds a sandbox filesystem whose boot-setup marker is
// present, as on a VM whose boot setup already finished, so setup takes an
// ordinary connect unless it carries another boot-scoped obligation.
func newConnectedSetupFS(files map[string][]byte) *msbtest.TestFS {
	contents := make(map[string][]byte, len(files)+1)
	maps.Copy(contents, files)
	contents[bootSetupDoneRecordPath] = []byte("done\n")
	return newSetupTestFS(contents)
}

// TestSetUpSandboxStopsBeforeProvisioningWhenGuestHelperIsMissing pins that a
// retained pre-helper VM fails with recreation guidance before any stale path
// is removed or config is written.
func TestSetUpSandboxStopsBeforeProvisioningWhenGuestHelperIsMissing(t *testing.T) {
	seams := healthyOpencodeDaemon(t)
	configpathstest.WithMockConfigPaths(t)

	stale := "/home/dev/.config/opencode/stale.json"
	fs := msbtest.NewTestFS(map[string][]byte{
		stale:                   []byte("old"),
		bootSetupDoneRecordPath: []byte("done\n"),
	})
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

// symlinkedResolutionSandbox answers the provisioning path-resolution exec from
// resolutions (one "<resolved>\x00<symlink>" pair plus a terminator per path,
// NUL-delimited like the guest helper's answer) and delegates every other call
// to the underlying mock.
type symlinkedResolutionSandbox struct {
	*msbtest.MockSandbox

	resolutions map[string]string
}

func (s *symlinkedResolutionSandbox) Exec(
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

// TestSetUpSandboxStopsOnASymlinkedBindMountWrite pins that a provisioning
// write resolving into the /workspace bind through a home symlink is a fatal
// setup error with the conflict message — becoming not the "provision failed"
// warning: the run must not start an agent on provisioned config whose host
// bind mount was reached.
func TestSetUpSandboxStopsOnASymlinkedBindMountWrite(t *testing.T) {
	seams := healthyOpencodeDaemon(t)
	configpathstest.WithMockConfigPaths(t)

	stale := "/home/dev/.config/opencode/stale.json"
	homeFile := "/home/dev/.config/tool/cfg.toml"
	fs := newSetupTestFS(map[string][]byte{stale: []byte("old")})
	sb := &symlinkedResolutionSandbox{
		MockSandbox: &msbtest.MockSandbox{Name_: "vm", FSValue_: fs},
		resolutions: map[string]string{
			"/workspace":                 "/workspace\x00",
			stale:                        stale + "\x00",
			"/home/dev/.config/opencode": "/home/dev/.config/opencode\x00", // Dir(stale) for its entry check
			homeFile:                     "/workspace/host-data/cfg.toml\x00/home/dev/.config/tool",
			// The symlink sits on the parent directory of homeFile.
			"/home/dev/.config/tool":   "/workspace\x00/home/dev/.config/tool",
			writtenHomeFilesRecordPath: writtenHomeFilesRecordPath + "\x00",
			"/tmp":                     "/tmp\x00", // Dir of the record path, for its entry check
		},
	}
	ui := termiotest.NewTestMock(t)
	cfs := &reprovision.ConfigFiles{
		Remove:    []string{stale},
		HomeFiles: map[string][]byte{homeFile: []byte("new")},
	}

	target, outcome, err := SetUpSandbox(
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
	if !errors.Is(err, reprovision.ErrMountConflict) {
		t.Fatalf("SetUpSandbox error = %v, want the mount conflict", err)
	}
	if target != "" {
		t.Errorf("SetUpSandbox target = %q, want none before the conflict", target)
	}
	if outcome.HomeProvisioned || outcome.LauncherHomeFiles != nil {
		t.Errorf("outcome = %+v, want the zero outcome after the conflict", outcome)
	}
	if !outcome.RefusedBeforeWrite {
		t.Errorf("outcome.RefusedBeforeWrite = false, want the conflict marked as before the first write")
	}
	// A boot setup forgets which home files were written before it provisions,
	// so that the next run writes them all again.
	forgotten := []string{"/tmp/agents-sandbox-home-files.json"}
	if len(fs.Writes) != 0 || len(fs.Mkdirs) != 0 || !slices.Equal(fs.Removed, forgotten) {
		t.Errorf("SetUpSandbox mutated the VM: writes %v, mkdirs %v, removed %v",
			fs.Writes, fs.Mkdirs, fs.Removed)
	}
	if strings.Contains(strings.Join(ui.WarnCalls, "\n"), "provision failed") {
		t.Errorf("warnings = %v, want no provision-failed warning for a fatal conflict", ui.WarnCalls)
	}
	for _, want := range []string{
		`mount "/workspace" contains files the launcher would write:`,
		"via symlink /home/dev/.config/tool",
		"Mount a subdirectory instead",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("SetUpSandbox error %q missing %q", err, want)
		}
	}
}

// TestSetUpSandboxStopsWhenTheGuestHelperLacksPathResolution pins the
// running-VM case whose image predates the resolution verb: setup stops with
// recreation guidance — not the provisioning warning and continued launch with
// unjudged config — and writes nothing.
func TestSetUpSandboxStopsWhenTheGuestHelperLacksPathResolution(t *testing.T) {
	seams := healthyOpencodeDaemon(t)
	configpathstest.WithMockConfigPaths(t)

	stale := "/home/dev/.config/opencode/stale.json"
	fs := newSetupTestFS(map[string][]byte{stale: []byte("old")})
	sb := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: fs,
		ExecOut: map[string]msb.ShellResult{
			guest.HelperPath + " " + msbtest.PathResolutionVerb: msbtest.NewTestResult(
				false, guest.ExitUsage, "", "usage: agents-sandbox-guest <verb> [flags] [arguments...]", nil,
			),
		},
	}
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
	if !errors.Is(err, reprovision.ErrHelperOutdated) {
		t.Fatalf("SetUpSandbox error = %v, want the outdated-helper failure", err)
	}
	if !strings.Contains(err.Error(), "recreate the VM to adopt the current runner image") {
		t.Errorf("SetUpSandbox error = %v, want recreation guidance", err)
	}
	// A boot setup forgets which home files were written before it provisions,
	// so that the next run writes them all again.
	forgotten := []string{"/tmp/agents-sandbox-home-files.json"}
	if len(fs.Writes) != 0 || len(fs.Mkdirs) != 0 || !slices.Equal(fs.Removed, forgotten) {
		t.Errorf("SetUpSandbox mutated the VM: writes %v, mkdirs %v, removed %v",
			fs.Writes, fs.Mkdirs, fs.Removed)
	}
	if strings.Contains(strings.Join(ui.WarnCalls, "\n"), "provision failed") {
		t.Errorf(
			"warnings = %v, want no provision-failed warning for a helper that predates the resolution",
			ui.WarnCalls,
		)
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
	fs := newSetupTestFS(map[string][]byte{stale: []byte("old")})
	sb := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          fs,
		ExecDetachedCalls: calls,
		ExecOut: map[string]msb.ShellResult{
			guest.HelperPath + " " + msbtest.PathResolutionVerb: msbtest.NewTestResult(
				false, guest.ExitFailure, "", "resolve failed: could not check /home/dev: boom", nil,
			),
		},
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
			{Target: "/home/dev/.startup.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseStartup},
		},
	}

	target, outcome, err := SetUpSandbox(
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
	if outcome.HomeProvisioned || outcome.LauncherHomeFiles != nil || outcome.UnappliedHomeFiles != nil {
		t.Errorf("outcome = %+v, want the zero outcome after the failed resolution", outcome)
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
	seams := SetupSeams{
		DaemonHealth: func(_ context.Context, _ msb.Sandbox, _ guest.HTTPRequest) (string, int, error) {
			return "", 0, errors.New("daemon shell failed")
		},
	}

	ui := termiotest.NewTestMock(t)
	sb := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: newConnectedSetupFS(nil),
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
			fs := newConnectedSetupFS(map[string][]byte{path: []byte("old")})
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
	fs := newConnectedSetupFS(nil)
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
			files := map[string][]byte{agentSourcePath: []byte(state.AgentSourceUser + "\n")}
			fs := newSetupTestFS(files)
			if tc.boot == VMBootConnected {
				fs = newConnectedSetupFS(files)
			}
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
		FSValue_:          newConnectedSetupFS(nil),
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
	fs := &recordHandoverFS{TestFS: newSetupTestFS(nil), mu: new(sync.Mutex)}
	sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: fs}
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
	fs := newConnectedSetupFS(nil)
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
	fs := newConnectedSetupFS(nil)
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
	fs := newConnectedSetupFS(nil)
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

// TestSetUpSandboxRunsHooksOnlyOnBoot verifies that startup hooks run on a
// VM whose boot setup is owed (started, created, or a connected VM without the
// boot-setup marker), and are skipped when the VM was merely connected to with
// its boot-setup marker present.
func TestSetUpSandboxRunsHooksOnlyOnBoot(t *testing.T) {
	seams := healthyOpencodeDaemon(t)
	seams.HookInteractive = func() bool { return false }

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
			var fs *msbtest.TestFS
			if tc.boot == VMBootConnected {
				fs = newConnectedSetupFS(nil)
			} else {
				fs = newSetupTestFS(nil)
			}
			sb := &msbtest.MockSandbox{Name_: "test-vm", FSValue_: fs}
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
			files := map[string][]byte{"/tmp/agents-sandbox-home-files.json": []byte("{}")}
			var fs *msbtest.TestFS
			if tc.boot == VMBootConnected {
				fs = newConnectedSetupFS(files)
			} else {
				fs = newSetupTestFS(files)
			}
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
		var fs *msbtest.TestFS
		if boot == VMBootConnected {
			fs = newConnectedSetupFS(nil)
		} else {
			fs = newSetupTestFS(nil)
		}
		sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: fs, ShellCalls: &[]string{}}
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
			FSValue_:          newConnectedSetupFS(nil),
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
			FSValue_: newConnectedSetupFS(nil),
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
		fs := newConnectedSetupFS(nil)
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
		FSValue_:          newConnectedSetupFS(nil),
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
	fs := newConnectedSetupFS(nil)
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
			cur.PendingLiveModify = nil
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
	if fs.Writes[bootSetupDoneRecordPath] != nil {
		t.Error("the failed provisioning wrote the boot-setup marker")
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
}

// TestSetUpSandboxBootSetupFailureLeavesPendingRecord pins that a boot-scoped
// setup failure leaves the pending record uncompleted.
func TestSetUpSandboxBootSetupFailureLeavesPendingRecord(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	shellErr := errors.New("dockerd check failed")
	sb := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: newConnectedSetupFS(nil),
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

// TestSetUpSandboxPendingCompletionFailureWarns pins that a state transaction
// failure while committing a pending record warns and continues rather than
// failing an otherwise successful setup.
func TestSetUpSandboxPendingCompletionFailureWarns(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	sb := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          newConnectedSetupFS(nil),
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
		FSValue_:          newConnectedSetupFS(nil),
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
			FSValue_:          newConnectedSetupFS(nil),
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
			FSValue_:          newConnectedSetupFS(nil),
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
			FSValue_:          newConnectedSetupFS(nil),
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
			FSValue_:          newConnectedSetupFS(nil),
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
				return checks <= 2, nil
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
			FSValue_:          newConnectedSetupFS(nil),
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
			FSValue_:          newConnectedSetupFS(nil),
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
			FSValue_:          newConnectedSetupFS(nil),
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
		FSValue_:          newConnectedSetupFS(nil),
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

// TestSetUpSandboxSecondClientWaitsAndDoesNotRerunBootSetup pins that a run
// arriving while another run's boot setup is in progress waits on the
// boot-setup lock, re-checks the boot-setup marker, and then takes the
// ordinary connect path without rewriting the home files, rerunning hooks, or
// writing the marker. Both a second client during a booted run and two
// connected runs that both read the missing marker first run the boot setup
// once.
//
//nolint:gocyclo,cyclop // the choreography has explicit branches for each interleaving
func TestSetUpSandboxSecondClientWaitsAndDoesNotRerunBootSetup(t *testing.T) {
	for name, firstBoot := range map[string]VMBoot{
		"second client during a booted run": VMBootStarted,
		"two connected runs both owing":     VMBootConnected,
	} {
		t.Run(name, func(t *testing.T) {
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
			var markerMu sync.Mutex
			markerWrites := 0
			countMarkerWrite := func(path string) {
				if path == bootSetupDoneRecordPath {
					markerMu.Lock()
					markerWrites++
					markerMu.Unlock()
				}
			}
			var secondWrites, secondRemoved []string
			firstFS := &recordHandoverFS{TestFS: sharedFS, mu: storage, onWrite: countMarkerWrite}
			secondFS := &recordHandoverFS{
				TestFS: sharedFS,
				mu:     storage,
				onWrite: func(path string) {
					countMarkerWrite(path)
					secondWrites = append(secondWrites, path)
				},
				onRecordRemove: func() { secondRemoved = append(secondRemoved, writtenHomeFilesRecordPath) },
			}
			readScript := func(path string) string {
				storage.Lock()
				defer storage.Unlock()
				return string(sharedFS.Contents[path])
			}

			firstHookStarted := make(chan struct{})
			releaseFirstHook := make(chan struct{})
			var releaseFirstOnce sync.Once
			releaseFirst := func() { releaseFirstOnce.Do(func() { close(releaseFirstHook) }) }
			var firstSecondHookScript string
			var secondHookRuns atomic.Int32
			firstSB := &msbtest.MockSandbox{
				Name_:    "vm",
				FSValue_: firstFS,
				ExecStreamFn: func(_ context.Context, command string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
					if command == firstHook {
						close(firstHookStarted)
						<-releaseFirstHook
					}
					if command == secondHook {
						firstSecondHookScript = readScript(secondHook)
					}
					return msbtest.NewScriptedStreamHandle(msb.StreamEvent{Kind: msb.StreamEventExited}), nil
				},
			}
			secondSB := &msbtest.MockSandbox{
				Name_:    "vm",
				FSValue_: secondFS,
				ExecStreamFn: func(context.Context, string, []string, msb.ExecRequest) (msb.StreamHandle, error) {
					secondHookRuns.Add(1)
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
			firstUI := termiotest.NewTestMock(t)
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
					UI:                 &firstUI,
					Boot:               firstBoot,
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
					Boot:               VMBootConnected,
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

			select {
			case <-secondWait:
				if got := readScript(secondHook); got != firstSnapshot {
					t.Errorf(
						"the waiting run rewrote the hook script before acquiring the boot-setup lock: %q, want %q",
						got,
						firstSnapshot,
					)
				}
			case err := <-firstFailed:
				t.Fatalf("the first run's SetUpSandbox failed while the second started: %v", err)
			case err := <-secondFailed:
				t.Fatalf("the second run's SetUpSandbox failed before it waited on the lock: %v", err)
			case <-time.After(choreographyTimeout):
				t.Fatalf("the second run did not wait for the boot-setup lock within %s", choreographyTimeout)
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

			if got, want := firstSecondHookScript, firstSnapshot; got != want {
				t.Errorf("the first run's second hook executed %q, want its own snapshot %q", got, want)
			}
			if got := secondHookRuns.Load(); got != 0 {
				t.Errorf("the second run executed %d hooks, want none rerun", got)
			}
			if len(secondWrites) != 0 || len(secondRemoved) != 0 {
				t.Errorf("the second run wrote %v and removed %v, want neither", secondWrites, secondRemoved)
			}
			markerMu.Lock()
			writes := markerWrites
			markerMu.Unlock()
			if writes != 1 {
				t.Errorf("boot-setup marker writes = %d, want exactly one", writes)
			}
			storage.Lock()
			marker := string(sharedFS.Contents[bootSetupDoneRecordPath])
			storage.Unlock()
			if marker != "done\n" {
				t.Errorf("boot-setup marker = %q, want the first run's marker", marker)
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
		})
	}
}

// TestSetUpSandboxFailsWhenTheProjectLockCannotBeAcquired pins the fail-closed
// guard: a failed per-project flock acquisition fails the setup and provisions
// nothing, so the written-home-files handover never runs without the lock.
func TestSetUpSandboxFailsWhenTheProjectLockCannotBeAcquired(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	lockErr := errors.New("lock held elsewhere")
	fs := newConnectedSetupFS(nil)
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

// TestSetUpSandboxProvisionsTheWrittenHomeFilesUnderTheProjectLock pins the
// placement of the written-home-files handover contract: the record's removal
// (a boot-scoped run starts rewriting every home file), the provisioning's read
// of the record that decides them, and the provisioning's write of the record
// at the end each run while the exclusive per-project lock is held, so a client
// attaching during another's boot cannot write the record in between
// (TestSetUpSandboxSecondClientWaitsAndDoesNotRerunBootSetup).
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
			var baseFS *msbtest.TestFS
			if tc.boot == VMBootConnected {
				baseFS = newConnectedSetupFS(nil)
			} else {
				baseFS = newSetupTestFS(nil)
			}
			fs := &recordHandoverFS{
				TestFS: baseFS,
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
	sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: newConnectedSetupFS(nil)}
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

// noBootSetupLock supplies a no-op boot-setup lock for tests that are not
// about lock wait or exclusion.
func noBootSetupLock(context.Context, options.ProjectVMKey, func()) (func(), error) {
	return func() {}, nil
}

// markerWriteFailingFS fails writes of the boot-setup marker with its own
// injected cause and delegates every other path.
type markerWriteFailingFS struct {
	*msbtest.TestFS

	cause error
}

func (f markerWriteFailingFS) Write(ctx context.Context, path string, data []byte) error {
	if path == bootSetupDoneRecordPath {
		return f.cause
	}
	return f.TestFS.Write(ctx, path, data)
}

// hookWriteFailingFS fails the writes of one home-target path with its own
// injected cause and delegates the rest.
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

// TestSetUpSandboxAbortsOnBootSetupMarkerReadError pins that a boot-setup
// marker read error fails setup closed before taking the lock or provisioning,
// and never counts as a missing marker.
func TestSetUpSandboxAbortsOnBootSetupMarkerReadError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	readErr := errors.New("marker unreadable")
	fs := newConnectedSetupFS(nil)
	fs.ReadErr = readErr
	bootLockCalls := 0
	seams := healthyOpencodeDaemon(t)
	seams.BootSetupLock = func(context.Context, options.ProjectVMKey, func()) (func(), error) {
		bootLockCalls++
		return nil, errors.New("a marker read error must abort before the lock")
	}
	sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: fs}
	ui := termiotest.NewTestMock(t)
	_, _, err := SetUpSandbox(context.Background(), SandboxSetup{
		Key:     testVMKey(),
		Sandbox: sb,
		Agent:   opencodeResolved(t),
		ConfigFiles: &reprovision.ConfigFiles{
			HomeFiles: map[string][]byte{"/home/dev/.a": []byte("a")},
			Hooks:     []homeconfig.HookSpec{{Target: "/home/dev/.a", Source: "x", HasShebang: true}},
		},
		UI:                 &ui,
		Boot:               VMBootConnected,
		GuestCWD:           mounts.WorkspaceMountPath,
		DockerReadyTimeout: testReadinessTimeout,
		DaemonReadyTimeout: testReadinessTimeout,
		Seams:              seams,
	})
	if !errors.Is(err, readErr) || !strings.Contains(err.Error(), "read boot setup marker") {
		t.Fatalf("SetUpSandbox error = %v, want the wrapped boot-setup marker read error", err)
	}
	if bootLockCalls != 0 {
		t.Errorf("boot-setup lock calls = %d, want none after a marker read error", bootLockCalls)
	}
	if len(fs.Writes) != 0 || len(fs.Removed) != 0 || sb.ExecStreamCmd != "" {
		t.Errorf(
			"setup mutated state after a marker read error: writes %v removed %v hook %q",
			fs.Writes,
			fs.Removed,
			sb.ExecStreamCmd,
		)
	}
}

// TestSetUpSandboxAbortedBootSetupRerunsOnReconnect pins #1634/#1639: when a
// boot-owing run aborts after provisioning but before the ready hooks finish,
// it writes no marker, and the next connect to the still-running VM reruns the
// boot setup and writes the marker after the ready hooks.
func TestSetUpSandboxAbortedBootSetupRerunsOnReconnect(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const readyHook = "/home/dev/.ready.sh"
	sharedFS := newSetupTestFS(nil)
	storage := new(sync.Mutex)
	var hookRuns atomic.Int32
	var firstMarkers, secondMarkers []string

	firstFS := &recordHandoverFS{
		TestFS: sharedFS,
		mu:     storage,
		onWrite: func(path string) {
			if path == bootSetupDoneRecordPath {
				firstMarkers = append(firstMarkers, path)
			}
		},
	}
	firstCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	firstSB := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: firstFS,
		ExecStreamFn: func(context.Context, string, []string, msb.ExecRequest) (msb.StreamHandle, error) {
			hookRuns.Add(1)
			cancel()
			return msbtest.NewScriptedStreamHandle(msb.StreamEvent{Kind: msb.StreamEventExited}), nil
		},
	}
	seams := healthyOpencodeDaemon(t)
	seams.HookInteractive = func() bool { return false }
	seams.ProjectVMLock = noProjectVMLock
	seams.BootSetupLock = noBootSetupLock
	cfs := &reprovision.ConfigFiles{
		HomeFiles: map[string][]byte{readyHook: []byte("#!/bin/sh\n")},
		Hooks: []homeconfig.HookSpec{{
			Target:     readyHook,
			Source:     "x",
			HasShebang: true,
			Phase:      homeconfig.HookPhaseReady,
		}},
		Modes: map[string]os.FileMode{readyHook: 0o700},
	}
	ui := termiotest.NewTestMock(t)
	_, _, err := SetUpSandbox(firstCtx, SandboxSetup{
		Key:                testVMKey(),
		Sandbox:            firstSB,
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
		t.Fatalf("first SetUpSandbox error = %v, want %v", err, context.Canceled)
	}
	if len(firstMarkers) != 0 {
		t.Errorf("first run wrote markers %v after aborting, want none", firstMarkers)
	}
	storage.Lock()
	_, markerPresent := sharedFS.Contents[bootSetupDoneRecordPath]
	storage.Unlock()
	if markerPresent {
		t.Error("boot-setup marker is present after the aborted run")
	}

	secondFS := &recordHandoverFS{
		TestFS: sharedFS,
		mu:     storage,
		onWrite: func(path string) {
			if path == bootSetupDoneRecordPath {
				secondMarkers = append(secondMarkers, path)
			}
		},
	}
	secondSB := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: secondFS,
		ExecStreamFn: func(context.Context, string, []string, msb.ExecRequest) (msb.StreamHandle, error) {
			hookRuns.Add(1)
			return msbtest.NewScriptedStreamHandle(msb.StreamEvent{Kind: msb.StreamEventExited}), nil
		},
	}
	secondUI := termiotest.NewTestMock(t)
	if _, _, err := SetUpSandbox(context.Background(), SandboxSetup{
		Key:                testVMKey(),
		Sandbox:            secondSB,
		Agent:              opencodeResolved(t),
		ConfigFiles:        cfs,
		UI:                 &secondUI,
		Boot:               VMBootConnected,
		GuestCWD:           mounts.WorkspaceMountPath,
		DockerReadyTimeout: testReadinessTimeout,
		DaemonReadyTimeout: testReadinessTimeout,
		Seams:              seams,
	}); err != nil {
		t.Fatalf("reconnect SetUpSandbox: %v", err)
	}
	if got := hookRuns.Load(); got != 2 {
		t.Errorf("ready hook runs = %d, want 2 (aborted run and reconnect)", got)
	}
	if diff := cmp.Diff([]string{bootSetupDoneRecordPath}, secondMarkers); diff != "" {
		t.Errorf("reconnect marker writes (-want +got):\n%s", diff)
	}
	storage.Lock()
	gotMarker := string(sharedFS.Contents[bootSetupDoneRecordPath])
	storage.Unlock()
	if gotMarker != "done\n" {
		t.Errorf("boot-setup marker = %q, want done after the reconnect", gotMarker)
	}
}

// TestSetUpSandboxMarkerWrittenAfterReadyHooks pins that the boot-setup marker
// is written only after the ready hooks ran.
func TestSetUpSandboxMarkerWrittenAfterReadyHooks(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const readyHook = "/home/dev/.ready.sh"
	sharedFS := newSetupTestFS(nil)
	storage := new(sync.Mutex)
	var events []string
	fs := &recordHandoverFS{
		TestFS: sharedFS,
		mu:     storage,
		onWrite: func(path string) {
			if path == bootSetupDoneRecordPath {
				events = append(events, "marker")
			}
		},
	}
	sb := &msbtest.MockSandbox{
		Name_:    "vm",
		FSValue_: fs,
		ExecStreamFn: func(_ context.Context, command string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
			if command == readyHook {
				storage.Lock()
				_, markerPresent := sharedFS.Contents[bootSetupDoneRecordPath]
				storage.Unlock()
				if markerPresent {
					t.Error("boot-setup marker was written before the ready hook ran")
				}
				events = append(events, "ready-hook")
			}
			return msbtest.NewScriptedStreamHandle(msb.StreamEvent{Kind: msb.StreamEventExited}), nil
		},
	}
	seams := healthyOpencodeDaemon(t)
	seams.HookInteractive = func() bool { return false }
	seams.ProjectVMLock = noProjectVMLock
	seams.BootSetupLock = noBootSetupLock
	ui := termiotest.NewTestMock(t)
	cfs := &reprovision.ConfigFiles{
		Hooks: []homeconfig.HookSpec{{
			Target:     readyHook,
			Source:     "x",
			HasShebang: true,
			Phase:      homeconfig.HookPhaseReady,
		}},
	}
	if _, _, err := SetUpSandbox(context.Background(), SandboxSetup{
		Key:                testVMKey(),
		Sandbox:            sb,
		Agent:              opencodeResolved(t),
		ConfigFiles:        cfs,
		UI:                 &ui,
		Boot:               VMBootStarted,
		GuestCWD:           mounts.WorkspaceMountPath,
		DockerReadyTimeout: testReadinessTimeout,
		DaemonReadyTimeout: testReadinessTimeout,
		Seams:              seams,
	}); err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}
	if diff := cmp.Diff([]string{"ready-hook", "marker"}, events); diff != "" {
		t.Errorf("setup events (-want +got):\n%s", diff)
	}
}

// TestSetUpSandboxMarkerWriteFailureWarns pins that a failed marker write
// warns and continues rather than failing an otherwise successful setup.
func TestSetUpSandboxMarkerWriteFailureWarns(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	markerErr := errors.New("marker write denied")
	fs := markerWriteFailingFS{TestFS: newSetupTestFS(nil), cause: markerErr}
	sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: fs}
	seams := healthyOpencodeDaemon(t)
	seams.HookInteractive = func() bool { return false }
	seams.ProjectVMLock = noProjectVMLock
	seams.BootSetupLock = noBootSetupLock
	ui := termiotest.NewTestMock(t)
	if _, _, err := SetUpSandbox(context.Background(), SandboxSetup{
		Key:                testVMKey(),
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
		t.Fatalf("SetUpSandbox error = %v, want nil after a marker write failure", err)
	}
	warnings := strings.Join(ui.WarnCalls, "\n")
	if !strings.Contains(warnings, "persisting boot setup state") ||
		!strings.Contains(warnings, markerErr.Error()) {
		t.Errorf("warnings = %v, want the boot-setup marker write warning", ui.WarnCalls)
	}
}

// TestSetUpSandboxFailsBeforeTheBootHooksWhenProvisioningFails pins the #1634
// flip: a run that owes the boot setup fails when provisioning fails, instead
// of warning and running the hooks anyway. The boot still records image
// provenance, but the failure happens before hooks, dockerd, and the daemon,
// leaves the VM home without a home-file record (the boot's forget removed the
// old record; the failed provisioning skips the new one) and without the
// boot-setup marker, so the next run retries.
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
		HookInteractive: func() bool { return false },
		ProjectVMLock:   noProjectVMLock,
		BootSetupLock:   noBootSetupLock,
	}
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	if err := seedHomeState(k, state.HomeState{HomeVolume: "vol"}); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	fs := &hookWriteFailingFS{
		TestFS: newSetupTestFS(map[string][]byte{
			writtenHomeFilesRecordPath: []byte(`{}`),
			agentSourcePath:            []byte(state.AgentSourceUser),
			dockerSourcePath:           []byte(state.AgentSourceTool),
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
	if _, wrote := fs.Writes[bootSetupDoneRecordPath]; wrote {
		t.Error("the failed provisioning wrote the boot-setup marker")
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
	if homeState.AgentSource != state.AgentSourceUser ||
		homeState.DockerSource != state.AgentSourceTool {
		t.Errorf("provenance = %q/%q, want %q/%q even when boot-scoped provisioning fails; "+
			"the next connect finishes boot setup but never records it",
			homeState.AgentSource, homeState.DockerSource,
			state.AgentSourceUser, state.AgentSourceTool)
	}
}

// TestSetUpSandboxSupersededEnvRunWritesNoMarker pins the #1634 race for the
// boot-setup marker: a connected run holding a pending env record whose
// ownership is lost under the project VM lock or at entry writes nothing, runs
// no hooks, and writes no marker; the marker stays missing so the next connect
// reruns the boot setup.
func TestSetUpSandboxSupersededEnvRunWritesNoMarker(t *testing.T) {
	for name, tc := range map[string]struct {
		stillOwner func(checks int) bool
		minChecks  int
	}{
		"superseded under the project lock": {
			stillOwner: func(checks int) bool { return checks == 1 },
			minChecks:  2,
		},
		"superseded at entry": {
			stillOwner: func(checks int) bool { return checks != 1 },
			minChecks:  1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			const hookPath = "/home/dev/.hook.sh"
			k := testVMKey()
			sharedFS := newSetupTestFS(nil)
			storage := new(sync.Mutex)
			var firstWrites, firstRemoved []string
			var hookRuns atomic.Int32
			firstFS := &recordHandoverFS{
				TestFS: sharedFS,
				mu:     storage,
				onWrite: func(path string) {
					firstWrites = append(firstWrites, path)
				},
				onRecordRemove: func() {
					firstRemoved = append(firstRemoved, writtenHomeFilesRecordPath)
				},
			}
			sandbox := func(fs *recordHandoverFS) *msbtest.MockSandbox {
				return &msbtest.MockSandbox{
					Name_:    "vm",
					FSValue_: fs,
					ExecStreamFn: func(context.Context, string, []string, msb.ExecRequest) (msb.StreamHandle, error) {
						hookRuns.Add(1)
						return msbtest.NewScriptedStreamHandle(msb.StreamEvent{Kind: msb.StreamEventExited}), nil
					},
				}
			}
			seams := healthyOpencodeDaemon(t)
			seams.HookInteractive = func() bool { return false }
			seams.ProjectVMLock = noProjectVMLock
			seams.BootSetupLock = noBootSetupLock
			cfs := &reprovision.ConfigFiles{
				HomeFiles: map[string][]byte{hookPath: []byte("#!/bin/sh\n")},
				Hooks:     []homeconfig.HookSpec{{Target: hookPath, Source: "x", HasShebang: true}},
				Modes:     map[string]os.FileMode{hookPath: 0o700},
			}
			checks := 0
			pending := LiveModifyPending{
				Kind:  LiveModifyEnv,
				Token: "env-token",
				StillOwner: func() (bool, error) {
					checks++
					return tc.stillOwner(checks), nil
				},
				Complete: func() error {
					t.Error("superseded run completed its pending env record")
					return nil
				},
			}
			ui := termiotest.NewTestMock(t)
			_, outcome, err := SetUpSandbox(context.Background(), SandboxSetup{
				Key:                k,
				Sandbox:            sandbox(firstFS),
				Agent:              opencodeResolved(t),
				ConfigFiles:        cfs,
				UI:                 &ui,
				Boot:               VMBootConnected,
				Pending:            pending,
				GuestCWD:           mounts.WorkspaceMountPath,
				DockerReadyTimeout: testReadinessTimeout,
				DaemonReadyTimeout: testReadinessTimeout,
				Seams:              seams,
			})
			if err != nil {
				t.Fatalf("superseded SetUpSandbox: %v", err)
			}
			if checks < tc.minChecks {
				t.Errorf("pending ownership checks = %d, want at least %d", checks, tc.minChecks)
			}
			if len(firstWrites) != 0 || len(firstRemoved) != 0 {
				t.Errorf("superseded run wrote %v and removed %v, want neither", firstWrites, firstRemoved)
			}
			if hookRuns.Load() != 0 {
				t.Errorf("superseded run ran %d hooks, want none", hookRuns.Load())
			}
			if diff := cmp.Diff(reprovision.ProvisionOutcome{}, outcome); diff != "" {
				t.Errorf("superseded run outcome (-want +got):\n%s", diff)
			}
			storage.Lock()
			_, markerPresent := sharedFS.Contents[bootSetupDoneRecordPath]
			storage.Unlock()
			if markerPresent {
				t.Error("superseded run wrote the boot-setup marker")
			}

			var secondMarkers []string
			secondFS := &recordHandoverFS{
				TestFS: sharedFS,
				mu:     storage,
				onWrite: func(path string) {
					if path == bootSetupDoneRecordPath {
						secondMarkers = append(secondMarkers, path)
					}
				},
			}
			secondUI := termiotest.NewTestMock(t)
			if _, _, err := SetUpSandbox(context.Background(), SandboxSetup{
				Key:                k,
				Sandbox:            sandbox(secondFS),
				Agent:              opencodeResolved(t),
				ConfigFiles:        cfs,
				UI:                 &secondUI,
				Boot:               VMBootConnected,
				GuestCWD:           mounts.WorkspaceMountPath,
				DockerReadyTimeout: testReadinessTimeout,
				DaemonReadyTimeout: testReadinessTimeout,
				Seams:              seams,
			}); err != nil {
				t.Fatalf("next SetUpSandbox: %v", err)
			}
			if got := hookRuns.Load(); got != 1 {
				t.Errorf("next connect hook runs = %d, want 1", got)
			}
			if diff := cmp.Diff([]string{bootSetupDoneRecordPath}, secondMarkers); diff != "" {
				t.Errorf("next connect marker writes (-want +got):\n%s", diff)
			}
			storage.Lock()
			gotMarker := string(sharedFS.Contents[bootSetupDoneRecordPath])
			storage.Unlock()
			if gotMarker != "done\n" {
				t.Errorf("boot-setup marker = %q, want done after the next connect", gotMarker)
			}
		})
	}
}

// TestSetUpSandboxReadyHookOwnershipLossLeavesNoMarker pins the ready-phase
// ownership gate: a ready hook can run long, and a later launch that replaces
// the pending live-modify record during it owns the discharge — so this run
// completes nothing and leaves the boot-setup marker missing for that launch,
// connected or booted, and the next connect reruns the boot setup. A record
// dropped at entry or after provisioning reaches the same write on a run that
// keeps its boot phases and is likewise not claimed. A run that still owns its
// record at the marker write keeps completing and writing.
func TestSetUpSandboxReadyHookOwnershipLossLeavesNoMarker(t *testing.T) {
	const hookPath = "/home/dev/.ready.sh"
	for _, tc := range []struct {
		name         string
		boot         VMBoot
		pendingKind  LiveModifyKind
		dropAt       string
		loseInHook   bool
		firstEvents  []string
		firstMarkers []string
		completions  int
		wantLossWarn bool
	}{
		{
			name:         "connected run loses its record during the ready hook",
			boot:         VMBootConnected,
			pendingKind:  LiveModifyMounts,
			loseInHook:   true,
			firstEvents:  []string{hookPath},
			firstMarkers: nil,
			completions:  0,
			wantLossWarn: true,
		},
		{
			name:         "run that booted the VM loses its record during the ready hook",
			boot:         VMBootStarted,
			pendingKind:  LiveModifyEnv,
			loseInHook:   true,
			firstEvents:  []string{hookPath},
			firstMarkers: nil,
			completions:  0,
			wantLossWarn: true,
		},
		{
			name:         "booted run whose record was dropped at entry leaves the marker missing",
			boot:         VMBootStarted,
			pendingKind:  LiveModifyEnv,
			dropAt:       "entry",
			firstEvents:  []string{hookPath},
			firstMarkers: nil,
			completions:  0,
			wantLossWarn: true,
		},
		{
			name:         "connected run whose record was dropped after provisioning leaves the marker missing",
			boot:         VMBootConnected,
			pendingKind:  LiveModifyMounts,
			dropAt:       "post-provision",
			firstEvents:  []string{hookPath},
			firstMarkers: nil,
			completions:  0,
			wantLossWarn: true,
		},
		{
			name:         "run that kept ownership writes the marker",
			boot:         VMBootConnected,
			pendingKind:  LiveModifyMounts,
			loseInHook:   false,
			firstEvents:  []string{hookPath},
			firstMarkers: []string{bootSetupDoneRecordPath},
			completions:  1,
			wantLossWarn: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			storage := new(sync.Mutex)
			sharedFS := newSetupTestFS(nil)
			var firstEvents, secondEvents, firstMarkers, secondMarkers []string
			firstFS := &recordHandoverFS{
				TestFS: sharedFS,
				mu:     storage,
				onWrite: func(path string) {
					if path == bootSetupDoneRecordPath {
						firstMarkers = append(firstMarkers, path)
					}
				},
			}
			configpathstest.WithMockConfigPaths(t)
			completions := 0
			checks := 0
			var owned atomic.Bool
			owned.Store(true)
			pending := LiveModifyPending{
				Kind:  tc.pendingKind,
				Token: "a-pending-token",
				StillOwner: func() (bool, error) {
					checks++
					switch tc.dropAt {
					case "entry":
						return false, nil
					case "post-provision":
						return checks < 3, nil
					default:
						return owned.Load(), nil
					}
				},
				Complete: func() error {
					completions++
					return nil
				},
			}
			firstSB := &msbtest.MockSandbox{
				Name_:    "vm",
				FSValue_: firstFS,
				ExecStreamFn: func(_ context.Context, command string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
					firstEvents = append(firstEvents, command)
					if tc.loseInHook && command == hookPath {
						owned.Store(false)
					}
					return msbtest.NewScriptedStreamHandle(msb.StreamEvent{Kind: msb.StreamEventExited}), nil
				},
			}
			seams := healthyOpencodeDaemon(t)
			seams.HookInteractive = func() bool { return false }
			seams.ProjectVMLock = noProjectVMLock
			seams.BootSetupLock = noBootSetupLock
			cfs := &reprovision.ConfigFiles{
				HomeFiles: map[string][]byte{hookPath: []byte("#!/bin/sh\n")},
				Hooks: []homeconfig.HookSpec{{
					Target:     hookPath,
					Source:     "x",
					HasShebang: true,
					Phase:      homeconfig.HookPhaseReady,
				}},
				Modes: map[string]os.FileMode{hookPath: 0o700},
			}
			firstUI := termiotest.NewTestMock(t)
			if _, _, err := SetUpSandbox(context.Background(), SandboxSetup{
				Key:                testVMKey(),
				Sandbox:            firstSB,
				Agent:              opencodeResolved(t),
				ConfigFiles:        cfs,
				UI:                 &firstUI,
				Boot:               tc.boot,
				Pending:            pending,
				ImageDigest:        "",
				GuestCWD:           mounts.WorkspaceMountPath,
				DockerReadyTimeout: testReadinessTimeout,
				DaemonReadyTimeout: testReadinessTimeout,
				Seams:              seams,
			}); err != nil {
				t.Fatalf("SetUpSandbox: %v", err)
			}
			if diff := cmp.Diff(tc.firstEvents, firstEvents); diff != "" {
				t.Errorf("first run hook commands (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff(tc.firstMarkers, firstMarkers); diff != "" {
				t.Errorf("first run marker writes (-want +got):\n%s", diff)
			}
			if completions != tc.completions {
				t.Errorf("pending completion calls = %d, want %d", completions, tc.completions)
			}
			wantMarkerPresent := len(tc.firstMarkers) != 0
			storage.Lock()
			_, markerPresent := sharedFS.Contents[bootSetupDoneRecordPath]
			storage.Unlock()
			if markerPresent != wantMarkerPresent {
				t.Errorf(
					"boot-setup marker present after the first run = %v, want %v",
					markerPresent,
					wantMarkerPresent,
				)
			}
			warnings := strings.Join(firstUI.WarnCalls, "\n")
			lost := strings.Contains(warnings, "no longer owned")
			if lost != tc.wantLossWarn {
				t.Errorf(
					"warnings = %v, want the lost-ownership warning: %v",
					firstUI.WarnCalls,
					tc.wantLossWarn,
				)
			}

			secondFS := &recordHandoverFS{
				TestFS: sharedFS,
				mu:     storage,
				onWrite: func(path string) {
					if path == bootSetupDoneRecordPath {
						secondMarkers = append(secondMarkers, path)
					}
				},
			}
			secondSB := &msbtest.MockSandbox{
				Name_:    "vm",
				FSValue_: secondFS,
				ExecStreamFn: func(context.Context, string, []string, msb.ExecRequest) (msb.StreamHandle, error) {
					secondEvents = append(secondEvents, hookPath)
					return msbtest.NewScriptedStreamHandle(msb.StreamEvent{Kind: msb.StreamEventExited}), nil
				},
			}
			secondUI := termiotest.NewTestMock(t)
			if _, _, err := SetUpSandbox(context.Background(), SandboxSetup{
				Key:                testVMKey(),
				Sandbox:            secondSB,
				Agent:              opencodeResolved(t),
				ConfigFiles:        cfs,
				UI:                 &secondUI,
				Boot:               VMBootConnected,
				ImageDigest:        "",
				GuestCWD:           mounts.WorkspaceMountPath,
				DockerReadyTimeout: testReadinessTimeout,
				DaemonReadyTimeout: testReadinessTimeout,
				Seams:              seams,
			}); err != nil {
				t.Fatalf("next SetUpSandbox: %v", err)
			}
			var wantSecondEvents, wantSecondMarkers []string
			if len(tc.firstMarkers) == 0 {
				wantSecondEvents = []string{hookPath}
				wantSecondMarkers = []string{bootSetupDoneRecordPath}
			}
			if diff := cmp.Diff(wantSecondEvents, secondEvents); diff != "" {
				t.Errorf("next connect hook commands (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff(wantSecondMarkers, secondMarkers); diff != "" {
				t.Errorf("next connect marker writes (-want +got):\n%s", diff)
			}
			storage.Lock()
			gotMarker := string(sharedFS.Contents[bootSetupDoneRecordPath])
			storage.Unlock()
			if gotMarker != "done\n" {
				t.Errorf("boot-setup marker = %q, want done after the next connect", gotMarker)
			}
		})
	}
}

// TestSetUpSandboxSkipsBootSetupWhenLockedOwnershipCheckFails pins that a
// boot-scoped connected run whose locked ownership read fails skips
// provisioning and the hook phases and forces no daemon restart, even when a
// later ownership read succeeds; it then runs connected-only setup (dockerd
// check and non-forced daemon ensure).
func TestSetUpSandboxSkipsBootSetupWhenLockedOwnershipCheckFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const hookPath = "/home/dev/.hook.sh"
	seams := healthyOpencodeDaemon(t)
	healthyDaemon := seams.DaemonHealth
	healthProbes := 0
	seams.DaemonHealth = func(ctx context.Context, sb msb.Sandbox, req guest.HTTPRequest) (string, int, error) {
		if agenttest.IsOpencode2DaemonHealthRequest(req) {
			healthProbes++
		}
		return healthyDaemon(ctx, sb, req)
	}
	seams.HookInteractive = func() bool { return false }
	seams.ProjectVMLock = noProjectVMLock
	seams.BootSetupLock = noBootSetupLock
	daemonCalls := &[]msbtest.MockDetachedCall{}
	var events []string
	var shellCalls []string
	fs := newSetupTestFS(nil)
	sb := &msbtest.MockSandbox{
		Name_:             "vm",
		FSValue_:          fs,
		ShellCalls:        &shellCalls,
		ExecDetachedCalls: daemonCalls,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
		ExecStreamFn: func(_ context.Context, command string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
			events = append(events, command)
			return msbtest.NewScriptedStreamHandle(msb.StreamEvent{Kind: msb.StreamEventExited}), nil
		},
	}
	cfs := &reprovision.ConfigFiles{
		HomeFiles: map[string][]byte{hookPath: []byte("#!/bin/sh\n")},
		Hooks: []homeconfig.HookSpec{
			{Target: hookPath, Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseStartup},
			{Target: "/home/dev/.docker.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseDocker},
			{Target: "/home/dev/.ready.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseReady},
		},
		Modes: map[string]os.FileMode{hookPath: 0o700},
	}
	checks := 0
	completions := 0
	pending := LiveModifyPending{
		Kind:  LiveModifyMounts,
		Token: "mount-token",
		StillOwner: func() (bool, error) {
			checks++
			if checks == 2 {
				return true, errors.New("state unreadable")
			}
			return true, nil
		},
		Complete: func() error {
			completions++
			return nil
		},
	}
	ui := termiotest.NewTestMock(t)
	if _, _, err := SetUpSandbox(context.Background(), SandboxSetup{
		Key:                testVMKey(),
		Sandbox:            sb,
		Agent:              opencodeResolved(t),
		ConfigFiles:        cfs,
		UI:                 &ui,
		Restart:            true,
		Boot:               VMBootConnected,
		Pending:            pending,
		GuestCWD:           mounts.WorkspaceMountPath,
		DockerReadyTimeout: testReadinessTimeout,
		DaemonReadyTimeout: testReadinessTimeout,
		Seams:              seams,
	}); err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}
	if len(events) != 0 {
		t.Errorf("boot hooks ran %v, want none after skipped provisioning", events)
	}
	if !slices.Contains(shellCalls, dockerdBinaryCheckCmd) {
		t.Errorf("dockerd was not checked (shell calls %v): connected-only setup was skipped", shellCalls)
	}
	if healthProbes == 0 {
		t.Error("daemon health was not probed: connected-only setup was skipped")
	}
	if len(*daemonCalls) != 0 {
		t.Errorf("daemon launches = %d, want no forced restart after skipped provisioning", len(*daemonCalls))
	}
	if slices.ContainsFunc(
		ui.InfoCalls,
		func(call string) bool { return strings.Contains(call, "serve restarting") },
	) {
		t.Errorf("skipped boot setup still forced a daemon restart: %v", ui.InfoCalls)
	}
	if completions != 0 {
		t.Errorf("pending completion calls = %d, want none after skipped provisioning", completions)
	}
	if len(fs.Writes) != 0 || len(fs.Removed) != 0 {
		t.Errorf("skipped boot setup wrote %v and removed %v, want neither", fs.Writes, fs.Removed)
	}
	warnings := strings.Join(ui.WarnCalls, "\n")
	if !strings.Contains(warnings, "ownership check failed") || !strings.Contains(warnings, "state unreadable") {
		t.Errorf("warnings = %v, want the ownership check failure warning", ui.WarnCalls)
	}
}

// markerRecheckFailingFS reports the boot-setup marker missing on the first
// Exists probe and fails the next one, so a test can fail the marker re-check
// under the boot-setup lock.
type markerRecheckFailingFS struct {
	*msbtest.TestFS

	cause       error
	existsCalls int
}

func (f *markerRecheckFailingFS) Exists(ctx context.Context, path string) (bool, error) {
	if path == bootSetupDoneRecordPath {
		f.existsCalls++
		if f.existsCalls > 1 {
			return false, f.cause
		}
	}
	return f.TestFS.Exists(ctx, path)
}

// TestSetUpSandboxAbortsOnBootSetupMarkerRecheckError pins that a marker read
// error after acquiring the boot-setup lock aborts setup closed and releases
// the lock.
func TestSetUpSandboxAbortsOnBootSetupMarkerRecheckError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cause := errors.New("marker recheck unreadable")
	fs := &markerRecheckFailingFS{TestFS: newSetupTestFS(nil), cause: cause}
	releases := 0
	seams := healthyOpencodeDaemon(t)
	seams.ProjectVMLock = noProjectVMLock
	seams.BootSetupLock = func(context.Context, options.ProjectVMKey, func()) (func(), error) {
		return func() { releases++ }, nil
	}
	sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: fs}
	ui := termiotest.NewTestMock(t)
	_, _, err := SetUpSandbox(context.Background(), SandboxSetup{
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
	})
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), "read boot setup marker") {
		t.Fatalf("SetUpSandbox error = %v, want the wrapped recheck error", err)
	}
	if releases != 1 {
		t.Errorf("boot-setup lock releases = %d, want 1 after the recheck error", releases)
	}
	if len(fs.Writes) != 0 || len(fs.Removed) != 0 || sb.ExecStreamCmd != "" {
		t.Errorf(
			"setup mutated state after a marker recheck error: writes %v removed %v hook %q",
			fs.Writes,
			fs.Removed,
			sb.ExecStreamCmd,
		)
	}
}

// An attach owes no boot setup, so an ordinary provisioning failure only warns.
// A refusal that leaves the VM unjudged against the mounts stops it all the
// same, with its own text.
func TestProvisionSandboxRefusalsAreFatalWithoutABootSetup(t *testing.T) {
	for name, refusal := range map[string]error{
		"an outdated guest helper": reprovision.ErrHelperOutdated,
		"a mount conflict":         reprovision.ErrMountConflict,
		"a failed path resolution": reprovision.ErrPathResolution,
	} {
		t.Run(name, func(t *testing.T) {
			if !refusesProvisioning(fmt.Errorf("provisioning: %w", refusal)) {
				t.Errorf("refusesProvisioning(%v) = false, want true", refusal)
			}
		})
	}
	if refusesProvisioning(errors.New("write failed")) {
		t.Error("refusesProvisioning(an ordinary failure) = true, want false")
	}
}

func TestProvisionSandboxStopsAnAttachOnAMountConflict(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	homeFile := "/home/dev/.config/tool/cfg.toml"
	sb := &symlinkedResolutionSandbox{
		MockSandbox: &msbtest.MockSandbox{Name_: "vm", FSValue_: newSetupTestFS(map[string][]byte{})},
		resolutions: map[string]string{
			"/workspace":               "/workspace\x00",
			homeFile:                   "/workspace/host-data/cfg.toml\x00/home/dev/.config/tool",
			"/home/dev/.config/tool":   "/workspace\x00/home/dev/.config/tool",
			writtenHomeFilesRecordPath: writtenHomeFilesRecordPath + "\x00",
			"/tmp":                     "/tmp\x00",
		},
	}
	ui := termiotest.NewTestMock(t)

	_, _, err := provisionSandbox(context.Background(), sb,
		&reprovision.ConfigFiles{HomeFiles: map[string][]byte{homeFile: []byte("new")}}, &ui, nil, false)

	if !errors.Is(err, reprovision.ErrMountConflict) {
		t.Fatalf("provisionSandbox error = %v, want the mount conflict", err)
	}
}
