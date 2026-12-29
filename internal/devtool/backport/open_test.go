package backport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/git"
)

type gitStubCall struct {
	command string
	ctx     context.Context
}

type openGitStub struct {
	t               *testing.T
	outputs         map[string]string
	errors          map[string]error
	inputs          map[string]string
	handlers        map[string]func() (string, error)
	contextHandlers map[string]func(context.Context) (string, error)
	calls           []string
	contexts        []gitStubCall
	inputContexts   []context.Context
}

func newOpenGitStub(t *testing.T) *openGitStub {
	t.Helper()
	return &openGitStub{
		t:               t,
		outputs:         map[string]string{},
		errors:          map[string]error{},
		inputs:          map[string]string{},
		handlers:        map[string]func() (string, error){},
		contextHandlers: map[string]func(context.Context) (string, error){},
	}
}

func cleanOpenGitStub(t *testing.T) *openGitStub {
	t.Helper()
	stub := newOpenGitStub(t)
	stub.outputs["rev-parse --git-dir"] = ".git\n"
	stub.outputs["for-each-ref --format=%(refname) refs/heads/release/* refs/remotes/origin/release/*"] = "refs/heads/release/0.1\n"
	stub.outputs["log --no-merges --reverse --format=%H m7^1..m7"] = "c1\nc2\n"
	stub.outputs["fetch origin release/0.1"] = ""
	stub.outputs["log -p --no-merges origin/release/0.1"] = "branch-diff"
	stub.inputs["branch-diff"] = "landed sha\n"
	stub.outputs["show c1"] = "patch-c1"
	stub.outputs["show c2"] = "patch-c2"
	stub.inputs["patch-c1"] = "id1 sha\n"
	stub.inputs["patch-c2"] = "id2 sha\n"
	stub.outputs["checkout -b backport/7-0.1 origin/release/0.1"] = ""
	stub.outputs["cherry-pick -x c1"] = ""
	stub.outputs["cherry-pick -x c2"] = ""
	stub.outputs["log -1 --format=%s c1"] = "first"
	stub.outputs["log -1 --format=%s c2"] = "second"
	stub.outputs["push -u origin backport/7-0.1"] = ""
	return stub
}

func (s *openGitStub) install() {
	stubGitContext(s.t, func(ctx context.Context, _ string, args ...string) (string, error) {
		command := strings.Join(args, " ")
		s.calls = append(s.calls, command)
		s.contexts = append(s.contexts, gitStubCall{command: command, ctx: ctx})
		if handler, ok := s.contextHandlers[command]; ok {
			return handler(ctx)
		}
		if handler, ok := s.handlers[command]; ok {
			return handler()
		}
		if err, ok := s.errors[command]; ok {
			return "", err
		}
		if output, ok := s.outputs[command]; ok {
			return output, nil
		}
		s.t.Fatalf("unexpected git command: %s", command)
		return "", nil
	})
	stubGitInputContext(
		s.t,
		func(
			ctx context.Context,
			_ string,
			input string,
			args ...string,
		) (string, error) {
			s.inputContexts = append(s.inputContexts, ctx)
			if diff := cmp.Diff([]string{"patch-id", "--stable"}, args, cmpopts.EquateEmpty()); diff != "" {
				s.t.Fatalf("unexpected git input args: %v (-want +got):\n%s", args, diff)
			}
			if output, ok := s.inputs[input]; ok {
				return output, nil
			}
			s.t.Fatalf("unexpected git input: %q", input)
			return "", nil
		},
	)
}

func (s *openGitStub) called(command string) bool {
	return slices.Contains(s.calls, command)
}

type ghRecorder struct {
	calls     [][]string
	contexts  []context.Context
	view      string
	viewErr   error
	url       string
	createErr error
}

func (g *ghRecorder) install(t *testing.T) {
	t.Helper()
	stubGHContext(t, func(ctx context.Context, args []string) (string, error) {
		copied := append([]string(nil), args...)
		g.calls = append(g.calls, copied)
		g.contexts = append(g.contexts, ctx)
		call := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(call, "pr view "):
			return g.view, g.viewErr
		case strings.HasPrefix(call, "pr create "):
			if g.createErr != nil {
				return "", g.createErr
			}
			return g.url, nil
		}
		t.Fatalf("unexpected gh call: %s", call)
		return "", nil
	})
}

func openDefaults(t *testing.T) OpenOptions {
	t.Helper()
	return OpenOptions{Repo: t.TempDir(), BranchPrefix: "backport/"}
}

