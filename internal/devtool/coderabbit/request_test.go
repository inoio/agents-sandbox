package coderabbit

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

func runRequest(t *testing.T, options RequestOptions, deps Deps) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	status := Request(context.Background(), options, deps, &stdout, &stderr)
	return status, stdout.String(), stderr.String()
}

func requestDeps(fake *fakeCoderabbitGH, now time.Time) Deps {
	return Deps{GH: fake.runner(), Clock: fixedCoderabbitClock(now)}
}

func TestRequestPreflight(t *testing.T) {
	now := allowanceTestNow

	t.Run("adds the review-ready label when the allowance is free", func(t *testing.T) {
		fake := newAllowanceFake()

		status, stdout, stderr := runRequest(t, RequestOptions{PullRequest: 42, Comment: false}, requestDeps(fake, now))

		if status != 0 {
			t.Fatalf("status = %d, want 0; stdout %q stderr %q", status, stdout, stderr)
		}
		if !strings.Contains(stdout, "review-ready label") {
			t.Errorf("stdout = %q, want label success line", stdout)
		}
		if !callsContain(fake.calls, "pr edit 42 --add-label review-ready") {
			t.Errorf("calls = %v, want label edit", fake.calls)
		}
		if callsContain(fake.calls, "pr comment") {
			t.Errorf("calls = %v, want no comment", fake.calls)
		}
		if !callsContain(fake.calls, "issues/comments") || !callsContain(fake.calls, "issues/events") {
			t.Errorf("calls = %v, want in-process allowance reads", fake.calls)
		}
		if len(fake.calls) == 0 || !strings.HasPrefix(fake.calls[0], "pr view 42 --json changedFiles,labels,author") {
			t.Errorf("calls = %v, want the PR preflight first", fake.calls)
		}
	})

	t.Run("accepts pull request one", func(t *testing.T) {
		fake := newAllowanceFake()

		status, stdout, stderr := runRequest(t, RequestOptions{PullRequest: 1, Comment: false}, requestDeps(fake, now))

		if status != 0 {
			t.Fatalf("status = %d, want 0; stdout %q stderr %q", status, stdout, stderr)
		}
		if !callsContain(fake.calls, "pr view 1 --json changedFiles,labels,author") {
			t.Errorf("calls = %v, want PR 1 preflight", fake.calls)
		}
	})

	t.Run("allows exactly one hundred files", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.prViewResponse = `{"changedFiles":100,"labels":[],"author":{"login":"me"}}`

		status, _, stderr := runRequest(t, RequestOptions{PullRequest: 42, Comment: false}, requestDeps(fake, now))

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr %q", status, stderr)
		}
		if !callsContain(fake.calls, "pr edit 42 --add-label review-ready") {
			t.Errorf("calls = %v, want label edit", fake.calls)
		}
	})

	t.Run("refuses more than one hundred files before allowance or posting", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.prViewResponse = `{"changedFiles":103,"labels":[],"author":{"login":"me"}}`

		status, stdout, stderr := runRequest(t, RequestOptions{PullRequest: 42, Comment: false}, requestDeps(fake, now))

		if status != 4 {
			t.Fatalf("status = %d, want 4", status)
		}
		for _, want := range []string{"103", "100", "Greptile"} {
			if !strings.Contains(stderr, want) {
				t.Errorf("stderr = %q, want %q", stderr, want)
			}
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want empty", stdout)
		}
		if callsContain(fake.calls, "issues/comments") || callsContain(fake.calls, "pr edit") ||
			callsContain(fake.calls, "pr comment") {
			t.Errorf("calls = %v, want only the PR preflight", fake.calls)
		}
	})

	t.Run("requests by comment when the label is already present", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.prViewResponse = `{"changedFiles":12,"labels":[{"name":"review-ready"}],"author":{"login":"me"}}`

		status, stdout, stderr := runRequest(t, RequestOptions{PullRequest: 42, Comment: false}, requestDeps(fake, now))

		if status != 0 {
			t.Fatalf("status = %d, want 0; stdout %q stderr %q", status, stdout, stderr)
		}
		if !strings.Contains(stdout, "comment") {
			t.Errorf("stdout = %q, want comment success line", stdout)
		}
		if !callsContain(fake.calls, "pr comment 42 --body @coderabbitai review") {
			t.Errorf("calls = %v, want comment request", fake.calls)
		}
		if callsContain(fake.calls, "pr edit") {
			t.Errorf("calls = %v, want no label edit", fake.calls)
		}
	})

	t.Run("requests by comment when asked explicitly", func(t *testing.T) {
		fake := newAllowanceFake()

		status, _, stderr := runRequest(t, RequestOptions{PullRequest: 42, Comment: true}, requestDeps(fake, now))

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr %q", status, stderr)
		}
		if !callsContain(fake.calls, "pr comment 42 --body @coderabbitai review") {
			t.Errorf("calls = %v, want comment request", fake.calls)
		}
		if callsContain(fake.calls, "pr edit") {
			t.Errorf("calls = %v, want no label edit", fake.calls)
		}
	})
}

