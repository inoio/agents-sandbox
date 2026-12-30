package main

import (
	"bytes"
	"context"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/enqueue"
	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/poll"
	"github.com/inoio/agents-sandbox/internal/devtool/prreview"
)

type enqueueCapture struct {
	ctx     context.Context
	options enqueue.Options
	runner  gh.Runner
	gate    prreview.GateEvaluator
	clock   poll.Clock
	sleeper poll.Sleeper
	called  bool
	status  int
}

func stubEnqueuePR(t *testing.T, capture *enqueueCapture) {
	t.Helper()
	stub(t, &enqueuePR, func(
		ctx context.Context,
		options enqueue.Options,
		runner gh.Runner,
		gate prreview.GateEvaluator,
		clock poll.Clock,
		sleeper poll.Sleeper,
		stdout, stderr io.Writer,
	) int {
		capture.called = true
		capture.ctx = ctx
		capture.options = options
		capture.runner = runner
		capture.gate = gate
		capture.clock = clock
		capture.sleeper = sleeper
		_, _ = io.WriteString(stdout, "enqueue-out\n")
		_, _ = io.WriteString(stderr, "enqueue-err\n")
		return capture.status
	})
}

func TestRunEnqueuePrHelp(t *testing.T) {
	for _, args := range [][]string{
		{"enqueue-pr", "-h"},
		{"enqueue-pr", "--help"},
		{"enqueue-pr", "--force", "--help"},
		{"enqueue-pr", "--skip-review-gate", "--help"},
		{"enqueue-pr", "--stack", "--help"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var capture enqueueCapture
			stubEnqueuePR(t, &capture)
			var stdout, stderr bytes.Buffer
			status := run(args, &stdout, &stderr, envMap())
			if status != 0 {
				t.Fatalf("status = %d, want 0", status)
			}
			if capture.called {
				t.Error("enqueue ran instead of printing help")
			}
			if stderr.Len() != 0 {
				t.Errorf("stderr = %q, want empty", stderr.String())
			}
			for _, want := range []string{
				"devtool enqueue-pr",
				"Usage:",
				"devtool enqueue-pr [--force] [--skip-review-gate] <PR_NUMBER>",
				"devtool enqueue-pr [--force] --stack <PR_NUMBER> <PR_NUMBER>...",
				"devtool enqueue-pr [--force] --native-stack <PR_NUMBER>",
				"--force",
				"--skip-review-gate",
				"--stack",
				"--native-stack",
				"ENQUEUE_PR_RETRY_SECONDS",
				"ENQUEUE_PR_POLL_SECONDS",
				"ENQUEUE_PR_ADMIT_POLLS",
				"ENQUEUE_PR_SETTLE_SECONDS",
				"ENQUEUE_PR_API_VERSION",
				"DEVTOOL_REPO_ROOT",
				"Exit status:",
				"0 when every PR is merged",
				"2 on a usage error",
			} {
				if !strings.Contains(stdout.String(), want) {
					t.Errorf("stdout = %q, want %q", stdout.String(), want)
				}
			}
		})
	}
}

func TestRunEnqueuePrSingleOptions(t *testing.T) {
	t.Run("single defaults and wiring", func(t *testing.T) {
		var capture enqueueCapture
		capture.status = 1
		stubEnqueuePR(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"enqueue-pr", "42"},
			&stdout,
			&stderr,
			envValues(map[string]string{"DEVTOOL_REPO_ROOT": "/trusted/checkout"}),
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !capture.called {
			t.Fatal("enqueue.Run was not called")
		}
		options := capture.options
		if options.Mode != enqueue.ModeSingle {
			t.Errorf("mode = %v, want single", options.Mode)
		}
		if len(options.PullRequests) != 1 || options.PullRequests[0] != 42 {
			t.Errorf("pull requests = %v, want [42]", options.PullRequests)
		}
		if options.Force {
			t.Error("force = true, want false")
		}
		if options.SkipReviewGate {
			t.Error("skip review gate = true, want false")
		}
		if options.RetryDelay != enqueue.DefaultRetryDelay {
			t.Errorf("retry delay = %s, want %s", options.RetryDelay, enqueue.DefaultRetryDelay)
		}
		if options.PollDelay != enqueue.DefaultPollDelay {
			t.Errorf("poll delay = %s, want %s", options.PollDelay, enqueue.DefaultPollDelay)
		}
		if options.SettleDelay != enqueue.DefaultSettleDelay {
			t.Errorf("settle delay = %s, want %s", options.SettleDelay, enqueue.DefaultSettleDelay)
		}
		if options.AdmitPolls != enqueue.DefaultAdmitPolls {
			t.Errorf("admit polls = %d, want %d", options.AdmitPolls, enqueue.DefaultAdmitPolls)
		}
		if options.APIVersion != enqueue.DefaultAPIVersion {
			t.Errorf("API version = %q, want %q", options.APIVersion, enqueue.DefaultAPIVersion)
		}
		if options.GateDeps.RepoRoot != "/trusted/checkout" {
			t.Errorf("gate deps repo root = %q, want /trusted/checkout", options.GateDeps.RepoRoot)
		}
		if options.GateDeps.GH == nil || options.GateDeps.Git == nil ||
			options.GateDeps.Clock == nil || options.GateDeps.Sleeper == nil {
			t.Errorf("gate deps = %+v, want production defaults", options.GateDeps)
		}
		if capture.runner == nil || capture.gate == nil || capture.clock == nil || capture.sleeper == nil {
			t.Errorf("seams missing: runner=%v gate=%v clock=%v sleeper=%v",
				capture.runner, capture.gate, capture.clock, capture.sleeper)
		}
		if stdout.String() != "enqueue-out\n" || stderr.String() != "enqueue-err\n" {
			t.Errorf("stdout/stderr = %q/%q", stdout.String(), stderr.String())
		}
	})

	t.Run("single skip review gate", func(t *testing.T) {
		var capture enqueueCapture
		stubEnqueuePR(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"enqueue-pr", "--force", "--skip-review-gate", "42"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0", status)
		}
		if !capture.options.Force || !capture.options.SkipReviewGate {
			t.Errorf("options = %+v, want force and skip review gate", capture.options)
		}
		if len(capture.options.PullRequests) != 1 || capture.options.PullRequests[0] != 42 {
			t.Errorf("pull requests = %v, want [42]", capture.options.PullRequests)
		}
	})
}

