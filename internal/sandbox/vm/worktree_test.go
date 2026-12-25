package vm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper"
	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper/guesthelpertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// execRequestRecordingSandbox delegates to a MockSandbox while capturing the
// ExecRequest bodies so tests can assert request stdin bytes.
type execRequestRecordingSandbox struct {
	*msbtest.MockSandbox

	requests []msb.ExecRequest
}

func (s *execRequestRecordingSandbox) Exec(
	ctx context.Context, command string, args []string, req msb.ExecRequest,
) (msb.ShellResult, error) {
	s.requests = append(s.requests, req)
	return s.MockSandbox.Exec(ctx, command, args, req)
}

// TestValidateWorktreeBase pins that a base must resolve to a commit in the
// local checkout (no fetch is performed), and that a check that cannot run
// keeps its cause.
func TestValidateWorktreeBase(t *testing.T) {
	original := resolveWorktreeBase
	t.Cleanup(func() { resolveWorktreeBase = original })

	resolveWorktreeBase = func(string) error { return nil }
	if err := validateWorktreeBase("main"); err != nil {
		t.Errorf("resolvable base: %v", err)
	}

	resolveWorktreeBase = func(string) error { return git.ErrRevisionNotFound }
	if err := validateWorktreeBase("nope"); err == nil ||
		!strings.Contains(err.Error(), `base "nope" does not resolve locally`) {
		t.Errorf("unresolvable base error = %v, want it refused", err)
	}

	checkFailed := errors.New("check failed")
	resolveWorktreeBase = func(string) error { return checkFailed }
	err := validateWorktreeBase("main")
	if !errors.Is(err, checkFailed) {
		t.Errorf("failed check error = %v, want it to wrap %v", err, checkFailed)
	}
}

// TestResolveWorktreeBaseResolvesInTheWorkingDirectory pins the production
// resolver: it resolves against the working directory's repository, never
// fetching, and reports an unknown ref as not found.
func TestResolveWorktreeBaseResolvesInTheWorkingDirectory(t *testing.T) {
	original := resolveWorktreeBase
	t.Chdir(testutil.InitRepo(t))

	if err := original("main"); err != nil {
		t.Fatalf("resolve the repository's main branch: %v", err)
	}
	if err := original("does-not-exist"); !errors.Is(err, git.ErrRevisionNotFound) {
		t.Errorf("unknown ref error = %v, want %v", err, git.ErrRevisionNotFound)
	}
}

// TestResolveWorktreeBaseReportsAnUnreadableWorkingDirectory pins that a
// working directory that cannot be read aborts the check with its cause instead
// of resolving against a wrong directory.
func TestResolveWorktreeBaseReportsAnUnreadableWorkingDirectory(t *testing.T) {
	original := resolveWorktreeBase
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("remove the working directory: %v", err)
	}

	if err := original("main"); err == nil {
		t.Fatal("expected a removed working directory to fail the check")
	}
}

// TestFindWorktreeDir pins that a worktree is found by its directory's base
// name, the first match winning, and that no match reports not found.
func TestFindWorktreeDir(t *testing.T) {
	const root = "/home/dev/.local/share/opencode/worktree/abc/"
	cases := []struct {
		name    string
		dirs    []string
		want    string
		wantHit bool
	}{
		{
			name:    "later entry matches",
			dirs:    []string{root + "review-test", root + "bugfix"},
			want:    root + "bugfix",
			wantHit: true,
		},
		{
			name:    "first match wins",
			dirs:    []string{root + "bugfix", "/other/bugfix"},
			want:    root + "bugfix",
			wantHit: true,
		},
		{name: "no match", dirs: []string{root + "other-topic"}},
		{name: "a name containing the slug is no match", dirs: []string{root + "bugfix-2"}},
		{name: "empty list"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, ok := findWorktreeDir(tc.dirs, "bugfix")
			if dir != tc.want || ok != tc.wantHit {
				t.Errorf("findWorktreeDir = %q, %v; want %q, %v", dir, ok, tc.want, tc.wantHit)
			}
		})
	}
}

// TestWorktreeDetachedNoteEmptyForBranchReporter pins that a reporter whose
// daemon keeps a branch is silent: the note is only for a detached HEAD.
func TestWorktreeDetachedNoteEmptyForBranchReporter(t *testing.T) {
	if note := worktreeDetachedNote(agent.Resolve(branchWorktreeAgent{})); note != "" {
		t.Errorf("worktreeDetachedNote = %q, want empty for a branch-keeping reporter", note)
	}
}

