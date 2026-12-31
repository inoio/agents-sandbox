package vm

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/agent/agenttest"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/homeconfig"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// runStartupHooks runs the startup-phase hooks for hook-runner tests.
func runStartupHooks(
	ctx context.Context,
	sb msb.Sandbox,
	hooks []homeconfig.HookSpec,
	ui termio.UI,
	interactive bool,
) bool {
	return runHooksInPhase(ctx, sb, hooks, homeconfig.HookPhaseStartup, ui, interactive)
}

// TestSetupProjectVMLockSeamResolution pins the seam contract: a nil
// SetupSeams.ProjectVMLock uses the production default (acquireProjectVMLock),
// and an injected lock is keyed by the setup's own state key.
func TestSetupProjectVMLockSeamResolution(t *testing.T) {
	orig := acquireProjectVMLock
	t.Cleanup(func() { acquireProjectVMLock = orig })

	defaultErr := errors.New("default lock refused")
	acquireProjectVMLock = func(state.Key) (func(), error) { return func() {}, defaultErr }
	if _, err := setupProjectVMLock(SetupSeams{})(testVMKey()); !errors.Is(err, defaultErr) {
		t.Errorf("setupProjectVMLock with a nil seam error = %v, want the production default", err)
	}

	seamErr := errors.New("seam refusal")
	seamKey := options.ProjectVMKey{}
	acquireProjectVMLock = func(state.Key) (func(), error) {
		t.Error("the injected seam was ignored")
		return func() {}, errors.New("the injected seam should have been used")
	}
	_, err := setupProjectVMLock(SetupSeams{ProjectVMLock: func(k options.ProjectVMKey) (func(), error) {
		seamKey = k
		return func() {}, seamErr
	}})(testVMKey())
	if !errors.Is(err, seamErr) {
		t.Errorf("setupProjectVMLock with an injected seam error = %v, want the seam's", err)
	}
	if seamKey != (options.ProjectVMKey{Slug: testVMKey().Slug, Agent: testVMKey().Agent}) {
		t.Errorf("seam key = %+v, want the setup's own key", seamKey)
	}
}

// TestProvisionWrittenHomeFilesReportsAFailedForgetWithoutProvisioning pins the
// forget-failure path of the handover: it reports no provisioning and propagates
// the removal failure, so SetUpSandbox keeps failing and the next run retries
// the home files.
func TestProvisionWrittenHomeFilesReportsAFailedForgetWithoutProvisioning(t *testing.T) {
	fs := removeFailingFS{newSetupTestFS(map[string][]byte{writtenHomeFilesRecordPath: []byte("{}")})}
	setup := SandboxSetup{
		Key:         testVMKey(),
		Sandbox:     &msbtest.MockSandbox{Name_: "vm", FSValue_: fs},
		Agent:       opencodeResolved(t),
		ConfigFiles: &reprovision.ConfigFiles{HomeFiles: map[string][]byte{"/home/dev/.a": []byte("a")}},
		Boot:        VMBootStarted,
		Seams:       SetupSeams{ProjectVMLock: noProjectVMLock},
	}
	provisioned, outcome, err := provisionWrittenHomeFiles(context.Background(), &setup, &termiotest.Mock{})
	if !errors.Is(err, errRemoveBoom) {
		t.Errorf("provisionWrittenHomeFiles error = %v, want the failed record removal", err)
	}
	if provisioned {
		t.Error("provisionWrittenHomeFiles provisioning = true, want false after the failed removal")
	}
	if outcome.HomeProvisioned || outcome.LauncherHomeFiles != nil || outcome.UnappliedHomeFiles != nil {
		t.Errorf("provisionWrittenHomeFiles outcome = %+v, want the zero outcome", outcome)
	}
	if len(fs.Writes) != 0 {
		t.Errorf("writes = %q, want the provisioning to be skipped", fs.Writes)
	}
}

// TestProvisionWrittenHomeFilesFailsClosedOnARefusedLock pins the refused-lock
// path: the handover reports no provisioning and propagates the acquire
// failure, so the setup fails instead of provisioning the home files ungated.
func TestProvisionWrittenHomeFilesFailsClosedOnARefusedLock(t *testing.T) {
	lockErr := errors.New("lock held elsewhere")
	setup := SandboxSetup{
		Key:         testVMKey(),
		Sandbox:     &msbtest.MockSandbox{Name_: "vm"},
		Agent:       opencodeResolved(t),
		ConfigFiles: &reprovision.ConfigFiles{HomeFiles: map[string][]byte{"/home/dev/.a": []byte("a")}},
		Boot:        VMBootConnected,
		Seams: SetupSeams{ProjectVMLock: func(options.ProjectVMKey) (func(), error) {
			return nil, lockErr
		}},
	}
	provisioned, outcome, err := provisionWrittenHomeFiles(context.Background(), &setup, &termiotest.Mock{})
	if !errors.Is(err, lockErr) {
		t.Errorf("provisionWrittenHomeFiles error = %v, want the lock acquire failure", err)
	}
	if provisioned {
		t.Error("provisionWrittenHomeFiles provisioning = true, want false after a refused lock")
	}
	if outcome.HomeProvisioned || outcome.LauncherHomeFiles != nil || outcome.UnappliedHomeFiles != nil {
		t.Errorf("provisionWrittenHomeFiles outcome = %+v, want the zero outcome", outcome)
	}
}

// TestProvisionWrittenHomeFilesSkipsASupersededUnbootedRun pins the locked
// ownership re-check: a connected run whose pending record was replaced writes
// neither the home files nor the record and reports no provisioning.
func TestProvisionWrittenHomeFilesSkipsASupersededUnbootedRun(t *testing.T) {
	fs := newSetupTestFS(map[string][]byte{writtenHomeFilesRecordPath: []byte("{}")})
	setup := SandboxSetup{
		Key:         testVMKey(),
		Sandbox:     &msbtest.MockSandbox{Name_: "vm", FSValue_: fs},
		Agent:       opencodeResolved(t),
		ConfigFiles: &reprovision.ConfigFiles{HomeFiles: map[string][]byte{"/home/dev/.a": []byte("a")}},
		Boot:        VMBootConnected,
		Pending: LiveModifyPending{
			Kind:       LiveModifyMounts,
			Token:      "old-mount-token",
			StillOwner: func() (bool, error) { return false, nil },
		},
		Seams: SetupSeams{ProjectVMLock: noProjectVMLock},
	}
	provisioned, outcome, err := provisionWrittenHomeFiles(context.Background(), &setup, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("provisionWrittenHomeFiles: %v", err)
	}
	if provisioned {
		t.Error("provisionWrittenHomeFiles provisioning = true, want false for a superseded run")
	}
	if diff := cmp.Diff(reprovision.ProvisionOutcome{}, outcome); diff != "" {
		t.Errorf("provisionWrittenHomeFiles outcome (-want +got):\n%s", diff)
	}
	if len(fs.Writes) != 0 || len(fs.Removed) != 0 {
		t.Errorf("superseded run wrote %v and removed %v, want neither", fs.Writes, fs.Removed)
	}
}