func TestRunEnqueuePrStackOptions(t *testing.T) {
	t.Run("stack, force, and environment overrides", func(t *testing.T) {
		var capture enqueueCapture
		stubEnqueuePR(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"enqueue-pr", "--force", "--stack", "41", "42", "43"},
			&stdout,
			&stderr,
			envValues(map[string]string{
				"ENQUEUE_PR_RETRY_SECONDS":  "0",
				"ENQUEUE_PR_POLL_SECONDS":   "5",
				"ENQUEUE_PR_ADMIT_POLLS":    "2",
				"ENQUEUE_PR_SETTLE_SECONDS": "0",
				"ENQUEUE_PR_API_VERSION":    "2026-01-01",
				"DEVTOOL_REPO_ROOT":         "",
			}),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0", status)
		}
		options := capture.options
		if options.Mode != enqueue.ModeStack {
			t.Errorf("mode = %v, want stack", options.Mode)
		}
		if len(options.PullRequests) != 3 ||
			options.PullRequests[0] != 41 || options.PullRequests[1] != 42 || options.PullRequests[2] != 43 {
			t.Errorf("pull requests = %v, want [41 42 43]", options.PullRequests)
		}
		if !options.Force {
			t.Error("force = false, want true")
		}
		if options.RetryDelay != 0 || options.PollDelay != 5*time.Second || options.SettleDelay != 0 {
			t.Errorf("delays = %s/%s/%s, want 0s/5s/0s",
				options.RetryDelay, options.PollDelay, options.SettleDelay)
		}
		if options.AdmitPolls != 2 {
			t.Errorf("admit polls = %d, want 2", options.AdmitPolls)
		}
		if options.APIVersion != "2026-01-01" {
			t.Errorf("API version = %q, want 2026-01-01", options.APIVersion)
		}
		if options.GateDeps.RepoRoot != "" {
			t.Errorf("gate deps repo root = %q, want empty", options.GateDeps.RepoRoot)
		}
	})

	t.Run("native stack", func(t *testing.T) {
		var capture enqueueCapture
		stubEnqueuePR(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"enqueue-pr", "--native-stack", "42"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0", status)
		}
		if capture.options.Mode != enqueue.ModeNativeStack {
			t.Errorf("mode = %v, want native stack", capture.options.Mode)
		}
		if len(capture.options.PullRequests) != 1 || capture.options.PullRequests[0] != 42 {
			t.Errorf("pull requests = %v, want [42]", capture.options.PullRequests)
		}
	})

	t.Run("context is threaded to the command", func(t *testing.T) {
		type contextKey struct{}
		ctx := context.WithValue(context.Background(), contextKey{}, "marker")
		var capture enqueueCapture
		stubEnqueuePR(t, &capture)
		var stdout, stderr bytes.Buffer
		status := runContext(
			ctx,
			[]string{"enqueue-pr", "42"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0", status)
		}
		if got := capture.ctx.Value(contextKey{}); got != "marker" {
			t.Errorf("context marker = %v, want marker", got)
		}
	})
}