func TestRunOpenCleanAndBody(t *testing.T) {
	t.Run("not a repository", func(t *testing.T) {
		stub := newOpenGitStub(t)
		stub.errors["rev-parse --git-dir"] = &git.CommandError{Stderr: "fatal: not a repo", ExitCode: 128}
		stub.install()
		gh := &ghRecorder{}
		gh.install(t)
		options := openDefaults(t)
		repo := options.Repo
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), options, 7, &stdout, &stderr)
		if status != 1 {
			t.Fatalf("status = %d, want 1; stderr=%q", status, stderr.String())
		}
		if want := "open-backport-pr: not a git repository: " + repo + "\n"; stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
		if !stub.called("rev-parse --git-dir") {
			t.Fatalf("calls = %v, want rev-parse --git-dir", stub.calls)
		}
	})

	t.Run("unresolvable repository path", func(t *testing.T) {
		stub := newOpenGitStub(t)
		stub.install()
		gh := &ghRecorder{}
		gh.install(t)
		options := openDefaults(t)
		missing := filepath.Join(t.TempDir(), "missing")
		options.Repo = missing
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), options, 7, &stdout, &stderr)
		if status != 1 {
			t.Fatalf("status = %d, want 1; stderr=%q", status, stderr.String())
		}
		if want := "open-backport-pr: not a git repository: " + missing + "\n"; stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
		if len(stub.calls) != 0 || len(gh.calls) != 0 {
			t.Fatalf("git calls = %v, gh calls = %v, want none", stub.calls, gh.calls)
		}
	})

	t.Run("no release branch", func(t *testing.T) {
		stub := newOpenGitStub(t)
		stub.outputs["rev-parse --git-dir"] = ".git\n"
		stub.outputs["for-each-ref --format=%(refname) refs/heads/release/* refs/remotes/origin/release/*"] = ""
		stub.install()
		gh := &ghRecorder{}
		gh.install(t)
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), openDefaults(t), 7, &stdout, &stderr)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if want := "open-backport-pr: no release branch to port onto\n"; stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
	})

	for _, view := range []string{"", "null"} {
		t.Run("unknown PR "+fmt.Sprintf("%q", view), func(t *testing.T) {
			stub := newOpenGitStub(t)
			stub.outputs["rev-parse --git-dir"] = ".git\n"
			stub.outputs["for-each-ref --format=%(refname) refs/heads/release/* refs/remotes/origin/release/*"] = "refs/heads/release/0.1\n"
			stub.install()
			gh := &ghRecorder{view: view}
			gh.install(t)
			var stdout, stderr bytes.Buffer
			status := RunOpenContext(context.Background(), openDefaults(t), 7, &stdout, &stderr)
			if status != 1 {
				t.Fatalf("status = %d, want 1", status)
			}
			if !strings.Contains(stderr.String(), "PR #7 has no merge commit (unknown or unmerged)") {
				t.Fatalf("stderr = %q", stderr.String())
			}
		})
	}

	t.Run("release override skips latest branch lookup", func(t *testing.T) {
		stub := newOpenGitStub(t)
		stub.outputs["rev-parse --git-dir"] = ".git\n"
		stub.install()
		gh := &ghRecorder{view: ""}
		gh.install(t)
		options := openDefaults(t)
		options.ReleaseBranch = "release/2.3"
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), options, 7, &stdout, &stderr)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if stub.called("for-each-ref --format=%(refname) refs/heads/release/* refs/remotes/origin/release/*") {
			t.Fatal("release override still queried release refs")
		}
		if len(gh.calls) != 1 {
			t.Fatalf("gh calls = %v, want one view call", gh.calls)
		}
	})

	t.Run("no commits to port", func(t *testing.T) {
		stub := cleanOpenGitStub(t)
		stub.outputs["log --no-merges --reverse --format=%H m7^1..m7"] = ""
		stub.install()
		gh := &ghRecorder{view: "m7"}
		gh.install(t)
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), openDefaults(t), 7, &stdout, &stderr)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(stderr.String(), "PR #7 has no commits to port") {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("clean port with tracker", func(t *testing.T) {
		stub := cleanOpenGitStub(t)
		stub.install()
		gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
		gh.install(t)
		options := openDefaults(t)
		options.TrackerIssue = "42"
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), options, 7, &stdout, &stderr)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
		}
		if want := "open-backport-pr: https://github.com/o/r/pull/99\n"; stdout.String() != want {
			t.Fatalf("stdout = %q, want %q", stdout.String(), want)
		}
		if !stub.called("fetch origin release/0.1") ||
			!stub.called("checkout -b backport/7-0.1 origin/release/0.1") ||
			!stub.called("cherry-pick -x c1") || !stub.called("cherry-pick -x c2") ||
			!stub.called("push -u origin backport/7-0.1") {
			t.Errorf("missing expected git calls: %v", stub.calls)
		}
		if len(gh.calls) != 2 {
			t.Fatalf("gh calls = %v, want view + create", gh.calls)
		}
		create := gh.calls[1]
		wantArgs := []string{
			"pr", "create", "--base", "release/0.1", "--head", "backport/7-0.1",
			"--title", "Backport #7 to 0.1",
			"--body", "first\nsecond\nBackport of #7.\nPart of #42.",
		}
		if diff := cmp.Diff(wantArgs, create); diff != "" {
			t.Fatalf("gh create args = %v, want %v (-want +got):\n%s", create, wantArgs, diff)
		}
	})

	t.Run("clean port without tracker", func(t *testing.T) {
		stub := cleanOpenGitStub(t)
		stub.install()
		gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
		gh.install(t)
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), openDefaults(t), 7, &stdout, &stderr)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
		}
		body := gh.calls[1][len(gh.calls[1])-1]
		if want := "first\nsecond\nBackport of #7."; body != want {
			t.Fatalf("body = %q, want %q", body, want)
		}
		if strings.Contains(body, "Part of #") {
			t.Fatalf("body unexpectedly carried tracker reference: %q", body)
		}
	})
}