// TestSetUpSandboxFailsOnBootSetupStateErrors pins that an unreadable pending
// record and a failed claim both abort setup before provisioning and release
// the boot-setup lock when it was taken.
func TestSetUpSandboxFailsOnBootSetupStateErrors(t *testing.T) {
	t.Run("unreadable state", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := testVMKey()
		path := filepath.Join(state.KeyDir(k), "state.yaml")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("schema: [\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		ui := termiotest.NewTestMock(t)
		_, _, err := SetUpSandbox(context.Background(), SandboxSetup{
			Key:         k,
			Sandbox:     &msbtest.MockSandbox{Name_: "vm", FSValue_: newSetupTestFS(nil)},
			Agent:       opencodeResolved(t),
			ConfigFiles: &reprovision.ConfigFiles{},
			UI:          &ui,
			Boot:        VMBootConnected,
		})
		if !errors.Is(err, state.ErrStateUnparsable) || !strings.Contains(err.Error(), "read pending boot setup") {
			t.Fatalf("SetUpSandbox error = %v, want the pending-record read failure", err)
		}
	})

	t.Run("failed claim on a started boot", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := testVMKey()
		if err := seedHomeState(k, state.HomeState{HomeVolume: "vol"}); err != nil {
			t.Fatalf("seedHomeState: %v", err)
		}
		failStateWritesAfter(t, 0)
		ui := termiotest.NewTestMock(t)
		_, _, err := SetUpSandbox(context.Background(), SandboxSetup{
			Key:         k,
			Sandbox:     &msbtest.MockSandbox{Name_: "vm", FSValue_: newSetupTestFS(nil)},
			Agent:       opencodeResolved(t),
			ConfigFiles: &reprovision.ConfigFiles{},
			UI:          &ui,
			Boot:        VMBootStarted,
		})
		if !errors.Is(err, errInjectedStateWrite) || !strings.Contains(err.Error(), "record pending boot setup") {
			t.Fatalf("SetUpSandbox error = %v, want the failed claim", err)
		}
	})

	t.Run("failed claim releases lock", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := testVMKey()
		if err := seedHomeState(k, state.HomeState{
			HomeVolume:        "vol",
			PendingLiveModify: &state.PendingLiveModifyState{BootSetupToken: "owed-token"},
		}); err != nil {
			t.Fatalf("seedHomeState: %v", err)
		}
		failStateWritesAfter(t, 0)
		released := 0
		ui := termiotest.NewTestMock(t)
		_, _, err := SetUpSandbox(context.Background(), SandboxSetup{
			Key:         k,
			Sandbox:     &msbtest.MockSandbox{Name_: "vm", FSValue_: newSetupTestFS(nil)},
			Agent:       opencodeResolved(t),
			ConfigFiles: &reprovision.ConfigFiles{},
			UI:          &ui,
			Boot:        VMBootConnected,
			Seams: SetupSeams{
				BootSetupLock: func(context.Context, options.ProjectVMKey, func()) (func(), error) {
					return func() { released++ }, nil
				},
			},
		})
		if !errors.Is(err, errInjectedStateWrite) || !strings.Contains(err.Error(), "record pending boot setup") {
			t.Fatalf("SetUpSandbox error = %v, want the failed claim", err)
		}
		if released != 1 {
			t.Errorf("boot-setup lock releases = %d, want 1 after the failed claim", released)
		}
	})
}

// TestProvisionSandboxFailsFatalOnAMissingHelper pins that the missing guest
// helper keeps its recreation-guidance failure in both provisioning modes: it
// outranks the boot-scoped provision failure, so even a run that owes the boot
// hooks is told to recreate the VM, not to wait for the next run's retry.
func TestProvisionSandboxFailsFatalOnAMissingHelper(t *testing.T) {
	for _, bootScoped := range []bool{false, true} {
		sb := &msbtest.MockSandbox{Name_: "vm", FSValue_: msbtest.NewTestFS(map[string][]byte{})}
		cfs := &reprovision.ConfigFiles{HomeFiles: map[string][]byte{"/home/dev/.a": []byte("a")}}
		_, _, err := provisionSandbox(
			context.Background(), sb, cfs, &termiotest.Mock{}, nil, bootScoped,
		)
		if !errors.Is(err, guesthelper.ErrHelperMissing) {
			t.Errorf("bootScoped=%v error = %v, want the missing helper", bootScoped, err)
		}
		if !strings.Contains(err.Error(), "recreate the VM") {
			t.Errorf("bootScoped=%v error = %v, want the recreation guidance", bootScoped, err)
		}
	}
}

// TestRunStartupHooksExecutesEachHook pins how a hook is run: as the default
// sandbox user with its home, or as root with /root when it asks for root; a
// script with a shebang is executed directly so the kernel applies it, one
// without is run through /bin/sh. Hooks run through the non-interactive
// streaming exec path, so a non-TTY run still runs them.
func TestRunStartupHooksExecutesEachHook(t *testing.T) {
	cases := []struct {
		name     string
		hook     homeconfig.HookSpec
		wantUser string
		wantHome string
		wantCmd  string
		wantArgs []string
	}{
		{
			name:     "default user, no shebang",
			hook:     homeconfig.HookSpec{Target: "/home/dev/.vpn/connect.sh", Source: "x"},
			wantUser: guest.DefaultUser,
			wantHome: "/home/dev",
			wantCmd:  "/bin/sh",
			wantArgs: []string{"/home/dev/.vpn/connect.sh"},
		},
		{
			name:     "shebang",
			hook:     homeconfig.HookSpec{Target: "/home/dev/.foo.sh", Source: "x", HasShebang: true},
			wantUser: guest.DefaultUser,
			wantHome: "/home/dev",
			wantCmd:  "/home/dev/.foo.sh",
		},
		{
			name: "root",
			hook: homeconfig.HookSpec{
				Target:     "/home/dev/.vpn/connect.sh",
				Source:     "x",
				Root:       true,
				HasShebang: true,
			},
			wantUser: "root",
			wantHome: "/root",
			wantCmd:  "/home/dev/.vpn/connect.sh",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sb := &msbtest.MockSandbox{Name_: "vm"}
			ui := termiotest.NewTestMock(t)

			runStartupHooks(context.Background(), sb, []homeconfig.HookSpec{tc.hook}, &ui, false)

			if sb.ExecStreamUser != tc.wantUser || sb.ExecStreamEnv["HOME"] != tc.wantHome {
				t.Errorf("executed as %q with HOME %q, want %q with %q",
					sb.ExecStreamUser, sb.ExecStreamEnv["HOME"], tc.wantUser, tc.wantHome)
			}
			if sb.ExecStreamCmd != tc.wantCmd {
				t.Errorf("executed %q, want %q", sb.ExecStreamCmd, tc.wantCmd)
			}
			if diff := cmp.Diff(tc.wantArgs, sb.ExecStreamArgs); diff != "" {
				t.Errorf("executed args (-want +got):\n%s", diff)
			}
		})
	}
}

// TestRunStartupHooksContinuesPastAFailingHook pins that a hook that cannot
// start is a warning and the remaining hooks still run.
func TestRunStartupHooksContinuesPastAFailingHook(t *testing.T) {
	sb := &msbtest.MockSandbox{
		Name_: "vm",
		ExecStreamFn: func(_ context.Context, command string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
			if command == "/home/dev/.first.sh" {
				return msbtest.NewScriptedStreamHandle(
					msb.StreamEvent{Kind: msb.StreamEventFailed},
				), nil
			}
			return msbtest.NewScriptedStreamHandle(
				msb.StreamEvent{Kind: msb.StreamEventExited, ExitCode: 0},
			), nil
		},
	}
	ui := termiotest.NewTestMock(t)

	runStartupHooks(context.Background(), sb, []homeconfig.HookSpec{
		{Target: "/home/dev/.first.sh", Source: "x", HasShebang: true},
		{Target: "/home/dev/.second.sh", Source: "x", HasShebang: true},
	}, &ui, false)

	if sb.ExecStreamCmd != "/home/dev/.second.sh" {
		t.Errorf("last executed hook = %q, want the second hook to run after the first failed", sb.ExecStreamCmd)
	}
	if len(ui.WarnCalls) != 1 || !strings.Contains(ui.WarnCalls[0], "startup hook /home/dev/.first.sh failed") {
		t.Errorf("warnings = %v, want one for the failed hook", ui.WarnCalls)
	}
}

