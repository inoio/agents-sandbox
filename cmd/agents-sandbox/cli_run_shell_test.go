package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/docslink"
	"github.com/inoio/agents-sandbox/internal/hostfigures"
	"github.com/inoio/agents-sandbox/internal/maintenance"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/doctor/doctortest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper/guesthelpertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/learn"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	sandboxmsb "github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/session"
	sandbox "github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// setupRunMocks configures all mock dependencies needed for run/shell tests,
// builds the root command for the given args, and returns it with the UI so
// callers can Execute and assert. The common configpaths/noop-docker/doctor
// mocks come from the command fixture. It always registers the given mock so
// callers can inspect its call history, and installs a daemon shell stub that
// reports the sandbox healthy.
func setupRunMocks(t *testing.T, mock *msbtest.MockMsbClient, sandboxToReturn sandboxmsb.Sandbox,
	args ...string,
) (*cobra.Command, *termiotest.Mock) {
	t.Helper()
	ui := &termiotest.Mock{}
	cmd := setupRunMocksWithUI(t, ui, mock, sandboxToReturn, args...)
	return cmd, ui
}

// worktreeCreateHelperSandbox answers a worktree create helper request from
// the worktree name carried in StdinBytes, since the create request's argv is
// identical for every name.
type worktreeCreateHelperSandbox struct {
	*msbtest.MockSandbox
}

func (s *worktreeCreateHelperSandbox) Exec(
	ctx context.Context, command string, args []string, req sandboxmsb.ExecRequest,
) (sandboxmsb.ShellResult, error) {
	if !isWorktreeCreateHelperCall(command, args, req.StdinBytes) {
		return s.MockSandbox.Exec(ctx, command, args, req)
	}
	name, ok := worktreeCreateName(req.StdinBytes)
	if !ok {
		return s.MockSandbox.Exec(ctx, command, args, req)
	}
	if s.ExecErr != nil {
		return nil, s.ExecErr
	}
	if s.ExecCalls != nil {
		*s.ExecCalls = append(*s.ExecCalls, command+" "+strings.Join(args, " "))
	}
	return guesthelpertest.IncludedResponse(http.StatusOK, `{"directory":"/workspace/worktrees/`+name+`"}`), nil
}

func worktreeCreateName(body []byte) (string, bool) {
	var input struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(body, &input) != nil || input.Name == "" {
		return "", false
	}
	return input.Name, true
}

// isWorktreeCreateHelperCall recognizes only the opencode2 worktree create
// helper request, so other helper HTTP requests keep using the configured
// MockSandbox responses.
func isWorktreeCreateHelperCall(command string, args []string, body []byte) bool {
	if command != guest.HelperPath || len(body) == 0 || len(args) < 4 || args[0] != "http" {
		return false
	}
	if args[len(args)-1] != "http://127.0.0.1:4096/api/worktree" {
		return false
	}
	for i := 1; i+1 < len(args); i++ {
		if args[i] == "--method" && args[i+1] == http.MethodPost {
			return true
		}
	}
	return false
}

// setupShellRunMocks is like setupRunMocks but adds helper exec output for
// worktree requests. Worktree scenarios need the mock sandbox to return valid
// JSON from the guest helper requests.
func setupShellRunMocks(t *testing.T, mock *msbtest.MockMsbClient, sandboxToReturn sandboxmsb.Sandbox,
	args ...string,
) (*cobra.Command, *termiotest.Mock) {
	t.Helper()

	// Ensure helper exec responses include the opencode2 worktree API responses.
	if sb, ok := sandboxToReturn.(*msbtest.MockSandbox); ok {
		if sb.ExecOut == nil {
			sb.ExecOut = make(map[string]sandboxmsb.ShellResult)
		}
		a, _ := agent.Lookup("opencode2")
		provider, _ := agent.AsWorktreeProvider(a)
		project := agent.WorktreeProject{ID: "abc", Canonical: "/repo"}
		sb.ExecOut[guesthelpertest.ExecKey(provider.WorktreeResolveRequest(mounts.WorkspaceMountPath))] = guesthelpertest.IncludedResponse(
			http.StatusOK,
			`{"project":{"id":"abc","canonical":"/repo"}}`,
		)
		sb.ExecOut[guesthelpertest.ExecKey(provider.WorktreeListRequest(project))] = guesthelpertest.IncludedResponse(
			http.StatusOK,
			`[]`,
		)
		sandboxToReturn = &worktreeCreateHelperSandbox{MockSandbox: sb}
	}

	return setupRunMocks(t, mock, sandboxToReturn, args...)
}

func TestRunShellDryRunRun(t *testing.T) {
	initTestProjectDir(t)

	mock := &msbtest.MockMsbClient{}
	root, ui := setupRunMocks(t, mock, &msbtest.MockSandbox{}, "run", "--dry-run-vm")

	if err := root.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	foundInfo := false
	for _, call := range ui.InfoCalls {
		if strings.TrimSpace(call) == "dry-run: Would start agent session in VM" {
			foundInfo = true
			break
		}
	}
	if !foundInfo {
		t.Errorf("expected info 'dry-run: Would start agent session in VM'; got: %v", ui.InfoCalls)
	}
}

func TestRunShellDryRunShell(t *testing.T) {
	initTestProjectDir(t)

	mock := &msbtest.MockMsbClient{}
	root, ui := setupRunMocks(t, mock, &msbtest.MockSandbox{}, "shell", "--dry-run-vm")

	if err := root.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	foundInfo := false
	for _, call := range ui.InfoCalls {
		if strings.TrimSpace(call) == "dry-run: Would start interactive shell session" {
			foundInfo = true
			break
		}
	}
	if !foundInfo {
		t.Errorf("expected info 'dry-run: Would start interactive shell session'; got: %v", ui.InfoCalls)
	}
}

func TestRunShellRunAttachError(t *testing.T) {
	initTestProjectDir(t)

	mock := &msbtest.MockMsbClient{}
	root, _ := setupRunMocks(t, mock, &msbtest.MockSandbox{}, "run")
	mock.CreatedSandbox = attachFailingWith(mock, errors.New("connection refused"), sandboxmsb.SandboxStatusRunning)

	err := root.Execute()
	if err == nil {
		t.Fatal("expected error from attach failure; got nil")
	}
	if !strings.Contains(err.Error(), "agent session failed") {
		t.Errorf("expected error containing 'agent session failed'; got: %v", err)
	}
}

