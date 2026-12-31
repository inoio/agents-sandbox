package cleanup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

type failingWriter struct {
	err error
}

func (writer failingWriter) Write([]byte) (int, error) {
	return 0, writer.err
}

type executeGit struct {
	t        *testing.T
	calls    []string
	failures map[string]error
	outputs  map[string]string
	failAll  bool
}

func (g *executeGit) Run(_ context.Context, repo string, args ...string) (string, error) {
	command := strings.Join(args, " ")
	if g.failAll {
		g.t.Fatalf("unexpected git call in %s: %s", repo, command)
	}
	g.calls = append(g.calls, repo+"|"+command)
	if err, ok := g.failures[command]; ok {
		return "", err
	}
	return g.outputs[command], nil
}

func (g *executeGit) RunInput(ctx context.Context, repo, _ string, args ...string) (string, error) {
	return g.Run(ctx, repo, args...)
}

type interactiveExecuteGit struct {
	*executeGit

	interactiveCalls []string
}

func (g *interactiveExecuteGit) RunInteractive(
	ctx context.Context,
	repo string,
	args ...string,
) (string, error) {
	g.interactiveCalls = append(g.interactiveCalls, repo+"|"+strings.Join(args, " "))
	return g.executeGit.Run(ctx, repo, args...)
}

func executeTestOptions() Options {
	options := testOptions()
	options.DryRun = false
	options.AssumeYes = true
	options.Format = "text"
	options.Color = "never"
	return options
}

func executeTestPlan() Plan {
	return Plan{
		Targets: []string{"origin/main"},
		Worktrees: []Entry{
			{
				Kind:   kindWorktree,
				Path:   "/repo/clean",
				Ref:    "clean",
				Branch: "clean",
				Remove: true,
				Stale:  true,
				Age:    20 * 24 * time.Hour,
			},
			{
				Kind:   kindWorktree,
				Path:   "/repo/dirty",
				Ref:    "dirty",
				Branch: "dirty",
				Remove: true,
				Force:  true,
				Stale:  true,
				Age:    20 * 24 * time.Hour,
			},
			{
				Kind:   kindWorktree,
				Path:   "/repo/keep",
				Ref:    "keep",
				Branch: "keep",
				Reason: "unmerged",
				Age:    time.Hour,
			},
		},
		Local: []Entry{
			{
				Kind:     kindLocal,
				Path:     "stale",
				Ref:      "stale",
				Branch:   "stale",
				Remove:   true,
				Stale:    true,
				Age:      20 * 24 * time.Hour,
				ShortSHA: "abc1234",
			},
		},
		Remote: []Entry{
			{
				Kind:   kindRemote,
				Path:   "origin/stale",
				Ref:    "origin/stale",
				Branch: "stale",
				Remove: true,
				Stale:  true,
				Age:    20 * 24 * time.Hour,
				SHA:    "1111111111111111111111111111111111111111",
			},
		},
	}
}

func executePlanOnly(plan Plan) string {
	var builder strings.Builder
	if worktrees := executeRemovedEntries(plan.Worktrees); len(worktrees) > 0 {
		builder.WriteString("Worktrees to remove:\n")
		for _, entry := range worktrees {
			builder.WriteString("  " + entry.Path + "\n")
		}
	}
	if local := executeRemovedEntries(plan.Local); len(local) > 0 {
		builder.WriteString("Local branches to delete:\n")
		for _, entry := range local {
			builder.WriteString("  " + entry.Branch + " (was " + entry.ShortSHA + ")\n")
		}
	}
	if remote := executeRemovedEntries(plan.Remote); len(remote) > 0 {
		builder.WriteString("Origin branches to delete:\n")
		for _, entry := range remote {
			builder.WriteString("  " + entry.Path + "\n")
		}
	}
	if runsAny(plan) {
		builder.WriteString("\n")
	}
	return builder.String()
}

func executeRemovedEntries(entries []Entry) []Entry {
	var removed []Entry
	for _, entry := range entries {
		if entry.Remove {
			removed = append(removed, entry)
		}
	}
	return removed
}

func runsAny(plan Plan) bool {
	return len(executeRemovedEntries(plan.Worktrees))+
		len(executeRemovedEntries(plan.Local))+
		len(executeRemovedEntries(plan.Remote)) > 0
}

