package session

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func TestReapOnLastClientDoesNotWaitForSessions(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	var shellCalls []string
	sb := &msbtest.MockSandbox{
		Name_:      "test-vm",
		ShellCalls: &shellCalls,
		ShellOut: map[string]msb.ShellResult{
			runningContainersProbeCmd: msbtest.NewTestResult(true, 0, "abc123\n", "", nil),
		},
	}
	ui := &termiotest.Mock{}

	if err := reapOnLastClient(
		context.Background(),
		state.Key{Slug: "nowait", Agent: "opencode2"},
		sb,
		ui,
	); err != nil {
		t.Fatalf("reapOnLastClient: %v", err)
	}
	if len(ui.SpinnerCalls) != 0 {
		t.Errorf("expected no quiescence spinner, got %v", ui.SpinnerCalls)
	}
	for _, call := range shellCalls {
		if strings.Contains(call, "/session/status") || strings.Contains(call, "/question") {
			t.Errorf("reaper polled session status: %q", call)
		}
	}
	if len(ui.WarnCalls) == 0 || !strings.Contains(ui.WarnCalls[0], "container") {
		t.Errorf("expected the running-container warning, got %v", ui.WarnCalls)
	}
}

func TestReapOnLastClientNoOpWhenOtherClientsActive(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	slug := "otherproj"
	release, err := state.AcquireClientLease(state.Key{Slug: slug, Agent: "opencode2"})
	if err != nil {
		t.Fatalf("state.AcquireClientLease: %v", err)
	}
	defer release()

	ui := &termiotest.Mock{}
	var shellCalls, execCalls []string
	sb := &msbtest.MockSandbox{Name_: "test-vm", ShellCalls: &shellCalls, ExecCalls: &execCalls}

	if err := reapOnLastClient(
		context.Background(),
		state.Key{Slug: slug, Agent: "opencode2"},
		sb,
		ui,
	); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if len(shellCalls) != 0 || len(execCalls) != 0 {
		t.Errorf(
			"reaper touched the sandbox while another client is attached: shell %v, exec %v",
			shellCalls,
			execCalls,
		)
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("expected no warnings on no-op, got %v", ui.WarnCalls)
	}
}

func TestReapOnLastClientCanceledContextStillWarns(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	sb := canceledContextSandbox{Sandbox: msbtest.NewMockSandbox(msbtest.SandboxOpts{
		ShellOut: map[string]msb.ShellResult{
			runningContainersProbeCmd: msbtest.NewTestResult(true, 0, "abc123\n", "", nil),
		},
	})}
	ui := &termiotest.Mock{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := reapOnLastClient(
		ctx,
		state.Key{Slug: "canceledprobe", Agent: "opencode2"},
		sb,
		ui,
	); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if len(ui.WarnCalls) == 0 || !strings.Contains(ui.WarnCalls[0], "container") {
		t.Errorf("expected a running-container warning despite the canceled context, got %v", ui.WarnCalls)
	}
}

func TestReapOnLastClientWarnsWhenContainersRunning(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	sb := msbtest.NewMockSandbox(msbtest.SandboxOpts{
		ShellOut: map[string]msb.ShellResult{
			runningContainersProbeCmd: msbtest.NewTestResult(true, 0, "abc123\n", "", nil),
		},
	})
	ui := &termiotest.Mock{}

	if err := reapOnLastClient(
		context.Background(),
		state.Key{Slug: "dockerwarnproj", Agent: "opencode2"},
		sb,
		ui,
	); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if len(ui.WarnCalls) == 0 || !strings.Contains(ui.WarnCalls[0], "container") {
		t.Errorf("expected a running-container warning, got %v", ui.WarnCalls)
	}
}

func TestReapOnLastClientProbesRegardlessOfDockerSetting(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	var shellCalls []string
	sb := &msbtest.MockSandbox{Name_: "test-vm", ShellCalls: &shellCalls}
	ui := &termiotest.Mock{}

	if err := reapOnLastClient(
		context.Background(),
		state.Key{Slug: "nodockerproj", Agent: "opencode2"},
		sb,
		ui,
	); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if !slices.Contains(shellCalls, runningContainersProbeCmd) {
		t.Errorf("probe must run regardless of the docker setting, got shell calls %v", shellCalls)
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("an empty/failed probe must not warn, got %v", ui.WarnCalls)
	}
}

func TestReapOnLastClientNoContainerProbeWhenSandboxNil(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	ui := &termiotest.Mock{}

	if err := reapOnLastClient(
		context.Background(),
		state.Key{Slug: "nilsandboxproj", Agent: "opencode2"},
		nil,
		ui,
	); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("expected no warnings without a sandbox, got %v", ui.WarnCalls)
	}
}

