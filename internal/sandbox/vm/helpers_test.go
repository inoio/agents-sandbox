package vm

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// dockerdBinaryCheckCmd mirrors the detached package's probe; setup flow tests
// stub it to model an image without Docker.
const dockerdBinaryCheckCmd = "command -v dockerd >/dev/null 2>&1"

// testReadinessTimeout keeps the detached-service readiness loops in mocked
// setup tests short; the production windows belong to detached's own tests.
const testReadinessTimeout = 200 * time.Millisecond

// fakeAgent implements only the core Agent interface with no capabilities, so
// the daemon/worktree paths must no-op for it.
type fakeAgent struct{}

func (fakeAgent) Name() string { return "fake" }

func (fakeAgent) Experimental() bool { return false }

func (fakeAgent) ConfigDirName() string { return "fake" }

func (fakeAgent) ImageSpec() agent.ImageSpec {
	return agent.ImageSpec{}
}

// assertDetachedHelperLaunch fails the test unless the recorded detached calls
// are exactly one direct launch of binary; the helper binary is what the kill
// path matches on, so the callers (dockerd, the daemon) are pinned to it.
func assertDetachedHelperLaunch(t *testing.T, calls []msbtest.MockDetachedCall, binary string) {
	t.Helper()
	if len(calls) != 1 {
		t.Fatalf("detached calls = %+v, want one", calls)
	}
	if calls[0].Cmd != binary {
		t.Errorf("launch binary = %q, want %q", calls[0].Cmd, binary)
	}
	for _, arg := range calls[0].Args {
		if strings.HasPrefix(arg, "AGENTS_SANDBOX_DETACHED_JOB=") {
			t.Errorf("launch args = %v, want no marker under a direct launch", calls[0].Args)
		}
	}
}

// seedHomeState writes hs as the key's HomeState through the recovery
// transaction, overwriting any existing document. Tests only.
func seedHomeState(k state.Key, hs state.HomeState) error {
	return state.RecoverHomeState(k, func(cur *state.HomeState, _ bool) (bool, error) {
		*cur = hs
		return true, nil
	})
}

// branchWorktreeAgent is a fake whose daemon keeps a branch on a new worktree:
// it implements DetachedWorktreeReporter but reports false, so the detached-HEAD
// note must stay empty.
type branchWorktreeAgent struct{ fakeAgent }

func (branchWorktreeAgent) WorktreeCreatesDetachedHead() bool { return false }

// failingCommandSandbox fails one helper Exec invocation with err and lets
// every other command through to the embedded mock, so a test can fail one step
// of a multi-request flow.
type failingCommandSandbox struct {
	*msbtest.MockSandbox

	command string
	err     error
}

func (s failingCommandSandbox) Exec(
	ctx context.Context, command string, args []string, req msb.ExecRequest,
) (msb.ShellResult, error) {
	if command+" "+strings.Join(args, " ") == s.command {
		return nil, s.err
	}
	return s.MockSandbox.Exec(ctx, command, args, req)
}

var _ agent.Agent = branchWorktreeAgent{}

var (
	recordingResolveRequest = guest.HTTPRequest{Method: "GET", URL: "http://recording.invalid/resolve"}
	recordingListRequest    = guest.HTTPRequest{Method: "GET", URL: "http://recording.invalid/list"}
	recordingCreateRequest  = guest.HTTPRequest{Method: "POST", URL: "http://recording.invalid/create"}
)

func recordingRequestFor(step string) guest.HTTPRequest {
	switch step {
	case "resolve":
		return recordingResolveRequest
	case "list":
		return recordingListRequest
	default:
		return recordingCreateRequest
	}
}

// recordingWorktreeAgent records the project and spec ResolveTarget hands to the
// provider, so the seam contract is pinned without a real agent.
type recordingWorktreeAgent struct {
	fakeAgent

	resolveTarget string
	resolveCalls  int
	badProject    bool
	badList       bool
	badDir        bool
	listProject   agent.WorktreeProject
	createSpec    agent.WorktreeSpec
	createProject agent.WorktreeProject
}

func (r *recordingWorktreeAgent) WorktreeResolveRequest(target string) guest.HTTPRequest {
	r.resolveTarget = target
	r.resolveCalls++
	return recordingResolveRequest
}

func (r *recordingWorktreeAgent) WorktreeParseProject(string) (agent.WorktreeProject, bool) {
	if r.badProject {
		return agent.WorktreeProject{}, false
	}
	return agent.WorktreeProject{ID: "abc", Canonical: "/repo"}, true
}

func (r *recordingWorktreeAgent) WorktreeListRequest(project agent.WorktreeProject) guest.HTTPRequest {
	r.listProject = project
	return recordingListRequest
}

func (r *recordingWorktreeAgent) WorktreeParseList(string, agent.WorktreeProject) ([]string, bool) {
	if r.badList {
		return nil, false
	}
	return []string{}, true
}

func (r *recordingWorktreeAgent) WorktreeCreateRequest(
	spec agent.WorktreeSpec, project agent.WorktreeProject,
) guest.HTTPRequest {
	r.createSpec = spec
	r.createProject = project
	return recordingCreateRequest
}

func (r *recordingWorktreeAgent) WorktreeParseDir(string) (string, bool) {
	if r.badDir {
		return "", false
	}
	return "/workspace/wt/feat-x", true
}

// WorktreeParseError reads a bare {"message"} body, unlike opencode2's nesting.
func (r *recordingWorktreeAgent) WorktreeParseError(body string) string {
	var rejection struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal([]byte(body), &rejection)
	return rejection.Message
}

var errInjectedStateWrite = errors.New("injected state write failure")

// failStateWritesAfter lets the first allow state writes succeed and fails the
// following ones with errInjectedStateWrite, so a test can fail a specific
// state transaction without relying on permission bits.
func failStateWritesAfter(t *testing.T, allow int) *int {
	t.Helper()
	calls := 0
	t.Cleanup(state.OverrideStateWriteForTest(func(path string, data []byte) error {
		calls++
		if calls > allow {
			return errInjectedStateWrite
		}
		return atomicwrite.WriteFile(path, data)
	}))
	return &calls
}