// TestRunStartupHooksWarnsWhenAHookExitsNonZero pins that a hook that runs but
// exits non-zero is reported with its target and the failure reason (the exit
// code and stderr), and does not stop the remaining hooks.
func TestRunStartupHooksWarnsWhenAHookExitsNonZero(t *testing.T) {
	sb := &msbtest.MockSandbox{
		Name_: "vm",
		ExecStreamFn: func(_ context.Context, command string, args []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
			if command == "/bin/sh" && slices.Equal(args, []string{"/home/dev/.first.sh"}) {
				return msbtest.NewScriptedStreamHandle(
					msb.StreamEvent{Kind: msb.StreamEventStderr, Data: []byte("ca import failed\n")},
					msb.StreamEvent{Kind: msb.StreamEventExited, ExitCode: 2},
				), nil
			}
			return msbtest.NewScriptedStreamHandle(
				msb.StreamEvent{Kind: msb.StreamEventExited, ExitCode: 0},
			), nil
		},
	}
	ui := termiotest.NewTestMock(t)

	runStartupHooks(context.Background(), sb, []homeconfig.HookSpec{
		{Target: "/home/dev/.first.sh", Source: "x"},
		{Target: "/home/dev/.second.sh", Source: "x"},
	}, &ui, false)

	if sb.ExecStreamCmd != "/bin/sh" {
		t.Errorf("last executed hook = %q, want /bin/sh", sb.ExecStreamCmd)
	}
	if diff := cmp.Diff([]string{"/home/dev/.second.sh"}, sb.ExecStreamArgs); diff != "" {
		t.Errorf("last executed hook args, want the second hook to run after the first failed (-want +got):\n%s", diff)
	}
	if len(ui.WarnCalls) != 1 {
		t.Fatalf("warnings = %v, want one for the failed hook", ui.WarnCalls)
	}
	for _, want := range []string{"/home/dev/.first.sh", "exit 2", "ca import failed"} {
		if !strings.Contains(ui.WarnCalls[0], want) {
			t.Errorf("warning %q missing %q", ui.WarnCalls[0], want)
		}
	}
}

// TestRunStartupHooksStreamsUnboundedHookOutput pins that a hook runs through
// the streaming exec seam, not the collected one: the collected response is
// capped at ~1 MiB, so a hook that emits more would be cut off and reported as
// failed even when it exits 0. The streaming seam reports the real exit code
// however much the hook prints. ExecErr is set to simulate the collected seam's
// bound, so a regression to the collected path fails this test.
func TestRunStartupHooksStreamsUnboundedHookOutput(t *testing.T) {
	sb := &msbtest.MockSandbox{
		Name_:   "vm",
		ExecErr: errors.New("exec output exceeds the collected response bound"),
		ExecStreamFn: func(_ context.Context, _ string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
			// More output than the collected seam's 1 MiB response buffer.
			output := bytes.Repeat([]byte("x"), 2<<20)
			return msbtest.NewScriptedStreamHandle(
				msb.StreamEvent{Kind: msb.StreamEventStdout, Data: output},
				msb.StreamEvent{Kind: msb.StreamEventExited, ExitCode: 0},
			), nil
		},
	}
	ui := termiotest.NewTestMock(t)

	runStartupHooks(context.Background(), sb, []homeconfig.HookSpec{
		{Target: "/home/dev/.big.sh", Source: "x", HasShebang: true},
	}, &ui, false)

	if len(ui.WarnCalls) != 0 {
		t.Errorf("warnings = %v, want none for a hook that exits 0 however much it prints", ui.WarnCalls)
	}
	if got := ui.StdOutBuffer.Len(); got != 2<<20 {
		t.Errorf("forwarded %d bytes of hook stdout, want %d", got, 2<<20)
	}
}

// TestRunStartupHooksWritesOutputVerbatim pins that hook output goes to the raw
// stdout/stderr streams, not through a line logger: a chunk is not a line, so a
// line split across two chunks stays one line and no extra newlines are added.
func TestRunStartupHooksWritesOutputVerbatim(t *testing.T) {
	sb := &msbtest.MockSandbox{
		Name_: "vm",
		ExecStreamFn: func(_ context.Context, _ string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
			return msbtest.NewScriptedStreamHandle(
				msb.StreamEvent{Kind: msb.StreamEventStdout, Data: []byte("hel")},
				msb.StreamEvent{Kind: msb.StreamEventStdout, Data: []byte("lo\n")},
				msb.StreamEvent{Kind: msb.StreamEventStderr, Data: []byte("warn")},
				msb.StreamEvent{Kind: msb.StreamEventExited, ExitCode: 0},
			), nil
		},
	}
	ui := termiotest.NewTestMock(t)

	runStartupHooks(context.Background(), sb, []homeconfig.HookSpec{
		{Target: "/home/dev/.hook.sh", Source: "x", HasShebang: true},
	}, &ui, false)

	if got := ui.StdOutBuffer.String(); got != "hello\n" {
		t.Errorf("stdout = %q, want %q (verbatim, no added newlines)", got, "hello\n")
	}
	if got := ui.StdErrBuffer.String(); got != "warn" {
		t.Errorf("stderr = %q, want %q", got, "warn")
	}
}

// TestRunStartupHooksBoundsRetainedStderr pins that a hook with large stderr
// does not grow the launcher's memory for the hook's lifetime or produce an
// unbounded failure warning: only a bounded tail of stderr is retained for the
// reason.
func TestRunStartupHooksBoundsRetainedStderr(t *testing.T) {
	sb := &msbtest.MockSandbox{
		Name_: "vm",
		ExecStreamFn: func(_ context.Context, _ string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
			// 1 MiB of stderr, then the meaningful tail and a non-zero exit.
			chunk := bytes.Repeat([]byte("e"), 64<<10)
			events := make([]msb.StreamEvent, 0, 18)
			for range 16 {
				events = append(events, msb.StreamEvent{Kind: msb.StreamEventStderr, Data: chunk})
			}
			events = append(events,
				msb.StreamEvent{Kind: msb.StreamEventStderr, Data: []byte("boom")},
				msb.StreamEvent{Kind: msb.StreamEventExited, ExitCode: 1},
			)
			return msbtest.NewScriptedStreamHandle(events...), nil
		},
	}
	ui := termiotest.NewTestMock(t)

	runStartupHooks(context.Background(), sb, []homeconfig.HookSpec{
		{Target: "/home/dev/.big.sh", Source: "x", HasShebang: true},
	}, &ui, false)

	if len(ui.WarnCalls) != 1 {
		t.Fatalf("warnings = %v, want one for the failed hook", ui.WarnCalls)
	}
	const prefix = "startup hook /home/dev/.big.sh failed: exit 1: "
	if got := ui.WarnCalls[0]; len(got) > len(prefix)+stderrTailBytes {
		t.Errorf("warning is %d bytes, want at most %d", len(got), len(prefix)+stderrTailBytes)
	}
	if !strings.HasSuffix(ui.WarnCalls[0], "boom") {
		t.Errorf("warning %q does not keep the last stderr bytes", ui.WarnCalls[0])
	}
}

// TestRunStartupHooksReportsWhyAHookCouldNotStart pins that the streaming
// failure detail (the SDK's exec failure message) is surfaced, not just a bare
// "could not start".
func TestRunStartupHooksReportsWhyAHookCouldNotStart(t *testing.T) {
	sb := &msbtest.MockSandbox{
		Name_: "vm",
		ExecStreamFn: func(_ context.Context, _ string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
			return msbtest.NewScriptedStreamHandle(
				msb.StreamEvent{
					Kind:    msb.StreamEventFailed,
					Failure: "spawn failed (EACCES): /home/dev/.hook.sh",
				},
			), nil
		},
	}
	ui := termiotest.NewTestMock(t)

	runStartupHooks(context.Background(), sb, []homeconfig.HookSpec{
		{Target: "/home/dev/.hook.sh", Source: "x", HasShebang: true},
	}, &ui, false)

	if len(ui.WarnCalls) != 1 {
		t.Fatalf("warnings = %v, want one for the failed hook", ui.WarnCalls)
	}
	if !strings.Contains(ui.WarnCalls[0], "spawn failed (EACCES): /home/dev/.hook.sh") {
		t.Errorf("warning %q omits the SDK failure detail", ui.WarnCalls[0])
	}
}