// TestShellDoesNotOfferFirstRunMenu pins the P1 ruling: `session.Shell` never
// starts the agent serve daemon or a learning session, so the first-run menu
// must not be offered on `shell` — a learning choice there would record a
// decision with no session behind it and suppress the menu on the next run.
func TestShellDoesNotOfferFirstRunMenu(t *testing.T) {
	initTestProjectDir(t)

	menuCalled := false
	original := firstRunMenu
	firstRunMenu = func(loggerPrompterUI, *options.RunOptions, string, string) (learn.SetupReservation, error) {
		menuCalled = true
		return learn.SetupReservation{}, nil
	}
	t.Cleanup(func() { firstRunMenu = original })

	mock := &msbtest.MockMsbClient{}
	root, _ := setupRunMocks(t, mock, &msbtest.MockSandbox{AttachErr: errors.New("stop after menu check")}, "shell")
	// The attach fails by design; only whether the menu was offered matters.
	_ = root.Execute()

	if menuCalled {
		t.Error("shell must not offer the first-run menu")
	}
}

// TestRunDryRunVMDoesNotOfferFirstRunMenu pins the P1 ruling on the other
// non-attach path: `run --dry-run-vm` prepares everything but returns before the
// learning after-run, so a learning choice would be recorded while the
// observation is dropped. The menu must not be offered there.
func TestRunDryRunVMDoesNotOfferFirstRunMenu(t *testing.T) {
	initTestProjectDir(t)

	menuCalled := false
	original := firstRunMenu
	firstRunMenu = func(loggerPrompterUI, *options.RunOptions, string, string) (learn.SetupReservation, error) {
		menuCalled = true
		return learn.SetupReservation{}, nil
	}
	t.Cleanup(func() { firstRunMenu = original })

	captured := captureSessionRun(t)
	root, _ := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--dry-run-vm")
	if err := root.Execute(); err != nil {
		t.Fatalf("run --dry-run-vm: %v", err)
	}
	if menuCalled {
		t.Error("run --dry-run-vm must not offer the first-run menu")
	}
	if captured().Learn {
		t.Error("run --dry-run-vm must not start a learning session")
	}
}

// attachFailingWith is a sandbox whose attach fails with attachErr and, once it
// has, lets the mock find the project VM in status: the lookup a failed attach
// makes. Before the attach the lookup reports the VM absent, so the run creates
// it as usual.
func attachFailingWith(
	mock *msbtest.MockMsbClient,
	attachErr error,
	status sandboxmsb.SandboxStatus,
) *msbtest.MockSandbox {
	attached := false
	absent := mock.GetSandboxFn
	mock.GetSandboxFn = func(ctx context.Context, name string) (sandboxmsb.SandboxHandle, error) {
		if !attached {
			return absent(ctx, name)
		}
		return &msbtest.MockSandboxHandle{Status_: status}, nil
	}
	return &msbtest.MockSandbox{AttachFn: func(context.Context) (int, error) {
		attached = true
		return 0, attachErr
	}}
}

// TestRunReportsAVMThatStoppedDuringTheAttach pins the run's error when the
// project VM went away under the attach (killed from another terminal): it
// names the stopped VM and the next step instead of the lost connection, and
// the command fails.
func TestRunReportsAVMThatStoppedDuringTheAttach(t *testing.T) {
	initTestProjectDir(t)

	mock := &msbtest.MockMsbClient{}
	root, _ := setupRunMocks(t, mock, &msbtest.MockSandbox{}, "run")
	mock.CreatedSandbox = attachFailingWith(mock,
		errors.New("agent connection closed during terminal attach"), sandboxmsb.SandboxStatusStopped)

	err := root.Execute()
	if err == nil || !strings.Contains(err.Error(), "the project VM stopped while the session was attached") {
		t.Fatalf("err = %v, want the VM-stopped message", err)
	}
}

func TestRunShellShellAttachError(t *testing.T) {
	initTestProjectDir(t)

	mock := &msbtest.MockMsbClient{}
	root, _ := setupRunMocks(t, mock, &msbtest.MockSandbox{}, "shell")
	mock.CreatedSandbox = attachFailingWith(mock, errors.New("shell error"), sandboxmsb.SandboxStatusRunning)

	err := root.Execute()
	if err == nil {
		t.Fatal("expected error from attach failure; got nil")
	}
	if !strings.Contains(err.Error(), "agent session failed") {
		t.Errorf("expected error containing 'agent session failed'; got: %v", err)
	}
}

func TestRunShellRunWithAllFlags(t *testing.T) {
	initTestProjectDir(t)

	mock := &msbtest.MockMsbClient{}
	root, ui := setupShellRunMocks(t, mock, &msbtest.MockSandbox{AttachErr: errors.New("fail")},
		"run", "--worktree", "x", "--cpus", "2", "--memory", "8G")

	_ = root.Execute()

	if len(mock.CreatedSandboxCalls) < 1 {
		t.Fatalf("expected at least 1 CreateSandbox call, got %d", len(mock.CreatedSandboxCalls))
	}
	assertInfoContains(t, ui.InfoCalls, `created worktree "x": /workspace/worktrees/x`)
}

func TestRunShellRunWithShortFlags(t *testing.T) {
	initTestProjectDir(t)

	mock := &msbtest.MockMsbClient{}
	root, ui := setupShellRunMocks(t, mock, &msbtest.MockSandbox{AttachErr: errors.New("fail")},
		"run", "--worktree", "main", "-c", "4", "-m", "16G")

	_ = root.Execute()

	if len(mock.CreatedSandboxCalls) < 1 {
		t.Fatalf("expected at least 1 CreateSandbox call, got %d", len(mock.CreatedSandboxCalls))
	}
	assertInfoContains(t, ui.InfoCalls, `created worktree "main": /workspace/worktrees/main`)
}

// assertInfoContains fails unless some info message contains want.
func assertInfoContains(t *testing.T, calls []string, want string) {
	t.Helper()
	if !slices.ContainsFunc(calls, func(call string) bool { return strings.Contains(call, want) }) {
		t.Errorf("info calls = %v, want one containing %q", calls, want)
	}
}

func TestRunShellCleanExitNoError(t *testing.T) {
	initTestProjectDir(t)

	mock := &msbtest.MockMsbClient{}
	root, _ := setupRunMocks(t, mock, &msbtest.MockSandbox{AttachCode: 0, AttachErr: nil}, "run")

	err := root.Execute()
	if err != nil {
		t.Fatalf("expected no error on clean exit, got: %T (%v)", err, err)
	}
}

func TestRunShellWithCpus(t *testing.T) {
	initTestProjectDir(t)

	mock := &msbtest.MockMsbClient{}
	root, _ := setupShellRunMocks(
		t,
		mock,
		&msbtest.MockSandbox{AttachErr: errors.New("fail")},
		"shell",
		"--cpus",
		"2",
	)

	_ = root.Execute()

	if len(mock.CreatedSandboxCalls) < 1 {
		t.Fatalf("expected at least 1 CreateSandbox call, got %d", len(mock.CreatedSandboxCalls))
	}
}

