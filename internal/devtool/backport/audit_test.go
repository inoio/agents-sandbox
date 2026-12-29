package backport

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/git"
)

func stubGH(t *testing.T, handler func(args []string) (string, error)) {
	t.Helper()
	stubGHContext(t, func(_ context.Context, args []string) (string, error) {
		return handler(args)
	})
}

func stubGHContext(
	t *testing.T,
	handler func(ctx context.Context, args []string) (string, error),
) {
	t.Helper()
	previous := ghRunner
	ghRunner = gh.RunnerFunc(func(ctx context.Context, args ...string) (string, error) {
		return handler(ctx, args)
	})
	t.Cleanup(func() { ghRunner = previous })
}

type handlerGitRunner struct {
	run   func(ctx context.Context, repo string, args ...string) (string, error)
	input func(ctx context.Context, repo, input string, args ...string) (string, error)
}

func (r handlerGitRunner) Run(
	ctx context.Context,
	repo string,
	args ...string,
) (string, error) {
	if r.run == nil {
		panic("unexpected git Run call")
	}
	return r.run(ctx, repo, args...)
}

func (r handlerGitRunner) RunInput(
	ctx context.Context,
	repo, input string,
	args ...string,
) (string, error) {
	if r.input == nil {
		panic("unexpected git RunInput call")
	}
	return r.input(ctx, repo, input, args...)
}

func stubGit(t *testing.T, handler func(repo string, args ...string) (string, error)) {
	t.Helper()
	stubGitContext(t, func(_ context.Context, repo string, args ...string) (string, error) {
		return handler(repo, args...)
	})
}

func stubGitContext(
	t *testing.T,
	handler func(ctx context.Context, repo string, args ...string) (string, error),
) {
	t.Helper()
	previous := gitRunner
	next := handlerGitRunner{}
	if existing, ok := previous.(handlerGitRunner); ok {
		next = existing
	}
	next.run = handler
	gitRunner = next
	t.Cleanup(func() { gitRunner = previous })
}

func stubGitInput(t *testing.T, handler func(repo, input string, args ...string) (string, error)) {
	t.Helper()
	stubGitInputContext(
		t,
		func(_ context.Context, repo, input string, args ...string) (string, error) {
			return handler(repo, input, args...)
		},
	)
}

func stubGitInputContext(
	t *testing.T,
	handler func(ctx context.Context, repo, input string, args ...string) (string, error),
) {
	t.Helper()
	previous := gitRunner
	next := handlerGitRunner{}
	if existing, ok := previous.(handlerGitRunner); ok {
		next = existing
	}
	next.input = handler
	gitRunner = next
	t.Cleanup(func() { gitRunner = previous })
}

func auditDefaults() AuditOptions {
	return AuditOptions{
		Repo:          "repo",
		DefaultBranch: "main",
		Label:         "needs-backport",
		GraceSeconds:  7200,
		NowEpoch:      1700000000,
		PageLimit:     50,
	}
}

func assertAuditStatus(t *testing.T, got, want int, stdout, stderr string) {
	t.Helper()
	if got != want {
		t.Fatalf("status = %d, want %d\nstdout:\n%s\nstderr:\n%s", got, want, stdout, stderr)
	}
}

func releaseGitHandler(
	t *testing.T,
	releaseRef string,
	extra func(args []string) (string, error, bool),
) func(repo string, args ...string) (string, error) {
	t.Helper()
	return func(repo string, args ...string) (string, error) {
		command := strings.Join(args, " ")
		switch {
		case command == "rev-parse --git-dir":
			return ".git", nil
		case strings.HasPrefix(command, "for-each-ref "):
			if releaseRef == "" {
				return "", nil
			}
			return releaseRef + "\n", nil
		case extra != nil:
			if output, err, ok := extra(args); ok {
				return output, err
			}
		}
		t.Fatalf("unexpected git command: repo=%q args=%v", repo, args)
		return "", nil
	}
}

func TestPullReferenceUnmarshal(t *testing.T) {
	t.Run("number", func(t *testing.T) {
		var reference pullReference
		if err := json.Unmarshal([]byte("12"), &reference); err != nil {
			t.Fatalf("Unmarshal: %v", err)
		}
		if reference != 12 {
			t.Fatalf("reference = %d, want 12", reference)
		}
	})
	t.Run("object", func(t *testing.T) {
		var reference pullReference
		if err := json.Unmarshal([]byte(`{"number":34}`), &reference); err != nil {
			t.Fatalf("Unmarshal: %v", err)
		}
		if reference != 34 {
			t.Fatalf("reference = %d, want 34", reference)
		}
	})
	t.Run("invalid", func(t *testing.T) {
		var reference pullReference
		if err := json.Unmarshal([]byte(`"bad"`), &reference); err == nil {
			t.Fatal("Unmarshal succeeded, want error")
		}
	})
}

func TestRunAuditNoExpectedPulls(t *testing.T) {
	stubGH(t, func(args []string) (string, error) {
		call := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(call, "pr list --state merged --base main"):
			return `[]`, nil
		case strings.HasPrefix(call, "issue list "):
			return `[]`, nil
		}
		t.Fatalf("unexpected gh call: %s", call)
		return "", nil
	})
	stubGit(t, releaseGitHandler(t, "refs/heads/release/0.1", nil))
	var stdout, stderr bytes.Buffer
	status := RunAuditContext(context.Background(), auditDefaults(), &stdout, &stderr)
	assertAuditStatus(t, status, 0, stdout.String(), stderr.String())
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("stdout=%q stderr=%q, want both empty", stdout.String(), stderr.String())
	}
}