func TestRunEnqueuePrUsageErrors(t *testing.T) {
	cases := map[string]struct {
		args    []string
		message string
	}{
		"no arguments":             {args: []string{}, message: expectedPullRequestNumber},
		"two PRs without stack":    {args: []string{"41", "42"}, message: expectedPullRequestNumber},
		"stack without PRs":        {args: []string{"--stack"}, message: expectedPullRequestNumber},
		"native stack without PRs": {args: []string{"--native-stack"}, message: expectedPullRequestNumber},
		"native stack with two PRs": {
			args:    []string{"--native-stack", "41", "42"},
			message: expectedPullRequestNumber,
		},
		"force without PR":            {args: []string{"--force"}, message: expectedPullRequestNumber},
		"skip review gate without PR": {args: []string{"--skip-review-gate"}, message: expectedPullRequestNumber},
		"not a number": {
			args:    []string{"--stack", "41", "x"},
			message: "expected a pull request number: x",
		},
		"zero":                 {args: []string{"0"}, message: "expected a pull request number: 0"},
		"leading zero":         {args: []string{"042"}, message: "expected a pull request number: 042"},
		"post-positional flag": {args: []string{"42", "--force"}, message: expectedPullRequestNumber},
		"unknown option":       {args: []string{"--bogus"}, message: "expected a pull request number: --bogus"},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			var capture enqueueCapture
			stubEnqueuePR(t, &capture)
			var stdout, stderr bytes.Buffer
			status := run(append([]string{"enqueue-pr"}, testCase.args...), &stdout, &stderr, envMap())
			if status != 2 {
				t.Fatalf("status = %d, want 2", status)
			}
			if capture.called {
				t.Error("enqueue.Run ran on a usage error")
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
			wantFirstLine := "enqueue-pr: " + testCase.message + "\n"
			if !strings.HasPrefix(stderr.String(), wantFirstLine) {
				t.Errorf("stderr = %q, want prefix %q", stderr.String(), wantFirstLine)
			}
			if !strings.Contains(stderr.String(), "Usage:") {
				t.Errorf("stderr = %q, want usage text", stderr.String())
			}
		})
	}
}

func TestParseEnqueuePrArgs(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		parsed  enqueuePrArgs
		outcome prReviewParseOutcome
		message string
	}{
		{
			name:    "help keeps parsed flags",
			args:    []string{"--force", "--help"},
			parsed:  enqueuePrArgs{mode: enqueue.ModeSingle, pullRequests: nil, force: true},
			outcome: prReviewParseHelp,
			message: "",
		},
		{
			name:    "missing PR keeps the stack mode",
			args:    []string{"--stack"},
			parsed:  enqueuePrArgs{mode: enqueue.ModeStack, pullRequests: nil, force: false},
			outcome: prReviewParseError,
			message: expectedPullRequestNumber,
		},
		{
			name:    "invalid PR keeps the stack mode and names the argument",
			args:    []string{"--stack", "x"},
			parsed:  enqueuePrArgs{mode: enqueue.ModeStack, pullRequests: nil, force: false},
			outcome: prReviewParseError,
			message: "expected a pull request number: x",
		},
		{
			name:    "single PR",
			args:    []string{"--force", "42"},
			parsed:  enqueuePrArgs{mode: enqueue.ModeSingle, pullRequests: []int{42}, force: true},
			outcome: prReviewParseOK,
			message: "",
		},
		{
			name: "single skip review gate",
			args: []string{"--skip-review-gate", "42"},
			parsed: enqueuePrArgs{
				mode: enqueue.ModeSingle, pullRequests: []int{42}, skipReviewGate: true,
			},
			outcome: prReviewParseOK,
			message: "",
		},
		{
			name:    "help keeps parsed skip review gate",
			args:    []string{"--skip-review-gate", "--help"},
			parsed:  enqueuePrArgs{mode: enqueue.ModeSingle, pullRequests: nil, skipReviewGate: true},
			outcome: prReviewParseHelp,
			message: "",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			parsed, outcome, message := parseEnqueuePrArgs(testCase.args)
			if parsed.mode != testCase.parsed.mode || parsed.force != testCase.parsed.force ||
				parsed.skipReviewGate != testCase.parsed.skipReviewGate ||
				len(parsed.pullRequests) != len(testCase.parsed.pullRequests) {
				t.Fatalf("parsed = %+v, want %+v", parsed, testCase.parsed)
			}
			for index := range testCase.parsed.pullRequests {
				if parsed.pullRequests[index] != testCase.parsed.pullRequests[index] {
					t.Errorf("pullRequests = %v, want %v", parsed.pullRequests, testCase.parsed.pullRequests)
				}
			}
			if outcome != testCase.outcome || message != testCase.message {
				t.Errorf("outcome/message = %v/%q, want %v/%q",
					outcome, message, testCase.outcome, testCase.message)
			}
		})
	}
}