// TestResolveTargetStopsAtTheFailingStep pins that each step of resolving a
// worktree (resolving the daemon project, listing its worktrees, validating the
// base, creating the worktree) fails the resolution with its cause and runs no
// later step. In particular a failed or unparsable list is never read as "no
// worktrees", which would abandon an existing worktree for a new
// server-suffixed one and hide a daemon route or field rename.
func TestResolveTargetStopsAtTheFailingStep(t *testing.T) {
	cause := errors.New("step failed")
	ok := func(stdout string) msb.ShellResult { return guesthelpertest.IncludedResponse(http.StatusOK, stdout) }
	cases := []struct {
		name       string
		agent      *recordingWorktreeAgent
		base       string
		outputs    map[string]msb.ShellResult
		failing    string // the step whose helper Exec fails with cause
		baseErr    error
		wantErr    error
		wantText   []string
		wantNoText string
		wantNot    []string // steps that must not run
	}{
		{
			name:     "resolve exec failure",
			failing:  "resolve",
			wantText: []string{`resolve project for "/workspace"`},
			wantNot:  []string{"list", "create"},
		},
		{
			name: "resolve exits non-zero",
			outputs: map[string]msb.ShellResult{
				"resolve": msbtest.NewTestResult(false, guest.ExitFailure, "", "boom", nil),
			},
			wantErr: guesthelper.ErrFailed,
			wantText: []string{
				`resolve project for "/workspace" failed: guest helper failed (exit code 1): boom`,
			},
			wantNot: []string{"list", "create"},
		},
		{
			name:     "unparsable project",
			agent:    &recordingWorktreeAgent{badProject: true},
			wantText: []string{`resolve project for "/workspace" returned an unexpected payload`},
			wantNot:  []string{"list", "create"},
		},
		{
			name:     "list exec failure",
			failing:  "list",
			wantText: []string{`list worktrees for "feat-x"`},
			wantNot:  []string{"create"},
		},
		{
			name: "list rejected",
			outputs: map[string]msb.ShellResult{
				"list": guesthelpertest.IncludedResponse(http.StatusServiceUnavailable, `{"message":"loading"}`),
			},
			wantText: []string{`list worktrees for "feat-x" failed: HTTP 503: loading`},
			wantNot:  []string{"create"},
		},
		{
			name:     "unparsable list",
			agent:    &recordingWorktreeAgent{badList: true},
			wantText: []string{`list worktrees for "feat-x" returned an unexpected payload`},
			wantNot:  []string{"create"},
		},
		{
			name:     "base cannot be checked",
			base:     "develop",
			baseErr:  cause,
			wantText: []string{`worktree "feat-x"`},
			wantNot:  []string{"create"},
		},
		{
			name:     "create exec failure",
			failing:  "create",
			wantText: []string{`create worktree "feat-x"`},
		},
		{
			name: "create exits non-zero",
			outputs: map[string]msb.ShellResult{
				"create": msbtest.NewTestResult(false, guest.ExitTimeout, "", "deadline exceeded", nil),
			},
			wantErr: guesthelper.ErrTimeout,
			wantText: []string{
				`create worktree "feat-x" failed: guest helper timed out (exit code 4): deadline exceeded`,
				"(the daemon may still have created it)",
			},
		},
		{
			name: "create loses the connection",
			outputs: map[string]msb.ShellResult{
				"create": msbtest.NewTestResult(false, guest.ExitFailure, "", "request failed", nil),
			},
			wantErr: guesthelper.ErrFailed,
			wantText: []string{
				`create worktree "feat-x" failed: guest helper failed (exit code 1): request failed (the daemon may still have created it)`,
			},
		},
		{
			name: "create answered unreadably",
			outputs: map[string]msb.ShellResult{
				"create": rawResponse("HTTP/1.1 200 OK\r\nContent-Length: 9\r\n\r\n{}"),
			},
			wantErr: errUnreadableResponse,
			wantText: []string{
				`create worktree "feat-x" failed: unreadable HTTP response from the daemon (the daemon may still have created it)`,
			},
		},
		{
			name: "create rejected",
			outputs: map[string]msb.ShellResult{
				"create": guesthelpertest.IncludedResponse(
					http.StatusBadRequest, `{"message":"fatal: invalid reference: HEAD"}`,
				),
			},
			wantText:   []string{`create worktree "feat-x" failed: HTTP 400: fatal: invalid reference: HEAD`},
			wantNoText: "may still have created it",
		},
		{
			name: "create fails in the helper",
			outputs: map[string]msb.ShellResult{
				"create": msbtest.NewTestResult(false, guest.ExitConnect, "", "refused", nil),
			},
			wantErr:    guesthelper.ErrConnect,
			wantText:   []string{`create worktree "feat-x" failed: guest helper connect failed`},
			wantNoText: "may still have created it",
		},
		{
			name:     "unparsable create response",
			agent:    &recordingWorktreeAgent{badDir: true},
			wantText: []string{`parse worktree response for "feat-x"`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			outputs := map[string]msb.ShellResult{}
			for step, result := range map[string]msb.ShellResult{
				"resolve": ok(`{}`),
				"list":    ok(`[]`),
				"create":  ok(`{}`),
			} {
				outputs[guesthelpertest.ExecKey(recordingRequestFor(step))] = result
			}
			for step, result := range tc.outputs {
				outputs[guesthelpertest.ExecKey(recordingRequestFor(step))] = result
			}
			calls := &[]string{}
			mock := &msbtest.MockSandbox{
				ExecOut:   outputs,
				ExecCalls: calls,
				FSValue_:  msbtest.NewTestFS(map[string][]byte{guest.HelperPath: []byte("helper")}),
			}
			original := resolveWorktreeBase
			t.Cleanup(func() { resolveWorktreeBase = original })
			resolveWorktreeBase = func(string) error { return tc.baseErr }
			var sb msb.Sandbox = mock
			if tc.failing != "" {
				sb = failingCommandSandbox{
					MockSandbox: mock,
					command:     guesthelpertest.ExecKey(recordingRequestFor(tc.failing)),
					err:         cause,
				}
			}
			a := tc.agent
			if a == nil {
				a = &recordingWorktreeAgent{}
			}

			_, err := ResolveTarget(context.Background(), agent.Resolve(a), sb,
				options.WorktreeSpec{Name: "feat-x", Base: tc.base}, mounts.WorkspaceMountPath, &termiotest.Mock{})

			if err == nil {
				t.Fatal("ResolveTarget succeeded, want the step's failure")
			}
			if (tc.failing != "" || tc.baseErr != nil) && !errors.Is(err, cause) {
				t.Errorf("error = %v, want it to wrap %v", err, cause)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Errorf("error = %v, want errors.Is %v", err, tc.wantErr)
			}
			for _, want := range tc.wantText {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %v, want it to contain %q", err, want)
				}
			}
			if tc.wantNoText != "" && strings.Contains(err.Error(), tc.wantNoText) {
				t.Errorf("error = %v, want it without %q", err, tc.wantNoText)
			}
			for _, step := range tc.wantNot {
				if key := guesthelpertest.ExecKey(recordingRequestFor(step)); slices.Contains(*calls, key) {
					t.Errorf("ran %q after the failing step; calls: %v", step, *calls)
				}
			}
		})
	}
}

