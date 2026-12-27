package prreview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

type fakeResolveGH struct {
	scopeJSON       string
	scopeErr        error
	repoName        string
	repoErr         error
	replyJSON       string
	replyErr        error
	reviewOwnerJSON string
	reviewOwnerErr  error
	resolveJSON     string
	resolveErr      error
	submitErr       error
	calls           []string
}

func newFakeResolveGH() *fakeResolveGH {
	return &fakeResolveGH{
		scopeJSON:       `{"data":{"node":{"path":"docs/example.md","pullRequest":{"number":42,"repository":{"nameWithOwner":"inoio/agents-sandbox"}}}}}`,
		repoName:        "inoio/agents-sandbox",
		replyJSON:       `{"data":{"addPullRequestReviewThreadReply":{"comment":{"id":"C_reply","url":"https://example.test/comment"}}}}`,
		reviewOwnerJSON: `{"data":{"node":{"pullRequestReview":{"id":"PRR_pending","state":"PENDING"}}}}`,
		resolveJSON:     `{"data":{"resolveReviewThread":{"thread":{"id":"PRRT_abc","isResolved":true}}}}`,
	}
}

func (f *fakeResolveGH) runner() gh.Runner {
	return gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		joined := strings.Join(args, " ")
		f.calls = append(f.calls, joined)
		switch {
		case strings.Contains(joined, "addPullRequestReviewThreadReply"):
			if f.replyErr != nil {
				return "", f.replyErr
			}
			return f.replyJSON, nil
		case strings.Contains(joined, "submitPullRequestReview"):
			if f.submitErr != nil {
				return "", f.submitErr
			}
			return `{"data":{"submitPullRequestReview":{"pullRequestReview":{"id":"PRR_pending","state":"COMMENTED"}}}}`, nil
		case strings.Contains(joined, "resolveReviewThread"):
			if f.resolveErr != nil {
				return "", f.resolveErr
			}
			return f.resolveJSON, nil
		case strings.Contains(joined, "PullRequestReviewComment"):
			if f.reviewOwnerErr != nil {
				return "", f.reviewOwnerErr
			}
			return f.reviewOwnerJSON, nil
		case strings.Contains(joined, "PullRequestReviewThread"):
			if f.scopeErr != nil {
				return "", f.scopeErr
			}
			return f.scopeJSON, nil
		case len(args) >= 2 && args[0] == "repo" && args[1] == "view":
			if f.repoErr != nil {
				return "", f.repoErr
			}
			return fmt.Sprintf(`{"nameWithOwner":%q}`, f.repoName), nil
		default:
			return "", fmt.Errorf("unexpected gh call: %s", joined)
		}
	})
}

type gitCall struct {
	repo string
	args []string
}

type fakeResolveGit struct {
	result string
	err    error
	calls  []gitCall
}

func (f *fakeResolveGit) Run(_ context.Context, repo string, args ...string) (string, error) {
	f.calls = append(f.calls, gitCall{repo: repo, args: append([]string(nil), args...)})
	return f.result, f.err
}

func (f *fakeResolveGit) RunInput(_ context.Context, repo, input string, args ...string) (string, error) {
	return f.Run(context.Background(), repo, args...)
}