// TestRunShellWorktreeOpencode2ReusesExisting mirrors the v1 reuse test for
// opencode2: the --worktree gate admits opencode2, the launcher drives v2's
// project-scoped list command, and an existing worktree is reused without a
// create. It fails if the gate stops admitting opencode2, the launch directory
// stops reaching the v2 command, or the list route regresses.
func TestRunShellWorktreeOpencode2ReusesExisting(t *testing.T) {
	initTestProjectDir(t)

	a, ok := agent.Lookup("opencode2")
	if !ok {
		t.Fatal("opencode2 agent not registered")
	}
	provider, ok := agent.AsWorktreeProvider(a)
	if !ok {
		t.Fatal("opencode2 does not implement WorktreeProvider")
	}

	mock := &msbtest.MockMsbClient{}
	sb := &msbtest.MockSandbox{
		AttachErr: errors.New("fail"),
		ExecOut:   map[string]sandboxmsb.ShellResult{},
		ExecCalls: &[]string{},
	}
	project := agent.WorktreeProject{ID: "abc", Canonical: "/repo"}
	sb.ExecOut[guesthelpertest.ExecKey(provider.WorktreeResolveRequest(mounts.WorkspaceMountPath))] = guesthelpertest.IncludedResponse(
		http.StatusOK,
		`{"project":{"id":"abc","canonical":"/repo"}}`,
	)
	sb.ExecOut[guesthelpertest.ExecKey(provider.WorktreeListRequest(project))] = guesthelpertest.IncludedResponse(
		http.StatusOK,
		`[{"directory":"/home/dev/.local/share/opencode/worktree/abc/bugfix-exit-zero"}]`,
	)
	root, ui := setupRunMocks(t, mock, sb, "run", "--agent", "opencode2", "--worktree", "bugfix-exit-zero")
	_ = root.Execute()

	found := false
	for _, call := range ui.InfoCalls {
		if strings.Contains(call, `reusing existing worktree "bugfix-exit-zero"`) {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected default-visible 'reusing existing worktree'; got: %v", ui.InfoCalls)
	}
	for _, call := range *sb.ExecCalls {
		if strings.Contains(call, "--method POST") {
			t.Errorf("expected reuse without create, but created a new worktree: %q", call)
		}
	}
}

// TestRunShellWorktreeReportsWhyTheCreateFailed pins that the user sees the
// daemon's own reason when it refuses to create the worktree.
func TestRunShellWorktreeReportsWhyTheCreateFailed(t *testing.T) {
	initTestProjectDir(t)
	a, _ := agent.Lookup("opencode2")
	provider, _ := agent.AsWorktreeProvider(a)
	project := agent.WorktreeProject{ID: "abc", Canonical: "/repo"}
	createRequest := provider.WorktreeCreateRequest(agent.WorktreeSpec{Name: "x"}, project)
	sb := &msbtest.MockSandbox{ExecOut: map[string]sandboxmsb.ShellResult{
		guesthelpertest.ExecKey(provider.WorktreeResolveRequest(mounts.WorkspaceMountPath)): guesthelpertest.IncludedResponse(
			http.StatusOK,
			`{"project":{"id":"abc","canonical":"/repo"}}`,
		),
		guesthelpertest.ExecKey(provider.WorktreeListRequest(project)): guesthelpertest.IncludedResponse(
			http.StatusOK, `[]`,
		),
		guesthelpertest.ExecKey(createRequest): guesthelpertest.IncludedResponse(
			http.StatusBadRequest,
			`{"data":{"message":"Preparing worktree\npost-checkout: git-lfs: not found"}}`,
		),
	}}
	root, _ := setupRunMocks(t, &msbtest.MockMsbClient{}, sb, "run", "--agent", "opencode2", "--worktree", "x")

	err := root.Execute()

	want := `create worktree "x" failed: HTTP 400: Preparing worktree; post-checkout: git-lfs: not found`
	if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "may still have created") {
		t.Errorf("error = %v, want it to contain %q and no note that the worktree may exist", err, want)
	}
}

func TestRunShellWorktreeRejectsNonSlug(t *testing.T) {
	initTestProjectDir(t)
	mock := &msbtest.MockMsbClient{}
	sb := &msbtest.MockSandbox{AttachErr: errors.New("fail")}
	root, _ := setupRunMocks(t, mock, sb, "run", "--worktree", "feature/foo")
	err := root.Execute()
	if err == nil {
		t.Fatal("expected an error for a non-slug worktree name")
	}
}

// runShellScenario drives a run/shell command that must fail with a given
// error substring, with the doctor preflight forced to a controllable result.
type runShellScenario struct {
	name        string
	args        []string
	doctorPass  bool
	sandbox     *msbtest.MockSandbox
	wantErrPart string
}

func runRunShellErrorScenario(t *testing.T, tc runShellScenario) {
	t.Helper()
	initTestProjectDir(t)
	mock := &msbtest.MockMsbClient{}
	if tc.sandbox == nil {
		tc.sandbox = &msbtest.MockSandbox{}
	}
	root, _ := setupRunMocks(t, mock, tc.sandbox, tc.args...)

	doctortest.MockedCheckAll(t, tc.doctorPass)

	err := root.Execute()
	if err == nil {
		t.Errorf("expected error containing %q, got none", tc.wantErrPart)
		return
	}
	if !strings.Contains(err.Error(), tc.wantErrPart) {
		t.Errorf("expected error containing %q, got: %v", tc.wantErrPart, err)
	}
}

func TestRunShellPreflightFailure(t *testing.T) {
	for _, tc := range []runShellScenario{
		{name: "run", args: []string{"run"}, wantErrPart: "preflight failed"},
		{name: "shell", args: []string{"shell"}, wantErrPart: "preflight failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runRunShellErrorScenario(t, tc)
		})
	}
}

// TestRunShellRefuseOutsideWorktreeBeforeStartup pins that run and shell refuse
// an outside worktree before doctor/upgrade/startup work, naming both roots and
// pointing at the bare-worktree layout recipe.
func TestRunShellRefuseOutsideWorktreeBeforeStartup(t *testing.T) {
	for _, command := range []string{cmdRun, cmdShell} {
		t.Run(command, func(t *testing.T) {
			checkout, worktree := outsideWorktreeDir(t)
			t.Chdir(worktree)

			mock := &msbtest.MockMsbClient{}
			root, _ := setupRunMocks(t, mock, &msbtest.MockSandbox{}, command)
			doctortest.MockedCheckAll(t, false)

			err := root.Execute()
			if err == nil {
				t.Fatal("command succeeded in an outside worktree, want a refusal")
			}
			for _, want := range []string{"outside its checkout", worktree, checkout, docslink.PageURL("recipes/bare-worktrees")} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %v, want it to name %q", err, want)
				}
			}
		})
	}
}

