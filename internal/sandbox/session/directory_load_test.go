package session

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

const (
	directoryUnloaded = `{"data":[]}`
	directoryIsLoaded = `{"data":[{"id":"a"}]}`
)

type directoryLoadResponse struct {
	stdout   string
	exitCode int
	err      error
	// hangs makes the command run until its context ends.
	hangs bool
}

// directoryLoadSandbox answers the opencode2 load command with the queued
// responses, the last one repeating, and records the order of the load commands
// and the attach. Other commands go to the mock.
type directoryLoadSandbox struct {
	*msbtest.MockSandbox

	responses []directoryLoadResponse
	mu        sync.Mutex
	calls     []string
}

func newDirectoryLoadSandbox(responses ...directoryLoadResponse) *directoryLoadSandbox {
	return &directoryLoadSandbox{MockSandbox: &msbtest.MockSandbox{Name_: "test-vm"}, responses: responses}
}

func (s *directoryLoadSandbox) record(call string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, call)
	return len(s.calls)
}

func (s *directoryLoadSandbox) recorded() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

func (s *directoryLoadSandbox) Shell(
	ctx context.Context, command string, req msb.ExecRequest,
) (msb.ShellResult, error) {
	if !strings.Contains(command, "/api/plugin") {
		return s.MockSandbox.Shell(ctx, command, req)
	}
	response := s.responses[min(s.record(command), len(s.responses))-1]
	if response.hangs {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if response.err != nil {
		return nil, response.err
	}
	return msbtest.NewTestResult(response.exitCode == 0, response.exitCode, response.stdout, "", nil), nil
}

func (s *directoryLoadSandbox) AttachWith(
	ctx context.Context, command string, args []string, req msb.AttachRequest,
) (int, error) {
	s.record("attach")
	return s.MockSandbox.AttachWith(ctx, command, args, req)
}

func opencode2Resolved(t *testing.T) agent.Resolved {
	t.Helper()
	a, ok := agent.Lookup("opencode2")
	if !ok {
		t.Fatal("opencode2 agent not registered")
	}
	return agent.Resolve(a)
}

func useDirectoryLoadTimeout(t *testing.T, timeout time.Duration) {
	t.Helper()
	previous := directoryLoadTimeout
	directoryLoadTimeout = timeout
	t.Cleanup(func() { directoryLoadTimeout = previous })
}

// TestAwaitDirectoryLoaded pins when the wait before an attach ends: at once
// for a loaded directory, after retries while it loads or a request times out,
// and without a retry when the daemon cannot answer.
func TestAwaitDirectoryLoaded(t *testing.T) {
	cases := []struct {
		name      string
		responses []directoryLoadResponse
		wantAsked int
		wantNote  string
	}{
		{name: "already loaded", responses: []directoryLoadResponse{{stdout: directoryIsLoaded}}, wantAsked: 1},
		{
			name: "loads after polls",
			responses: []directoryLoadResponse{
				{stdout: directoryUnloaded}, {stdout: directoryUnloaded}, {stdout: directoryIsLoaded},
			},
			wantAsked: 3,
		},
		{
			name:      "a timed-out request is retried",
			responses: []directoryLoadResponse{{exitCode: 28}, {stdout: directoryIsLoaded}},
			wantAsked: 2,
		},
		{
			name:      "a dead daemon ends the wait",
			responses: []directoryLoadResponse{{exitCode: 7}},
			wantAsked: 1,
			wantNote:  "not waiting for opencode2 to load /workspace/sub: load request: exit 7",
		},
		{
			name:      "an unknown response ends the wait",
			responses: []directoryLoadResponse{{stdout: "not found"}},
			wantAsked: 1,
			wantNote:  "not waiting for opencode2 to load /workspace/sub: the response is no plugin list",
		},
		{
			name:      "a failed shell ends the wait",
			responses: []directoryLoadResponse{{err: errors.New("no shell")}},
			wantAsked: 1,
			wantNote:  "no shell",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			useDirectoryLoadTimeout(t, time.Minute)
			ui := &termiotest.Mock{}
			sb := newDirectoryLoadSandbox(tc.responses...)
			a := opencode2Resolved(t)

			awaitDirectoryLoaded(context.Background(), a, sb, "/workspace/sub", time.Minute, ui)

			want := slices.Repeat([]string{a.DirectoryLoader.DirectoryLoadCmd("/workspace/sub")}, tc.wantAsked)
			if got := sb.recorded(); !slices.Equal(got, want) {
				t.Errorf("asked %v, want %v", got, want)
			}
			if len(ui.WarnCalls) != 0 {
				t.Errorf("unexpected warnings: %v", ui.WarnCalls)
			}
			if got := strings.Join(ui.VerboseCalls, "\n"); !strings.Contains(got, tc.wantNote) ||
				(tc.wantNote == "" && got != "") {
				t.Errorf("verbose output = %q, want it to contain %q", got, tc.wantNote)
			}
		})
	}
}

