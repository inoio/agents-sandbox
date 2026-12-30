package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/drift"
	"github.com/inoio/agents-sandbox/internal/devtool/git"
)

func stubUpstreamDrift(
	t *testing.T,
	fake func(context.Context, git.Runner, drift.Options, io.Writer, io.Writer) int,
) {
	t.Helper()
	stub(t, &upstreamDrift, fake)
}

func TestRunUpstreamDriftHelp(t *testing.T) {
	for _, argument := range []string{"-h", "--help"} {
		t.Run(argument, func(t *testing.T) {
			stubUpstreamDrift(t, func(context.Context, git.Runner, drift.Options, io.Writer, io.Writer) int {
				t.Fatal("upstreamDrift must not be called for help")
				return 1
			})
			stub(t, &workingDirectory, func() (string, error) {
				t.Fatal("workingDirectory must not be called for help")
				return "", nil
			})
			var stdout, stderr bytes.Buffer
			status := runUpstreamDrift(context.Background(), []string{argument}, &stdout, &stderr)
			if status != 0 {
				t.Fatalf("status = %d, want 0", status)
			}
			if !strings.Contains(stdout.String(), "devtool upstream-drift") ||
				!strings.Contains(stdout.String(), "Usage:") {
				t.Fatalf("stdout = %q, want help", stdout.String())
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestRunUpstreamDriftUsageErrors(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"missing base value", []string{"--base"}, "upstream-drift: --base needs a ref\n"},
		{"missing repo value", []string{"--repo"}, "upstream-drift: --repo needs a directory\n"},
		{"unknown argument", []string{"--bogus"}, "upstream-drift: unknown argument: --bogus\n"},
		{"unknown positional", []string{"extra"}, "upstream-drift: unknown argument: extra\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubUpstreamDrift(t, func(context.Context, git.Runner, drift.Options, io.Writer, io.Writer) int {
				t.Fatal("upstreamDrift must not be called on a usage error")
				return 1
			})
			var stdout, stderr bytes.Buffer
			status := runUpstreamDrift(context.Background(), tc.args, &stdout, &stderr)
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

func TestRunUpstreamDriftParsesOptionsAndForwardsSeam(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var gotOptions drift.Options
	var gotRunner git.Runner
	expectedRunner := git.DefaultRunner()
	stubUpstreamDrift(t, func(
		callCtx context.Context,
		runner git.Runner,
		options drift.Options,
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
	status := runUpstreamDrift(ctx,
		[]string{"--base", "develop", "--repo", "/some/repo", "--no-fetch", "--quiet"},
		&stdout,
		&stderr,
	)
	if status != 17 {
		t.Fatalf("status = %d, want 17", status)
	}
	want := drift.Options{Base: "develop", Repo: "/some/repo", NoFetch: true, Quiet: true}
	if gotOptions != want {
		t.Fatalf("options = %#v, want %#v", gotOptions, want)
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

func TestRunUpstreamDriftDefaults(t *testing.T) {
	var gotOptions drift.Options
	stubUpstreamDrift(t, func(
		_ context.Context,
		_ git.Runner,
		options drift.Options,
		_, _ io.Writer,
	) int {
		gotOptions = options
		return 0
	})
	stub(t, &workingDirectory, func() (string, error) {
		return "/default/cwd", nil
	})
	var stdout, stderr bytes.Buffer
	if status := runUpstreamDrift(context.Background(), nil, &stdout, &stderr); status != 0 {
		t.Fatalf("status = %d, want 0", status)
	}
	want := drift.Options{Base: "origin/main", Repo: "/default/cwd", NoFetch: false, Quiet: false}
	if gotOptions != want {
		t.Fatalf("options = %#v, want %#v", gotOptions, want)
	}
}

func TestRunUpstreamDriftWorkingDirectoryFailure(t *testing.T) {
	stubUpstreamDrift(t, func(context.Context, git.Runner, drift.Options, io.Writer, io.Writer) int {
		t.Fatal("upstreamDrift must not be called when the working directory fails")
		return 1
	})
	stub(t, &workingDirectory, func() (string, error) {
		return "", errors.New("cwd unavailable")
	})
	var stdout, stderr bytes.Buffer
	status := runUpstreamDrift(context.Background(), nil, &stdout, &stderr)
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	want := "upstream-drift: cannot determine working directory: cwd unavailable\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
}

func TestRunContextDispatchesUpstreamDrift(t *testing.T) {
	var gotOptions drift.Options
	stubUpstreamDrift(t, func(
		_ context.Context,
		_ git.Runner,
		options drift.Options,
		_, _ io.Writer,
	) int {
		gotOptions = options
		return 0
	})
	stub(t, &workingDirectory, func() (string, error) {
		return "/repo", nil
	})
	var stdout, stderr bytes.Buffer
	status := runContext(
		context.Background(),
		[]string{"upstream-drift", "--no-fetch"},
		&stdout,
		&stderr,
		envMap(),
	)
	if status != 0 || stderr.Len() != 0 {
		t.Fatalf("status = %d stderr = %q, want 0 and empty", status, stderr.String())
	}
	want := drift.Options{Base: "origin/main", Repo: "/repo", NoFetch: true, Quiet: false}
	if gotOptions != want {
		t.Fatalf("options = %#v, want %#v", gotOptions, want)
	}
}
