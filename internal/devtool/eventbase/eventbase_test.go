package eventbase

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

type fakeRunner struct {
	calls []call
	run   func(call) (proc.Output, error)
}

type call struct {
	repo string
	env  map[string]string
	args []string
}

func (runner *fakeRunner) Run(
	_ context.Context,
	repo string,
	env map[string]string,
	args ...string,
) (proc.Output, error) {
	recorded := call{repo: repo, env: env, args: slices.Clone(args)}
	runner.calls = append(runner.calls, recorded)
	if runner.run == nil {
		panic("unexpected git call: " + strings.Join(args, " "))
	}
	return runner.run(recorded)
}

func TestRunPush(t *testing.T) {
	t.Parallel()
	t.Run("prints a resolvable before commit", func(t *testing.T) {
		t.Parallel()
		var runner fakeRunner
		runner.run = func(got call) (proc.Output, error) {
			if !slices.Equal(got.args, []string{"cat-file", "-e", "abc123^{commit}"}) {
				t.Fatalf("args = %v", got.args)
			}
			if got.repo != "repo" {
				t.Fatalf("repo = %q, want repo", got.repo)
			}
			return proc.Output{}, nil
		}
		stdout, stderr, status := runWith(t, &runner, Options{Event: "push", Before: "abc123"})
		if status != 0 || stdout != "abc123\n" || stderr != "" {
			t.Fatalf("(status, stdout, stderr) = (%d, %q, %q)", status, stdout, stderr)
		}
	})

	for _, before := range []string{"", "0000000000000000000000000000000000000000"} {
		t.Run("rejects unresolvable before "+before, func(t *testing.T) {
			t.Parallel()
			var runner fakeRunner
			runner.run = func(call) (proc.Output, error) {
				return proc.Output{}, &proc.Error{Stderr: "fatal: bad object\n", ExitCode: 128}
			}
			stdout, stderr, status := runWith(t, &runner, Options{Event: "push", Before: before})
			if status != 1 {
				t.Fatalf("status = %d, want 1", status)
			}
			want := "event-base: push without a resolvable 'before' commit (before='" + before + "')\n"
			if stderr != want || stdout != "" {
				t.Fatalf("stdout = %q, stderr = %q, want %q", stdout, stderr, want)
			}
			if before == "" && len(runner.calls) != 0 {
				t.Fatalf("git calls = %v, want none for an empty before", runner.calls)
			}
		})
	}
}

func TestRunUnsupportedEvents(t *testing.T) {
	t.Parallel()
	for _, event := range []string{"schedule", "workflow_dispatch", "", "unknown"} {
		t.Run(event, func(t *testing.T) {
			t.Parallel()
			var runner fakeRunner
			stdout, stderr, status := runWith(t, &runner, Options{Event: event})
			if status != 1 || stdout != "" {
				t.Fatalf("(status, stdout) = (%d, %q), want (1, empty)", status, stdout)
			}
			want := "event-base: unsupported event '" + event + "'\n"
			if stderr != want {
				t.Fatalf("stderr = %q, want %q", stderr, want)
			}
			if len(runner.calls) != 0 {
				t.Fatalf("git calls = %v, want none", runner.calls)
			}
		})
	}
}

func TestRunMergeGroup(t *testing.T) {
	t.Parallel()
	t.Run("prints the merge-group base SHA", func(t *testing.T) {
		t.Parallel()
		var runner fakeRunner
		stdout, stderr, status := runWith(t, &runner, Options{Event: "merge_group", MergeGroupBaseSHA: "def456"})
		if status != 0 || stdout != "def456\n" || stderr != "" {
			t.Fatalf("(status, stdout, stderr) = (%d, %q, %q)", status, stdout, stderr)
		}
	})
	t.Run("missing base SHA fails", func(t *testing.T) {
		t.Parallel()
		var runner fakeRunner
		stdout, stderr, status := runWith(t, &runner, Options{Event: "merge_group"})
		if status != 1 || stdout != "" {
			t.Fatalf("(status, stdout) = (%d, %q), want (1, empty)", status, stdout)
		}
		if stderr != "event-base: merge_group without GITHUB_MERGE_GROUP_BASE_SHA\n" {
			t.Fatalf("stderr = %q", stderr)
		}
	})
}