func TestRequestAllowance(t *testing.T) {
	now := allowanceTestNow
	recent := now.Add(-10 * time.Minute)

	t.Run("refuses when the hourly allowance is spent", func(t *testing.T) {
		fake := newAllowanceFake()
		older := recent.Add(-20 * time.Minute)
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", older, "https://example.test/pull/1#older"),
			coderabbitComment("me", "@coderabbitai review", recent, "https://example.test/pull/2#newer"),
		}

		status, stdout, stderr := runRequest(t, RequestOptions{PullRequest: 42, Comment: false}, requestDeps(fake, now))

		if status != 3 {
			t.Fatalf("status = %d, want 3; stderr %q", status, stderr)
		}
		if !strings.Contains(stdout, "spent until "+older.Add(time.Hour).UTC().Format(time.RFC3339)) ||
			!strings.Contains(stdout, "https://example.test/pull/1#older") {
			t.Errorf("stdout = %q, want the allowance verdict", stdout)
		}
		if callsContain(fake.calls, "pr edit") || callsContain(fake.calls, "pr comment") {
			t.Errorf("calls = %v, want no post", fake.calls)
		}
	})

	t.Run("evaluates the target pull request author's pool", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.prViewResponse = `{"changedFiles":12,"labels":[],"author":{"login":"other"}}`
		fake.pullAuthors[42] = "other"
		fake.pullAuthors[43] = "other"
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", recent, "https://example.test/pull/42#a"),
			coderabbitComment("me", "@coderabbitai review", recent, "https://example.test/pull/43#b"),
		}

		status, stdout, stderr := runRequest(t, RequestOptions{PullRequest: 42, Comment: false}, requestDeps(fake, now))

		if status != 3 {
			t.Fatalf("status = %d, want 3; stdout %q stderr %q", status, stdout, stderr)
		}
		if callsContain(fake.calls, "pr edit") || callsContain(fake.calls, "pr comment") {
			t.Errorf("calls = %v, want no post", fake.calls)
		}
	})

	t.Run("fails when the allowance check cannot read", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.eventsErr = errors.New("events down")

		status, stdout, stderr := runRequest(t, RequestOptions{PullRequest: 42, Comment: false}, requestDeps(fake, now))

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want empty", stdout)
		}
		if !strings.Contains(stderr, "allowance check failed") ||
			!strings.Contains(stderr, "cannot read the issue events") {
			t.Errorf("stderr = %q, want allowance failure detail", stderr)
		}
		if callsContain(fake.calls, "pr edit") || callsContain(fake.calls, "pr comment") {
			t.Errorf("calls = %v, want no post", fake.calls)
		}
	})
}

