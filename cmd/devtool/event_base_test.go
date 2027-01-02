package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/basefetch"
	"github.com/inoio/agents-sandbox/internal/devtool/eventbase"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

type stubEventBaseRunner struct{}

func (stubEventBaseRunner) Run(
	context.Context,
	string,
	map[string]string,
	...string,
) (proc.Output, error) {
	return proc.Output{}, nil
}

func stubEventBase(
	t *testing.T,
	run func(
		context.Context,
		basefetch.Runner,
		string,
		eventbase.Options,
		io.Writer,
		io.Writer,
	) int,
) {
	t.Helper()
	stub(t, &eventBase, run)
}

func TestRunEventBaseHelp(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"--help"}, {"extra", "--help"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			stubEventBase(t, func(
				context.Context,
				basefetch.Runner,
				string,
				eventbase.Options,
				io.Writer,
				io.Writer,
			) int {
				t.Error("event-base must not run for help")
				return 0
			})
			var stdout, stderr bytes.Buffer
			status := runEventBase(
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
				"devtool event-base",
				"Usage:",
				"GITHUB_EVENT_NAME",
				"GH_PR_BASE_REF",
				"GITHUB_MERGE_GROUP_BASE_SHA",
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

func TestRunEventBaseUsageError(t *testing.T) {
	stubEventBase(t, func(
		context.Context,
		basefetch.Runner,
		string,
		eventbase.Options,
		io.Writer,
		io.Writer,
	) int {
		t.Error("event-base must not run for a usage error")
		return 0
	})
	var stdout, stderr bytes.Buffer
	status := runEventBase(
		context.Background(),
		[]string{"extra"},
		&stdout,
		&stderr,
		envMap(),
		func() (string, error) {
			t.Error("working directory must not be resolved for a usage error")
			return "", nil
		},
	)
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if stderr.String() != "event-base: unexpected argument: extra\n" {
		t.Fatalf("stderr = %q", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
}

func TestRunEventBaseEnvironmentAndWorkingDirectory(t *testing.T) {
	var capturedOptions eventbase.Options
	var capturedRepo string
	var capturedRunner basefetch.Runner
	previousRunner := eventBaseRunner
	eventBaseRunner = stubEventBaseRunner{}
	t.Cleanup(func() { eventBaseRunner = previousRunner })
	stubEventBase(t, func(
		_ context.Context,
		runner basefetch.Runner,
		repo string,
		options eventbase.Options,
		stdout, stderr io.Writer,
	) int {
		capturedRunner = runner
		capturedRepo = repo
		capturedOptions = options
		_, _ = io.WriteString(stdout, "sha\n")
		return 0
	})
	env := map[string]string{
		"GITHUB_EVENT_NAME":           "pull_request",
		"GITHUB_SHA":                  "head",
		"GITHUB_BASE_REF":             "main",
		"GH_PR_BASE_REF":              "feature",
		"GITHUB_BEFORE":               "before",
		"GITHUB_MERGE_GROUP_BASE_SHA": "group",
	}
	var stdout, stderr bytes.Buffer
	status := runEventBase(
		context.Background(),
		nil,
		&stdout,
		&stderr,
		envValues(env),
		func() (string, error) { return "/repo", nil },
	)
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	want := eventbase.Options{
		Event:              "pull_request",
		SHA:                "head",
		BaseRef:            "main",
		PullRequestBaseRef: "feature",
		Before:             "before",
		MergeGroupBaseSHA:  "group",
	}
	if capturedOptions != want {
		t.Fatalf("options = %+v, want %+v", capturedOptions, want)
	}
	if capturedRepo != "/repo" {
		t.Fatalf("repo = %q, want /repo", capturedRepo)
	}
	if _, ok := capturedRunner.(stubEventBaseRunner); !ok {
		t.Fatalf("runner = %T, want stubEventBaseRunner", capturedRunner)
	}
	if stdout.String() != "sha\n" || stderr.Len() != 0 {
		t.Fatalf("stdout = %q, stderr = %q", stdout.String(), stderr.String())
	}
}

func TestRunEventBaseWorkingDirectoryFailure(t *testing.T) {
	stubEventBase(t, func(
		context.Context,
		basefetch.Runner,
		string,
		eventbase.Options,
		io.Writer,
		io.Writer,
	) int {
		t.Error("event-base must not run without a working directory")
		return 0
	})
	var stdout, stderr bytes.Buffer
	status := runEventBase(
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
	if stderr.String() != "event-base: cannot determine working directory: nope\n" {
		t.Fatalf("stderr = %q", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
}

func TestRunEventBasePropagatesStatusAndStreams(t *testing.T) {
	stubEventBase(t, func(
		_ context.Context,
		_ basefetch.Runner,
		_ string,
		_ eventbase.Options,
		stdout, stderr io.Writer,
	) int {
		_, _ = io.WriteString(stdout, "sha\n")
		_, _ = io.WriteString(stderr, "diag\n")
		return 128
	})
	var stdout, stderr bytes.Buffer
	status := runEventBase(
		context.Background(),
		nil,
		&stdout,
		&stderr,
		envMap(),
		func() (string, error) { return "/repo", nil },
	)
	if status != 128 {
		t.Fatalf("status = %d, want 128", status)
	}
	if stdout.String() != "sha\n" || stderr.String() != "diag\n" {
		t.Fatalf("stdout = %q, stderr = %q", stdout.String(), stderr.String())
	}
}