// TestWarnRunningContainers covers the container probe: it warns only when the
// command succeeds and reports at least one running container.
func TestWarnRunningContainers(t *testing.T) {
	tests := []struct {
		name     string
		out      msb.ShellResult
		shellErr error
		wantWarn bool
	}{
		{"containers", msbtest.NewTestResult(true, 0, "id1\nid2\n", "", nil), nil, true},
		{"none", msbtest.NewTestResult(true, 0, "", "", nil), nil, false},
		{"blank lines", msbtest.NewTestResult(true, 0, "\n  \n", "", nil), nil, false},
		// A failed probe that still printed a container id must not warn: the
		// exit status, not the output alone, decides.
		{"probe failure with output", msbtest.NewTestResult(false, 1, "id1\n", "cannot connect", nil), nil, false},
		{"nil result", nil, nil, false},
		{"shell error", nil, errors.New("boom"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ui := &termiotest.Mock{}
			sb := msbtest.NewMockSandbox(msbtest.SandboxOpts{
				ShellOut: map[string]msb.ShellResult{runningContainersProbeCmd: tt.out},
				ShellErr: tt.shellErr,
			})
			warnRunningContainers(context.Background(), sb, ui)
			if got := len(ui.WarnCalls) > 0; got != tt.wantWarn {
				t.Errorf("warn = %v (calls %v), want %v", got, ui.WarnCalls, tt.wantWarn)
			}
			if tt.wantWarn && !strings.Contains(ui.WarnCalls[0], "2") {
				t.Errorf("warning must carry the container count, got %q", ui.WarnCalls[0])
			}
		})
	}
}

// TestWarnRunningContainersShellErrorWithPartialResultDoesNotWarn pins the error
// guard: an error from Shell must short-circuit before any output is counted,
// even when a result is also returned.
func TestWarnRunningContainersShellErrorWithPartialResultDoesNotWarn(t *testing.T) {
	ui := &termiotest.Mock{}
	sb := errWithResultSandbox{
		MockSandbox: &msbtest.MockSandbox{},
		out:         msbtest.NewTestResult(true, 0, "id1\n", "", nil),
		err:         errors.New("partial failure"),
	}
	warnRunningContainers(context.Background(), sb, ui)
	if len(ui.WarnCalls) != 0 {
		t.Errorf("a Shell error must not warn even with a partial result, got %v", ui.WarnCalls)
	}
}

// TestWarnRunningContainersCanceledContextStillWarns pins the serve-only exit
// path: the triggering context is canceled by the time the probe runs, and a
// probe that used it directly (as the SDK aborts on cancellation) would silently
// drop the warning. The probe must run on its own non-canceled context.
func TestWarnRunningContainersCanceledContextStillWarns(t *testing.T) {
	ui := &termiotest.Mock{}
	sb := canceledContextSandbox{Sandbox: msbtest.NewMockSandbox(msbtest.SandboxOpts{
		ShellOut: map[string]msb.ShellResult{
			runningContainersProbeCmd: msbtest.NewTestResult(true, 0, "abc123\n", "", nil),
		},
	})}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	warnRunningContainers(ctx, sb, ui)
	if len(ui.WarnCalls) == 0 || !strings.Contains(ui.WarnCalls[0], "container") {
		t.Errorf("probe must survive a canceled context, got warnings %v", ui.WarnCalls)
	}
}