// TestRunShellPreviewSkipsPreflight pins that a --dry-run preview of run and
// shell alike skips the doctor preflight, which may install the microsandbox
// runtime: a failing preflight must not abort the preview.
func TestRunShellPreviewSkipsPreflight(t *testing.T) {
	for _, command := range []string{cmdRun, cmdShell} {
		t.Run(command, func(t *testing.T) {
			initTestProjectDir(t)
			mock := &msbtest.MockMsbClient{}
			root, _ := setupRunMocks(t, mock, &msbtest.MockSandbox{}, command, "--dry-run")
			doctortest.MockedCheckAll(t, false)

			if err := root.Execute(); err != nil {
				t.Fatalf("%s --dry-run with a failing preflight: %v", command, err)
			}
		})
	}
}

// TestRunShellMemoryTwoGiBHalvesTmpSize pins the memory-relative tmp default
// end to end: with --tmp-size unset and --memory 2G, the run must not reject the
// implicit tmp size and must mount a 1 GiB /tmp. The flag's default is the empty
// string so the default stays memory-relative (options.ResolveTmpSizeMiB),
// rather than a fixed literal that collides with a smaller memory.
func TestRunShellMemoryTwoGiBHalvesTmpSize(t *testing.T) {
	initTestProjectDir(t)
	// Pin the boot maximum above 2G so --memory 2G is not clamped by a small host.
	t.Cleanup(hostfigures.OverrideTotalMemoryGiBForTest(func() int { return 8 }))

	mock := &msbtest.MockMsbClient{}
	root, _ := setupRunMocks(t, mock, &msbtest.MockSandbox{AttachErr: errors.New("fail")},
		"run", "--memory", "2G")

	_ = root.Execute()

	var tmpSizeMiB uint32
	found := false
	for _, call := range mock.CreatedSandboxCalls {
		if mount, ok := call.Spec.Mounts[mounts.TmpMountPath]; ok {
			tmpSizeMiB = mount.SizeMiB
			found = true
		}
	}
	if !found {
		t.Fatalf("no created sandbox mounted %s; creations: %v", mounts.TmpMountPath, mock.CreatedSandboxCalls)
	}
	if tmpSizeMiB != 1024 {
		t.Errorf("/tmp size = %d MiB, want 1024 (half of --memory 2G)", tmpSizeMiB)
	}
}

func TestRunShellRunNonZeroExit(t *testing.T) {
	initTestProjectDir(t)
	mock := &msbtest.MockMsbClient{}
	root, _ := setupRunMocks(t, mock, &msbtest.MockSandbox{AttachCode: 5}, "run")
	err := root.Execute()
	if err == nil {
		t.Fatal("expected an error for a non-zero exit code")
	}
	var exitErr *sandbox.ExitError
	if !errors.As(err, &exitErr) {
		t.Errorf("expected sandbox.ExitError, got %T: %v", err, err)
		return
	}
	if exitErr.Code != 5 {
		t.Errorf("ExitError.Code = %d, want 5", exitErr.Code)
	}
}

func TestRunShellInvalidSizeFlags(t *testing.T) {
	for _, tc := range []runShellScenario{
		{name: "tmp-size", args: []string{"run", "--tmp-size", "bogus"}, wantErrPart: "invalid --tmp-size"},
		{name: "disk-size", args: []string{"run", "--disk-size", "bogus"}, wantErrPart: "invalid --disk-size"},
		{name: "tmp-size-out-of-range", args: []string{"run", "--tmp-size", "4294967296"}, wantErrPart: "invalid --tmp-size"},
		{name: "disk-size-out-of-range", args: []string{"run", "--disk-size", "4294967296"}, wantErrPart: "invalid --disk-size"},
		{name: "memory-below-floor", args: []string{"run", "--memory", "64M"}, wantErrPart: "--memory 64M"},
		{name: "tmp-size-at-memory", args: []string{"run", "--memory", "4G", "--tmp-size", "4G"}, wantErrPart: "--tmp-size 4G must be below memory"},
		{name: "disk-size-zero", args: []string{"run", "--disk-size", "0"}, wantErrPart: "--disk-size 0 must be greater than 0"},
		{name: "workspace-quota-zero", args: []string{"run", "--workspace-quota", "0"}, wantErrPart: "--workspace-quota 0 must be greater than 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			initTestProjectDir(t)
			mock := &msbtest.MockMsbClient{}
			root, _ := setupRunMocks(t, mock, &msbtest.MockSandbox{}, tc.args...)

			err := root.Execute()
			if err == nil {
				t.Errorf("expected error containing %q, got none", tc.wantErrPart)
				return
			}
			if !strings.Contains(err.Error(), tc.wantErrPart) {
				t.Errorf("expected error containing %q, got: %v", tc.wantErrPart, err)
			}
		})
	}
}

// setupAbsentImagePreviewMocks makes the fresh-project preview report an absent
// image: it overrides the command fixture's noop docker mock so the local
// inspect misses, and fails the test if the preview resolves a version, builds
// an image, or creates a volume. Call it AFTER setupRunMocks: the two
// t.Cleanup-based overrides (agent-version resolver, docker) are scoped to the
// calling test by cleanup ordering, while the CreateVolumeFn assignment is a
// direct per-test field change on the caller's mock.
func setupAbsentImagePreviewMocks(t *testing.T, mock *msbtest.MockMsbClient) {
	t.Helper()
	withMockAgentVersionResolver(t, func(context.Context, agent.Agent, string) (string, error) {
		t.Fatal("the --dry-run preview must not resolve an agent version")
		return "", nil
	})
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(context.Context, string, ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
		},
		ImageBuildFn: func(context.Context, io.Reader, client.ImageBuildOptions) (client.ImageBuildResult, error) {
			t.Error("the --dry-run preview must not build the runner image")
			return client.ImageBuildResult{}, errors.New("unexpected build")
		},
	})
	mock.CreateVolumeFn = func(context.Context, string, sandboxmsb.VolumeSpec) (sandboxmsb.VolumeHandle, error) {
		t.Error("the --dry-run preview must not create a home volume")
		return nil, errors.New("unexpected CreateVolume")
	}
}

