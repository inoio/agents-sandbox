package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/changelog"
	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/git"
)

func stubRunChangelogFragment(
	t *testing.T,
	fake func(context.Context, git.Runner, gh.Runner, changelog.Options, io.Writer, io.Writer) int,
) {
	t.Helper()
	stub(t, &runChangelogFragment, fake)
}

func TestRunNewChangelogFragmentHelp(t *testing.T) {
	for _, args := range [][]string{
		{"-h"},
		{"--help"},
		{"fixed", "--help"},
		{"fixed", "Description.", "700", "--help"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			stubRunChangelogFragment(
				t,
				func(context.Context, git.Runner, gh.Runner, changelog.Options, io.Writer, io.Writer) int {
					t.Fatal("runChangelogFragment must not be called for help")
					return 1
				},
			)
			stub(t, &workingDirectory, func() (string, error) {
				t.Fatal("workingDirectory must not be called for help")
				return "", nil
			})
			var stdout, stderr bytes.Buffer
			status := runNewChangelogFragment(context.Background(), args, &stdout, &stderr)
			if status != 0 {
				t.Fatalf("status = %d, want 0", status)
			}
			if !strings.Contains(stdout.String(), "devtool new-changelog-fragment") ||
				!strings.Contains(stdout.String(), "Usage:") ||
				!strings.Contains(stdout.String(), "Exit status:") {
				t.Fatalf("stdout = %q, want help", stdout.String())
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestRunNewChangelogFragmentUsageErrors(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"missing all arguments", nil},
		{"missing description", []string{"fixed"}},
		{"too many arguments", []string{"fixed", "Fix.", "700", "extra"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubRunChangelogFragment(
				t,
				func(context.Context, git.Runner, gh.Runner, changelog.Options, io.Writer, io.Writer) int {
					t.Fatal("runChangelogFragment must not be called on a usage error")
					return 1
				},
			)
			stub(t, &workingDirectory, func() (string, error) {
				t.Fatal("workingDirectory must not be called on a usage error")
				return "", nil
			})
			var stdout, stderr bytes.Buffer
			status := runNewChangelogFragment(context.Background(), tc.args, &stdout, &stderr)
			if status != 2 {
				t.Fatalf("status = %d, want 2", status)
			}
			if stdout.Len() != 0 {
				t.Fatalf("stdout = %q, want empty", stdout.String())
			}
			for _, want := range []string{"usage:", "added", "changed", "deprecated", "docs", "fixed"} {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("stderr = %q, want %q", stderr.String(), want)
				}
			}
		})
	}
}

func TestRunNewChangelogFragmentInvalidType(t *testing.T) {
	stub(t, &workingDirectory, func() (string, error) {
		return t.TempDir(), nil
	})
	var stdout, stderr bytes.Buffer
	status := runNewChangelogFragment(context.Background(), []string{"bogus", "Text."}, &stdout, &stderr)
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
	for _, want := range []string{"usage:", "added", "changed", "deprecated", "docs", "fixed"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr = %q, want %q", stderr.String(), want)
		}
	}
}

func TestRunNewChangelogFragmentParsesOptionsAndForwardsSeam(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want changelog.Options
	}{
		{
			name: "with explicit number",
			args: []string{"fixed", "Fix.", "700"},
			want: changelog.Options{Type: "fixed", Description: "Fix.", Number: "700", Repo: "/default/cwd"},
		},
		{
			name: "without number",
			args: []string{"added", "Entry text."},
			want: changelog.Options{Type: "added", Description: "Entry text.", Number: "", Repo: "/default/cwd"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var gotOptions changelog.Options
			var gotGitRunner git.Runner
			var gotGHRunner gh.Runner
			expectedGitRunner := git.DefaultRunner()
			expectedGHRunner := gh.Default()
			stubRunChangelogFragment(t, func(
				callCtx context.Context,
				gitRunner git.Runner,
				ghRunner gh.Runner,
				options changelog.Options,
				stdout, stderr io.Writer,
			) int {
				if callCtx != ctx {
					t.Errorf("context = %v, want caller context %v", callCtx, ctx)
				}
				cancel()
				if !errors.Is(callCtx.Err(), context.Canceled) {
					t.Errorf("forwarded context did not observe cancellation: %v", callCtx.Err())
				}
				gotOptions = options
				gotGitRunner = gitRunner
				gotGHRunner = ghRunner
				_, _ = io.WriteString(stdout, "seam stdout\n")
				_, _ = io.WriteString(stderr, "seam stderr\n")
				return 17
			})
			stub(t, &workingDirectory, func() (string, error) {
				return "/default/cwd", nil
			})
			var stdout, stderr bytes.Buffer
			status := runNewChangelogFragment(ctx, tc.args, &stdout, &stderr)
			if status != 17 {
				t.Fatalf("status = %d, want 17", status)
			}
			if gotOptions != tc.want {
				t.Fatalf("options = %#v, want %#v", gotOptions, tc.want)
			}
			if gotGitRunner == nil || gotGitRunner != expectedGitRunner {
				t.Fatalf("git runner = %#v, want git.DefaultRunner()", gotGitRunner)
			}
			if gotGHRunner == nil || gotGHRunner != expectedGHRunner {
				t.Fatalf("gh runner = %#v, want gh.Default()", gotGHRunner)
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

func TestRunNewChangelogFragmentWorkingDirectoryFailure(t *testing.T) {
	stubRunChangelogFragment(
		t,
		func(context.Context, git.Runner, gh.Runner, changelog.Options, io.Writer, io.Writer) int {
			t.Fatal("runChangelogFragment must not be called when the working directory fails")
			return 1
		},
	)
	stub(t, &workingDirectory, func() (string, error) {
		return "", errors.New("cwd unavailable")
	})
	var stdout, stderr bytes.Buffer
	status := runNewChangelogFragment(context.Background(), []string{"fixed", "Fix."}, &stdout, &stderr)
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	want := "new-changelog-fragment: cannot determine working directory: cwd unavailable\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
}
