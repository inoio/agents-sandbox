package gh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/proc"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

func writeFakeGH(t *testing.T, dir, script string) {
	t.Helper()
	path := filepath.Join(dir, "gh")
	testutil.WriteExecutable(t, path, []byte("#!/bin/sh\n"+script))
}

func TestDefaultRunner(t *testing.T) {
	t.Run("captures stdout trimmed", func(t *testing.T) {
		dir := t.TempDir()
		writeFakeGH(t, dir, "printf '%s\\n\\n' \"$*\"\n")
		t.Setenv("PATH", dir)
		output, err := Default().Run(context.Background(), "pr", "view", "7")
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if output != "pr view 7" {
			t.Fatalf("output = %q, want pr view 7", output)
		}
	})

	t.Run("wraps exit error", func(t *testing.T) {
		dir := t.TempDir()
		writeFakeGH(t, dir, "printf 'gh: failed\\n' >&2\nexit 3\n")
		t.Setenv("PATH", dir)
		output, err := Default().Run(context.Background(), "pr", "view", "7")
		if output != "" {
			t.Fatalf("output = %q, want empty", output)
		}
		procErr, ok := errors.AsType[*proc.Error](err)
		if !ok {
			t.Fatalf("err = %v (%T), want *proc.Error", err, err)
		}
		if procErr.Stderr != "gh: failed\n" || procErr.ExitCode != 3 {
			t.Fatalf("Error = %+v, want stderr and exit status 3", procErr)
		}
	})

	t.Run("preserves stdout on failure", func(t *testing.T) {
		dir := t.TempDir()
		writeFakeGH(t, dir, "printf 'partial\\n\\n'\nprintf 'gh: failed\\n' >&2\nexit 3\n")
		t.Setenv("PATH", dir)
		output, err := Default().Run(context.Background(), "pr", "view", "7")
		if output != "partial" {
			t.Fatalf("output = %q, want partial", output)
		}
		if _, ok := errors.AsType[*proc.Error](err); !ok {
			t.Fatalf("err = %v (%T), want *proc.Error", err, err)
		}
	})

	t.Run("uses default proc options", func(t *testing.T) {
		previous := procRun
		var gotArgv []string
		var gotOpts proc.Options
		procRun = func(_ context.Context, argv []string, opts proc.Options) (proc.Output, error) {
			gotArgv = append([]string(nil), argv...)
			gotOpts = opts
			return proc.Output{Stdout: "out\n"}, nil
		}
		t.Cleanup(func() { procRun = previous })
		output, err := Default().Run(context.Background(), "pr", "view", "7")
		if err != nil || output != "out" {
			t.Fatalf("Run = %q, %v; want out, nil", output, err)
		}
		if got := fmt.Sprint(gotArgv); got != "[gh pr view 7]" {
			t.Fatalf("argv = %s, want [gh pr view 7]", got)
		}
		if gotOpts.Dir != "" || gotOpts.Env != nil || gotOpts.Stdin != nil || gotOpts.Grace != 0 {
			t.Fatalf("options = %+v, want zero options", gotOpts)
		}
	})

	t.Run("unstartable gh reports operational status", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		output, err := Default().Run(context.Background(), "pr", "view", "7")
		if output != "" {
			t.Fatalf("output = %q, want empty", output)
		}
		procErr, ok := errors.AsType[*proc.Error](err)
		if !ok {
			t.Fatalf("err = %v (%T), want *proc.Error", err, err)
		}
		if procErr.ExitCode != 2 {
			t.Fatalf("ExitCode = %d, want 2", procErr.ExitCode)
		}
		if !strings.Contains(procErr.Stderr, "gh") {
			t.Fatalf("Stderr = %q, want startup diagnostic", procErr.Stderr)
		}
	})

	t.Run("signaled gh reports status one", func(t *testing.T) {
		dir := t.TempDir()
		writeFakeGH(t, dir, "kill -KILL $$\n")
		t.Setenv("PATH", dir)
		output, err := Default().Run(context.Background(), "pr", "view", "7")
		if output != "" {
			t.Fatalf("output = %q, want empty", output)
		}
		procErr, ok := errors.AsType[*proc.Error](err)
		if !ok {
			t.Fatalf("err = %v (%T), want *proc.Error", err, err)
		}
		if procErr.ExitCode != 1 || !procErr.Signaled {
			t.Fatalf("Error = %+v, want signaled status 1", procErr)
		}
	})

	t.Run("context cancellation kills the gh group", func(t *testing.T) {
		dir := t.TempDir()
		writeFakeGH(t, dir, "printf 'blocked\\n' >&2\nwhile :; do :; done\n")
		t.Setenv("PATH", dir)
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		started := time.Now()
		_, err := Default().Run(ctx, "api", "repos/{owner}/{repo}")
		if err == nil {
			t.Fatal("expected cancellation error")
		}
		elapsed := time.Since(started)
		if elapsed < 50*time.Millisecond {
			t.Fatalf("Run returned after %s, before the 100ms deadline", elapsed)
		}
		if elapsed > 3*time.Second {
			t.Fatalf("Run took %s after cancellation", elapsed)
		}
		if !strings.Contains(proc.Stderr(err), "blocked") {
			t.Fatalf("Stderr = %q, want blocked diagnostic", proc.Stderr(err))
		}
	})
}

