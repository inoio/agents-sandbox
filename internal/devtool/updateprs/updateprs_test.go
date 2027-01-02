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
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/poll"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

const testMetadataJSON = "number,headRefName,baseRefName,isCrossRepository"

type testClock struct {
	now time.Time
}

func (c *testClock) Now() time.Time { return c.now }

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
		case slices.Equal(args, []string{"pr", "list", "--author", "@me", "--state", "open", "--limit", "100", "--json", testMetadataJSON}):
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
		"pr list --author @me --state open --limit 100 --json " + testMetadataJSON,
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
	heads := map[int]string{5: "old-5", 10: "old-10", 20: "old-20", 30: "old-30"}
	var updated []int
	runner := gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		if len(args) >= 2 && args[0] == "pr" && args[1] == "list" {
			return pullRequestsJSON(t, listed...), nil
		}
		if len(args) == 5 && args[0] == "pr" && args[1] == "view" && args[3] == "--json" && args[4] == "headRefOid" {
			number, err := strconv.Atoi(args[2])
			if err != nil {
				t.Fatalf("parse PR number: %v", err)
			}
			return fmt.Sprintf(`{"headRefOid":%q}`, heads[number]), nil
		}
		if len(args) == 3 && args[0] == "pr" && args[1] == "update-branch" {
			number, err := strconv.Atoi(args[2])
			if err != nil {
				t.Fatalf("parse PR number: %v", err)
			}
			updated = append(updated, number)
			heads[number] = fmt.Sprintf("new-%d", number)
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
	heads := map[int]string{10: "old-10", 20: "old-20", 30: "old-30"}
	var calls []string
	runner := gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		if len(args) == 5 && args[0] == "pr" && args[1] == "view" && args[3] == "--json" {
			number, err := strconv.Atoi(args[2])
			if err != nil {
				t.Fatalf("parse PR number: %v", err)
			}
			if args[4] == "headRefOid" {
				return fmt.Sprintf(`{"headRefOid":%q}`, heads[number]), nil
			}
			meta, ok := metas[number]
			if !ok {
				t.Fatalf("unexpected view number: %d", number)
			}
			return pullRequestJSON(t, meta), nil
		}
		if len(args) == 3 && args[0] == "pr" && args[1] == "update-branch" {
			number, err := strconv.Atoi(args[2])
			if err != nil {
				t.Fatalf("parse PR number: %v", err)
			}
			heads[number] = fmt.Sprintf("new-%d", number)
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
		"pr view 10 --json " + testMetadataJSON,
		"pr view 20 --json " + testMetadataJSON,
		"pr view 30 --json " + testMetadataJSON,
		"pr view 10 --json headRefOid",
		"pr update-branch 10",
		"pr view 10 --json headRefOid",
		"pr view 20 --json headRefOid",
		"pr update-branch 20",
		"pr view 20 --json headRefOid",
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
		if slices.Equal(args, []string{"pr", "view", "10", "--json", testMetadataJSON}) {
			return pullRequestJSON(t, pullRequest{
				Number:      10,
				HeadRefName: "feat/a",
				BaseRefName: "main",
			}), nil
		}
		if slices.Equal(args, []string{"pr", "view", "20", "--json", testMetadataJSON}) {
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
	ordered := planUpdates([]pullRequest{
		{Number: 30, HeadRefName: "feat/c", BaseRefName: "feat/b"},
		{Number: 10, HeadRefName: "feat/a", BaseRefName: "feat/c"},
		{Number: 20, HeadRefName: "feat/b", BaseRefName: "feat/a"},
		{Number: 5, HeadRefName: "feat/r", BaseRefName: "main"},
	}).ordered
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
	if deps.Clock == nil {
		t.Fatal("DefaultDeps().Clock = nil, want the real clock")
	}
	if deps.Sleeper == nil {
		t.Fatal("DefaultDeps().Sleeper = nil, want the real sleeper")
	}
}

func TestDepsWithDefaults(t *testing.T) {
	defaulted := Deps{}.withDefaults()
	if defaulted.GH == nil || defaulted.Clock == nil || defaulted.Sleeper == nil {
		t.Fatalf("withDefaults() = %#v, want all dependencies set", defaulted)
	}
	runner := gh.RunnerFunc(func(context.Context, ...string) (string, error) { return "", nil })
	clock := &testClock{now: time.Unix(1, 0)}
	sleeper := poll.SleeperFunc(func(context.Context, time.Duration) error { return nil })
	kept := Deps{GH: runner, Clock: clock, Sleeper: sleeper}.withDefaults()
	if kept.Clock != clock {
		t.Fatal("withDefaults() replaced an explicit clock")
	}
	if err := kept.Sleeper.Sleep(context.Background(), 0); err != nil {
		t.Fatalf("explicit sleeper not kept: %v", err)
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
		{
			name: "cross-repository head does not shadow an upstream base branch",
			pulls: []pullRequest{
				{Number: 30, HeadRefName: "feat/base", BaseRefName: "main"},
				{Number: 10, HeadRefName: "feat/child", BaseRefName: "feat/base"},
				{Number: 5, HeadRefName: "feat/base", BaseRefName: "main", IsCrossRepository: true},
			},
			want: []int{5, 30, 10},
		},
		{
			name: "distinct fork branch name keeps the upstream dependency order",
			pulls: []pullRequest{
				{Number: 30, HeadRefName: "feat/base", BaseRefName: "main"},
				{Number: 10, HeadRefName: "feat/child", BaseRefName: "feat/base"},
				{Number: 5, HeadRefName: "fork/same-name", BaseRefName: "main", IsCrossRepository: true},
			},
			want: []int{5, 30, 10},
		},
		{
			name: "cross-repository pull request remains eligible as a dependent",
			pulls: []pullRequest{
				{Number: 30, HeadRefName: "feat/base", BaseRefName: "main"},
				{Number: 5, HeadRefName: "feat/fork-child", BaseRefName: "feat/base", IsCrossRepository: true},
			},
			want: []int{30, 5},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ordered := planUpdates(test.pulls).ordered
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
			if outcome := updatePullRequest(
				context.Background(),
				Deps{GH: runner},
				10,
				false,
				&stdout,
				&stderr,
			); outcome != updateFailed {
				t.Fatalf("updatePullRequest = %d, want updateFailed", outcome)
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

func TestRunSkipsHeadWaitWhenBaseAlreadyUpToDate(t *testing.T) {
	listed := []pullRequest{
		{Number: 10, HeadRefName: "feat/base", BaseRefName: "main"},
		{Number: 20, HeadRefName: "feat/child", BaseRefName: "feat/base"},
	}
	var updates []int
	headReads := make(map[int]int)
	runner := gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		if len(args) >= 2 && args[0] == "pr" && args[1] == "list" {
			return pullRequestsJSON(t, listed...), nil
		}
		if len(args) == 5 && args[0] == "pr" && args[1] == "view" && args[3] == "--json" && args[4] == "headRefOid" {
			number, err := strconv.Atoi(args[2])
			if err != nil {
				t.Fatalf("parse PR number: %v", err)
			}
			headReads[number]++
			return `{"headRefOid":"old-head"}`, nil
		}
		if len(args) == 3 && args[0] == "pr" && args[1] == "update-branch" {
			number, err := strconv.Atoi(args[2])
			if err != nil {
				t.Fatalf("parse PR number: %v", err)
			}
			updates = append(updates, number)
			if number == 10 {
				return "✓ PR branch already up-to-date", nil
			}
			return "✓ PR branch updated", nil
		}
		t.Fatalf("unexpected gh call: %s", strings.Join(args, " "))
		return "", nil
	})
	sleeper := poll.SleeperFunc(func(context.Context, time.Duration) error {
		t.Fatal("unexpected sleep while the base was already up-to-date")
		return nil
	})
	deps := Deps{GH: runner, Clock: &testClock{now: time.Unix(0, 0)}, Sleeper: sleeper}
	var stdout, stderr bytes.Buffer
	status := Run(context.Background(), Options{}, deps, &stdout, &stderr)
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr = %q", status, stderr.String())
	}
	if !slices.Equal(updates, []int{10, 20}) {
		t.Fatalf("updates = %v, want [10 20]", updates)
	}
	if headReads[10] != 1 || headReads[20] != 0 {
		t.Fatalf("head reads = %v, want one read for the base only", headReads)
	}
	if stdout.String() != "PR #10 already up-to-date\nPR #20 updated\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestRunBaseHeadTimeoutSkipsDependents(t *testing.T) {
	listed := []pullRequest{
		{Number: 10, HeadRefName: "feat/base", BaseRefName: "main"},
		{Number: 20, HeadRefName: "feat/child", BaseRefName: "feat/base"},
		{Number: 30, HeadRefName: "feat/top", BaseRefName: "feat/child"},
	}
	var updates []int
	headReads := 0
	runner := gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		if len(args) >= 2 && args[0] == "pr" && args[1] == "list" {
			return pullRequestsJSON(t, listed...), nil
		}
		if len(args) == 5 && args[0] == "pr" && args[1] == "view" && args[3] == "--json" && args[4] == "headRefOid" {
			if args[2] != "10" {
				t.Fatalf("unexpected head read: %s", strings.Join(args, " "))
			}
			headReads++
			return `{"headRefOid":"unchanged"}`, nil
		}
		if len(args) == 3 && args[0] == "pr" && args[1] == "update-branch" {
			if args[2] != "10" {
				t.Fatalf("unexpected update: %s", strings.Join(args, " "))
			}
			updates = append(updates, 10)
			return "✓ PR branch updated", nil
		}
		t.Fatalf("unexpected gh call: %s", strings.Join(args, " "))
		return "", nil
	})
	clock := &testClock{now: time.Unix(0, 0)}
	var slept time.Duration
	sleeper := poll.SleeperFunc(func(_ context.Context, delay time.Duration) error {
		slept += delay
		clock.now = clock.now.Add(delay)
		return nil
	})
	deps := Deps{GH: runner, Clock: clock, Sleeper: sleeper}
	var stdout, stderr bytes.Buffer
	status := Run(context.Background(), Options{}, deps, &stdout, &stderr)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if !slices.Equal(updates, []int{10}) {
		t.Fatalf("updates = %v, want only the base", updates)
	}
	if headReads <= 1 {
		t.Fatalf("head reads = %d, want polling reads", headReads)
	}
	if slept != headWaitTimeout {
		t.Fatalf("slept = %s, want %s", slept, headWaitTimeout)
	}
	wantStdout := "PR #10 updated\nPR #20 not updated\nPR #30 not updated\n"
	if stdout.String() != wantStdout {
		t.Fatalf("stdout = %q, want %q", stdout.String(), wantStdout)
	}
	wantStderr := "update-prs: PR #10 head did not change in time\n" +
		"update-prs: PR #20 not updated: upstream PR #10 head did not change in time\n" +
		"update-prs: PR #30 not updated: upstream PR #10 head did not change in time\n"
	if stderr.String() != wantStderr {
		t.Fatalf("stderr = %q, want %q", stderr.String(), wantStderr)
	}
}

func TestRunBaseHeadLookupFailureSkipsUpdate(t *testing.T) {
	listed := []pullRequest{
		{Number: 10, HeadRefName: "feat/base", BaseRefName: "main"},
		{Number: 20, HeadRefName: "feat/child", BaseRefName: "feat/base"},
	}
	var updates []int
	runner := gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		if len(args) >= 2 && args[0] == "pr" && args[1] == "list" {
			return pullRequestsJSON(t, listed...), nil
		}
		if len(args) == 5 && args[0] == "pr" && args[1] == "view" && args[3] == "--json" && args[4] == "headRefOid" {
			if args[2] != "10" {
				t.Fatalf("unexpected head read: %s", strings.Join(args, " "))
			}
			return "", &proc.Error{Stderr: "gh: head lookup failed\n", ExitCode: 1}
		}
		if len(args) == 3 && args[0] == "pr" && args[1] == "update-branch" {
			if args[2] != "20" {
				t.Fatalf("unexpected update: %s", strings.Join(args, " "))
			}
			updates = append(updates, 20)
			return "✓ PR branch updated", nil
		}
		t.Fatalf("unexpected gh call: %s", strings.Join(args, " "))
		return "", nil
	})
	var stdout, stderr bytes.Buffer
	status := Run(context.Background(), Options{}, Deps{GH: runner}, &stdout, &stderr)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if !slices.Equal(updates, []int{20}) {
		t.Fatalf("updates = %v, want [20]", updates)
	}
	if stdout.String() != "PR #10 failed\nPR #20 updated\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
	wantStderr := "gh: head lookup failed\n" +
		"update-prs: PR #10 head lookup failed: gh: head lookup failed\n"
	if stderr.String() != wantStderr {
		t.Fatalf("stderr = %q, want %q", stderr.String(), wantStderr)
	}
}

