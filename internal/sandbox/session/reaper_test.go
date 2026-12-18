package session

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// reattachSandbox drives the reattach from the second status poll; embedding
// MockSandbox supplies the composite (including Touch), and the Shell override
// keeps the stateful poll counter a plain MockSandbox cannot express.
type reattachSandbox struct {
	*msbtest.MockSandbox

	statusPolls  int
	releaseLease func()
}

func (s *reattachSandbox) Shell(_ context.Context, command string, _ msb.ExecRequest) (msb.ShellResult, error) {
	if command != "curl -sf http://127.0.0.1:4096/session/status" {
		return msbtest.NewTestResult(false, 1, "", "", nil), nil
	}
	s.statusPolls++
	if s.statusPolls == 2 {
		s.releaseLease, _ = state.AcquireClientLease(state.Key{Slug: "reattachproj", Agent: "opencode2"})
	}
	return msbtest.NewTestResult(true, 0, `{"s1":{"type":"busy","attempt":0}}`, "", nil), nil
}

func TestReapOnLastClient_ClientReattachesDuringWait(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	origInterval := waitQuiescentPollInterval
	waitQuiescentPollInterval = 10 * time.Millisecond
	t.Cleanup(func() { waitQuiescentPollInterval = origInterval })

	slug := "reattachproj"
	ui := &termiotest.Mock{}
	leaseKey := state.Key{Slug: slug, Agent: "opencode2"}

	// The second session-status poll reattaches a client, so the next poll's
	// client check aborts the reaper. Driving the reattach from the poll replaces
	// the sleep that only guessed which poll would see it.
	sb := &reattachSandbox{MockSandbox: &msbtest.MockSandbox{Name_: "test-vm"}}
	t.Cleanup(func() {
		if sb.releaseLease != nil {
			sb.releaseLease()
		}
	})

	err := reapOnLastClient(
		context.Background(),
		v1SessionStatusResolved(t),
		leaseKey,
		sb,
		options.ReapPolicy{},
		options.DefaultVMIdleTimeout,
		ui,
	)
	if err != nil {
		t.Fatalf("reapOnLastClient: expected no error on client reattach, got %v", err)
	}

	found := false
	for _, v := range ui.VerboseCalls {
		if strings.Contains(v, "client reattached during wait") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected reattach verbose log, got %v", ui.VerboseCalls)
	}
}

func TestReapOnLastClient_NoOpWhenOtherClientsActive(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	slug := "otherproj"
	release, _ := state.AcquireClientLease(state.Key{Slug: slug, Agent: "opencode2"})
	defer release()

	ui := &termiotest.Mock{}
	var shellCalls, execCalls []string
	sb := &msbtest.MockSandbox{Name_: "test-vm", ShellCalls: &shellCalls, ExecCalls: &execCalls}

	err := reapOnLastClient(
		context.Background(),
		v1SessionStatusResolved(t),
		state.Key{Slug: slug, Agent: "opencode2"},
		sb,
		options.ReapPolicy{},
		options.DefaultVMIdleTimeout,
		ui,
	)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if len(shellCalls) != 0 || len(execCalls) != 0 {
		t.Errorf(
			"reaper touched the sandbox while another client is attached: shell %v, exec %v",
			shellCalls,
			execCalls,
		)
	}

	for _, w := range ui.WarnCalls {
		if w != "" {
			t.Errorf("expected no warnings on no-op, got: %q", w)
		}
	}
}

func TestReapOnLastClient_ClientLeaseHeld_NoReap(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	slug := "leaseproj"
	release, err := state.AcquireClientLease(state.Key{Slug: slug, Agent: "opencode2"})
	if err != nil {
		t.Fatalf("state.AcquireClientLease: %v", err)
	}
	defer release()

	// CountActiveClients >= 1 because current process holds the lease.
	ui := &termiotest.Mock{}
	sb := msbtest.NewMockSandbox(msbtest.SandboxOpts{})

	err = reapOnLastClient(
		context.Background(),
		v1SessionStatusResolved(t),
		state.Key{Slug: slug, Agent: "opencode2"},
		sb,
		options.ReapPolicy{},
		options.DefaultVMIdleTimeout,
		ui,
	)
	if err != nil {
		t.Fatalf("expected no error (lease held), got %v", err)
	}
}

func TestReapOnLastClient_AutoStopOnActiveSessions_ReturnsImmediately(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	slug := "nopollproj"

	ui := &termiotest.Mock{}
	sb := msbtest.NewMockSandbox(msbtest.SandboxOpts{})

	err := reapOnLastClient(
		context.Background(),
		v1SessionStatusResolved(t),
		state.Key{Slug: slug, Agent: "opencode2"},
		sb,
		options.ReapPolicy{AutoStopOnActiveSessions: true},
		options.DefaultVMIdleTimeout,
		ui,
	)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	// Spinner should NOT be created (no polling in auto-stop mode).
	if len(ui.SpinnerCalls) != 0 {
		t.Errorf("expected no spinner in auto-stop, got %d spinner calls", len(ui.SpinnerCalls))
	}

	// Should log via Verbose.
	found := false
	for _, v := range ui.VerboseCalls {
		if v != "" && len(v) > 0 {
			found = true
			break
		}
	}
	if !found {
		t.Error("expected verbose log in auto-stop mode")
	}
}