// recvErrorStreamHandle returns one error from Recv and then one event, so a
// test can drive a caller's stream-error branch while still letting the caller
// finish when that branch is skipped.
type recvErrorStreamHandle struct {
	err   error
	event msb.StreamEvent
	sent  bool
}

func (h *recvErrorStreamHandle) Recv(context.Context) (msb.StreamEvent, error) {
	if !h.sent {
		h.sent = true
		return msb.StreamEvent{}, h.err
	}
	return h.event, nil
}

func (*recvErrorStreamHandle) Close() error { return nil }

// TestRunStartupHooksWarnsWhenTheExecCannotStart pins that a streaming exec
// that cannot be opened is reported with its target and the error, not
// swallowed, and is a warning rather than an interrupt: the run continues past a
// hook that could not start.
func TestRunStartupHooksWarnsWhenTheExecCannotStart(t *testing.T) {
	sb := &msbtest.MockSandbox{
		Name_: "vm",
		ExecStreamFn: func(_ context.Context, _ string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
			return nil, errors.New("exec stream refused")
		},
	}
	ui := termiotest.NewTestMock(t)

	interrupted := runStartupHooks(context.Background(), sb, []homeconfig.HookSpec{
		{Target: "/home/dev/.hook.sh", Source: "x", HasShebang: true},
	}, &ui, false)

	if interrupted {
		t.Error("runStartupHooks() = true, want a hook that cannot start to warn, not abort the run")
	}
	if len(ui.WarnCalls) != 1 {
		t.Fatalf("warnings = %v, want one for the hook that could not start", ui.WarnCalls)
	}
	for _, want := range []string{"/home/dev/.hook.sh", "exec stream refused"} {
		if !strings.Contains(ui.WarnCalls[0], want) {
			t.Errorf("warning %q missing %q", ui.WarnCalls[0], want)
		}
	}
}

// TestRunStartupHooksWarnsWhenTheStreamFails pins that a receive error while
// the context is live is reported with its target and the error, and does not
// abort the run.
func TestRunStartupHooksWarnsWhenTheStreamFails(t *testing.T) {
	sb := &msbtest.MockSandbox{
		Name_: "vm",
		ExecStreamFn: func(_ context.Context, _ string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
			return &recvErrorStreamHandle{
				err:   errors.New("stream broke"),
				event: msb.StreamEvent{Kind: msb.StreamEventExited, ExitCode: 0},
			}, nil
		},
	}
	ui := termiotest.NewTestMock(t)

	interrupted := runStartupHooks(context.Background(), sb, []homeconfig.HookSpec{
		{Target: "/home/dev/.hook.sh", Source: "x", HasShebang: true},
	}, &ui, false)

	if interrupted {
		t.Error("runStartupHooks() = true, want a broken stream to warn, not abort the run")
	}
	if len(ui.WarnCalls) != 1 {
		t.Fatalf("warnings = %v, want one for the failed stream", ui.WarnCalls)
	}
	for _, want := range []string{"/home/dev/.hook.sh", "stream broke"} {
		if !strings.Contains(ui.WarnCalls[0], want) {
			t.Errorf("warning %q missing %q", ui.WarnCalls[0], want)
		}
	}
}

// TestRunStartupHooksStaysSilentOnACancelledStream pins that a receive that
// fails because the context was cancelled is not reported as a hook failure or
// as an interrupt: a cancelled run is not a Ctrl-C the run should abort on.
func TestRunStartupHooksStaysSilentOnACancelledStream(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sb := &msbtest.MockSandbox{
		Name_: "vm",
		ExecStreamFn: func(_ context.Context, _ string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
			return &recvErrorStreamHandle{
				err:   context.Canceled,
				event: msb.StreamEvent{Kind: msb.StreamEventExited, ExitCode: 0},
			}, nil
		},
	}
	ui := termiotest.NewTestMock(t)

	interrupted := runStartupHooks(ctx, sb, []homeconfig.HookSpec{
		{Target: "/home/dev/.hook.sh", Source: "x", HasShebang: true},
	}, &ui, false)

	if interrupted {
		t.Error("runStartupHooks() = true, want a cancelled receive not reported as an interrupt")
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("warnings = %v, want none for a cancelled receive", ui.WarnCalls)
	}
	if ui.StdOutBuffer.Len() != 0 || ui.StdErrBuffer.Len() != 0 {
		t.Errorf("output = %q/%q, want none", ui.StdOutBuffer.String(), ui.StdErrBuffer.String())
	}
}

// TestExitReason pins a hook's failure reason: the exit code alone when the
// hook produced no stderr, and the code with the retained tail otherwise.
func TestExitReason(t *testing.T) {
	if got := exitReason(3, ""); got != "exit 3" {
		t.Errorf("exitReason(3, %q) = %q, want %q", "", got, "exit 3")
	}
	if got := exitReason(3, "boom"); got != "exit 3: boom" {
		t.Errorf("exitReason(3, %q) = %q, want %q", "boom", got, "exit 3: boom")
	}
}

// TestStderrTailKeepsOnlyTheLastBytes covers the bounded stderr buffer: it
// retains at most stderrTailBytes and drops the oldest bytes first.
func TestStderrTailKeepsOnlyTheLastBytes(t *testing.T) {
	var tail stderrTail
	tail.Write([]byte("old"))
	tail.Write(bytes.Repeat([]byte("x"), stderrTailBytes))
	tail.Write([]byte("new"))

	got := tail.String()
	if len(got) != stderrTailBytes {
		t.Fatalf("retained %d bytes, want %d", len(got), stderrTailBytes)
	}
	if !strings.HasSuffix(got, "new") {
		t.Errorf("retained stderr does not end with the last bytes")
	}
	if strings.Contains(got, "old") {
		t.Errorf("retained stderr still holds bytes dropped from the front")
	}
}

// TestRestartDaemonsRestartsPastAFailedKill pins that a stale daemon job that
// cannot be killed is a verbose diagnostic, and the daemon is still started.
func TestRestartDaemonsRestartsPastAFailedKill(t *testing.T) {
	health := func(_ context.Context, _ msb.Sandbox, _ guest.HTTPRequest) (string, int, error) {
		return `{"healthy":true,"version":"test"}`, 0, nil
	}

	ui := termiotest.NewTestMock(t)
	stale := &msbtest.MockJob{KillErr: errors.New("kill failed")}
	command := opencodeProvider(t).DaemonCommand(false)
	sb := &msbtest.MockSandbox{
		Name_: "vm",
		Jobs: []msb.JobInfo{
			{ID: "stale", Command: append([]string{command.Binary}, command.Args...)},
		},
		GetJobFn:          func(context.Context, string) (msb.Job, error) { return stale, nil },
		ExecDetachedCalls: &[]msbtest.MockDetachedCall{},
	}

	restartDaemons(context.Background(), opencodeResolved(t), sb, false, &ui, health, testReadinessTimeout)

	if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), "killing job") {
		t.Errorf("expected a kill-failure verbose message, got %v", ui.VerboseCalls)
	}
	assertDetachedHelperLaunch(t, *sb.ExecDetachedCalls, "opencode2")
}

