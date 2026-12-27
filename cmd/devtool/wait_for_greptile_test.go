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

const waitForGreptileTestHead = "5a1edcb8985e8364b918328248b89143f85979d5"

type waitForGreptileCapture struct {
	ctx     context.Context
	options prreview.WaitGreptileOptions
	record  prreview.RecordEvaluator
	deps    prreview.Deps
	called  bool
	status  int
}

func stubWaitForGreptile(t *testing.T, capture *waitForGreptileCapture) {
	t.Helper()
	stub(t, &waitForGreptile, func(
		ctx context.Context,
		options prreview.WaitGreptileOptions,
		record prreview.RecordEvaluator,
		deps prreview.Deps,
		stdout, stderr io.Writer,
	) int {
		capture.called = true
		capture.ctx = ctx
		capture.options = options
		capture.record = record
		capture.deps = deps
		_, _ = io.WriteString(stdout, "greptile-out\n")
		_, _ = io.WriteString(stderr, "greptile-err\n")
		return capture.status
	})
}

func TestRunWaitForGreptileHelp(t *testing.T) {
	for _, arg := range []string{"-h", "--help"} {
		var capture waitForGreptileCapture
		stubWaitForGreptile(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run([]string{"wait-for-greptile", arg}, &stdout, &stderr, envMap())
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
			"devtool wait-for-greptile",
			"Usage:",
			"devtool wait-for-greptile <PR> <SHA> [TIMEOUT_SECONDS]",
			"--body-file",
			"--record",
			"--poll",
			"WAIT_FOR_GREPTILE_POLL_SECONDS",
			"Exit status:",
			"0 found",
			"1 on timeout",
			"2 on a usage error",
		} {
			if !strings.Contains(stdout.String(), want) {
				t.Errorf("stdout = %q, want %q", stdout.String(), want)
			}
		}
		if strings.Contains(stdout.String(), "WAIT_FOR_GREPTILE_RECORD") {
			t.Errorf("stdout = %q, must not mention WAIT_FOR_GREPTILE_RECORD", stdout.String())
		}
	}
}