func runResolveForTest(
	t *testing.T,
	ghFake *fakeResolveGH,
	gitFake *fakeResolveGit,
	options ResolveOptions,
) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Resolve(context.Background(), options, Deps{
		GH:         ghFake.runner(),
		Git:        gitFake,
		Clock:      fixedStateClock(),
		Sleeper:    nil,
		RepoRoot:   "",
		Classifier: nil,
	}, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func resolveCallIndex(calls []string, needle string) int {
	for index, call := range calls {
		if strings.Contains(call, needle) {
			return index
		}
	}
	return -1
}

func TestResolveSubmitPendingReview(t *testing.T) {
	t.Parallel()
	ghFake := newFakeResolveGH()
	gitFake := &fakeResolveGit{result: "abc1234 fix the guide", err: nil}
	code, stdout, stderr := runResolveForTest(t, ghFake, gitFake, ResolveOptions{
		PullRequest: 42, ThreadID: "PRRT_abc", Reply: "Fixed in abc123.", PrintFixingCommit: false,
	})
	if code != 0 {
		t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
	}
	for _, want := range []string{
		"reply posted and thread resolved", "review: submitted PRR_pending",
		"reply: C_reply https://example.test/comment", "resolve: PRRT_abc resolved=true",
		"thread: docs/example.md", "fixing commit: abc1234 fix the guide",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout %q does not contain %q", stdout, want)
		}
	}
	scope := resolveCallIndex(ghFake.calls, "PullRequestReviewThread")
	repo := resolveCallIndex(ghFake.calls, "repo view --json nameWithOwner")
	reply := resolveCallIndex(ghFake.calls, "addPullRequestReviewThreadReply")
	review := resolveCallIndex(ghFake.calls, "PullRequestReviewComment")
	resolve := resolveCallIndex(ghFake.calls, "resolveReviewThread")
	submit := resolveCallIndex(ghFake.calls, "submitPullRequestReview")
	if scope < 0 || repo < 0 || reply < 0 || review < 0 || resolve < 0 || submit < 0 {
		t.Fatalf("missing call: scope=%d repo=%d reply=%d review=%d resolve=%d submit=%d\n%s",
			scope, repo, reply, review, resolve, submit, strings.Join(ghFake.calls, "\n"))
	}
	if scope >= repo || repo >= reply || reply >= review || review >= resolve || resolve >= submit {
		t.Errorf("unexpected call order:\n%s", strings.Join(ghFake.calls, "\n"))
	}
	replyCall := ghFake.calls[reply]
	for _, want := range []string{
		"addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$threadId,body:$body}){comment{id url}}",
		"threadId=PRRT_abc", "body=Fixed in abc123.",
	} {
		if !strings.Contains(replyCall, want) {
			t.Errorf("reply call %q does not contain %q", replyCall, want)
		}
	}
	reviewCall := ghFake.calls[review]
	for _, want := range []string{"node(id:$id)", "pullRequestReview{id state}", "id=C_reply"} {
		if !strings.Contains(reviewCall, want) {
			t.Errorf("review owner call %q does not contain %q", reviewCall, want)
		}
	}
	submitCall := ghFake.calls[submit]
	for _, want := range []string{
		"submitPullRequestReview(input:{pullRequestReviewId:$id,event:COMMENT}){pullRequestReview{id state}}",
		"id=PRR_pending",
	} {
		if !strings.Contains(submitCall, want) {
			t.Errorf("submit call %q does not contain %q", submitCall, want)
		}
	}
	if len(gitFake.calls) != 1 {
		t.Fatalf("git calls = %v, want 1", gitFake.calls)
	}
	if gitFake.calls[0].repo != "." || !slices.Equal(gitFake.calls[0].args, []string{
		"log", "-1", "--format=%h %s", "--", ":(top,literal)docs/example.md",
	}) {
		t.Errorf("git call = %+v, want literal top-level path lookup", gitFake.calls[0])
	}
}

func TestResolveLeavesSubmittedReviewAlone(t *testing.T) {
	t.Parallel()
	ghFake := newFakeResolveGH()
	ghFake.reviewOwnerJSON = `{"data":{"node":{"pullRequestReview":{"id":"PRR_done","state":"COMMENTED"}}}}`
	gitFake := &fakeResolveGit{result: "abc1234 fix", err: nil}
	code, stdout, stderr := runResolveForTest(t, ghFake, gitFake, ResolveOptions{
		PullRequest: 42, ThreadID: "PRRT_abc", Reply: "Fixed in abc123.", PrintFixingCommit: false,
	})
	if code != 0 {
		t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
	}
	if !strings.Contains(stdout, "review: PRR_done COMMENTED") {
		t.Errorf("stdout = %q, want submitted review line", stdout)
	}
	if resolveCallIndex(ghFake.calls, "submitPullRequestReview") >= 0 {
		t.Errorf("submitted an already-submitted review:\n%s", strings.Join(ghFake.calls, "\n"))
	}
	if resolveCallIndex(ghFake.calls, "resolveReviewThread") < 0 {
		t.Errorf("did not resolve thread:\n%s", strings.Join(ghFake.calls, "\n"))
	}
}