// TestRestartDaemonsWithoutADaemonDoesNothing pins that an agent without a
// serve daemon has nothing to restart.
func TestRestartDaemonsWithoutADaemonDoesNothing(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	sb := &msbtest.MockSandbox{Name_: "vm", ShellCalls: &[]string{}, ExecDetachedCalls: &[]msbtest.MockDetachedCall{}}

	restartDaemons(
		context.Background(),
		agent.Resolve(&fakeAgent{}),
		sb,
		false,
		&ui,
		nil,
		testReadinessTimeout,
	)

	if len(*sb.ShellCalls) != 0 || len(*sb.ExecDetachedCalls) != 0 {
		t.Errorf("shell calls %v, launches %+v; want none without a daemon", *sb.ShellCalls, *sb.ExecDetachedCalls)
	}
}

// TestRestartDaemonsWarnsWhenTheDaemonCannotStart pins that a failed restart
// is a warning, not a setup failure: the config is already provisioned.
func TestRestartDaemonsWarnsWhenTheDaemonCannotStart(t *testing.T) {
	health := func(_ context.Context, _ msb.Sandbox, req guest.HTTPRequest) (string, int, error) {
		if agenttest.IsOpencode2DaemonHealthRequest(req) {
			return "", 0, errors.New("health check failed")
		}
		return "", 0, errors.New("command failed")
	}

	ui := termiotest.NewTestMock(t)
	sb := &msbtest.MockSandbox{
		Name_: "vm",
		ExecDetachedFn: func(context.Context, string, []string, msb.JobSpec) (msb.Job, error) {
			return nil, errors.New("start failed")
		},
	}

	restartDaemons(context.Background(), opencodeResolved(t), sb, false, &ui, health, testReadinessTimeout)

	if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "daemon restart failed: ") {
		t.Errorf("expected a daemon-restart-failure warning, got %v", ui.WarnCalls)
	}
}

// TestRestartDaemonsRestartsServe pins that a restart launches the agent's
// serve daemon even while the running one is healthy.
func TestRestartDaemonsRestartsServe(t *testing.T) {
	health := func(_ context.Context, _ msb.Sandbox, _ guest.HTTPRequest) (string, int, error) {
		return `{"healthy":true,"version":"x"}`, 0, nil
	}

	calls := &[]msbtest.MockDetachedCall{}
	sb := &msbtest.MockSandbox{Name_: "vm", ExecDetachedCalls: calls}
	ui := termiotest.NewTestMock(t)
	restartDaemons(
		context.Background(),
		opencodeResolved(t),
		sb,
		false,
		&ui,
		health,
		testReadinessTimeout,
	)

	if len(*calls) != 1 {
		t.Errorf("expected one opencode2 serve launch, got %+v", *calls)
	}
	assertDetachedHelperLaunch(t, *calls, "opencode2")
}

// TestHookInteractiveDefaultRequiresBothStdinAndStdout pins the production
// predicate: a hook may run interactively only when both the launcher's stdin
// and stdout are terminals, so a redirected or piped run stays non-interactive.
func TestHookInteractiveDefaultRequiresBothStdinAndStdout(t *testing.T) {
	orig := hookFDIsTerminal
	t.Cleanup(func() { hookFDIsTerminal = orig })

	for _, tc := range []struct {
		stdin, stdout, want bool
	}{
		{true, true, true},
		{true, false, false},
		{false, true, false},
		{false, false, false},
	} {
		hookFDIsTerminal = func(fd int) bool {
			if fd == int(os.Stdin.Fd()) {
				return tc.stdin
			}
			return tc.stdout
		}
		if got := hookInteractiveDefault(); got != tc.want {
			t.Errorf("hookInteractiveDefault(stdin=%v, stdout=%v) = %v, want %v",
				tc.stdin, tc.stdout, got, tc.want)
		}
	}
}

// TestHookInteractiveForUsesTheSeamOrTheDefault pins the resolution: the
// injected seam wins, and an absent one falls to the production default.
func TestHookInteractiveForUsesTheSeamOrTheDefault(t *testing.T) {
	orig := hookFDIsTerminal
	t.Cleanup(func() { hookFDIsTerminal = orig })
	hookFDIsTerminal = func(int) bool { return true }

	if got := hookInteractiveFor(func() bool { return true }); !got {
		t.Error("hookInteractiveFor() = false, want the seam's true")
	}
	if got := hookInteractiveFor(func() bool { return false }); got {
		t.Error("hookInteractiveFor() = true, want the seam's false")
	}
	if got := hookInteractiveFor(nil); !got {
		t.Error("hookInteractiveFor(zero Seams) = false, want the production default's true")
	}

	// The default tracks the terminal probe, so a non-terminal run stays
	// non-interactive rather than falling through to a hard-coded true.
	hookFDIsTerminal = func(int) bool { return false }
	if got := hookInteractiveFor(nil); got {
		t.Error("hookInteractiveFor(zero Seams) = true, want the production default's false")
	}
}

// TestRunStartupHooksAttachesInteractively pins the interactive arm: the hook
// runs through the PTY attach as the right user with its HOME, and the streaming
// exec is not used.
func TestRunStartupHooksAttachesInteractively(t *testing.T) {
	for _, tc := range []struct {
		name     string
		hook     homeconfig.HookSpec
		wantUser string
		wantHome string
		wantCmd  string
		wantArgs []string
	}{
		{
			name:     "shebang runs directly",
			hook:     homeconfig.HookSpec{Target: "/home/dev/.foo.sh", Source: "x", HasShebang: true},
			wantUser: guest.DefaultUser,
			wantHome: "/home/dev",
			wantCmd:  "/home/dev/.foo.sh",
		},
		{
			name:     "no shebang runs through /bin/sh",
			hook:     homeconfig.HookSpec{Target: "/home/dev/.vpn/connect.sh", Source: "x"},
			wantUser: guest.DefaultUser,
			wantHome: "/home/dev",
			wantCmd:  "/bin/sh",
			wantArgs: []string{"/home/dev/.vpn/connect.sh"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sb := &msbtest.MockSandbox{Name_: "vm"}
			ui := termiotest.NewTestMock(t)

			runStartupHooks(context.Background(), sb, []homeconfig.HookSpec{tc.hook}, &ui, true)

			if sb.AttachCmd != tc.wantCmd {
				t.Errorf("attached %q, want %q", sb.AttachCmd, tc.wantCmd)
			}
			if diff := cmp.Diff(tc.wantArgs, sb.AttachArgs); diff != "" {
				t.Errorf("attached args (-want +got):\n%s", diff)
			}
			if sb.AttachUser != tc.wantUser || sb.AttachEnv["HOME"] != tc.wantHome {
				t.Errorf("attached as %q with HOME %q, want %q with %q",
					sb.AttachUser, sb.AttachEnv["HOME"], tc.wantUser, tc.wantHome)
			}
			if sb.ExecStreamCmd != "" {
				t.Errorf("interactive hook used the streaming exec %q", sb.ExecStreamCmd)
			}
		})
	}
}

// TestRunStartupHooksInteractiveAttachFailureWarnsAndContinues pins that an
// attach that cannot start is a warning and the remaining hooks still run, with
// no fallback to the streaming exec.
func TestRunStartupHooksInteractiveAttachFailureWarnsAndContinues(t *testing.T) {
	attaches := 0
	sb := &msbtest.MockSandbox{
		Name_: "vm",
		AttachFn: func(_ context.Context) (int, error) {
			attaches++
			if attaches == 1 {
				return 0, errors.New("no such device or address")
			}
			return 0, nil
		},
	}
	ui := termiotest.NewTestMock(t)

	runStartupHooks(context.Background(), sb, []homeconfig.HookSpec{
		{Target: "/home/dev/.first.sh", Source: "x", HasShebang: true},
		{Target: "/home/dev/.second.sh", Source: "x", HasShebang: true},
	}, &ui, true)

	if len(ui.WarnCalls) != 1 {
		t.Fatalf("warnings = %v, want one for the failed attach", ui.WarnCalls)
	}
	for _, want := range []string{"/home/dev/.first.sh", "no such device or address"} {
		if !strings.Contains(ui.WarnCalls[0], want) {
			t.Errorf("warning %q missing %q", ui.WarnCalls[0], want)
		}
	}
	if sb.AttachCmd != "/home/dev/.second.sh" {
		t.Errorf("last attached hook = %q, want the second hook to run after the first failed", sb.AttachCmd)
	}
	if sb.ExecStreamCmd != "" {
		t.Errorf("a failed attach fell back to the streaming exec %q", sb.ExecStreamCmd)
	}
}