func TestRunOpenFailuresPropagate(t *testing.T) {
	t.Run("release branch lookup failure propagates", func(t *testing.T) {
		stub := newOpenGitStub(t)
		stub.outputs["rev-parse --git-dir"] = ".git\n"
		stub.errors["for-each-ref --format=%(refname) refs/heads/release/* refs/remotes/origin/release/*"] = &git.CommandError{
			Stderr:   "fatal: refs failed\n",
			ExitCode: 128,
		}
		stub.install()
		gh := &ghRecorder{}
		gh.install(t)
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), openDefaults(t), 7, &stdout, &stderr)
		if status != 128 {
			t.Fatalf("status = %d, want 128", status)
		}
		if !strings.Contains(stderr.String(), "fatal: refs failed") {
			t.Fatalf("stderr = %q", stderr.String())
		}
		if len(gh.calls) != 0 {
			t.Fatalf("gh calls = %v, want none", gh.calls)
		}
	})

	t.Run("gh create failure propagates", func(t *testing.T) {
		stub := cleanOpenGitStub(t)
		stub.install()
		gh := &ghRecorder{
			view:      "m7",
			createErr: &gh.CommandError{Stderr: "gh: create denied\n", ExitCode: 4},
		}
		gh.install(t)
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), openDefaults(t), 7, &stdout, &stderr)
		if status != 4 {
			t.Fatalf("status = %d, want 4", status)
		}
		if !strings.Contains(stderr.String(), "gh: create denied") {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("gh view failure propagates", func(t *testing.T) {
		stub := newOpenGitStub(t)
		stub.outputs["rev-parse --git-dir"] = ".git\n"
		stub.outputs["for-each-ref --format=%(refname) refs/heads/release/* refs/remotes/origin/release/*"] = "refs/heads/release/0.1\n"
		stub.install()
		gh := &ghRecorder{viewErr: &gh.CommandError{Stderr: "gh: auth failed\n", ExitCode: 4}}
		gh.install(t)
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), openDefaults(t), 7, &stdout, &stderr)
		if status != 4 {
			t.Fatalf("status = %d, want 4", status)
		}
		if !strings.Contains(stderr.String(), "gh: auth failed") {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("commit walk failure propagates", func(t *testing.T) {
		stub := cleanOpenGitStub(t)
		stub.errors["log --no-merges --reverse --format=%H m7^1..m7"] = &git.CommandError{
			Stderr:   "fatal: log failed\n",
			ExitCode: 128,
		}
		stub.install()
		gh := &ghRecorder{view: "m7"}
		gh.install(t)
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), openDefaults(t), 7, &stdout, &stderr)
		if status != 128 {
			t.Fatalf("status = %d, want 128", status)
		}
		if !strings.Contains(stderr.String(), "fatal: log failed") {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	errorCases := []struct {
		name    string
		command string
		stderr  string
	}{
		{name: "fetch failure", command: "fetch origin release/0.1", stderr: "fatal: fetch failed\n"},
		{
			name:    "branch patch-id failure",
			command: "log -p --no-merges origin/release/0.1",
			stderr:  "fatal: branch log failed\n",
		},
		{name: "source patch-id failure", command: "show c1", stderr: "fatal: show failed\n"},
		{
			name:    "checkout failure",
			command: "checkout -b backport/7-0.1 origin/release/0.1",
			stderr:  "fatal: checkout failed\n",
		},
		{name: "subject read failure", command: "log -1 --format=%s c1", stderr: "fatal: subject failed\n"},
		{name: "push failure", command: "push -u origin backport/7-0.1", stderr: "fatal: push failed\n"},
	}
	for _, test := range errorCases {
		t.Run(test.name, func(t *testing.T) {
			stub := cleanOpenGitStub(t)
			stub.errors[test.command] = &git.CommandError{Stderr: test.stderr, ExitCode: 128}
			stub.install()
			gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
			gh.install(t)
			var stdout, stderr bytes.Buffer
			status := RunOpenContext(context.Background(), openDefaults(t), 7, &stdout, &stderr)
			if status != 128 {
				t.Fatalf("status = %d, want 128", status)
			}
			if !strings.Contains(stderr.String(), strings.TrimSpace(test.stderr)) {
				t.Fatalf("stderr = %q, want %q", stderr.String(), test.stderr)
			}
		})
	}

	t.Run("conflict aborts without pushing", func(t *testing.T) {
		stub := cleanOpenGitStub(t)
		stub.errors["cherry-pick -x c1"] = &git.CommandError{
			Stderr:   "CONFLICT (content): Merge conflict\n",
			ExitCode: 1,
		}
		stub.outputs["cherry-pick --abort"] = ""
		stub.install()
		gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
		gh.install(t)
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), openDefaults(t), 7, &stdout, &stderr)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(stderr.String(), "conflicts; nothing was pushed") {
			t.Fatalf("stderr = %q", stderr.String())
		}
		if !stub.called("cherry-pick --abort") {
			t.Error("conflict did not abort cherry-pick")
		}
		if stub.called("push -u origin backport/7-0.1") {
			t.Error("conflict pushed the branch")
		}
		if len(gh.calls) != 1 {
			t.Errorf("gh calls = %v, want only view", gh.calls)
		}
	})

	t.Run("all picks empty cleanup failures propagate", func(t *testing.T) {
		for _, test := range []struct {
			name    string
			command string
		}{
			{name: "restore checkout", command: "checkout --quiet -"},
			{name: "delete branch", command: "branch -D backport/7-0.1"},
		} {
			t.Run(test.name, func(t *testing.T) {
				stub := cleanOpenGitStub(t)
				for _, command := range []string{"cherry-pick -x c1", "cherry-pick -x c2"} {
					stub.errors[command] = &git.CommandError{
						Stderr:   "The previous cherry-pick is now empty\n",
						ExitCode: 1,
					}
				}
				stub.outputs["cherry-pick --abort"] = ""
				stub.outputs["checkout --quiet -"] = ""
				stub.outputs["branch -D backport/7-0.1"] = ""
				stub.errors[test.command] = &git.CommandError{Stderr: "fatal: cleanup failed\n", ExitCode: 128}
				stub.install()
				gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
				gh.install(t)
				var stdout, stderr bytes.Buffer
				status := RunOpenContext(context.Background(), openDefaults(t), 7, &stdout, &stderr)
				if status != 128 {
					t.Fatalf("status = %d, want 128; stderr=%q", status, stderr.String())
				}
				if !strings.Contains(stderr.String(), "fatal: cleanup failed") {
					t.Fatalf("stderr = %q", stderr.String())
				}
			})
		}
	})

	t.Run("now empty pick is skipped and rest ports", func(t *testing.T) {
		stub := cleanOpenGitStub(t)
		stub.errors["cherry-pick -x c1"] = &git.CommandError{
			Stderr:   "The previous cherry-pick is now empty, possibly due to conflict resolution.\n",
			ExitCode: 1,
		}
		stub.outputs["cherry-pick --abort"] = ""
		stub.install()
		gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
		gh.install(t)
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), openDefaults(t), 7, &stdout, &stderr)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
		}
		if !strings.Contains(stdout.String(), "skipping c1 (cherry pick is now empty; nothing to port)") {
			t.Fatalf("stdout = %q", stdout.String())
		}
		if stub.called("cherry-pick -x c2") != true || !stub.called("push -u origin backport/7-0.1") {
			t.Errorf("rest of port not applied: %v", stub.calls)
		}
		create := gh.calls[1]
		body := create[len(create)-1]
		if want := "second\nBackport of #7."; body != want {
			t.Fatalf("body = %q, want %q", body, want)
		}
	})
}