// assertPreviewInfoLines pins the four rendered preview lines for a fresh
// project with an absent image: version, build decision, home volume, session.
// The runner tag embeds the temp project's slug, so it is asserted by shape.
func assertPreviewInfoLines(t *testing.T, ui *termiotest.Mock, shell bool) {
	t.Helper()
	calls := ui.InfoCalls
	if len(calls) != 4 {
		t.Fatalf("expected exactly the four preview lines, got %d: %v", len(calls), calls)
	}
	if got := strings.TrimSpace(calls[0]); got != "dry-run: agent version resolved at build time" {
		t.Errorf("preview line 1 = %q; want the resolved-at-build message", got)
	}
	imageLine := strings.TrimSpace(calls[1])
	if !strings.HasPrefix(imageLine, "dry-run: would build runner image ") {
		t.Errorf("preview line 2 = %q; want a would-build line", imageLine)
	}
	if !strings.Contains(imageLine, "(runner image not present locally)") {
		t.Errorf("preview line 2 = %q; want the absent-image reason", imageLine)
	}
	if got := strings.TrimSpace(calls[2]); got != "dry-run: would create home volume" {
		t.Errorf("preview line 3 = %q; want would-create home volume", got)
	}
	wantLast := "dry-run: would start agent session"
	if shell {
		wantLast = "dry-run: would start interactive shell session"
	}
	if got := strings.TrimSpace(calls[3]); got != wantLast {
		t.Errorf("preview line 4 = %q; want %q", got, wantLast)
	}
}

// TestRunDryRunLearnIsPurePreview pins that --learn combined with --dry-run
// returns from the read-only preview: no channel starts, no VM is created.
func TestRunDryRunLearnIsPurePreview(t *testing.T) {
	initTestProjectDir(t)
	enableLearnMode(t)

	mock := &msbtest.MockMsbClient{}
	root, ui := setupRunMocks(t, mock, &msbtest.MockSandbox{}, "run", "--dry-run", "--learn")
	setupAbsentImagePreviewMocks(t, mock)

	if err := root.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	assertPreviewInfoLines(t, ui, false)
	if len(mock.CreatedSandboxCalls) != 0 {
		t.Errorf("--learn --dry-run created %d sandbox(es), want 0", len(mock.CreatedSandboxCalls))
	}
}

// TestRunDryRunPreviewCLI pins the run-level read-only preview: `run --dry-run`
// on a fresh project renders the four plan lines and builds nothing, creates no
// volume, and never resolves a version.
func TestRunDryRunPreviewCLI(t *testing.T) {
	initTestProjectDir(t)

	mock := &msbtest.MockMsbClient{}
	root, ui := setupRunMocks(t, mock, &msbtest.MockSandbox{}, "run", "--dry-run")
	setupAbsentImagePreviewMocks(t, mock)

	if err := root.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	assertPreviewInfoLines(t, ui, false)
	if len(mock.CreatedSandboxCalls) != 0 {
		t.Errorf("--dry-run created %d sandbox(es), want 0", len(mock.CreatedSandboxCalls))
	}
}

// TestRunDryRunRejectsInvalidDNSServers pins F8 at the CLI boundary: an invalid
// `--dns` value fails at config-load, even under `--dry-run`, instead of exiting
// 0 only to fail at VM start. The env/config path already rejects it.
func TestRunDryRunRejectsInvalidDNSServers(t *testing.T) {
	initTestProjectDir(t)

	mock := &msbtest.MockMsbClient{}
	root, _ := setupRunMocks(t, mock, &msbtest.MockSandbox{}, "run", "--dry-run", "--dns", "garbage")

	err := root.Execute()
	if err == nil {
		t.Fatal("`run --dry-run --dns garbage` = nil error, want a rejection")
	}
	if !strings.Contains(err.Error(), "invalid DNS server") {
		t.Errorf("error = %v, want it to name the invalid DNS server", err)
	}
}

// TestShellDryRunPreviewCLI pins the shell-level preview: same read-only plan,
// with the shell session as its last line.
func TestShellDryRunPreviewCLI(t *testing.T) {
	initTestProjectDir(t)

	mock := &msbtest.MockMsbClient{}
	root, ui := setupRunMocks(t, mock, &msbtest.MockSandbox{}, "shell", "--dry-run")
	setupAbsentImagePreviewMocks(t, mock)

	if err := root.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	assertPreviewInfoLines(t, ui, true)
	if len(mock.CreatedSandboxCalls) != 0 {
		t.Errorf("--dry-run created %d sandbox(es), want 0", len(mock.CreatedSandboxCalls))
	}
}

// TestRunDryRunWithPinnedVersionReportsPin verifies an explicit --agent-version
// is reported verbatim and the upgrade/latest-version seam is never reached.
func TestRunDryRunWithPinnedVersionReportsPin(t *testing.T) {
	initTestProjectDir(t)

	origSeams := runSeams
	runSeams.AgentLatestVersion = func(context.Context, agent.Agent) (string, error) {
		t.Error("the --dry-run preview must not run the agent latest-version check")
		return "", nil
	}
	t.Cleanup(func() { runSeams = origSeams })

	mock := &msbtest.MockMsbClient{}
	root, ui := setupRunMocks(t, mock, &msbtest.MockSandbox{}, "run", "--dry-run", "--agent-version", "9.9.9")
	setupAbsentImagePreviewMocks(t, mock)

	if err := root.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(ui.InfoCalls) == 0 || strings.TrimSpace(ui.InfoCalls[0]) != "dry-run: agent version 9.9.9" {
		t.Errorf("expected pinned version line 'dry-run: agent version 9.9.9'; got: %v", ui.InfoCalls)
	}
}

// TestRunDryRunServeOnlyIsPurePreview verifies --serve-only combined with
// --dry-run returns from the preview before serving, so it neither hangs nor
// attaches.
func TestRunDryRunServeOnlyIsPurePreview(t *testing.T) {
	initTestProjectDir(t)

	mock := &msbtest.MockMsbClient{}
	root, ui := setupRunMocks(t, mock, &msbtest.MockSandbox{}, "run", "--dry-run", "--serve-only")
	setupAbsentImagePreviewMocks(t, mock)

	if err := root.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	assertPreviewInfoLines(t, ui, false)
}

