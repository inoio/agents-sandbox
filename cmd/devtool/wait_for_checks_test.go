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

func TestParseWaitForChecksArgs(t *testing.T) {
	defaults := waitForChecksArgs{TimeoutSeconds: 3600, IntervalSeconds: 30}
	overflowPR := strings.Repeat("9", 400)
	cases := []struct {
		name        string
		args        []string
		want        waitForChecksArgs
		wantOutcome prReviewParseOutcome
		wantMessage string
	}{
		{
			"short help",
			[]string{"-h"},
			defaults,
			prReviewParseHelp,
			"",
		},
		{
			"long help",
			[]string{"--help"},
			defaults,
			prReviewParseHelp,
			"",
		},
		{
			"duplicate required",
			[]string{"42", waitForChecksTestHead, "--required", "--required"},
			waitForChecksArgs{RequiredOnly: true, TimeoutSeconds: 3600, IntervalSeconds: 30},
			prReviewParseError,
			"--required given more than once",
		},
		{
			"missing timeout value",
			[]string{"--timeout"},
			defaults,
			prReviewParseError,
			"--timeout needs a number of seconds",
		},
		{
			"missing interval value",
			[]string{"--interval"},
			defaults,
			prReviewParseError,
			"--interval needs a number of seconds",
		},
		{
			"unknown option",
			[]string{"--fast"},
			defaults,
			prReviewParseError,
			"unknown option --fast",
		},
		{
			"extra argument",
			[]string{"42", waitForChecksTestHead, "extra"},
			defaults,
			prReviewParseError,
			"expected a pull request number and head SHA",
		},
		{
			"bad pull request",
			[]string{"zero", waitForChecksTestHead},
			defaults,
			prReviewParseError,
			"expected a pull request number, not 'zero'",
		},
		{
			"overflow pull request",
			[]string{overflowPR, waitForChecksTestHead},
			defaults,
			prReviewParseError,
			"expected a pull request number, not '" + overflowPR + "'",
		},
		{
			"bad head",
			[]string{"42", "abc123"},
			waitForChecksArgs{PullRequest: 42, TimeoutSeconds: 3600, IntervalSeconds: 30},
			prReviewParseError,
			"expected a 40-character hex head SHA, not 'abc123'",
		},
		{
			"bad timeout",
			[]string{"42", waitForChecksTestHead, "--timeout", "0"},
			waitForChecksArgs{
				PullRequest: 42, HeadSHA: waitForChecksTestHead,
				TimeoutSeconds: 3600, IntervalSeconds: 30,
			},
			prReviewParseError,
			"--timeout must be a positive number of seconds",
		},
		{
			"bad interval",
			[]string{"42", waitForChecksTestHead, "--interval", "0"},
			waitForChecksArgs{
				PullRequest: 42, HeadSHA: waitForChecksTestHead,
				TimeoutSeconds: 3600, IntervalSeconds: 30,
			},
			prReviewParseError,
			"--interval must be a positive number of seconds",
		},
		{
			"success",
			[]string{
				"42", strings.ToUpper(waitForChecksTestHead),
				"--required", "--timeout", "10", "--interval", "2",
			},
			waitForChecksArgs{
				PullRequest: 42, HeadSHA: waitForChecksTestHead,
				RequiredOnly: true, TimeoutSeconds: 10, IntervalSeconds: 2,
			},
			prReviewParseOK,
			"",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got, outcome, message := parseWaitForChecksArgs(testCase.args)
			if got != testCase.want ||
				outcome != testCase.wantOutcome ||
				message != testCase.wantMessage {
				t.Fatalf(
					"parseWaitForChecksArgs(%v) = (%+v, %d, %q), want (%+v, %d, %q)",
					testCase.args, got, outcome, message,
					testCase.want, testCase.wantOutcome, testCase.wantMessage,
				)
			}
		})
	}
}

func TestIsPositiveWholeNumber(t *testing.T) {
	for _, value := range []string{"1", "9", "10", "19", "123", "9223372036"} {
		if !isPositiveWholeNumber(value) {
			t.Errorf("isPositiveWholeNumber(%q) = false, want true", value)
		}
	}
	for _, value := range []string{
		"", "0", "01", "a", "a1", "1a", "12a", "1/", "1:", "-1", "+1", "1.5", "1 ",
	} {
		if isPositiveWholeNumber(value) {
			t.Errorf("isPositiveWholeNumber(%q) = true, want false", value)
		}
	}
}

func TestParsePositiveWholeSeconds(t *testing.T) {
	for _, testCase := range []struct {
		value string
		want  int64
	}{
		{"1", 1},
		{"30", 30},
		{"9223372036", 9223372036},
	} {
		got, ok := parsePositiveWholeSeconds(testCase.value)
		if !ok || got != testCase.want {
			t.Errorf(
				"parsePositiveWholeSeconds(%q) = (%d, %v), want (%d, true)",
				testCase.value, got, ok, testCase.want,
			)
		}
	}
	for _, value := range []string{
		"", "0", "08", "abc", "-1", "+1", "1.5", "1a", "9223372037",
		strings.Repeat("9", 400),
	} {
		got, ok := parsePositiveWholeSeconds(value)
		if ok || got != 0 {
			t.Errorf(
				"parsePositiveWholeSeconds(%q) = (%d, %v), want (0, false)",
				value, got, ok,
			)
		}
	}
}

func TestIsHeadSHA(t *testing.T) {
	for _, value := range []string{
		strings.Repeat("0", 40),
		strings.Repeat("9", 40),
		strings.Repeat("a", 40),
		strings.Repeat("f", 40),
		strings.Repeat("A", 40),
		strings.Repeat("F", 40),
		"0123456789abcdefABCDEF0123456789abcdefAB",
	} {
		if !isHeadSHA(value) {
			t.Errorf("isHeadSHA(%q) = false, want true", value)
		}
	}
	for _, value := range []string{
		"",
		"abc",
		strings.Repeat("a", 39),
		strings.Repeat("a", 41),
		strings.Repeat("g", 40),
		strings.Repeat("G", 40),
		strings.Repeat(":", 40),
		strings.Repeat("!", 40),
		strings.Repeat("/", 40),
		strings.Repeat("a", 39) + "g",
		strings.Repeat("a", 39) + ":",
		strings.Repeat("a", 19) + "/" + strings.Repeat("a", 20),
	} {
		if isHeadSHA(value) {
			t.Errorf("isHeadSHA(%q) = true, want false", value)
		}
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