func TestRunOpenPartialAndNoop(t *testing.T) {
	t.Run("partially ported skips landed commit", func(t *testing.T) {
		stub := cleanOpenGitStub(t)
		stub.inputs["branch-diff"] = "id1 sha\n"
		stub.install()
		gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
		gh.install(t)
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), openDefaults(t), 7, &stdout, &stderr)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
		}
		if stub.called("cherry-pick -x c1") {
			t.Error("landed commit c1 was cherry-picked")
		}
		if !stub.called("cherry-pick -x c2") {
			t.Error("unlanded commit c2 was not cherry-picked")
		}
	})

	t.Run("empty source commit skipped", func(t *testing.T) {
		stub := cleanOpenGitStub(t)
		stub.inputs["patch-c1"] = ""
		stub.install()
		gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
		gh.install(t)
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), openDefaults(t), 7, &stdout, &stderr)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
		}
		if !strings.Contains(stdout.String(), "skipping c1 (empty commit; nothing to port)") {
			t.Fatalf("stdout = %q", stdout.String())
		}
		if stub.called("cherry-pick -x c1") || !stub.called("cherry-pick -x c2") {
			t.Errorf("unexpected picks: %v", stub.calls)
		}
	})

	t.Run("only empty source commits exits 3", func(t *testing.T) {
		stub := cleanOpenGitStub(t)
		stub.inputs["patch-c1"] = ""
		stub.inputs["patch-c2"] = ""
		stub.install()
		gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
		gh.install(t)
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), openDefaults(t), 7, &stdout, &stderr)
		if status != 3 {
			t.Fatalf("status = %d, want 3; stderr=%q", status, stderr.String())
		}
		if !strings.Contains(stdout.String(), "PR #7 is already fully ported onto release/0.1; nothing to do") {
			t.Fatalf("stdout = %q", stdout.String())
		}
		if stub.called("push -u origin backport/7-0.1") || len(gh.calls) != 1 {
			t.Errorf("fully-ported path mutated remote: calls=%v gh=%v", stub.calls, gh.calls)
		}
	})

	t.Run("all picks empty cleans up branch and exits 3", func(t *testing.T) {
		stub := cleanOpenGitStub(t)
		for _, command := range []string{"cherry-pick -x c1", "cherry-pick -x c2"} {
			stub.errors[command] = &git.CommandError{Stderr: "The previous cherry-pick is now empty\n", ExitCode: 1}
		}
		stub.outputs["cherry-pick --abort"] = ""
		stub.outputs["checkout --quiet -"] = ""
		stub.outputs["branch -D backport/7-0.1"] = ""
		stub.install()
		gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
		gh.install(t)
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), openDefaults(t), 7, &stdout, &stderr)
		if status != 3 {
			t.Fatalf("status = %d, want 3; stderr=%q", status, stderr.String())
		}
		if !strings.Contains(stdout.String(), "PR #7 is already fully ported onto release/0.1; nothing to do") {
			t.Fatalf("stdout = %q, want fully-ported sentence", stdout.String())
		}
		if !stub.called("checkout --quiet -") || !stub.called("branch -D backport/7-0.1") {
			t.Errorf("branch cleanup missing: %v", stub.calls)
		}
		if stub.called("push -u origin backport/7-0.1") || len(gh.calls) != 1 {
			t.Errorf("all-empty path mutated remote: calls=%v gh=%v", stub.calls, gh.calls)
		}
	})

	t.Run("branch delete failure status one propagates", func(t *testing.T) {
		stub := cleanOpenGitStub(t)
		for _, command := range []string{"cherry-pick -x c1", "cherry-pick -x c2"} {
			stub.errors[command] = &git.CommandError{Stderr: "The previous cherry-pick is now empty\n", ExitCode: 1}
		}
		stub.outputs["cherry-pick --abort"] = ""
		stub.outputs["checkout --quiet -"] = ""
		stub.errors["branch -D backport/7-0.1"] = &git.CommandError{Stderr: "fatal: cleanup failed\n", ExitCode: 1}
		stub.install()
		gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
		gh.install(t)
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), openDefaults(t), 7, &stdout, &stderr)
		if status != 1 {
			t.Fatalf("status = %d, want 1; stderr=%q", status, stderr.String())
		}
		if !strings.Contains(stderr.String(), "fatal: cleanup failed") {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})
}

func TestResolveOpenReleaseOverride(t *testing.T) {
	var stderr bytes.Buffer
	name, status := resolveOpenRelease(
		context.Background(), OpenOptions{ReleaseBranch: "release/2.3"}, &stderr,
	)
	if name != "release/2.3" || status != 0 {
		t.Fatalf("resolveOpenRelease = (%q, %d), want (release/2.3, 0)", name, status)
	}
}

