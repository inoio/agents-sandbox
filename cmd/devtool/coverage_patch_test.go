package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/basefetch"
	"github.com/inoio/agents-sandbox/internal/devtool/coveragepatch"
)

type coveragePatchCall struct {
	runner        basefetch.Runner
	invocationDir string
	options       coveragepatch.Options
}

func stubCoveragePatch(
	t *testing.T,
	run func(
		context.Context,
		basefetch.Runner,
		string,
		coveragepatch.Options,
		io.Writer,
		io.Writer,
	) int,
) {
	t.Helper()
	stub(t, &coveragePatch, run)
}

func TestRunCoveragePatchHelp(t *testing.T) {
	for _, args := range [][]string{
		{"-h"},
		{"--help"},
		{"--check-clean", "--help"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			stubCoveragePatch(t, func(
				context.Context,
				basefetch.Runner,
				string,
				coveragepatch.Options,
				io.Writer,
				io.Writer,
			) int {
				t.Error("coverage-patch must not run for help")
				return 0
			})
			var stdout, stderr bytes.Buffer
			status := runCoveragePatch(
				context.Background(),
				args,
				&stdout,
				&stderr,
				envMap(),
				func() (string, error) {
					t.Error("working directory must not be resolved for help")
					return "", nil
				},
			)
			if status != 0 {
				t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
			}
			for _, want := range []string{
				"devtool coverage-patch",
				"Usage:",
				"--profile",
				"--base",
				"--repo",
				"--check-clean",
				"--resolve-base",
				"COVERAGE_PATCH_SKIP_FETCH=1",
			} {
				if !strings.Contains(stdout.String(), want) {
					t.Errorf("stdout = %q, want %q", stdout.String(), want)
				}
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestRunCoveragePatchUsageErrors(t *testing.T) {
	cases := []struct {
		name       string
		args       []string
		wantStderr string
	}{
		{
			name:       "missing profile value",
			args:       []string{"--profile"},
			wantStderr: "coverage-patch: --profile requires a path\n",
		},
		{
			name:       "missing base value",
			args:       []string{"--base"},
			wantStderr: "coverage-patch: --base requires a ref\n",
		},
		{
			name:       "missing repo value",
			args:       []string{"--repo"},
			wantStderr: "coverage-patch: --repo requires a directory\n",
		},
		{
			name:       "unknown option",
			args:       []string{"--unknown"},
			wantStderr: "coverage-patch: unknown argument: --unknown\n",
		},
		{
			name:       "positional argument",
			args:       []string{"extra"},
			wantStderr: "coverage-patch: unknown argument: extra\n",
		},
		{
			name:       "double dash",
			args:       []string{"--"},
			wantStderr: "coverage-patch: unknown argument: --\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubCoveragePatch(t, func(
				context.Context,
				basefetch.Runner,
				string,
				coveragepatch.Options,
				io.Writer,
				io.Writer,
			) int {
				t.Error("coverage-patch must not run for usage errors")
				return 0
			})
			var stdout, stderr bytes.Buffer
			status := runCoveragePatch(
				context.Background(),
				tc.args,
				&stdout,
				&stderr,
				envMap(),
				func() (string, error) {
					t.Error("working directory must not be resolved for usage errors")
					return "", nil
				},
			)
			if status != 2 {
				t.Fatalf("status = %d, want 2", status)
			}
			if stderr.String() != tc.wantStderr {
				t.Fatalf("stderr = %q, want %q", stderr.String(), tc.wantStderr)
			}
			if stdout.Len() != 0 {
				t.Fatalf("stdout = %q, want empty", stdout.String())
			}
		})
	}
}

func TestRunCoveragePatchWorkingDirectoryFailure(t *testing.T) {
	stubCoveragePatch(t, func(
		context.Context,
		basefetch.Runner,
		string,
		coveragepatch.Options,
		io.Writer,
		io.Writer,
	) int {
		t.Error("coverage-patch must not run without a working directory")
		return 0
	})
	var stdout, stderr bytes.Buffer
	status := runCoveragePatch(
		context.Background(),
		nil,
		&stdout,
		&stderr,
		envMap(),
		func() (string, error) { return "", errors.New("nope") },
	)
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if stderr.String() != "coverage-patch: cannot determine working directory: nope\n" {
		t.Fatalf("stderr = %q", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
}

func TestRunCoveragePatchOptions(t *testing.T) {
	cases := []struct {
		name           string
		args           []string
		env            map[string]string
		want           coveragepatch.Options
		wantInvocation string
	}{
		{
			name: "defaults",
			env:  map[string]string{},
			want: coveragepatch.Options{
				Repo:        "/invocation",
				Profile:     "coverage.out",
				Base:        "origin/main",
				CheckClean:  false,
				ResolveBase: false,
				SkipFetch:   false,
			},
			wantInvocation: "/invocation",
		},
		{
			name: "explicit options and skip fetch",
			args: []string{
				"--profile", "custom.out",
				"--base", "upstream/dev",
				"--repo", "sub",
				"--check-clean",
				"--resolve-base",
			},
			env: map[string]string{"COVERAGE_PATCH_SKIP_FETCH": "1"},
			want: coveragepatch.Options{
				Repo:        "sub",
				Profile:     "custom.out",
				Base:        "upstream/dev",
				CheckClean:  true,
				ResolveBase: true,
				SkipFetch:   true,
			},
			wantInvocation: "/invocation",
		},
		{
			name: "profile value at end after another option",
			args: []string{"--check-clean", "--profile", "custom.out"},
			env:  map[string]string{},
			want: coveragepatch.Options{
				Repo:        "/invocation",
				Profile:     "custom.out",
				Base:        "origin/main",
				CheckClean:  true,
				ResolveBase: false,
				SkipFetch:   false,
			},
			wantInvocation: "/invocation",
		},
		{
			name: "base value at end after another option",
			args: []string{"--check-clean", "--base", "main"},
			env:  map[string]string{},
			want: coveragepatch.Options{
				Repo:        "/invocation",
				Profile:     "coverage.out",
				Base:        "main",
				CheckClean:  true,
				ResolveBase: false,
				SkipFetch:   false,
			},
			wantInvocation: "/invocation",
		},
		{
			name: "repo value at end after another option",
			args: []string{"--check-clean", "--repo", "sub"},
			env:  map[string]string{},
			want: coveragepatch.Options{
				Repo:        "sub",
				Profile:     "coverage.out",
				Base:        "origin/main",
				CheckClean:  true,
				ResolveBase: false,
				SkipFetch:   false,
			},
			wantInvocation: "/invocation",
		},
		{
			name: "skip fetch requires exact value",
			env:  map[string]string{"COVERAGE_PATCH_SKIP_FETCH": "true"},
			want: coveragepatch.Options{
				Repo:        "/invocation",
				Profile:     "coverage.out",
				Base:        "origin/main",
				CheckClean:  false,
				ResolveBase: false,
				SkipFetch:   false,
			},
			wantInvocation: "/invocation",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var captured coveragePatchCall
			stubCoveragePatch(t, func(
				_ context.Context,
				runner basefetch.Runner,
				invocationDir string,
				options coveragepatch.Options,
				stdout, stderr io.Writer,
			) int {
				captured = coveragePatchCall{
					runner:        runner,
					invocationDir: invocationDir,
					options:       options,
				}
				_, _ = io.WriteString(stdout, "stdout-line")
				_, _ = io.WriteString(stderr, "stderr-line")
				return 7
			})
			var stdout, stderr bytes.Buffer
			status := runCoveragePatch(
				context.Background(),
				tc.args,
				&stdout,
				&stderr,
				envValues(tc.env),
				func() (string, error) { return "/invocation", nil },
			)
			if status != 7 {
				t.Fatalf("status = %d, want 7", status)
			}
			if captured.runner != coveragePatchRunner {
				t.Fatalf("runner = %v, want coveragePatchRunner", captured.runner)
			}
			if captured.invocationDir != tc.wantInvocation {
				t.Fatalf("invocationDir = %q, want %q", captured.invocationDir, tc.wantInvocation)
			}
			if captured.options != tc.want {
				t.Fatalf("options = %+v, want %+v", captured.options, tc.want)
			}
			if stdout.String() != "stdout-line" || stderr.String() != "stderr-line" {
				t.Fatalf("writers got stdout=%q stderr=%q", stdout.String(), stderr.String())
			}
		})
	}
}