func TestRequestErrors(t *testing.T) {
	now := allowanceTestNow

	t.Run("fails when the pull request cannot be read", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.prViewErr = &proc.Error{Stderr: "HTTP 404: Not Found", ExitCode: 1}

		status, _, stderr := runRequest(t, RequestOptions{PullRequest: 42, Comment: false}, requestDeps(fake, now))

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(stderr, "could not read PR #42") ||
			!strings.Contains(stderr, "HTTP 404: Not Found") {
			t.Errorf("stderr = %q, want PR read failure", stderr)
		}
		if callsContain(fake.calls, "pr edit") || callsContain(fake.calls, "issues/comments") {
			t.Errorf("calls = %v, want no allowance or post", fake.calls)
		}
	})

	t.Run("fails when the pull request author is missing", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.prViewResponse = `{"changedFiles":12,"labels":[]}`

		status, _, stderr := runRequest(t, RequestOptions{PullRequest: 42, Comment: false}, requestDeps(fake, now))

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(stderr, "could not read the author of PR #42") {
			t.Errorf("stderr = %q, want author failure", stderr)
		}
		if callsContain(fake.calls, "issues/comments") || callsContain(fake.calls, "pr edit") {
			t.Errorf("calls = %v, want no allowance or post", fake.calls)
		}
	})

	t.Run("fails when the changed-file count is unreadable", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.prViewResponse = `{"changedFiles":"many","labels":[],"author":{"login":"me"}}`

		status, _, stderr := runRequest(t, RequestOptions{PullRequest: 42, Comment: false}, requestDeps(fake, now))

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(stderr, "could not read the changed-file count of PR #42") {
			t.Errorf("stderr = %q, want changed-file count failure", stderr)
		}
		if callsContain(fake.calls, "issues/comments") {
			t.Errorf("calls = %v, want no allowance read", fake.calls)
		}
	})

	t.Run("fails when posting the label fails", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.postErr = &proc.Error{Stderr: "HTTP 422: Validation Failed", ExitCode: 1}

		status, _, stderr := runRequest(t, RequestOptions{PullRequest: 42, Comment: false}, requestDeps(fake, now))

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(stderr, "request-coderabbit:") ||
			!strings.Contains(stderr, "could not add the review-ready label") ||
			!strings.Contains(stderr, "Validation Failed") {
			t.Errorf("stderr = %q, want label failure detail", stderr)
		}
	})

	t.Run("fails when posting the comment fails", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.prViewResponse = `{"changedFiles":12,"labels":[{"name":"review-ready"}],"author":{"login":"me"}}`
		fake.postErr = &proc.Error{Stderr: "HTTP 500: Internal Server Error", ExitCode: 1}

		status, _, stderr := runRequest(t, RequestOptions{PullRequest: 42, Comment: false}, requestDeps(fake, now))

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(stderr, "request-coderabbit:") ||
			!strings.Contains(stderr, "could not comment on PR #42") ||
			!strings.Contains(stderr, "Internal Server Error") {
			t.Errorf("stderr = %q, want comment failure detail", stderr)
		}
	})

	t.Run("rejects an invalid pull request number", func(t *testing.T) {
		fake := newAllowanceFake()
		status, _, stderr := runRequest(t, RequestOptions{PullRequest: 0, Comment: false}, requestDeps(fake, now))
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if !strings.Contains(stderr, "expected a pull request number") {
			t.Errorf("stderr = %q, want usage error", stderr)
		}
	})
}

func TestRequestMalformedPullRequestAndPlainErrors(t *testing.T) {
	now := allowanceTestNow
	t.Run("malformed pull request JSON", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.prViewResponse = "not json"
		status, _, stderr := runRequest(t, RequestOptions{PullRequest: 42, Comment: false}, requestDeps(fake, now))
		if status != 1 || !strings.Contains(stderr, "could not read PR #42") {
			t.Fatalf("status = %d stderr = %q", status, stderr)
		}
		if !strings.Contains(stderr, "not json") {
			t.Fatalf("stderr = %q, want the malformed response detail", stderr)
		}
	})
	t.Run("plain pull request error uses its message", func(t *testing.T) {
		fake := newAllowanceFake()
		fake.prViewErr = errors.New("plain failure")
		status, _, stderr := runRequest(t, RequestOptions{PullRequest: 42, Comment: false}, requestDeps(fake, now))
		if status != 1 || !strings.Contains(stderr, "read pull request") {
			t.Fatalf("status = %d stderr = %q", status, stderr)
		}
	})
}

