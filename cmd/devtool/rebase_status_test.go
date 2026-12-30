package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/git"
	"github.com/inoio/agents-sandbox/internal/devtool/rebase"
)

func stubRebaseStatus(
	t *testing.T,
	fake func(context.Context, git.Runner, rebase.Options, io.Writer, io.Writer) int,
) {
	t.Helper()
	stub(t, &rebaseStatus, fake)
}

func TestRunRebaseStatusHelp(t *testing.T) {
	for _, argument := range []string{"-h", "--help"} {
		t.Run(argument, func(t *testing.T) {
			stubRebaseStatus(t, func(context.Context, git.Runner, rebase.Options, io.Writer, io.Writer) int {
				t.Fatal("rebaseStatus must not be called for help")
				return 1
			})
			stub(t, &workingDirectory, func() (string, error) {
				t.Fatal("workingDirectory must not be called for help")
				return "", nil
			})
			var stdout, stderr bytes.Buffer
			status := runRebaseStatus(context.Background(), []string{argument}, &stdout, &stderr)
			if status != 0 {
				t.Fatalf("status = %d, want 0", status)
			}
			if !strings.Contains(stdout.String(), "devtool rebase-status") ||
				!strings.Contains(stdout.String(), "Usage:") {
				t.Fatalf("stdout = %q, want help", stdout.String())
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestRunRebaseStatusUsageErrors(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"missing repo value", []string{"--repo"}, "rebase-status: --repo needs a directory\n"},
		{"unknown argument", []string{"--bogus"}, "rebase-status: unknown argument: --bogus\n"},
		{"unknown positional", []string{"extra"}, "rebase-status: unknown argument: extra\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubRebaseStatus(t, func(context.Context, git.Runner, rebase.Options, io.Writer, io.Writer) int {
				t.Fatal("rebaseStatus must not be called on a usage error")
				return 1
			})
			var stdout, stderr bytes.Buffer
			status := runRebaseStatus(context.Background(), tc.args, &stdout, &stderr)
			if status != 2 {
				t.Fatalf("status = %d, want 2", status)
			}
			if stdout.Len() != 0 {
				t.Fatalf("stdout = %q, want empty", stdout.String())
			}
			if stderr.String() != tc.want {
				t.Fatalf("stderr = %q, want %q", stderr.String(), tc.want)
			}
		})
	}
}

func TestRunRebaseStatusExplicitRepo(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var gotOptions rebase.Options
	var gotRunner git.Runner
	expectedRunner := git.DefaultRunner()
	stubRebaseStatus(t, func(
		callCtx context.Context,
		runner git.Runner,
		options rebase.Options,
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
		gotRunner = runner
		_, _ = io.WriteString(stdout, "seam stdout\n")
		_, _ = io.WriteString(stderr, "seam stderr\n")
		return 17
	})
	stub(t, &workingDirectory, func() (string, error) {
		t.Fatal("workingDirectory must not be called with --repo")
		return "", nil
	})
	var stdout, stderr bytes.Buffer
	status := runRebaseStatus(ctx, []string{"--repo", "/some/repo"}, &stdout, &stderr)
	if status != 17 {
		t.Fatalf("status = %d, want 17", status)
	}
	if gotOptions.Repo != "/some/repo" {
		t.Fatalf("options = %#v, want repo /some/repo", gotOptions)
	}
	if gotRunner == nil || gotRunner != expectedRunner {
		t.Fatalf("runner = %#v, want git.DefaultRunner()", gotRunner)
	}
	if stdout.String() != "seam stdout\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if stderr.String() != "seam stderr\n" {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestRunRebaseStatusDefaultWorkingDirectory(t *testing.T) {
	var gotOptions rebase.Options
	stubRebaseStatus(t, func(
		_ context.Context,
		_ git.Runner,
		options rebase.Options,
		_, _ io.Writer,
	) int {
		gotOptions = options
		return 0
	})
	stub(t, &workingDirectory, func() (string, error) {
		return "/default/cwd", nil
	})
	var stdout, stderr bytes.Buffer
	if status := runRebaseStatus(context.Background(), nil, &stdout, &stderr); status != 0 {
		t.Fatalf("status = %d, want 0", status)
	}
	if gotOptions.Repo != "/default/cwd" {
		t.Fatalf("options = %#v, want repo /default/cwd", gotOptions)
	}
}

func TestRunRebaseStatusWorkingDirectoryFailure(t *testing.T) {
	stubRebaseStatus(t, func(context.Context, git.Runner, rebase.Options, io.Writer, io.Writer) int {
		t.Fatal("rebaseStatus must not be called when the working directory fails")
		return 1
	})
	stub(t, &workingDirectory, func() (string, error) {
		return "", errors.New("cwd unavailable")
	})
	var stdout, stderr bytes.Buffer
	status := runRebaseStatus(context.Background(), nil, &stdout, &stderr)
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	want := "rebase-status: cannot determine working directory: cwd unavailable\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
}

func TestRunDispatchesRebaseStatus(t *testing.T) {
	stubRebaseStatus(t, func(
		_ context.Context,
		_ git.Runner,
		options rebase.Options,
		stdout, _ io.Writer,
	) int {
		if options.Repo != "/default/cwd" {
			t.Errorf("options = %#v, want repo /default/cwd", options)
		}
		_, _ = io.WriteString(stdout, "seam stdout\n")
		return 5
	})
	stub(t, &workingDirectory, func() (string, error) {
		return "/default/cwd", nil
	})
	var stdout, stderr bytes.Buffer
	status := run([]string{"rebase-status"}, &stdout, &stderr, envMap())
	if status != 5 {
		t.Fatalf("status = %d, want 5", status)
	}
	if stdout.String() != "seam stdout\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}