func TestReapOnLastClient_WaitMode_IdleFromStart(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	slug := "idleproj"

	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{Name_: "test-vm"}
	sb.ShellOut = map[string]msb.ShellResult{
		"curl -sf http://127.0.0.1:4096/session/status": msbtest.NewTestResult(
			true,
			0,
			`{"s1":{"type":"idle","attempt":0}}`,
			"",
			nil,
		),
	}
	sb.ExecOut = map[string]msb.ShellResult{
		"sleep 1h": msbtest.NewTestResult(true, 0, "", "", nil),
	}

	err := reapOnLastClient(
		context.Background(),
		v1SessionStatusResolved(t),
		state.Key{Slug: slug, Agent: "opencode2"},
		sb,
		options.ReapPolicy{},
		options.DefaultVMIdleTimeout,
		ui,
	)
	if err != nil {
		t.Fatalf("ReapOnLastClient: expected no error, got %v", err)
	}
}

func TestReapOnLastClient_WaitMode_EmptyStatus(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	slug := "emptyproj"

	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{Name_: "test-vm"}
	sb.ShellOut = map[string]msb.ShellResult{
		"curl -sf http://127.0.0.1:4096/session/status": msbtest.NewTestResult(true, 0, `{}`, "", nil),
	}
	sb.ExecOut = map[string]msb.ShellResult{
		"sleep 1h": msbtest.NewTestResult(true, 0, "", "", nil),
	}

	err := reapOnLastClient(
		context.Background(),
		v1SessionStatusResolved(t),
		state.Key{Slug: slug, Agent: "opencode2"},
		sb,
		options.ReapPolicy{},
		options.DefaultVMIdleTimeout,
		ui,
	)
	if err != nil {
		t.Fatalf("ReapOnLastClient: expected no error, got %v", err)
	}
}

// TestReapOnLastClient_WaitMode_RetryBelowCapKeepsWaiting pins the tolerated
// retry rule through the wait loop, not just the quiescence helper: a session
// retrying below auto-stop-max-session-retries is in-flight work, so the reaper
// keeps holding the VM. The short context turns "kept waiting" into a deadline
// error; releasing early would return nil.
func TestReapOnLastClient_WaitMode_RetryBelowCapKeepsWaiting(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	shortCtx, shortCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer shortCancel()

	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{
		Name_: "test-vm",
		ShellOut: map[string]msb.ShellResult{
			"curl -sf http://127.0.0.1:4096/session/status": msbtest.NewTestResult(
				true, 0, `{"s1":{"type":"retry","attempt":5}}`, "", nil,
			),
		},
	}
	sb.ExecOut = map[string]msb.ShellResult{
		"sleep 1h": msbtest.NewTestResult(true, 0, "", "", nil),
	}

	err := reapOnLastClient(
		shortCtx,
		v1SessionStatusResolved(t),
		state.Key{Slug: "retrybelowproj", Agent: "opencode2"},
		sb,
		options.ReapPolicy{},
		options.DefaultVMIdleTimeout,
		ui,
	)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("reaper returned %v; a below-cap retry must hold the VM until the context expires", err)
	}
	if !slices.ContainsFunc(ui.VerboseCalls, func(line string) bool {
		return strings.Contains(line, "retry=below-cap")
	}) {
		t.Errorf("expected the wait line to report the below-cap retry state, got %v", ui.VerboseCalls)
	}
}

