package updateprs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

func pullRequestJSON(t *testing.T, pull pullRequest) string {
	t.Helper()
	data, err := json.Marshal(pull)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func pullRequestsJSON(t *testing.T, pulls ...pullRequest) string {
	t.Helper()
	data, err := json.Marshal(pulls)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestRunDiscoversAuthoredPullRequests(t *testing.T) {
	listed := []pullRequest{
		{Number: 20, HeadRefName: "feat/b", BaseRefName: "main"},
		{Number: 10, HeadRefName: "feat/a", BaseRefName: "main"},
	}
	var calls []string
	runner := gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		joined := strings.Join(args, " ")
		calls = append(calls, joined)
		switch {
		case slices.Equal(args, []string{"pr", "list", "--author", "@me", "--state", "open", "--limit", "100", "--json", "number,headRefName,baseRefName"}):
			return pullRequestsJSON(t, listed...), nil
		case slices.Equal(args, []string{"pr", "update-branch", "10"}):
			return "✓ PR branch updated", nil
		case slices.Equal(args, []string{"pr", "update-branch", "20"}):
			return "✓ PR branch already up-to-date", nil
		default:
			t.Fatalf("unexpected gh call: %s", joined)
			return "", nil
		}
	})
	var stdout, stderr bytes.Buffer
	status := Run(context.Background(), Options{}, Deps{GH: runner}, &stdout, &stderr)
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr = %q", status, stderr.String())
	}
	wantCalls := []string{
		"pr list --author @me --state open --limit 100 --json number,headRefName,baseRefName",
		"pr update-branch 10",
		"pr update-branch 20",
	}
	if !slices.Equal(calls, wantCalls) {
		t.Fatalf("calls = %q, want %q", calls, wantCalls)
	}
	wantStdout := "PR #10 updated\nPR #20 already up-to-date\n"
	if stdout.String() != wantStdout {
		t.Fatalf("stdout = %q, want %q", stdout.String(), wantStdout)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestRunUpdatesStackBottomUp(t *testing.T) {
	listed := []pullRequest{
		{Number: 30, HeadRefName: "feat/c", BaseRefName: "feat/b"},
		{Number: 20, HeadRefName: "feat/b", BaseRefName: "feat/a"},
		{Number: 10, HeadRefName: "feat/a", BaseRefName: "main"},
		{Number: 5, HeadRefName: "feat/other", BaseRefName: "main"},
	}
	var updated []int
	runner := gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		if len(args) >= 2 && args[0] == "pr" && args[1] == "list" {
			return pullRequestsJSON(t, listed...), nil
		}
		if len(args) == 3 && args[0] == "pr" && args[1] == "update-branch" {
			number, err := strconv.Atoi(args[2])
			if err != nil {
				t.Fatalf("parse PR number: %v", err)
			}
			updated = append(updated, number)
			return "✓ PR branch updated", nil
		}
		t.Fatalf("unexpected gh call: %s", strings.Join(args, " "))
		return "", nil
	})
	var stdout, stderr bytes.Buffer
	status := Run(context.Background(), Options{}, Deps{GH: runner}, &stdout, &stderr)
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr = %q", status, stderr.String())
	}
	wantUpdated := []int{5, 10, 20, 30}
	if !slices.Equal(updated, wantUpdated) {
		t.Fatalf("update order = %v, want %v", updated, wantUpdated)
	}
}