// TestRunStartupHooksInteractiveWarnsOnNonZeroExit pins the interactive failure
// warning: the exit code, with no stderr tail (the attach streams output itself).
func TestRunStartupHooksInteractiveWarnsOnNonZeroExit(t *testing.T) {
	attaches := 0
	sb := &msbtest.MockSandbox{
		Name_: "vm",
		AttachFn: func(_ context.Context) (int, error) {
			attaches++
			if attaches == 1 {
				return 2, nil
			}
			return 0, nil
		},
	}
	ui := termiotest.NewTestMock(t)

	runStartupHooks(context.Background(), sb, []homeconfig.HookSpec{
		{Target: "/home/dev/.first.sh", Source: "x", HasShebang: true},
		{Target: "/home/dev/.second.sh", Source: "x", HasShebang: true},
	}, &ui, true)

	if len(ui.WarnCalls) != 1 || !strings.Contains(ui.WarnCalls[0], "exit 2") {
		t.Fatalf("warnings = %v, want one naming exit 2", ui.WarnCalls)
	}
	if sb.AttachCmd != "/home/dev/.second.sh" {
		t.Errorf("last attached hook = %q, want the second hook to run on", sb.AttachCmd)
	}
}

// TestRunStartupHooksInteractiveStaysSilentOnACancelledContext pins that a
// cancelled context during the attach is not reported as a hook failure or as an
// interrupt: only a user's Ctrl-C aborts the run, not a cancelled run context.
func TestRunStartupHooksInteractiveStaysSilentOnACancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sb := &msbtest.MockSandbox{
		Name_:    "vm",
		AttachFn: func(context.Context) (int, error) { return 0, context.Canceled },
	}
	ui := termiotest.NewTestMock(t)

	interrupted := runStartupHooks(ctx, sb, []homeconfig.HookSpec{
		{Target: "/home/dev/.hook.sh", Source: "x", HasShebang: true},
	}, &ui, true)

	if interrupted {
		t.Error("runStartupHooks() = true, want a cancelled attach not reported as an interrupt")
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("warnings = %v, want none for a cancelled attach", ui.WarnCalls)
	}
}

// TestRunStartupHooksStopsAndReportsOnInterrupt pins that Ctrl-C during an
// interactive hook skips the remaining hooks and reports the interrupt to the
// caller, so the run stops instead of continuing past a prerequisite the user
// cancelled.
func TestRunStartupHooksStopsAndReportsOnInterrupt(t *testing.T) {
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, os.Interrupt)
	defer signal.Stop(guard)

	attaches := 0
	sb := &msbtest.MockSandbox{
		Name_: "vm",
		AttachFn: func(ctx context.Context) (int, error) {
			attaches++
			//testenv:allow sends SIGINT to this process to exercise the signal scope
			if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
				return 0, err
			}
			select {
			case <-ctx.Done():
				return 0, nil
			case <-time.After(5 * time.Second):
				// A missing signal handler would otherwise hang the test; fail
				// the assertion below instead.
				return 0, errors.New("SIGINT did not cancel the attach")
			}
		},
	}
	ui := termiotest.NewTestMock(t)

	interrupted := runStartupHooks(context.Background(), sb, []homeconfig.HookSpec{
		{Target: "/home/dev/.first.sh", Source: "x", HasShebang: true},
		{Target: "/home/dev/.second.sh", Source: "x", HasShebang: true},
	}, &ui, true)

	if !interrupted {
		t.Error("runStartupHooks() = false, want the interrupt reported")
	}
	if attaches != 1 {
		t.Errorf("attaches = %d, want the remaining hook skipped after the interrupt", attaches)
	}
	if len(ui.WarnCalls) != 1 || !strings.Contains(ui.WarnCalls[0], "interrupted") {
		t.Errorf("warnings = %v, want one naming the interrupt", ui.WarnCalls)
	}
}

// TestRunStartupHooksNonInteractivePassesNoStdin pins that the non-interactive
// arm leaves stdin unconnected, so a prompting hook reads EOF instead of
// blocking on input no terminal can supply.
func TestRunStartupHooksNonInteractivePassesNoStdin(t *testing.T) {
	var got msb.ExecRequest
	sb := &msbtest.MockSandbox{
		Name_: "vm",
		ExecStreamFn: func(_ context.Context, _ string, _ []string, req msb.ExecRequest) (msb.StreamHandle, error) {
			got = req
			return msbtest.NewScriptedStreamHandle(msb.StreamEvent{Kind: msb.StreamEventExited}), nil
		},
	}
	ui := termiotest.NewTestMock(t)

	runStartupHooks(context.Background(), sb, []homeconfig.HookSpec{
		{Target: "/home/dev/.hook.sh", Source: "x", HasShebang: true},
	}, &ui, false)

	if got.TTY || got.StdinPipe {
		t.Errorf("exec request = %+v, want no TTY and no stdin pipe", got)
	}
}

// terminalStdoutUI is a termiotest.Mock whose stdout is a pty, so a hook attach
// sees a real terminal and its reset reaches it.
type terminalStdoutUI struct {
	*termiotest.Mock

	stdout *os.File
}

func (u terminalStdoutUI) StdOut() io.Writer { return u.stdout }

// newTerminalStdoutUI returns a UI writing stdout to a pty and a function that
// closes the terminal side and returns everything written to it.
func newTerminalStdoutUI(t *testing.T) (terminalStdoutUI, func() string) {
	t.Helper()
	master, slave, err := pty.Open()
	if err != nil {
		t.Skipf("no pty available: %v", err)
	}
	t.Cleanup(func() { _ = master.Close(); _ = slave.Close() })
	return terminalStdoutUI{Mock: &termiotest.Mock{}, stdout: slave}, func() string {
		_ = slave.Close()
		written, _ := io.ReadAll(master)
		return string(written)
	}
}

// TestRunStartupHooksInteractiveResetsTerminalOnAbnormalEnd pins that a hook
// attach that ends abnormally — a signal death or an attach error — clears the
// guest TUI's emulator modes before the next launcher message, and that a clean
// exit leaves the terminal untouched.
func TestRunStartupHooksInteractiveResetsTerminalOnAbnormalEnd(t *testing.T) {
	for _, tc := range []struct {
		name     string
		attachFn func(context.Context) (int, error)
		want     bool
	}{
		{"signal death resets", func(context.Context) (int, error) { return -1, nil }, true},
		{"attach error resets", func(context.Context) (int, error) { return 0, errors.New("boom") }, true},
		{"clean exit does not reset", func(context.Context) (int, error) { return 0, nil }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ui, written := newTerminalStdoutUI(t)
			sb := &msbtest.MockSandbox{Name_: "vm", AttachFn: tc.attachFn}

			runStartupHooks(context.Background(), sb, []homeconfig.HookSpec{
				{Target: "/home/dev/.hook.sh", Source: "x", HasShebang: true},
			}, ui, true)

			got := written()
			if contains := strings.Contains(got, termio.TerminalResetSequence); contains != tc.want {
				t.Errorf("terminal received %q, want reset=%v", got, tc.want)
			}
		})
	}
}

