package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/checks"
	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/poll"
)

const waitForChecksTestHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

type waitForChecksCapture struct {
	options checks.Options
	runner  gh.Runner
	clock   poll.Clock
	sleeper poll.Sleeper
	called  bool
	status  int
}

func stubWaitForChecks(t *testing.T, capture *waitForChecksCapture) {
	t.Helper()
	stub(t, &waitForChecks, func(
		_ context.Context,
		options checks.Options,
		runner gh.Runner,
		clock poll.Clock,
		sleeper poll.Sleeper,
		stdout, stderr io.Writer,
	) int {
		capture.called = true
		capture.options = options
		capture.runner = runner
		capture.clock = clock
		capture.sleeper = sleeper
		_, _ = io.WriteString(stdout, "checks-out\n")
		_, _ = io.WriteString(stderr, "checks-err\n")
		return capture.status
	})
}

func TestRunWaitForChecksHelp(t *testing.T) {
	for _, arg := range []string{"-h", "--help"} {
		var capture waitForChecksCapture
		stubWaitForChecks(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run([]string{"wait-for-checks", arg}, &stdout, &stderr, envMap())
		if status != 0 {
			t.Fatalf("%s status = %d, want 0", arg, status)
		}
		if capture.called {
			t.Errorf("%s ran the command instead of printing help", arg)
		}
		for _, want := range []string{
			"devtool wait-for-checks",
			"Usage:",
			"devtool wait-for-checks <PR> <HEAD_SHA> [--required] [--timeout <SECONDS>] [--interval <SECONDS>]",
			"--required",
			"--timeout",
			"--interval",
			"WAIT_FOR_CHECKS_MAX_BACKOFF",
			"Exit status",
			"checks: all pass at <sha>",
		} {
			if !strings.Contains(stdout.String(), want) {
				t.Errorf("stdout = %q, want %q", stdout.String(), want)
			}
		}
		if stderr.Len() != 0 {
			t.Errorf("stderr = %q, want empty", stderr.String())
		}
	}
}

func TestRunWaitForChecksOptions(t *testing.T) {
	t.Run("flags env and head normalization", func(t *testing.T) {
		var capture waitForChecksCapture
		capture.status = 1
		stubWaitForChecks(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{
				"wait-for-checks", "42", strings.ToUpper(waitForChecksTestHead),
				"--required", "--timeout", "10", "--interval", "2",
			},
			&stdout,
			&stderr,
			envValues(map[string]string{"WAIT_FOR_CHECKS_MAX_BACKOFF": "5"}),
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !capture.called {
			t.Fatal("checks.Wait was not called")
		}
		want := checks.Options{
			PullRequest:  42,
			HeadSHA:      waitForChecksTestHead,
			RequiredOnly: true,
			Timeout:      10 * time.Second,
			Interval:     2 * time.Second,
			MaxBackoff:   5 * time.Second,
		}
		if capture.options != want {
			t.Errorf("options = %+v, want %+v", capture.options, want)
		}
		if capture.runner == nil || capture.clock == nil || capture.sleeper == nil {
			t.Errorf(
				"deps = runner %v clock %v sleeper %v, want defaults",
				capture.runner,
				capture.clock,
				capture.sleeper,
			)
		}
		if stdout.String() != "checks-out\n" || stderr.String() != "checks-err\n" {
			t.Errorf("stdout/stderr = %q/%q", stdout.String(), stderr.String())
		}
	})

	t.Run("defaults", func(t *testing.T) {
		var capture waitForChecksCapture
		stubWaitForChecks(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"wait-for-checks", "42", waitForChecksTestHead},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0", status)
		}
		want := checks.Options{
			PullRequest:  42,
			HeadSHA:      waitForChecksTestHead,
			RequiredOnly: false,
			Timeout:      3600 * time.Second,
			Interval:     30 * time.Second,
			MaxBackoff:   120 * time.Second,
		}
		if capture.options != want {
			t.Errorf("options = %+v, want %+v", capture.options, want)
		}
	})

	t.Run("interval raises the cap", func(t *testing.T) {
		var capture waitForChecksCapture
		stubWaitForChecks(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"wait-for-checks", "42", waitForChecksTestHead, "--interval", "200"},
			&stdout,
			&stderr,
			envValues(map[string]string{"WAIT_FOR_CHECKS_MAX_BACKOFF": "50"}),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0", status)
		}
		if capture.options.MaxBackoff != 200*time.Second {
			t.Errorf("MaxBackoff = %s, want 200s", capture.options.MaxBackoff)
		}
	})
}