func TestRunExplicitPullRequestsLookupAndOrder(t *testing.T) {
	metas := map[int]pullRequest{
		10: {Number: 10, HeadRefName: "feat/a", BaseRefName: "main"},
		20: {Number: 20, HeadRefName: "feat/b", BaseRefName: "feat/a"},
		30: {Number: 30, HeadRefName: "feat/c", BaseRefName: "feat/b"},
	}
	var calls []string
	runner := gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		if len(args) == 5 && args[0] == "pr" && args[1] == "view" && args[3] == "--json" {
			number, err := strconv.Atoi(args[2])
			if err != nil {
				t.Fatalf("parse PR number: %v", err)
			}
			meta, ok := metas[number]
			if !ok {
				t.Fatalf("unexpected view number: %d", number)
			}
			return pullRequestJSON(t, meta), nil
		}
		if len(args) == 3 && args[0] == "pr" && args[1] == "update-branch" {
			return "✓ PR branch updated", nil
		}
		t.Fatalf("unexpected gh call: %s", strings.Join(args, " "))
		return "", nil
	})
	var stdout, stderr bytes.Buffer
	status := Run(
		context.Background(),
		Options{PullRequests: []int{30, 10, 20, 30}},
		Deps{GH: runner},
		&stdout,
		&stderr,
	)
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr = %q", status, stderr.String())
	}
	wantCalls := []string{
		"pr view 10 --json number,headRefName,baseRefName",
		"pr view 20 --json number,headRefName,baseRefName",
		"pr view 30 --json number,headRefName,baseRefName",
		"pr update-branch 10",
		"pr update-branch 20",
		"pr update-branch 30",
	}
	if !slices.Equal(calls, wantCalls) {
		t.Fatalf("calls = %q, want %q", calls, wantCalls)
	}
	wantStdout := "PR #10 updated\nPR #20 updated\nPR #30 updated\n"
	if stdout.String() != wantStdout {
		t.Fatalf("stdout = %q, want %q", stdout.String(), wantStdout)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestRunReportsConflictsFailuresAndContinues(t *testing.T) {
	listed := []pullRequest{
		{Number: 10, HeadRefName: "feat/a", BaseRefName: "main"},
		{Number: 20, HeadRefName: "feat/b", BaseRefName: "main"},
		{Number: 30, HeadRefName: "feat/c", BaseRefName: "main"},
		{Number: 40, HeadRefName: "feat/d", BaseRefName: "main"},
		{Number: 50, HeadRefName: "feat/e", BaseRefName: "main"},
	}
	var attempted []int
	runner := gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		if len(args) >= 2 && args[0] == "pr" && args[1] == "list" {
			return pullRequestsJSON(t, listed...), nil
		}
		if len(args) == 3 && args[0] == "pr" && args[1] == "update-branch" {
			number, err := strconv.Atoi(args[2])
			if err != nil {
				t.Fatalf("parse PR number: %v", err)
			}
			attempted = append(attempted, number)
			switch number {
			case 10:
				return "", &proc.Error{
					Stderr:   "X Cannot update PR branch due to conflicts\n",
					ExitCode: 1,
				}
			case 20:
				return "✓ PR branch updated", nil
			case 30:
				return "", &proc.Error{
					Stderr:   "HTTP 500: boom\nsecond line\n",
					ExitCode: 1,
				}
			case 40:
				return "✓ PR branch already up-to-date", nil
			case 50:
				return "", errors.New("plain failure")
			}
		}
		t.Fatalf("unexpected gh call: %s", strings.Join(args, " "))
		return "", nil
	})
	var stdout, stderr bytes.Buffer
	status := Run(context.Background(), Options{}, Deps{GH: runner}, &stdout, &stderr)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	wantAttempted := []int{10, 20, 30, 40, 50}
	if !slices.Equal(attempted, wantAttempted) {
		t.Fatalf("attempted = %v, want %v", attempted, wantAttempted)
	}
	wantStdout := "PR #10 conflict\nPR #20 updated\nPR #30 failed\nPR #40 already up-to-date\nPR #50 failed\n"
	if stdout.String() != wantStdout {
		t.Fatalf("stdout = %q, want %q", stdout.String(), wantStdout)
	}
	wantStderr := "update-prs: PR #10 cannot be updated due to conflicts\n" +
		"HTTP 500: boom\nsecond line\n" +
		"update-prs: PR #30 update failed: HTTP 500: boom\n" +
		"update-prs: PR #50 update failed: plain failure\n"
	if stderr.String() != wantStderr {
		t.Fatalf("stderr = %q, want %q", stderr.String(), wantStderr)
	}
}

func TestRunDiscoveryFailure(t *testing.T) {
	runner := gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		if len(args) >= 2 && args[0] == "pr" && args[1] == "list" {
			return "", &proc.Error{
				Stderr:   "gh: HTTP 500 (https://api.github.com)\n",
				ExitCode: 1,
			}
		}
		t.Fatalf("unexpected gh call: %s", strings.Join(args, " "))
		return "", nil
	})
	var stdout, stderr bytes.Buffer
	status := Run(context.Background(), Options{}, Deps{GH: runner}, &stdout, &stderr)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
	wantStderr := "gh: HTTP 500 (https://api.github.com)\n" +
		"update-prs: gh pr list failed: gh: HTTP 500 (https://api.github.com)\n"
	if stderr.String() != wantStderr {
		t.Fatalf("stderr = %q, want %q", stderr.String(), wantStderr)
	}
}

