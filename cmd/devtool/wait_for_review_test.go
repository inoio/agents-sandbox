package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/prreview"
)

const waitForReviewTestHead = "1111111111111111111111111111111111111111"

type waitForReviewCapture struct {
	ctx     context.Context
	options prreview.WaitOptions
	gate    prreview.GateEvaluator
	deps    prreview.Deps
	called  bool
	status  int
}

func stubWaitForReview(t *testing.T, capture *waitForReviewCapture) {
	t.Helper()
	stub(t, &waitForReview, func(
		ctx context.Context,
		options prreview.WaitOptions,
		gate prreview.GateEvaluator,
		deps prreview.Deps,
		stdout, stderr io.Writer,
	) int {
		capture.called = true
		capture.ctx = ctx
		capture.options = options
		capture.gate = gate
		capture.deps = deps
		_, _ = io.WriteString(stdout, "wait-out\n")
		_, _ = io.WriteString(stderr, "wait-err\n")
		return capture.status
	})
}

func TestEmptyWaitForReviewArgs(t *testing.T) {
	if got := emptyWaitForReviewArgs(); got != (waitForReviewArgs{}) {
		t.Fatalf("emptyWaitForReviewArgs() = %+v, want zero value", got)
	}
}

func TestIsLowercaseHeadSHA(t *testing.T) {
	for _, value := range []string{
		strings.Repeat("0", 40),
		strings.Repeat("9", 40),
		strings.Repeat("a", 40),
		strings.Repeat("f", 40),
		"0123456789abcdef0123456789abcdef01234567",
	} {
		if !isLowercaseHeadSHA(value) {
			t.Errorf("isLowercaseHeadSHA(%q) = false, want true", value)
		}
	}
	for _, value := range []string{
		"",
		"abc",
		strings.Repeat("a", 39),
		strings.Repeat("a", 41),
		strings.Repeat("A", 40),
		strings.Repeat("F", 40),
		strings.Repeat("g", 40),
		strings.Repeat("G", 40),
		strings.Repeat(":", 40),
		strings.Repeat("/", 40),
		strings.Repeat("!", 40),
		strings.Repeat("a", 39) + ":",
		strings.Repeat("a", 19) + "/" + strings.Repeat("a", 20),
	} {
		if isLowercaseHeadSHA(value) {
			t.Errorf("isLowercaseHeadSHA(%q) = true, want false", value)
		}
	}
}

func TestParseWholeSecondsAllowZero(t *testing.T) {
	for _, testCase := range []struct {
		value string
		want  int64
	}{
		{"0", 0},
		{"9", 9},
		{"08", 8},
		{"30", 30},
		{"9223372036", 9223372036},
	} {
		got, ok := parseWholeSecondsAllowZero(testCase.value)
		if !ok || got != testCase.want {
			t.Errorf(
				"parseWholeSecondsAllowZero(%q) = (%d, %v), want (%d, true)",
				testCase.value, got, ok, testCase.want,
			)
		}
	}
	for _, value := range []string{
		"", "abc", "-1", "-0", "+1", "+0", "1.5", "1a", "9223372037",
		strings.Repeat("9", 400),
	} {
		got, ok := parseWholeSecondsAllowZero(value)
		if ok || got != 0 {
			t.Errorf(
				"parseWholeSecondsAllowZero(%q) = (%d, %v), want (0, false)",
				value, got, ok,
			)
		}
	}
}