func TestRunJSON(t *testing.T) {
	var calls [][]string
	runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, append([]string(nil), args...))
		return `{"number":7}`, nil
	})
	var target struct {
		Number int `json:"number"`
	}
	if err := RunJSON(context.Background(), runner, &target, "pr", "view", "7"); err != nil {
		t.Fatalf("RunJSON: %v", err)
	}
	if target.Number != 7 {
		t.Fatalf("Number = %d, want 7", target.Number)
	}
	if got := fmt.Sprint(calls); got != "[[pr view 7]]" {
		t.Fatalf("calls = %s, want [[pr view 7]]", got)
	}

	blank := RunnerFunc(func(context.Context, ...string) (string, error) { return " \n", nil })
	if err := RunJSON(
		context.Background(),
		blank,
		&target,
		"api",
		"user",
	); err == nil ||
		err.Error() != "gh returned no JSON" {
		t.Fatalf("RunJSON blank error = %v, want gh returned no JSON", err)
	}

	invalid := RunnerFunc(func(context.Context, ...string) (string, error) { return "{not json", nil })
	if err := RunJSON(context.Background(), invalid, &target, "api", "user"); err == nil {
		t.Fatal("RunJSON accepted invalid JSON")
	}

	wantErr := errors.New("gh failed")
	failing := RunnerFunc(func(context.Context, ...string) (string, error) { return "", wantErr })
	if err := RunJSON(context.Background(), failing, &target, "api", "user"); !errors.Is(err, wantErr) {
		t.Fatalf("RunJSON error = %v, want %v", err, wantErr)
	}
}

func TestAPIPaginatedSlurp(t *testing.T) {
	var calls [][]string
	runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, append([]string(nil), args...))
		return `[[{"name":"a"}],[{"name":"b"}]]`, nil
	})
	labels, err := APIPaginatedSlurp[Label](
		context.Background(),
		runner,
		"repos/{owner}/{repo}/labels",
		"--method",
		"GET",
	)
	if err != nil {
		t.Fatalf("APIPaginatedSlurp: %v", err)
	}
	if len(labels) != 2 || labels[0].Name != "a" || labels[1].Name != "b" {
		t.Fatalf("labels = %+v, want a and b", labels)
	}
	wantCall := "[[api repos/{owner}/{repo}/labels --paginate --slurp --method GET]]"
	if got := fmt.Sprint(calls); got != wantCall {
		t.Fatalf("calls = %s, want %s", got, wantCall)
	}

	wantErr := errors.New("page failed")
	failing := RunnerFunc(func(context.Context, ...string) (string, error) { return "", wantErr })
	if _, err := APIPaginatedSlurp[Label](context.Background(), failing, "repos/x"); !errors.Is(err, wantErr) {
		t.Fatalf("error = %v, want %v", err, wantErr)
	}
	invalid := RunnerFunc(func(context.Context, ...string) (string, error) { return `{"not":"pages"}`, nil })
	if _, err := APIPaginatedSlurp[Label](context.Background(), invalid, "repos/x"); err == nil {
		t.Fatal("APIPaginatedSlurp accepted invalid pages")
	}
}