func TestRunTruncatedDiscoveryRefused(t *testing.T) {
	listed := make([]pullRequest, discoveryLimit)
	for index := range listed {
		listed[index] = pullRequest{
			Number:      index + 1,
			HeadRefName: fmt.Sprintf("branch-%d", index+1),
			BaseRefName: "main",
		}
	}
	var calls []string
	runner := gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		if len(args) >= 2 && args[0] == "pr" && args[1] == "list" {
			return pullRequestsJSON(t, listed...), nil
		}
		t.Fatalf("unexpected gh call: %s", strings.Join(args, " "))
		return "", nil
	})
	var stdout, stderr bytes.Buffer
	status := Run(context.Background(), Options{}, Deps{GH: runner}, &stdout, &stderr)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if len(calls) != 1 {
		t.Fatalf("calls = %q, want only the list call", calls)
	}
	wantStderr := "update-prs: gh pr list returned 100 pull requests, the discovery limit; refusing a possibly truncated set (pass explicit pull request numbers instead)\n"
	if stderr.String() != wantStderr {
		t.Fatalf("stderr = %q, want %q", stderr.String(), wantStderr)
	}
}

func TestRunMetadataLookupFailure(t *testing.T) {
	var calls []string
	runner := gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		if slices.Equal(args, []string{"pr", "view", "10", "--json", "number,headRefName,baseRefName"}) {
			return pullRequestJSON(t, pullRequest{
				Number:      10,
				HeadRefName: "feat/a",
				BaseRefName: "main",
			}), nil
		}
		if slices.Equal(args, []string{"pr", "view", "20", "--json", "number,headRefName,baseRefName"}) {
			return "", &proc.Error{Stderr: "gh: no such pull request\n", ExitCode: 1}
		}
		t.Fatalf("unexpected gh call: %s", strings.Join(args, " "))
		return "", nil
	})
	var stdout, stderr bytes.Buffer
	status := Run(
		context.Background(),
		Options{PullRequests: []int{10, 20}},
		Deps{GH: runner},
		&stdout,
		&stderr,
	)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if len(calls) != 2 {
		t.Fatalf("calls = %q, want only two view calls", calls)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
	wantStderr := "gh: no such pull request\n" +
		"update-prs: PR #20 metadata lookup failed: gh: no such pull request\n"
	if stderr.String() != wantStderr {
		t.Fatalf("stderr = %q, want %q", stderr.String(), wantStderr)
	}
}

func TestRunNoPullRequests(t *testing.T) {
	var calls []string
	runner := gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		if len(args) >= 2 && args[0] == "pr" && args[1] == "list" {
			return "[]", nil
		}
		t.Fatalf("unexpected gh call: %s", strings.Join(args, " "))
		return "", nil
	})
	var stdout, stderr bytes.Buffer
	status := Run(context.Background(), Options{}, Deps{GH: runner}, &stdout, &stderr)
	if status != 0 {
		t.Fatalf("status = %d, want 0", status)
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("stdout = %q, stderr = %q, want empty", stdout.String(), stderr.String())
	}
	if len(calls) != 1 {
		t.Fatalf("calls = %q, want only the list call", calls)
	}
}

