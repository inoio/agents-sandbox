package session

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	cmp "github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// runningContainersExecKey is the exact guest-helper invocation the reaper
// makes to list running containers over the default Docker Unix socket.
const runningContainersExecKey = "/opt/agents-sandbox/libexec/agents-sandbox-guest " +
	"http --method GET --unix-socket /var/run/docker.sock --timeout 5s " +
	"--fail-on-status --json-array-count http://localhost/containers/json?all=false"

func helperPresentSandbox(opts msbtest.SandboxOpts) msb.Sandbox {
	if opts.FSValue == nil {
		opts.FSValue = msbtest.NewTestFS(map[string][]byte{guest.HelperPath: []byte("helper")})
	}
	return msbtest.NewMockSandbox(opts)
}

func TestReapOnLastClientDoesNotWaitForSessions(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	var shellCalls []string
	sb := &msbtest.MockSandbox{
		Name_:      "test-vm",
		ShellCalls: &shellCalls,
		ExecOut: map[string]msb.ShellResult{
			runningContainersExecKey: msbtest.NewTestResult(true, 0, "1\n", "", nil),
		},
	}
	ui := &termiotest.Mock{}

	reapOnLastClient(
		context.Background(),
		state.Key{Slug: "nowait", Agent: "opencode2"},
		sb,
		ui,
	)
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

	reapOnLastClient(context.Background(),
		state.Key{Slug: slug, Agent: "opencode2"},
		sb,
		ui,
	)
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
		ExecOut: map[string]msb.ShellResult{
			runningContainersExecKey: msbtest.NewTestResult(true, 0, "1\n", "", nil),
		},
	})}
	ui := &termiotest.Mock{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	reapOnLastClient(ctx,
		state.Key{Slug: "canceledprobe", Agent: "opencode2"},
		sb,
		ui,
	)
	if len(ui.WarnCalls) == 0 || !strings.Contains(ui.WarnCalls[0], "container") {
		t.Errorf("expected a running-container warning despite the canceled context, got %v", ui.WarnCalls)
	}
}

func TestReapOnLastClientWarnsWhenContainersRunning(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	sb := msbtest.NewMockSandbox(msbtest.SandboxOpts{
		ExecOut: map[string]msb.ShellResult{
			runningContainersExecKey: msbtest.NewTestResult(true, 0, "1\n", "", nil),
		},
	})
	ui := &termiotest.Mock{}

	reapOnLastClient(context.Background(),
		state.Key{Slug: "dockerwarnproj", Agent: "opencode2"},
		sb,
		ui,
	)
	if len(ui.WarnCalls) == 0 || !strings.Contains(ui.WarnCalls[0], "container") {
		t.Errorf("expected a running-container warning, got %v", ui.WarnCalls)
	}
}

func TestReapOnLastClientProbesRegardlessOfDockerSetting(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	var shellCalls, execCalls []string
	sb := &msbtest.MockSandbox{
		Name_:      "test-vm",
		ShellCalls: &shellCalls,
		ExecCalls:  &execCalls,
	}
	ui := &termiotest.Mock{}

	reapOnLastClient(context.Background(),
		state.Key{Slug: "nodockerproj", Agent: "opencode2"},
		sb,
		ui,
	)
	if !slices.Contains(execCalls, runningContainersExecKey) {
		t.Errorf("probe must run regardless of the docker setting, got exec calls %v", execCalls)
	}
	for _, call := range shellCalls {
		if strings.Contains(call, "docker") {
			t.Errorf("reaper invoked the guest docker CLI: %q", call)
		}
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("an empty/failed probe must not warn, got %v", ui.WarnCalls)
	}
}

func TestReapOnLastClientNoContainerProbeWhenSandboxNil(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	ui := &termiotest.Mock{}

	reapOnLastClient(context.Background(),
		state.Key{Slug: "nilsandboxproj", Agent: "opencode2"},
		nil,
		ui,
	)
	if len(ui.WarnCalls) != 0 {
		t.Errorf("expected no warnings without a sandbox, got %v", ui.WarnCalls)
	}
}

// TestParseRunningContainerCount pins the helper's count-only response and that
// a malformed or negative count yields zero so the warning stays silent.
func TestParseRunningContainerCount(t *testing.T) {
	tests := []struct {
		name string
		body string
		want int
	}{
		{"count with newline", "2\n", 2},
		{"count without newline", "1", 1},
		{"zero", "0\n", 0},
		{"negative", "-1\n", 0},
		{"overflow", "99999999999999999999999999\n", 0},
		{"empty", "", 0},
		{"not a number", "id1\nid2\n", 0},
		{"trailing text", "2 extra", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseRunningContainerCount([]byte(tt.body)); got != tt.want {
				t.Errorf("parseRunningContainerCount(%q) = %d, want %d", tt.body, got, tt.want)
			}
		})
	}
}