//nolint:gocyclo,cyclop // subtests assert one resolution failure each; splitting further only adds indirection.
func TestResolveFailures(t *testing.T) {
	t.Parallel()
	t.Run("failed submit reports the reply is hidden", func(t *testing.T) {
		t.Parallel()
		ghFake := newFakeResolveGH()
		ghFake.submitErr = &gh.CommandError{Stderr: "HTTP 422: Unprocessable Entity\n", ExitCode: 1}
		gitFake := &fakeResolveGit{result: "abc1234 fix", err: nil}
		code, _, stderr := runResolveForTest(t, ghFake, gitFake, ResolveOptions{
			PullRequest: 42, ThreadID: "PRRT_abc", Reply: "Fixed in abc123.", PrintFixingCommit: false,
		})
		if code != 1 {
			t.Fatalf("status = %d, want 1", code)
		}
		for _, want := range []string{"hidden until", "PRR_pending", "HTTP 422", "Unprocessable Entity"} {
			if !strings.Contains(stderr, want) {
				t.Errorf("stderr %q does not contain %q", stderr, want)
			}
		}
		for _, needle := range []string{
			"addPullRequestReviewThreadReply", "resolveReviewThread", "submitPullRequestReview",
		} {
			if resolveCallIndex(ghFake.calls, needle) < 0 {
				t.Errorf("missing call %s:\n%s", needle, strings.Join(ghFake.calls, "\n"))
			}
		}
	})

	t.Run("empty repository never authorizes a thread", func(t *testing.T) {
		t.Parallel()
		ghFake := newFakeResolveGH()
		ghFake.repoName = ""
		ghFake.scopeJSON = `{"data":{"node":{"path":"docs/example.md","pullRequest":{"number":42,"repository":{"nameWithOwner":""}}}}}`
		code, _, stderr := runResolveForTest(t, ghFake, &fakeResolveGit{}, ResolveOptions{
			PullRequest: 42, ThreadID: "PRRT_abc", Reply: "Fixed.",
		})
		if code != 1 || !strings.Contains(stderr, "an unknown repository") ||
			!strings.Contains(stderr, "refusing the resolve") {
			t.Fatalf("status = %d, stderr = %q, want ownership refusal", code, stderr)
		}
	})

	t.Run("refuses a thread from another pull request", func(t *testing.T) {
		t.Parallel()
		ghFake := newFakeResolveGH()
		ghFake.scopeJSON = `{"data":{"node":{"path":"docs/example.md","pullRequest":{"number":999,"repository":{"nameWithOwner":"inoio/agents-sandbox"}}}}}`
		gitFake := &fakeResolveGit{result: "", err: nil}
		code, _, stderr := runResolveForTest(t, ghFake, gitFake, ResolveOptions{
			PullRequest: 42, ThreadID: "PRRT_elsewhere", Reply: "Fixed.", PrintFixingCommit: false,
		})
		if code != 1 {
			t.Fatalf("status = %d, want 1", code)
		}
		if !strings.Contains(stderr, "not inoio/agents-sandbox#42") ||
			!strings.Contains(stderr, "999") || !strings.Contains(stderr, "#42") {
			t.Errorf("stderr = %q, want ownership refusal naming both PRs", stderr)
		}
		for _, needle := range []string{
			"addPullRequestReviewThreadReply", "resolveReviewThread", "submitPullRequestReview",
		} {
			if resolveCallIndex(ghFake.calls, needle) >= 0 {
				t.Errorf("mutated after ownership refusal: %s", needle)
			}
		}
	})

	t.Run("refuses a thread from another repository", func(t *testing.T) {
		t.Parallel()
		ghFake := newFakeResolveGH()
		ghFake.scopeJSON = `{"data":{"node":{"path":"docs/example.md","pullRequest":{"number":42,"repository":{"nameWithOwner":"someone/else"}}}}}`
		gitFake := &fakeResolveGit{result: "", err: nil}
		code, _, stderr := runResolveForTest(t, ghFake, gitFake, ResolveOptions{
			PullRequest: 42, ThreadID: "PRRT_foreign", Reply: "Fixed.", PrintFixingCommit: false,
		})
		if code != 1 || !strings.Contains(stderr, "someone/else") {
			t.Fatalf("status = %d, stderr = %q, want repository mismatch", code, stderr)
		}
		if resolveCallIndex(ghFake.calls, "resolveReviewThread") >= 0 {
			t.Error("resolved a foreign repository thread")
		}
	})

	t.Run("refuses a thread it cannot read", func(t *testing.T) {
		t.Parallel()
		ghFake := newFakeResolveGH()
		ghFake.scopeErr = &gh.CommandError{Stderr: "HTTP 404: Not Found\n", ExitCode: 1}
		gitFake := &fakeResolveGit{result: "", err: nil}
		code, _, stderr := runResolveForTest(t, ghFake, gitFake, ResolveOptions{
			PullRequest: 42, ThreadID: "PRRT_unreadable", Reply: "Fixed.", PrintFixingCommit: false,
		})
		if code != 1 || !strings.Contains(stderr, "could not read thread PRRT_unreadable") ||
			!strings.Contains(stderr, "HTTP 404") {
			t.Fatalf("status = %d, stderr = %q, want thread read refusal", code, stderr)
		}
		if resolveCallIndex(ghFake.calls, "addPullRequestReviewThreadReply") >= 0 {
			t.Error("posted a reply after thread read failure")
		}
	})

	t.Run("refuses when the repository cannot be read", func(t *testing.T) {
		t.Parallel()
		ghFake := newFakeResolveGH()
		ghFake.repoErr = &gh.CommandError{Stderr: "HTTP 500\n", ExitCode: 1}
		gitFake := &fakeResolveGit{result: "", err: nil}
		code, _, stderr := runResolveForTest(t, ghFake, gitFake, ResolveOptions{
			PullRequest: 42, ThreadID: "PRRT_abc", Reply: "Fixed.", PrintFixingCommit: false,
		})
		if code != 1 || !strings.Contains(stderr, "could not read the repository") ||
			!strings.Contains(stderr, "HTTP 500") {
			t.Fatalf("status = %d, stderr = %q, want repository read failure", code, stderr)
		}
		if resolveCallIndex(ghFake.calls, "addPullRequestReviewThreadReply") >= 0 {
			t.Error("posted a reply after repository read failure")
		}
	})

	t.Run("missing reply id stops before review lookup", func(t *testing.T) {
		t.Parallel()
		ghFake := newFakeResolveGH()
		ghFake.replyJSON = `{"data":{"addPullRequestReviewThreadReply":{"comment":{"id":"","url":""}}}}`
		gitFake := &fakeResolveGit{result: "", err: nil}
		code, _, stderr := runResolveForTest(t, ghFake, gitFake, ResolveOptions{
			PullRequest: 42, ThreadID: "PRRT_abc", Reply: "Fixed.", PrintFixingCommit: false,
		})
		if code != 1 || !strings.Contains(stderr, "could not read its id") {
			t.Fatalf("status = %d, stderr = %q, want reply id failure", code, stderr)
		}
		if resolveCallIndex(ghFake.calls, "PullRequestReviewComment") >= 0 {
			t.Error("looked up owning review without a reply id")
		}
	})

	t.Run("unreadable owning review reports the hidden reply", func(t *testing.T) {
		t.Parallel()
		ghFake := newFakeResolveGH()
		ghFake.reviewOwnerErr = &gh.CommandError{Stderr: "HTTP 500\n", ExitCode: 1}
		gitFake := &fakeResolveGit{result: "", err: nil}
		code, _, stderr := runResolveForTest(t, ghFake, gitFake, ResolveOptions{
			PullRequest: 42, ThreadID: "PRRT_abc", Reply: "Fixed.", PrintFixingCommit: false,
		})
		if code != 1 || !strings.Contains(stderr, "could not read the review that owns it") ||
			!strings.Contains(stderr, "stays hidden") || !strings.Contains(stderr, "HTTP 500") {
			t.Fatalf("status = %d, stderr = %q, want hidden reply failure", code, stderr)
		}
		if resolveCallIndex(ghFake.calls, "resolveReviewThread") >= 0 {
			t.Error("resolved thread after failing to read owning review")
		}
	})

	t.Run("null owning review node reports the hidden reply", func(t *testing.T) {
		t.Parallel()
		ghFake := newFakeResolveGH()
		ghFake.reviewOwnerJSON = `{"data":{"node":null}}`
		code, _, stderr := runResolveForTest(t, ghFake, &fakeResolveGit{}, ResolveOptions{
			PullRequest: 42, ThreadID: "PRRT_abc", Reply: "Fixed.",
		})
		if code != 1 || !strings.Contains(stderr, "could not read the review that owns it") {
			t.Fatalf("status = %d, stderr = %q, want hidden reply failure", code, stderr)
		}
	})

	t.Run("null pull request review reports the hidden reply", func(t *testing.T) {
		t.Parallel()
		ghFake := newFakeResolveGH()
		ghFake.reviewOwnerJSON = `{"data":{"node":{}}}`
		code, _, stderr := runResolveForTest(t, ghFake, &fakeResolveGit{}, ResolveOptions{
			PullRequest: 42, ThreadID: "PRRT_abc", Reply: "Fixed.",
		})
		if code != 1 || !strings.Contains(stderr, "could not read the review that owns it") {
			t.Fatalf("status = %d, stderr = %q, want hidden reply failure", code, stderr)
		}
	})

	t.Run("malformed owning review response stays unread", func(t *testing.T) {
		t.Parallel()
		ghFake := newFakeResolveGH()
		ghFake.reviewOwnerJSON = `{"data":{"node":{"pullRequestReview":{"id":"PRR_partial","state":"COMMENTED"}},"node":123}}`
		code, _, stderr := runResolveForTest(t, ghFake, &fakeResolveGit{}, ResolveOptions{
			PullRequest: 42, ThreadID: "PRRT_abc", Reply: "Fixed.",
		})
		if code != 1 || !strings.Contains(stderr, "could not read the review that owns it") {
			t.Fatalf("status = %d, stderr = %q, want hidden reply failure", code, stderr)
		}
	})

	t.Run("failed resolve still submits a pending review then fails", func(t *testing.T) {
		t.Parallel()
		ghFake := newFakeResolveGH()
		ghFake.resolveErr = &gh.CommandError{Stderr: "HTTP 500\n", ExitCode: 1}
		gitFake := &fakeResolveGit{result: "", err: nil}
		code, stdout, stderr := runResolveForTest(t, ghFake, gitFake, ResolveOptions{
			PullRequest: 42, ThreadID: "PRRT_abc", Reply: "Fixed.", PrintFixingCommit: false,
		})
		if code != 1 {
			t.Fatalf("status = %d, want 1", code)
		}
		if !strings.Contains(stderr, "could not resolve thread") || !strings.Contains(stderr, "HTTP 500") {
			t.Errorf("stderr = %q, want resolve failure with gh stderr", stderr)
		}
		if !strings.Contains(stdout, "review: submitted PRR_pending") {
			t.Errorf("stdout = %q, want pending review submitted", stdout)
		}
		if strings.Contains(stdout, "reply posted and thread resolved") {
			t.Errorf("stdout reported success after resolve failure: %q", stdout)
		}
		if resolveCallIndex(ghFake.calls, "submitPullRequestReview") < 0 {
			t.Error("pending review not submitted after resolve failure")
		}
	})
}

