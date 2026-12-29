package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/prreview"
)

type gateCapture struct {
	options prreview.GateOptions
	deps    prreview.Deps
	called  bool
	status  int
}

func stubGate(t *testing.T, capture *gateCapture) {
	t.Helper()
	stub(t, &prReviewGate, func(
		_ context.Context,
		options prreview.GateOptions,
		deps prreview.Deps,
		stdout, stderr io.Writer,
	) int {
		capture.called = true
		capture.options = options
		capture.deps = deps
		_, _ = io.WriteString(stdout, "gate-out\n")
		_, _ = io.WriteString(stderr, "gate-err\n")
		return capture.status
	})
}

func TestParsePrReviewGateArgs(t *testing.T) {
	head := strings.Repeat("a", 40)
	upperHead := strings.ToUpper(head)
	cases := []struct {
		name        string
		args        []string
		want        prreview.GateOptions
		wantOutcome prReviewParseOutcome
		wantMessage string
	}{
		{
			"short help",
			[]string{"-h"},
			prreview.GateOptions{},
			prReviewParseHelp,
			"",
		},
		{
			"long help",
			[]string{"--help"},
			prreview.GateOptions{},
			prReviewParseHelp,
			"",
		},
		{
			"pull request only",
			[]string{"42"},
			prreview.GateOptions{PullRequest: 42},
			prReviewParseOK,
			"",
		},
		{
			"pull request with head",
			[]string{"42", head},
			prreview.GateOptions{PullRequest: 42, ExpectedHead: head},
			prReviewParseOK,
			"",
		},
		{
			"no arguments",
			nil,
			prreview.GateOptions{},
			prReviewParseError,
			"expected <PR> [<EXPECTED_HEAD>]",
		},
		{
			"too many arguments",
			[]string{"42", head, "extra"},
			prreview.GateOptions{},
			prReviewParseError,
			"expected <PR> [<EXPECTED_HEAD>]",
		},
		{
			"bad pull request",
			[]string{"zero"},
			prreview.GateOptions{},
			prReviewParseError,
			"expected a pull request number: zero",
		},
		{
			"bad head",
			[]string{"42", "abc"},
			prreview.GateOptions{},
			prReviewParseError,
			"expected a full 40-character lowercase commit: abc",
		},
		{
			"uppercase head",
			[]string{"42", upperHead},
			prreview.GateOptions{},
			prReviewParseError,
			"expected a full 40-character lowercase commit: " + upperHead,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got, outcome, message := parsePrReviewGateArgs(testCase.args)
			if got != testCase.want ||
				outcome != testCase.wantOutcome ||
				message != testCase.wantMessage {
				t.Fatalf(
					"parsePrReviewGateArgs(%v) = (%+v, %d, %q), want (%+v, %d, %q)",
					testCase.args, got, outcome, message,
					testCase.want, testCase.wantOutcome, testCase.wantMessage,
				)
			}
		})
	}
}

func TestIsGateExpectedHead(t *testing.T) {
	for _, value := range []string{
		strings.Repeat("0", 40),
		strings.Repeat("9", 40),
		strings.Repeat("a", 40),
		strings.Repeat("f", 40),
		"0123456789abcdef0123456789abcdef01234567",
	} {
		if !isGateExpectedHead(value) {
			t.Errorf("isGateExpectedHead(%q) = false, want true", value)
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
		strings.Repeat("!", 40),
		strings.Repeat("/", 40),
		strings.Repeat("a", 39) + "g",
		strings.Repeat("a", 19) + ":" + strings.Repeat("a", 20),
	} {
		if isGateExpectedHead(value) {
			t.Errorf("isGateExpectedHead(%q) = true, want false", value)
		}
	}
}

func TestRunPrReviewGateHelp(t *testing.T) {
	for _, arg := range []string{"-h", "--help"} {
		var capture gateCapture
		stubGate(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run([]string{"pr-review-gate", arg}, &stdout, &stderr, envMap())
		if status != 0 {
			t.Fatalf("%s status = %d, want 0", arg, status)
		}
		if capture.called {
			t.Errorf("%s ran the gate instead of printing help", arg)
		}
		for _, want := range []string{
			"devtool pr-review-gate",
			"Usage:",
			"devtool pr-review-gate <PR> [<EXPECTED_HEAD>]",
			"review-gate: PR #",
			"warning: codecov/patch",
			"writes nothing to GitHub",
			"does not change the working tree",
			"preflight, not a merge-queue guarantee",
			"DEVTOOL_REPO_ROOT",
			"Exit status",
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

func TestRunPrReviewGateOptions(t *testing.T) {
	t.Run("passes options, repo root, writers, and status", func(t *testing.T) {
		var capture gateCapture
		capture.status = 1
		stubGate(t, &capture)
		head := strings.Repeat("a", 40)
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"pr-review-gate", "42", head},
			&stdout,
			&stderr,
			envValues(map[string]string{"DEVTOOL_REPO_ROOT": "/trusted/checkout"}),
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !capture.called {
			t.Fatal("prreview.Gate was not called")
		}
		if capture.options.PullRequest != 42 || capture.options.ExpectedHead != head {
			t.Errorf("options = %+v", capture.options)
		}
		if capture.deps.RepoRoot != "/trusted/checkout" {
			t.Errorf("deps.RepoRoot = %q, want /trusted/checkout", capture.deps.RepoRoot)
		}
		if capture.deps.GH == nil || capture.deps.Git == nil || capture.deps.Clock == nil ||
			capture.deps.Sleeper == nil {
			t.Errorf("deps = %+v, want production defaults", capture.deps)
		}
		if stdout.String() != "gate-out\n" || stderr.String() != "gate-err\n" {
			t.Errorf("stdout/stderr = %q/%q", stdout.String(), stderr.String())
		}
	})

	t.Run("one-argument form has no expected head", func(t *testing.T) {
		var capture gateCapture
		stubGate(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run([]string{"pr-review-gate", "7"}, &stdout, &stderr, envMap())
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr %s", status, stderr.String())
		}
		if capture.options.PullRequest != 7 || capture.options.ExpectedHead != "" {
			t.Errorf("options = %+v", capture.options)
		}
		if capture.deps.RepoRoot != "" {
			t.Errorf("deps.RepoRoot = %q, want empty when DEVTOOL_REPO_ROOT is unset", capture.deps.RepoRoot)
		}
	})
}

func TestRunPrReviewGateUsageErrors(t *testing.T) {
	head := strings.Repeat("a", 40)
	cases := map[string][]string{
		"no arguments":     {},
		"bad number":       {"zero"},
		"zero number":      {"0"},
		"empty head":       {"42", ""},
		"short head":       {"42", "abc123"},
		"uppercase head":   {"42", strings.ToUpper(head)},
		"third argument":   {"42", head, "extra"},
		"help with extra":  {"--help", "extra"},
		"number then help": {"42", "--help"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			var capture gateCapture
			stubGate(t, &capture)
			var stdout, stderr bytes.Buffer
			status := run(append([]string{"pr-review-gate"}, args...), &stdout, &stderr, envMap())
			if status != 2 {
				t.Fatalf("status = %d, want 2", status)
			}
			if capture.called {
				t.Error("prreview.Gate ran on a usage error")
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
			if !strings.Contains(stderr.String(), "Usage:") {
				t.Errorf("stderr = %q, want usage", stderr.String())
			}
			if !strings.HasPrefix(stderr.String(), "pr-review-gate: ") {
				t.Errorf("stderr = %q, want prefixed message", stderr.String())
			}
		})
	}
}