// TestContainerProbeTimeout pins the probe budget. The probe answers instantly
// or fails, so the ±1 mutations of the literal are unobservable through an
// immediate mock — but the value is not a false equivalent: a daemon answering
// between 4s and 5s warns at 5s and does not at 4s. Assert the exact duration,
// as dockerdReadyTimeoutDefault and heavyweightReadyTimeout do.
func TestContainerProbeTimeout(t *testing.T) {
	if containerProbeTimeout != 5*time.Second {
		t.Errorf("containerProbeTimeout = %s, want 5s", containerProbeTimeout)
	}
}

// touchRecorder is a SandboxActivity double that counts touches. The count is
// atomic: the keeper touches from its own goroutine while the test reads it.
type touchRecorder struct {
	touches atomic.Int32
	err     error
}

func (r *touchRecorder) Touch(context.Context) error {
	r.touches.Add(1)
	return r.err
}

// TestKeeperIntervalClamps pins the keeper cadence: half the idle timeout,
// floored at 1s and capped at 2s so a stale run-level derivation cannot outrun
// a reused VM's live timer.
func TestKeeperIntervalClamps(t *testing.T) {
	for _, tc := range []struct {
		idle, want time.Duration
	}{
		{0, 1 * time.Second},
		{1 * time.Second, 1 * time.Second},
		{2 * time.Second, 1 * time.Second},
		{4 * time.Second, 2 * time.Second},
		{10 * time.Second, 2 * time.Second},
		{10 * time.Minute, 2 * time.Second},
	} {
		if got := keeperInterval(tc.idle); got != tc.want {
			t.Errorf("keeperInterval(%v) = %v, want %v", tc.idle, got, tc.want)
		}
	}
}

// TestKeepVMAliveTouchesUntilStopped pins that the real keeper touches the VM
// and stops touching once released.
func TestKeepVMAliveTouchesUntilStopped(t *testing.T) {
	restore := swapKeeperInterval(t, time.Millisecond)
	defer restore()

	sb := &touchRecorder{}
	stop := keepVMAlive(context.Background(), sb, options.DefaultVMIdleTimeout)
	touched := false
	for range 50 {
		if sb.touches.Load() > 0 {
			touched = true
			break
		}
		time.Sleep(time.Millisecond) //testenv:allow poll until the keeper's first touch lands
	}
	if !touched {
		t.Fatal("keepVMAlive never touched the VM")
	}
	if err := stop(); err != nil {
		t.Fatalf("stop() = %v, want nil after successful touches", err)
	}
	before := sb.touches.Load()
	time.Sleep(5 * time.Millisecond) //testenv:allow a negative assertion: the keeper must touch no more after stop()
	if got := sb.touches.Load(); got != before {
		t.Errorf("keeper touched %d more times after stop()", got-before)
	}
}

// TestKeepVMAliveReturnsLastTouchError pins the observability contract: a
// failing touch is tolerated (the loop keeps going) and the last error is
// returned by the stop func.
func TestKeepVMAliveReturnsLastTouchError(t *testing.T) {
	restore := swapKeeperInterval(t, time.Millisecond)
	defer restore()

	boom := errors.New("touch boom")
	sb := &touchRecorder{err: boom}
	stop := keepVMAlive(context.Background(), sb, options.DefaultVMIdleTimeout)
	for range 50 {
		if sb.touches.Load() >= 2 {
			break
		}
		time.Sleep(time.Millisecond) //testenv:allow poll until the keeper's second touch lands
	}
	if sb.touches.Load() < 2 {
		t.Fatalf("keeper stopped after one touch (%d), want it to tolerate the error and keep going", sb.touches.Load())
	}
	if err := stop(); !errors.Is(err, boom) {
		t.Errorf("stop() = %v, want %v", err, boom)
	}
}

