package main

import (
	"bytes"
	"context"
	"io"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/coderabbit"
	"github.com/inoio/agents-sandbox/internal/devtool/poll"
)

type requestCoderabbitReviewCapture struct {
	ctx     context.Context
	options coderabbit.RequestReviewOptions
	deps    coderabbit.Deps
	called  bool
	status  int
}

var requestCoderabbitTimestampPattern = regexp.MustCompile(`^[0-9]{2}:[0-9]{2}:[0-9]{2} `)

func stubRequestCoderabbitReview(t *testing.T, capture *requestCoderabbitReviewCapture) {
	t.Helper()
	stub(t, &requestCoderabbitReview, func(
		ctx context.Context,
		options coderabbit.RequestReviewOptions,
		deps coderabbit.Deps,
		stdout, stderr io.Writer,
	) int {
		capture.called = true
		capture.ctx = ctx
		capture.options = options
		capture.deps = deps
		_, _ = io.WriteString(stdout, "sweep-out\n")
		_, _ = io.WriteString(stderr, "sweep-err\n")
		return capture.status
	})
}

func TestRunRequestCoderabbitReviewHelp(t *testing.T) {
	for _, arg := range []string{"-h", "--help"} {
		var capture requestCoderabbitReviewCapture
		stubRequestCoderabbitReview(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run([]string{"request-coderabbit-review", arg}, &stdout, &stderr, envMap())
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
			"devtool request-coderabbit-review",
			"Usage:",
			"devtool request-coderabbit-review [--continuous] [--once] [--dry-run] [--list]",
			"--continuous",
			"--once",
			"--dry-run",
			"--list",
			"REQUEST_CODERABBIT_REVIEW_SETTLE_SECONDS",
			"stack",
			"including a queued stack member at or above the PR or a stack auto-merge covering the PR",
			"HH:MM:SS",
			"Exit status:",
		} {
			if !strings.Contains(stdout.String(), want) {
				t.Errorf("stdout = %q, want %q", stdout.String(), want)
			}
		}
		if strings.Contains(stdout.String(), "REQUEST_CODERABBIT_REVIEW_ALLOWANCE") {
			t.Errorf("stdout = %q, must not mention REQUEST_CODERABBIT_REVIEW_ALLOWANCE", stdout.String())
		}
	}
}

