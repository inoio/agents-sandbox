package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/basefetch"
	"github.com/inoio/agents-sandbox/internal/devtool/deadcodecheck"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

type checkDeadcodeCall struct {
	runner  proc.Runner
	options deadcodecheck.Options
}

type fakeCheckDeadcodeGitRunner struct {
	repo     string
	args     []string
	output   string
	err      error
	toplevel func(repo string) (string, error)
}

func (runner *fakeCheckDeadcodeGitRunner) Run(
	_ context.Context,
	repo string,
	_ map[string]string,
	args ...string,
) (proc.Output, error) {
	runner.repo = repo
	runner.args = append([]string(nil), args...)
	if runner.toplevel != nil {
		output, err := runner.toplevel(repo)
		return proc.Output{Stdout: output}, err
	}
	return proc.Output{Stdout: runner.output}, runner.err
}

var _ basefetch.Runner = (*fakeCheckDeadcodeGitRunner)(nil)

func stubCheckDeadcode(
	t *testing.T,
	run func(
		context.Context,
		proc.Runner,
		deadcodecheck.Options,
		io.Writer,
		io.Writer,
	) int,
) {
	t.Helper()
	stub(t, &checkDeadcode, run)
}

func lookupValues(values map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, ok := values[name]
		return value, ok
	}
}

func TestRunCheckDeadcodeHelp(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"--help"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			stubCheckDeadcode(t, func(
				context.Context,
				proc.Runner,
				deadcodecheck.Options,
				io.Writer,
				io.Writer,
			) int {
				t.Error("check-deadcode must not run for help")
				return 0
			})
			var stdout, stderr bytes.Buffer
			status := runCheckDeadcode(
				context.Background(),
				args,
				&stdout,
				&stderr,
				lookupValues(nil),
				func() (string, error) {
					t.Error("working directory must not be resolved for help")
					return "", nil
				},
			)
			if status != 0 {
				t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
			}
			for _, want := range []string{
				"devtool check-deadcode",
				"Usage:",
				"-h, --help",
				"DEADCODE_VERSION",
				"PKG",
				"TAGS",
				"Exit status:",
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

func TestRunCheckDeadcodeUsageErrors(t *testing.T) {
	for _, argument := range []string{"extra", "--unknown", "-", "--"} {
		t.Run(argument, func(t *testing.T) {
			stubCheckDeadcode(t, func(
				context.Context,
				proc.Runner,
				deadcodecheck.Options,
				io.Writer,
				io.Writer,
			) int {
				t.Error("check-deadcode must not run for usage errors")
				return 0
			})
			var stdout, stderr bytes.Buffer
			status := runCheckDeadcode(
				context.Background(),
				[]string{argument},
				&stdout,
				&stderr,
				lookupValues(map[string]string{"DEADCODE_VERSION": "v0.54.0"}),
				func() (string, error) {
					t.Error("working directory must not be resolved for usage errors")
					return "", nil
				},
			)
			if status != 2 {
				t.Fatalf("status = %d, want 2", status)
			}
			want := "check-deadcode: unknown argument: " + argument + "\n"
			if stderr.String() != want {
				t.Fatalf("stderr = %q, want %q", stderr.String(), want)
			}
			if stdout.Len() != 0 {
				t.Fatalf("stdout = %q, want empty", stdout.String())
			}
		})
	}
}

func TestRunCheckDeadcodeVersionErrors(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
	}{
		{name: "missing version", env: map[string]string{}},
		{name: "empty version", env: map[string]string{"DEADCODE_VERSION": ""}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubCheckDeadcode(t, func(
				context.Context,
				proc.Runner,
				deadcodecheck.Options,
				io.Writer,
				io.Writer,
			) int {
				t.Error("check-deadcode must not run without DEADCODE_VERSION")
				return 0
			})
			var stdout, stderr bytes.Buffer
			status := runCheckDeadcode(
				context.Background(),
				nil,
				&stdout,
				&stderr,
				lookupValues(tc.env),
				func() (string, error) {
					t.Error("working directory must not be resolved without DEADCODE_VERSION")
					return "", nil
				},
			)
			if status != 2 {
				t.Fatalf("status = %d, want 2", status)
			}
			want := "check-deadcode: DEADCODE_VERSION must be set, e.g. DEADCODE_VERSION=v0.53.0\n"
			if stderr.String() != want {
				t.Fatalf("stderr = %q, want %q", stderr.String(), want)
			}
			if stdout.Len() != 0 {
				t.Fatalf("stdout = %q, want empty", stdout.String())
			}
		})
	}
}