func TestRunPullRequestSuccess(t *testing.T) {
	t.Parallel()
	t.Run("fetches base with no-tags and prints merge base", func(t *testing.T) {
		t.Parallel()
		var runner fakeRunner
		callIndex := 0
		runner.run = func(got call) (proc.Output, error) {
			callIndex++
			switch callIndex {
			case 1:
				assertFetchCall(t, got, "main")
				return proc.Output{}, nil
			case 2:
				if !slices.Equal(got.args, []string{"merge-base", "refs/remotes/origin/main", "head456"}) {
					t.Fatalf("merge-base args = %v", got.args)
				}
				return proc.Output{Stdout: "base123\n"}, nil
			default:
				t.Fatalf("unexpected call %d: %v", callIndex, got.args)
				return proc.Output{}, nil
			}
		}
		stdout, stderr, status := runWith(t, &runner, Options{
			Event:   "pull_request",
			BaseRef: "main",
			SHA:     "head456",
		})
		if status != 0 || stdout != "base123\n" || stderr != "" {
			t.Fatalf("(status, stdout, stderr) = (%d, %q, %q)", status, stdout, stderr)
		}
	})

	t.Run("prefers the directly targeted PR base", func(t *testing.T) {
		t.Parallel()
		var runner fakeRunner
		callIndex := 0
		runner.run = func(got call) (proc.Output, error) {
			callIndex++
			switch callIndex {
			case 1:
				assertFetchCall(t, got, "feature")
				return proc.Output{}, nil
			case 2:
				if !slices.Equal(got.args, []string{"merge-base", "refs/remotes/origin/feature", "child"}) {
					t.Fatalf("merge-base args = %v", got.args)
				}
				return proc.Output{Stdout: "feature123\n"}, nil
			default:
				t.Fatalf("unexpected call %d: %v", callIndex, got.args)
				return proc.Output{}, nil
			}
		}
		stdout, stderr, status := runWith(t, &runner, Options{
			Event:              "pull_request",
			BaseRef:            "main",
			PullRequestBaseRef: "feature",
			SHA:                "child",
		})
		if status != 0 || stdout != "feature123\n" || stderr != "" {
			t.Fatalf("(status, stdout, stderr) = (%d, %q, %q)", status, stdout, stderr)
		}
	})

	t.Run("falls back to GITHUB_BASE_REF", func(t *testing.T) {
		t.Parallel()
		var runner fakeRunner
		callIndex := 0
		runner.run = func(got call) (proc.Output, error) {
			callIndex++
			if callIndex == 1 {
				assertFetchCall(t, got, "main")
				return proc.Output{}, nil
			}
			return proc.Output{Stdout: "base123\n"}, nil
		}
		stdout, _, status := runWith(t, &runner, Options{
			Event:              "pull_request",
			BaseRef:            "main",
			PullRequestBaseRef: "",
			SHA:                "head",
		})
		if status != 0 || stdout != "base123\n" {
			t.Fatalf("(status, stdout) = (%d, %q)", status, stdout)
		}
	})
}

func TestRunPullRequestUndecidableInputs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		options Options
		want    string
	}{
		{
			name:    "missing base",
			options: Options{Event: "pull_request", SHA: "head"},
			want:    "event-base: pull_request without GITHUB_BASE_REF\n",
		},
		{
			name:    "missing sha",
			options: Options{Event: "pull_request", BaseRef: "main"},
			want:    "event-base: pull_request without GITHUB_SHA\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var runner fakeRunner
			stdout, stderr, status := runWith(t, &runner, tc.options)
			if status != 1 || stdout != "" || stderr != tc.want {
				t.Fatalf(
					"(status, stdout, stderr) = (%d, %q, %q), want (1, empty, %q)",
					status,
					stdout,
					stderr,
					tc.want,
				)
			}
			if len(runner.calls) != 0 {
				t.Fatalf("git calls = %v, want none", runner.calls)
			}
		})
	}

	t.Run("empty merge-base output is undecidable", func(t *testing.T) {
		t.Parallel()
		var runner fakeRunner
		callIndex := 0
		runner.run = func(got call) (proc.Output, error) {
			callIndex++
			if callIndex == 1 {
				return proc.Output{}, nil
			}
			return proc.Output{Stdout: "\n"}, nil
		}
		stdout, stderr, status := runWith(t, &runner, Options{Event: "pull_request", BaseRef: "main", SHA: "head"})
		if status != 1 || stdout != "" ||
			stderr != "event-base: pull_request: no merge base for origin/main and head\n" {
			t.Fatalf("(status, stdout, stderr) = (%d, %q, %q)", status, stdout, stderr)
		}
	})
}