func fragmentGitStub(t *testing.T) (*openGitStub, string) {
	t.Helper()
	repo := t.TempDir()
	dir := filepath.Join(repo, "changelog.d")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir changelog.d: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "7.fixed.md"), []byte("The fix.\n"), 0o600); err != nil {
		t.Fatalf("write fragment: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "7.changed.md"), []byte("Changed.\n"), 0o600); err != nil {
		t.Fatalf("write fragment: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "7.ignored.txt"), []byte("Ignored.\n"), 0o600); err != nil {
		t.Fatalf("write ignored fragment: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("Unrelated.\n"), 0o600); err != nil {
		t.Fatalf("write unrelated fragment: %v", err)
	}
	stub := cleanOpenGitStub(t)
	for _, move := range []struct {
		command string
		from    string
		to      string
	}{
		{command: "mv changelog.d/7.fixed.md changelog.d/99.fixed.md", from: "7.fixed.md", to: "99.fixed.md"},
		{command: "mv changelog.d/7.changed.md changelog.d/99.changed.md", from: "7.changed.md", to: "99.changed.md"},
	} {
		stub.handlers[move.command] = func() (string, error) {
			if err := os.Rename(filepath.Join(dir, move.from), filepath.Join(dir, move.to)); err != nil {
				return "", err
			}
			return "", nil
		}
	}
	stub.outputs["add changelog.d"] = ""
	stub.outputs["commit -q -m chore(changelog): name the backported fragment for this PR"] = ""
	stub.outputs["push origin backport/7-0.1"] = ""
	return stub, repo
}

func TestRunOpenFragmentSymlinkSafety(t *testing.T) {
	t.Run("dangling fragment symlink is rejected before moving", func(t *testing.T) {
		repo := t.TempDir()
		dir := filepath.Join(repo, "changelog.d")
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("mkdir changelog.d: %v", err)
		}
		outside := filepath.Join(t.TempDir(), "escaped.md")
		if err := os.Symlink(outside, filepath.Join(dir, "7.fixed.md")); err != nil {
			t.Fatalf("symlink fragment: %v", err)
		}
		stub := cleanOpenGitStub(t)
		stub.install()
		gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
		gh.install(t)
		options := openDefaults(t)
		options.Repo = repo
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), options, 7, &stdout, &stderr)
		if status != 4 {
			t.Fatalf("status = %d, want 4; stderr=%q", status, stderr.String())
		}
		if !strings.Contains(stderr.String(), "refusing non-regular changelog fragment 7.fixed.md for #7") {
			t.Fatalf("stderr = %q", stderr.String())
		}
		if _, err := os.Lstat(outside); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("outside target = %v, want nonexistent", err)
		}
		if stub.called("mv changelog.d/7.fixed.md changelog.d/99.fixed.md") {
			t.Errorf("moved a symlink fragment: %v", stub.calls)
		}
	})

	t.Run("fragment note write rejects symlink destination", func(t *testing.T) {
		stub, repo := fragmentGitStub(t)
		dir := filepath.Join(repo, "changelog.d")
		outside := filepath.Join(t.TempDir(), "escaped.md")
		dangling := filepath.Join(dir, "99.fixed.md")
		stub.handlers["mv changelog.d/7.fixed.md changelog.d/99.fixed.md"] = func() (string, error) {
			if err := os.Remove(filepath.Join(dir, "7.fixed.md")); err != nil {
				return "", err
			}
			if err := os.Symlink(outside, dangling); err != nil {
				return "", err
			}
			return "", nil
		}
		stub.install()
		gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
		gh.install(t)
		options := openDefaults(t)
		options.Repo = repo
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), options, 7, &stdout, &stderr)
		if status != 4 {
			t.Fatalf("status = %d, want 4; stderr=%q", status, stderr.String())
		}
		if !strings.Contains(stderr.String(), "could not write the renamed fragment for #7") {
			t.Fatalf("stderr = %q", stderr.String())
		}
		if _, err := os.Lstat(outside); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("outside target = %v, want nonexistent", err)
		}
	})
}

func TestRunOpenFragmentIsolationAndFailures(t *testing.T) {
	t.Run("literal repository path with metacharacters", func(t *testing.T) {
		repo := filepath.Join(t.TempDir(), "repo[1]")
		dir := filepath.Join(repo, "changelog.d")
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("mkdir changelog.d: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "7.fixed.md"), []byte("The fix.\n"), 0o600); err != nil {
			t.Fatalf("write fragment: %v", err)
		}
		stub := cleanOpenGitStub(t)
		stub.handlers["mv changelog.d/7.fixed.md changelog.d/99.fixed.md"] = func() (string, error) {
			if err := os.Rename(filepath.Join(dir, "7.fixed.md"), filepath.Join(dir, "99.fixed.md")); err != nil {
				return "", err
			}
			return "", nil
		}
		stub.outputs["add changelog.d"] = ""
		stub.outputs["commit -q -m chore(changelog): name the backported fragment for this PR"] = ""
		stub.outputs["push origin backport/7-0.1"] = ""
		stub.install()
		gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
		gh.install(t)
		options := openDefaults(t)
		options.Repo = repo
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), options, 7, &stdout, &stderr)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
		}
		if _, err := os.Stat(filepath.Join(dir, "99.fixed.md")); err != nil {
			t.Fatalf("renamed fragment missing: %v", err)
		}
	})

	t.Run("symlink parent override resolves checkout once", func(t *testing.T) {
		base := t.TempDir()
		realRepo := filepath.Join(base, "other", "repo")
		dir := filepath.Join(realRepo, "changelog.d")
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("mkdir changelog.d: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "7.fixed.md"), []byte("The fix.\n"), 0o600); err != nil {
			t.Fatalf("write fragment: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(base, "other", "inner"), 0o750); err != nil {
			t.Fatalf("mkdir symlink target: %v", err)
		}
		if err := os.Symlink(filepath.Join(base, "other", "inner"), filepath.Join(base, "link")); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		override := base + "/link/../repo"
		stub := cleanOpenGitStub(t)
		stub.handlers["mv changelog.d/7.fixed.md changelog.d/99.fixed.md"] = func() (string, error) {
			if err := os.Rename(filepath.Join(dir, "7.fixed.md"), filepath.Join(dir, "99.fixed.md")); err != nil {
				return "", err
			}
			return "", nil
		}
		stub.outputs["add changelog.d"] = ""
		stub.outputs["commit -q -m chore(changelog): name the backported fragment for this PR"] = ""
		stub.outputs["push origin backport/7-0.1"] = ""
		stub.install()
		gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
		gh.install(t)
		options := openDefaults(t)
		options.Repo = override
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), options, 7, &stdout, &stderr)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
		}
		if !stub.called("mv changelog.d/7.fixed.md changelog.d/99.fixed.md") {
			t.Fatalf("calls = %v, want fragment rename", stub.calls)
		}
		if _, err := os.Stat(filepath.Join(dir, "99.fixed.md")); err != nil {
			t.Fatalf("renamed fragment missing: %v", err)
		}
	})

	t.Run("fragment scan failure returns 4", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.WriteFile(filepath.Join(repo, "changelog.d"), []byte("not a directory\n"), 0o600); err != nil {
			t.Fatalf("write changelog.d file: %v", err)
		}
		stub := cleanOpenGitStub(t)
		stub.install()
		gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
		gh.install(t)
		options := openDefaults(t)
		options.Repo = repo
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), options, 7, &stdout, &stderr)
		if status != 4 {
			t.Fatalf("status = %d, want 4; stderr=%q", status, stderr.String())
		}
		if !strings.Contains(stdout.String(), "https://github.com/o/r/pull/99") {
			t.Fatalf("stdout = %q, want PR URL", stdout.String())
		}
		if !strings.Contains(stderr.String(), "could not read the changelog fragments for #7") {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("fragment move failure propagates", func(t *testing.T) {
		stub, repo := fragmentGitStub(t)
		delete(stub.handlers, "mv changelog.d/7.fixed.md changelog.d/99.fixed.md")
		stub.errors["mv changelog.d/7.fixed.md changelog.d/99.fixed.md"] = &git.CommandError{
			Stderr: "fatal: mv failed\n", ExitCode: 128,
		}
		stub.install()
		gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
		gh.install(t)
		options := openDefaults(t)
		options.Repo = repo
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), options, 7, &stdout, &stderr)
		if status != 128 {
			t.Fatalf("status = %d, want 128; stderr=%q", status, stderr.String())
		}
		if !strings.Contains(stderr.String(), "fatal: mv failed") {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("fragment add failure propagates", func(t *testing.T) {
		stub, repo := fragmentGitStub(t)
		stub.errors["add changelog.d"] = &git.CommandError{Stderr: "fatal: add failed\n", ExitCode: 128}
		stub.install()
		gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
		gh.install(t)
		options := openDefaults(t)
		options.Repo = repo
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), options, 7, &stdout, &stderr)
		if status != 128 {
			t.Fatalf("status = %d, want 128; stderr=%q", status, stderr.String())
		}
	})

	t.Run("fragment note write failure returns 4", func(t *testing.T) {
		stub, repo := fragmentGitStub(t)
		dir := filepath.Join(repo, "changelog.d")
		for _, name := range []string{"7.fixed.md", "7.changed.md"} {
			command := fmt.Sprintf("mv changelog.d/%s changelog.d/99.%s", name, strings.TrimPrefix(name, "7."))
			destination := filepath.Join(dir, "99."+strings.TrimPrefix(name, "7."))
			stub.handlers[command] = func() (string, error) {
				if err := os.Remove(filepath.Join(dir, name)); err != nil {
					return "", err
				}
				if err := os.Mkdir(destination, 0o750); err != nil {
					return "", err
				}
				return "", nil
			}
		}
		stub.install()
		gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
		gh.install(t)
		options := openDefaults(t)
		options.Repo = repo
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), options, 7, &stdout, &stderr)
		if status != 4 {
			t.Fatalf("status = %d, want 4; stderr=%q", status, stderr.String())
		}
		if !strings.Contains(stderr.String(), "could not write the renamed fragment for #7") {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})
}