func TestAPIPaginatedRaw(t *testing.T) {
	var calls [][]string
	runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, append([]string(nil), args...))
		return `[{"name":"a"},{"name":"b"}][{"name":"c"}]`, nil
	})
	labels, err := APIPaginatedRaw[Label](context.Background(), runner, "repos/{owner}/{repo}/labels")
	if err != nil {
		t.Fatalf("APIPaginatedRaw: %v", err)
	}
	if len(labels) != 3 || labels[0].Name != "a" || labels[2].Name != "c" {
		t.Fatalf("labels = %+v, want a b c", labels)
	}
	if got := fmt.Sprint(calls); got != "[[api repos/{owner}/{repo}/labels --paginate]]" {
		t.Fatalf("calls = %s", got)
	}

	empty := RunnerFunc(func(context.Context, ...string) (string, error) { return "", nil })
	labels, err = APIPaginatedRaw[Label](context.Background(), empty, "repos/x")
	if err != nil {
		t.Fatalf("empty APIPaginatedRaw: %v", err)
	}
	if len(labels) != 0 {
		t.Fatalf("labels = %+v, want empty", labels)
	}

	truncated := RunnerFunc(func(context.Context, ...string) (string, error) { return `[{"name":"a"}][{"nam`, nil })
	if _, err := APIPaginatedRaw[Label](context.Background(), truncated, "repos/x"); err == nil {
		t.Fatal("APIPaginatedRaw accepted a truncated page")
	}
}

func TestGraphQL(t *testing.T) {
	var calls [][]string
	runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, append([]string(nil), args...))
		return `{"data":{"repository":{"pullRequest":{"number":7}}}}`, nil
	})
	var target struct {
		Data struct {
			Repository struct {
				PullRequest struct {
					Number int `json:"number"`
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
	}
	err := GraphQLJSON(context.Background(), runner, &target, "query Q",
		TypedVar("owner", "{owner}"), StringVar("cursor", "abc"))
	if err != nil {
		t.Fatalf("GraphQLJSON: %v", err)
	}
	if target.Data.Repository.PullRequest.Number != 7 {
		t.Fatalf("number = %d, want 7", target.Data.Repository.PullRequest.Number)
	}
	wantCall := "[[api graphql -f query=query Q -F owner={owner} -f cursor=abc]]"
	if got := fmt.Sprint(calls); got != wantCall {
		t.Fatalf("calls = %s, want %s", got, wantCall)
	}

	output, err := GraphQL(context.Background(), runner, "query Q")
	if err != nil {
		t.Fatalf("GraphQL: %v", err)
	}
	if !strings.Contains(output, `"number":7`) {
		t.Fatalf("GraphQL output = %q", output)
	}

	invalid := RunnerFunc(func(context.Context, ...string) (string, error) { return "nope", nil })
	if err := GraphQLJSON(context.Background(), invalid, &target, "query Q"); err == nil {
		t.Fatal("GraphQLJSON accepted invalid JSON")
	}
}

func TestCombined(t *testing.T) {
	t.Run("success returns stdout", func(t *testing.T) {
		runner := RunnerFunc(func(context.Context, ...string) (string, error) { return "ok", nil })
		output, err := Combined(context.Background(), runner, "pr", "view", "7")
		if err != nil || output != "ok" {
			t.Fatalf("Combined = %q, %v", output, err)
		}
	})

	t.Run("failure joins stdout and stderr", func(t *testing.T) {
		runner := RunnerFunc(func(context.Context, ...string) (string, error) {
			return "partial", &proc.Error{Stderr: "boom\n", ExitCode: 2}
		})
		output, err := Combined(context.Background(), runner, "pr", "view", "7")
		if output != "partial\nboom\n" {
			t.Fatalf("Combined output = %q", output)
		}
		if proc.ExitStatus(err) != 2 {
			t.Fatalf("ExitStatus = %d, want 2", proc.ExitStatus(err))
		}
	})

	t.Run("failure with empty stdout returns stderr", func(t *testing.T) {
		runner := RunnerFunc(func(context.Context, ...string) (string, error) {
			return "", &proc.Error{Stderr: "boom\n", ExitCode: 2}
		})
		output, err := Combined(context.Background(), runner, "pr", "view", "7")
		if output != "boom\n" || err == nil {
			t.Fatalf("Combined = %q, %v", output, err)
		}
	})
}

func TestDefaultRunnerReportsPackageFallbackWithoutStderr(t *testing.T) {
	dir := t.TempDir()
	writeFakeGH(t, dir, "exit 5\n")
	t.Setenv("PATH", dir)
	_, err := Default().Run(context.Background(), "pr", "view", "7")
	if err == nil {
		t.Fatal("Run succeeded, want failure")
	}
	if got := err.Error(); got != "gh exited with status 5" {
		t.Fatalf("Error() = %q, want gh exited with status 5", got)
	}
	if got := proc.Stderr(err); got != "" {
		t.Fatalf("Stderr = %q, want empty", got)
	}
	if got := proc.ExitStatus(err); got != 5 {
		t.Fatalf("ExitStatus = %d, want 5", got)
	}
}

func TestDefaultRunnerPassesProcErrorThroughUnchanged(t *testing.T) {
	for _, tt := range []struct {
		name    string
		wantErr *proc.Error
	}{
		{name: "normal failure", wantErr: &proc.Error{Stderr: "HTTP 404: Not Found\n", ExitCode: 1}},
		{
			name:    "signaled failure",
			wantErr: &proc.Error{Stderr: "HTTP 404: Not Found\n", ExitCode: 137, Signaled: true},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			previous := procRun
			procRun = func(context.Context, []string, proc.Options) (proc.Output, error) {
				return proc.Output{Stdout: "out\n"}, tt.wantErr
			}
			t.Cleanup(func() { procRun = previous })
			output, err := Default().Run(context.Background(), "pr", "view", "7")
			if output != "out" {
				t.Fatalf("output = %q, want out", output)
			}
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want unchanged error %v", err, tt.wantErr)
			}
			procErr, ok := errors.AsType[*proc.Error](err)
			if !ok {
				t.Fatalf("err = %v (%T), want *proc.Error", err, err)
			}
			if procErr.Stderr != tt.wantErr.Stderr ||
				procErr.ExitCode != tt.wantErr.ExitCode ||
				procErr.Signaled != tt.wantErr.Signaled {
				t.Fatalf("Error = %+v, want %+v", procErr, tt.wantErr)
			}
			if procErr.Name != "gh" {
				t.Fatalf("Name = %q, want gh", procErr.Name)
			}
		})
	}
}