func TestEnqueueIntervalFromEnvironment(t *testing.T) {
	t.Run("unset uses the fallback", func(t *testing.T) {
		var stderr bytes.Buffer
		value, ok := enqueueIntervalFromEnvironment(
			envMap(),
			"ENQUEUE_PR_POLL_SECONDS",
			5*time.Second,
			&stderr,
		)
		if !ok || value != 5*time.Second {
			t.Errorf("value/ok = %s/%v, want 5s/true", value, ok)
		}
		if stderr.Len() != 0 {
			t.Errorf("stderr = %q, want empty", stderr.String())
		}
	})

	t.Run("valid seconds parse", func(t *testing.T) {
		var stderr bytes.Buffer
		value, ok := enqueueIntervalFromEnvironment(
			envValues(map[string]string{"ENQUEUE_PR_POLL_SECONDS": "08"}),
			"ENQUEUE_PR_POLL_SECONDS",
			5*time.Second,
			&stderr,
		)
		if !ok || value != 8*time.Second {
			t.Errorf("value/ok = %s/%v, want 8s/true", value, ok)
		}
		if stderr.Len() != 0 {
			t.Errorf("stderr = %q, want empty", stderr.String())
		}
	})

	t.Run("invalid value returns zero and reports the error", func(t *testing.T) {
		var stderr bytes.Buffer
		value, ok := enqueueIntervalFromEnvironment(
			envValues(map[string]string{"ENQUEUE_PR_POLL_SECONDS": "bad"}),
			"ENQUEUE_PR_POLL_SECONDS",
			5*time.Second,
			&stderr,
		)
		if value != 0 || ok {
			t.Errorf("value/ok = %s/%v, want 0s/false", value, ok)
		}
		want := "enqueue-pr: ENQUEUE_PR_POLL_SECONDS must be a whole number of seconds: bad\n"
		if stderr.String() != want {
			t.Errorf("stderr = %q, want %q", stderr.String(), want)
		}
	})
}

func TestRunEnqueuePrAdmitPollsAcceptsCountsAboveTheTimeoutCeiling(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("value exceeds a 32-bit int")
	}
	const value = "9223372037"
	var capture enqueueCapture
	stubEnqueuePR(t, &capture)
	var stdout, stderr bytes.Buffer
	status := run(
		[]string{"enqueue-pr", "42"},
		&stdout,
		&stderr,
		envValues(map[string]string{"ENQUEUE_PR_ADMIT_POLLS": value}),
	)
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr = %q", status, stderr.String())
	}
	if !capture.called {
		t.Fatal("enqueue.Run was not called")
	}
	if capture.options.AdmitPolls != 9223372037 {
		t.Errorf("admit polls = %d, want %d", capture.options.AdmitPolls, 9223372037)
	}
}

func TestRunEnqueuePrEnvErrors(t *testing.T) {
	secondsCases := []struct{ name, value string }{
		{name: "ENQUEUE_PR_RETRY_SECONDS", value: "abc"},
		{name: "ENQUEUE_PR_POLL_SECONDS", value: "-1"},
		{name: "ENQUEUE_PR_SETTLE_SECONDS", value: "1.5"},
	}
	for _, testCase := range secondsCases {
		t.Run(testCase.name, func(t *testing.T) {
			var capture enqueueCapture
			stubEnqueuePR(t, &capture)
			var stdout, stderr bytes.Buffer
			status := run(
				[]string{"enqueue-pr", "42"},
				&stdout,
				&stderr,
				envValues(map[string]string{testCase.name: testCase.value}),
			)
			if status != 2 {
				t.Fatalf("status = %d, want 2", status)
			}
			if capture.called {
				t.Error("enqueue.Run ran on an invalid environment value")
			}
			want := "enqueue-pr: " + testCase.name + " must be a whole number of seconds: " + testCase.value + "\n"
			if stderr.String() != want {
				t.Errorf("stderr = %q, want %q", stderr.String(), want)
			}
		})
	}
	for _, value := range []string{"0", "08", "abc", "-1", strings.Repeat("9", 100)} {
		t.Run("ENQUEUE_PR_ADMIT_POLLS="+value, func(t *testing.T) {
			var capture enqueueCapture
			stubEnqueuePR(t, &capture)
			var stdout, stderr bytes.Buffer
			status := run(
				[]string{"enqueue-pr", "42"},
				&stdout,
				&stderr,
				envValues(map[string]string{"ENQUEUE_PR_ADMIT_POLLS": value}),
			)
			if status != 2 {
				t.Fatalf("status = %d, want 2", status)
			}
			if capture.called {
				t.Error("enqueue.Run ran on an invalid environment value")
			}
			want := "enqueue-pr: ENQUEUE_PR_ADMIT_POLLS must be a positive whole number: " + value + "\n"
			if stderr.String() != want {
				t.Errorf("stderr = %q, want %q", stderr.String(), want)
			}
		})
	}
}
