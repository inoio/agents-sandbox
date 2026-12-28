package detached

import (
	"context"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
)

// nilResultDockerd models a sandbox whose dockerd readiness probe returns a
// nil (nil, nil) result during polling.
type nilResultDockerd struct {
	msb.Sandbox

	readyCalls int
}

func (s *nilResultDockerd) Exec(
	ctx context.Context,
	command string,
	args []string,
	req msb.ExecRequest,
) (msb.ShellResult, error) {
	if command == guest.HelperPath && len(args) > 0 && args[0] == "http" {
		s.readyCalls++
		if s.readyCalls >= 2 {
			return nil, nil //nolint:nilnil // models an SDK nil-result probe
		}
		return msbtest.NewTestResult(false, guest.ExitConnect, "", "could not connect", nil), nil
	}
	return s.Sandbox.Exec(ctx, command, args, req)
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

func unhealthy() mockShellResp { return mockShellResp{stdout: "", exitCode: 1} }

func healthy() mockShellResp { return mockShellResp{stdout: `{"version":"2.0.0"}`, exitCode: 0} }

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

type mockShellResp struct {
	stdout   string
	exitCode int
	err      error
}

// fakeDaemonProvider is a minimal DaemonProvider driving the health probe
// helper directly.
type fakeDaemonProvider struct {
	healthReq guest.HTTPRequest
	parse     func(string) (bool, error)
}

func (fakeDaemonProvider) DaemonCommand(bool) agent.DaemonCommand { return agent.DaemonCommand{} }

func (f fakeDaemonProvider) DaemonHealthRequest() guest.HTTPRequest { return f.healthReq }

func (f fakeDaemonProvider) DaemonHealthParse(stdout string) (bool, error) {
	return f.parse(stdout)
}

func (fakeDaemonProvider) DaemonAuthHint() string { return "" }

// orderRecordingJob is a MockJob whose Kill appends the given event to a shared
// call-order log, so a test can place the stale kill in the restart sequence
// rather than only observing that it happened.
type orderRecordingJob struct {
	*msbtest.MockJob

	onKill func()
}

func (j orderRecordingJob) Kill(ctx context.Context) error {
	j.onKill()
	return j.MockJob.Kill(ctx)
}

// dockerdStartSandbox drives StartDockerdIfPresent down its start path (the
// pre-restart readiness probe fails, the post-restart probe succeeds) and
// records every shell command. ExecDetached is delegated to the embedded
// MockSandbox.
type dockerdStartSandbox struct {
	msb.Sandbox

	calls      []string
	readyCalls int
}

func (s *dockerdStartSandbox) Shell(
	_ context.Context,
	command string,
	_ msb.ExecRequest,
) (msb.ShellResult, error) {
	s.calls = append(s.calls, command)
	return msbtest.NewTestResult(true, 0, "", "", nil), nil
}

func (s *dockerdStartSandbox) Exec(
	ctx context.Context,
	command string,
	args []string,
	req msb.ExecRequest,
) (msb.ShellResult, error) {
	if command == guest.HelperPath && len(args) > 0 && args[0] == "http" {
		s.readyCalls++
		if s.readyCalls <= 1 {
			return msbtest.NewTestResult(false, guest.ExitConnect, "", "could not connect", nil), nil
		}
		return msbtest.NewTestResult(true, guest.ExitOK, "OK", "", nil), nil
	}
	return s.Sandbox.Exec(ctx, command, args, req)
}

// existsErrorFS is a SandboxFS whose Exists fails while every other operation is
// delegated to the embedded test FS, so a test can exercise readGuestDaemonConfig's
// inspect-failure branch independently of Read.
type existsErrorFS struct {
	*msbtest.TestFS

	err error
}

func (f existsErrorFS) Exists(context.Context, string) (bool, error) {
	return false, f.err
}

// countingSandbox is an msbtest.MockSandbox that records how many detached jobs it
// launched and models dockerd becoming ready after a number of readiness
// probes, so tests can assert which branches StartDockerdIfPresent took.
type countingSandbox struct {
	*msbtest.MockSandbox

	execCalls               int
	execErr                 error
	readyCalls              int
	readyCallsBeforeHealthy int
	execArgs                *[]string
}

func (s *countingSandbox) Shell(_ context.Context, command string, _ msb.ExecRequest) (msb.ShellResult, error) {
	if command == dockerdBinaryCheckCmd {
		return msbtest.NewTestResult(true, 0, "", "", nil), nil
	}
	return msbtest.NewTestResult(true, 0, "", "", nil), nil
}

func (s *countingSandbox) Exec(
	ctx context.Context,
	command string,
	args []string,
	req msb.ExecRequest,
) (msb.ShellResult, error) {
	if command == guest.HelperPath && len(args) > 0 && args[0] == "http" {
		s.readyCalls++
		if s.readyCalls > s.readyCallsBeforeHealthy {
			return msbtest.NewTestResult(true, guest.ExitOK, "OK", "", nil), nil
		}
		return msbtest.NewTestResult(false, guest.ExitConnect, "", "could not connect", nil), nil
	}
	return s.MockSandbox.Exec(ctx, command, args, req)
}

func (s *countingSandbox) ExecDetached(
	ctx context.Context,
	cmd string,
	args []string,
	spec msb.JobSpec,
) (msb.Job, error) {
	s.execCalls++
	if s.execErr != nil {
		return nil, s.execErr
	}
	if s.execArgs == nil {
		s.execArgs = &args
	} else {
		*s.execArgs = args
	}
	return s.MockSandbox.ExecDetached(ctx, cmd, args, spec)
}

// userRecordingSandbox is an msbtest.MockSandbox that records every shell
// command and direct exec with the user it ran as, so a test can pin which
// setup steps run as root and which as the engine's user.
type userRecordingSandbox struct {
	*msbtest.MockSandbox

	commands  []string
	users     []string
	execCalls []recordedExec
}

type recordedExec struct {
	command string
	args    []string
	user    string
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

func (s *userRecordingSandbox) Exec(
	ctx context.Context,
	command string,
	args []string,
	req msb.ExecRequest,
) (msb.ShellResult, error) {
	s.execCalls = append(s.execCalls, recordedExec{
		command: command,
		args:    append([]string(nil), args...),
		user:    req.User,
	})
	return s.MockSandbox.Exec(ctx, command, args, req)
}

// commandErrorSandbox is an msbtest.MockSandbox whose Shell fails with err for one
// command and delegates every other command.
type commandErrorSandbox struct {
	*msbtest.MockSandbox

	failing string
	err     error
}

func (s *commandErrorSandbox) Shell(ctx context.Context, command string, req msb.ExecRequest) (msb.ShellResult, error) {
	if command == s.failing {
		return nil, s.err
	}
	return s.MockSandbox.Shell(ctx, command, req)
}

// opencodeAgent returns the default opencode profile for tests that need a real
// agent but don't otherwise care which one it is.
func opencodeAgent(t *testing.T) agent.Agent {
	t.Helper()
	a, ok := agent.Lookup("opencode2")
	if !ok {
		t.Fatal("opencode2 agent not registered")
	}
	return a
}

// opencodeResolved returns the default opencode profile with its capabilities
// resolved, for the vm consumers that take an agent.Resolved.
func opencodeResolved(t *testing.T) agent.Resolved {
	t.Helper()
	return agent.Resolve(opencodeAgent(t))
}

// opencodeProvider returns the opencode profile's DaemonProvider so tests can
// build the exact typed requests the production path sends through the helper.
func opencodeProvider(t *testing.T) agent.DaemonProvider {
	t.Helper()
	p, ok := agent.AsDaemonProvider(opencodeAgent(t))
	if !ok {
		t.Fatal("opencode2 agent does not implement DaemonProvider")
	}
	return p
}