func TestResolvePrintFixingCommit(t *testing.T) {
	t.Parallel()
	t.Run("prints path and last touching commit without mutating", func(t *testing.T) {
		t.Parallel()
		ghFake := newFakeResolveGH()
		gitFake := &fakeResolveGit{result: "abc1234 fix the guide", err: nil}
		code, stdout, stderr := runResolveForTest(t, ghFake, gitFake, ResolveOptions{
			PullRequest: 42, ThreadID: "PRRT_abc", Reply: "", PrintFixingCommit: true,
		})
		if code != 0 {
			t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
		}
		if !strings.Contains(stdout, "thread: docs/example.md") ||
			!strings.Contains(stdout, "fixing commit: abc1234 fix the guide") {
			t.Errorf("stdout = %q, want thread and fixing commit", stdout)
		}
		for _, needle := range []string{
			"addPullRequestReviewThreadReply", "resolveReviewThread", "submitPullRequestReview",
		} {
			if resolveCallIndex(ghFake.calls, needle) >= 0 {
				t.Errorf("print mode mutated: %s", needle)
			}
		}
		if len(gitFake.calls) != 1 {
			t.Errorf("git calls = %v, want 1", gitFake.calls)
		}
	})
	t.Run("no commit for the path is informational", func(t *testing.T) {
		t.Parallel()
		ghFake := newFakeResolveGH()
		gitFake := &fakeResolveGit{result: "", err: errors.New("no commits")}
		code, stdout, stderr := runResolveForTest(t, ghFake, gitFake, ResolveOptions{
			PullRequest: 42, ThreadID: "PRRT_abc", Reply: "", PrintFixingCommit: true,
		})
		if code != 0 {
			t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
		}
		if !strings.Contains(stdout, "fixing commit: (none for docs/example.md)") {
			t.Errorf("stdout = %q, want none message", stdout)
		}
	})
	t.Run("unknown path is informational", func(t *testing.T) {
		t.Parallel()
		ghFake := newFakeResolveGH()
		ghFake.scopeJSON = `{"data":{"node":{"path":"","pullRequest":{"number":42,"repository":{"nameWithOwner":"inoio/agents-sandbox"}}}}}`
		gitFake := &fakeResolveGit{result: "abc1234 not used", err: nil}
		code, stdout, stderr := runResolveForTest(t, ghFake, gitFake, ResolveOptions{
			PullRequest: 42, ThreadID: "PRRT_abc", Reply: "", PrintFixingCommit: true,
		})
		if code != 0 {
			t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
		}
		if !strings.Contains(stdout, "thread: an unknown path") ||
			!strings.Contains(stdout, "fixing commit: (none for an unknown path)") {
			t.Errorf("stdout = %q, want unknown-path messages", stdout)
		}
		if len(gitFake.calls) != 0 {
			t.Errorf("git calls = %v, want none for unknown path", gitFake.calls)
		}
	})
}

