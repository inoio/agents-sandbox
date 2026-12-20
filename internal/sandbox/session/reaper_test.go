package session

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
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
		ShellOut: map[string]msb.ShellResult{
			runningContainersProbeCmd: msbtest.NewTestResult(true, 0, "abc123\n", "", nil),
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
		ShellOut: map[string]msb.ShellResult{
			runningContainersProbeCmd: msbtest.NewTestResult(true, 0, "abc123\n", "", nil),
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

	var shellCalls []string
	sb := &msbtest.MockSandbox{Name_: "test-vm", ShellCalls: &shellCalls}
	ui := &termiotest.Mock{}

	reapOnLastClient(context.Background(),
		state.Key{Slug: "nodockerproj", Agent: "opencode2"},
		sb,
		ui,
	)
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

	reapOnLastClient(context.Background(),
		state.Key{Slug: "nilsandboxproj", Agent: "opencode2"},
		nil,
		ui,
	)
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
