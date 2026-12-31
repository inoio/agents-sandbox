package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/cleanup"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

type cleanupCLIGit struct {
	t        *testing.T
	calls    []string
	failures map[string]error
}

func (g *cleanupCLIGit) Run(_ context.Context, repo string, args ...string) (string, error) {
	command := strings.Join(args, " ")
	g.calls = append(g.calls, repo+"|"+command)
	if err, ok := g.failures[command]; ok {
		return "", err
	}
	return "", nil
}

func (g *cleanupCLIGit) RunInput(ctx context.Context, repo, _ string, args ...string) (string, error) {
	return g.Run(ctx, repo, args...)
}

func cleanupTestDeps(t *testing.T, git *cleanupCLIGit) cleanup.Deps {
	t.Helper()
	deps := cleanup.DefaultDeps()
	deps.Git = git
	deps.IsTerminal = func() bool { return false }
	return deps
}

func stubCleanupStdoutTerminal(t *testing.T, isTerminal bool) {
	t.Helper()
	stub(t, &cleanupStdoutIsTerminal, func() bool { return isTerminal })
}

func TestCleanupMergedBranchesHelp(t *testing.T) {
	stubCleanupStdoutTerminal(t, false)
	stub(t, &cleanupDefaultDeps, func() cleanup.Deps {
		t.Error("cleanupDefaultDeps must not be called for help")
		return cleanup.Deps{}
	})
	stub(t, &cleanupBuildPlan, func(
		context.Context,
		cleanup.Options,
		cleanup.Deps,
		io.Writer,
		io.Writer,
	) (cleanup.Plan, int, bool) {
		t.Error("cleanupBuildPlan must not be called for help")
		return cleanup.Plan{}, 0, false
	})
	stub(t, &cleanupExecute, func(
		context.Context,
		cleanup.Plan,
		cleanup.Options,
		cleanup.Deps,
		io.Reader,
		io.Writer,
		io.Writer,
	) int {
		t.Error("cleanupExecute must not be called for help")
		return 1
	})
	wantHelp := `devtool cleanup-merged-branches - prune merged branches and their worktrees, then report what is left.

Usage:
  devtool cleanup-merged-branches [options]

Options:
  -n, --dry-run            Print the plan and change nothing. Skips the remote
                           refresh too, so remote-tracking refs stay untouched.
  -f, --force              Remove worktrees that have uncommitted/untracked changes.
  -y, --yes                Skip the interactive confirmation. Required when stdin
                           or stdout is not a terminal, or the run aborts.
  --older-than <dur>       Only act on entries whose tip is at least this old
                           (default 0 = no age filter). Suffixes: s m h d w.
  --stale <dur>            Age at/after which a remaining entry is stale (default 14d).
  --fresh <dur>            Window for keeping a just-created worktree with no commits
                           of its own (default 30m; 0 disables just this check). A
                           worktree at the local default branch or newer is always kept.
  --local-only             Do not delete origin branches.
  --remote-only            Do not touch worktrees or local branches.
  --exclude <glob>         Keep matching branches/worktrees (repeatable).
  --no-gh                  Do not use the GitHub CLI to detect merged PRs.
  --no-fetch               Do not run ` + "`git fetch --prune origin`" + ` first.
  --color <when>           auto (default), always, never. Also honours NO_COLOR.
  --format <kind>          text (default) or json.
  -q, --quiet              Print only the destructive-action plan and the summary;
                           omit the remaining inventory.
  --configure              Set fetch.prune=true in this repo and exit.
  -h, --help               Show this help.

Exit status: 0 on success (or after --configure); 1 on a runtime error; 2 on a
usage error; git and gh failures propagate their stderr and exit status.
`
	for _, argument := range []string{"-h", "--help"} {
		t.Run(argument, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			status := run(
				[]string{"cleanup-merged-branches", argument}, &stdout, &stderr, envMap(),
			)
			if status != 0 {
				t.Fatalf("status = %d, want 0; stderr = %q", status, stderr.String())
			}
			if stdout.String() != wantHelp {
				t.Fatalf("stdout = %q, want %q", stdout.String(), wantHelp)
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestCleanupMergedBranchesFlags(t *testing.T) {
	stubCleanupStdoutTerminal(t, false)
	wantPlan := cleanup.Plan{
		Targets: []string{"origin/main"},
		Worktrees: []cleanup.Entry{
			{Kind: "worktree", Path: "/repo/old", Remove: true},
		},
	}
	cases := []struct {
		name string
		args []string
		want cleanup.Options
	}{
		{
			name: "long flags",
			args: []string{
				"--dry-run",
				"--force",
				"--yes",
				"--quiet",
				"--local-only",
				"--no-gh",
				"--no-fetch",
				"--older-than", "2h",
				"--stale=3d",
				"--fresh", "45m",
				"--exclude", "foo",
				"--exclude=bar",
				"--color", "always",
				"--format", "text",
			},
			want: cleanup.Options{
				DryRun:     true,
				Force:      true,
				AssumeYes:  true,
				LocalOnly:  true,
				RemoteOnly: false,
				NoGH:       true,
				NoFetch:    true,
				Quiet:      true,
				Configure:  false,
				OlderThan:  2 * time.Hour,
				StaleAfter: 3 * 24 * time.Hour,
				FreshAfter: 45 * time.Minute,
				Excludes:   []string{"foo", "bar"},
				Color:      "always",
				Format:     "text",
			},
		},
		{
			name: "short flags",
			args: []string{
				"-n", "-f", "-y", "-q", "--remote-only", "--exclude", "baz", "--color", "never",
			},
			want: cleanup.Options{
				DryRun:     true,
				Force:      true,
				AssumeYes:  true,
				LocalOnly:  false,
				RemoteOnly: true,
				NoGH:       false,
				NoFetch:    false,
				Quiet:      true,
				Configure:  false,
				OlderThan:  0,
				StaleAfter: 14 * 24 * time.Hour,
				FreshAfter: 30 * time.Minute,
				Excludes:   []string{"baz"},
				Color:      "never",
				Format:     "text",
			},
		},
		{
			name: "json format disables color",
			args: []string{"--format", "json", "--color", "always"},
			want: cleanup.Options{
				DryRun:     false,
				Force:      false,
				AssumeYes:  false,
				LocalOnly:  false,
				RemoteOnly: false,
				NoGH:       false,
				NoFetch:    false,
				Quiet:      false,
				Configure:  false,
				OlderThan:  0,
				StaleAfter: 14 * 24 * time.Hour,
				FreshAfter: 30 * time.Minute,
				Excludes:   nil,
				Color:      "never",
				Format:     "json",
			},
		},
		{
			name: "defaults",
			args: []string{"--color", "never"},
			want: cleanup.Options{
				DryRun:     false,
				Force:      false,
				AssumeYes:  false,
				LocalOnly:  false,
				RemoteOnly: false,
				NoGH:       false,
				NoFetch:    false,
				Quiet:      false,
				Configure:  false,
				OlderThan:  0,
				StaleAfter: 14 * 24 * time.Hour,
				FreshAfter: 30 * time.Minute,
				Excludes:   nil,
				Color:      "never",
				Format:     "text",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			git := &cleanupCLIGit{t: t}
			deps := cleanupTestDeps(t, git)
			stub(t, &cleanupDefaultDeps, func() cleanup.Deps { return deps })
			var gotOptions cleanup.Options
			var gotPlan cleanup.Plan
			var gotDeps cleanup.Deps
			var gotStdin io.Reader
			stub(t, &cleanupBuildPlan, func(
				_ context.Context,
				options cleanup.Options,
				callDeps cleanup.Deps,
				_, _ io.Writer,
			) (cleanup.Plan, int, bool) {
				gotOptions = options
				if callDeps.Git != git {
					t.Errorf("BuildPlan deps.Git = %#v, want test git", callDeps.Git)
				}
				return wantPlan, 0, true
			})
			stub(t, &cleanupExecute, func(
				_ context.Context,
				plan cleanup.Plan,
				options cleanup.Options,
				callDeps cleanup.Deps,
				stdin io.Reader,
				stdout, stderr io.Writer,
			) int {
				gotPlan = plan
				gotDeps = callDeps
				gotStdin = stdin
				_, _ = io.WriteString(stdout, "seam stdout\n")
				_, _ = io.WriteString(stderr, "seam stderr\n")
				return 17
			})
			args := append([]string{"cleanup-merged-branches"}, tc.args...)
			var stdout, stderr bytes.Buffer
			status := run(args, &stdout, &stderr, envMap())
			if status != 17 {
				t.Fatalf("status = %d, want 17; stderr = %q", status, stderr.String())
			}
			if !reflect.DeepEqual(gotOptions, tc.want) {
				t.Fatalf("options = %#v, want %#v", gotOptions, tc.want)
			}
			if !reflect.DeepEqual(gotPlan, wantPlan) {
				t.Fatalf("plan = %#v, want %#v", gotPlan, wantPlan)
			}
			if gotDeps.Git != git {
				t.Fatalf("Execute deps.Git = %#v, want test git", gotDeps.Git)
			}
			if gotStdin == nil {
				t.Fatal("Execute stdin is nil, want os.Stdin")
			}
			if stdout.String() != "seam stdout\n" {
				t.Fatalf("stdout = %q", stdout.String())
			}
			if stderr.String() != "seam stderr\n" {
				t.Fatalf("stderr = %q", stderr.String())
			}
		})
	}
}

func TestParseCleanupDuration(t *testing.T) {
	valid := []struct {
		value string
		want  time.Duration
	}{
		{"0", 0},
		{"30s", 30 * time.Second},
		{"5m", 5 * time.Minute},
		{"2h", 2 * time.Hour},
		{"3d", 72 * time.Hour},
		{"1w", 7 * 24 * time.Hour},
		{"2", 48 * time.Hour},
		{"05m", 5 * time.Minute},
	}
	for _, tc := range valid {
		got, ok := parseCleanupDuration(tc.value)
		if !ok || got != tc.want {
			t.Errorf("parseCleanupDuration(%q) = (%s, %v), want (%s, true)",
				tc.value, got, ok, tc.want)
		}
	}
	for _, value := range []string{
		"", "abc", "-1s", "1x", "1.5h", "1h ", " 1h", "s",
		"99999999999999999999999999999999", "999999999999999999w",
	} {
		if got, ok := parseCleanupDuration(value); ok {
			t.Errorf("parseCleanupDuration(%q) = (%s, true), want false", value, got)
		}
	}
}

func TestDefaultCleanupStdoutIsTerminal(t *testing.T) {
	readFile, writeFile, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	previous := os.Stdout
	os.Stdout = writeFile
	t.Cleanup(func() {
		os.Stdout = previous
		_ = readFile.Close()
		_ = writeFile.Close()
	})
	if defaultCleanupStdoutIsTerminal() {
		t.Fatal("defaultCleanupStdoutIsTerminal() = true for a pipe, want false")
	}
}

func TestCleanupMergedBranchesConfigure(t *testing.T) {
	stubCleanupStdoutTerminal(t, false)
	cases := []struct {
		name       string
		args       []string
		failures   map[string]error
		wantStatus int
		wantCalls  []string
		wantStdout string
		wantStderr string
	}{
		{
			name:       "sets fetch.prune",
			args:       []string{"--configure"},
			wantStatus: 0,
			wantCalls: []string{
				".|rev-parse --git-dir",
				".|config fetch.prune true",
			},
			wantStdout: "set fetch.prune=true\n",
		},
		{
			name:       "dry run reports without setting",
			args:       []string{"--configure", "--dry-run"},
			wantStatus: 0,
			wantCalls: []string{
				".|rev-parse --git-dir",
			},
			wantStdout: "would set fetch.prune=true\n",
		},
		{
			name: "not in repository",
			args: []string{"--configure"},
			failures: map[string]error{
				"rev-parse --git-dir": &proc.Error{
					Stderr:   "fatal: not a git repository\n",
					ExitCode: 128,
				},
			},
			wantStatus: 1,
			wantCalls: []string{
				".|rev-parse --git-dir",
			},
			wantStderr: "error: not inside a git repository\n",
		},
		{
			name: "config failure propagates",
			args: []string{"--configure"},
			failures: map[string]error{
				"config fetch.prune true": &proc.Error{
					Stderr:   "fatal: could not lock config file\n",
					ExitCode: 128,
				},
			},
			wantStatus: 128,
			wantCalls: []string{
				".|rev-parse --git-dir",
				".|config fetch.prune true",
			},
			wantStderr: "fatal: could not lock config file\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			git := &cleanupCLIGit{t: t, failures: tc.failures}
			deps := cleanupTestDeps(t, git)
			stub(t, &cleanupDefaultDeps, func() cleanup.Deps { return deps })
			stub(t, &cleanupBuildPlan, func(
				context.Context,
				cleanup.Options,
				cleanup.Deps,
				io.Writer,
				io.Writer,
			) (cleanup.Plan, int, bool) {
				t.Fatal("cleanupBuildPlan must not be called for --configure")
				return cleanup.Plan{}, 0, false
			})
			stub(t, &cleanupExecute, func(
				context.Context,
				cleanup.Plan,
				cleanup.Options,
				cleanup.Deps,
				io.Reader,
				io.Writer,
				io.Writer,
			) int {
				t.Fatal("cleanupExecute must not be called for --configure")
				return 1
			})
			args := append([]string{"cleanup-merged-branches"}, tc.args...)
			var stdout, stderr bytes.Buffer
			status := run(args, &stdout, &stderr, envMap())
			if status != tc.wantStatus {
				t.Fatalf("status = %d, want %d; stderr = %q", status, tc.wantStatus, stderr.String())
			}
			if !reflect.DeepEqual(git.calls, tc.wantCalls) {
				t.Fatalf("calls = %q, want %q", git.calls, tc.wantCalls)
			}
			if stdout.String() != tc.wantStdout {
				t.Fatalf("stdout = %q, want %q", stdout.String(), tc.wantStdout)
			}
			if stderr.String() != tc.wantStderr {
				t.Fatalf("stderr = %q, want %q", stderr.String(), tc.wantStderr)
			}
		})
	}
}

func TestCleanupMergedBranchesConfigureWriteFailure(t *testing.T) {
	stubCleanupStdoutTerminal(t, false)
	cases := []struct {
		name      string
		args      []string
		wantCalls []string
	}{
		{
			name:      "dry run",
			args:      []string{"--configure", "--dry-run"},
			wantCalls: []string{".|rev-parse --git-dir"},
		},
		{
			name: "sets config",
			args: []string{"--configure"},
			wantCalls: []string{
				".|rev-parse --git-dir",
				".|config fetch.prune true",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			git := &cleanupCLIGit{t: t}
			deps := cleanupTestDeps(t, git)
			stub(t, &cleanupDefaultDeps, func() cleanup.Deps { return deps })
			var stderr bytes.Buffer
			args := append([]string{"cleanup-merged-branches"}, tc.args...)
			status := run(
				args,
				failingWriter{err: errors.New("disk full")},
				&stderr,
				envMap(),
			)
			if status != 1 {
				t.Fatalf("status = %d, want 1", status)
			}
			if !reflect.DeepEqual(git.calls, tc.wantCalls) {
				t.Fatalf("calls = %q, want %q", git.calls, tc.wantCalls)
			}
			const wantStderr = "error: could not write output: disk full\n"
			if stderr.String() != wantStderr {
				t.Fatalf("stderr = %q, want %q", stderr.String(), wantStderr)
			}
		})
	}
}

func TestCleanupMergedBranchesUsageErrors(t *testing.T) {
	stubCleanupStdoutTerminal(t, false)
	stub(t, &cleanupDefaultDeps, func() cleanup.Deps {
		t.Error("cleanupDefaultDeps must not be called on a usage error")
		return cleanup.Deps{}
	})
	stub(t, &cleanupBuildPlan, func(
		context.Context,
		cleanup.Options,
		cleanup.Deps,
		io.Writer,
		io.Writer,
	) (cleanup.Plan, int, bool) {
		t.Error("cleanupBuildPlan must not be called on a usage error")
		return cleanup.Plan{}, 0, false
	})
	stub(t, &cleanupExecute, func(
		context.Context,
		cleanup.Plan,
		cleanup.Options,
		cleanup.Deps,
		io.Reader,
		io.Writer,
		io.Writer,
	) int {
		t.Error("cleanupExecute must not be called on a usage error")
		return 1
	})

	exactCases := []struct {
		name   string
		args   []string
		stderr string
	}{
		{
			name:   "invalid color",
			args:   []string{"--color", "bogus"},
			stderr: "error: invalid --color value: bogus\n",
		},
		{
			name:   "invalid format",
			args:   []string{"--format", "xml"},
			stderr: "error: invalid --format value: xml\n",
		},
		{
			name:   "invalid older-than",
			args:   []string{"--older-than", "nope"},
			stderr: "error: invalid --older-than value: nope\n",
		},
		{
			name:   "invalid stale equals form",
			args:   []string{"--stale=bad"},
			stderr: "error: invalid --stale value: bad\n",
		},
		{
			name:   "invalid fresh",
			args:   []string{"--fresh", "1x"},
			stderr: "error: invalid --fresh value: 1x\n",
		},
		{
			name:   "missing older-than value",
			args:   []string{"--older-than"},
			stderr: "error: option --older-than requires a value\n",
		},
		{
			name:   "missing exclude value",
			args:   []string{"--exclude"},
			stderr: "error: option --exclude requires a value\n",
		},
		{
			name:   "missing color value",
			args:   []string{"--color"},
			stderr: "error: option --color requires a value\n",
		},
		{
			name:   "missing format value",
			args:   []string{"--format"},
			stderr: "error: option --format requires a value\n",
		},
	}
	for _, tc := range exactCases {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"cleanup-merged-branches"}, tc.args...)
			var stdout, stderr bytes.Buffer
			status := run(args, &stdout, &stderr, envMap())
			if status != 2 {
				t.Fatalf("status = %d, want 2", status)
			}
			if stdout.Len() != 0 {
				t.Fatalf("stdout = %q, want empty", stdout.String())
			}
			if stderr.String() != tc.stderr {
				t.Fatalf("stderr = %q, want %q", stderr.String(), tc.stderr)
			}
		})
	}

	for _, argument := range []string{"--bogus", "extra"} {
		t.Run("unknown "+argument, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			status := run(
				[]string{"cleanup-merged-branches", argument}, &stdout, &stderr, envMap(),
			)
			if status != 2 {
				t.Fatalf("status = %d, want 2", status)
			}
			if stdout.Len() != 0 {
				t.Fatalf("stdout = %q, want empty", stdout.String())
			}
			if !strings.HasPrefix(stderr.String(), "error: unknown argument: "+argument+"\n\n") {
				t.Fatalf("stderr = %q, want unknown-argument prefix", stderr.String())
			}
			if !strings.Contains(stderr.String(), "Usage:") {
				t.Fatalf("stderr = %q, want usage", stderr.String())
			}
		})
	}
}

