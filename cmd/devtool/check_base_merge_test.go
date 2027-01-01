package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/basefetch"
	"github.com/inoio/agents-sandbox/internal/devtool/basemerge"
)

type checkBaseMergeCall struct {
	runner  basefetch.Runner
	repo    string
	options basemerge.Options
}

func stubCheckBaseMerge(
	t *testing.T,
	run func(
		context.Context,
		basefetch.Runner,
		string,
		basemerge.Options,
		io.Writer,
		io.Writer,
	) int,
) {
	t.Helper()
	stub(t, &checkBaseMerge, run)
}

func TestRunCheckBaseMergeHelp(t *testing.T) {
	for _, args := range [][]string{
		{"-h"},
		{"--help"},
		{"--help", "extra"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			stubCheckBaseMerge(t, func(
				context.Context,
				basefetch.Runner,
				string,
				basemerge.Options,
				io.Writer,
				io.Writer,
			) int {
				t.Error("check-base-merge must not run for help")
				return 0
			})
			var stdout, stderr bytes.Buffer
			status := runCheckBaseMerge(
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
				"devtool check-base-merge",
				"Usage:",
				"BASE",
				"-h, --help",
				"CHECK_BASE_MERGE_SKIP_FETCH=1",
				"CHECK_BASE_MERGE_COMPILE_CMD",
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

func TestRunCheckBaseMergeUsageErrors(t *testing.T) {
	cases := []struct {
		name       string
		args       []string
		wantStderr string
	}{
		{
			name:       "unknown option",
			args:       []string{"--unknown"},
			wantStderr: "check-base-merge: unknown option: --unknown\n",
		},
		{
			name:       "single dash",
			args:       []string{"-"},
			wantStderr: "check-base-merge: unknown option: -\n",
		},
		{
			name:       "double dash",
			args:       []string{"--"},
			wantStderr: "check-base-merge: unknown option: --\n",
		},
		{
			name:       "extra argument",
			args:       []string{"main", "extra"},
			wantStderr: "check-base-merge: expected at most one base ref\n",
		},
		{
			name:       "option after base is extra argument",
			args:       []string{"main", "--help"},
			wantStderr: "check-base-merge: expected at most one base ref\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubCheckBaseMerge(t, func(
				context.Context,
				basefetch.Runner,
				string,
				basemerge.Options,
				io.Writer,
				io.Writer,
			) int {
				t.Error("check-base-merge must not run for usage errors")
				return 0
			})
			var stdout, stderr bytes.Buffer
			status := runCheckBaseMerge(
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

func TestRunCheckBaseMergeWorkingDirectoryFailure(t *testing.T) {
	stubCheckBaseMerge(t, func(
		context.Context,
		basefetch.Runner,
		string,
		basemerge.Options,
		io.Writer,
		io.Writer,
	) int {
		t.Error("check-base-merge must not run without a working directory")
		return 0
	})
	var stdout, stderr bytes.Buffer
	status := runCheckBaseMerge(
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
	if stderr.String() != "check-base-merge: cannot determine working directory: nope\n" {
		t.Fatalf("stderr = %q", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
}

func TestRunCheckBaseMergeOptions(t *testing.T) {
	cases := []struct {
		name           string
		args           []string
		env            map[string]string
		want           basemerge.Options
		wantRepository string
	}{
		{
			name: "defaults",
			env:  map[string]string{},
			want: basemerge.Options{
				Base:           "origin/main",
				CompileCommand: "",
				SkipFetch:      false,
			},
			wantRepository: "/invocation",
		},
		{
			name: "explicit base and environment overrides",
			args: []string{"upstream/dev"},
			env: map[string]string{
				"CHECK_BASE_MERGE_COMPILE_CMD": "custom compile",
				"CHECK_BASE_MERGE_SKIP_FETCH":  "1",
			},
			want: basemerge.Options{
				Base:           "upstream/dev",
				CompileCommand: "custom compile",
				SkipFetch:      true,
			},
			wantRepository: "/invocation",
		},
		{
			name: "skip fetch requires exact value",
			env:  map[string]string{"CHECK_BASE_MERGE_SKIP_FETCH": "true"},
			want: basemerge.Options{
				Base:           "origin/main",
				CompileCommand: "",
				SkipFetch:      false,
			},
			wantRepository: "/invocation",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var captured checkBaseMergeCall
			stubCheckBaseMerge(t, func(
				_ context.Context,
				runner basefetch.Runner,
				repository string,
				options basemerge.Options,
				stdout, stderr io.Writer,
			) int {
				captured = checkBaseMergeCall{
					runner:  runner,
					repo:    repository,
					options: options,
				}
				_, _ = io.WriteString(stdout, "stdout-line")
				_, _ = io.WriteString(stderr, "stderr-line")
				return 7
			})
			var stdout, stderr bytes.Buffer
			status := runCheckBaseMerge(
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
			if captured.runner != checkBaseMergeRunner {
				t.Fatalf("runner = %v, want checkBaseMergeRunner", captured.runner)
			}
			if captured.repo != tc.wantRepository {
				t.Fatalf("repository = %q, want %q", captured.repo, tc.wantRepository)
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