func TestExecuteDryRunNeverMutates(t *testing.T) {
	plan := executeTestPlan()

	t.Run("text", func(t *testing.T) {
		options := executeTestOptions()
		options.DryRun = true
		git := &executeGit{t: t, failAll: true}
		deps := Deps{Git: git, IsTerminal: func() bool { return true }}
		var stdout, stderr bytes.Buffer
		status := Execute(
			context.Background(), plan, options, deps, strings.NewReader("y\n"), &stdout, &stderr,
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if want := renderTextForTest(plan, options); stdout.String() != want {
			t.Fatalf("stdout =\n%s\nwant:\n%s", stdout.String(), want)
		}
		if stderr.Len() != 0 {
			t.Fatalf("stderr = %q, want empty", stderr.String())
		}
	})

	t.Run("json", func(t *testing.T) {
		options := executeTestOptions()
		options.DryRun = true
		options.Format = "json"
		git := &executeGit{t: t, failAll: true}
		deps := Deps{Git: git, IsTerminal: func() bool { return false }}
		var stdout, stderr bytes.Buffer
		status := Execute(
			context.Background(), plan, options, deps, strings.NewReader(""), &stdout, &stderr,
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		want := renderJSONForTest(plan, options)
		if stdout.String() != string(want) {
			t.Fatalf("stdout =\n%s\nwant:\n%s", stdout.String(), want)
		}
		if stderr.Len() != 0 {
			t.Fatalf("stderr = %q, want empty", stderr.String())
		}
	})

	t.Run("nil context and stdin use defaults", func(t *testing.T) {
		options := executeTestOptions()
		options.DryRun = true
		git := &executeGit{t: t, failAll: true}
		deps := Deps{Git: git, IsTerminal: func() bool { return false }}
		var stdout, stderr bytes.Buffer
		//nolint:staticcheck // nil context and stdin exercise the command's defaults
		status := Execute(nil, plan, options, deps, nil, &stdout, &stderr)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if want := renderTextForTest(plan, options); stdout.String() != want {
			t.Fatalf("stdout =\n%s\nwant:\n%s", stdout.String(), want)
		}
		if stderr.Len() != 0 {
			t.Fatalf("stderr = %q, want empty", stderr.String())
		}
	})
}

func TestExecuteWriteFailureReturnsError(t *testing.T) {
	writeErr := errors.New("write failed")
	cases := []struct {
		name   string
		format string
	}{
		{name: "json", format: "json"},
		{name: "text", format: "text"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			options := executeTestOptions()
			options.DryRun = true
			options.Format = tc.format
			git := &executeGit{t: t, failAll: true}
			deps := Deps{Git: git, IsTerminal: func() bool { return false }}
			var stderr bytes.Buffer
			status := Execute(
				context.Background(),
				executeTestPlan(),
				options,
				deps,
				strings.NewReader(""),
				failingWriter{err: writeErr},
				&stderr,
			)
			if status != 1 {
				t.Fatalf("status = %d, want 1", status)
			}
			const want = "error: could not write output: write failed\n"
			if stderr.String() != want {
				t.Fatalf("stderr = %q, want %q", stderr.String(), want)
			}
		})
	}
}

type failNthWrite struct {
	writes int
	failAt int
	err    error
}

func (writer *failNthWrite) Write(p []byte) (int, error) {
	writer.writes++
	if writer.writes == writer.failAt {
		return 0, writer.err
	}
	return len(p), nil
}

func TestExecutePromptWriteFailureAborts(t *testing.T) {
	plan := executeTestPlan()
	options := executeTestOptions()
	options.AssumeYes = false
	git := &executeGit{t: t, failAll: true}
	deps := Deps{Git: git, IsTerminal: func() bool { return true }}
	stdout := &failNthWrite{failAt: 2, err: errors.New("prompt failed")}
	var stderr bytes.Buffer
	status := Execute(
		context.Background(), plan, options, deps, strings.NewReader("y\n"), stdout, &stderr,
	)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	const wantStderr = "error: could not write output: prompt failed\n"
	if stderr.String() != wantStderr {
		t.Fatalf("stderr = %q, want %q", stderr.String(), wantStderr)
	}
}

func TestExecuteNonTTYAbortsAfterPlan(t *testing.T) {
	plan := executeTestPlan()
	options := executeTestOptions()
	options.AssumeYes = false
	git := &executeGit{t: t, failAll: true}
	deps := Deps{Git: git, IsTerminal: func() bool { return false }}
	var stdout, stderr bytes.Buffer
	status := Execute(
		context.Background(), plan, options, deps, strings.NewReader("y\n"), &stdout, &stderr,
	)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if stdout.String() != executePlanOnly(plan) {
		t.Fatalf("stdout = %q, want plan only %q", stdout.String(), executePlanOnly(plan))
	}
	wantStderr := "error: refusing to delete without a terminal; re-run with --yes to confirm\n"
	if stderr.String() != wantStderr {
		t.Fatalf("stderr = %q, want %q", stderr.String(), wantStderr)
	}
}

func TestExecuteNonTTYZeroActionsDoesNotAbort(t *testing.T) {
	plan := Plan{
		Worktrees: []Entry{
			{
				Kind:   kindWorktree,
				Path:   "/repo/keep",
				Branch: "keep",
				Reason: "unmerged",
				Age:    time.Hour,
			},
		},
	}
	options := executeTestOptions()
	options.AssumeYes = false
	git := &executeGit{t: t, failAll: true}
	deps := Deps{Git: git, IsTerminal: func() bool { return false }}
	var stdout, stderr bytes.Buffer
	status := Execute(
		context.Background(), plan, options, deps, strings.NewReader(""), &stdout, &stderr,
	)
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
	want := "Remaining worktrees:\n" +
		"  /repo/keep [keep] (1h) [unmerged]\n\n" +
		"done: removed 0 worktree(s), deleted 0 local branch(es), deleted 0 origin branch(es)\n"
	if stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
}

func TestExecuteInteractiveConfirmation(t *testing.T) {
	plan := executeTestPlan()
	prompt := "About to remove 2 worktree(s), delete 1 local and 1 origin branch(es). Continue? [y/N] "

	t.Run("n aborts", func(t *testing.T) {
		options := executeTestOptions()
		options.AssumeYes = false
		git := &executeGit{t: t, failAll: true}
		deps := Deps{Git: git, IsTerminal: func() bool { return true }}
		var stdout, stderr bytes.Buffer
		status := Execute(
			context.Background(), plan, options, deps, strings.NewReader("n\n"), &stdout, &stderr,
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if stdout.String() != executePlanOnly(plan)+prompt {
			t.Fatalf("stdout = %q, want plan plus prompt %q", stdout.String(), executePlanOnly(plan)+prompt)
		}
		if stderr.String() != "error: aborted\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("empty reply aborts", func(t *testing.T) {
		options := executeTestOptions()
		options.AssumeYes = false
		git := &executeGit{t: t, failAll: true}
		deps := Deps{Git: git, IsTerminal: func() bool { return true }}
		var stdout, stderr bytes.Buffer
		status := Execute(
			context.Background(), plan, options, deps, strings.NewReader("\n"), &stdout, &stderr,
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if stderr.String() != "error: aborted\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	for _, tc := range []struct {
		name  string
		input string
	}{
		{name: "empty stdin", input: ""},
		{name: "partial line at EOF", input: "y"},
	} {
		t.Run("EOF aborts silently: "+tc.name, func(t *testing.T) {
			options := executeTestOptions()
			options.AssumeYes = false
			git := &executeGit{t: t, failAll: true}
			deps := Deps{Git: git, IsTerminal: func() bool { return true }}
			var stdout, stderr bytes.Buffer
			status := Execute(
				context.Background(),
				plan,
				options,
				deps,
				strings.NewReader(tc.input),
				&stdout,
				&stderr,
			)
			if status != 1 {
				t.Fatalf("status = %d, want 1", status)
			}
			if stdout.String() != executePlanOnly(plan)+prompt {
				t.Fatalf(
					"stdout = %q, want plan plus prompt %q",
					stdout.String(),
					executePlanOnly(plan)+prompt,
				)
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q, want empty", stderr.String())
			}
		})
	}

	t.Run("json keeps prompt off stdout", func(t *testing.T) {
		options := executeTestOptions()
		options.AssumeYes = false
		options.Format = "json"
		git := &executeGit{t: t}
		deps := Deps{Git: git, IsTerminal: func() bool { return true }}
		var stdout, stderr bytes.Buffer
		status := Execute(
			context.Background(), plan, options, deps, strings.NewReader("y\n"), &stdout, &stderr,
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if !json.Valid(stdout.Bytes()) {
			t.Fatalf("stdout is not valid json: %q", stdout.String())
		}
		if stderr.String() != prompt {
			t.Fatalf("stderr = %q, want prompt %q", stderr.String(), prompt)
		}
	})

	for _, tc := range []struct {
		name  string
		reply string
	}{
		{name: "y", reply: "y\n"},
		{name: "yes", reply: "yes\n"},
		{name: "YES", reply: "YES\n"},
		{name: "space padded y", reply: "  y  \n"},
		{name: "tab wrapped yes", reply: "\tyes\t\n"},
	} {
		t.Run("accepts "+tc.name, func(t *testing.T) {
			options := executeTestOptions()
			options.AssumeYes = false
			git := &executeGit{t: t}
			deps := Deps{Git: git, IsTerminal: func() bool { return true }}
			var stdout, stderr bytes.Buffer
			status := Execute(
				context.Background(),
				plan,
				options,
				deps,
				strings.NewReader(tc.reply),
				&stdout,
				&stderr,
			)
			if status != 0 {
				t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
			}
			wantCalls := []string{
				".|worktree remove /repo/clean",
				".|worktree remove --force /repo/dirty",
				".|rev-parse --short stale",
				".|branch -D stale",
				".|push --quiet origin --delete --force-with-lease=refs/heads/stale:1111111111111111111111111111111111111111 stale",
			}
			if strings.Join(git.calls, "\n") != strings.Join(wantCalls, "\n") {
				t.Fatalf("calls = %q, want %q", git.calls, wantCalls)
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q, want empty", stderr.String())
			}
			if !strings.HasPrefix(stdout.String(), executePlanOnly(plan)+prompt) {
				t.Fatalf("stdout = %q, want plan plus prompt prefix", stdout.String())
			}
		})
	}
}

func TestExecuteConfirmationCanceled(t *testing.T) {
	plan := executeTestPlan()
	options := executeTestOptions()
	options.AssumeYes = false
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	git := &executeGit{t: t, failAll: true}
	deps := Deps{Git: git, IsTerminal: func() bool { return true }}
	reader, writer := io.Pipe()
	var stdout, stderr bytes.Buffer
	status := Execute(ctx, plan, options, deps, reader, &stdout, &stderr)
	_ = writer.Close()
	_ = reader.Close()
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	const prompt = "About to remove 2 worktree(s), delete 1 local and 1 origin branch(es). Continue? [y/N] "
	if stdout.String() != executePlanOnly(plan)+prompt {
		t.Fatalf("stdout = %q, want plan plus prompt", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestExecuteAssumeYesRunsMutations(t *testing.T) {
	plan := executeTestPlan()
	options := executeTestOptions()
	git := &executeGit{t: t}
	deps := Deps{Git: git, IsTerminal: func() bool { return false }}
	var stdout, stderr bytes.Buffer
	status := Execute(
		context.Background(), plan, options, deps, strings.NewReader(""), &stdout, &stderr,
	)
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	wantCalls := []string{
		".|worktree remove /repo/clean",
		".|worktree remove --force /repo/dirty",
		".|rev-parse --short stale",
		".|branch -D stale",
		".|push --quiet origin --delete --force-with-lease=refs/heads/stale:1111111111111111111111111111111111111111 stale",
	}
	if strings.Join(git.calls, "\n") != strings.Join(wantCalls, "\n") {
		t.Fatalf("calls = %q, want %q", git.calls, wantCalls)
	}
	want := executePlanOnly(plan) +
		"Remaining worktrees:\n" +
		"  /repo/keep [keep] (1h) [unmerged]\n\n" +
		"done: removed 2 worktree(s), deleted 1 local branch(es), deleted 1 origin branch(es)\n"
	if stdout.String() != want {
		t.Fatalf("stdout =\n%s\nwant:\n%s", stdout.String(), want)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestExecuteUsesInteractiveGitForRemotePush(t *testing.T) {
	plan := executeTestPlan()
	options := executeTestOptions()
	git := &interactiveExecuteGit{executeGit: &executeGit{t: t}}
	deps := Deps{Git: git, IsTerminal: func() bool { return false }}
	var stdout, stderr bytes.Buffer
	status := Execute(
		context.Background(), plan, options, deps, strings.NewReader(""), &stdout, &stderr,
	)
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	want := ".|push --quiet origin --delete --force-with-lease=refs/heads/stale:1111111111111111111111111111111111111111 stale"
	if len(git.interactiveCalls) != 1 || git.interactiveCalls[0] != want {
		t.Fatalf("interactive calls = %q, want only %q", git.interactiveCalls, want)
	}
}

func TestExecuteRefreshesLocalBranchShortSHA(t *testing.T) {
	plan := Plan{
		Targets: []string{"origin/main"},
		Local: []Entry{
			{
				Kind:     kindLocal,
				Path:     "stale",
				Ref:      "stale",
				Branch:   "stale",
				Remove:   true,
				Stale:    true,
				Age:      20 * 24 * time.Hour,
				ShortSHA: "abc1234",
			},
		},
	}

	t.Run("text keeps planned SHA in the plan", func(t *testing.T) {
		options := executeTestOptions()
		git := &executeGit{
			t:       t,
			outputs: map[string]string{"rev-parse --short stale": "def5678\n"},
		}
		deps := Deps{Git: git, IsTerminal: func() bool { return false }}
		var stdout, stderr bytes.Buffer
		status := Execute(
			context.Background(), plan, options, deps, strings.NewReader(""), &stdout, &stderr,
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		wantPlan := "Local branches to delete:\n  stale (was abc1234)\n\n"
		if !strings.HasPrefix(stdout.String(), wantPlan) {
			t.Fatalf("stdout = %q, want plan prefix %q", stdout.String(), wantPlan)
		}
	})

	t.Run("json reports refreshed SHA", func(t *testing.T) {
		options := executeTestOptions()
		options.Format = "json"
		git := &executeGit{
			t:       t,
			outputs: map[string]string{"rev-parse --short stale": "def5678\n"},
		}
		deps := Deps{Git: git, IsTerminal: func() bool { return false }}
		var stdout, stderr bytes.Buffer
		status := Execute(
			context.Background(), plan, options, deps, strings.NewReader(""), &stdout, &stderr,
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if !json.Valid(stdout.Bytes()) {
			t.Fatalf("stdout is not valid json: %q", stdout.String())
		}
		if !strings.Contains(stdout.String(), `"sha": "def5678"`) {
			t.Fatalf("stdout = %q, want refreshed sha def5678", stdout.String())
		}
		if strings.Contains(stdout.String(), "abc1234") {
			t.Fatalf("stdout = %q, must not report stale planned sha", stdout.String())
		}
		wantCalls := []string{
			".|rev-parse --short stale",
			".|branch -D stale",
		}
		if strings.Join(git.calls, "\n") != strings.Join(wantCalls, "\n") {
			t.Fatalf("calls = %q, want %q", git.calls, wantCalls)
		}
	})
}

func TestExecuteActionFailures(t *testing.T) {
	t.Run("text continues and counts failures", func(t *testing.T) {
		plan := Plan{
			Worktrees: []Entry{
				{
					Kind:   kindWorktree,
					Path:   "/repo/old",
					Branch: "old",
					Remove: true,
					Age:    20 * 24 * time.Hour,
				},
			},
			Local: []Entry{
				{
					Kind:     kindLocal,
					Path:     "old",
					Branch:   "old",
					Remove:   true,
					Age:      20 * 24 * time.Hour,
					ShortSHA: "abc1234",
				},
			},
			Remote: []Entry{
				{
					Kind:   kindRemote,
					Path:   "origin/old",
					Branch: "old",
					Remove: true,
					Age:    20 * 24 * time.Hour,
					SHA:    "1111111111111111111111111111111111111111",
				},
			},
		}
		options := executeTestOptions()
		git := &executeGit{
			t: t,
			failures: map[string]error{
				"worktree remove /repo/old": &proc.Error{ExitCode: 1},
				"branch -D old":             &proc.Error{ExitCode: 1},
				"push --quiet origin --delete --force-with-lease=refs/heads/old:1111111111111111111111111111111111111111 old": &proc.Error{
					ExitCode: 1,
				},
			},
		}
		deps := Deps{Git: git, IsTerminal: func() bool { return false }}
		var stdout, stderr bytes.Buffer
		status := Execute(
			context.Background(), plan, options, deps, strings.NewReader(""), &stdout, &stderr,
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		wantStderr := "error: could not remove worktree /repo/old\n" +
			"error: could not delete local branch old\n" +
			"error: could not delete origin/old\n" +
			"3 action(s) failed\n"
		if stderr.String() != wantStderr {
			t.Fatalf("stderr = %q, want %q", stderr.String(), wantStderr)
		}
		wantStdout := executePlanOnly(plan) +
			"done: removed 0 worktree(s), deleted 0 local branch(es), deleted 0 origin branch(es)\n"
		if stdout.String() != wantStdout {
			t.Fatalf("stdout = %q, want %q", stdout.String(), wantStdout)
		}
		if len(git.calls) != 4 {
			t.Fatalf("calls = %q, want the refresh and all three actions attempted", git.calls)
		}
	})

	t.Run("json reports only successful removals", func(t *testing.T) {
		plan := Plan{
			Targets: []string{"origin/main"},
			Local: []Entry{
				{
					Kind:     kindLocal,
					Path:     "stale",
					Ref:      "stale",
					Branch:   "stale",
					Remove:   true,
					Age:      20 * 24 * time.Hour,
					ShortSHA: "abc1234",
				},
			},
		}
		options := executeTestOptions()
		options.Format = "json"
		git := &executeGit{
			t: t,
			failures: map[string]error{
				"branch -D stale": &proc.Error{Stderr: "fatal: nope\n", ExitCode: 1},
			},
		}
		deps := Deps{Git: git, IsTerminal: func() bool { return false }}
		var stdout, stderr bytes.Buffer
		status := Execute(
			context.Background(), plan, options, deps, strings.NewReader(""), &stdout, &stderr,
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		wantStderr := "fatal: nope\n" +
			"error: could not delete local branch stale\n" +
			"1 action(s) failed\n"
		if stderr.String() != wantStderr {
			t.Fatalf("stderr = %q, want %q", stderr.String(), wantStderr)
		}
		wantStdout := `{
  "dryRun": false,
  "targets": [
    "origin/main"
  ],
  "removed": {
    "worktrees": [],
    "localBranches": [],
    "originBranches": []
  },
  "skipped": [],
  "remaining": {
    "worktrees": [],
    "localBranches": [],
    "originBranches": []
  },
  "failures": 1
}
`
		if stdout.String() != wantStdout {
			t.Fatalf("stdout =\n%s\nwant:\n%s", stdout.String(), wantStdout)
		}
	})
}

type cancelingGit struct {
	t      *testing.T
	cancel context.CancelFunc
	calls  []string
}

func (g *cancelingGit) Run(ctx context.Context, repo string, args ...string) (string, error) {
	g.calls = append(g.calls, repo+"|"+strings.Join(args, " "))
	g.cancel()
	return "", ctx.Err()
}

func (g *cancelingGit) RunInput(ctx context.Context, repo, _ string, args ...string) (string, error) {
	return g.Run(ctx, repo, args...)
}

func TestExecuteSkipsRemainingRemovalGroupsOnCanceledContext(t *testing.T) {
	cases := []struct {
		name string
		plan Plan
	}{
		{
			name: "local branches",
			plan: Plan{
				Local: []Entry{{
					Kind: kindLocal, Path: "stale", Branch: "stale", Remove: true,
				}},
			},
		},
		{
			name: "origin branches",
			plan: Plan{
				Remote: []Entry{{
					Kind: kindRemote, Path: "origin/stale", Branch: "stale", Remove: true,
				}},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			options := executeTestOptions()
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			git := &executeGit{t: t, failAll: true}
			deps := Deps{Git: git, IsTerminal: func() bool { return false }}
			var stdout, stderr bytes.Buffer
			status := Execute(
				ctx, tc.plan, options, deps, strings.NewReader(""), &stdout, &stderr,
			)
			if status != 1 {
				t.Fatalf("status = %d, want 1", status)
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestExecuteCancelsLocalBranchPreflight(t *testing.T) {
	plan := Plan{
		Local: []Entry{{
			Kind: kindLocal, Path: "stale", Branch: "stale", Remove: true,
		}},
	}
	options := executeTestOptions()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	git := &cancelingGit{t: t, cancel: cancel}
	deps := Deps{Git: git, IsTerminal: func() bool { return false }}
	var stdout, stderr bytes.Buffer
	status := Execute(ctx, plan, options, deps, strings.NewReader(""), &stdout, &stderr)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if len(git.calls) != 1 || git.calls[0] != ".|rev-parse --short stale" {
		t.Fatalf("calls = %q, want only the in-flight preflight", git.calls)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestExecuteStopsRemovalsOnCancel(t *testing.T) {
	plan := executeTestPlan()
	options := executeTestOptions()
	ctx, cancel := context.WithCancel(context.Background())
	git := &cancelingGit{t: t, cancel: cancel}
	deps := Deps{Git: git, IsTerminal: func() bool { return false }}
	var stdout, stderr bytes.Buffer
	status := Execute(ctx, plan, options, deps, strings.NewReader(""), &stdout, &stderr)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if len(git.calls) != 1 {
		t.Fatalf("calls = %q, want only the in-flight removal", git.calls)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}