func TestCleanupMergedBranchesSeamErrors(t *testing.T) {
	stubCleanupStdoutTerminal(t, false)
	t.Run("build plan failure preserves stderr and status", func(t *testing.T) {
		git := &cleanupCLIGit{t: t}
		deps := cleanupTestDeps(t, git)
		stub(t, &cleanupDefaultDeps, func() cleanup.Deps { return deps })
		stub(t, &cleanupBuildPlan, func(
			_ context.Context,
			options cleanup.Options,
			callDeps cleanup.Deps,
			_, stderr io.Writer,
		) (cleanup.Plan, int, bool) {
			if options.Format != "text" || callDeps.Git != git {
				t.Fatalf("BuildPlan options=%#v deps=%#v", options, callDeps)
			}
			_, _ = io.WriteString(stderr, "fatal: plan failed\n")
			return cleanup.Plan{}, 13, false
		})
		stub(t, &cleanupExecute, func(
			context.Context,
			cleanup.Plan,
			cleanup.Options,
			cleanup.Deps,
			io.Reader,
			io.Writer,
			io.Writer,
		) int {
			t.Fatal("cleanupExecute must not be called when BuildPlan fails")
			return 1
		})
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"cleanup-merged-branches", "--color", "never"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 13 {
			t.Fatalf("status = %d, want 13", status)
		}
		if stdout.Len() != 0 {
			t.Fatalf("stdout = %q, want empty", stdout.String())
		}
		if stderr.String() != "fatal: plan failed\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("execute failure returns status and stream output", func(t *testing.T) {
		git := &cleanupCLIGit{t: t}
		deps := cleanupTestDeps(t, git)
		stub(t, &cleanupDefaultDeps, func() cleanup.Deps { return deps })
		stub(t, &cleanupBuildPlan, func(
			context.Context,
			cleanup.Options,
			cleanup.Deps,
			io.Writer,
			io.Writer,
		) (cleanup.Plan, int, bool) {
			return cleanup.Plan{}, 0, true
		})
		stub(t, &cleanupExecute, func(
			_ context.Context,
			_ cleanup.Plan,
			options cleanup.Options,
			callDeps cleanup.Deps,
			_ io.Reader,
			stdout, stderr io.Writer,
		) int {
			if options.Color != "never" || callDeps.Git != git {
				t.Fatalf("Execute options=%#v deps=%#v", options, callDeps)
			}
			_, _ = io.WriteString(stdout, "execute out\n")
			_, _ = io.WriteString(stderr, "execute err\n")
			return 7
		})
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"cleanup-merged-branches", "--color", "never"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 7 {
			t.Fatalf("status = %d, want 7", status)
		}
		if stdout.String() != "execute out\n" || stderr.String() != "execute err\n" {
			t.Fatalf("stdout=%q stderr=%q", stdout.String(), stderr.String())
		}
	})
}