func TestResolveUsageValidation(t *testing.T) {
	t.Parallel()
	for name, options := range map[string]ResolveOptions{
		"bad PR":       {PullRequest: 0, ThreadID: "PRRT_abc", Reply: "Fixed.", PrintFixingCommit: false},
		"empty thread": {PullRequest: 42, ThreadID: "", Reply: "Fixed.", PrintFixingCommit: false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ghFake := newFakeResolveGH()
			gitFake := &fakeResolveGit{result: "", err: nil}
			code, _, stderr := runResolveForTest(t, ghFake, gitFake, options)
			if code != 2 {
				t.Fatalf("status = %d, want 2", code)
			}
			if !strings.HasPrefix(stderr, "pr-review-resolve: ") {
				t.Errorf("stderr = %q, want prefix", stderr)
			}
			if len(ghFake.calls) != 0 {
				t.Errorf("gh calls = %v, want none", ghFake.calls)
			}
		})
	}
}

func TestResolveScopeAndReplyEdges(t *testing.T) {
	t.Parallel()
	t.Run("threadScopeDetails handles missing node and pull request", func(t *testing.T) {
		t.Parallel()
		if owner, number, path := threadScopeDetails(threadScopeResponse{}); owner != "" || number != "" || path != "" {
			t.Fatalf("nil node = %q %q %q", owner, number, path)
		}
		var scope threadScopeResponse
		scope.Data.Node = &struct {
			PullRequest *struct {
				Number     *int `json:"number"`
				Repository *struct {
					NameWithOwner *string `json:"nameWithOwner"`
				} `json:"repository"`
			} `json:"pullRequest"`
			Path string `json:"path"`
		}{PullRequest: nil, Path: "docs/x.md"}
		if owner, number, path := threadScopeDetails(scope); owner != "" || number != "" || path != "docs/x.md" {
			t.Fatalf("nil pull request = %q %q %q", owner, number, path)
		}
		var missingOwner threadScopeResponse
		if err := json.Unmarshal(
			[]byte(`{"data":{"node":{"path":"docs/x.md","pullRequest":{"number":42,"repository":{}}}}}`),
			&missingOwner,
		); err != nil {
			t.Fatalf("unmarshal scope: %v", err)
		}
		if owner, number, path := threadScopeDetails(
			missingOwner,
		); owner != "" || number != "42" ||
			path != "docs/x.md" {
			t.Fatalf("missing owner = %q %q %q", owner, number, path)
		}
	})

	t.Run("unknown repository and pull request display", func(t *testing.T) {
		t.Parallel()
		ghFake := newFakeResolveGH()
		ghFake.scopeJSON = `{"data":{"node":{"path":"docs/x.md","pullRequest":{}}}}`
		code, _, stderr := runResolveForTest(t, ghFake, &fakeResolveGit{}, ResolveOptions{
			PullRequest: 42, ThreadID: "PRRT_abc", Reply: "Fixed.",
		})
		if code != 1 || !strings.Contains(stderr, "an unknown repository") ||
			!strings.Contains(stderr, "an unknown pull request") {
			t.Fatalf("status = %d stderr = %q", code, stderr)
		}
	})

	t.Run("reply post failure reports the thread", func(t *testing.T) {
		t.Parallel()
		ghFake := newFakeResolveGH()
		ghFake.replyErr = &gh.CommandError{Stderr: "HTTP 500\n", ExitCode: 1}
		code, _, stderr := runResolveForTest(t, ghFake, &fakeResolveGit{}, ResolveOptions{
			PullRequest: 42, ThreadID: "PRRT_abc", Reply: "Fixed.",
		})
		if code != 1 || !strings.Contains(stderr, "could not post the reply to thread PRRT_abc") ||
			!strings.Contains(stderr, "HTTP 500") {
			t.Fatalf("status = %d stderr = %q", code, stderr)
		}
	})

	t.Run("pull request one is accepted", func(t *testing.T) {
		t.Parallel()
		ghFake := newFakeResolveGH()
		ghFake.scopeJSON = `{"data":{"node":{"path":"docs/example.md","pullRequest":{"number":1,"repository":{"nameWithOwner":"inoio/agents-sandbox"}}}}}`
		code, _, stderr := runResolveForTest(t, ghFake, &fakeResolveGit{}, ResolveOptions{
			PullRequest: 1, ThreadID: "PRRT_abc", PrintFixingCommit: true,
		})
		if code != 0 {
			t.Fatalf("status = %d, stderr = %q, want 0", code, stderr)
		}
	})
}

func TestResolveUsesDefaultDeps(t *testing.T) {
	binDir := t.TempDir()
	testutil.WriteExecutable(t, filepath.Join(binDir, "gh"), []byte(
		"#!/bin/sh\nprintf 'HTTP 500: fake gh\\n' >&2\nexit 1\n",
	))
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	var stdout, stderr bytes.Buffer
	code := Resolve(context.Background(), ResolveOptions{
		PullRequest: 42, ThreadID: "PRRT_abc", Reply: "Fixed.",
	}, Deps{}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "could not read thread PRRT_abc") {
		t.Fatalf("status = %d stderr = %q, want default gh failure to be reported", code, stderr.String())
	}
}
