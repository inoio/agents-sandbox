package main

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/changelog"
)

type checkChangelogCall struct {
	options changelog.CheckOptions
}

func stubCheckChangelog(
	t *testing.T,
	run func(changelog.CheckOptions, io.Writer, io.Writer) int,
) {
	t.Helper()
	stub(t, &checkChangelog, run)
}

func TestRunCheckChangelogHelp(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"--help"}, {"somepath", "--help"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			stubCheckChangelog(t, func(changelog.CheckOptions, io.Writer, io.Writer) int {
				t.Error("check-changelog must not run for help")
				return 0
			})
			var stdout, stderr bytes.Buffer
			status := runCheckChangelog(args, &stdout, &stderr, envMap(), func() (string, error) {
				t.Error("working directory must not be resolved for help")
				return "", nil
			})
			if status != 0 {
				t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
			}
			for _, want := range []string{
				"devtool check-changelog",
				"Usage:",
				"--changed-status FILE",
				"--pr NUMBER",
				"--author LOGIN",
				"-h, --help",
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

func TestRunCheckChangelogUsageErrors(t *testing.T) {
	cases := []struct {
		name       string
		args       []string
		wantStderr string
	}{
		{
			name:       "unknown flag",
			args:       []string{"--bogus"},
			wantStderr: "check-changelog: unknown flag: --bogus\n" + checkChangelogUsage,
		},
		{
			name:       "missing changed-status value",
			args:       []string{"--changed-status"},
			wantStderr: "check-changelog: --changed-status requires a value\n" + checkChangelogUsage,
		},
		{
			name:       "missing pr value",
			args:       []string{"--pr"},
			wantStderr: "check-changelog: --pr requires a value\n" + checkChangelogUsage,
		},
		{
			name:       "missing author value",
			args:       []string{"--author"},
			wantStderr: "check-changelog: --author requires a value\n" + checkChangelogUsage,
		},
		{
			name:       "extra positional",
			args:       []string{"/a", "/b"},
			wantStderr: "check-changelog: unexpected argument: /b\n" + checkChangelogUsage,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubCheckChangelog(t, func(changelog.CheckOptions, io.Writer, io.Writer) int {
				t.Error("checker must not run for usage errors")
				return 0
			})
			var stdout, stderr bytes.Buffer
			status := runCheckChangelog(tc.args, &stdout, &stderr, envMap(), func() (string, error) {
				t.Error("working directory must not be resolved for usage errors")
				return "", nil
			})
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

func TestRunCheckChangelogRootSelectionAndOptions(t *testing.T) {
	cases := []struct {
		name  string
		args  []string
		env   map[string]string
		getwd func() (string, error)
		want  changelog.CheckOptions
	}{
		{
			name: "explicit root overrides environment",
			args: []string{
				"--pr", "432",
				"/arg-root",
				"--changed-status", "/changed.txt",
				"--author", "octocat",
			},
			env: map[string]string{"DEVTOOL_REPO_ROOT": "/env-root"},
			getwd: func() (string, error) {
				t.Error("working directory must not be read when a root is given")
				return "", nil
			},
			want: changelog.CheckOptions{
				Root:        "/arg-root",
				ChangedFile: "/changed.txt",
				PullRequest: "432",
				Author:      "octocat",
			},
		},
		{
			name: "environment root",
			env:  map[string]string{"DEVTOOL_REPO_ROOT": "/env-root"},
			getwd: func() (string, error) {
				t.Error("working directory must not be read when DEVTOOL_REPO_ROOT is set")
				return "", nil
			},
			want: changelog.CheckOptions{Root: "/env-root"},
		},
		{
			name:  "working directory",
			args:  []string{"--author", "dependabot[bot]"},
			getwd: func() (string, error) { return "/current-root", nil },
			want: changelog.CheckOptions{
				Root:   "/current-root",
				Author: "dependabot[bot]",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var captured changelog.CheckOptions
			stubCheckChangelog(t, func(
				options changelog.CheckOptions,
				stdout, stderr io.Writer,
			) int {
				captured = options
				_, _ = io.WriteString(stdout, "changelog: ok\n")
				return 0
			})
			var stdout, stderr bytes.Buffer
			status := runCheckChangelog(tc.args, &stdout, &stderr, envValues(tc.env), tc.getwd)
			if status != 0 {
				t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
			}
			if captured != tc.want {
				t.Fatalf("options = %+v, want %+v", captured, tc.want)
			}
			if stdout.String() != "changelog: ok\n" || stderr.Len() != 0 {
				t.Fatalf("stdout = %q, stderr = %q", stdout.String(), stderr.String())
			}
		})
	}
}

func TestRunCheckChangelogWorkingDirectoryFailure(t *testing.T) {
	stubCheckChangelog(t, func(changelog.CheckOptions, io.Writer, io.Writer) int {
		t.Error("checker must not run without a root")
		return 0
	})
	var stdout, stderr bytes.Buffer
	status := runCheckChangelog(
		nil,
		&stdout,
		&stderr,
		envMap(),
		func() (string, error) { return "", errors.New("nope") },
	)
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	want := "check-changelog: cannot determine working directory: nope\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
}

func TestRunCheckChangelogPropagatesStatusAndStreams(t *testing.T) {
	stubCheckChangelog(t, func(
		_ changelog.CheckOptions,
		stdout, stderr io.Writer,
	) int {
		_, _ = io.WriteString(stdout, "changelog: violation\n")
		_, _ = io.WriteString(stderr, "changelog: error\n")
		return 1
	})
	var stdout, stderr bytes.Buffer
	status := runCheckChangelog([]string{"/root"}, &stdout, &stderr, envMap(), func() (string, error) {
		return "", nil
	})
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if stdout.String() != "changelog: violation\n" || stderr.String() != "changelog: error\n" {
		t.Fatalf("stdout = %q, stderr = %q", stdout.String(), stderr.String())
	}
}