func TestRunOrdersCrossRepositoryCollisionFromGitHubJSON(t *testing.T) {
	listed := `[` +
		`{"number":30,"headRefName":"feat/base","baseRefName":"main","isCrossRepository":false},` +
		`{"number":10,"headRefName":"feat/child","baseRefName":"feat/base","isCrossRepository":false},` +
		`{"number":5,"headRefName":"feat/base","baseRefName":"main","isCrossRepository":true}` +
		`]`
	heads := map[int]string{30: "old-30"}
	var updates []int
	runner := gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		if len(args) >= 2 && args[0] == "pr" && args[1] == "list" {
			return listed, nil
		}
		if len(args) == 5 && args[0] == "pr" && args[1] == "view" && args[3] == "--json" && args[4] == "headRefOid" {
			number, err := strconv.Atoi(args[2])
			if err != nil {
				t.Fatalf("parse PR number: %v", err)
			}
			return fmt.Sprintf(`{"headRefOid":%q}`, heads[number]), nil
		}
		if len(args) == 3 && args[0] == "pr" && args[1] == "update-branch" {
			number, err := strconv.Atoi(args[2])
			if err != nil {
				t.Fatalf("parse PR number: %v", err)
			}
			updates = append(updates, number)
			if number == 30 {
				heads[30] = "new-30"
			}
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
	if !slices.Equal(updates, []int{5, 30, 10}) {
		t.Fatalf("updates = %v, want [5 30 10]", updates)
	}
	if stdout.String() != "PR #5 updated\nPR #30 updated\nPR #10 updated\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestWaitForHeadChangeRetriesUntilHeadMoves(t *testing.T) {
	heads := []string{"old", "old", "new"}
	reads := 0
	runner := gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		if !slices.Equal(args, []string{"pr", "view", "10", "--json", "headRefOid"}) {
			t.Fatalf("unexpected gh call: %s", strings.Join(args, " "))
		}
		head := heads[min(reads, len(heads)-1)]
		reads++
		return fmt.Sprintf(`{"headRefOid":%q}`, head), nil
	})
	clock := &testClock{now: time.Unix(0, 0)}
	var slept []time.Duration
	sleeper := poll.SleeperFunc(func(_ context.Context, delay time.Duration) error {
		slept = append(slept, delay)
		clock.now = clock.now.Add(delay)
		return nil
	})
	deps := Deps{GH: runner, Clock: clock, Sleeper: sleeper}
	if !waitForHeadChange(context.Background(), deps, 10, "old") {
		t.Fatal("waitForHeadChange = false, want true")
	}
	if reads != 3 {
		t.Fatalf("reads = %d, want 3", reads)
	}
	if !slices.Equal(slept, []time.Duration{headPollInterval, headPollInterval}) {
		t.Fatalf("slept = %v, want two poll intervals", slept)
	}
}

func TestWaitForHeadChangeStopsWhenSleepIsCancelled(t *testing.T) {
	runner := gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		if !slices.Equal(args, []string{"pr", "view", "10", "--json", "headRefOid"}) {
			t.Fatalf("unexpected gh call: %s", strings.Join(args, " "))
		}
		return `{"headRefOid":"old"}`, nil
	})
	sleeper := poll.SleeperFunc(func(context.Context, time.Duration) error {
		return context.Canceled
	})
	deps := Deps{GH: runner, Clock: &testClock{now: time.Unix(0, 0)}, Sleeper: sleeper}
	if waitForHeadChange(context.Background(), deps, 10, "old") {
		t.Fatal("waitForHeadChange = true, want false")
	}
}