func TestRunWaitForGreptileOptions(t *testing.T) {
	t.Run("defaults and wiring", func(t *testing.T) {
		var capture waitForGreptileCapture
		capture.status = 1
		stubWaitForGreptile(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"wait-for-greptile", "42", waitForGreptileTestHead},
			&stdout,
			&stderr,
			envValues(map[string]string{"DEVTOOL_REPO_ROOT": "/trusted/checkout"}),
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !capture.called {
			t.Fatal("prreview.WaitGreptile was not called")
		}
		want := prreview.WaitGreptileOptions{
			PullRequest:  42,
			HeadSHA:      waitForGreptileTestHead,
			Timeout:      900 * time.Second,
			PollInterval: 20 * time.Second,
			BodyFile:     "",
			Record:       false,
		}
		if capture.options != want {
			t.Errorf("options = %+v, want %+v", capture.options, want)
		}
		if capture.record == nil {
			t.Error("record evaluator = nil, want prreview.Record")
		}
		if capture.deps.RepoRoot != "/trusted/checkout" {
			t.Errorf("deps.RepoRoot = %q, want /trusted/checkout", capture.deps.RepoRoot)
		}
		if capture.deps.GH == nil || capture.deps.Git == nil || capture.deps.Clock == nil ||
			capture.deps.Sleeper == nil {
			t.Errorf("deps = %+v, want production defaults", capture.deps)
		}
		if stdout.String() != "greptile-out\n" || stderr.String() != "greptile-err\n" {
			t.Errorf("stdout/stderr = %q/%q", stdout.String(), stderr.String())
		}
	})

	t.Run("custom timeout, body file, record, uppercase head, and poll override", func(t *testing.T) {
		var capture waitForGreptileCapture
		stubWaitForGreptile(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{
				"wait-for-greptile", "7", strings.ToUpper(waitForGreptileTestHead),
				"--record", "08", "--body-file", "/tmp/body.md", "--poll", "5",
			},
			&stdout,
			&stderr,
			envValues(map[string]string{"WAIT_FOR_GREPTILE_POLL_SECONDS": "30"}),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		want := prreview.WaitGreptileOptions{
			PullRequest:  7,
			HeadSHA:      waitForGreptileTestHead,
			Timeout:      8 * time.Second,
			PollInterval: 5 * time.Second,
			BodyFile:     "/tmp/body.md",
			Record:       true,
		}
		if capture.options != want {
			t.Errorf("options = %+v, want %+v", capture.options, want)
		}
	})

	t.Run("body file may be the final argument", func(t *testing.T) {
		var capture waitForGreptileCapture
		stubWaitForGreptile(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"wait-for-greptile", "42", waitForGreptileTestHead, "--body-file", "/tmp/body.md"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if capture.options.BodyFile != "/tmp/body.md" {
			t.Errorf("BodyFile = %q, want /tmp/body.md", capture.options.BodyFile)
		}
	})

	t.Run("poll environment sets the interval", func(t *testing.T) {
		var capture waitForGreptileCapture
		stubWaitForGreptile(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"wait-for-greptile", "42", waitForGreptileTestHead},
			&stdout,
			&stderr,
			envValues(map[string]string{"WAIT_FOR_GREPTILE_POLL_SECONDS": "30"}),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if capture.options.PollInterval != 30*time.Second {
			t.Errorf("PollInterval = %s, want 30s", capture.options.PollInterval)
		}
	})

	t.Run("context is threaded to the command", func(t *testing.T) {
		type contextKey struct{}
		ctx := context.WithValue(context.Background(), contextKey{}, "marker")
		var capture waitForGreptileCapture
		stubWaitForGreptile(t, &capture)
		var stdout, stderr bytes.Buffer
		status := runContext(
			ctx,
			[]string{"wait-for-greptile", "42", waitForGreptileTestHead},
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

func TestValidateWaitForGreptileRawArgs(t *testing.T) {
	cases := []struct {
		name string
		raw  waitForGreptileRawArgs
	}{
		{
			name: "missing PR",
			raw:  waitForGreptileRawArgs{shaText: waitForGreptileTestHead, pollText: "20"},
		},
		{
			name: "invalid PR",
			raw:  waitForGreptileRawArgs{prText: "zero", shaText: waitForGreptileTestHead, pollText: "20"},
		},
		{
			name: "missing SHA",
			raw:  waitForGreptileRawArgs{prText: "42", pollText: "20"},
		},
		{
			name: "invalid SHA",
			raw:  waitForGreptileRawArgs{prText: "42", shaText: "abc123", pollText: "20"},
		},
		{
			name: "invalid timeout",
			raw: waitForGreptileRawArgs{
				prText:      "42",
				shaText:     waitForGreptileTestHead,
				timeoutText: "soon",
				pollText:    "20",
			},
		},
		{
			name: "invalid poll",
			raw:  waitForGreptileRawArgs{prText: "42", shaText: waitForGreptileTestHead, pollText: "0"},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			options, outcome, message := validateWaitForGreptileRawArgs(testCase.raw)
			if options != (prreview.WaitGreptileOptions{}) {
				t.Errorf("options = %+v, want zero options", options)
			}
			if outcome != prReviewParseError || message == "" {
				t.Errorf("outcome/message = %v/%q, want parse error with a message", outcome, message)
			}
		})
	}
}

func TestRunWaitForGreptileUsageErrors(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		env     map[string]string
		message string
	}{
		{
			name:    "no arguments",
			args:    []string{},
			message: "expected a pull request number",
		},
		{
			name:    "no head",
			args:    []string{"42"},
			message: "expected a 40-character commit sha",
		},
		{
			name:    "bad PR",
			args:    []string{"zero", waitForGreptileTestHead},
			message: "expected a pull request number: zero",
		},
		{
			name:    "zero PR",
			args:    []string{"0", waitForGreptileTestHead},
			message: "expected a pull request number: 0",
		},
		{
			name:    "overflow PR",
			args:    []string{strings.Repeat("9", 100), waitForGreptileTestHead},
			message: "expected a pull request number: " + strings.Repeat("9", 100),
		},
		{
			name:    "short head",
			args:    []string{"42", "abc123"},
			message: "expected a 40-character commit sha: abc123",
		},
		{
			name:    "non-hex head",
			args:    []string{"42", strings.Repeat("g", 40)},
			message: "expected a 40-character commit sha: " + strings.Repeat("g", 40),
		},
		{
			name:    "bad timeout",
			args:    []string{"42", waitForGreptileTestHead, "soon"},
			message: "expected a timeout in whole seconds: soon",
		},
		{
			name:    "negative timeout option",
			args:    []string{"42", waitForGreptileTestHead, "-1"},
			message: "unknown option -1",
		},
		{
			name:    "unknown option",
			args:    []string{"42", waitForGreptileTestHead, "--fast"},
			message: "unknown option --fast",
		},
		{
			name:    "body file no value",
			args:    []string{"42", waitForGreptileTestHead, "--body-file"},
			message: "--body-file needs a file",
		},
		{
			name:    "poll no value",
			args:    []string{"42", waitForGreptileTestHead, "--poll"},
			message: "--poll needs a number of seconds",
		},
		{
			name:    "zero poll",
			args:    []string{"42", waitForGreptileTestHead, "--poll", "0"},
			message: "expected a positive poll interval in seconds: 0",
		},
		{
			name:    "leading zero poll",
			args:    []string{"42", waitForGreptileTestHead, "--poll", "08"},
			message: "expected a positive poll interval in seconds: 08",
		},
		{
			name:    "invalid poll environment",
			args:    []string{"42", waitForGreptileTestHead},
			env:     map[string]string{"WAIT_FOR_GREPTILE_POLL_SECONDS": "08"},
			message: "expected a positive poll interval in seconds: 08",
		},
		{
			name:    "overflow poll",
			args:    []string{"42", waitForGreptileTestHead, "--poll", strings.Repeat("9", 100)},
			message: "expected a positive poll interval in seconds: " + strings.Repeat("9", 100),
		},
		{
			name:    "extra argument",
			args:    []string{"42", waitForGreptileTestHead, "60", "extra"},
			message: "unexpected argument extra",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			var capture waitForGreptileCapture
			stubWaitForGreptile(t, &capture)
			var stdout, stderr bytes.Buffer
			status := run(
				append([]string{"wait-for-greptile"}, testCase.args...),
				&stdout,
				&stderr,
				envValues(testCase.env),
			)
			if status != 2 {
				t.Fatalf("status = %d, want 2", status)
			}
			if capture.called {
				t.Error("prreview.WaitGreptile ran on a usage error")
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
			wantFirstLine := "wait-for-greptile: " + testCase.message + "\n"
			if !strings.HasPrefix(stderr.String(), wantFirstLine) {
				t.Errorf("stderr = %q, want prefix %q", stderr.String(), wantFirstLine)
			}
			if !strings.Contains(stderr.String(), "Usage:") {
				t.Errorf("stderr = %q, want usage", stderr.String())
			}
		})
	}
}