// TestAwaitDirectoryLoadedWarnsAfterTimeout pins that a directory that stays
// unloaded, or a request that never returns, ends the wait with a warning.
func TestAwaitDirectoryLoadedWarnsAfterTimeout(t *testing.T) {
	for name, response := range map[string]directoryLoadResponse{
		"stays unloaded":    {stdout: directoryUnloaded},
		"request hangs":     {hangs: true},
		"requests time out": {exitCode: 28},
	} {
		t.Run(name, func(t *testing.T) {
			useDirectoryLoadTimeout(t, 30*time.Millisecond)
			ui := &termiotest.Mock{}
			awaitDirectoryLoaded(
				t.Context(), opencode2Resolved(t), newDirectoryLoadSandbox(response), "/workspace", time.Minute, ui)
			if len(ui.WarnCalls) != 1 || !strings.Contains(ui.WarnCalls[0], "did not finish loading /workspace") {
				t.Errorf("warnings = %v, want the unloaded directory reported once", ui.WarnCalls)
			}
		})
	}
}

// TestAwaitDirectoryLoadedStopsOnCancel pins that a cancelled run ends the wait
// without a warning.
func TestAwaitDirectoryLoadedStopsOnCancel(t *testing.T) {
	useDirectoryLoadTimeout(t, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ui := &termiotest.Mock{}
	sb := newDirectoryLoadSandbox(directoryLoadResponse{hangs: true})
	awaitDirectoryLoaded(ctx, opencode2Resolved(t), sb, "/workspace", time.Minute, ui)
	if len(ui.WarnCalls) != 0 {
		t.Errorf("unexpected warnings: %v", ui.WarnCalls)
	}
}

// TestOnlyTheAgentAttachLoadsItsDirectory pins that a run loads the directory
// its client attaches to, before the attach, and that a shell, which starts no
// client, loads nothing.
func TestOnlyTheAgentAttachLoadsItsDirectory(t *testing.T) {
	const target = "/home/dev/.local/share/opencode/worktree/abc/feat"
	loadCommand := opencode2Resolved(t).DirectoryLoader.DirectoryLoadCmd(target)
	start := map[string]func(context.Context, options.RunOptions, options.Mode, termio.UI) error{
		"run": Run, "shell": Shell,
	}
	for name, want := range map[string][]string{
		"run":   {loadCommand, "attach"},
		"shell": {"attach"},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			sb := newDirectoryLoadSandbox(directoryLoadResponse{stdout: directoryIsLoaded})
			original := prepareSandbox
			prepareSandbox = func(context.Context, options.RunOptions, bool, termio.UI) (preparedSandbox, error) {
				return &fakePrepared{
					sb: sb, target: target, guestCWD: "/workspace",
					key: state.Key{Slug: "directoryload" + name, Agent: "opencode2"},
				}, nil
			}
			t.Cleanup(func() { prepareSandbox = original })

			opts := resolvedRunOptions(t, options.RunOptions{
				Agent: "opencode2", ReapPolicy: options.NewReapPolicy(true, 5),
			})
			if err := start[name](t.Context(), opts, options.ModeRun, &termiotest.Mock{}); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if got := sb.recorded(); !slices.Equal(got, want) {
				t.Errorf("calls = %v, want %v", got, want)
			}
		})
	}
}

// TestAwaitDirectoryLoadedKeepsTheVMAlive pins that the wait holds the VM, with
// the idle timeout of the run, until it ends, and that a failed keepalive is
// reported.
func TestAwaitDirectoryLoadedKeepsTheVMAlive(t *testing.T) {
	sb := newDirectoryLoadSandbox(directoryLoadResponse{stdout: directoryIsLoaded})
	var gotIdleTimeout time.Duration
	original := keepVMAlive
	keepVMAlive = func(_ context.Context, _ msb.SandboxActivity, idleTimeout time.Duration) func() error {
		gotIdleTimeout = idleTimeout
		sb.record("keep")
		return func() error {
			sb.record("release")
			return errors.New("touch refused")
		}
	}
	t.Cleanup(func() { keepVMAlive = original })

	ui := &termiotest.Mock{}
	a := opencode2Resolved(t)
	awaitDirectoryLoaded(t.Context(), a, sb, "/workspace", 7*time.Second, ui)

	want := []string{"keep", a.DirectoryLoader.DirectoryLoadCmd("/workspace"), "release"}
	if got := sb.recorded(); !slices.Equal(got, want) {
		t.Errorf("calls = %v, want %v", got, want)
	}
	if gotIdleTimeout != 7*time.Second {
		t.Errorf("keeper idle timeout = %s, want 7s", gotIdleTimeout)
	}
	if got := strings.Join(ui.VerboseCalls, "\n"); !strings.Contains(got, "vm keepalive touch failed: touch refused") {
		t.Errorf("verbose output = %q, want the failed keepalive reported", got)
	}
}

// TestDirectoryLoadDefaults pins the production wait and poll cadence.
func TestDirectoryLoadDefaults(t *testing.T) {
	if directoryLoadTimeout != 15*time.Second {
		t.Errorf("directory load timeout = %s, want 15s", directoryLoadTimeout)
	}
	if directoryLoadPollInterval != 100*time.Millisecond {
		t.Errorf("directory load poll interval = %s, want 100ms", directoryLoadPollInterval)
	}
}