func TestRunPullRequestGitFailures(t *testing.T) {
	t.Parallel()
	t.Run("fetch failure forwards stderr and propagates status", func(t *testing.T) {
		t.Parallel()
		var runner fakeRunner
		runner.run = func(call) (proc.Output, error) {
			return proc.Output{}, &proc.Error{Stderr: "fatal: fetch failed\n", ExitCode: 128}
		}
		stdout, stderr, status := runWith(t, &runner, Options{Event: "pull_request", BaseRef: "main", SHA: "head"})
		if status != 128 || stdout != "" {
			t.Fatalf("(status, stdout) = (%d, %q), want (128, empty)", status, stdout)
		}
		want := "fatal: fetch failed\nevent-base: pull_request: cannot fetch origin/main\n"
		if stderr != want {
			t.Fatalf("stderr = %q, want %q", stderr, want)
		}
	})

	t.Run("merge-base failure forwards stderr and propagates status", func(t *testing.T) {
		t.Parallel()
		var runner fakeRunner
		callIndex := 0
		runner.run = func(got call) (proc.Output, error) {
			callIndex++
			if callIndex == 1 {
				return proc.Output{}, nil
			}
			return proc.Output{}, &proc.Error{Stderr: "fatal: bad object\n", ExitCode: 128}
		}
		stdout, stderr, status := runWith(t, &runner, Options{Event: "pull_request", BaseRef: "main", SHA: "head"})
		if status != 128 || stdout != "" {
			t.Fatalf("(status, stdout) = (%d, %q), want (128, empty)", status, stdout)
		}
		want := "fatal: bad object\nevent-base: pull_request: no merge base for origin/main and head\n"
		if stderr != want {
			t.Fatalf("stderr = %q, want %q", stderr, want)
		}
	})

	t.Run("merge-base failure without stderr still diagnoses", func(t *testing.T) {
		t.Parallel()
		var runner fakeRunner
		callIndex := 0
		runner.run = func(got call) (proc.Output, error) {
			callIndex++
			if callIndex == 1 {
				return proc.Output{}, nil
			}
			return proc.Output{}, &proc.Error{ExitCode: 1}
		}
		stdout, stderr, status := runWith(t, &runner, Options{Event: "pull_request", BaseRef: "main", SHA: "head"})
		if status != 1 || stdout != "" {
			t.Fatalf("(status, stdout) = (%d, %q), want (1, empty)", status, stdout)
		}
		if stderr != "event-base: pull_request: no merge base for origin/main and head\n" {
			t.Fatalf("stderr = %q", stderr)
		}
	})

	t.Run("non-process git error falls back to status one", func(t *testing.T) {
		t.Parallel()
		var runner fakeRunner
		runner.run = func(call) (proc.Output, error) {
			return proc.Output{}, errors.New("boom")
		}
		_, stderr, status := runWith(t, &runner, Options{Event: "pull_request", BaseRef: "main", SHA: "head"})
		if status != 1 || stderr != "event-base: pull_request: cannot fetch origin/main\n" {
			t.Fatalf("(status, stderr) = (%d, %q)", status, stderr)
		}
	})
}

func assertFetchCall(t *testing.T, got call, branch string) {
	t.Helper()
	if got.repo != "repo" {
		t.Fatalf("fetch repo = %q, want repo", got.repo)
	}
	if !slices.Contains(got.args, "fetch") ||
		!slices.Contains(got.args, "--quiet") ||
		!slices.Contains(got.args, "--no-tags") ||
		!slices.Contains(got.args, "--no-auto-maintenance") ||
		!slices.Contains(got.args, "origin") ||
		!slices.Contains(got.args, "+refs/heads/"+branch+":refs/remotes/origin/"+branch) {
		t.Fatalf("fetch args = %v, want quiet no-tags no-auto-maintenance origin %s", got.args, branch)
	}
}

func runWith(t *testing.T, runner *fakeRunner, options Options) (string, string, int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	status := Run(context.Background(), runner, "repo", options, &stdout, &stderr)
	return stdout.String(), stderr.String(), status
}