func TestRunRequestCoderabbitReviewOptions(t *testing.T) {
	t.Run("defaults and wiring", func(t *testing.T) {
		var capture requestCoderabbitReviewCapture
		capture.status = 1
		stubRequestCoderabbitReview(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"request-coderabbit-review"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !capture.called {
			t.Fatal("coderabbit.RequestReview was not called")
		}
		want := coderabbit.RequestReviewOptions{
			Continuous:   false,
			Once:         false,
			DryRun:       false,
			List:         false,
			SettleWindow: 900 * time.Second,
		}
		if capture.options != want {
			t.Errorf("options = %+v, want %+v", capture.options, want)
		}
		if capture.deps.GH == nil || capture.deps.Clock == nil || capture.deps.Sleeper == nil {
			t.Errorf("deps = %+v, want production defaults", capture.deps)
		}
		if capture.deps.RepoRoot != "" {
			t.Errorf("RepoRoot = %q, want empty when DEVTOOL_REPO_ROOT is unset", capture.deps.RepoRoot)
		}
		if stdout.String() != "sweep-out\n" || stderr.String() != "sweep-err\n" {
			t.Errorf("stdout/stderr = %q/%q", stdout.String(), stderr.String())
		}
	})

	t.Run("passes DEVTOOL_REPO_ROOT from getenv", func(t *testing.T) {
		var capture requestCoderabbitReviewCapture
		stubRequestCoderabbitReview(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"request-coderabbit-review"},
			&stdout,
			&stderr,
			envValues(map[string]string{"DEVTOOL_REPO_ROOT": "/trusted"}),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0", status)
		}
		if capture.deps.RepoRoot != "/trusted" {
			t.Errorf("RepoRoot = %q, want /trusted", capture.deps.RepoRoot)
		}
	})

	t.Run("flags and settle environment", func(t *testing.T) {
		var capture requestCoderabbitReviewCapture
		stubRequestCoderabbitReview(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"request-coderabbit-review", "--once", "--dry-run", "--list"},
			&stdout,
			&stderr,
			envValues(map[string]string{"REQUEST_CODERABBIT_REVIEW_SETTLE_SECONDS": "30"}),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		want := coderabbit.RequestReviewOptions{
			Continuous:   false,
			Once:         true,
			DryRun:       true,
			List:         true,
			SettleWindow: 30 * time.Second,
		}
		if capture.options != want {
			t.Errorf("options = %+v, want %+v", capture.options, want)
		}
	})

	t.Run("continuous flag", func(t *testing.T) {
		var capture requestCoderabbitReviewCapture
		stubRequestCoderabbitReview(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"request-coderabbit-review", "--continuous"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		want := coderabbit.RequestReviewOptions{
			Continuous:   true,
			Once:         false,
			DryRun:       false,
			List:         false,
			SettleWindow: 900 * time.Second,
		}
		if capture.options != want {
			t.Errorf("options = %+v, want %+v", capture.options, want)
		}
	})

	t.Run("zero and leading-zero settle seconds are accepted", func(t *testing.T) {
		for _, testCase := range []struct {
			raw  string
			want time.Duration
		}{
			{raw: "0", want: 0},
			{raw: "08", want: 8 * time.Second},
		} {
			var capture requestCoderabbitReviewCapture
			stubRequestCoderabbitReview(t, &capture)
			var stdout, stderr bytes.Buffer
			status := run(
				[]string{"request-coderabbit-review"},
				&stdout,
				&stderr,
				envValues(map[string]string{"REQUEST_CODERABBIT_REVIEW_SETTLE_SECONDS": testCase.raw}),
			)
			if status != 0 {
				t.Fatalf("%q status = %d, want 0; stderr: %s", testCase.raw, status, stderr.String())
			}
			if capture.options.SettleWindow != testCase.want {
				t.Errorf("%q SettleWindow = %s, want %s", testCase.raw, capture.options.SettleWindow, testCase.want)
			}
		}
	})

	t.Run("context is threaded to the command", func(t *testing.T) {
		type contextKey struct{}
		ctx := context.WithValue(context.Background(), contextKey{}, "marker")
		var capture requestCoderabbitReviewCapture
		stubRequestCoderabbitReview(t, &capture)
		var stdout, stderr bytes.Buffer
		status := runContext(
			ctx,
			[]string{"request-coderabbit-review"},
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

func TestRunRequestCoderabbitReviewEnvErrors(t *testing.T) {
	for _, value := range []string{"abc", "-1", "1.5"} {
		t.Run(value, func(t *testing.T) {
			var capture requestCoderabbitReviewCapture
			stubRequestCoderabbitReview(t, &capture)
			var stdout, stderr bytes.Buffer
			status := run(
				[]string{"request-coderabbit-review"},
				&stdout,
				&stderr,
				envValues(map[string]string{"REQUEST_CODERABBIT_REVIEW_SETTLE_SECONDS": value}),
			)
			if status != 2 {
				t.Fatalf("status = %d, want 2", status)
			}
			if capture.called {
				t.Error("coderabbit.RequestReview ran on an invalid environment value")
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
			firstLine, _, _ := strings.Cut(stderr.String(), "\n")
			if !requestCoderabbitTimestampPattern.MatchString(firstLine) {
				t.Errorf("stderr first line = %q, want a HH:MM:SS timestamp", firstLine)
			}
			wantFirstLine := "REQUEST_CODERABBIT_REVIEW_SETTLE_SECONDS must be a non-negative integer: " +
				value
			if !strings.HasSuffix(firstLine, " "+wantFirstLine) {
				t.Errorf("stderr first line = %q, want message %q", firstLine, wantFirstLine)
			}
			if !strings.Contains(stderr.String(), "Usage:") {
				t.Errorf("stderr = %q, want usage", stderr.String())
			}
		})
	}
}

func TestRunRequestCoderabbitReviewUsageErrors(t *testing.T) {
	cases := map[string]struct {
		args    []string
		message string
	}{
		"unknown option":  {args: []string{"--bogus"}, message: "unexpected argument: --bogus"},
		"positional":      {args: []string{"42"}, message: "unexpected argument: 42"},
		"help after flag": {args: []string{"--once", "-h"}, message: "unexpected argument: -h"},
		"continuous and once": {
			args: []string{"--continuous", "--once"}, message: "cannot combine --continuous and --once",
		},
		"continuous and dry-run": {
			args: []string{"--continuous", "--dry-run"}, message: "cannot combine --continuous and --dry-run",
		},
		"continuous and list": {
			args: []string{"--continuous", "--list"}, message: "cannot combine --continuous and --list",
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			var capture requestCoderabbitReviewCapture
			stubRequestCoderabbitReview(t, &capture)
			var stdout, stderr bytes.Buffer
			status := run(
				append([]string{"request-coderabbit-review"}, testCase.args...),
				&stdout,
				&stderr,
				envMap(),
			)
			if status != 2 {
				t.Fatalf("status = %d, want 2", status)
			}
			if capture.called {
				t.Error("coderabbit.RequestReview ran on a usage error")
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
			firstLine, _, _ := strings.Cut(stderr.String(), "\n")
			if !requestCoderabbitTimestampPattern.MatchString(firstLine) {
				t.Errorf("stderr first line = %q, want a HH:MM:SS timestamp", firstLine)
			}
			if !strings.HasSuffix(firstLine, " "+testCase.message) ||
				!strings.Contains(stderr.String(), "Usage:") {
				t.Errorf("stderr = %q, want message %q and usage", stderr.String(), testCase.message)
			}
			if strings.Contains(stderr.String(), "request-coderabbit-review:") {
				t.Errorf("stderr = %q, must not carry the old command prefix", stderr.String())
			}
		})
	}
}

func TestRunRequestCoderabbitReviewUsageErrorUsesInjectedClock(t *testing.T) {
	var capture requestCoderabbitReviewCapture
	stubRequestCoderabbitReview(t, &capture)
	deps := coderabbit.Deps{
		GH:         nil,
		Clock:      poll.ClockFunc(func() time.Time { return time.Date(2026, 12, 30, 12, 34, 56, 0, time.UTC) }),
		Sleeper:    nil,
		RepoRoot:   "",
		Classifier: nil,
	}
	var stdout, stderr bytes.Buffer
	status := runRequestCoderabbitReviewWithDeps(
		context.Background(),
		[]string{"--bogus"},
		deps,
		&stdout,
		&stderr,
		envMap(),
	)
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if capture.called {
		t.Error("coderabbit.RequestReview ran on a usage error")
	}
	firstLine, _, _ := strings.Cut(stderr.String(), "\n")
	if firstLine != "12:34:56 unexpected argument: --bogus" {
		t.Errorf("stderr first line = %q, want the injected clock timestamp", firstLine)
	}
}

func TestParseRequestCoderabbitReviewArgs(t *testing.T) {
	t.Run("parse errors return zero options", func(t *testing.T) {
		options, outcome, _ := parseRequestCoderabbitReviewArgs([]string{"--bogus"}, envMap())
		if options != (coderabbit.RequestReviewOptions{}) {
			t.Errorf("options = %+v, want zero options", options)
		}
		if outcome != prReviewParseError {
			t.Errorf("outcome = %v, want parse error", outcome)
		}
	})

	t.Run("env errors return zero options", func(t *testing.T) {
		options, outcome, _ := parseRequestCoderabbitReviewArgs(
			[]string{},
			envValues(map[string]string{"REQUEST_CODERABBIT_REVIEW_SETTLE_SECONDS": "bad"}),
		)
		if options != (coderabbit.RequestReviewOptions{}) {
			t.Errorf("options = %+v, want zero options", options)
		}
		if outcome != prReviewParseError {
			t.Errorf("outcome = %v, want parse error", outcome)
		}
	})
}