func TestRunCancelledContextMakesNoCalls(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runner := gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		t.Fatalf("unexpected gh call: %s", strings.Join(args, " "))
		return "", nil
	})
	var stdout, stderr bytes.Buffer
	status := Run(ctx, Options{}, Deps{GH: runner}, &stdout, &stderr)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
	if stderr.String() != "update-prs: context canceled\n" {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestOrderPullRequestsFallsBackToNumberOrderOnCycle(t *testing.T) {
	ordered := orderPullRequests([]pullRequest{
		{Number: 30, HeadRefName: "feat/c", BaseRefName: "feat/b"},
		{Number: 10, HeadRefName: "feat/a", BaseRefName: "feat/c"},
		{Number: 20, HeadRefName: "feat/b", BaseRefName: "feat/a"},
		{Number: 5, HeadRefName: "feat/r", BaseRefName: "main"},
	})
	got := make([]int, len(ordered))
	for index, pull := range ordered {
		got[index] = pull.Number
	}
	want := []int{5, 10, 20, 30}
	if !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

func TestDefaultDeps(t *testing.T) {
	deps := DefaultDeps()
	if deps.GH == nil {
		t.Fatal("DefaultDeps().GH = nil, want the production gh runner")
	}
}

func TestOrderPullRequestsFollowsDependenciesBeforeNumberOrder(t *testing.T) {
	tests := []struct {
		name  string
		pulls []pullRequest
		want  []int
	}{
		{
			name: "dependent has lower number than base",
			pulls: []pullRequest{
				{Number: 10, HeadRefName: "feat/a", BaseRefName: "feat/base"},
				{Number: 30, HeadRefName: "feat/base", BaseRefName: "main"},
			},
			want: []int{30, 10},
		},
		{
			name: "dependent runs before a higher-numbered independent root",
			pulls: []pullRequest{
				{Number: 10, HeadRefName: "feat/base", BaseRefName: "main"},
				{Number: 5, HeadRefName: "feat/dependent", BaseRefName: "feat/base"},
				{Number: 30, HeadRefName: "feat/other", BaseRefName: "main"},
			},
			want: []int{10, 5, 30},
		},
		{
			name: "dependency between later-listed roots takes precedence over number order",
			pulls: []pullRequest{
				{Number: 10, HeadRefName: "feat/root", BaseRefName: "main"},
				{Number: 5, HeadRefName: "feat/dependent", BaseRefName: "feat/later"},
				{Number: 20, HeadRefName: "feat/later", BaseRefName: "main"},
			},
			want: []int{10, 20, 5},
		},
		{
			name: "multiple dependents sorted among ready pull requests",
			pulls: []pullRequest{
				{Number: 10, HeadRefName: "feat/base", BaseRefName: "main"},
				{Number: 5, HeadRefName: "feat/low", BaseRefName: "feat/base"},
				{Number: 20, HeadRefName: "feat/high", BaseRefName: "feat/base"},
				{Number: 30, HeadRefName: "feat/other", BaseRefName: "main"},
			},
			want: []int{10, 5, 20, 30},
		},
		{
			name: "roots listed in descending number still sort by number",
			pulls: []pullRequest{
				{Number: 30, HeadRefName: "feat/later", BaseRefName: "main"},
				{Number: 10, HeadRefName: "feat/earlier", BaseRefName: "main"},
			},
			want: []int{10, 30},
		},
		{
			name: "self-based pull request is not its own dependency",
			pulls: []pullRequest{
				{Number: 10, HeadRefName: "feat/self", BaseRefName: "feat/self"},
				{Number: 20, HeadRefName: "feat/other", BaseRefName: "main"},
			},
			want: []int{10, 20},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ordered := orderPullRequests(test.pulls)
			got := make([]int, len(ordered))
			for index, pull := range ordered {
				got[index] = pull.Number
			}
			if !slices.Equal(got, test.want) {
				t.Fatalf("order = %v, want %v", got, test.want)
			}
		})
	}
}

func TestUpdatePullRequestFailuresReportAndReturnFalse(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStdout string
		wantStderr string
	}{
		{
			name:       "conflict",
			err:        &proc.Error{Stderr: "cannot update PR branch due to conflicts\n", ExitCode: 1},
			wantStdout: "PR #10 conflict\n",
			wantStderr: "update-prs: PR #10 cannot be updated due to conflicts\n",
		},
		{
			name:       "failure stderr gets a trailing newline",
			err:        &proc.Error{Stderr: "rate limited", ExitCode: 1},
			wantStdout: "PR #10 failed\n",
			wantStderr: "rate limited\nupdate-prs: PR #10 update failed: rate limited\n",
		},
		{
			name:       "plain failure without captured stderr",
			err:        errors.New("plain failure"),
			wantStdout: "PR #10 failed\n",
			wantStderr: "update-prs: PR #10 update failed: plain failure\n",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runner := gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
				if !slices.Equal(args, []string{"pr", "update-branch", "10"}) {
					t.Fatalf("unexpected gh call: %s", strings.Join(args, " "))
				}
				return "", test.err
			})
			var stdout, stderr bytes.Buffer
			if updatePullRequest(context.Background(), Deps{GH: runner}, 10, &stdout, &stderr) {
				t.Fatal("updatePullRequest = true, want false")
			}
			if stdout.String() != test.wantStdout {
				t.Fatalf("stdout = %q, want %q", stdout.String(), test.wantStdout)
			}
			if stderr.String() != test.wantStderr {
				t.Fatalf("stderr = %q, want %q", stderr.String(), test.wantStderr)
			}
		})
	}
}