func TestDefaultRunnerPropagatesNonProcError(t *testing.T) {
	previous := procRun
	procRun = func(context.Context, []string, proc.Options) (proc.Output, error) {
		return proc.Output{Stdout: "out\n"}, errors.New("plain failure")
	}
	t.Cleanup(func() { procRun = previous })
	output, err := Default().Run(context.Background(), "pr", "view", "7")
	if output != "out" || err == nil || err.Error() != "plain failure" {
		t.Fatalf("Run = %q, %v; want out and plain failure", output, err)
	}
}

func TestCombinedPropagatesPlainErrorWithoutStderr(t *testing.T) {
	wantErr := errors.New("plain failure")
	runner := RunnerFunc(func(context.Context, ...string) (string, error) {
		return "partial", wantErr
	})
	output, err := Combined(context.Background(), runner, "pr", "view", "7")
	if output != "partial" || !errors.Is(err, wantErr) {
		t.Fatalf("Combined = %q, %v; want partial and %v", output, err, wantErr)
	}
}

func TestAPIPaginatedRawRunnerError(t *testing.T) {
	wantErr := errors.New("page read failed")
	runner := RunnerFunc(func(context.Context, ...string) (string, error) {
		return "", wantErr
	})
	if _, err := APIPaginatedRaw[Label](context.Background(), runner, "repos/x"); !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
}

func TestGraphQLJSONErrors(t *testing.T) {
	wantErr := errors.New("graphql failed")
	failing := RunnerFunc(func(context.Context, ...string) (string, error) {
		return "", wantErr
	})
	var target map[string]any
	if err := GraphQLJSON(context.Background(), failing, &target, "query Q"); !errors.Is(err, wantErr) {
		t.Fatalf("GraphQLJSON error = %v, want %v", err, wantErr)
	}
	blank := RunnerFunc(func(context.Context, ...string) (string, error) {
		return " ", nil
	})
	if err := GraphQLJSON(
		context.Background(),
		blank,
		&target,
		"query Q",
	); err == nil ||
		err.Error() != "gh returned no JSON" {
		t.Fatalf("GraphQLJSON blank error = %v, want gh returned no JSON", err)
	}
}

func TestAccountRepoAndHeadQueries(t *testing.T) {
	t.Run("account login", func(t *testing.T) {
		var gotArgs string
		runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
			gotArgs = fmt.Sprint(args)
			return `{"login":"runner"}`, nil
		})
		login, err := AccountLogin(context.Background(), runner)
		if err != nil || login != "runner" {
			t.Fatalf("AccountLogin = %q, %v", login, err)
		}
		if gotArgs != "[api user]" {
			t.Fatalf("args = %s, want [api user]", gotArgs)
		}
	})

	t.Run("repository name", func(t *testing.T) {
		var gotArgs string
		runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
			gotArgs = fmt.Sprint(args)
			return `{"nameWithOwner":"inoio/agents-sandbox"}`, nil
		})
		name, err := RepoNameWithOwner(context.Background(), runner)
		if err != nil || name != "inoio/agents-sandbox" {
			t.Fatalf("RepoNameWithOwner = %q, %v", name, err)
		}
		if gotArgs != "[repo view --json nameWithOwner]" {
			t.Fatalf("args = %s", gotArgs)
		}
	})

	t.Run("pull request head", func(t *testing.T) {
		var gotArgs string
		runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
			gotArgs = fmt.Sprint(args)
			return `{"headRefOid":"abc123"}`, nil
		})
		head, err := PullRequestHead(context.Background(), runner, 7)
		if err != nil || head != "abc123" {
			t.Fatalf("PullRequestHead = %q, %v", head, err)
		}
		if gotArgs != "[pr view 7 --json headRefOid]" {
			t.Fatalf("args = %s", gotArgs)
		}
	})
}