// TestWarnRunningContainers covers the container probe: it warns only when the
// Docker API answers 2xx with at least one running container.
func TestWarnRunningContainers(t *testing.T) {
	tests := []struct {
		name     string
		out      msb.ShellResult
		execErr  error
		wantWarn bool
	}{
		{
			name:     "containers",
			out:      msbtest.NewTestResult(true, 0, "2\n", "", nil),
			wantWarn: true,
		},
		{"none", msbtest.NewTestResult(true, 0, "0\n", "", nil), nil, false},
		{"malformed count", msbtest.NewTestResult(true, 0, "id1\nid2\n", "", nil), nil, false},
		{"count with suffix", msbtest.NewTestResult(true, 0, "2x", "", nil), nil, false},
		// A failed probe that still printed a count must not warn: the exit
		// status, not the output alone, decides.
		{
			name: "probe failure with output",
			out:  msbtest.NewTestResult(false, guest.ExitConnect, "1\n", "cannot connect", nil),
		},
		{
			name: "non-2xx with output",
			out:  msbtest.NewTestResult(false, guest.ExitHTTPStatus, "1\n", "HTTP status 503", nil),
		},
		{"nil result", nil, nil, false},
		{"exec error", nil, errors.New("boom"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ui := &termiotest.Mock{}
			sb := helperPresentSandbox(msbtest.SandboxOpts{
				ExecOut: map[string]msb.ShellResult{runningContainersExecKey: tt.out},
				ExecErr: tt.execErr,
			})
			warnRunningContainers(context.Background(), sb, ui)
			if got := len(ui.WarnCalls) > 0; got != tt.wantWarn {
				t.Errorf("warn = %v (calls %v), want %v", got, ui.WarnCalls, tt.wantWarn)
			}
			if tt.wantWarn {
				if len(ui.WarnCalls) == 0 || !strings.Contains(ui.WarnCalls[0], "2") {
					t.Errorf("warning must carry the container count, got %q", ui.WarnCalls)
				}
			}
		})
	}
}

// TestWarnRunningContainersUsesDockerSocketAPI pins the transport: the reaper
// probes the Docker API over its Unix socket through the guest helper, never
// the guest docker CLI.
func TestWarnRunningContainersUsesDockerSocketAPI(t *testing.T) {
	ui := &termiotest.Mock{}
	var execCalls, shellCalls []string
	sb := &msbtest.MockSandbox{
		ExecCalls:  &execCalls,
		ShellCalls: &shellCalls,
		ExecOut: map[string]msb.ShellResult{
			runningContainersExecKey: msbtest.NewTestResult(true, 0, "1\n", "", nil),
		},
	}

	warnRunningContainers(context.Background(), sb, ui)

	if diff := cmp.Diff([]string{runningContainersExecKey}, execCalls, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("Exec calls = %v, want the Docker API probe (-want +got):\n%s", execCalls, diff)
	}
	if len(shellCalls) != 0 {
		t.Errorf("Shell calls = %v, want none", shellCalls)
	}
	if len(ui.WarnCalls) != 1 || !strings.Contains(ui.WarnCalls[0], "container") {
		t.Errorf("warnings = %v, want one running-container warning", ui.WarnCalls)
	}
}

// TestWarnRunningContainersExecErrorWithPartialResultDoesNotWarn pins the error
// guard: an error from the helper must short-circuit before any output is
// counted, even when a result is also returned.
func TestWarnRunningContainersExecErrorWithPartialResultDoesNotWarn(t *testing.T) {
	ui := &termiotest.Mock{}
	sb := errWithResultSandbox{
		MockSandbox: &msbtest.MockSandbox{
			FSValue_: msbtest.NewTestFS(map[string][]byte{guest.HelperPath: []byte("helper")}),
		},
		out: msbtest.NewTestResult(true, 0, "1\n", "", nil),
		err: errors.New("partial failure"),
	}
	warnRunningContainers(context.Background(), sb, ui)
	if len(ui.WarnCalls) != 0 {
		t.Errorf("a helper error must not warn even with a partial result, got %v", ui.WarnCalls)
	}
}

// TestWarnRunningContainersCanceledContextStillWarns pins the serve-only exit
// path: the triggering context is canceled by the time the probe runs, and a
// probe that used it directly (as the SDK aborts on cancellation) would silently
// drop the warning. The probe must run on its own non-canceled context.
func TestWarnRunningContainersCanceledContextStillWarns(t *testing.T) {
	ui := &termiotest.Mock{}
	sb := canceledContextSandbox{Sandbox: msbtest.NewMockSandbox(msbtest.SandboxOpts{
		ExecOut: map[string]msb.ShellResult{
			runningContainersExecKey: msbtest.NewTestResult(true, 0, "1\n", "", nil),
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
