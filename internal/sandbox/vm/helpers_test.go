package vm

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// dockerdBinaryCheckCmd mirrors the detached package's probe; setup flow tests
// stub it to model an image without Docker.
const dockerdBinaryCheckCmd = "command -v dockerd >/dev/null 2>&1"

// testReadinessTimeout keeps the detached-service readiness loops in mocked
// setup tests short; the production windows belong to detached's own tests.
const testReadinessTimeout = 200 * time.Millisecond

// withTestReadiness pins both readiness windows for a setup flow that must fail
// fast on a broken mock.
func withTestReadiness(opts options.RunOptions) options.RunOptions {
	opts.DockerReadyTimeout = testReadinessTimeout
	opts.DaemonReadyTimeout = testReadinessTimeout
	return opts
}

// statePresent reports whether the key has a readable state file, failing the
// test on any read error other than a missing file.
func statePresent(t *testing.T, k state.Key) bool {
	t.Helper()
	_, err := state.ReadState(k)
	switch {
	case err == nil:
		return true
	case errors.Is(err, state.ErrStateNotFound):
		return false
	default:
		t.Fatalf("ReadState(%v): %v", k, err)
		return false
	}
}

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

// userRecordingSandbox is an msbtest.MockSandbox that records every shell command
// with the user it ran as, so a test can pin which setup steps run as root and
// which as the engine's user.
type userRecordingSandbox struct {
	*msbtest.MockSandbox

	commands []string
	users    []string
}

func (s *userRecordingSandbox) Shell(
	ctx context.Context,
	command string,
	req msb.ExecRequest,
) (msb.ShellResult, error) {
	s.commands = append(s.commands, command)
	s.users = append(s.users, req.User)
	return s.MockSandbox.Shell(ctx, command, req)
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

// failingCommandSandbox fails one shell command with err and lets every other
// command through to the embedded mock, so a test can fail one step of a
// multi-command flow.
type failingCommandSandbox struct {
	*msbtest.MockSandbox

	command string
	err     error
}

func (s failingCommandSandbox) Shell(
	ctx context.Context, command string, req msb.ExecRequest,
) (msb.ShellResult, error) {
	if command == s.command {
		return nil, s.err
	}
	return s.MockSandbox.Shell(ctx, command, req)
}

var _ agent.Agent = branchWorktreeAgent{}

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

func (r *recordingWorktreeAgent) WorktreeResolveCmd(target string) string {
	r.resolveTarget = target
	r.resolveCalls++
	return "resolve"
}

func (r *recordingWorktreeAgent) WorktreeParseProject(string) (agent.WorktreeProject, bool) {
	if r.badProject {
		return agent.WorktreeProject{}, false
	}
	return agent.WorktreeProject{ID: "abc", Canonical: "/repo"}, true
}

func (r *recordingWorktreeAgent) WorktreeListCmd(project agent.WorktreeProject) string {
	r.listProject = project
	return "list"
}

func (r *recordingWorktreeAgent) WorktreeParseList(string, agent.WorktreeProject) ([]string, bool) {
	if r.badList {
		return nil, false
	}
	return []string{}, true
}

func (r *recordingWorktreeAgent) WorktreeCreateCmd(spec agent.WorktreeSpec, project agent.WorktreeProject) string {
	r.createSpec = spec
	r.createProject = project
	return "create"
}

func (r *recordingWorktreeAgent) WorktreeParseDir(string) (string, bool) {
	if r.badDir {
		return "", false
	}
	return "/workspace/wt/feat-x", true
}