func TestReviewsDecode(t *testing.T) {
	var gotArgs string
	runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		gotArgs = fmt.Sprint(args)
		return `[[{"id":11,"user":{"login":"coderabbitai[bot]","type":"Bot"},"state":"COMMENTED","body":"finding","commit_id":"abc","submitted_at":"2026-01-02T03:04:05Z","html_url":"https://example/11"}]]`, nil
	})
	reviews, err := Reviews(context.Background(), runner, 7)
	if err != nil {
		t.Fatalf("Reviews: %v", err)
	}
	if len(reviews) != 1 {
		t.Fatalf("reviews = %+v, want one", reviews)
	}
	review := reviews[0]
	if review.ID != 11 || review.Login() != "coderabbitai[bot]" || review.State != "COMMENTED" ||
		review.Body != "finding" || review.CommitID != "abc" ||
		review.SubmittedAt != "2026-01-02T03:04:05Z" || review.HTMLURL == "" {
		t.Fatalf("review = %+v", review)
	}
	if gotArgs != "[api repos/{owner}/{repo}/pulls/7/reviews --paginate --slurp]" {
		t.Fatalf("args = %s", gotArgs)
	}
}

func TestIssueCollectionsDecode(t *testing.T) {
	runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		call := fmt.Sprint(args)
		switch {
		case strings.Contains(call, "/issues/7/comments"):
			return `[[{"id":1,"user":{"login":"alice"},"body":"hi","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z","html_url":"https://example/c1"}]]`, nil
		case strings.Contains(call, "/pulls/7/files"):
			return `[[{"filename":"a.go","previous_filename":"b.go"}]]`, nil
		case strings.Contains(call, "/issues/7/events"):
			return `[{"event":"labeled","label":{"name":"review-ready"},"actor":{"login":"alice"},"created_at":"2026-01-01T00:00:00Z","issue":{"html_url":"https://example/7","pull_request":{"url":"https://api/7"}}}]`, nil
		default:
			t.Fatalf("unexpected gh call: %s", call)
			return "", nil
		}
	})
	comments, err := IssueComments(context.Background(), runner, 7)
	if err != nil || len(comments) != 1 || comments[0].User.Login != "alice" || comments[0].Body != "hi" {
		t.Fatalf("IssueComments = %+v, %v", comments, err)
	}
	files, err := ChangedFiles(context.Background(), runner, 7)
	if err != nil || len(files) != 1 || files[0].Filename != "a.go" || files[0].PreviousFilename != "b.go" {
		t.Fatalf("ChangedFiles = %+v, %v", files, err)
	}
	events, err := APIPaginatedRaw[IssueEvent](
		context.Background(),
		runner,
		"repos/{owner}/{repo}/issues/7/events",
	)
	if err != nil || len(events) != 1 || events[0].Event != "labeled" ||
		events[0].Label.Name != "review-ready" || events[0].Actor.Login != "alice" ||
		events[0].Issue.HTMLURL != "https://example/7" || events[0].Issue.PullRequest == nil {
		t.Fatalf("IssueEvents = %+v, %v", events, err)
	}
}

func TestReviewLoginFallsBackToAuthor(t *testing.T) {
	var review Review
	if err := json.Unmarshal([]byte(`{"author":{"login":"bob"}}`), &review); err != nil {
		t.Fatalf("unmarshal review: %v", err)
	}
	if got := review.Login(); got != "bob" {
		t.Fatalf("Login = %q, want bob", got)
	}
}