// TestRunDryRunTestedAgents verifies `run --agent <a>` resolves each tested
// non-opencode profile, prints no experimental notice, and previews without
// starting a VM.
func TestRunDryRunTestedAgents(t *testing.T) {
	cases := []struct {
		agentName string
		version   string
	}{
		{agentName: "pi", version: "1.6.0"},
		{agentName: "claude-code", version: "2.1.341"},
		{agentName: "codex", version: "0.177.1"},
	}
	for _, tc := range cases {
		t.Run(tc.agentName, func(t *testing.T) {
			initTestProjectDir(t)

			mock := &msbtest.MockMsbClient{}
			root, ui := setupRunMocks(t, mock, &msbtest.MockSandbox{},
				"run", "--dry-run", "--agent", tc.agentName, "--agent-version", tc.version)
			setupAbsentImagePreviewMocks(t, mock)

			if err := root.Execute(); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			var pinnedVersion bool
			for _, line := range ui.InfoCalls {
				trimmed := strings.TrimSpace(line)
				if trimmed == "dry-run: agent version "+tc.version {
					pinnedVersion = true
				}
				if strings.Contains(trimmed, "experimental") {
					t.Errorf("unexpected experimental notice for %s: %q", tc.agentName, trimmed)
				}
			}
			if !pinnedVersion {
				t.Errorf("expected pinned %s version line; got: %v", tc.agentName, ui.InfoCalls)
			}
			if len(mock.CreatedSandboxCalls) != 0 {
				t.Errorf("--dry-run created %d sandbox(es), want 0", len(mock.CreatedSandboxCalls))
			}
		})
	}
}

// TestRunForwardsAgentArgs verifies the positional args after `--` reach the
// agent attach as forwarded arguments: dropping opts.Args would swallow them.
func TestRunForwardsAgentArgs(t *testing.T) {
	initTestProjectDir(t)

	mock := &msbtest.MockMsbClient{}
	sb := &msbtest.MockSandbox{}
	root, _ := setupRunMocks(t, mock, sb, "run", "--", "--model", "sonnet")

	if err := root.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	joined := strings.Join(sb.AttachArgs, " ")
	if !strings.Contains(joined, "'--model' 'sonnet'") {
		t.Errorf("AttachArgs = %q, want the forwarded --model sonnet args", sb.AttachArgs)
	}
}

// writeHostOpencodeManifest writes a ~/.config/opencode/package.json declaring
// a dependency into the mocked host home and returns its path.
func writeHostOpencodeManifest(t *testing.T) string {
	t.Helper()
	hostHome, err := configpaths.Get().UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	dir := filepath.Join(hostHome, ".config", "opencode")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("create %s: %v", dir, err)
	}
	manifest := filepath.Join(dir, "package.json")
	testutil.WritePath(t, manifest, `{"dependencies": {"zod": "4.1.8"}}`)
	return manifest
}

func countWarningsMentioning(warnings []string, substr string) int {
	count := 0
	for _, warning := range warnings {
		if strings.Contains(warning, substr) {
			count++
		}
	}
	return count
}

func TestRunWarnsAboutUnprovisionedConfigDirDependencies(t *testing.T) {
	initTestProjectDir(t)
	mock := &msbtest.MockMsbClient{}
	root, ui := setupRunMocks(t, mock, &msbtest.MockSandbox{}, "run", "--dry-run-vm")
	manifest := writeHostOpencodeManifest(t)
	// Provisioning is opt-in; enable it so the manifest is actually copied and
	// the dependency warning fires.
	enableHostConfigProvisioning(t)

	if err := root.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if n := countWarningsMentioning(ui.WarnCalls, manifest); n != 1 {
		t.Errorf("warnings mentioning %s = %d, want 1; got: %v", manifest, n, ui.WarnCalls)
	}
}

// TestRunAndShellRefuseAnUnparseableSecretFile pins that run and shell fail
// before any VM exists when an env.secret.yaml cannot be parsed, naming the
// file, instead of starting without that file's secrets.
func TestRunAndShellRefuseAnUnparseableSecretFile(t *testing.T) {
	for _, args := range [][]string{{"run"}, {"shell"}, {"run", "--dry-run"}, {"run", "--dry-run-vm"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			initTestProjectDir(t)
			mock := &msbtest.MockMsbClient{}
			root, _ := setupRunMocks(t, mock, &msbtest.MockSandbox{}, args...)
			if slices.Contains(args, "--dry-run") {
				setupAbsentImagePreviewMocks(t, mock)
			}
			secretFile := filepath.Join(configpaths.Get().UserConfigDir(), "env.secret.yaml")
			testutil.WritePath(t, secretFile, "API_KEY:\n  value: \"\x1b[5;1Rsk-x\"\n  host: api.example\n")

			err := root.Execute()

			if err == nil || !strings.Contains(err.Error(), secretFile) {
				t.Fatalf("error = %v, want one naming %s", err, secretFile)
			}
			if len(mock.CreatedSandboxCalls) != 0 {
				t.Errorf("created %d sandbox(es), want 0", len(mock.CreatedSandboxCalls))
			}
		})
	}
}

// TestRunRefusesProvisioningWriteUnderBindMount pins that a configured mount
// covering a home: entry stops run (and both dry-run previews) before any VM is
// created, naming the declaring config file, mount, and home entry.
func TestRunRefusesProvisioningWriteUnderBindMount(t *testing.T) {
	for _, args := range [][]string{{"run"}, {"run", "--dry-run"}, {"run", "--dry-run-vm"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			initTestProjectDir(t)
			mock := &msbtest.MockMsbClient{}
			root, _ := setupRunMocks(t, mock, &msbtest.MockSandbox{}, args...)
			if slices.Contains(args, "--dry-run") {
				setupAbsentImagePreviewMocks(t, mock)
			}
			mountSource := t.TempDir()
			homeSource := filepath.Join(mountSource, "settings.xml")
			testutil.WritePath(t, homeSource, "<settings/>")
			configFile := filepath.Join(configpaths.Get().UserConfigDir(), "config.yaml")
			testutil.WritePath(t, configFile, ""+
				"mounts:\n"+
				"  /home/dev/.m2: "+mountSource+"\n"+
				"home:\n"+
				"  .m2/settings.xml: "+homeSource+"\n")

			err := root.Execute()

			if err == nil {
				t.Fatal("run succeeded, want a mount-write conflict error")
			}
			for _, want := range []string{
				configFile,
				"/home/dev/.m2",
				mountSource,
				`.m2/settings.xml`,
			} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %v, want it to name %q", err, want)
				}
			}
			if len(mock.CreatedSandboxCalls) != 0 {
				t.Errorf("created %d sandbox(es), want 0", len(mock.CreatedSandboxCalls))
			}
		})
	}
}

// enableHostConfigProvisioning turns on the opt-in host-config drop-in copy in
// the generic user config layer.
func enableHostConfigProvisioning(t *testing.T) {
	t.Helper()
	testutil.WriteFile(t, configpaths.Get().UserConfigDir(), "config.yaml", "provision-host-config: true\n")
}