func TestRunWaitForChecksEnvErrors(t *testing.T) {
	for _, value := range []string{"0", "08", "abc", "-1", "1.5"} {
		t.Run(value, func(t *testing.T) {
			var capture waitForChecksCapture
			stubWaitForChecks(t, &capture)
			var stdout, stderr bytes.Buffer
			status := run(
				[]string{"wait-for-checks", "42", waitForChecksTestHead},
				&stdout,
				&stderr,
				envValues(map[string]string{"WAIT_FOR_CHECKS_MAX_BACKOFF": value}),
			)
			if status != 2 {
				t.Fatalf("status = %d, want 2", status)
			}
			if capture.called {
				t.Error("checks.Wait ran on an invalid environment value")
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
			if !strings.Contains(
				stderr.String(),
				"wait-for-checks: WAIT_FOR_CHECKS_MAX_BACKOFF must be a positive whole number of seconds",
			) {
				t.Errorf("stderr = %q, want env usage error", stderr.String())
			}
		})
	}
}

func TestRunWaitForChecksUsageErrors(t *testing.T) {
	cases := map[string][]string{
		"no arguments":      {},
		"no head":           {"42"},
		"zero pull":         {"0", waitForChecksTestHead},
		"leading zero":      {"042", waitForChecksTestHead},
		"non-numeric PR":    {"zero", waitForChecksTestHead},
		"overflow PR":       {strings.Repeat("9", 400), waitForChecksTestHead},
		"overflow timeout":  {"42", waitForChecksTestHead, "--timeout", strings.Repeat("9", 400)},
		"max timeout":       {"42", waitForChecksTestHead, "--timeout", "9223372037"},
		"overflow interval": {"42", waitForChecksTestHead, "--interval", strings.Repeat("9", 400)},
		"short head":        {"42", "abc123"},
		"non-hex head":      {"42", strings.Repeat("g", 40)},
		"unknown option":    {"42", waitForChecksTestHead, "--fast"},
		"missing timeout":   {"42", waitForChecksTestHead, "--timeout"},
		"bad timeout":       {"42", waitForChecksTestHead, "--timeout", "soon"},
		"zero timeout":      {"42", waitForChecksTestHead, "--timeout", "0"},
		"leading timeout":   {"42", waitForChecksTestHead, "--timeout", "01"},
		"missing interval":  {"42", waitForChecksTestHead, "--interval"},
		"bad interval":      {"42", waitForChecksTestHead, "--interval", "0"},
		"duplicate required": {
			"42", waitForChecksTestHead, "--required", "--required",
		},
		"extra argument": {"42", waitForChecksTestHead, "extra"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			var capture waitForChecksCapture
			stubWaitForChecks(t, &capture)
			var stdout, stderr bytes.Buffer
			status := run(append([]string{"wait-for-checks"}, args...), &stdout, &stderr, envMap())
			if status != 2 {
				t.Fatalf("status = %d, want 2; stderr %q", status, stderr.String())
			}
			if capture.called {
				t.Error("checks.Wait ran on a usage error")
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
			if !strings.HasPrefix(stderr.String(), "wait-for-checks: ") ||
				!strings.Contains(stderr.String(), "Usage:") {
				t.Errorf("stderr = %q, want prefixed usage error with help", stderr.String())
			}
		})
	}
}