func TestTypeQueriesPropagateErrors(t *testing.T) {
	wantErr := errors.New("gh failed")
	failing := RunnerFunc(func(context.Context, ...string) (string, error) {
		return "", wantErr
	})
	if _, err := AccountLogin(context.Background(), failing); !errors.Is(err, wantErr) {
		t.Fatalf("AccountLogin error = %v, want %v", err, wantErr)
	}
	if _, err := CollaboratorPermission(context.Background(), failing, "alice"); !errors.Is(err, wantErr) {
		t.Fatalf("CollaboratorPermission error = %v, want %v", err, wantErr)
	}
	if _, err := RepoNameWithOwner(context.Background(), failing); !errors.Is(err, wantErr) {
		t.Fatalf("RepoNameWithOwner error = %v, want %v", err, wantErr)
	}
	if _, err := PullRequestHead(context.Background(), failing, 7); !errors.Is(err, wantErr) {
		t.Fatalf("PullRequestHead error = %v, want %v", err, wantErr)
	}
}

func TestPullRequestHeadAndBase(t *testing.T) {
	t.Run("decodes state head and base without a stack", func(t *testing.T) {
		var calls [][]string
		runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
			calls = append(calls, append([]string(nil), args...))
			switch {
			case args[0] == "pr":
				return `{"headRefOid":"abc123","baseRefName":"main","state":"OPEN"}`, nil
			case strings.Contains(args[1], "/pulls/"):
				return `{"stack":null}`, nil
			default:
				return "", fmt.Errorf("unexpected gh call: %v", args)
			}
		})
		ref, err := PullRequestHeadAndBase(context.Background(), runner, 7)
		if err != nil {
			t.Fatalf("PullRequestHeadAndBase: %v", err)
		}
		if ref.State != "OPEN" || ref.HeadSHA != "abc123" || ref.BaseRef != "main" {
			t.Fatalf("PullRequestRef = %+v", ref)
		}
		wantCalls := "[[pr view 7 --json headRefOid,baseRefName,state] " +
			"[api repos/{owner}/{repo}/pulls/7]]"
		if got := fmt.Sprint(calls); got != wantCalls {
			t.Fatalf("calls = %s, want %s", got, wantCalls)
		}
	})

	t.Run("decodes a closed state", func(t *testing.T) {
		runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
			if args[0] == "pr" {
				return `{"headRefOid":"abc123","baseRefName":"main","state":"CLOSED"}`, nil
			}
			return `{"stack":null}`, nil
		})
		ref, err := PullRequestHeadAndBase(context.Background(), runner, 7)
		if err != nil {
			t.Fatalf("PullRequestHeadAndBase: %v", err)
		}
		if ref.State != "CLOSED" {
			t.Fatalf("State = %q, want CLOSED", ref.State)
		}
	})

	t.Run("propagates pr view errors", func(t *testing.T) {
		wantErr := errors.New("gh failed")
		runner := RunnerFunc(func(context.Context, ...string) (string, error) {
			return "", wantErr
		})
		if _, err := PullRequestHeadAndBase(context.Background(), runner, 7); !errors.Is(err, wantErr) {
			t.Fatalf("error = %v, want %v", err, wantErr)
		}
	})

	t.Run("propagates malformed pr view JSON", func(t *testing.T) {
		runner := RunnerFunc(func(context.Context, ...string) (string, error) {
			return "{not json", nil
		})
		if _, err := PullRequestHeadAndBase(context.Background(), runner, 7); err == nil {
			t.Fatal("PullRequestHeadAndBase accepted malformed JSON")
		}
	})
}