func TestRunSkipsDependencyWarningWhenAMountSuppliesNodeModules(t *testing.T) {
	initTestProjectDir(t)
	mock := &msbtest.MockMsbClient{}
	root, ui := setupRunMocks(t, mock, &msbtest.MockSandbox{}, "run", "--dry-run-vm")
	manifest := writeHostOpencodeManifest(t)
	testutil.WriteFile(
		t,
		configpaths.Get().UserConfigDir(),
		"config.yaml",
		"provision-host-config: true\nmounts:\n  /home/dev/node_modules:\n    source: "+t.TempDir()+"\n    readonly: true\n",
	)

	if err := root.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if n := countWarningsMentioning(ui.WarnCalls, manifest); n != 0 {
		t.Errorf("warnings mentioning %s = %d, want 0; got: %v", manifest, n, ui.WarnCalls)
	}
}

func TestRunSkipsDependencyWarningWhenHostProvisioningIsDisabled(t *testing.T) {
	initTestProjectDir(t)
	mock := &msbtest.MockMsbClient{}
	root, ui := setupRunMocks(t, mock, &msbtest.MockSandbox{}, "run", "--dry-run-vm")
	manifest := writeHostOpencodeManifest(t)
	testutil.WriteFile(t, configpaths.Get().UserConfigDir(), "config.yaml", "provision-host-config: false\n")

	if err := root.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if n := countWarningsMentioning(ui.WarnCalls, manifest); n != 0 {
		t.Errorf("warnings mentioning %s = %d, want 0; got: %v", manifest, n, ui.WarnCalls)
	}
}

func TestShellCommandInvalidSize(t *testing.T) {
	cmd, _ := setupCommandFixtures(t, "shell", "--tmp-size", "bogus")
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "invalid --tmp-size") {
		t.Fatalf("expected invalid --tmp-size error, got %v", err)
	}
}

// startupHookSandbox records every command an attach or a streaming exec ran,
// so a test can tell a startup hook apart from the agent session attach, which
// also goes through AttachWith.
type startupHookSandbox struct {
	*msbtest.MockSandbox

	attachCmds []string
	streamCmds []string
}

func (s *startupHookSandbox) AttachWith(
	ctx context.Context,
	command string,
	args []string,
	req sandboxmsb.AttachRequest,
) (int, error) {
	s.attachCmds = append(s.attachCmds, command)
	return s.MockSandbox.AttachWith(ctx, command, args, req)
}

func (s *startupHookSandbox) ExecStream(
	ctx context.Context,
	command string,
	args []string,
	req sandboxmsb.ExecRequest,
) (sandboxmsb.StreamHandle, error) {
	s.streamCmds = append(s.streamCmds, command)
	return s.MockSandbox.ExecStream(ctx, command, args, req)
}

// TestRunStartupHookHonoursTheInjectedTerminal pins that the run's hook
// interactivity seam reaches the VM stage: with no terminal a hook runs through
// the streaming exec, with one it attaches interactively. It drives `run`, the
// path `--serve-only` shares, because serve-only blocks waiting for input once
// setup completes; the literal `--serve-only </dev/null` sweep is host-only.
func TestRunStartupHookHonoursTheInjectedTerminal(t *testing.T) {
	const hookCommand = "/home/dev/.hello.sh"
	for _, tc := range []struct {
		name        string
		interactive bool
	}{
		{"no terminal streams without input", false},
		{"terminal attaches", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			initTestProjectDir(t)

			seams := runSeams
			runSeams.HookInteractive = func() bool { return tc.interactive }
			t.Cleanup(func() { runSeams = seams })

			mock := &msbtest.MockMsbClient{}
			sb := &startupHookSandbox{MockSandbox: &msbtest.MockSandbox{}}
			cmd, _ := setupRunMocks(t, mock, sb, "run")
			writeStartupHookConfig(t)
			if err := cmd.Execute(); err != nil {
				t.Fatalf("run: %v", err)
			}

			if tc.interactive {
				if !slices.Contains(sb.attachCmds, hookCommand) {
					t.Errorf("hook did not attach; attach commands = %v, stream commands = %v",
						sb.attachCmds, sb.streamCmds)
				}
				if slices.Contains(sb.streamCmds, hookCommand) {
					t.Errorf("hook streamed %v, want the interactive attach", sb.streamCmds)
				}
				return
			}
			if !slices.Contains(sb.streamCmds, hookCommand) {
				t.Errorf("hook did not stream; stream commands = %v, attach commands = %v",
					sb.streamCmds, sb.attachCmds)
			}
			if slices.Contains(sb.attachCmds, hookCommand) {
				t.Errorf("hook attached %v, want the streaming exec", sb.attachCmds)
			}
		})
	}
}

// writeStartupHookConfig writes a user-level config that provisions and runs one
// startup hook, resolving its source next to the config file. The source file
// exists so provisioning succeeds and the boot-time hook runs.
func writeStartupHookConfig(t *testing.T) {
	t.Helper()
	userConfigDir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, userConfigDir, "hello.sh", "#!/bin/sh\necho hello\n")
	testutil.WriteFile(t, userConfigDir, "config.yaml",
		"home:\n  .hello.sh:\n    source: hello.sh\n    hook: startup\n")
}

// TestRunDryRunExperimentalAgents verifies that `run --dry-run --agent <name>`
// resolves every experimental profile, prints the pinned agent version and the
// experimental notice, and starts no VM.
func TestRunDryRunExperimentalAgents(t *testing.T) {
	for _, name := range agent.Names() {
		a, _ := agent.Lookup(name)
		if !a.Experimental() {
			continue
		}
		t.Run(name, func(t *testing.T) {
			initTestProjectDir(t)

			mock := &msbtest.MockMsbClient{}
			root, ui := setupRunMocks(t, mock, &msbtest.MockSandbox{},
				"run", "--dry-run", "--agent", name, "--agent-version", "1.2.3")
			setupAbsentImagePreviewMocks(t, mock)

			if err := root.Execute(); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			var pinnedVersion, experimental bool
			for _, line := range ui.InfoCalls {
				trimmed := strings.TrimSpace(line)
				if trimmed == "dry-run: agent version 1.2.3" {
					pinnedVersion = true
				}
				if strings.Contains(trimmed, "experimental") {
					experimental = true
				}
			}
			if !pinnedVersion {
				t.Errorf("expected the pinned %s version line; got: %v", name, ui.InfoCalls)
			}
			if !experimental {
				t.Errorf("expected an experimental notice for %s; got: %v", name, ui.InfoCalls)
			}
			if len(mock.CreatedSandboxCalls) != 0 {
				t.Errorf("--dry-run created %d sandbox(es), want 0", len(mock.CreatedSandboxCalls))
			}
		})
	}
}

