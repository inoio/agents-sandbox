package gh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/proc"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

func TestCommandError(t *testing.T) {
	if got := (&CommandError{Stderr: " gh: boom\n", ExitCode: 3}).Error(); got != "gh: boom" {
		t.Fatalf("Error() = %q, want trimmed stderr", got)
	}
	if got := (&CommandError{ExitCode: 7}).Error(); got != "gh exited with status 7" {
		t.Fatalf("Error() = %q, want status message", got)
	}
}

func TestErrorHelpers(t *testing.T) {
	wrapped := fmt.Errorf("wrap: %w", &CommandError{Stderr: "gh: bad", ExitCode: 4})
	if got := Stderr(wrapped); got != "gh: bad" {
		t.Fatalf("Stderr = %q, want stderr", got)
	}
	if got := ExitStatus(wrapped); got != 4 {
		t.Fatalf("ExitStatus = %d, want 4", got)
	}

	procWrapped := fmt.Errorf("wrap: %w", &proc.Error{Stderr: "proc bad", ExitCode: 6})
	if got := Stderr(procWrapped); got != "proc bad" {
		t.Fatalf("Stderr(proc) = %q, want proc bad", got)
	}
	if got := ExitStatus(procWrapped); got != 6 {
		t.Fatalf("ExitStatus(proc) = %d, want 6", got)
	}

	if got := Stderr(errors.New("plain")); got != "" {
		t.Fatalf("Stderr(plain) = %q, want empty", got)
	}
	if got := ExitStatus(errors.New("plain")); got != 1 {
		t.Fatalf("ExitStatus(plain) = %d, want 1", got)
	}
	for _, status := range []int{0, -3} {
		if got := ExitStatus(&CommandError{ExitCode: status}); got != 1 {
			t.Fatalf("ExitStatus(%d) = %d, want 1", status, got)
		}
		if got := ExitStatus(&proc.Error{ExitCode: status}); got != 1 {
			t.Fatalf("ExitStatus(proc %d) = %d, want 1", status, got)
		}
	}

	exitErr := &exec.ExitError{Stderr: []byte("child stderr")}
	if got := Stderr(exitErr); got != "child stderr" {
		t.Fatalf("Stderr(exec.ExitError) = %q, want child stderr", got)
	}
	if got := ExitStatus(exitErr); got != 1 {
		t.Fatalf("ExitStatus(zero exec.ExitError) = %d, want 1", got)
	}
}

func TestErrorHelpersExecExitErrorStatus(t *testing.T) {
	binary := testBinary(t)
	command := exec.Command(binary, "-test.run=^TestGHHelperProcess$")
	//testenv:allow the re-exec'd helper child inherits the parent environment
	command.Env = append(os.Environ(), "GH_HELPER_EXIT=7")
	err := command.Run()
	if err == nil {
		t.Fatal("expected helper process to fail")
	}
	if got := ExitStatus(err); got != 7 {
		t.Fatalf("ExitStatus = %d, want 7", got)
	}

	command = exec.Command(binary, "-test.run=^TestGHHelperProcess$")
	//testenv:allow the re-exec'd helper child inherits the parent environment
	command.Env = append(os.Environ(), "GH_HELPER_EXIT=signal")
	err = command.Run()
	if err == nil {
		t.Fatal("expected signaled helper process to fail")
	}
	if got := ExitStatus(err); got != 1 {
		t.Fatalf("ExitStatus(signaled) = %d, want 1", got)
	}
}

func TestGHHelperProcess(t *testing.T) {
	mode := os.Getenv("GH_HELPER_EXIT") //testenv:allow reads the helper-process guard the child sets
	switch mode {
	case "7":
		os.Exit(7)
	case "signal":
		process, err := os.FindProcess(os.Getpid())
		if err == nil {
			_ = process.Kill()
		}
		os.Exit(0)
	}
	t.Skip("helper process only")
}

func testBinary(t *testing.T) string {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	return binary
}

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
		commandErr, ok := errors.AsType[*CommandError](err)
		if !ok {
			t.Fatalf("err = %v (%T), want *CommandError", err, err)
		}
		if commandErr.Stderr != "gh: failed\n" || commandErr.ExitCode != 3 {
			t.Fatalf("CommandError = %+v, want stderr and exit status 3", commandErr)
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
		if _, ok := errors.AsType[*CommandError](err); !ok {
			t.Fatalf("err = %v (%T), want *CommandError", err, err)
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
		commandErr, ok := errors.AsType[*CommandError](err)
		if !ok {
			t.Fatalf("err = %v (%T), want *CommandError", err, err)
		}
		if commandErr.ExitCode != 2 {
			t.Fatalf("ExitCode = %d, want 2", commandErr.ExitCode)
		}
		if !strings.Contains(commandErr.Stderr, "gh") {
			t.Fatalf("Stderr = %q, want startup diagnostic", commandErr.Stderr)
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
		commandErr, ok := errors.AsType[*CommandError](err)
		if !ok {
			t.Fatalf("err = %v (%T), want *CommandError", err, err)
		}
		if commandErr.ExitCode != 1 {
			t.Fatalf("ExitCode = %d, want 1", commandErr.ExitCode)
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
		if !strings.Contains(Stderr(err), "blocked") {
			t.Fatalf("Stderr = %q, want blocked diagnostic", Stderr(err))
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
			return "partial", &CommandError{Stderr: "boom\n", ExitCode: 2}
		})
		output, err := Combined(context.Background(), runner, "pr", "view", "7")
		if output != "partial\nboom\n" {
			t.Fatalf("Combined output = %q", output)
		}
		if ExitStatus(err) != 2 {
			t.Fatalf("ExitStatus = %d, want 2", ExitStatus(err))
		}
	})

	t.Run("failure with empty stdout returns stderr", func(t *testing.T) {
		runner := RunnerFunc(func(context.Context, ...string) (string, error) {
			return "", &CommandError{Stderr: "boom\n", ExitCode: 2}
		})
		output, err := Combined(context.Background(), runner, "pr", "view", "7")
		if output != "boom\n" || err == nil {
			t.Fatalf("Combined = %q, %v", output, err)
		}
	})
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