func TestRequestFailureDetailHelpers(t *testing.T) {
	if got := failureDetail("", &proc.Error{Stderr: "srv failure", ExitCode: 1}); got != "srv failure" {
		t.Fatalf("failureDetail command error = %q", got)
	}
	if got := failureDetail("", &proc.Error{Name: "gh", ExitCode: 1}); got != "gh exited with status 1" {
		t.Fatalf("failureDetail empty stderr = %q, want gh fallback", got)
	}
	if got := failureDetail("  combined detail\n", errors.New("plain failure")); got != "combined detail" {
		t.Fatalf("failureDetail combined = %q", got)
	}
	if got := failureDetail("", errors.New("plain failure")); got != "plain failure" {
		t.Fatalf("failureDetail plain error = %q", got)
	}
	_, exitErr := exec.Command("sh", "-c", "printf 'exec detail\\n' >&2; exit 3").Output()
	if exitErr == nil {
		t.Fatal("expected the helper command to fail")
	}
	if got := failureDetail("", exitErr); got != "exec detail" {
		t.Fatalf("failureDetail exec error = %q", got)
	}
	if got := detailOrFallback("   ", "fallback"); got != "fallback" {
		t.Fatalf("detailOrFallback blank = %q", got)
	}
}

func TestRequestDefaultDeps(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
if [ "$1" = "pr" ]; then
  case "$2" in
    view) printf '{"changedFiles":0,"labels":[],"author":{"login":"me"}}\n' ;;
    edit|comment) ;;
    *) printf 'unexpected pr %s\n' "$2" >&2; exit 1 ;;
  esac
  exit 0
fi
if [ "$1" = "api" ]; then
  case "$2" in
    user) printf '{"login":"me"}\n' ;;
    *issues/comments*) printf '[]\n' ;;
    *issues/events*) printf '[]\n' ;;
    *) printf 'unexpected api %s\n' "$2" >&2; exit 1 ;;
  esac
  exit 0
fi
printf 'unexpected %s\n' "$*" >&2
exit 1
`
	testutil.WriteExecutable(t, filepath.Join(dir, "gh"), []byte(script))
	t.Setenv("PATH", dir)

	status, stdout, stderr := runRequest(t, RequestOptions{PullRequest: 42, Comment: false}, Deps{})
	if status != 0 {
		t.Fatalf("status = %d, want 0; stdout %q stderr %q", status, stdout, stderr)
	}
	if !strings.Contains(stdout, "review-ready label") {
		t.Errorf("stdout = %q, want label success line", stdout)
	}
}

func TestReadPullRequestPreflightChangedFiles(t *testing.T) {
	cases := map[string]struct {
		response string
		want     int
	}{
		"missing":   {response: `{"labels":[]}`, want: 0},
		"null":      {response: `{"changedFiles":null,"labels":[]}`, want: 0},
		"one digit": {response: `{"changedFiles":5,"labels":[]}`, want: 5},
		"many":      {response: `{"changedFiles":100,"labels":[]}`, want: 100},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			fake := newAllowanceFake()
			fake.prViewResponse = tc.response
			preflight, detail, err := readPullRequestPreflight(
				context.Background(),
				fake.runner(),
				"42",
			)
			if err != nil {
				t.Fatalf("readPullRequestPreflight: %v (detail %q)", err, detail)
			}
			if preflight.ChangedFiles != tc.want {
				t.Fatalf("ChangedFiles = %d, want %d", preflight.ChangedFiles, tc.want)
			}
		})
	}
}

func TestReadPullRequestPreflightCommandErrorWinsOverJSON(t *testing.T) {
	fake := newAllowanceFake()
	fake.prViewErr = errors.New("partial failure")
	fake.prViewErrStdout = `{"changedFiles":12,"labels":[]}`
	_, _, err := readPullRequestPreflight(context.Background(), fake.runner(), "42")
	if !errors.Is(err, errReadPullRequest) {
		t.Fatalf("err = %v, want errReadPullRequest", err)
	}
}