// TestKeepVMAliveImmediateTouch pins the pre-ticker touch's error surfacing:
// with a ticker that cannot fire during the test, the immediate touch's error
// is what the stop func reports. A STATEMENT_REMOVE of the assignment leaves
// the Touch call in place but drops lastErr, so the stop func would report nil.
func TestKeepVMAliveImmediateTouch(t *testing.T) {
	restore := swapKeeperInterval(t, time.Hour)
	defer restore()

	boom := errors.New("immediate touch boom")
	sb := &touchRecorder{err: boom}
	stop := keepVMAlive(context.Background(), sb, options.DefaultVMIdleTimeout)
	touched := false
	for range 50 {
		if sb.touches.Load() > 0 {
			touched = true
			break
		}
		time.Sleep(time.Millisecond) //testenv:allow poll until the immediate touch lands
	}
	if !touched {
		t.Fatal("keepVMAlive did not perform the immediate touch")
	}
	if got := sb.touches.Load(); got != 1 {
		t.Errorf("touches = %d, want exactly the immediate touch (1)", got)
	}
	if err := stop(); !errors.Is(err, boom) {
		t.Errorf("stop() = %v, want %v from the immediate touch", err, boom)
	}
}

// TestKeepVMAliveReturnsLaterTickerError pins that a ticker touch's error is
// what the stop func returns: a first success followed by a failing ticker
// touch must surface the later error, so the two touch assignments cannot be
// confused.
func TestKeepVMAliveReturnsLaterTickerError(t *testing.T) {
	restore := swapKeeperInterval(t, time.Millisecond)
	defer restore()

	boom := errors.New("later touch boom")
	var calls atomic.Int64
	sb := &msbtest.MockSandbox{TouchFn: func(context.Context) error {
		if calls.Add(1) == 1 {
			return nil
		}
		return boom
	}}
	stop := keepVMAlive(context.Background(), sb, options.DefaultVMIdleTimeout)
	for range 50 {
		if calls.Load() >= 2 {
			break
		}
		time.Sleep(time.Millisecond) //testenv:allow poll until a later ticker touch lands
	}
	if calls.Load() < 2 {
		t.Fatalf("keeper made %d touches, want a later ticker touch", calls.Load())
	}
	if err := stop(); !errors.Is(err, boom) {
		t.Errorf("stop() = %v, want %v from the later ticker touch", err, boom)
	}
}

// TestKeepVMAliveDropsCancellation pins that a touch canceled by the stop is a
// normal release: the stop func reports no error, so the callers' release path
// does not log a false "vm keepalive touch failed".
func TestKeepVMAliveDropsCancellation(t *testing.T) {
	restore := swapKeeperInterval(t, time.Millisecond)
	defer restore()

	sb := &touchRecorder{err: context.Canceled}
	stop := keepVMAlive(context.Background(), sb, options.DefaultVMIdleTimeout)
	// Wait for a touch to land before stopping: the canceled-touch path only
	// exercises the cancellation-drop guard once a Touch has been observed, so
	// stopping first would let the keeper see keeperCtx.Done() and return nil
	// without the guard.
	touched := false
	for range 50 {
		if sb.touches.Load() > 0 {
			touched = true
			break
		}
		time.Sleep(time.Millisecond) //testenv:allow poll until the keeper's first touch lands
	}
	if !touched {
		t.Fatal("keepVMAlive never touched the VM")
	}
	if err := stop(); err != nil {
		t.Errorf("stop() = %v, want nil for a canceled touch", err)
	}
}

// swapKeeperInterval lowers the keeper cadence for a test and restores it.
func swapKeeperInterval(t *testing.T, d time.Duration) func() {
	t.Helper()
	orig := keeperInterval
	keeperInterval = func(time.Duration) time.Duration { return d }
	return func() { keeperInterval = orig }
}