func TestRunAuditGhFailures(t *testing.T) {
	t.Run("issue list gh failure", func(t *testing.T) {
		stubGH(t, func(args []string) (string, error) {
			call := strings.Join(args, " ")
			if strings.HasPrefix(call, "pr list --state merged --base main") {
				return `[{"number":7,"title":"Fix","url":"u7","mergedAt":"2020-01-01T00:00:00Z","mergeCommit":{"oid":"m7"}}]`, nil
			}
			if strings.HasPrefix(call, "issue list ") {
				return "", &gh.CommandError{Stderr: "issue list failed\n", ExitCode: 4}
			}
			t.Fatalf("unexpected gh call: %s", call)
			return "", nil
		})
		stubGit(t, releaseGitHandler(t, "refs/heads/release/0.1", nil))
		var stdout, stderr bytes.Buffer
		status := RunAuditContext(context.Background(), auditDefaults(), &stdout, &stderr)
		assertAuditStatus(t, status, 4, stdout.String(), stderr.String())
		if !strings.Contains(stderr.String(), "issue list failed") {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("issue list decode failure", func(t *testing.T) {
		stubGH(t, func(args []string) (string, error) {
			call := strings.Join(args, " ")
			if strings.HasPrefix(call, "pr list --state merged --base main") {
				return `[{"number":7,"title":"Fix","url":"u7","mergedAt":"2020-01-01T00:00:00Z","mergeCommit":{"oid":"m7"}}]`, nil
			}
			if strings.HasPrefix(call, "issue list ") {
				return `not-json`, nil
			}
			t.Fatalf("unexpected gh call: %s", call)
			return "", nil
		})
		stubGit(t, releaseGitHandler(t, "refs/heads/release/0.1", nil))
		var stdout, stderr bytes.Buffer
		status := RunAuditContext(context.Background(), auditDefaults(), &stdout, &stderr)
		assertAuditStatus(t, status, 2, stdout.String(), stderr.String())
		if !strings.Contains(stderr.String(), "could not decode gh output") {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("pr view gh failure", func(t *testing.T) {
		stubGH(t, func(args []string) (string, error) {
			call := strings.Join(args, " ")
			switch {
			case strings.HasPrefix(call, "pr list --state merged --base main"):
				return `[]`, nil
			case strings.HasPrefix(call, "issue list "):
				return `[{"number":5,"closedByPullRequestsReferences":[7]}]`, nil
			case strings.HasPrefix(call, "pr view 7 "):
				return "", &gh.CommandError{Stderr: "pr view failed\n", ExitCode: 4}
			}
			t.Fatalf("unexpected gh call: %s", call)
			return "", nil
		})
		stubGit(t, releaseGitHandler(t, "refs/heads/release/0.1", nil))
		var stdout, stderr bytes.Buffer
		status := RunAuditContext(context.Background(), auditDefaults(), &stdout, &stderr)
		assertAuditStatus(t, status, 4, stdout.String(), stderr.String())
		if !strings.Contains(stderr.String(), "pr view failed") {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("pr view decode failure", func(t *testing.T) {
		stubGH(t, func(args []string) (string, error) {
			call := strings.Join(args, " ")
			switch {
			case strings.HasPrefix(call, "pr list --state merged --base main"):
				return `[]`, nil
			case strings.HasPrefix(call, "issue list "):
				return `[{"number":5,"closedByPullRequestsReferences":[7]}]`, nil
			case strings.HasPrefix(call, "pr view 7 "):
				return `not-json`, nil
			}
			t.Fatalf("unexpected gh call: %s", call)
			return "", nil
		})
		stubGit(t, releaseGitHandler(t, "refs/heads/release/0.1", nil))
		var stdout, stderr bytes.Buffer
		status := RunAuditContext(context.Background(), auditDefaults(), &stdout, &stderr)
		assertAuditStatus(t, status, 2, stdout.String(), stderr.String())
		if !strings.Contains(stderr.String(), "could not decode gh output") {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("pull list decode failure", func(t *testing.T) {
		stubGH(t, func(args []string) (string, error) {
			call := strings.Join(args, " ")
			if strings.HasPrefix(call, "pr list --state merged --base main") {
				return `not-json`, nil
			}
			t.Fatalf("unexpected gh call: %s", call)
			return "", nil
		})
		stubGit(t, releaseGitHandler(t, "refs/heads/release/0.1", nil))
		var stdout, stderr bytes.Buffer
		status := RunAuditContext(context.Background(), auditDefaults(), &stdout, &stderr)
		assertAuditStatus(t, status, 2, stdout.String(), stderr.String())
		if !strings.Contains(stderr.String(), "could not decode gh output") {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})
}

func TestRunAuditSkipsPullWithoutMergeCommit(t *testing.T) {
	stubGH(t, func(args []string) (string, error) {
		call := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(call, "pr list --state merged --base main"):
			return `[{"number":7,"title":"Fix","url":"u7","mergedAt":"2020-01-01T00:00:00Z","mergeCommit":{"oid":""}}]`, nil
		case strings.HasPrefix(call, "issue list "):
			return `[]`, nil
		case strings.HasPrefix(call, "pr list --state open --base release/0.1"):
			return `[]`, nil
		case strings.HasPrefix(call, "pr list --state merged --base release/0.1"):
			return `[]`, nil
		}
		t.Fatalf("unexpected gh call: %s", call)
		return "", nil
	})
	stubGit(t, releaseGitHandler(t, "refs/heads/release/0.1", func(args []string) (string, error, bool) {
		if strings.Join(args, " ") == "log -p --no-merges refs/heads/release/0.1" {
			return "diff\n", nil, true
		}
		return "", nil, false
	}))
	stubGitInput(t, func(string, string, ...string) (string, error) { return "", nil })
	var stdout, stderr bytes.Buffer
	status := RunAuditContext(context.Background(), auditDefaults(), &stdout, &stderr)
	assertAuditStatus(t, status, 0, stdout.String(), stderr.String())
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("stdout=%q stderr=%q, want both empty", stdout.String(), stderr.String())
	}
}

func TestRunAuditNoReleaseBranch(t *testing.T) {
	t.Run("not a repository", func(t *testing.T) {
		stubGit(t, func(string, ...string) (string, error) {
			return "", &git.CommandError{Stderr: "fatal: not a git repository", ExitCode: 128}
		})
		stubGH(t, func(args []string) (string, error) {
			t.Fatalf("gh called for non-repository: %v", args)
			return "", nil
		})
		var stdout, stderr bytes.Buffer
		status := RunAuditContext(context.Background(), auditDefaults(), &stdout, &stderr)
		assertAuditStatus(t, status, 2, stdout.String(), stderr.String())
		if got, want := stderr.String(), "backport-audit: not a git repository: repo\n"; got != want {
			t.Fatalf("stderr = %q, want %q", got, want)
		}
	})

	t.Run("no release branch", func(t *testing.T) {
		stubGit(t, releaseGitHandler(t, "", nil))
		stubGH(t, func(args []string) (string, error) {
			t.Fatalf("gh called without a release branch: %v", args)
			return "", nil
		})
		var stdout, stderr bytes.Buffer
		status := RunAuditContext(context.Background(), auditDefaults(), &stdout, &stderr)
		assertAuditStatus(t, status, 0, stdout.String(), stderr.String())
		if !strings.Contains(stdout.String(), "backport-audit: no release branch; nothing to audit") {
			t.Fatalf("stdout = %q, want no-release sentence", stdout.String())
		}
		if stderr.Len() != 0 {
			t.Fatalf("stderr = %q, want empty", stderr.String())
		}
	})
}

func TestRunAuditDebtAndClears(t *testing.T) {
	var ghCalls []string
	ghResponses := []struct {
		match string
		body  string
	}{
		{match: "pr list --state merged --base main --label needs-backport", body: `[
			{"number":7,"title":"Fix seven","url":"https://github.com/o/r/pull/7","mergedAt":"2020-01-01T00:00:00Z","mergeCommit":{"oid":"m7"}},
			{"number":8,"title":"Cleared eight","url":"https://github.com/o/r/pull/8","mergedAt":"2020-01-01T00:00:00Z","mergeCommit":{"oid":"m8"}}
		]`},
		{match: "issue list --state all --label needs-backport", body: `[
			{"number":5,"closedByPullRequestsReferences":[{"number":7},10,11]}
		]`},
		{match: "pr view 7 --json number,title,url,mergedAt,mergeCommit,state", body: `{"number":7,"state":"MERGED"}`},
		{match: "pr view 10 --json number,title,url,mergedAt,mergeCommit,state", body: `{"number":10,"state":"OPEN"}`},
		{
			match: "pr view 11 --json number,title,url,mergedAt,mergeCommit,state",
			body:  `{"number":11,"title":"Issue eleven","url":"https://github.com/o/r/pull/11","mergedAt":"2020-01-01T00:00:00Z","mergeCommit":{"oid":"m11"},"state":"MERGED"}`,
		},
		{
			match: "pr list --state open --base release/0.1",
			body:  `[{"number":20,"url":"open-url","body":"Backport #7"}]`,
		},
		{match: "pr list --state merged --base release/0.1", body: `[{"number":21,"url":"mu","body":"see #8"}]`},
	}
	stubGH(t, func(args []string) (string, error) {
		call := strings.Join(args, " ")
		ghCalls = append(ghCalls, call)
		if strings.Contains(call, "--jq") {
			t.Fatalf("gh call used --jq: %s", call)
		}
		for _, response := range ghResponses {
			if strings.HasPrefix(call, response.match) {
				return response.body, nil
			}
		}
		t.Fatalf("unexpected gh call: %s", call)
		return "", nil
	})

	commits := map[string][]string{
		"m7":  {"c1", "c2"},
		"m8":  {"c3"},
		"m11": {"c4"},
	}
	patchIDs := map[string]string{
		"c1": "id-present",
		"c2": "id-missing",
		"c3": "id-missing",
		"c4": "id-missing",
	}
	gitHandler := releaseGitHandler(t, "refs/remotes/origin/release/0.1", func(args []string) (string, error, bool) {
		command := strings.Join(args, " ")
		if command == "log -p --no-merges refs/remotes/origin/release/0.1" {
			return "diff\n", nil, true
		}
		for mergeOID, shas := range commits {
			if command == "cat-file -e "+mergeOID+"^{commit}" {
				return "", nil, true
			}
			if command == fmt.Sprintf("log --no-merges --reverse --format=%%H %s^1..%s", mergeOID, mergeOID) {
				return strings.Join(shas, "\n") + "\n", nil, true
			}
		}
		for sha, patchID := range patchIDs {
			if command == "show "+sha {
				return "patch-" + patchID + "\n", nil, true
			}
		}
		return "", nil, false
	})
	stubGit(t, gitHandler)
	stubGitInput(t, func(repo, input string, args ...string) (string, error) {
		if slices.Equal(args, []string{"patch-id", "--stable"}) {
			if input == "diff\n" {
				return "id-present sha\n", nil
			}
			if rest, ok := strings.CutPrefix(input, "patch-"); ok {
				return strings.TrimSuffix(rest, "\n") + " sha\n", nil
			}
		}
		t.Fatalf("unexpected git input: repo=%q input=%q args=%v", repo, input, args)
		return "", nil
	})

	var stdout, stderr bytes.Buffer
	status := RunAuditContext(context.Background(), auditDefaults(), &stdout, &stderr)
	assertAuditStatus(t, status, 1, stdout.String(), stderr.String())
	want := "#7\tFix seven\thttps://github.com/o/r/pull/7\tmissing:1\topen:open-url\n" +
		"#11\tIssue eleven\thttps://github.com/o/r/pull/11\tmissing:1\topen:\n"
	if stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
	for _, call := range ghCalls {
		if strings.Contains(call, "--json commits") || strings.Contains(call, "commits,") {
			t.Errorf("gh call requested commits: %s", call)
		}
		if strings.HasPrefix(call, "pr list ") || strings.HasPrefix(call, "issue list ") {
			if !strings.Contains(call, "--limit 50") {
				t.Errorf("list call missing page limit: %s", call)
			}
		}
	}
	joined := strings.Join(ghCalls, "\n")
	for _, fragment := range []string{
		"pr list --state merged --base main --label needs-backport --json number,title,url,mergedAt,mergeCommit --limit 50",
		"issue list --state all --label needs-backport --json number,closedByPullRequestsReferences --limit 50",
		"pr list --state open --base release/0.1 --json number,url,body --limit 50",
		"pr list --state merged --base release/0.1 --json number,url,body --limit 50",
	} {
		if !strings.Contains(joined, fragment) {
			t.Errorf("gh calls missing %q:\n%s", fragment, joined)
		}
	}
}

func TestRunAuditCapsAndFailures(t *testing.T) {
	t.Run("caps abort with source and cap text", func(t *testing.T) {
		sources := []string{
			"gh pr list (merged, labeled)",
			"gh issue list (labeled)",
			"gh pr list (open backports)",
			"gh pr list (merged backports)",
		}
		for _, source := range sources {
			t.Run(source, func(t *testing.T) {
				options := auditDefaults()
				options.PageLimit = 2
				stubGH(t, func(args []string) (string, error) {
					call := strings.Join(args, " ")
					switch {
					case strings.HasPrefix(call, "pr list --state merged --base main"):
						if source == "gh pr list (merged, labeled)" {
							return twoPulls, nil
						}
						return `[{"number":7,"title":"Fix","url":"u7","mergedAt":"2020-01-01T00:00:00Z","mergeCommit":{"oid":"m7"}}]`, nil
					case strings.HasPrefix(call, "issue list "):
						if source == "gh issue list (labeled)" {
							return twoIssues, nil
						}
						return `[]`, nil
					case strings.HasPrefix(call, "pr list --state open --base release/0.1"):
						if source == "gh pr list (open backports)" {
							return twoPulls, nil
						}
						return `[]`, nil
					case strings.HasPrefix(call, "pr list --state merged --base release/0.1"):
						if source == "gh pr list (merged backports)" {
							return twoPulls, nil
						}
						return `[]`, nil
					}
					t.Fatalf("unexpected gh call: %s", call)
					return "", nil
				})
				stubGit(t, releaseGitHandler(t, "refs/heads/release/0.1", func(args []string) (string, error, bool) {
					if strings.Join(args, " ") == "log -p --no-merges refs/heads/release/0.1" {
						return "diff\n", nil, true
					}
					return "", nil, false
				}))
				stubGitInput(t, func(string, string, ...string) (string, error) { return "id-present sha\n", nil })
				var stdout, stderr bytes.Buffer
				status := RunAuditContext(context.Background(), options, &stdout, &stderr)
				assertAuditStatus(t, status, 2, stdout.String(), stderr.String())
				if stdout.Len() != 0 {
					t.Errorf("stdout = %q, want empty", stdout.String())
				}
				for _, want := range []string{source, "truncated", "--limit 2 cap"} {
					if !strings.Contains(stderr.String(), want) {
						t.Errorf("stderr = %q, want %q", stderr.String(), want)
					}
				}
			})
		}
	})

	t.Run("one row below cap is clean", func(t *testing.T) {
		options := auditDefaults()
		options.PageLimit = 2
		stubGH(t, func(args []string) (string, error) {
			call := strings.Join(args, " ")
			switch {
			case strings.HasPrefix(call, "pr list --state merged --base main"):
				return `[{"number":7,"title":"Fix","url":"u7","mergedAt":"2020-01-01T00:00:00Z","mergeCommit":{"oid":"m7"}}]`, nil
			case strings.HasPrefix(call, "issue list "):
				return `[]`, nil
			case strings.Contains(call, "--state open"):
				return `[{"number":20,"url":"u20","body":"unrelated"}]`, nil
			case strings.HasPrefix(call, "pr list --state merged --base release/0.1"):
				return `[{"number":21,"url":"u21","body":"unrelated"}]`, nil
			}
			t.Fatalf("unexpected gh call: %s", call)
			return "", nil
		})
		stubGit(t, releaseGitHandler(t, "refs/heads/release/0.1", func(args []string) (string, error, bool) {
			command := strings.Join(args, " ")
			switch command {
			case "log -p --no-merges refs/heads/release/0.1":
				return "diff\n", nil, true
			case "cat-file -e m7^{commit}":
				return "", nil, true
			case "log --no-merges --reverse --format=%H m7^1..m7":
				return "c1\n", nil, true
			case "show c1":
				return "patch\n", nil, true
			}
			return "", nil, false
		}))
		stubGitInput(t, func(string, string, ...string) (string, error) { return "id-present sha\n", nil })
		var stdout, stderr bytes.Buffer
		status := RunAuditContext(context.Background(), options, &stdout, &stderr)
		assertAuditStatus(t, status, 0, stdout.String(), stderr.String())
		if stderr.Len() != 0 {
			t.Fatalf("stderr = %q, want empty", stderr.String())
		}
	})

	t.Run("gh failure propagates status and stderr", func(t *testing.T) {
		wantErr := &gh.CommandError{Stderr: "gh: rate limited\n", ExitCode: 4}
		stubGH(t, func([]string) (string, error) { return "", wantErr })
		stubGit(t, releaseGitHandler(t, "refs/heads/release/0.1", nil))
		var stdout, stderr bytes.Buffer
		status := RunAuditContext(context.Background(), auditDefaults(), &stdout, &stderr)
		assertAuditStatus(t, status, 4, stdout.String(), stderr.String())
		if !strings.Contains(stderr.String(), "gh: rate limited") {
			t.Fatalf("stderr = %q, want gh stderr", stderr.String())
		}
	})

	t.Run("release ref git failure propagates", func(t *testing.T) {
		stubGit(t, func(repo string, args ...string) (string, error) {
			if slices.Equal(args, []string{"rev-parse", "--git-dir"}) {
				return ".git", nil
			}
			return "", &git.CommandError{Stderr: "fatal: refs failed\n", ExitCode: 128}
		})
		var stdout, stderr bytes.Buffer
		status := RunAuditContext(context.Background(), auditDefaults(), &stdout, &stderr)
		assertAuditStatus(t, status, 128, stdout.String(), stderr.String())
		if !strings.Contains(stderr.String(), "fatal: refs failed") {
			t.Fatalf("stderr = %q, want git stderr", stderr.String())
		}
	})

	t.Run("branch patch-id failure propagates", func(t *testing.T) {
		stubGH(t, func(args []string) (string, error) {
			call := strings.Join(args, " ")
			if strings.HasPrefix(call, "pr list --state merged --base main") {
				return `[{"number":7,"title":"Fix","url":"u7","mergedAt":"2020-01-01T00:00:00Z","mergeCommit":{"oid":"m7"}}]`, nil
			}
			if strings.HasPrefix(call, "issue list ") {
				return `[]`, nil
			}
			t.Fatalf("unexpected gh call after patch-id failure: %s", call)
			return "", nil
		})
		stubGit(t, releaseGitHandler(t, "refs/heads/release/0.1", func(args []string) (string, error, bool) {
			if strings.Join(args, " ") == "log -p --no-merges refs/heads/release/0.1" {
				return "", &git.CommandError{Stderr: "fatal: bad object\n", ExitCode: 128}, true
			}
			return "", nil, false
		}))
		var stdout, stderr bytes.Buffer
		status := RunAuditContext(context.Background(), auditDefaults(), &stdout, &stderr)
		assertAuditStatus(t, status, 128, stdout.String(), stderr.String())
		if !strings.Contains(stderr.String(), "fatal: bad object") {
			t.Fatalf("stderr = %q, want git stderr", stderr.String())
		}
	})
}

const twoPulls = `[
	{"number":1,"title":"a","url":"u1","mergedAt":"2020-01-01T00:00:00Z","mergeCommit":{"oid":"m1"}},
	{"number":2,"title":"b","url":"u2","mergedAt":"2020-01-01T00:00:00Z","mergeCommit":{"oid":"m2"}}
]`

const twoIssues = `[
	{"number":1,"closedByPullRequestsReferences":[]},
	{"number":2,"closedByPullRequestsReferences":[]}
]`

func stubAuditSinglePR(t *testing.T, gitOverrides func(args []string) (string, error, bool)) {
	t.Helper()
	stubGH(t, func(args []string) (string, error) {
		call := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(call, "pr list --state merged --base main"):
			return `[{"number":7,"title":"Fix","url":"u7","mergedAt":"2020-01-01T00:00:00Z","mergeCommit":{"oid":"m7"}}]`, nil
		case strings.HasPrefix(call, "issue list "):
			return `[]`, nil
		case strings.HasPrefix(call, "pr list --state open --base release/0.1"):
			return `[]`, nil
		case strings.HasPrefix(call, "pr list --state merged --base release/0.1"):
			return `[]`, nil
		}
		t.Fatalf("unexpected gh call: %s", call)
		return "", nil
	})
	stubGit(t, releaseGitHandler(t, "refs/heads/release/0.1", func(args []string) (string, error, bool) {
		command := strings.Join(args, " ")
		if command == "log -p --no-merges refs/heads/release/0.1" {
			return "diff\n", nil, true
		}
		if gitOverrides != nil {
			return gitOverrides(args)
		}
		return "", nil, false
	}))
}

func TestRunAuditPerPRFailures(t *testing.T) {
	t.Run("missing merge commit", func(t *testing.T) {
		options := auditDefaults()
		stubAuditSinglePR(t, func(args []string) (string, error, bool) {
			if strings.Join(args, " ") == "cat-file -e m7^{commit}" {
				return "", &git.CommandError{Stderr: "fatal: missing", ExitCode: 128}, true
			}
			return "", nil, false
		})
		stubGitInput(t, func(string, string, ...string) (string, error) { return "id sha\n", nil })
		var stdout, stderr bytes.Buffer
		status := RunAuditContext(context.Background(), options, &stdout, &stderr)
		assertAuditStatus(t, status, 2, stdout.String(), stderr.String())
		if stdout.Len() != 0 {
			t.Fatalf("stdout = %q, want empty", stdout.String())
		}
		for _, want := range []string{"m7", "#7", "fetch"} {
			if !strings.Contains(stderr.String(), want) {
				t.Errorf("stderr = %q, want %q", stderr.String(), want)
			}
		}
	})

	t.Run("commit walk failure", func(t *testing.T) {
		stubAuditSinglePR(t, func(args []string) (string, error, bool) {
			command := strings.Join(args, " ")
			switch command {
			case "cat-file -e m7^{commit}":
				return "", nil, true
			case "log --no-merges --reverse --format=%H m7^1..m7":
				return "", &git.CommandError{Stderr: "fatal: log failed", ExitCode: 128}, true
			}
			return "", nil, false
		})
		stubGitInput(t, func(string, string, ...string) (string, error) { return "id sha\n", nil })
		var stdout, stderr bytes.Buffer
		status := RunAuditContext(context.Background(), auditDefaults(), &stdout, &stderr)
		assertAuditStatus(t, status, 2, stdout.String(), stderr.String())
		if stdout.Len() != 0 || !strings.Contains(stderr.String(), "could not read the commits of PR #7") {
			t.Fatalf("stdout=%q stderr=%q", stdout.String(), stderr.String())
		}
		if !strings.Contains(stderr.String(), "fatal: log failed") {
			t.Fatalf("stderr = %q, want git diagnostic", stderr.String())
		}
	})

	t.Run("source patch-id failure", func(t *testing.T) {
		stubAuditSinglePR(t, func(args []string) (string, error, bool) {
			command := strings.Join(args, " ")
			switch command {
			case "cat-file -e m7^{commit}":
				return "", nil, true
			case "log --no-merges --reverse --format=%H m7^1..m7":
				return "c1\n", nil, true
			case "show c1":
				return "", &git.CommandError{Stderr: "fatal: show failed", ExitCode: 128}, true
			}
			return "", nil, false
		})
		stubGitInput(t, func(string, string, ...string) (string, error) { return "id sha\n", nil })
		var stdout, stderr bytes.Buffer
		status := RunAuditContext(context.Background(), auditDefaults(), &stdout, &stderr)
		assertAuditStatus(t, status, 2, stdout.String(), stderr.String())
		if stdout.Len() != 0 || !strings.Contains(stderr.String(), "could not read the patch-id of c1 (PR #7)") {
			t.Fatalf("stdout=%q stderr=%q", stdout.String(), stderr.String())
		}
		if !strings.Contains(stderr.String(), "fatal: show failed") {
			t.Fatalf("stderr = %q, want git diagnostic", stderr.String())
		}
	})
}

func TestRunAuditGraceEmptyAndPorted(t *testing.T) {
	runAudit := func(t *testing.T, mergedAt string, commitPatchIDs []string, branchIDs string) (int, string, string) {
		t.Helper()
		stubGH(t, func(args []string) (string, error) {
			call := strings.Join(args, " ")
			switch {
			case strings.HasPrefix(call, "pr list --state merged --base main"):
				return fmt.Sprintf(
					`[{"number":7,"title":"Fix","url":"u7","mergedAt":%q,"mergeCommit":{"oid":"m7"}}]`,
					mergedAt,
				), nil
			case strings.HasPrefix(call, "issue list "):
				return `[]`, nil
			case strings.HasPrefix(call, "pr list --state open --base release/0.1"):
				return `[]`, nil
			case strings.HasPrefix(call, "pr list --state merged --base release/0.1"):
				return `[]`, nil
			}
			t.Fatalf("unexpected gh call: %s", call)
			return "", nil
		})
		stubGit(t, releaseGitHandler(t, "refs/heads/release/0.1", func(args []string) (string, error, bool) {
			command := strings.Join(args, " ")
			switch command {
			case "log -p --no-merges refs/heads/release/0.1":
				return "diff\n", nil, true
			case "cat-file -e m7^{commit}":
				return "", nil, true
			case "log --no-merges --reverse --format=%H m7^1..m7":
				lines := make([]string, 0, len(commitPatchIDs))
				for i := range commitPatchIDs {
					lines = append(lines, fmt.Sprintf("c%d", i+1))
				}
				return strings.Join(lines, "\n") + "\n", nil, true
			}
			for i := range commitPatchIDs {
				if command == fmt.Sprintf("show c%d", i+1) {
					return fmt.Sprintf("patch-%d\n", i+1), nil, true
				}
			}
			return "", nil, false
		}))
		stubGitInput(t, func(_ string, input string, _ ...string) (string, error) {
			if input == "diff\n" {
				return branchIDs, nil
			}
			var index int
			if _, err := fmt.Sscanf(input, "patch-%d\n", &index); err != nil {
				t.Fatalf("unexpected input %q", input)
			}
			if index > len(commitPatchIDs) {
				t.Fatalf("unexpected patch index %d", index)
			}
			id := commitPatchIDs[index-1]
			if id == "" {
				return "", nil
			}
			return id + " sha\n", nil
		})
		var stdout, stderr bytes.Buffer
		status := RunAuditContext(context.Background(), auditDefaults(), &stdout, &stderr)
		return status, stdout.String(), stderr.String()
	}

	t.Run("within grace is skipped", func(t *testing.T) {
		status, stdout, stderr := runAudit(t, "2023-11-14T22:13:00Z", []string{"missing"}, "")
		assertAuditStatus(t, status, 0, stdout, stderr)
	})
	t.Run("invalid timestamp is not skipped", func(t *testing.T) {
		status, stdout, stderr := runAudit(t, "not-a-timestamp", []string{"missing"}, "")
		assertAuditStatus(t, status, 1, stdout, stderr)
	})
	t.Run("empty commit is not debt", func(t *testing.T) {
		status, stdout, stderr := runAudit(t, "2020-01-01T00:00:00Z", []string{""}, "")
		assertAuditStatus(t, status, 0, stdout, stderr)
	})
	t.Run("ported PR is clean", func(t *testing.T) {
		status, stdout, stderr := runAudit(t, "2020-01-01T00:00:00Z", []string{"id-present"}, "id-present sha\n")
		assertAuditStatus(t, status, 0, stdout, stderr)
	})
	t.Run("multiple missing commits count", func(t *testing.T) {
		status, stdout, stderr := runAudit(t, "2020-01-01T00:00:00Z", []string{"m1", "m2", "m3"}, "")
		assertAuditStatus(t, status, 1, stdout, stderr)
		if !strings.Contains(stdout, "missing:3") {
			t.Fatalf("stdout = %q, want missing:3", stdout)
		}
	})
}

func TestExpectedPullsDeduplicates(t *testing.T) {
	stubGH(t, func(args []string) (string, error) {
		call := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(call, "pr list --state merged --base main"):
			return `[{"number":7,"title":"seven","url":"u7","mergedAt":"2020-01-01T00:00:00Z","mergeCommit":{"oid":"m7"}},{"number":8,"title":"eight","url":"u8","mergedAt":"2020-01-01T00:00:00Z","mergeCommit":{"oid":"m8"}}]`, nil
		case strings.HasPrefix(call, "issue list "):
			return `[{"number":5,"closedByPullRequestsReferences":[7,11]}]`, nil
		case strings.HasPrefix(call, "pr view 7 "):
			return `{"number":7,"state":"MERGED"}`, nil
		case strings.HasPrefix(call, "pr view 11 "):
			return `{"number":11,"state":"MERGED"}`, nil
		}
		t.Fatalf("unexpected gh call: %s", call)
		return "", nil
	})
	var stderr bytes.Buffer
	merged, status := expectedPulls(context.Background(), auditDefaults(), &stderr)
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
	}
	var numbers []int
	for _, pull := range merged {
		numbers = append(numbers, pull.Number)
	}
	if diff := cmp.Diff([]int{7, 8, 11}, numbers); diff != "" {
		t.Fatalf("pull numbers = %v, want %v (-want +got):\n%s", numbers, []int{7, 8, 11}, diff)
	}
}

func TestIssueLabeledPullsSortsReferences(t *testing.T) {
	var views []string
	stubGH(t, func(args []string) (string, error) {
		call := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(call, "issue list "):
			return `[{"number":5,"closedByPullRequestsReferences":[12,11,10,9,8,7,6,5,4,3,2]}]`, nil
		case strings.HasPrefix(call, "pr view "):
			number := args[2]
			views = append(views, number)
			return fmt.Sprintf(`{"number":%s,"state":"MERGED"}`, number), nil
		}
		t.Fatalf("unexpected gh call: %s", call)
		return "", nil
	})
	var stderr bytes.Buffer
	labeled, status := issueLabeledPulls(context.Background(), auditDefaults(), &stderr)
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
	}
	wantViews := []string{"2", "3", "4", "5", "6", "7", "8", "9", "10", "11", "12"}
	if diff := cmp.Diff(wantViews, views); diff != "" {
		t.Fatalf("view order = %v, want %v (-want +got):\n%s", views, wantViews, diff)
	}
	var numbers []int
	for _, pull := range labeled {
		numbers = append(numbers, pull.Number)
	}
	if diff := cmp.Diff([]int{2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}, numbers); diff != "" {
		t.Fatalf(
			"labeled numbers = %v, want %v (-want +got):\n%s",
			numbers,
			[]int{2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12},
			diff,
		)
	}
}

func TestPullListReturnsGHFailureStatus(t *testing.T) {
	stubGH(t, func([]string) (string, error) {
		return "", &gh.CommandError{Stderr: "gh failed\n", ExitCode: 4}
	})
	var stderr bytes.Buffer
	pulls, status := pullList(context.Background(), &stderr, "source", 10, "pr", "list")
	if status != 4 || pulls != nil {
		t.Fatalf("pullList = (%v, %d), want (nil, 4)", pulls, status)
	}
	if !strings.Contains(stderr.String(), "gh failed") {
		t.Fatalf("stderr = %q, want gh stderr", stderr.String())
	}
}

func TestWithinGrace(t *testing.T) {
	options := auditDefaults()
	options.GraceSeconds = 7200
	options.NowEpoch = 1577836800 + 7200
	if withinGrace(options, "2020-01-01T00:00:00Z") {
		t.Fatal("withinGrace at exact grace boundary = true, want false")
	}
	options.NowEpoch--
	if !withinGrace(options, "2020-01-01T00:00:00Z") {
		t.Fatal("withinGrace just inside grace = false, want true")
	}
	options.NowEpoch = time.Time{}.Unix()
	if withinGrace(options, "not-a-timestamp") {
		t.Fatal("withinGrace of invalid timestamp = true, want false")
	}
}

func TestMissingCommitCountFailureStatuses(t *testing.T) {
	newPull := func(mergeOID string) auditPull {
		pull := auditPull{Number: 7}
		pull.MergeCommit.OID = mergeOID
		return pull
	}

	t.Run("empty merge commit", func(t *testing.T) {
		var stderr bytes.Buffer
		missing, status := missingCommitCount(
			context.Background(), "repo", newPull(""), map[string]struct{}{}, &stderr,
		)
		if missing != 0 || status != 0 {
			t.Fatalf("missingCommitCount = (%d, %d), want (0, 0)", missing, status)
		}
	})

	t.Run("missing merge commit", func(t *testing.T) {
		stubGit(t, func(repo string, args ...string) (string, error) {
			if strings.Join(args, " ") == "cat-file -e m7^{commit}" {
				return "", &git.CommandError{Stderr: "fatal: missing", ExitCode: 128}
			}
			t.Fatalf("unexpected git command: repo=%q args=%v", repo, args)
			return "", nil
		})
		var stderr bytes.Buffer
		missing, status := missingCommitCount(
			context.Background(), "repo", newPull("m7"), map[string]struct{}{}, &stderr,
		)
		if missing != 0 || status != 2 {
			t.Fatalf("missingCommitCount = (%d, %d), want (0, 2)", missing, status)
		}
	})

	t.Run("log hashes failure", func(t *testing.T) {
		stubGit(t, func(repo string, args ...string) (string, error) {
			command := strings.Join(args, " ")
			switch command {
			case "cat-file -e m7^{commit}":
				return "", nil
			case "log --no-merges --reverse --format=%H m7^1..m7":
				return "", &git.CommandError{Stderr: "fatal: log failed", ExitCode: 128}
			}
			t.Fatalf("unexpected git command: repo=%q args=%v", repo, args)
			return "", nil
		})
		var stderr bytes.Buffer
		missing, status := missingCommitCount(
			context.Background(), "repo", newPull("m7"), map[string]struct{}{}, &stderr,
		)
		if missing != 0 || status != 2 {
			t.Fatalf("missingCommitCount = (%d, %d), want (0, 2)", missing, status)
		}
	})

	t.Run("patch-id failure", func(t *testing.T) {
		stubGit(t, func(repo string, args ...string) (string, error) {
			command := strings.Join(args, " ")
			switch command {
			case "cat-file -e m7^{commit}":
				return "", nil
			case "log --no-merges --reverse --format=%H m7^1..m7":
				return "c1\n", nil
			case "show c1":
				return "", &git.CommandError{Stderr: "fatal: show failed", ExitCode: 128}
			}
			t.Fatalf("unexpected git command: repo=%q args=%v", repo, args)
			return "", nil
		})
		stubGitInput(t, func(string, string, ...string) (string, error) {
			t.Fatal("patch-id input ran after show failed")
			return "", nil
		})
		var stderr bytes.Buffer
		missing, status := missingCommitCount(
			context.Background(), "repo", newPull("m7"), map[string]struct{}{}, &stderr,
		)
		if missing != 0 || status != 2 {
			t.Fatalf("missingCommitCount = (%d, %d), want (0, 2)", missing, status)
		}
	})

	t.Run("empty patch-id is skipped before later missing commit", func(t *testing.T) {
		stubGit(t, func(repo string, args ...string) (string, error) {
			command := strings.Join(args, " ")
			switch command {
			case "cat-file -e m7^{commit}":
				return "", nil
			case "log --no-merges --reverse --format=%H m7^1..m7":
				return "c1\nc2\n", nil
			case "show c1":
				return "patch1\n", nil
			case "show c2":
				return "patch2\n", nil
			}
			t.Fatalf("unexpected git command: repo=%q args=%v", repo, args)
			return "", nil
		})
		stubGitInput(t, func(_ string, input string, args ...string) (string, error) {
			if diff := cmp.Diff([]string{"patch-id", "--stable"}, args, cmpopts.EquateEmpty()); diff != "" {
				t.Fatalf("unexpected git input args: %v (-want +got):\n%s", args, diff)
			}
			switch input {
			case "patch1\n":
				return "", nil
			case "patch2\n":
				return "missing sha\n", nil
			}
			t.Fatalf("unexpected git input: %q", input)
			return "", nil
		})
		var stderr bytes.Buffer
		missing, status := missingCommitCount(
			context.Background(), "repo", newPull("m7"), map[string]struct{}{}, &stderr,
		)
		if missing != 1 || status != 0 {
			t.Fatalf("missingCommitCount = (%d, %d), want (1, 0)", missing, status)
		}
	})
}

func TestRunAuditContextThreadsContext(t *testing.T) {
	ctx := context.WithValue(context.Background(), contextProbeKey{}, "run-audit")
	var gitContexts, ghContexts, inputContexts []context.Context
	stubGHContext(t, func(callCtx context.Context, args []string) (string, error) {
		ghContexts = append(ghContexts, callCtx)
		call := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(call, "pr list --state merged --base main"):
			return `[{"number":7,"title":"Fix","url":"u7","mergedAt":"2020-01-01T00:00:00Z","mergeCommit":{"oid":"m7"}}]`, nil
		case strings.HasPrefix(call, "issue list "):
			return `[]`, nil
		case strings.HasPrefix(call, "pr list --state open --base release/0.1"):
			return `[]`, nil
		case strings.HasPrefix(call, "pr list --state merged --base release/0.1"):
			return `[]`, nil
		}
		t.Fatalf("unexpected gh call: %s", call)
		return "", nil
	})
	stubGitContext(t, func(callCtx context.Context, repo string, args ...string) (string, error) {
		gitContexts = append(gitContexts, callCtx)
		switch strings.Join(args, " ") {
		case "rev-parse --git-dir":
			return ".git", nil
		case "for-each-ref --format=%(refname) refs/heads/release/* refs/remotes/origin/release/*":
			return "refs/heads/release/0.1\n", nil
		case "log -p --no-merges refs/heads/release/0.1":
			return "diff\n", nil
		case "cat-file -e m7^{commit}":
			return "", nil
		case "log --no-merges --reverse --format=%H m7^1..m7":
			return "c1\n", nil
		case "show c1":
			return "patch-c1\n", nil
		}
		t.Fatalf("unexpected git command: repo=%q args=%v", repo, args)
		return "", nil
	})
	stubGitInputContext(
		t,
		func(
			callCtx context.Context,
			repo, input string,
			args ...string,
		) (string, error) {
			inputContexts = append(inputContexts, callCtx)
			if diff := cmp.Diff([]string{"patch-id", "--stable"}, args, cmpopts.EquateEmpty()); diff != "" {
				t.Fatalf("unexpected git input args: %v (-want +got):\n%s", args, diff)
			}
			switch input {
			case "diff\n", "patch-c1\n":
				return "id-present sha\n", nil
			}
			t.Fatalf("unexpected git input: repo=%q input=%q", repo, input)
			return "", nil
		},
	)
	var stdout, stderr bytes.Buffer
	status := RunAuditContext(ctx, auditDefaults(), &stdout, &stderr)
	assertAuditStatus(t, status, 0, stdout.String(), stderr.String())
	if len(gitContexts) == 0 || len(ghContexts) == 0 || len(inputContexts) == 0 {
		t.Fatalf(
			"contexts = git %d gh %d input %d, want all calls recorded",
			len(gitContexts),
			len(ghContexts),
			len(inputContexts),
		)
	}
	for i, callCtx := range append(append(gitContexts, ghContexts...), inputContexts...) {
		if got := callCtx.Value(contextProbeKey{}); got != "run-audit" {
			t.Errorf("call %d context marker = %v, want run-audit", i, got)
		}
	}
}

func TestRunAuditContextCancellationStopsBeforeLaterWork(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var gitCalls, ghCalls []string
	stubGHContext(t, func(_ context.Context, args []string) (string, error) {
		call := strings.Join(args, " ")
		ghCalls = append(ghCalls, call)
		switch {
		case strings.HasPrefix(call, "pr list --state merged --base main"):
			return `[{"number":7,"title":"Fix","url":"u7","mergedAt":"2020-01-01T00:00:00Z","mergeCommit":{"oid":"m7"}}]`, nil
		case strings.HasPrefix(call, "issue list "):
			return `[]`, nil
		}
		t.Fatalf("unexpected gh call after cancellation: %s", call)
		return "", nil
	})
	stubGitContext(t, func(callCtx context.Context, repo string, args ...string) (string, error) {
		command := strings.Join(args, " ")
		gitCalls = append(gitCalls, command)
		switch command {
		case "rev-parse --git-dir":
			return ".git", nil
		case "for-each-ref --format=%(refname) refs/heads/release/* refs/remotes/origin/release/*":
			return "refs/heads/release/0.1\n", nil
		case "log -p --no-merges refs/heads/release/0.1":
			cancel()
			return "", callCtx.Err()
		}
		t.Fatalf("unexpected git command after cancellation: repo=%q args=%v", repo, args)
		return "", nil
	})
	stubGitInputContext(t, func(
		context.Context,
		string,
		string,
		...string,
	) (string, error) {
		t.Fatal("patch-id ran after cancellation")
		return "", nil
	})
	var stdout, stderr bytes.Buffer
	status := RunAuditContext(ctx, auditDefaults(), &stdout, &stderr)
	if status == 0 {
		t.Fatal("status = 0, want failure after cancellation")
	}
	for _, call := range gitCalls {
		if strings.HasPrefix(call, "cat-file ") || strings.HasPrefix(call, "show ") ||
			strings.HasPrefix(call, "log --no-merges --reverse") {
			t.Errorf("cancelled audit still ran git %q", call)
		}
	}
	for _, call := range ghCalls {
		if strings.Contains(call, "--state open") || strings.Contains(call, "--state merged --base release/0.1") {
			t.Errorf("cancelled audit still ran gh %q", call)
		}
	}
}