func TestPullRequestHeadAndBaseStack(t *testing.T) {
	t.Run("stack without a number falls back to baseRefName", func(t *testing.T) {
		runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
			switch {
			case args[0] == "pr":
				return `{"headRefOid":"abc123","baseRefName":"release/1.0","state":"OPEN"}`, nil
			case strings.Contains(args[1], "/pulls/"):
				return `{"stack":{"number":null}}`, nil
			default:
				return "", fmt.Errorf("unexpected gh call: %v", args)
			}
		})
		ref, err := PullRequestHeadAndBase(context.Background(), runner, 7)
		if err != nil {
			t.Fatalf("PullRequestHeadAndBase: %v", err)
		}
		if ref.BaseRef != "release/1.0" {
			t.Fatalf("BaseRef = %q, want release/1.0", ref.BaseRef)
		}
	})

	t.Run("native stack resolves the trunk base", func(t *testing.T) {
		var calls [][]string
		runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
			calls = append(calls, append([]string(nil), args...))
			switch {
			case args[0] == "pr":
				return `{"headRefOid":"abc123","baseRefName":"feat-b","state":"OPEN"}`, nil
			case strings.Contains(args[1], "/pulls/7"):
				return `{"stack":{"number":900}}`, nil
			case strings.Contains(args[1], "/stacks/900"):
				return `{"base":{"ref":"main"}}`, nil
			default:
				return "", fmt.Errorf("unexpected gh call: %v", args)
			}
		})
		ref, err := PullRequestHeadAndBase(context.Background(), runner, 7)
		if err != nil {
			t.Fatalf("PullRequestHeadAndBase: %v", err)
		}
		if ref.HeadSHA != "abc123" || ref.BaseRef != "main" {
			t.Fatalf("PullRequestRef = %+v, want trunk base main", ref)
		}
		wantCalls := "[[pr view 7 --json headRefOid,baseRefName,state] " +
			"[api repos/{owner}/{repo}/pulls/7] [api repos/{owner}/{repo}/stacks/900]]"
		if got := fmt.Sprint(calls); got != wantCalls {
			t.Fatalf("calls = %s, want %s", got, wantCalls)
		}
	})

	t.Run("propagates stack lookup errors", func(t *testing.T) {
		wantErr := errors.New("gh failed")
		runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
			if args[0] == "pr" {
				return `{"headRefOid":"abc123","baseRefName":"feat-b","state":"OPEN"}`, nil
			}
			return "", wantErr
		})
		if _, err := PullRequestHeadAndBase(context.Background(), runner, 7); !errors.Is(err, wantErr) {
			t.Fatalf("error = %v, want %v", err, wantErr)
		}
	})

	t.Run("propagates stack read errors", func(t *testing.T) {
		wantErr := errors.New("gh failed")
		runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
			switch {
			case args[0] == "pr":
				return `{"headRefOid":"abc123","baseRefName":"feat-b","state":"OPEN"}`, nil
			case strings.Contains(args[1], "/pulls/7"):
				return `{"stack":{"number":900}}`, nil
			default:
				return "", wantErr
			}
		})
		if _, err := PullRequestHeadAndBase(context.Background(), runner, 7); !errors.Is(err, wantErr) {
			t.Fatalf("error = %v, want %v", err, wantErr)
		}
	})

	t.Run("rejects an empty stack base", func(t *testing.T) {
		runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
			switch {
			case args[0] == "pr":
				return `{"headRefOid":"abc123","baseRefName":"feat-b","state":"OPEN"}`, nil
			case strings.Contains(args[1], "/pulls/7"):
				return `{"stack":{"number":900}}`, nil
			default:
				return `{"base":{"ref":""}}`, nil
			}
		})
		if _, err := PullRequestHeadAndBase(
			context.Background(),
			runner,
			7,
		); err == nil || err.Error() != "stack base branch is empty" {
			t.Fatalf("error = %v, want stack base branch is empty", err)
		}
	})
}

func TestPullRequestBase(t *testing.T) {
	var gotArgs string
	runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		gotArgs = fmt.Sprint(args)
		return `{"baseRefName":"main"}`, nil
	})
	base, err := PullRequestBase(context.Background(), runner, 7)
	if err != nil || base != "main" {
		t.Fatalf("PullRequestBase = %q, %v", base, err)
	}
	if gotArgs != "[pr view 7 --json baseRefName]" {
		t.Fatalf("args = %s", gotArgs)
	}
	wantErr := errors.New("gh failed")
	failing := RunnerFunc(func(context.Context, ...string) (string, error) {
		return "", wantErr
	})
	if _, err := PullRequestBase(context.Background(), failing, 7); !errors.Is(err, wantErr) {
		t.Fatalf("error = %v, want %v", err, wantErr)
	}
}