func TestRunOpenFragments(t *testing.T) {
	t.Run("fragments renamed for backport PR", func(t *testing.T) {
		stub, repo := fragmentGitStub(t)
		stub.install()
		gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
		gh.install(t)
		options := openDefaults(t)
		options.Repo = repo
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), options, 7, &stdout, &stderr)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
		}
		if want := "open-backport-pr: https://github.com/o/r/pull/99\n"; stdout.String() != want {
			t.Fatalf("stdout = %q, want %q", stdout.String(), want)
		}
		for _, name := range []string{"99.fixed.md", "99.changed.md"} {
			data, err := os.ReadFile(filepath.Join(repo, "changelog.d", name))
			if err != nil {
				t.Fatalf("read %s: %v", name, err)
			}
			if !strings.Contains(string(data), "Backport of #7 to the 0.1 line.\n") {
				t.Errorf("%s = %q, want backport note", name, data)
			}
		}
		if !stub.called("add changelog.d") ||
			!stub.called("commit -q -m chore(changelog): name the backported fragment for this PR") ||
			!stub.called("push origin backport/7-0.1") {
			t.Errorf("fragment commit/push missing: %v", stub.calls)
		}
	})

	t.Run("no fragments makes no second commit", func(t *testing.T) {
		repo := t.TempDir()
		stub := cleanOpenGitStub(t)
		stub.install()
		gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
		gh.install(t)
		options := openDefaults(t)
		options.Repo = repo
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), options, 7, &stdout, &stderr)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
		}
		if stub.called("commit -q -m chore(changelog): name the backported fragment for this PR") ||
			stub.called("push origin backport/7-0.1") {
			t.Errorf("no-fragment run made a second commit: %v", stub.calls)
		}
	})

	t.Run("commit failure exits 4 with URL printed", func(t *testing.T) {
		stub, repo := fragmentGitStub(t)
		stub.errors["commit -q -m chore(changelog): name the backported fragment for this PR"] = &git.CommandError{
			Stderr: "fatal: commit failed\n", ExitCode: 128,
		}
		stub.install()
		gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
		gh.install(t)
		options := openDefaults(t)
		options.Repo = repo
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), options, 7, &stdout, &stderr)
		if status != 4 {
			t.Fatalf("status = %d, want 4; stderr=%q", status, stderr.String())
		}
		if !strings.Contains(stdout.String(), "https://github.com/o/r/pull/99") {
			t.Fatalf("stdout = %q, want PR URL", stdout.String())
		}
		if !strings.Contains(stderr.String(), "could not commit the renamed fragment for #7") {
			t.Fatalf("stderr = %q", stderr.String())
		}
		if stub.called("push origin backport/7-0.1") {
			t.Error("pushed after fragment commit failed")
		}
	})

	t.Run("push failure exits 4 with URL printed", func(t *testing.T) {
		stub, repo := fragmentGitStub(t)
		stub.errors["push origin backport/7-0.1"] = &git.CommandError{Stderr: "fatal: push failed\n", ExitCode: 128}
		stub.install()
		gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
		gh.install(t)
		options := openDefaults(t)
		options.Repo = repo
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(context.Background(), options, 7, &stdout, &stderr)
		if status != 4 {
			t.Fatalf("status = %d, want 4; stderr=%q", status, stderr.String())
		}
		if !strings.Contains(stdout.String(), "https://github.com/o/r/pull/99") {
			t.Fatalf("stdout = %q, want PR URL", stdout.String())
		}
		if !strings.Contains(stderr.String(), "could not push the renamed fragment for #7") {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	for _, url := range []string{
		"no-number-here",
		"https://github.com/o/r/pull/99/",
		"https://github.com/o/r/pull/99/files",
	} {
		t.Run("URL without trailing number does no fragment work: "+url, func(t *testing.T) {
			stub, repo := fragmentGitStub(t)
			stub.install()
			gh := &ghRecorder{view: "m7", url: url}
			gh.install(t)
			options := openDefaults(t)
			options.Repo = repo
			var stdout, stderr bytes.Buffer
			status := RunOpenContext(context.Background(), options, 7, &stdout, &stderr)
			if status != 0 {
				t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
			}
			if stub.called("add changelog.d") || stub.called("push origin backport/7-0.1") {
				t.Errorf("fragment work ran without a backport number: %v", stub.calls)
			}
		})
	}
}

type fragmentFile struct {
	writeErr error
	closeErr error
	written  string
}

func (f *fragmentFile) Write(data []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	f.written += string(data)
	return len(data), nil
}

func (f *fragmentFile) Close() error {
	return f.closeErr
}

func stubOpenFragmentFile(t *testing.T, fn func(string) (io.WriteCloser, error)) {
	t.Helper()
	previous := openFragmentFile
	openFragmentFile = fn
	t.Cleanup(func() { openFragmentFile = previous })
}

func TestAppendBackportNote(t *testing.T) {
	newRepo := func(t *testing.T) (string, string) {
		t.Helper()
		repo := t.TempDir()
		dir := filepath.Join(repo, "changelog.d")
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("mkdir changelog.d: %v", err)
		}
		destination := "99.fixed.md"
		if err := os.WriteFile(filepath.Join(dir, destination), []byte("The fix.\n"), 0o600); err != nil {
			t.Fatalf("write fragment: %v", err)
		}
		return repo, destination
	}

	t.Run("open error returns 4", func(t *testing.T) {
		repo, destination := newRepo(t)
		stubOpenFragmentFile(t, func(string) (io.WriteCloser, error) {
			return nil, errors.New("open failed")
		})
		var stderr bytes.Buffer
		if status := appendBackportNote(repo, destination, 7, "0.1", &stderr); status != 4 {
			t.Fatalf("status = %d, want 4; stderr=%q", status, stderr.String())
		}
		if !strings.Contains(stderr.String(), "could not write the renamed fragment for #7") {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("missing destination returns 4", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.MkdirAll(filepath.Join(repo, "changelog.d"), 0o750); err != nil {
			t.Fatalf("mkdir changelog.d: %v", err)
		}
		var stderr bytes.Buffer
		if status := appendBackportNote(repo, "99.fixed.md", 7, "0.1", &stderr); status != 4 {
			t.Fatalf("status = %d, want 4; stderr=%q", status, stderr.String())
		}
		if !strings.Contains(stderr.String(), "could not write the renamed fragment for #7") {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("symlink to existing outside file returns 4 and leaves target untouched", func(t *testing.T) {
		repo, destination := newRepo(t)
		outside := filepath.Join(t.TempDir(), "outside.md")
		const original = "outside content\n"
		if err := os.WriteFile(outside, []byte(original), 0o600); err != nil {
			t.Fatalf("write outside target: %v", err)
		}
		link := filepath.Join(repo, "changelog.d", destination)
		if err := os.Remove(link); err != nil {
			t.Fatalf("remove destination: %v", err)
		}
		if err := os.Symlink(outside, link); err != nil {
			t.Fatalf("symlink destination: %v", err)
		}
		var stderr bytes.Buffer
		if status := appendBackportNote(repo, destination, 7, "0.1", &stderr); status != 4 {
			t.Fatalf("status = %d, want 4; stderr=%q", status, stderr.String())
		}
		if !strings.Contains(stderr.String(), "could not write the renamed fragment for #7") {
			t.Fatalf("stderr = %q", stderr.String())
		}
		data, err := os.ReadFile(outside)
		if err != nil {
			t.Fatalf("read outside target: %v", err)
		}
		if string(data) != original {
			t.Fatalf("outside target = %q, want %q", data, original)
		}
	})

	t.Run("write error returns 4", func(t *testing.T) {
		repo, destination := newRepo(t)
		stubOpenFragmentFile(t, func(string) (io.WriteCloser, error) {
			return &fragmentFile{writeErr: errors.New("write failed")}, nil
		})
		var stderr bytes.Buffer
		if status := appendBackportNote(repo, destination, 7, "0.1", &stderr); status != 4 {
			t.Fatalf("status = %d, want 4; stderr=%q", status, stderr.String())
		}
	})

	t.Run("close error returns 4", func(t *testing.T) {
		repo, destination := newRepo(t)
		stubOpenFragmentFile(t, func(string) (io.WriteCloser, error) {
			return &fragmentFile{closeErr: errors.New("close failed")}, nil
		})
		var stderr bytes.Buffer
		if status := appendBackportNote(repo, destination, 7, "0.1", &stderr); status != 4 {
			t.Fatalf("status = %d, want 4; stderr=%q", status, stderr.String())
		}
	})

	t.Run("success appends note", func(t *testing.T) {
		repo, destination := newRepo(t)
		file := &fragmentFile{}
		stubOpenFragmentFile(t, func(string) (io.WriteCloser, error) {
			return file, nil
		})
		var stderr bytes.Buffer
		if status := appendBackportNote(repo, destination, 7, "0.1", &stderr); status != 0 {
			t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
		}
		if want := "Backport of #7 to the 0.1 line.\n"; file.written != want {
			t.Fatalf("written = %q, want %q", file.written, want)
		}
	})
}

type failingInfoEntry struct {
	name string
}

func (e failingInfoEntry) Name() string               { return e.name }
func (e failingInfoEntry) IsDir() bool                { return false }
func (e failingInfoEntry) Type() os.FileMode          { return 0 }
func (e failingInfoEntry) Info() (os.FileInfo, error) { return nil, errors.New("info failed") }

func TestRunOpenIgnoredEntryBeforeMatchingFragment(t *testing.T) {
	repo := t.TempDir()
	dir := filepath.Join(repo, "changelog.d")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir changelog.d: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "7.ignored.txt"), []byte("Ignored.\n"), 0o600); err != nil {
		t.Fatalf("write ignored fragment: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "7.zzz.md"), []byte("Zed.\n"), 0o600); err != nil {
		t.Fatalf("write matching fragment: %v", err)
	}
	stub := cleanOpenGitStub(t)
	stub.handlers["mv changelog.d/7.zzz.md changelog.d/99.zzz.md"] = func() (string, error) {
		if err := os.Rename(filepath.Join(dir, "7.zzz.md"), filepath.Join(dir, "99.zzz.md")); err != nil {
			return "", err
		}
		return "", nil
	}
	stub.outputs["add changelog.d"] = ""
	stub.outputs["commit -q -m chore(changelog): name the backported fragment for this PR"] = ""
	stub.outputs["push origin backport/7-0.1"] = ""
	stub.install()
	gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
	gh.install(t)
	options := openDefaults(t)
	options.Repo = repo
	var stdout, stderr bytes.Buffer
	status := RunOpenContext(context.Background(), options, 7, &stdout, &stderr)
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
	}
	data, err := os.ReadFile(filepath.Join(dir, "99.zzz.md"))
	if err != nil {
		t.Fatalf("read renamed fragment: %v", err)
	}
	if !strings.Contains(string(data), "Backport of #7 to the 0.1 line.\n") {
		t.Fatalf("renamed fragment = %q, want backport note", data)
	}
	if _, err := os.Stat(filepath.Join(dir, "7.ignored.txt")); err != nil {
		t.Fatalf("ignored fragment changed: %v", err)
	}
}

type contextProbeKey struct{}

func TestRunOpenContextThreadsContext(t *testing.T) {
	ctx := context.WithValue(context.Background(), contextProbeKey{}, "run-open")
	stub := cleanOpenGitStub(t)
	stub.install()
	gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
	gh.install(t)
	var stdout, stderr bytes.Buffer
	status := RunOpenContext(ctx, openDefaults(t), 7, &stdout, &stderr)
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
	}
	if len(stub.contexts) == 0 || len(stub.inputContexts) == 0 || len(gh.contexts) == 0 {
		t.Fatalf(
			"contexts = git %d input %d gh %d, want all calls recorded",
			len(stub.contexts),
			len(stub.inputContexts),
			len(gh.contexts),
		)
	}
	for _, call := range stub.contexts {
		if got := call.ctx.Value(contextProbeKey{}); got != "run-open" {
			t.Errorf("git %s context marker = %v, want run-open", call.command, got)
		}
	}
	for i, callCtx := range stub.inputContexts {
		if got := callCtx.Value(contextProbeKey{}); got != "run-open" {
			t.Errorf("git input %d context marker = %v, want run-open", i, got)
		}
	}
	for i, callCtx := range gh.contexts {
		if got := callCtx.Value(contextProbeKey{}); got != "run-open" {
			t.Errorf("gh %d context marker = %v, want run-open", i, got)
		}
	}
}

func TestRunOpenContextCancellationStopsBeforeMutation(t *testing.T) {
	t.Run("cancel during fetch stops before branch creation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stub := cleanOpenGitStub(t)
		stub.contextHandlers["fetch origin release/0.1"] = func(callCtx context.Context) (string, error) {
			cancel()
			return "", callCtx.Err()
		}
		stub.install()
		gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
		gh.install(t)
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(ctx, openDefaults(t), 7, &stdout, &stderr)
		if status == 0 {
			t.Fatal("status = 0, want failure after cancellation")
		}
		for _, forbidden := range []string{
			"checkout -b backport/7-0.1 origin/release/0.1",
			"cherry-pick -x c1",
			"push -u origin backport/7-0.1",
		} {
			if stub.called(forbidden) {
				t.Errorf("cancelled run still ran %q", forbidden)
			}
		}
		if len(gh.calls) != 1 {
			t.Errorf("gh calls = %v, want only the source PR read", gh.calls)
		}
	})

	t.Run("cancel during cherry-pick aborts with a live bounded context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stub := cleanOpenGitStub(t)
		stub.contextHandlers["cherry-pick -x c1"] = func(callCtx context.Context) (string, error) {
			cancel()
			return "", callCtx.Err()
		}
		var abortErr error
		var abortDone <-chan struct{}
		abortCalled := false
		abortRemaining := time.Duration(0)
		stub.contextHandlers["cherry-pick --abort"] = func(callCtx context.Context) (string, error) {
			abortCalled = true
			abortDone = callCtx.Done()
			abortErr = callCtx.Err()
			deadline, ok := callCtx.Deadline()
			if ok {
				abortRemaining = time.Until(deadline)
			}
			return "", nil
		}
		stub.install()
		gh := &ghRecorder{view: "m7", url: "https://github.com/o/r/pull/99"}
		gh.install(t)
		var stdout, stderr bytes.Buffer
		status := RunOpenContext(ctx, openDefaults(t), 7, &stdout, &stderr)
		if status != 1 {
			t.Fatalf("status = %d, want 1; stderr=%q", status, stderr.String())
		}
		if !strings.Contains(stderr.String(), "context canceled") {
			t.Errorf("stderr = %q, want cancellation diagnostic", stderr.String())
		}
		if !abortCalled {
			t.Fatal("cherry-pick --abort was not invoked")
		}
		if abortErr != nil {
			t.Errorf("abort context err = %v, want live context", abortErr)
		}
		if abortRemaining <= 4*time.Second || abortRemaining > 5*time.Second {
			t.Errorf("abort context remaining deadline = %s, want about 5s", abortRemaining)
		}
		select {
		case <-abortDone:
		default:
			t.Error("abort context was not canceled after RunOpenContext returned")
		}
		if stub.called("push -u origin backport/7-0.1") {
			t.Error("cancelled run still pushed the backport branch")
		}
		if len(gh.calls) != 1 {
			t.Errorf("gh calls = %v, want only the source PR read", gh.calls)
		}
	})
}

func TestRenameFragmentsInfoFailure(t *testing.T) {
	previous := readDir
	readDir = func(string) ([]os.DirEntry, error) {
		return []os.DirEntry{failingInfoEntry{name: "7.fixed.md"}}, nil
	}
	t.Cleanup(func() { readDir = previous })
	var stderr bytes.Buffer
	status := renameFragments(
		context.Background(), OpenOptions{Repo: t.TempDir()}, 7, "99", "0.1", "backport/7-0.1", &stderr,
	)
	if status != 4 {
		t.Fatalf("status = %d, want 4; stderr=%q", status, stderr.String())
	}
	if !strings.Contains(stderr.String(), "refusing non-regular changelog fragment 7.fixed.md for #7") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}