func TestRunWaitForReviewHelp(t *testing.T) {
	for _, arg := range []string{"-h", "--help"} {
		var capture waitForReviewCapture
		stubWaitForReview(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run([]string{"wait-for-review", arg}, &stdout, &stderr, envMap())
		if status != 0 {
			t.Fatalf("%s status = %d, want 0", arg, status)
		}
		if capture.called {
			t.Errorf("%s ran the command instead of printing help", arg)
		}
		if stderr.Len() != 0 {
			t.Errorf("stderr = %q, want empty", stderr.String())
		}
		for _, want := range []string{
			"devtool wait-for-review",
			"Usage:",
			"devtool wait-for-review <PR> <HEAD_SHA> [TIMEOUT_SECONDS]",
			"Arguments:",
			"TIMEOUT_SECONDS",
			"not a strict upper bound",
			"WAIT_FOR_REVIEW_POLL_SECONDS",
			"DEVTOOL_REPO_ROOT",
			"Exit status:",
			"0 a review at the head",
			"1 timeout",
			"2 usage error",
			"3 the head moved",
			"4 a rate-limit notice",
			"5 waiting cannot fix the gate",
			"6 a Too many files!",
		} {
			if !strings.Contains(stdout.String(), want) {
				t.Errorf("stdout = %q, want %q", stdout.String(), want)
			}
		}
	}
}

func TestRunWaitForReviewOptions(t *testing.T) {
	t.Run("defaults and wiring", func(t *testing.T) {
		var capture waitForReviewCapture
		capture.status = 3
		stubWaitForReview(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"wait-for-review", "42", waitForReviewTestHead},
			&stdout,
			&stderr,
			envValues(map[string]string{"DEVTOOL_REPO_ROOT": "/trusted/checkout"}),
		)
		if status != 3 {
			t.Fatalf("status = %d, want 3", status)
		}
		if !capture.called {
			t.Fatal("prreview.WaitReview was not called")
		}
		want := prreview.WaitOptions{
			PullRequest: 42,
			HeadSHA:     waitForReviewTestHead,
			Timeout:     900 * time.Second,
			Interval:    20 * time.Second,
		}
		if capture.options != want {
			t.Errorf("options = %+v, want %+v", capture.options, want)
		}
		if capture.gate == nil {
			t.Error("gate evaluator = nil, want prreview.Gate")
		}
		if capture.deps.RepoRoot != "/trusted/checkout" {
			t.Errorf("deps.RepoRoot = %q, want /trusted/checkout", capture.deps.RepoRoot)
		}
		if capture.deps.GH == nil || capture.deps.Git == nil || capture.deps.Clock == nil ||
			capture.deps.Sleeper == nil {
			t.Errorf("deps = %+v, want production defaults", capture.deps)
		}
		if stdout.String() != "wait-out\n" || stderr.String() != "wait-err\n" {
			t.Errorf("stdout/stderr = %q/%q", stdout.String(), stderr.String())
		}
	})

	t.Run("custom timeout with leading zero and poll environment", func(t *testing.T) {
		var capture waitForReviewCapture
		stubWaitForReview(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"wait-for-review", "7", waitForReviewTestHead, "08"},
			&stdout,
			&stderr,
			envValues(map[string]string{"WAIT_FOR_REVIEW_POLL_SECONDS": "5"}),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		want := prreview.WaitOptions{
			PullRequest: 7,
			HeadSHA:     waitForReviewTestHead,
			Timeout:     8 * time.Second,
			Interval:    5 * time.Second,
		}
		if capture.options != want {
			t.Errorf("options = %+v, want %+v", capture.options, want)
		}
		if capture.deps.RepoRoot != "" {
			t.Errorf("deps.RepoRoot = %q, want empty when DEVTOOL_REPO_ROOT is unset", capture.deps.RepoRoot)
		}
	})

	t.Run("zero timeout is accepted", func(t *testing.T) {
		var capture waitForReviewCapture
		stubWaitForReview(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"wait-for-review", "42", waitForReviewTestHead, "0"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if capture.options.Timeout != 0 {
			t.Errorf("Timeout = %s, want 0s", capture.options.Timeout)
		}
	})

	t.Run("context is threaded to the command", func(t *testing.T) {
		type contextKey struct{}
		ctx := context.WithValue(context.Background(), contextKey{}, "marker")
		var capture waitForReviewCapture
		stubWaitForReview(t, &capture)
		var stdout, stderr bytes.Buffer
		status := runContext(
			ctx,
			[]string{"wait-for-review", "42", waitForReviewTestHead},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if got := capture.ctx.Value(contextKey{}); got != "marker" {
			t.Errorf("context marker = %v, want marker", got)
		}
	})
}

func TestRunWaitForReviewEnvErrors(t *testing.T) {
	for _, value := range []string{"0", "08", "abc", "-1", "1.5"} {
		t.Run(value, func(t *testing.T) {
			var capture waitForReviewCapture
			stubWaitForReview(t, &capture)
			var stdout, stderr bytes.Buffer
			status := run(
				[]string{"wait-for-review", "42", waitForReviewTestHead},
				&stdout,
				&stderr,
				envValues(map[string]string{"WAIT_FOR_REVIEW_POLL_SECONDS": value}),
			)
			if status != 2 {
				t.Fatalf("status = %d, want 2", status)
			}
			if capture.called {
				t.Error("prreview.WaitReview ran on an invalid environment value")
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
			want := "wait-for-review: WAIT_FOR_REVIEW_POLL_SECONDS must be a positive whole number of seconds: " +
				value + "\n"
			if stderr.String() != want {
				t.Errorf("stderr = %q, want %q", stderr.String(), want)
			}
		})
	}
}

func TestRunWaitForReviewUsageErrors(t *testing.T) {
	upperHead := strings.Repeat("A", 40)
	cases := []struct {
		name    string
		args    []string
		message string
	}{
		{
			name:    "no arguments",
			args:    []string{},
			message: "expected a pull request number, a head commit, and an optional timeout",
		},
		{
			name:    "no head",
			args:    []string{"42"},
			message: "expected a pull request number, a head commit, and an optional timeout",
		},
		{
			name:    "too many arguments",
			args:    []string{"42", waitForReviewTestHead, "60", "extra"},
			message: "expected a pull request number, a head commit, and an optional timeout",
		},
		{
			name:    "not a number",
			args:    []string{"abc", waitForReviewTestHead},
			message: "expected a pull request number: abc",
		},
		{
			name:    "zero pull request",
			args:    []string{"0", waitForReviewTestHead},
			message: "expected a pull request number: 0",
		},
		{
			name:    "leading zero pull request",
			args:    []string{"042", waitForReviewTestHead},
			message: "expected a pull request number: 042",
		},
		{
			name:    "short head",
			args:    []string{"42", "abc123"},
			message: "expected a full 40-character head commit: abc123",
		},
		{
			name:    "uppercase head",
			args:    []string{"42", upperHead},
			message: "expected a full 40-character head commit: " + upperHead,
		},
		{
			name:    "non-hex head",
			args:    []string{"42", strings.Repeat("g", 40)},
			message: "expected a full 40-character head commit: " + strings.Repeat("g", 40),
		},
		{
			name:    "timeout nonsense",
			args:    []string{"42", waitForReviewTestHead, "soon"},
			message: "expected a timeout in whole seconds: soon",
		},
		{
			name:    "negative timeout",
			args:    []string{"42", waitForReviewTestHead, "-1"},
			message: "expected a timeout in whole seconds: -1",
		},
		{
			name:    "empty timeout",
			args:    []string{"42", waitForReviewTestHead, ""},
			message: "expected a timeout in whole seconds: ",
		},
		{
			name:    "overflow pull request",
			args:    []string{strings.Repeat("9", 400), waitForReviewTestHead},
			message: "expected a pull request number: " + strings.Repeat("9", 400),
		},
		{
			name:    "overflow timeout",
			args:    []string{"42", waitForReviewTestHead, strings.Repeat("9", 400)},
			message: "expected a timeout in whole seconds: " + strings.Repeat("9", 400),
		},
		{
			name:    "timeout beyond duration range",
			args:    []string{"42", waitForReviewTestHead, "9223372037"},
			message: "expected a timeout in whole seconds: 9223372037",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			var capture waitForReviewCapture
			stubWaitForReview(t, &capture)
			var stdout, stderr bytes.Buffer
			status := run(
				append([]string{"wait-for-review"}, testCase.args...),
				&stdout,
				&stderr,
				envMap(),
			)
			if status != 2 {
				t.Fatalf("status = %d, want 2", status)
			}
			if capture.called {
				t.Error("prreview.WaitReview ran on a usage error")
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
			wantFirstLine := "wait-for-review: " + testCase.message + "\n"
			if !strings.HasPrefix(stderr.String(), wantFirstLine) {
				t.Errorf("stderr = %q, want prefix %q", stderr.String(), wantFirstLine)
			}
			if !strings.Contains(stderr.String(), "Usage:") {
				t.Errorf("stderr = %q, want usage", stderr.String())
			}
		})
	}
}