// TestRunDaemonlessAgentsRejectDaemonOnlyFlags verifies that every profile
// without a daemon rejects --worktree and --serve-only.
func TestRunDaemonlessAgentsRejectDaemonOnlyFlags(t *testing.T) {
	for _, name := range agent.Names() {
		a, _ := agent.Lookup(name)
		if _, ok := agent.AsDaemonProvider(a); ok {
			continue
		}
		for _, flagArgs := range [][]string{{"--worktree", "feat"}, {"--serve-only"}} {
			t.Run(name+"/"+flagArgs[0], func(t *testing.T) {
				initTestProjectDir(t)
				args := append([]string{"run", "--dry-run", "--agent", name}, flagArgs...)
				root, _ := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, args...)
				err := root.Execute()
				want := `not supported by agent "` + name + `"`
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("err = %v, want %q", err, want)
				}
			})
		}
	}
}

// TestRunRejectsSubSecondMaxLifetimeAtLoad pins that an invalid max-lifetime is
// rejected when the launcher loads its config, before any VM work.
func TestRunRejectsSubSecondMaxLifetimeAtLoad(t *testing.T) {
	initTestProjectDir(t)
	root, _ := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, "run", "--dry-run-vm")
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{"max-lifetime": "500ms"})

	err := root.Execute()
	if err == nil || !strings.Contains(err.Error(), "max-lifetime") {
		t.Fatalf("run with max-lifetime 500ms: err = %v, want a load error naming max-lifetime", err)
	}
}

// TestRunDryRunVMReportsMaxLifetimeFromConfig pins that a configured
// max-lifetime reaches the --dry-run-vm preview's report.
func TestRunDryRunVMReportsMaxLifetimeFromConfig(t *testing.T) {
	initTestProjectDir(t)
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, "run", "--dry-run-vm")
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{"max-lifetime": "2h"})

	if err := root.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if joined := strings.Join(ui.InfoCalls, "\n"); !strings.Contains(joined, "dry-run: max lifetime 2h") {
		t.Errorf("info = %v, want a max-lifetime report", ui.InfoCalls)
	}
}

func TestResolveAgentRejectsRemovedOpencode(t *testing.T) {
	_, err := resolveAgent("opencode")
	if err == nil || !strings.Contains(err.Error(), `agent "opencode" was removed in 0.9.0; use "opencode2" instead`) {
		t.Fatalf("resolveAgent(opencode) = %v, want removed-profile error", err)
	}
}

// TestRunAndShellCarryRegisterMaintenance pins that both run and shell wire
// opts.RegisterMaintenance to the maintenance group's outliving registrar
// alongside opts.StartMaintenance, so prepare can register the post-session
// image rebuild before the group starts.
func TestRunAndShellCarryRegisterMaintenance(t *testing.T) {
	for _, command := range []string{cmdRun, cmdShell} {
		t.Run(command, func(t *testing.T) {
			initTestProjectDir(t)
			ui := newNoticingUI()

			originalRegister := registerRunMaintenance
			registerRunMaintenance = func(*maintenance.Group, *cobra.Command, options.Mode, options.RunOptions) {}
			t.Cleanup(func() { registerRunMaintenance = originalRegister })

			taskCancelled := make(chan struct{})
			stubSession := func(ctx context.Context, opts options.RunOptions, _ options.Mode, _ session.UI) error {
				if opts.StartMaintenance == nil {
					t.Error("opts.StartMaintenance is nil, want group.Start")
				}
				if opts.RegisterMaintenance == nil {
					t.Fatal("opts.RegisterMaintenance is nil, want group.RegisterOutliving")
				}
				opts.RegisterMaintenance("image rebuild", func(taskCtx context.Context, _ termio.Reporter) error {
					<-taskCtx.Done()
					close(taskCancelled)
					return taskCtx.Err()
				})
				if opts.StartMaintenance != nil {
					opts.StartMaintenance(ctx)
				}
				return nil
			}

			originalSessionRun := sessionRun
			originalSessionShell := sessionShell
			t.Cleanup(func() {
				sessionRun = originalSessionRun
				sessionShell = originalSessionShell
			})
			if command == cmdRun {
				sessionRun = stubSession
			} else {
				sessionShell = stubSession
			}

			drainCtx, cancelDrain := context.WithCancel(context.Background())
			t.Cleanup(cancelDrain)
			originalNotify := notifyMaintenanceContext
			notifyMaintenanceContext = func(context.Context, ...os.Signal) (context.Context, context.CancelFunc) {
				return drainCtx, cancelDrain
			}
			t.Cleanup(func() { notifyMaintenanceContext = originalNotify })

			mock := &msbtest.MockMsbClient{}
			root := setupRunMocksWithUI(t, ui, mock, &msbtest.MockSandbox{}, command)
			result := make(chan error, 1)
			go func() {
				result <- root.Execute()
			}()

			select {
			case <-ui.notice:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for the still-running notice")
			}
			cancelDrain()
			select {
			case err := <-result:
				if err != nil {
					t.Fatalf("Execute: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("command did not return after the drain context was cancelled")
			}
			select {
			case <-taskCancelled:
			case <-time.After(time.Second):
				t.Fatal("cancelling the drain context did not cancel the registered task")
			}
		})
	}
}

// TestDryRunReportsInterceptionOffWithSecrets pins that a preview ends in the
// refusal a real run would end in, naming the agent's setting and the secret,
// and that the variable it names for one run lifts it.
func TestDryRunReportsInterceptionOffWithSecrets(t *testing.T) {
	for _, command := range []string{cmdRun, cmdShell} {
		t.Run(command, func(t *testing.T) {
			initTestProjectDir(t)
			testutil.UnsetEnv(t, "AGENTS_SANDBOX_NETWORK_INTERCEPT_TLS")
			preview := func() error {
				root, _ := setupRunMocks(
					t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, command, "--agent", "codex", "--dry-run",
				)
				dir := configpaths.Get().UserSlugConfigDir(effectiveConfigSlugForTest(t, mustIdentity(t, ".")))
				testutil.WriteFile(t, dir, "config.yaml", "agents:\n  codex:\n    network:\n      intercept-tls: off\n")
				testutil.WriteFile(
					t,
					dir,
					"env.secret.yaml",
					"API_KEY: {value: sk-never-shown, host: api.example.com}\n",
				)
				return root.Execute()
			}

			err := preview()
			require.ErrorIs(t, err, network.ErrInterceptOffWithSecrets)
			require.ErrorContains(t, err, "agents.codex.network.intercept-tls in ")
			require.ErrorContains(t, err, "API_KEY from ")
			require.NotContains(t, err.Error(), "sk-never-shown")

			t.Setenv("AGENTS_SANDBOX_NETWORK_INTERCEPT_TLS", "auto")
			require.NoError(t, preview())
		})
	}
}