// TestRunStartupHooksInteractiveResetsTerminalOnInterrupt pins that Ctrl-C
// during an interactive hook clears the terminal's guest-TUI emulator modes even
// when the cancelled attach reports a clean exit code: from the terminal's point
// of view the interrupt is an abnormal end, and the reset must happen before the
// run aborts.
func TestRunStartupHooksInteractiveResetsTerminalOnInterrupt(t *testing.T) {
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, os.Interrupt)
	defer signal.Stop(guard)

	ui, written := newTerminalStdoutUI(t)
	sb := &msbtest.MockSandbox{
		Name_: "vm",
		AttachFn: func(ctx context.Context) (int, error) {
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
		},
	}

	runStartupHooks(context.Background(), sb, []homeconfig.HookSpec{
		{Target: "/home/dev/.hook.sh", Source: "x", HasShebang: true},
	}, ui, true)

	if got := written(); !strings.Contains(got, termio.TerminalResetSequence) {
		t.Errorf("terminal received %q, want a reset after the interrupt", got)
	}
}

// TestRunStartupHooksInteractiveDoesNotResetOnACancelledContext pins that a
// cancelled run context is not a user interrupt: when the attach ends cleanly
// there is no guest-TUI state to clear, so the terminal is left untouched and the
// run is not reported as interrupted.
func TestRunStartupHooksInteractiveDoesNotResetOnACancelledContext(t *testing.T) {
	ui, written := newTerminalStdoutUI(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sb := &msbtest.MockSandbox{Name_: "vm", AttachFn: func(context.Context) (int, error) { return 0, nil }}

	interrupted := runStartupHooks(ctx, sb, []homeconfig.HookSpec{
		{Target: "/home/dev/.hook.sh", Source: "x", HasShebang: true},
	}, ui, true)

	if interrupted {
		t.Error("runStartupHooks() = true, want a cancelled run not reported as an interrupt")
	}
	if got := written(); strings.Contains(got, termio.TerminalResetSequence) {
		t.Errorf("terminal received %q, want no reset for a clean attach under a cancelled context", got)
	}
}

// TestRunHooksInPhaseRunsOnlyMatchingPhase pins that each phase executes only
// its own hooks in slice order, with an empty phase treated as startup.
func TestRunHooksInPhaseRunsOnlyMatchingPhase(t *testing.T) {
	hooks := []homeconfig.HookSpec{
		{Target: "/home/dev/.docker.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseDocker},
		{Target: "/home/dev/.startup-first.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseStartup},
		{Target: "/home/dev/.ready.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseReady},
		{Target: "/home/dev/.empty.sh", Source: "x", HasShebang: true},
		{Target: "/home/dev/.startup-second.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseStartup},
	}
	for _, tc := range []struct {
		phase homeconfig.HookPhase
		want  []string
	}{
		{
			phase: homeconfig.HookPhaseStartup,
			want: []string{
				"/home/dev/.startup-first.sh",
				"/home/dev/.empty.sh",
				"/home/dev/.startup-second.sh",
			},
		},
		{phase: homeconfig.HookPhaseDocker, want: []string{"/home/dev/.docker.sh"}},
		{phase: homeconfig.HookPhaseReady, want: []string{"/home/dev/.ready.sh"}},
	} {
		t.Run(string(tc.phase), func(t *testing.T) {
			var ran []string
			sb := &msbtest.MockSandbox{
				Name_: "vm",
				ExecStreamFn: func(_ context.Context, command string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
					ran = append(ran, command)
					return msbtest.NewScriptedStreamHandle(msb.StreamEvent{Kind: msb.StreamEventExited}), nil
				},
			}
			ui := termiotest.NewTestMock(t)

			if interrupted := runHooksInPhase(context.Background(), sb, hooks, tc.phase, &ui, false); interrupted {
				t.Fatal("runHooksInPhase() = true, want no interrupt")
			}
			if diff := cmp.Diff(tc.want, ran); diff != "" {
				t.Errorf("ran hooks = %v, want %v (-want +got):\n%s", ran, tc.want, diff)
			}
			wantLog := "running " + string(tc.phase) + " hook " + tc.want[0] +
				" (as dev, via " + tc.want[0] + ")"
			if !slices.Contains(ui.InfoCalls, wantLog) {
				t.Errorf("info calls = %v, want %q", ui.InfoCalls, wantLog)
			}
		})
	}
}

// TestRunHooksInPhaseNormalizesEmptyPhase pins that an empty phase argument is
// treated as startup, matching how an empty hook phase is normalized.
func TestRunHooksInPhaseNormalizesEmptyPhase(t *testing.T) {
	var ran []string
	sb := &msbtest.MockSandbox{
		Name_: "vm",
		ExecStreamFn: func(_ context.Context, command string, _ []string, _ msb.ExecRequest) (msb.StreamHandle, error) {
			ran = append(ran, command)
			return msbtest.NewScriptedStreamHandle(msb.StreamEvent{Kind: msb.StreamEventExited}), nil
		},
	}
	ui := termiotest.NewTestMock(t)
	hooks := []homeconfig.HookSpec{
		{Target: "/home/dev/.startup.sh", Source: "x", HasShebang: true, Phase: homeconfig.HookPhaseStartup},
		{Target: "/home/dev/.empty.sh", Source: "x", HasShebang: true},
	}

	if interrupted := runHooksInPhase(context.Background(), sb, hooks, "", &ui, false); interrupted {
		t.Fatal("runHooksInPhase() = true, want no interrupt")
	}
	want := []string{"/home/dev/.startup.sh", "/home/dev/.empty.sh"}
	if diff := cmp.Diff(want, ran); diff != "" {
		t.Errorf("ran hooks = %v, want %v (-want +got):\n%s", ran, want, diff)
	}
	wantLog := "running startup hook /home/dev/.startup.sh (as dev, via /home/dev/.startup.sh)"
	if !slices.Contains(ui.InfoCalls, wantLog) {
		t.Errorf("info calls = %v, want %q", ui.InfoCalls, wantLog)
	}
}

// TestWarnDockerHooksWithoutEngineWarnsOnlyDockerHooks pins that the warning
// loop skips non-docker hooks and keeps scanning after them, warning each
// docker-phase hook.
func TestWarnDockerHooksWithoutEngineWarnsOnlyDockerHooks(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	warnDockerHooksWithoutEngine([]homeconfig.HookSpec{
		{Target: "/home/dev/.startup.sh", Phase: homeconfig.HookPhaseStartup},
		{Target: "/home/dev/.docker-a.sh", Phase: homeconfig.HookPhaseDocker},
		{Target: "/home/dev/.ready.sh", Phase: homeconfig.HookPhaseReady},
		{Target: "/home/dev/.docker-b.sh", Phase: homeconfig.HookPhaseDocker},
	}, &ui)

	want := []string{
		"docker hook /home/dev/.docker-a.sh: the runner image has no Docker engine; running it anyway",
		"docker hook /home/dev/.docker-b.sh: the runner image has no Docker engine; running it anyway",
	}
	if diff := cmp.Diff(want, ui.WarnCalls); diff != "" {
		t.Errorf("warnings = %v, want %v (-want +got):\n%s", ui.WarnCalls, want, diff)
	}
}

// TestRunHooksInPhaseLaunchesDetachedHook pins the detached launch shape: the
// same command, user, and HOME as a blocking hook, stdin closed, no attach or
// stream, and the returned job handle closed without killing the job.
func TestRunHooksInPhaseLaunchesDetachedHook(t *testing.T) {
	cases := []struct {
		name        string
		hook        homeconfig.HookSpec
		interactive bool
		wantUser    string
		wantHome    string
		wantCmd     string
		wantArgs    []string
	}{
		{
			name: "shebang",
			hook: homeconfig.HookSpec{
				Target:     "/home/dev/.vpn/connect.sh",
				Source:     "x",
				HasShebang: true,
				Phase:      homeconfig.HookPhaseStartup,
				Detached:   true,
			},
			wantUser: guest.DefaultUser,
			wantHome: "/home/dev",
			wantCmd:  "/home/dev/.vpn/connect.sh",
		},
		{
			name: "no shebang",
			hook: homeconfig.HookSpec{
				Target:   "/home/dev/.vpn/connect.sh",
				Source:   "x",
				Phase:    homeconfig.HookPhaseDocker,
				Detached: true,
			},
			wantUser: guest.DefaultUser,
			wantHome: "/home/dev",
			wantCmd:  "/bin/sh",
			wantArgs: []string{"/home/dev/.vpn/connect.sh"},
		},
		{
			name: "root ignores interactive",
			hook: homeconfig.HookSpec{
				Target:     "/home/dev/.vpn/connect.sh",
				Source:     "x",
				Root:       true,
				HasShebang: true,
				Phase:      homeconfig.HookPhaseReady,
				Detached:   true,
			},
			interactive: true,
			wantUser:    guest.RootUser,
			wantHome:    "/root",
			wantCmd:     "/home/dev/.vpn/connect.sh",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := &[]msbtest.MockDetachedCall{}
			job := &msbtest.MockJob{}
			sb := &msbtest.MockSandbox{Name_: "vm", ExecDetachedCalls: calls, Job_: job}
			ui := termiotest.NewTestMock(t)

			if interrupted := runHooksInPhase(
				context.Background(),
				sb,
				[]homeconfig.HookSpec{tc.hook},
				tc.hook.Phase,
				&ui,
				tc.interactive,
			); interrupted {
				t.Fatal("runHooksInPhase() = true, want no interrupt")
			}
			if len(*calls) != 1 {
				t.Fatalf("detached calls = %+v, want one", *calls)
			}
			got := (*calls)[0]
			if got.Cmd != tc.wantCmd {
				t.Errorf("launched %q, want %q", got.Cmd, tc.wantCmd)
			}
			if diff := cmp.Diff(tc.wantArgs, got.Args); diff != "" {
				t.Errorf("launched args (-want +got):\n%s", diff)
			}
			if got.Spec.User != tc.wantUser || got.Spec.Env["HOME"] != tc.wantHome {
				t.Errorf("spec user/HOME = %q/%q, want %q/%q",
					got.Spec.User, got.Spec.Env["HOME"], tc.wantUser, tc.wantHome)
			}
			if !got.Spec.StdinNull {
				t.Error("StdinNull = false, want true")
			}
			if sb.ExecStreamCmd != "" || sb.AttachCmd != "" {
				t.Errorf("detached hook used ExecStream %q or Attach %q, want neither", sb.ExecStreamCmd, sb.AttachCmd)
			}
			if !job.DidClose || job.DidKill {
				t.Errorf("job DidClose=%v DidKill=%v, want closed and not killed", job.DidClose, job.DidKill)
			}
			wantLog := "starting detached " + string(tc.hook.Phase) + " hook " + tc.hook.Target +
				" (as " + tc.wantUser + ", via " + tc.wantCmd + ")"
			if !slices.Contains(ui.InfoCalls, wantLog) {
				t.Errorf("info calls = %v, want %q", ui.InfoCalls, wantLog)
			}
		})
	}
}

// TestRunHooksInPhaseDetachedFailureWarnsAndContinues pins that a detached
// launch error only warns and later hooks still launch, and that a job-handle
// close error is verbose and non-fatal.
func TestRunHooksInPhaseDetachedFailureWarnsAndContinues(t *testing.T) {
	calls := &[]msbtest.MockDetachedCall{}
	launchErr := errors.New("launch boom")
	closeErr := errors.New("close boom")
	secondJob := &msbtest.MockJob{CloseErr: closeErr}
	attempts := 0
	sb := &msbtest.MockSandbox{
		Name_:             "vm",
		ExecDetachedCalls: calls,
		ExecDetachedFn: func(context.Context, string, []string, msb.JobSpec) (msb.Job, error) {
			attempts++
			if attempts == 1 {
				return nil, launchErr
			}
			return secondJob, nil
		},
	}
	ui := termiotest.NewTestMock(t)

	interrupted := runHooksInPhase(
		context.Background(),
		sb,
		[]homeconfig.HookSpec{
			{Target: "/home/dev/.first.sh", Source: "x", HasShebang: true, Detached: true},
			{Target: "/home/dev/.second.sh", Source: "x", HasShebang: true, Detached: true},
		},
		homeconfig.HookPhaseStartup,
		&ui,
		false,
	)
	if interrupted {
		t.Fatal("runHooksInPhase() = true, want no interrupt")
	}
	if len(*calls) != 2 || (*calls)[1].Cmd != "/home/dev/.second.sh" {
		t.Fatalf("detached calls = %+v, want both hooks attempted", *calls)
	}
	if len(ui.WarnCalls) != 1 ||
		!strings.Contains(ui.WarnCalls[0], "detached startup hook /home/dev/.first.sh failed") ||
		!strings.Contains(ui.WarnCalls[0], "launch boom") {
		t.Errorf("warnings = %v, want one naming the failed detached hook and its error", ui.WarnCalls)
	}
	if !secondJob.DidClose {
		t.Error("second job handle was not closed")
	}
	if !slices.ContainsFunc(ui.VerboseCalls, func(call string) bool {
		return strings.Contains(call, "closing detached startup hook /home/dev/.second.sh handle failed") &&
			strings.Contains(call, "close boom")
	}) {
		t.Errorf("verbose calls = %v, want the close-handle failure", ui.VerboseCalls)
	}
}

// TestSetupBootSetupLockSeamResolution pins the boot-setup lock seam: a nil
// seam uses the production per-key lock beside ensure-vm.lock, and an injected
// lock is called with the caller's context, the setup's own key, and the wait
// callback, returning its release and error.
func TestSetupBootSetupLockSeamResolution(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	release, err := setupBootSetupLock(context.Background(), SetupSeams{}, testVMKey(), nil)
	if err != nil {
		t.Fatalf("setupBootSetupLock with a nil seam: %v", err)
	}
	lockPath := filepath.Join(state.ProjectVMLockDir(testVMKey()), state.BootSetupLockName)
	if _, statErr := os.Stat(lockPath); statErr != nil {
		release()
		t.Fatalf("the boot-setup lock file %s: %v", lockPath, statErr)
	}
	release()

	type ctxKey struct{}
	ctx := context.WithValue(context.Background(), ctxKey{}, "marker")
	seamKey := options.ProjectVMKey{}
	seamSawMarker := false
	seam := func(
		gotCtx context.Context, k options.ProjectVMKey, onWait func(),
	) (func(), error) {
		seamSawMarker = gotCtx.Value(ctxKey{}) == "marker"
		seamKey = k
		if onWait == nil {
			t.Error("the wait callback was not passed to the injected seam")
		}
		return func() {}, nil
	}
	release, err = setupBootSetupLock(ctx, SetupSeams{BootSetupLock: seam}, testVMKey(), func() {})
	if err != nil || release == nil {
		t.Errorf(
			"setupBootSetupLock with an injected seam = (releaseSet %v, %v), want the seam's release",
			release != nil,
			err,
		)
	} else {
		release()
	}
	if !seamSawMarker {
		t.Error("the injected seam did not receive the caller's context")
	}
	if seamKey != (options.ProjectVMKey{Slug: testVMKey().Slug, Agent: testVMKey().Agent}) {
		t.Errorf("seam key = %+v, want the setup's own key", seamKey)
	}
}
