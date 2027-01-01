package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/updateprs"
)

func stubUpdatePRs(
	t *testing.T,
	fake func(context.Context, updateprs.Options, updateprs.Deps, io.Writer, io.Writer) int,
) {
	t.Helper()
	stub(t, &updatePRs, fake)
}

func TestRunUpdatePRsHelp(t *testing.T) {
	for _, argument := range []string{"-h", "--help"} {
		t.Run(argument, func(t *testing.T) {
			stubUpdatePRs(t, func(context.Context, updateprs.Options, updateprs.Deps, io.Writer, io.Writer) int {
				t.Fatal("updatePRs must not be called for help")
				return 1
			})
			var stdout, stderr bytes.Buffer
			status := runUpdatePRs(context.Background(), []string{argument}, &stdout, &stderr)
			if status != 0 {
				t.Fatalf("status = %d, want 0", status)
			}
			if !strings.Contains(stdout.String(), "devtool update-prs") ||
				!strings.Contains(stdout.String(), "Usage:") {
				t.Fatalf("stdout = %q, want help", stdout.String())
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestRunUpdatePRsUsageErrors(t *testing.T) {
	for _, argument := range []string{"abc", "0", "-1", "--bogus"} {
		t.Run(argument, func(t *testing.T) {
			stubUpdatePRs(t, func(context.Context, updateprs.Options, updateprs.Deps, io.Writer, io.Writer) int {
				t.Fatal("updatePRs must not be called on a usage error")
				return 1
			})
			var stdout, stderr bytes.Buffer
			status := runUpdatePRs(context.Background(), []string{argument}, &stdout, &stderr)
			if status != 2 {
				t.Fatalf("status = %d, want 2", status)
			}
			if stdout.Len() != 0 {
				t.Fatalf("stdout = %q, want empty", stdout.String())
			}
			want := "update-prs: expected a pull request number: " + argument + "\n"
			if stderr.String() != want {
				t.Fatalf("stderr = %q, want %q", stderr.String(), want)
			}
		})
	}
}

func TestRunUpdatePRsPassesNumbers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var gotOptions updateprs.Options
	var gotDeps updateprs.Deps
	stubUpdatePRs(t, func(
		callCtx context.Context,
		options updateprs.Options,
		deps updateprs.Deps,
		stdout, stderr io.Writer,
	) int {
		if callCtx != ctx {
			t.Errorf("context = %v, want caller context %v", callCtx, ctx)
		}
		cancel()
		if callCtx.Err() == nil {
			t.Error("forwarded context did not observe cancellation")
		}
		gotOptions = options
		gotDeps = deps
		_, _ = io.WriteString(stdout, "seam stdout\n")
		_, _ = io.WriteString(stderr, "seam stderr\n")
		return 17
	})
	var stdout, stderr bytes.Buffer
	status := runUpdatePRs(ctx, []string{"10", "20", "30"}, &stdout, &stderr)
	if status != 17 {
		t.Fatalf("status = %d, want 17", status)
	}
	if want := []int{10, 20, 30}; len(gotOptions.PullRequests) != len(want) {
		t.Fatalf("options = %#v, want pull requests %v", gotOptions, want)
	}
	for index, want := range []int{10, 20, 30} {
		if gotOptions.PullRequests[index] != want {
			t.Fatalf("options = %#v, want pull requests %v", gotOptions, []int{10, 20, 30})
		}
	}
	if gotDeps.GH == nil {
		t.Fatal("deps.GH = nil, want the default gh runner")
	}
	if stdout.String() != "seam stdout\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if stderr.String() != "seam stderr\n" {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestRunUpdatePRsNoArguments(t *testing.T) {
	called := false
	stubUpdatePRs(t, func(
		_ context.Context,
		options updateprs.Options,
		_ updateprs.Deps,
		_, _ io.Writer,
	) int {
		called = true
		if len(options.PullRequests) != 0 {
			t.Fatalf("pull requests = %v, want none", options.PullRequests)
		}
		return 0
	})
	var stdout, stderr bytes.Buffer
	if status := runUpdatePRs(context.Background(), nil, &stdout, &stderr); status != 0 {
		t.Fatalf("status = %d, want 0", status)
	}
	if !called {
		t.Fatal("updatePRs was not called")
	}
}