func TestBranchRequiredStatusChecks(t *testing.T) {
	t.Run("unions sorts dedupes and filters rule types across pages", func(t *testing.T) {
		var gotArgs string
		runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
			gotArgs = fmt.Sprint(args)
			return `[
				[
					{"type":"deletion","parameters":{"required_status_checks":[{"context":"ignored"}]}},
					{"type":"required_status_checks","parameters":{"required_status_checks":[
						{"context":"test","integration_id":15368},
						{"context":"test","integration_id":15368},
						{"context":"lint","integration_id":15368}
					]}}
				],
				[
					{"type":"required_status_checks","parameters":{"required_status_checks":[
						{"context":"hermetic"},
						{"context":"integration (docker build)"}
					]}}
				]
			]`, nil
		})
		checks, err := BranchRequiredStatusChecks(context.Background(), runner, "release/1.2")
		if err != nil {
			t.Fatalf("BranchRequiredStatusChecks: %v", err)
		}
		want := []RequiredStatusCheck{
			{Context: "hermetic", IntegrationID: 0},
			{Context: "integration (docker build)", IntegrationID: 0},
			{Context: "lint", IntegrationID: 15368},
			{Context: "test", IntegrationID: 15368},
		}
		if !slices.Equal(checks, want) {
			t.Fatalf("checks = %v, want %v", checks, want)
		}
		if gotArgs != "[api repos/{owner}/{repo}/rules/branches/release%2F1.2 --paginate --slurp]" {
			t.Fatalf("args = %s", gotArgs)
		}
	})

	t.Run("keeps distinct pinned producers for the same context sorted", func(t *testing.T) {
		runner := RunnerFunc(func(context.Context, ...string) (string, error) {
			return `[[{"type":"required_status_checks","parameters":{"required_status_checks":[
				{"context":"lint","integration_id":200},
				{"context":"lint","integration_id":100}
			]}}]]`, nil
		})
		checks, err := BranchRequiredStatusChecks(context.Background(), runner, "main")
		if err != nil {
			t.Fatalf("BranchRequiredStatusChecks: %v", err)
		}
		want := []RequiredStatusCheck{
			{Context: "lint", IntegrationID: 100},
			{Context: "lint", IntegrationID: 200},
		}
		if !slices.Equal(checks, want) {
			t.Fatalf("checks = %v, want %v", checks, want)
		}
	})

	t.Run("no matching rules returns empty", func(t *testing.T) {
		runner := RunnerFunc(func(context.Context, ...string) (string, error) {
			return `[[{"type":"deletion"}]]`, nil
		})
		checks, err := BranchRequiredStatusChecks(context.Background(), runner, "main")
		if err != nil || len(checks) != 0 {
			t.Fatalf("checks = %v, %v; want empty, nil", checks, err)
		}
	})

	t.Run("rejects malformed and empty context", func(t *testing.T) {
		cases := map[string]string{
			"malformed":     `{`,
			"empty context": `[[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":""}]}}]]`,
			"number":        `[[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":5}]}}]]`,
		}
		for name, body := range cases {
			t.Run(name, func(t *testing.T) {
				runner := RunnerFunc(func(context.Context, ...string) (string, error) {
					return body, nil
				})
				if _, err := BranchRequiredStatusChecks(context.Background(), runner, "main"); err == nil {
					t.Fatalf("BranchRequiredStatusChecks accepted %s", body)
				}
			})
		}
	})

	t.Run("propagates API errors", func(t *testing.T) {
		wantErr := errors.New("gh failed")
		runner := RunnerFunc(func(context.Context, ...string) (string, error) {
			return "", wantErr
		})
		if _, err := BranchRequiredStatusChecks(context.Background(), runner, "main"); !errors.Is(err, wantErr) {
			t.Fatalf("error = %v, want %v", err, wantErr)
		}
	})
}

func TestCompareRequiredStatusChecks(t *testing.T) {
	cases := []struct {
		name string
		a, b RequiredStatusCheck
		want int
	}{
		{
			name: "context less",
			a:    RequiredStatusCheck{Context: "lint", IntegrationID: 1},
			b:    RequiredStatusCheck{Context: "test", IntegrationID: 0},
			want: -1,
		},
		{
			name: "context greater",
			a:    RequiredStatusCheck{Context: "test", IntegrationID: 0},
			b:    RequiredStatusCheck{Context: "lint", IntegrationID: 1},
			want: 1,
		},
		{
			name: "same context lower app id",
			a:    RequiredStatusCheck{Context: "lint", IntegrationID: 100},
			b:    RequiredStatusCheck{Context: "lint", IntegrationID: 200},
			want: -1,
		},
		{
			name: "same context higher app id",
			a:    RequiredStatusCheck{Context: "lint", IntegrationID: 200},
			b:    RequiredStatusCheck{Context: "lint", IntegrationID: 100},
			want: 1,
		},
		{
			name: "equal",
			a:    RequiredStatusCheck{Context: "lint", IntegrationID: 100},
			b:    RequiredStatusCheck{Context: "lint", IntegrationID: 100},
			want: 0,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := compareRequiredStatusChecks(testCase.a, testCase.b); got != testCase.want {
				t.Fatalf("compareRequiredStatusChecks() = %d, want %d", got, testCase.want)
			}
		})
	}
}

func TestCollaboratorPermission(t *testing.T) {
	var gotArgs string
	runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		gotArgs = fmt.Sprint(args)
		return `{"permission":"admin"}`, nil
	})
	permission, err := CollaboratorPermission(context.Background(), runner, "alice")
	if err != nil || permission != "admin" {
		t.Fatalf("CollaboratorPermission = %q, %v", permission, err)
	}
	if gotArgs != "[api repos/{owner}/{repo}/collaborators/alice/permission]" {
		t.Fatalf("args = %s", gotArgs)
	}
}