func TestIsRequestFailureDistinguishesARequestThatRanFromExecFailure(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "plain exec failure", err: errors.New("exec failed"), want: false},
		{name: "helper failed", err: guesthelper.ErrFailed, want: true},
		{name: "wrapped helper failed", err: fmt.Errorf("wrapped: %w", guesthelper.ErrFailed), want: true},
		{name: "helper connect", err: guesthelper.ErrConnect, want: true},
		{name: "daemon rejection", err: fmt.Errorf("wrapped: %w", daemonRejectionError{status: 400}), want: true},
		{name: "helper timeout", err: guesthelper.ErrTimeout, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isRequestFailure(tc.err); got != tc.want {
				t.Errorf("isRequestFailure(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestResolveTargetResolvesThenPassesProjectToProvider(t *testing.T) {
	ui := &termiotest.Mock{}
	a := &recordingWorktreeAgent{}
	sb := &msbtest.MockSandbox{ExecOut: map[string]msb.ShellResult{
		guesthelpertest.ExecKey(recordingResolveRequest): guesthelpertest.IncludedResponse(http.StatusOK, `{}`),
		guesthelpertest.ExecKey(recordingListRequest):    guesthelpertest.IncludedResponse(http.StatusOK, `[]`),
		guesthelpertest.ExecKey(recordingCreateRequest): guesthelpertest.IncludedResponse(
			http.StatusOK,
			`{"directory":"/workspace/wt/feat-x"}`,
		),
	}}
	dir, err := ResolveTarget(
		context.Background(),
		agent.Resolve(a),
		sb,
		options.WorktreeSpec{Name: "feat-x"},
		mounts.WorkspaceMountPath,
		ui,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if dir != "/workspace/wt/feat-x" {
		t.Errorf("got dir %q, want /workspace/wt/feat-x", dir)
	}
	if a.resolveTarget != mounts.WorkspaceMountPath {
		t.Errorf("resolve target = %q, want %q", a.resolveTarget, mounts.WorkspaceMountPath)
	}
	if a.resolveCalls != 1 {
		t.Errorf("resolve called %d times, want exactly once (create must reuse the list's project)", a.resolveCalls)
	}
	want := agent.WorktreeProject{ID: "abc", Canonical: "/repo"}
	if a.listProject != want || a.createProject != want {
		t.Errorf("projects = list %+v, create %+v; want %+v", a.listProject, a.createProject, want)
	}
	if a.createSpec.Name != "feat-x" {
		t.Errorf("create spec = %+v, want Name feat-x", a.createSpec)
	}
}

func TestResolveTargetEmptySpecReturnsWorkspace(t *testing.T) {
	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{ExecCalls: &[]string{}}
	dir, err := ResolveTarget(
		context.Background(),
		opencodeResolved(t),
		sb,
		options.WorktreeSpec{},
		mounts.WorkspaceMountPath,
		ui,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if dir != "/workspace" {
		t.Errorf("expected /workspace, got %q", dir)
	}
	if len(*sb.ExecCalls) != 0 {
		t.Errorf("expected no helper calls for empty spec, got %v", *sb.ExecCalls)
	}
}

func TestResolveTargetNoDaemonProvider(t *testing.T) {
	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{ExecCalls: &[]string{}}
	dir, err := ResolveTarget(
		context.Background(),
		agent.Resolve(&fakeAgent{}),
		sb,
		options.WorktreeSpec{Name: "feat-x"},
		mounts.WorkspaceMountPath,
		ui,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if dir != "/workspace" {
		t.Errorf("expected /workspace for an agent without a DaemonProvider, got %q", dir)
	}
	if len(*sb.ExecCalls) != 0 {
		t.Errorf("expected no helper calls for an agent without a DaemonProvider, got %v", *sb.ExecCalls)
	}
}

func TestResolveTargetReusesExistingWorktree(t *testing.T) {
	ui := &termiotest.Mock{}
	provider := mustWorktreeProvider(t)
	sb := &msbtest.MockSandbox{
		ExecOut: map[string]msb.ShellResult{
			guesthelpertest.ExecKey(provider.WorktreeResolveRequest(mounts.WorkspaceMountPath)): worktreeResolveResult(),
			guesthelpertest.ExecKey(provider.WorktreeListRequest(testWorktreeProject)): guesthelpertest.IncludedResponse(
				http.StatusOK,
				`[{"directory":"/home/dev/.local/share/opencode/worktree/abc/bugfix-exit-zero"}]`,
			),
		},
		ExecCalls: &[]string{},
	}
	dir, err := ResolveTarget(
		context.Background(),
		opencodeResolved(t),
		sb,
		options.WorktreeSpec{Name: "bugfix-exit-zero"},
		mounts.WorkspaceMountPath,
		ui,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := "/home/dev/.local/share/opencode/worktree/abc/bugfix-exit-zero"; dir != want {
		t.Errorf("got dir %q, want %q", dir, want)
	}
	for _, call := range *sb.ExecCalls {
		if strings.Contains(call, "POST") {
			t.Errorf("expected reuse without create, but created a new worktree: %q", call)
		}
	}
}

func TestResolveTargetReuseWarnsIgnoredBase(t *testing.T) {
	ui := &termiotest.Mock{}
	provider := mustWorktreeProvider(t)
	sb := &msbtest.MockSandbox{
		ExecOut: map[string]msb.ShellResult{
			guesthelpertest.ExecKey(provider.WorktreeResolveRequest(mounts.WorkspaceMountPath)): worktreeResolveResult(),
			guesthelpertest.ExecKey(provider.WorktreeListRequest(testWorktreeProject)): guesthelpertest.IncludedResponse(
				http.StatusOK,
				`[{"directory":"/home/dev/.local/share/opencode/worktree/abc/foo"}]`,
			),
		},
		ExecCalls: &[]string{},
	}
	_, err := ResolveTarget(
		context.Background(),
		opencodeResolved(t),
		sb,
		options.WorktreeSpec{Name: "foo", Base: "main"},
		mounts.WorkspaceMountPath,
		ui,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	found := false
	for _, w := range ui.WarnCalls {
		if strings.Contains(w, "ignoring base") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected warning that base is ignored on reuse; got: %v", ui.WarnCalls)
	}
	for _, call := range *sb.ExecCalls {
		if strings.Contains(call, "POST") {
			t.Errorf("expected reuse without create, but created a new worktree: %q", call)
		}
	}
}

// TestResolveTargetReuseIgnoresUnresolvableBase pins the ordering constraint:
// the base is validated only on the create path, never on reuse. The resolver
// fails the test if it is consulted, so a call that succeeds proves validation
// did not run ahead of the reuse check.
func TestResolveTargetReuseIgnoresUnresolvableBase(t *testing.T) {
	original := resolveWorktreeBase
	t.Cleanup(func() { resolveWorktreeBase = original })
	resolveWorktreeBase = func(string) error {
		t.Error("reuse must not validate the base")
		return git.ErrRevisionNotFound
	}

	ui := &termiotest.Mock{}
	provider := mustWorktreeProvider(t)
	existing := "/home/dev/.local/share/opencode/worktree/abc/foo"
	sb := &msbtest.MockSandbox{
		ExecOut: map[string]msb.ShellResult{
			guesthelpertest.ExecKey(provider.WorktreeResolveRequest(mounts.WorkspaceMountPath)): worktreeResolveResult(),
			guesthelpertest.ExecKey(provider.WorktreeListRequest(testWorktreeProject)): guesthelpertest.IncludedResponse(
				http.StatusOK,
				`[{"directory":"`+existing+`"}]`,
			),
		},
		ExecCalls: &[]string{},
	}
	dir, err := ResolveTarget(
		context.Background(),
		opencodeResolved(t),
		sb,
		options.WorktreeSpec{Name: "foo", Base: "main"},
		mounts.WorkspaceMountPath,
		ui,
	)
	if err != nil {
		t.Fatalf("reuse must ignore an unresolvable base, got error: %v", err)
	}
	if dir != existing {
		t.Errorf("got dir %q, want reused worktree %q", dir, existing)
	}
	found := false
	for _, w := range ui.WarnCalls {
		if strings.Contains(w, "ignoring base") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected warning that base is ignored on reuse; got: %v", ui.WarnCalls)
	}
	for _, call := range *sb.ExecCalls {
		if strings.Contains(call, "POST") {
			t.Errorf("expected reuse without create, but created a new worktree: %q", call)
		}
	}
}

func TestResolveTargetCreatesWithoutBase(t *testing.T) {
	ui := &termiotest.Mock{}
	provider := mustWorktreeProvider(t)
	sb := &msbtest.MockSandbox{
		ExecOut: map[string]msb.ShellResult{
			guesthelpertest.ExecKey(provider.WorktreeResolveRequest(mounts.WorkspaceMountPath)): worktreeResolveResult(),
			guesthelpertest.ExecKey(provider.WorktreeListRequest(testWorktreeProject)): guesthelpertest.IncludedResponse(
				http.StatusOK,
				`[]`,
			),
			guesthelpertest.ExecKey(provider.WorktreeCreateRequest(agent.WorktreeSpec{Name: "feat-x"}, testWorktreeProject)): guesthelpertest.IncludedResponse(
				http.StatusOK,
				`{"directory":"/workspace/worktrees/feat-x"}`,
			),
		},
		ExecCalls: &[]string{},
	}
	dir, err := ResolveTarget(
		context.Background(),
		opencodeResolved(t),
		sb,
		options.WorktreeSpec{Name: "feat-x"},
		mounts.WorkspaceMountPath,
		ui,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := "/workspace/worktrees/feat-x"; dir != want {
		t.Errorf("got dir %q, want %q", dir, want)
	}
}

func TestResolveTargetCreatesWithBaseValidatesAndSendsStartCommand(t *testing.T) {
	original := resolveWorktreeBase
	t.Cleanup(func() { resolveWorktreeBase = original })
	var validated string
	resolveWorktreeBase = func(base string) error {
		validated = base
		return nil
	}

	ui := &termiotest.Mock{}
	provider := mustWorktreeProvider(t)
	createKey := guesthelpertest.ExecKey(
		provider.WorktreeCreateRequest(agent.WorktreeSpec{Name: "feat-x", Base: "main"}, testWorktreeProject),
	)
	sb := &execRequestRecordingSandbox{MockSandbox: &msbtest.MockSandbox{
		ExecOut: map[string]msb.ShellResult{
			guesthelpertest.ExecKey(provider.WorktreeResolveRequest(mounts.WorkspaceMountPath)): worktreeResolveResult(),
			guesthelpertest.ExecKey(provider.WorktreeListRequest(testWorktreeProject)): guesthelpertest.IncludedResponse(
				http.StatusOK,
				`[]`,
			),
			createKey: guesthelpertest.IncludedResponse(http.StatusOK, `{"directory":"/workspace/worktrees/feat-x"}`),
		},
	}}
	dir, err := ResolveTarget(
		context.Background(),
		opencodeResolved(t),
		sb,
		options.WorktreeSpec{Name: "feat-x", Base: "main"},
		mounts.WorkspaceMountPath,
		ui,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := "/workspace/worktrees/feat-x"; dir != want {
		t.Errorf("got dir %q, want %q", dir, want)
	}
	if validated != "main" {
		t.Errorf("validated base = %q, want %q", validated, "main")
	}
	found := slices.ContainsFunc(sb.requests, func(req msb.ExecRequest) bool {
		return strings.Contains(string(req.StdinBytes), `"branch":"main"`)
	})
	if !found {
		t.Errorf("expected create stdin body to carry the branch; got: %+v", sb.requests)
	}
}

func TestResolveTargetCreateFailsOnUnresolvableBase(t *testing.T) {
	original := resolveWorktreeBase
	t.Cleanup(func() { resolveWorktreeBase = original })
	resolveWorktreeBase = func(string) error { return git.ErrRevisionNotFound }

	ui := &termiotest.Mock{}
	provider := mustWorktreeProvider(t)
	createKey := guesthelpertest.ExecKey(
		provider.WorktreeCreateRequest(agent.WorktreeSpec{Name: "feat-x", Base: "nope"}, testWorktreeProject),
	)
	sb := &msbtest.MockSandbox{
		ExecOut: map[string]msb.ShellResult{
			guesthelpertest.ExecKey(provider.WorktreeResolveRequest(mounts.WorkspaceMountPath)): worktreeResolveResult(),
			guesthelpertest.ExecKey(provider.WorktreeListRequest(testWorktreeProject)): guesthelpertest.IncludedResponse(
				http.StatusOK,
				`[]`,
			),
			createKey: guesthelpertest.IncludedResponse(http.StatusOK, `{"directory":"/workspace/worktrees/feat-x"}`),
		},
		ExecCalls: &[]string{},
	}
	if _, err := ResolveTarget(
		context.Background(),
		opencodeResolved(t),
		sb,
		options.WorktreeSpec{Name: "feat-x", Base: "nope"},
		mounts.WorkspaceMountPath,
		ui,
	); err == nil {
		t.Error("expected error for unresolvable base")
	}
	for _, call := range *sb.ExecCalls {
		if strings.Contains(call, "POST") {
			t.Errorf("expected no create request for an unresolvable base: %q", call)
		}
	}
}

// TestResolveTargetCreateReportsWorktree pins that a fresh create is announced
// at the default-visible level, naming the worktree and its directory.
func TestResolveTargetCreateReportsWorktree(t *testing.T) {
	ui := &termiotest.Mock{}
	provider := mustWorktreeProvider(t)
	sb := &msbtest.MockSandbox{
		ExecOut: map[string]msb.ShellResult{
			guesthelpertest.ExecKey(provider.WorktreeResolveRequest(mounts.WorkspaceMountPath)): worktreeResolveResult(),
			guesthelpertest.ExecKey(provider.WorktreeListRequest(testWorktreeProject)): guesthelpertest.IncludedResponse(
				http.StatusOK,
				`[]`,
			),
			guesthelpertest.ExecKey(provider.WorktreeCreateRequest(agent.WorktreeSpec{Name: "feat-x"}, testWorktreeProject)): guesthelpertest.IncludedResponse(
				http.StatusOK,
				`{"directory":"/workspace/worktrees/feat-x"}`,
			),
		},
	}
	if _, err := ResolveTarget(
		context.Background(),
		opencodeResolved(t),
		sb,
		options.WorktreeSpec{Name: "feat-x"},
		mounts.WorkspaceMountPath,
		ui,
	); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !infoCallContains(ui.InfoCalls, "created worktree", "feat-x", "/workspace/worktrees/feat-x") {
		t.Errorf("expected a default-visible create message naming the directory; got: %v", ui.InfoCalls)
	}
	assertVerboseContains(t, ui.VerboseCalls, "checking for an existing worktree")
	assertVerboseContains(t, ui.VerboseCalls, "creating worktree")
}

// TestResolveTargetReuseReportsWorktree pins that reuse is announced at the
// default-visible level, naming the reused directory.
func TestResolveTargetReuseReportsWorktree(t *testing.T) {
	ui := &termiotest.Mock{}
	provider := mustWorktreeProvider(t)
	dir := "/home/dev/.local/share/opencode/worktree/abc/feat-x"
	sb := &msbtest.MockSandbox{
		ExecOut: map[string]msb.ShellResult{
			guesthelpertest.ExecKey(provider.WorktreeResolveRequest(mounts.WorkspaceMountPath)): worktreeResolveResult(),
			guesthelpertest.ExecKey(provider.WorktreeListRequest(testWorktreeProject)): guesthelpertest.IncludedResponse(
				http.StatusOK,
				`[{"directory":"`+dir+`"}]`,
			),
		},
	}
	if _, err := ResolveTarget(
		context.Background(),
		opencodeResolved(t),
		sb,
		options.WorktreeSpec{Name: "feat-x"},
		mounts.WorkspaceMountPath,
		ui,
	); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !infoCallContains(ui.InfoCalls, "reusing existing worktree", "feat-x", dir) {
		t.Errorf("expected a default-visible reuse message naming the directory; got: %v", ui.InfoCalls)
	}
}

// TestResolveTargetOpencode2ReportsDetachedHead pins that opencode2's detached
// HEAD (v2 never leaves a worktree on a branch) is surfaced with the recovery.
func TestResolveTargetOpencode2ReportsDetachedHead(t *testing.T) {
	ui := &termiotest.Mock{}
	a := opencode2Agent(t)
	provider := opencode2Provider(t)
	project := agent.WorktreeProject{ID: "abc", Canonical: "/repo"}
	sb := &msbtest.MockSandbox{
		ExecOut: map[string]msb.ShellResult{
			guesthelpertest.ExecKey(provider.WorktreeResolveRequest(mounts.WorkspaceMountPath)): guesthelpertest.IncludedResponse(
				http.StatusOK,
				`{"project":{"id":"abc","canonical":"/repo"}}`,
			),
			guesthelpertest.ExecKey(provider.WorktreeListRequest(project)): guesthelpertest.IncludedResponse(
				http.StatusOK,
				`[]`,
			),
			guesthelpertest.ExecKey(provider.WorktreeCreateRequest(agent.WorktreeSpec{Name: "feat-x"}, project)): guesthelpertest.IncludedResponse(
				http.StatusOK,
				`{"directory":"/home/dev/.local/share/opencode/worktree/abc/feat-x"}`,
			),
		},
	}
	if _, err := ResolveTarget(
		context.Background(),
		agent.Resolve(a),
		sb,
		options.WorktreeSpec{Name: "feat-x"},
		mounts.WorkspaceMountPath,
		ui,
	); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !infoCallContains(ui.InfoCalls, "detached HEAD", "git switch -c <branch>") {
		t.Errorf("expected the create message to flag the detached HEAD and recovery; got: %v", ui.InfoCalls)
	}
}

// TestResolveTargetOpencode2ReuseDoesNotClaimDetachedHead pins that the
// detached-HEAD note stays on the create path. A reused worktree's checkout
// state is unknown — the user may already have run `git switch -c <branch>`
// after the create-time note — so reuse must not restate the claim.
func TestResolveTargetOpencode2ReuseDoesNotClaimDetachedHead(t *testing.T) {
	ui := &termiotest.Mock{}
	a := opencode2Agent(t)
	provider := opencode2Provider(t)
	dir := "/home/dev/.local/share/opencode/worktree/abc/feat-x"
	project := agent.WorktreeProject{ID: "abc", Canonical: "/repo"}
	sb := &msbtest.MockSandbox{
		ExecOut: map[string]msb.ShellResult{
			guesthelpertest.ExecKey(provider.WorktreeResolveRequest(mounts.WorkspaceMountPath)): guesthelpertest.IncludedResponse(
				http.StatusOK,
				`{"project":{"id":"abc","canonical":"/repo"}}`,
			),
			guesthelpertest.ExecKey(provider.WorktreeListRequest(project)): guesthelpertest.IncludedResponse(
				http.StatusOK,
				`[{"directory":"`+dir+`"}]`,
			),
		},
		ExecCalls: &[]string{},
	}
	got, err := ResolveTarget(
		context.Background(),
		agent.Resolve(a),
		sb,
		options.WorktreeSpec{Name: "feat-x"},
		mounts.WorkspaceMountPath,
		ui,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != dir {
		t.Errorf("got dir %q, want the reused %q", got, dir)
	}
	if !infoCallContains(ui.InfoCalls, "reusing existing worktree", "feat-x", dir) {
		t.Errorf("expected a default-visible reuse message naming the directory; got: %v", ui.InfoCalls)
	}
	for _, msg := range append(append([]string{}, ui.InfoCalls...), ui.WarnCalls...) {
		if strings.Contains(msg, "detached") {
			t.Errorf("reuse must not claim a detached HEAD: %q", msg)
		}
	}
}

// TestResolveTargetWarnsHostGitSideEffectOnCreate pins that a fresh create
// warns that the daemon's worktree registration is visible in the host git dir
// (the bind-mounted checkout makes the daemon's `git worktree add` write a
// `worktrees/<name>` registration in the host's git dir — `.git` or a bare
// `<repo>.git` directory) and that a host `git worktree prune` would remove
// every guest worktree's registration at once, so it must not be run while any
// exists; reuse stays silent: a reused worktree registers nothing new.
func TestResolveTargetWarnsHostGitSideEffectOnCreate(t *testing.T) {
	provider := mustWorktreeProvider(t)
	create := guesthelpertest.ExecKey(
		provider.WorktreeCreateRequest(agent.WorktreeSpec{Name: "feat-x"}, testWorktreeProject),
	)
	existing := "/home/dev/.local/share/opencode/worktree/abc/feat-x"

	t.Run("create warns", func(t *testing.T) {
		ui := &termiotest.Mock{}
		sb := &msbtest.MockSandbox{ExecOut: map[string]msb.ShellResult{
			guesthelpertest.ExecKey(provider.WorktreeResolveRequest(mounts.WorkspaceMountPath)): worktreeResolveResult(),
			guesthelpertest.ExecKey(provider.WorktreeListRequest(testWorktreeProject)): guesthelpertest.IncludedResponse(
				http.StatusOK,
				`[]`,
			),
			create: guesthelpertest.IncludedResponse(http.StatusOK, `{"directory":"/workspace/worktrees/feat-x"}`),
		}}
		if _, err := ResolveTarget(
			context.Background(),
			opencodeResolved(t),
			sb,
			options.WorktreeSpec{Name: "feat-x"},
			mounts.WorkspaceMountPath,
			ui,
		); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !infoCallContains(
			ui.WarnCalls,
			"feat-x",
			"host",
			"git dir",
			"git worktree prune",
			"every guest worktree",
			"while any",
		) {
			t.Errorf(
				"expected a create warning naming the host git dir side effect and the every-worktree prune footgun; got: %v",
				ui.WarnCalls,
			)
		}
	})

	t.Run("reuse stays silent", func(t *testing.T) {
		ui := &termiotest.Mock{}
		sb := &msbtest.MockSandbox{ExecOut: map[string]msb.ShellResult{
			guesthelpertest.ExecKey(provider.WorktreeResolveRequest(mounts.WorkspaceMountPath)): worktreeResolveResult(),
			guesthelpertest.ExecKey(provider.WorktreeListRequest(testWorktreeProject)): guesthelpertest.IncludedResponse(
				http.StatusOK,
				`[{"directory":"`+existing+`"}]`,
			),
		}}
		if _, err := ResolveTarget(
			context.Background(),
			opencodeResolved(t),
			sb,
			options.WorktreeSpec{Name: "feat-x"},
			mounts.WorkspaceMountPath,
			ui,
		); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		for _, msg := range ui.WarnCalls {
			if strings.Contains(msg, "git dir") || strings.Contains(msg, "worktree prune") {
				t.Errorf("reuse must not restate the host git dir side effect: %q", msg)
			}
		}
	})
}

// TestResolveTargetWarnsOnRenamedWorktree pins that a daemon-returned directory
// whose base name differs from the requested name (the -2 auto-suffix) is
// surfaced, naming the directory actually used.
func TestResolveTargetWarnsOnRenamedWorktree(t *testing.T) {
	ui := &termiotest.Mock{}
	provider := mustWorktreeProvider(t)
	sb := &msbtest.MockSandbox{
		ExecOut: map[string]msb.ShellResult{
			guesthelpertest.ExecKey(provider.WorktreeResolveRequest(mounts.WorkspaceMountPath)): worktreeResolveResult(),
			guesthelpertest.ExecKey(provider.WorktreeListRequest(testWorktreeProject)): guesthelpertest.IncludedResponse(
				http.StatusOK,
				`[]`,
			),
			guesthelpertest.ExecKey(provider.WorktreeCreateRequest(agent.WorktreeSpec{Name: "feat-x"}, testWorktreeProject)): guesthelpertest.IncludedResponse(
				http.StatusOK,
				`{"directory":"/workspace/worktrees/feat-x-2"}`,
			),
		},
	}
	dir, err := ResolveTarget(
		context.Background(),
		opencodeResolved(t),
		sb,
		options.WorktreeSpec{Name: "feat-x"},
		mounts.WorkspaceMountPath,
		ui,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if dir != "/workspace/worktrees/feat-x-2" {
		t.Errorf("got dir %q, want the daemon-returned /workspace/worktrees/feat-x-2", dir)
	}
	if !infoCallContains(ui.WarnCalls, "feat-x", "/workspace/worktrees/feat-x-2") {
		t.Errorf("expected a warning naming the renamed directory; got: %v", ui.WarnCalls)
	}
}

// assertVerboseContains fails unless some verbose line contains want.
func assertVerboseContains(t *testing.T, calls []string, want string) {
	t.Helper()
	if !slices.ContainsFunc(calls, func(call string) bool { return strings.Contains(call, want) }) {
		t.Errorf("expected a verbose %q note; got %v", want, calls)
	}
}

var testWorktreeProject = agent.WorktreeProject{ID: "abc", Canonical: "/repo"}

const testWorktreeResolvePayload = `{"project":{"id":"abc","canonical":"/repo"}}`

func worktreeResolveResult() msb.ShellResult {
	return guesthelpertest.IncludedResponse(http.StatusOK, testWorktreeResolvePayload)
}

// mustWorktreeProvider returns the opencode profile's WorktreeProvider so tests
// can build the exact worktree commands the production path shells out with.
func mustWorktreeProvider(t *testing.T) agent.WorktreeProvider {
	t.Helper()
	provider, ok := agent.AsWorktreeProvider(opencodeAgent(t))
	if !ok {
		t.Fatal("opencode agent does not implement WorktreeProvider")
	}
	return provider
}

// opencode2Agent returns the opencode2 profile for tests exercising v2's
// agent-specific worktree behavior.
func opencode2Agent(t *testing.T) agent.Agent {
	t.Helper()
	a, ok := agent.Lookup("opencode2")
	if !ok {
		t.Fatal("opencode2 agent not registered")
	}
	return a
}

// infoCallContains reports whether any recorded info message contains every part.
func infoCallContains(calls []string, parts ...string) bool {
	for _, call := range calls {
		matched := true
		for _, part := range parts {
			if !strings.Contains(call, part) {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

// sequencedResolveSandbox answers every helper Exec with a fixed sequence of
// results, so a test can make a daemon transiently unready before it answers.
type sequencedResolveSandbox struct {
	msb.Sandbox

	results []msb.ShellResult
	calls   int
}

func (s *sequencedResolveSandbox) Exec(
	context.Context, string, []string, msb.ExecRequest,
) (msb.ShellResult, error) {
	s.calls++
	if len(s.results) == 0 {
		return msbtest.NewTestResult(false, 1, "", "unexpected helper call", nil), nil
	}
	if s.calls > len(s.results) {
		return s.results[len(s.results)-1], nil
	}
	return s.results[s.calls-1], nil
}

// opencode2Provider returns opencode2's worktree provider, whose resolve request
// talks to the v2 daemon.
func opencode2Provider(t *testing.T) agent.WorktreeProvider {
	t.Helper()
	provider, ok := agent.AsWorktreeProvider(opencode2Agent(t))
	if !ok {
		t.Fatal("opencode2 does not implement WorktreeProvider")
	}
	return provider
}

// noResolveRetryDelay removes the pause between resolve attempts, so a test
// exercising a retry does not spend its budget sleeping.
func noResolveRetryDelay(t *testing.T) {
	t.Helper()
	original := worktreeResolveRetryDelay
	worktreeResolveRetryDelay = 0
	t.Cleanup(func() { worktreeResolveRetryDelay = original })
}

// setResolveDeadline shortens the total resolve window, so a test does not wait
// out the production deadline.
func setResolveDeadline(t *testing.T, deadline time.Duration) {
	t.Helper()
	original := worktreeResolveDeadline
	worktreeResolveDeadline = deadline
	t.Cleanup(func() { worktreeResolveDeadline = original })
}

// TestResolveWorktreeProjectRetriesATransientDaemonAnswer pins that the resolve
// step rides out a daemon that is up but not yet serving: v2 answers 503 on
// /api/location while it is still loading the project, and one attempt would
// turn that into a failed launch.
func TestResolveWorktreeProjectRetriesATransientDaemonAnswer(t *testing.T) {
	noResolveRetryDelay(t)
	sb := &sequencedResolveSandbox{results: []msb.ShellResult{
		guesthelpertest.IncludedResponse(http.StatusServiceUnavailable, `{"message":"loading"}`),
		guesthelpertest.IncludedResponse(http.StatusOK, `{"project":{"id":"abc","canonical":"/repo"}}`),
	}}

	project, err := resolveWorktreeProject(
		context.Background(), sb, opencode2Provider(t), mounts.WorkspaceMountPath,
	)
	if err != nil {
		t.Fatalf("resolveWorktreeProject: %v", err)
	}
	if want := (agent.WorktreeProject{ID: "abc", Canonical: "/repo"}); project != want {
		t.Errorf("project = %+v, want %+v", project, want)
	}
	if sb.calls != 2 {
		t.Errorf("helper calls = %d, want 2 (one transient failure, one success)", sb.calls)
	}
}

// TestResolveWorktreeProjectStopsAtTheDeadline pins that an unready daemon
// cannot hang the launch: the wait for another attempt ends at the deadline and
// reports the last failure with the deadline cause.
func TestResolveWorktreeProjectStopsAtTheDeadline(t *testing.T) {
	setResolveDeadline(t, 200*time.Millisecond)
	original := worktreeResolveRetryDelay
	worktreeResolveRetryDelay = time.Hour
	t.Cleanup(func() { worktreeResolveRetryDelay = original })
	sb := &sequencedResolveSandbox{results: []msb.ShellResult{
		guesthelpertest.IncludedResponse(http.StatusServiceUnavailable, `{"message":"loading"}`),
	}}

	_, err := resolveWorktreeProject(
		context.Background(), sb, opencode2Provider(t), mounts.WorkspaceMountPath,
	)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want context.DeadlineExceeded", err)
	}
	if !strings.Contains(err.Error(), "503") {
		t.Errorf("error = %v, want the daemon's 503", err)
	}
	if sb.calls != 1 {
		t.Errorf("helper calls = %d, want 1 (the wait ends at the deadline)", sb.calls)
	}
}

// TestResolveWorktreeProjectRetryDelay pins the production pause between
// attempts.
func TestResolveWorktreeProjectRetryDelay(t *testing.T) {
	if worktreeResolveRetryDelay != 200*time.Millisecond {
		t.Errorf("worktreeResolveRetryDelay = %v, want 200ms", worktreeResolveRetryDelay)
	}
}

// TestResolveWorktreeProjectDeadline pins the production resolve window.
func TestResolveWorktreeProjectDeadline(t *testing.T) {
	if worktreeResolveDeadline != 15*time.Second {
		t.Errorf("worktreeResolveDeadline = %v, want 15s", worktreeResolveDeadline)
	}
}

// TestResolveCancellationError pins the error resolution stops with: a failure
// from an attempt already under way is kept alongside the cause, while a launch
// cancelled before the first attempt only names the target.
func TestResolveCancellationError(t *testing.T) {
	const target = mounts.WorkspaceMountPath
	daemonFailure := errors.New(
		`resolve project for "/workspace" failed: HTTP 503: loading`,
	)
	cases := []struct {
		name    string
		lastErr error
		want    []string
	}{
		{
			name: "no attempt ran",
			want: []string{`resolve project for "/workspace"`, "context deadline exceeded"},
		},
		{
			name:    "a retry was under way",
			lastErr: daemonFailure,
			want: []string{
				"failed: HTTP 503: loading",
				"context deadline exceeded",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := resolveCancellationError(target, tc.lastErr, context.DeadlineExceeded)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("error = %v, want it to wrap context.DeadlineExceeded", err)
			}
			if tc.lastErr != nil && !errors.Is(err, tc.lastErr) {
				t.Errorf("error = %v, want it to keep %v", err, tc.lastErr)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %v, want it to contain %q", err, want)
				}
			}
		})
	}
}

// blockingResolveSandbox answers the first resolve with a transient failure and
// then blocks on its attempt context, returning its error once the context is
// done, the way a hung request behaves.
type blockingResolveSandbox struct {
	*msbtest.MockSandbox

	first msb.ShellResult
	calls int
}

func (s *blockingResolveSandbox) Exec(
	ctx context.Context, _ string, _ []string, _ msb.ExecRequest,
) (msb.ShellResult, error) {
	s.calls++
	if s.calls == 1 {
		return s.first, nil
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

// TestResolveWorktreeProjectCancelsAHungAttempt pins that the deadline reaches
// the attempt in flight: the second resolve blocks until its context expires,
// and the failure keeps the earlier transient daemon message.
func TestResolveWorktreeProjectCancelsAHungAttempt(t *testing.T) {
	const deadline = 75 * time.Millisecond
	setResolveDeadline(t, deadline)
	retryDelay := worktreeResolveRetryDelay
	// A short pause keeps the second attempt inside the deadline window while
	// still exercising the wait between attempts.
	worktreeResolveRetryDelay = 10 * time.Millisecond
	t.Cleanup(func() { worktreeResolveRetryDelay = retryDelay })
	provider := opencode2Provider(t)
	sb := &blockingResolveSandbox{
		MockSandbox: &msbtest.MockSandbox{
			FSValue_: msbtest.NewTestFS(map[string][]byte{guest.HelperPath: []byte("helper")}),
		},
		first: guesthelpertest.IncludedResponse(http.StatusServiceUnavailable, `{"message":"loading"}`),
	}

	done := make(chan error, 1)
	go func() {
		_, err := resolveWorktreeProject(
			context.Background(), sb, provider, mounts.WorkspaceMountPath,
		)
		done <- err
	}()

	var err error
	select {
	case err = <-done:
	case <-time.After(2 * deadline):
		t.Fatalf("resolve did not return within %v after its %v deadline", 2*deadline, deadline)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want context.DeadlineExceeded", err)
	}
	if !strings.Contains(err.Error(), "503") {
		t.Errorf("error = %v, want it to keep the last daemon failure", err)
	}
	if sb.calls != 2 {
		t.Errorf("helper calls = %d, want 2 (one transient failure, one hung attempt)", sb.calls)
	}
}

// TestResolveWorktreeProjectWaitsBetweenAttempts pins that a transient failure
// is followed by the pause, not an immediate retry.
func TestResolveWorktreeProjectWaitsBetweenAttempts(t *testing.T) {
	original := worktreeResolveRetryDelay
	worktreeResolveRetryDelay = 10 * time.Millisecond
	t.Cleanup(func() { worktreeResolveRetryDelay = original })
	sb := &sequencedResolveSandbox{results: []msb.ShellResult{
		guesthelpertest.IncludedResponse(http.StatusServiceUnavailable, `{"message":"loading"}`),
		guesthelpertest.IncludedResponse(http.StatusOK, `{"project":{"id":"abc","canonical":"/repo"}}`),
	}}

	start := time.Now()
	_, err := resolveWorktreeProject(
		context.Background(), sb, opencode2Provider(t), mounts.WorkspaceMountPath,
	)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("resolveWorktreeProject: %v", err)
	}
	if sb.calls != 2 {
		t.Errorf("helper calls = %d, want 2 (one transient failure, one success)", sb.calls)
	}
	if elapsed < 5*time.Millisecond {
		t.Errorf("resolve took %v, want at least 5ms (the pause between attempts)", elapsed)
	}
}

// TestResolveWorktreeProjectRetriesEveryTransientHelperError pins that each
// typed helper failure for "not ready yet" is retried: connect (exit 3) and
// timeout (exit 4).
func TestResolveWorktreeProjectRetriesEveryTransientHelperError(t *testing.T) {
	noResolveRetryDelay(t)
	for _, tc := range []struct {
		name string
		code int
	}{
		{name: "connect", code: guest.ExitConnect},
		{name: "timeout", code: guest.ExitTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sb := &sequencedResolveSandbox{results: []msb.ShellResult{
				msbtest.NewTestResult(false, tc.code, "", "daemon not ready", nil),
				guesthelpertest.IncludedResponse(http.StatusOK, `{"project":{"id":"abc","canonical":"/repo"}}`),
			}}

			project, err := resolveWorktreeProject(
				context.Background(), sb, opencode2Provider(t), mounts.WorkspaceMountPath,
			)
			if err != nil {
				t.Fatalf("resolveWorktreeProject: %v", err)
			}
			if want := (agent.WorktreeProject{ID: "abc", Canonical: "/repo"}); project != want {
				t.Errorf("project = %+v, want %+v", project, want)
			}
			if sb.calls != 2 {
				t.Errorf("helper calls = %d, want 2 (one transient failure, one success)", sb.calls)
			}
		})
	}
}

// TestAttemptWorktreeProjectResolveKeepsTheRejectionReason pins that a rejection
// is transient and carries the daemon's own message.
func TestAttemptWorktreeProjectResolveKeepsTheRejectionReason(t *testing.T) {
	provider := opencode2Provider(t)
	sb := &sequencedResolveSandbox{results: []msb.ShellResult{
		guesthelpertest.IncludedResponse(http.StatusServiceUnavailable, `{"message":"loading"}`),
	}}
	_, err := attemptWorktreeProjectResolve(context.Background(), sb, provider,
		provider.WorktreeResolveRequest(mounts.WorkspaceMountPath), mounts.WorkspaceMountPath)
	if _, transient := errors.AsType[transientResolveError](err); !transient {
		t.Errorf("error = %v, want it transient", err)
	}
	if want := `resolve project for "/workspace" failed: HTTP 503: loading`; err == nil || err.Error() != want {
		t.Errorf("error = %v, want %q", err, want)
	}
}

// TestAttemptWorktreeProjectResolveClassifiesHelperErrors pins that the
// sentinel helper failures mark an attempt transient while a helper failure
// such as exit 1 stays permanent, with the sanitized helper message kept.
func TestAttemptWorktreeProjectResolveClassifiesHelperErrors(t *testing.T) {
	provider := opencode2Provider(t)
	request := provider.WorktreeResolveRequest(mounts.WorkspaceMountPath)
	cases := []struct {
		name          string
		exitCode      int
		stderr        string
		wantSentinel  error
		wantTransient bool
	}{
		{
			name:          "connect",
			exitCode:      guest.ExitConnect,
			stderr:        "connection refused",
			wantSentinel:  guesthelper.ErrConnect,
			wantTransient: true,
		},
		{
			name:          "timeout",
			exitCode:      guest.ExitTimeout,
			stderr:        "deadline exceeded",
			wantSentinel:  guesthelper.ErrTimeout,
			wantTransient: true,
		},
		{
			name:          "permanent failure",
			exitCode:      guest.ExitFailure,
			stderr:        "invalid input",
			wantSentinel:  guesthelper.ErrFailed,
			wantTransient: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sb := &sequencedResolveSandbox{results: []msb.ShellResult{
				msbtest.NewTestResult(false, tc.exitCode, "", tc.stderr, nil),
			}}
			_, err := attemptWorktreeProjectResolve(
				context.Background(), sb, provider, request, mounts.WorkspaceMountPath,
			)
			if !errors.Is(err, tc.wantSentinel) {
				t.Fatalf("error = %v, want errors.Is %v", err, tc.wantSentinel)
			}
			if !strings.Contains(err.Error(), tc.stderr) {
				t.Errorf("error = %v, want the helper message %q", err, tc.stderr)
			}
			_, transient := errors.AsType[transientResolveError](err)
			if transient != tc.wantTransient {
				t.Errorf("transient = %v, want %v (error: %v)", transient, tc.wantTransient, err)
			}
		})
	}
}

// TestResolveWorktreeProjectReportsAnAlreadyCancelledContext pins that a launch
// cancelled before the first attempt shells out for nothing and reports the
// cancellation against the target.
func TestResolveWorktreeProjectReportsAnAlreadyCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sb := &sequencedResolveSandbox{}

	_, err := resolveWorktreeProject(ctx, sb, opencode2Provider(t), mounts.WorkspaceMountPath)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
	if !strings.Contains(err.Error(), `resolve project for "/workspace"`) {
		t.Errorf("error = %v, want it to name the target", err)
	}
	if sb.calls != 0 {
		t.Errorf("helper calls = %d, want 0 (no attempt once the context is done)", sb.calls)
	}
}

// cancelOnResolveSandbox answers the resolve request with a transient failure
// and cancels its context from inside the helper Exec call, so the retry loop
// reaches its wait only after the cancellation.
type cancelOnResolveSandbox struct {
	msb.Sandbox

	result msb.ShellResult
	cancel context.CancelFunc
	calls  int
}

func (s *cancelOnResolveSandbox) Exec(
	context.Context, string, []string, msb.ExecRequest,
) (msb.ShellResult, error) {
	s.calls++
	s.cancel()
	return s.result, nil
}

// TestResolveWorktreeProjectReportsCancellationWhileWaiting pins that a launch
// cancelled between attempts is reported immediately, not after the retry pause,
// while keeping the daemon failure that made it retry.
func TestResolveWorktreeProjectReportsCancellationWhileWaiting(t *testing.T) {
	original := worktreeResolveRetryDelay
	worktreeResolveRetryDelay = 2 * time.Second
	t.Cleanup(func() { worktreeResolveRetryDelay = original })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sb := &cancelOnResolveSandbox{
		result: guesthelpertest.IncludedResponse(http.StatusServiceUnavailable, `{"message":"loading"}`),
		cancel: cancel,
	}

	start := time.Now()
	_, err := resolveWorktreeProject(ctx, sb, opencode2Provider(t), mounts.WorkspaceMountPath)
	elapsed := time.Since(start)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
	if !strings.Contains(err.Error(), "503") {
		t.Errorf("error = %v, want it to keep the daemon failure", err)
	}
	if sb.calls != 1 {
		t.Errorf("helper calls = %d, want 1 (no attempt after cancellation)", sb.calls)
	}
	if elapsed > 500*time.Millisecond {
		t.Errorf("resolve took %v, want it to stop before the %v retry pause", elapsed, worktreeResolveRetryDelay)
	}
}

// TestResolveWorktreeProjectDoesNotRetryAPermanentFailure pins that a failure
// the daemon will keep returning is reported at once, so a real error is not
// hidden behind a retry budget.
func TestResolveWorktreeProjectDoesNotRetryAPermanentFailure(t *testing.T) {
	noResolveRetryDelay(t)
	sb := &sequencedResolveSandbox{results: []msb.ShellResult{
		msbtest.NewTestResult(false, guest.ExitFailure, "", "invalid input", nil),
	}}

	_, err := resolveWorktreeProject(
		context.Background(), sb, opencode2Provider(t), mounts.WorkspaceMountPath,
	)
	if err == nil || !strings.Contains(err.Error(), "invalid input") {
		t.Fatalf("resolveWorktreeProject = %v, want the permanent failure", err)
	}
	if sb.calls != 1 {
		t.Errorf("helper calls = %d, want 1 (a permanent failure is not retried)", sb.calls)
	}
}

// TestResolveWorktreeProjectSkipsAnAgentWithoutAResolveCommand pins that the v1
// path, which has no resolve route, never runs the helper.
type noResolveWorktreeProvider struct{ agent.WorktreeProvider }

func (noResolveWorktreeProvider) WorktreeResolveRequest(string) guest.HTTPRequest {
	return guest.HTTPRequest{}
}

func TestResolveWorktreeProjectSkipsAnAgentWithoutAResolveCommand(t *testing.T) {
	sb := &sequencedResolveSandbox{}

	project, err := resolveWorktreeProject(
		context.Background(), sb,
		noResolveWorktreeProvider{mustWorktreeProvider(t)},
		mounts.WorkspaceMountPath,
	)
	if err != nil {
		t.Fatalf("resolveWorktreeProject: %v", err)
	}
	if project != (agent.WorktreeProject{}) {
		t.Errorf("project = %+v, want the zero project", project)
	}
	if sb.calls != 0 {
		t.Errorf("helper calls = %d, want 0 (no resolve route)", sb.calls)
	}
}