func TestResolveCleanupColor(t *testing.T) {
	cases := []struct {
		name             string
		colorWhen        string
		format           string
		stdoutIsTerminal bool
		noColor          bool
		want             string
	}{
		{"auto on tty", "auto", "text", true, false, "always"},
		{"auto honours NO_COLOR", "auto", "text", true, true, "never"},
		{"auto off tty", "auto", "text", false, false, "never"},
		{"explicit always ignores NO_COLOR", "always", "text", false, true, "always"},
		{"explicit never", "never", "text", true, false, "never"},
		{"json disables color", "always", "json", true, false, "never"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveCleanupColor(
				tc.colorWhen, tc.format, tc.stdoutIsTerminal, tc.noColor,
			)
			if got != tc.want {
				t.Fatalf("resolveCleanupColor() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCleanupMergedBranchesNoColorEnvironment(t *testing.T) {
	stubCleanupStdoutTerminal(t, true)
	plan := cleanup.Plan{
		Worktrees: []cleanup.Entry{
			{
				Kind:   "worktree",
				Path:   "/repo/old",
				Branch: "old",
				Reason: "unmerged",
				Stale:  true,
				Age:    20 * 24 * time.Hour,
			},
		},
	}
	cases := []struct {
		name   string
		color  string
		noCol  string
		escape bool
	}{
		{name: "explicit never", color: "never", noCol: "", escape: false},
		{name: "auto on terminal", color: "auto", noCol: "", escape: true},
		{name: "auto with NO_COLOR", color: "auto", noCol: "1", escape: false},
		{name: "explicit always", color: "always", noCol: "", escape: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			git := &cleanupCLIGit{t: t}
			deps := cleanupTestDeps(t, git)
			stub(t, &cleanupDefaultDeps, func() cleanup.Deps { return deps })
			var gotOptions cleanup.Options
			stub(t, &cleanupBuildPlan, func(
				_ context.Context,
				opts cleanup.Options,
				_ cleanup.Deps,
				_, _ io.Writer,
			) (cleanup.Plan, int, bool) {
				gotOptions = opts
				return plan, 0, true
			})
			stub(t, &cleanupExecute, func(
				ctx context.Context,
				gotPlan cleanup.Plan,
				opts cleanup.Options,
				deps cleanup.Deps,
				_ io.Reader,
				stdout, stderr io.Writer,
			) int {
				return cleanup.Execute(ctx, gotPlan, opts, deps, nil, stdout, stderr)
			})
			args := []string{"cleanup-merged-branches", "--dry-run", "--color", tc.color}
			var stdout, stderr bytes.Buffer
			status := run(
				args,
				&stdout,
				&stderr,
				envValues(map[string]string{"NO_COLOR": tc.noCol}),
			)
			if status != 0 {
				t.Fatalf("status = %d, want 0; stderr = %q", status, stderr.String())
			}
			if gotOptions.Color == "" {
				t.Fatal("resolved color is empty")
			}
			hasEscape := strings.Contains(stdout.String(), "\x1b[")
			if hasEscape != tc.escape {
				t.Fatalf(
					"stdout = %q, escape=%v want %v (resolved color %q)",
					stdout.String(),
					hasEscape,
					tc.escape,
					gotOptions.Color,
				)
			}
		})
	}
}