func TestRunCheckDeadcodeWorkingDirectoryFailure(t *testing.T) {
	stubCheckDeadcode(t, func(
		context.Context,
		proc.Runner,
		deadcodecheck.Options,
		io.Writer,
		io.Writer,
	) int {
		t.Error("check-deadcode must not run without a working directory")
		return 0
	})
	var stdout, stderr bytes.Buffer
	status := runCheckDeadcode(
		context.Background(),
		nil,
		&stdout,
		&stderr,
		lookupValues(map[string]string{"DEADCODE_VERSION": "v0.54.0"}),
		func() (string, error) { return "", errors.New("nope") },
	)
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if stderr.String() != "check-deadcode: cannot determine working directory: nope\n" {
		t.Fatalf("stderr = %q", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
}

func TestRunCheckDeadcodeRepositoryRootFailure(t *testing.T) {
	cases := []struct {
		name string
		git  *fakeCheckDeadcodeGitRunner
		want string
	}{
		{
			name: "git failure",
			git:  &fakeCheckDeadcodeGitRunner{err: errors.New("fatal: not a git repository")},
			want: "check-deadcode: cannot determine repository root: fatal: not a git repository\n",
		},
		{
			name: "empty toplevel path",
			git:  &fakeCheckDeadcodeGitRunner{output: "\n"},
			want: "check-deadcode: cannot determine repository root: git rev-parse --show-toplevel returned no path\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub(t, &checkDeadcodeGitRunner, basefetch.Runner(tc.git))
			stubCheckDeadcode(t, func(
				context.Context,
				proc.Runner,
				deadcodecheck.Options,
				io.Writer,
				io.Writer,
			) int {
				t.Error("check-deadcode must not run without a repository root")
				return 0
			})
			var stdout, stderr bytes.Buffer
			status := runCheckDeadcode(
				context.Background(),
				nil,
				&stdout,
				&stderr,
				lookupValues(map[string]string{"DEADCODE_VERSION": "v0.54.0"}),
				func() (string, error) { return "/invocation/sub", nil },
			)
			if status != 2 {
				t.Fatalf("status = %d, want 2", status)
			}
			if stderr.String() != tc.want {
				t.Fatalf("stderr = %q, want %q", stderr.String(), tc.want)
			}
			if stdout.Len() != 0 {
				t.Fatalf("stdout = %q, want empty", stdout.String())
			}
		})
	}
}

func TestRunCheckDeadcodeOptions(t *testing.T) {
	emptyTags := ""
	explicitTags := "integration msb microsandbox_ffi_path"
	cases := []struct {
		name string
		env  map[string]string
		want deadcodecheck.Options
	}{
		{
			name: "defaults from a subdirectory resolve the repository root",
			env:  map[string]string{"DEADCODE_VERSION": "v0.54.0"},
			want: deadcodecheck.Options{
				Repo:    "/checkout",
				Version: "v0.54.0",
				Package: "./...",
				Tags:    nil,
			},
		},
		{
			name: "explicit package and tags",
			env: map[string]string{
				"DEADCODE_VERSION": "v0.53.0",
				"PKG":              "./cmd/...",
				"TAGS":             explicitTags,
			},
			want: deadcodecheck.Options{
				Repo:    "/checkout",
				Version: "v0.53.0",
				Package: "./cmd/...",
				Tags:    &explicitTags,
			},
		},
		{
			name: "empty package uses default and set empty tags is preserved",
			env: map[string]string{
				"DEADCODE_VERSION": "v0.54.0",
				"PKG":              "",
				"TAGS":             "",
			},
			want: deadcodecheck.Options{
				Repo:    "/checkout",
				Version: "v0.54.0",
				Package: "./...",
				Tags:    &emptyTags,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gitRunner := &fakeCheckDeadcodeGitRunner{
				toplevel: func(repo string) (string, error) {
					if repo != "/invocation/sub" {
						t.Fatalf("repository lookup directory = %q, want /invocation/sub", repo)
					}
					return "/checkout\n", nil
				},
			}
			stub(t, &checkDeadcodeGitRunner, basefetch.Runner(gitRunner))
			var captured checkDeadcodeCall
			stubCheckDeadcode(t, func(
				_ context.Context,
				runner proc.Runner,
				options deadcodecheck.Options,
				stdout, stderr io.Writer,
			) int {
				captured = checkDeadcodeCall{runner: runner, options: options}
				_, _ = io.WriteString(stdout, "stdout-line")
				_, _ = io.WriteString(stderr, "stderr-line")
				return 7
			})
			var stdout, stderr bytes.Buffer
			status := runCheckDeadcode(
				context.Background(),
				nil,
				&stdout,
				&stderr,
				lookupValues(tc.env),
				func() (string, error) { return "/invocation/sub", nil },
			)
			if status != 7 {
				t.Fatalf("status = %d, want 7", status)
			}
			if !reflect.DeepEqual(gitRunner.args, []string{"rev-parse", "--show-toplevel"}) {
				t.Fatalf("git args = %v, want rev-parse --show-toplevel", gitRunner.args)
			}
			if reflect.ValueOf(captured.runner).Pointer() != reflect.ValueOf(checkDeadcodeRunner).Pointer() {
				t.Fatalf("runner = %v, want checkDeadcodeRunner", captured.runner)
			}
			if captured.options.Repo != tc.want.Repo ||
				captured.options.Version != tc.want.Version ||
				captured.options.Package != tc.want.Package {
				t.Fatalf("options = %+v, want %+v", captured.options, tc.want)
			}
			if (captured.options.Tags == nil) != (tc.want.Tags == nil) {
				t.Fatalf("options.Tags = %v, want %v", captured.options.Tags, tc.want.Tags)
			}
			if captured.options.Tags != nil && *captured.options.Tags != *tc.want.Tags {
				t.Fatalf("options.Tags = %q, want %q", *captured.options.Tags, *tc.want.Tags)
			}
			if stdout.String() != "stdout-line" || stderr.String() != "stderr-line" {
				t.Fatalf("writers got stdout=%q stderr=%q", stdout.String(), stderr.String())
			}
		})
	}
}