// TestReapOnLastClient_WaitMode_RetryAtOrOverCapReaps pins the other side of the
// boundary through the wait loop: once a retry reaches
// auto-stop-max-session-retries it has spent the tolerated attempts and must no
// longer hold the VM. The bounded context only guards a regression that holds
// forever.
func TestReapOnLastClient_WaitMode_RetryAtOrOverCapReaps(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	tests := []struct {
		name   string
		status string
	}{
		{"at cap", `{"s1":{"type":"retry","attempt":10}}`},
		{"over cap", `{"s1":{"type":"retry","attempt":11}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()

			ui := &termiotest.Mock{}
			sb := &msbtest.MockSandbox{
				Name_: "test-vm",
				ShellOut: map[string]msb.ShellResult{
					"curl -sf http://127.0.0.1:4096/session/status": msbtest.NewTestResult(true, 0, tt.status, "", nil),
				},
			}
			sb.ExecOut = map[string]msb.ShellResult{
				"sleep 1h": msbtest.NewTestResult(true, 0, "", "", nil),
			}

			err := reapOnLastClient(
				ctx,
				v1SessionStatusResolved(t),
				state.Key{Slug: "retrycapproj", Agent: "opencode2"},
				sb,
				options.ReapPolicy{},
				options.DefaultVMIdleTimeout,
				ui,
			)
			if err != nil {
				t.Fatalf("reaper returned %v; a retry at or over the cap must release the VM", err)
			}
		})
	}
}

func TestReapOnLastClient_ContextCancelled(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	// Session status is busy, so the poll loop keeps waiting.
	// Use a short timeout context that expires during the 2s ticker wait.
	shortCtx, shortCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer shortCancel()

	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{Name_: "test-vm"}
	sb.ShellOut = map[string]msb.ShellResult{
		"curl -sf http://127.0.0.1:4096/session/status": msbtest.NewTestResult(
			true,
			0,
			`{"s1":{"type":"busy","attempt":0}}`,
			"",
			nil,
		),
	}
	sb.ExecOut = map[string]msb.ShellResult{
		"sleep 1h": msbtest.NewTestResult(true, 0, "", "", nil),
	}

	err := reapOnLastClient(
		shortCtx,
		v1SessionStatusResolved(t),
		state.Key{Slug: "ctxproj", Agent: "opencode2"},
		sb,
		options.ReapPolicy{},
		options.DefaultVMIdleTimeout,
		ui,
	)
	if err == nil {
		t.Fatal("expected error when context times out")
	}
}

func TestReapOnLastClient_WaitMode_BusyWithQuestionReaps(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	slug := "qproj"
	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{
		Name_: "test-vm",
		ShellOut: map[string]msb.ShellResult{
			"curl -sf http://127.0.0.1:4096/session/status": msbtest.NewTestResult(
				true, 0, `{"s1":{"type":"busy","attempt":0}}`, "", nil,
			),
			"curl -sf http://127.0.0.1:4096/question": msbtest.NewTestResult(
				true, 0, `[{"id":"que_1","sessionID":"s1","questions":[]}]`, "", nil,
			),
		},
	}
	sb.ExecOut = map[string]msb.ShellResult{
		"sleep 1h": msbtest.NewTestResult(true, 0, "", "", nil),
	}
	err := reapOnLastClient(
		context.Background(),
		v1SessionStatusResolved(t),
		state.Key{Slug: slug, Agent: "opencode2"},
		sb,
		options.ReapPolicy{},
		options.DefaultVMIdleTimeout,
		ui,
	)
	if err != nil {
		t.Fatalf("ReapOnLastClient: expected no error, got %v", err)
	}
}

func TestReapOnLastClient_WaitMode_BusyWithQuestionErrorKeepsPolling(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	slug := "qerrproj"
	shortCtx, shortCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer shortCancel()
	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{
		Name_: "test-vm",
		ShellOut: map[string]msb.ShellResult{
			"curl -sf http://127.0.0.1:4096/session/status": msbtest.NewTestResult(
				true, 0, `{"s1":{"type":"busy","attempt":0}}`, "", nil,
			),
			// /question returns a non-success (curl) so the session stays busy.
			"curl -sf http://127.0.0.1:4096/question": msbtest.NewTestResult(false, 7, "", "curl error", nil),
		},
	}
	sb.ExecOut = map[string]msb.ShellResult{
		"sleep 1h": msbtest.NewTestResult(true, 0, "", "", nil),
	}
	err := reapOnLastClient(
		shortCtx,
		v1SessionStatusResolved(t),
		state.Key{Slug: slug, Agent: "opencode2"},
		sb,
		options.ReapPolicy{},
		options.DefaultVMIdleTimeout,
		ui,
	)
	if err == nil {
		t.Fatal("expected error when context times out (session stays busy)")
	}
	if !slices.ContainsFunc(ui.VerboseCalls, func(line string) bool {
		return strings.Contains(line, "question status poll failed")
	}) {
		t.Errorf("expected the question poll failure logged, got %v", ui.VerboseCalls)
	}
}

func TestReapOnLastClient_NilSandbox_AllModes(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	tests := []struct {
		name   string
		policy options.ReapPolicy
	}{
		{"wait mode default", options.ReapPolicy{}},
		{"auto-stop mode", options.ReapPolicy{AutoStopOnActiveSessions: true}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ui := &termiotest.Mock{}
			err := reapOnLastClient(
				context.Background(),
				v1SessionStatusResolved(t),
				state.Key{Slug: "nilproj", Agent: "opencode2"},
				nil,
				tt.policy,
				options.DefaultVMIdleTimeout,
				ui,
			)
			if err != nil {
				t.Fatalf("expected no error with nil sb, got %v", err)
			}
		})
	}
}

func TestReapOnLastClient_NoSessionStatusProvider_SkipsWait(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	slug := "nosessionproj"
	ui := &termiotest.Mock{}
	sb := msbtest.NewMockSandbox(msbtest.SandboxOpts{})

	err := reapOnLastClient(
		context.Background(),
		agent.Resolve(noSessionStatusAgent{}),
		state.Key{Slug: slug, Agent: "opencode2"},
		sb,
		options.ReapPolicy{},
		options.DefaultVMIdleTimeout,
		ui,
	)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	// Spinner should NOT be created (no polling without session-status endpoints).
	if len(ui.SpinnerCalls) != 0 {
		t.Errorf("expected no spinner, got %d spinner calls", len(ui.SpinnerCalls))
	}
}

func TestReapDoesNotFailSuccessfulAttach(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	slug := "attachproj"
	release, err := state.AcquireClientLease(state.Key{Slug: slug, Agent: "opencode2"})
	if err != nil {
		t.Fatalf("state.AcquireClientLease: %v", err)
	}

	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{
		Name_: "test-vm",
		ShellOut: map[string]msb.ShellResult{
			"curl -sf http://127.0.0.1:4096/session/status": msbtest.NewTestResult(
				true,
				0,
				`{"s1":{"type":"idle","attempt":0}}`,
				"",
				nil,
			),
			"sleep 1h": msbtest.NewTestResult(true, 0, "", "", nil),
		},
	}

	// Release before calling reaper (simulating last client detaching).
	release()

	err = reapOnLastClient(
		context.Background(),
		opencodeResolved(t),
		state.Key{Slug: slug, Agent: "opencode2"},
		sb,
		options.ReapPolicy{},
		options.DefaultVMIdleTimeout,
		ui,
	)
	if err != nil {
		t.Fatalf("ReapOnLastClient should not fail: %v", err)
	}
}

func TestReapOnLastClientSkipsNonDaemonAgent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	a, ok := agent.Lookup("pi")
	if !ok {
		t.Fatal("pi agent not registered")
	}
	if _, isStatus := agent.AsSessionStatusProvider(a); isStatus {
		t.Skip("pi unexpectedly has a session-status provider")
	}
	ui := &termiotest.Mock{}
	sb := msbtest.NewMockSandbox(msbtest.SandboxOpts{})
	if err := reapOnLastClient(
		context.Background(),
		agent.Resolve(a),
		state.Key{Slug: "slug", Agent: "opencode2"},
		sb,
		options.ReapPolicy{},
		options.DefaultVMIdleTimeout,
		ui,
	); err != nil {
		t.Fatalf("reapOnLastClient = %v, want nil for agent without session-status endpoints", err)
	}
	if len(ui.SpinnerCalls) != 0 {
		t.Errorf("expected no spinner, got %d spinner calls", len(ui.SpinnerCalls))
	}
}

// TestReapOnLastClient_CanceledContextStillWarns covers the same serve-only exit
// through the reaper's entry point: a canceled context must not suppress the
// running-container warning on the last-client detach.
func TestReapOnLastClient_CanceledContextStillWarns(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	sb := canceledContextSandbox{Sandbox: msbtest.NewMockSandbox(msbtest.SandboxOpts{
		ShellOut: map[string]msb.ShellResult{
			runningContainersProbeCmd: msbtest.NewTestResult(true, 0, "abc123\n", "", nil),
		},
	})}
	ui := &termiotest.Mock{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := reapOnLastClient(
		ctx,
		opencodeResolved(t),
		state.Key{Slug: "canceledprobe", Agent: "opencode2"},
		sb,
		options.ReapPolicy{AutoStopOnActiveSessions: true},
		options.DefaultVMIdleTimeout,
		ui,
	)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if len(ui.WarnCalls) == 0 || !strings.Contains(ui.WarnCalls[0], "container") {
		t.Errorf("expected a running-container warning despite the canceled context, got %v", ui.WarnCalls)
	}
}

// TestReapOnLastClient_WarnsWhenContainersRunning verifies the warning fires on
// the last-client detach when docker is in use and containers are still up. It
// uses auto-stop mode, where the reaper returns immediately, so the warning must
// precede that return.
func TestReapOnLastClient_WarnsWhenContainersRunning(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	sb := msbtest.NewMockSandbox(msbtest.SandboxOpts{
		ShellOut: map[string]msb.ShellResult{
			runningContainersProbeCmd: msbtest.NewTestResult(true, 0, "abc123\n", "", nil),
		},
	})
	ui := &termiotest.Mock{}

	err := reapOnLastClient(
		context.Background(),
		opencodeResolved(t),
		state.Key{Slug: "dockerwarnproj", Agent: "opencode2"},
		sb,
		options.ReapPolicy{AutoStopOnActiveSessions: true},
		options.DefaultVMIdleTimeout,
		ui,
	)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if len(ui.WarnCalls) == 0 || !strings.Contains(ui.WarnCalls[0], "container") {
		t.Errorf("expected a running-container warning, got %v", ui.WarnCalls)
	}
}

// TestReapOnLastClient_WarnsWhenContainersRunningWithoutAutoStop covers the
// holding path: the warning is independent of auto-stop mode, so it fires before
// the quiescence wait begins.
func TestReapOnLastClient_WarnsWhenContainersRunningWithoutAutoStop(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	sb := msbtest.NewMockSandbox(msbtest.SandboxOpts{
		ShellOut: map[string]msb.ShellResult{
			runningContainersProbeCmd: msbtest.NewTestResult(true, 0, "abc123\n", "", nil),
		},
	})
	ui := &termiotest.Mock{}

	// noSessionStatusAgent returns before the quiescence wait, so the test does
	// not need a session-status stub; the warning runs before that branch.
	err := reapOnLastClient(
		context.Background(),
		agent.Resolve(noSessionStatusAgent{}),
		state.Key{Slug: "dockerwarnholdproj", Agent: "opencode2"},
		sb,
		options.ReapPolicy{},
		options.DefaultVMIdleTimeout,
		ui,
	)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if len(ui.WarnCalls) == 0 || !strings.Contains(ui.WarnCalls[0], "container") {
		t.Errorf("expected a running-container warning, got %v", ui.WarnCalls)
	}
}

// TestReapOnLastClient_ProbesRegardlessOfDockerSetting verifies the probe runs
// even though nothing in the policy names docker: a project Dockerfile can
// enable docker in the image (a final-stage marker or a managed docker base), so
// the config/flag setting cannot decide whether the VM can hold containers. The
// probe self-guards, so a docker-less VM's failure warns nothing.
func TestReapOnLastClient_ProbesRegardlessOfDockerSetting(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	var shellCalls []string
	sb := &msbtest.MockSandbox{Name_: "test-vm", ShellCalls: &shellCalls}
	ui := &termiotest.Mock{}

	err := reapOnLastClient(
		context.Background(),
		opencodeResolved(t),
		state.Key{Slug: "nodockerproj", Agent: "opencode2"},
		sb,
		options.ReapPolicy{AutoStopOnActiveSessions: true},
		options.DefaultVMIdleTimeout,
		ui,
	)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if !slices.Contains(shellCalls, runningContainersProbeCmd) {
		t.Errorf("probe must run regardless of the docker setting, got shell calls %v", shellCalls)
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("an empty/failed probe must not warn, got %v", ui.WarnCalls)
	}
}

// TestReapOnLastClient_NoContainerProbeWhenSandboxNil verifies the warning is
// skipped when there is no sandbox to probe, so a nil held sandbox cannot panic.
func TestReapOnLastClient_NoContainerProbeWhenSandboxNil(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	ui := &termiotest.Mock{}

	err := reapOnLastClient(
		context.Background(),
		opencodeResolved(t),
		state.Key{Slug: "nilsandboxproj", Agent: "opencode2"},
		nil,
		options.ReapPolicy{AutoStopOnActiveSessions: true},
		options.DefaultVMIdleTimeout,
		ui,
	)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("expected no warnings without a sandbox, got %v", ui.WarnCalls)
	}
}

// TestReapOnLastClient_SandboxReplacedOrGoneStopsWaiting covers the terminal
// branch of the quiescence wait: when the held sandbox was replaced or removed,
// the session-status poll fails closed and the reaper returns immediately
// instead of spinning forever on a sandbox that no longer exists.
func TestReapOnLastClient_SandboxReplacedOrGoneStopsWaiting(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	cases := []struct {
		name string
		err  error
	}{
		{"replaced", &msbSdk.Error{Kind: msbSdk.ErrSandboxReplaced, Message: "replaced"}},
		{"gone", &msbSdk.Error{Kind: msbSdk.ErrSandboxNotFound, Message: "gone"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ui := &termiotest.Mock{}
			sb := &msbtest.MockSandbox{Name_: "test-vm", ShellErr: tc.err}

			err := reapOnLastClient(
				context.Background(),
				v1SessionStatusResolved(t),
				state.Key{Slug: "replacedproj-" + tc.name, Agent: "opencode2"},
				sb,
				options.ReapPolicy{},
				options.DefaultVMIdleTimeout,
				ui,
			)
			if err != nil {
				t.Fatalf("expected nil error on replaced/gone sandbox, got %v", err)
			}
			found := false
			for _, v := range ui.VerboseCalls {
				if strings.Contains(v, "replaced or removed") {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("expected a verbose stop message, got %v", ui.VerboseCalls)
			}
		})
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

// TestWarnRunningContainers_CanceledContextStillWarns pins the serve-only exit
// path: the triggering context is canceled by the time the probe runs, and a
// probe that used it directly (as the SDK aborts on cancellation) would silently
// drop the warning. The probe must run on its own non-canceled context.
func TestWarnRunningContainers_CanceledContextStillWarns(t *testing.T) {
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

func TestSessionStatesShellError(t *testing.T) {
	sb := &msbtest.MockSandbox{Name_: "test-vm"}
	sb.ShellErr = errors.New("shell failed")

	if _, err := sessionStates(context.Background(), sb, "curl -sf http://127.0.0.1:4096/session/status"); err == nil {
		t.Error("sessionStates() with Shell error should return error")
	}
}

func TestSessionStatesNonSuccess(t *testing.T) {
	sb := &msbtest.MockSandbox{Name_: "test-vm"}
	sb.ShellOut = map[string]msb.ShellResult{
		"curl -sf http://127.0.0.1:4096/session/status": msbtest.NewTestResult(false, 7, "", "curl error", nil),
	}

	if _, err := sessionStates(context.Background(), sb, "curl -sf http://127.0.0.1:4096/session/status"); err == nil {
		t.Error("sessionStates() with non-success result should return error")
	}
}

func TestPendingQuestionSessionIDs_DecodeError(t *testing.T) {
	sb := &msbtest.MockSandbox{
		Name_: "test-vm",
		ShellOut: map[string]msb.ShellResult{
			"curl -sf http://127.0.0.1:4096/question": msbtest.NewTestResult(true, 0, `{invalid`, "", nil),
		},
	}
	_, err := pendingQuestionSessionIDs(
		context.Background(),
		sb,
		"curl -sf http://127.0.0.1:4096/question",
	)
	if err == nil {
		t.Fatal("expected error when question response is malformed")
	}
}

func TestPendingQuestionSessionIDs_PopulatesSet(t *testing.T) {
	sb := &msbtest.MockSandbox{
		Name_: "test-vm",
		ShellOut: map[string]msb.ShellResult{
			"curl -sf http://127.0.0.1:4096/question": msbtest.NewTestResult(
				true, 0,
				`[{"id":"que_1","sessionID":"ses_a","questions":[]},{"id":"que_2","sessionID":"ses_b","questions":[]}]`,
				"", nil,
			),
		},
	}
	got, err := pendingQuestionSessionIDs(context.Background(), sb, "curl -sf http://127.0.0.1:4096/question")
	if err != nil {
		t.Fatalf("pendingQuestionSessionIDs: %v", err)
	}
	if !got["ses_a"] || !got["ses_b"] {
		t.Errorf("expected both sessions in set, got %v", got)
	}
	if len(got) != 2 {
		t.Errorf("expected 2 entries, got %d", len(got))
	}
}

func TestPendingQuestionSessionIDs_Empty(t *testing.T) {
	sb := &msbtest.MockSandbox{
		Name_: "test-vm",
		ShellOut: map[string]msb.ShellResult{
			"curl -sf http://127.0.0.1:4096/question": msbtest.NewTestResult(true, 0, `[]`, "", nil),
		},
	}
	got, err := pendingQuestionSessionIDs(context.Background(), sb, "curl -sf http://127.0.0.1:4096/question")
	if err != nil {
		t.Fatalf("pendingQuestionSessionIDs: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("expected empty set, got %v", got)
	}
}

func TestPendingQuestionSessionIDs_CurlFailure(t *testing.T) {
	sb := &msbtest.MockSandbox{
		Name_: "test-vm",
		ShellOut: map[string]msb.ShellResult{
			"curl -sf http://127.0.0.1:4096/question": msbtest.NewTestResult(false, 7, "", "curl error", nil),
		},
	}
	_, err := pendingQuestionSessionIDs(context.Background(), sb, "curl -sf http://127.0.0.1:4096/question")
	if err == nil {
		t.Fatal("expected error on curl failure")
	}
}

func TestPendingQuestionSessionIDsShellError(t *testing.T) {
	sb := &msbtest.MockSandbox{Name_: "test-vm"}
	sb.ShellErr = errors.New("shell failed")

	if _, err := pendingQuestionSessionIDs(
		context.Background(),
		sb,
		"curl -sf http://127.0.0.1:4096/question",
	); err == nil {
		t.Error("pendingQuestionSessionIDs() with Shell error should return error")
	}
}

// TestDecodeSessionStates pins the /session/status decoding: an object of
// session id to status, nothing for an empty body, and a refusal that keeps the
// JSON error for anything else.
func TestDecodeSessionStates(t *testing.T) {
	got, err := decodeSessionStates(`{"s1":{"type":"busy","attempt":3},"s2":{"type":"idle","attempt":0}}`)
	if err != nil || len(got) != 2 || got["s1"] != (SessionStatus{Type: "busy", Attempt: 3}) ||
		got["s2"] != (SessionStatus{Type: "idle", Attempt: 0}) {
		t.Fatalf("decodeSessionStates = %+v, %v; want s1 busy/3 and s2 idle/0", got, err)
	}
	for _, empty := range []string{"", `{}`} {
		if got, err := decodeSessionStates(empty); err != nil || len(got) != 0 {
			t.Errorf("decodeSessionStates(%q) = %v, %v; want no sessions", empty, got, err)
		}
	}
	for _, bad := range []string{`{invalid json`, `"string"`, `[]`} {
		_, err := decodeSessionStates(bad)
		if err == nil || !strings.Contains(err.Error(), "decode session status") || errors.Unwrap(err) == nil {
			t.Errorf("decodeSessionStates(%q) error = %v, want the decode failure wrapping its cause", bad, err)
		}
	}
}

// TestDecodeQuestionRequests pins the question-list decoding: an array of
// requests, nothing for an empty body, and a refusal that keeps the JSON error
// for anything else.
func TestDecodeQuestionRequests(t *testing.T) {
	got, err := decodeQuestionRequests(
		`[{"id":"que_1","sessionID":"ses_a","questions":[{"question":"q"}]},{"id":"que_2","sessionID":"ses_b","questions":[{"question":"r"}]}]`,
	)
	if err != nil || len(got) != 2 || got[0].SessionID != "ses_a" || got[1].SessionID != "ses_b" {
		t.Fatalf("decodeQuestionRequests = %+v, %v; want ses_a and ses_b", got, err)
	}
	for _, empty := range []string{"", `[]`} {
		if got, err := decodeQuestionRequests(empty); err != nil || len(got) != 0 {
			t.Errorf("decodeQuestionRequests(%q) = %v, %v; want no requests", empty, got, err)
		}
	}
	for _, bad := range []string{`{invalid`, `{}`} {
		_, err := decodeQuestionRequests(bad)
		if err == nil || !strings.Contains(err.Error(), "decode question requests") || errors.Unwrap(err) == nil {
			t.Errorf("decodeQuestionRequests(%q) error = %v, want the decode failure wrapping its cause", bad, err)
		}
	}
}

func TestQuiescenceOf_AllIdle(t *testing.T) {
	busy, retry := quiescenceOf(map[string]SessionStatus{
		"s1": {Type: "idle", Attempt: 0},
	}, map[string]bool{}, 10)
	checkQuiescence(t, "all idle", busy, retry, 0, retryNone)
}

func TestQuiescenceOf_AllRetryUnderCap(t *testing.T) {
	busy, retry := quiescenceOf(map[string]SessionStatus{
		"s1": {Type: "retry", Attempt: 5},
	}, map[string]bool{}, 10)
	checkQuiescence(t, "all retry under cap", busy, retry, 0, retryBelowCap)
}

func TestQuiescenceOf_OneBusy(t *testing.T) {
	busy, retry := quiescenceOf(map[string]SessionStatus{
		"s1": {Type: "busy", Attempt: 0},
	}, map[string]bool{}, 10)
	checkQuiescence(t, "one busy", busy, retry, 1, retryNone)
}

func TestQuiescenceOf_MultipleBusy(t *testing.T) {
	busy, retry := quiescenceOf(map[string]SessionStatus{
		"s1": {Type: "busy", Attempt: 0},
		"s2": {Type: "busy", Attempt: 0},
	}, map[string]bool{}, 10)
	checkQuiescence(t, "multiple busy", busy, retry, 2, retryNone)
}

func TestQuiescenceOf_RetryAtCap(t *testing.T) {
	busy, retry := quiescenceOf(map[string]SessionStatus{
		"s1": {Type: "retry", Attempt: 10},
	}, map[string]bool{}, 10)
	checkQuiescence(t, "retry at cap", busy, retry, 0, retryAtOrOverCap)
}

func TestQuiescenceOf_RetryOverCap(t *testing.T) {
	busy, retry := quiescenceOf(map[string]SessionStatus{
		"s1": {Type: "retry", Attempt: 11},
	}, map[string]bool{}, 10)
	checkQuiescence(t, "retry over cap", busy, retry, 0, retryAtOrOverCap)
}

func TestQuiescenceOf_MixedBusyAndRetry(t *testing.T) {
	busy, retry := quiescenceOf(map[string]SessionStatus{
		"s1": {Type: "busy", Attempt: 0},
		"s2": {Type: "retry", Attempt: 12},
	}, map[string]bool{}, 10)
	checkQuiescence(t, "mixed busy and retry", busy, retry, 1, retryAtOrOverCap)
}

func TestQuiescenceOf_Empty(t *testing.T) {
	busy, retry := quiescenceOf(map[string]SessionStatus{}, map[string]bool{}, 10)
	checkQuiescence(t, "empty", busy, retry, 0, retryNone)
}

func TestQuiescenceOf_MixedAllStates(t *testing.T) {
	busy, retry := quiescenceOf(map[string]SessionStatus{
		"s1": {Type: "idle", Attempt: 0},
		"s2": {Type: "busy", Attempt: 1},
		"s3": {Type: "retry", Attempt: 5},
	}, map[string]bool{}, 10)
	checkQuiescence(t, "mixed all", busy, retry, 1, retryBelowCap)
}

func TestQuiescenceOf_RetryRetryBoundary(t *testing.T) {
	// attempt = cap - 1 → still below the cap, so it holds
	busy, retry := quiescenceOf(map[string]SessionStatus{
		"s1": {Type: "retry", Attempt: 9},
	}, map[string]bool{}, 10)
	checkQuiescence(t, "retry one below cap", busy, retry, 0, retryBelowCap)

	// attempt = cap → reached the cap, so it no longer holds
	_, retry = quiescenceOf(map[string]SessionStatus{
		"s1": {Type: "retry", Attempt: 10},
	}, map[string]bool{}, 10)
	if retry != retryAtOrOverCap {
		t.Errorf("attempt 10 == cap 10: retry = %s, want %s", retry, retryAtOrOverCap)
	}
}

// TestQuiescenceOf_RetryBelowCapWinsOverAtCap pins the precedence between the
// retry states: an in-flight (below-cap) retry holds the VM even when another
// session has already reached the cap, so the signal must be retryBelowCap.
func TestQuiescenceOf_RetryBelowCapWinsOverAtCap(t *testing.T) {
	busy, retry := quiescenceOf(map[string]SessionStatus{
		"s1": {Type: "retry", Attempt: 5},
		"s2": {Type: "retry", Attempt: 12},
	}, map[string]bool{}, 10)
	checkQuiescence(t, "below-cap wins", busy, retry, 0, retryBelowCap)
}

func TestQuiescenceOf_BusyWithQuestionNotCounted(t *testing.T) {
	pending := map[string]bool{"s1": true}
	busy, retry := quiescenceOf(map[string]SessionStatus{
		"s1": {Type: "busy", Attempt: 0},
	}, pending, 10)
	checkQuiescence(t, "busy with question", busy, retry, 0, retryNone)
}

func TestQuiescenceOf_BusyWithoutQuestionCounted(t *testing.T) {
	pending := map[string]bool{}
	busy, retry := quiescenceOf(map[string]SessionStatus{
		"s1": {Type: "busy", Attempt: 0},
	}, pending, 10)
	checkQuiescence(t, "busy no question", busy, retry, 1, retryNone)
}

func TestQuiescenceOf_MixedQuestionAndWork(t *testing.T) {
	pending := map[string]bool{"s1": true}
	busy, retry := quiescenceOf(map[string]SessionStatus{
		"s1": {Type: "busy", Attempt: 0},
		"s2": {Type: "busy", Attempt: 0},
	}, pending, 10)
	checkQuiescence(t, "mixed", busy, retry, 1, retryNone)
}

func TestQuiescenceOf_PendingDoesNotAffectRetry(t *testing.T) {
	pending := map[string]bool{"s1": true}
	busy, retry := quiescenceOf(map[string]SessionStatus{
		"s1": {Type: "retry", Attempt: 12},
	}, pending, 10)
	checkQuiescence(t, "retry unaffected", busy, retry, 0, retryAtOrOverCap)
}

// TestRetryStateString pins the poll's retry labels, which the verbose wait
// line reports.
func TestRetryStateString(t *testing.T) {
	tests := map[retryState]string{
		retryNone:        "none",
		retryBelowCap:    "below-cap",
		retryAtOrOverCap: "at-or-over-cap",
	}
	for state, want := range tests {
		if got := state.String(); got != want {
			t.Errorf("retryState(%d).String() = %q, want %q", state, got, want)
		}
	}
}

func TestDefaultMaxSessionRetriesIsTen(t *testing.T) {
	if defaultMaxSessionRetries != 10 {
		t.Errorf("defaultMaxSessionRetries = %d, want 10", defaultMaxSessionRetries)
	}
}

func TestReapPolicy_DefaultZeroValue(t *testing.T) {
	policy := options.ReapPolicy{}
	if policy.AutoStopOnActiveSessions {
		t.Error("default AutoStopOnActiveSessions should be false")
	}
	if policy.MaxSessionRetries != 0 {
		t.Errorf("default MaxSessionRetries = %d, want 0", policy.MaxSessionRetries)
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

func checkQuiescence(t *testing.T, name string, busy int, retry retryState, wantBusy int, wantRetry retryState) {
	t.Helper()
	if busy != wantBusy {
		t.Errorf("%s: busy = %d, want %d", name, busy, wantBusy)
	}
	if retry != wantRetry {
		t.Errorf("%s: retry = %s, want %s", name, retry, wantRetry)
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

// TestReapOnLastClient_IdleSessionsSkipTheQuestionPoll pins that questions
// are only listed when a session is busy, since only a busy session can be
// waiting on one.
func TestReapOnLastClient_IdleSessionsSkipTheQuestionPoll(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	var shellCalls []string
	sb := &msbtest.MockSandbox{
		Name_:      "test-vm",
		ShellCalls: &shellCalls,
		ShellOut: map[string]msb.ShellResult{
			"curl -sf http://127.0.0.1:4096/session/status": msbtest.NewTestResult(
				true, 0, `{"s1":{"type":"idle","attempt":0}}`, "", nil,
			),
		},
	}
	err := reapOnLastClient(context.Background(), v1SessionStatusResolved(t), state.Key{Slug: "idleq", Agent: "opencode2"}, sb,
		options.ReapPolicy{}, options.DefaultVMIdleTimeout, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("reapOnLastClient: %v", err)
	}
	if slices.Contains(shellCalls, "curl -sf http://127.0.0.1:4096/question") {
		t.Errorf("question list polled with no busy session: %v", shellCalls)
	}
}

// TestReapOnLastClientPassesIdleTimeoutToKeeper pins that the reaper hands the
// effective idle timeout to the keeper (so the interval is derived, not fixed).
func TestReapOnLastClientPassesIdleTimeoutToKeeper(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	got := make(chan time.Duration, 1)
	origKeeper := keepVMAlive
	keepVMAlive = func(_ context.Context, _ msb.SandboxActivity, idleTimeout time.Duration) func() error {
		got <- idleTimeout
		return func() error { return nil }
	}
	defer func() { keepVMAlive = origKeeper }()

	sb := &msbtest.MockSandbox{Name_: "test-vm", ShellOut: map[string]msb.ShellResult{
		"curl -sf http://127.0.0.1:4096/session/status": msbtest.NewTestResult(true, 0, `{}`, "", nil),
	}}
	if err := reapOnLastClient(
		context.Background(),
		v1SessionStatusResolved(t),
		state.Key{
			Slug:  "idlek",
			Agent: "opencode2",
		},
		sb,
		options.ReapPolicy{},
		45*time.Second,
		&termiotest.Mock{},
	); err != nil {
		t.Fatalf("reapOnLastClient: %v", err)
	}
	if d := <-got; d != 45*time.Second {
		t.Errorf("keeper idle timeout = %v, want 45s", d)
	}
}

// TestWaitQuiescentLogsKeeperError pins that the reaper logs a keeper that
// returned an error, so a keepalive that stopped working is visible.
func TestWaitQuiescentLogsKeeperError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	boom := errors.New("touch boom")
	orig := keepVMAlive
	keepVMAlive = func(context.Context, msb.SandboxActivity, time.Duration) func() error {
		return func() error { return boom }
	}
	defer func() { keepVMAlive = orig }()

	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{Name_: "test-vm", ShellOut: map[string]msb.ShellResult{
		"curl -sf http://127.0.0.1:4096/session/status": msbtest.NewTestResult(true, 0, `{}`, "", nil),
	}}
	err := reapOnLastClient(context.Background(), v1SessionStatusResolved(t),
		state.Key{Slug: "logkeeper", Agent: "opencode2"}, sb, options.ReapPolicy{}, options.DefaultVMIdleTimeout, ui)
	if err != nil {
		t.Fatalf("reapOnLastClient: %v", err)
	}
	found := false
	for _, v := range ui.VerboseCalls {
		if strings.Contains(v, "touch boom") {
			found = true
		}
	}
	if !found {
		t.Errorf("keeper error not logged; verbose = %v", ui.VerboseCalls)
	}
}

// swapKeeperInterval lowers the keeper cadence for a test and restores it.
func swapKeeperInterval(t *testing.T, d time.Duration) func() {
	t.Helper()
	orig := keeperInterval
	keeperInterval = func(time.Duration) time.Duration { return d }
	return func() { keeperInterval = orig }
}
