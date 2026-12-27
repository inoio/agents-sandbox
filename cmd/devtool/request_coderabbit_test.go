package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/coderabbit"
)

type requestCoderabbitCapture struct {
	options coderabbit.RequestOptions
	deps    coderabbit.Deps
	called  bool
	status  int
}

func stubRequestCoderabbit(t *testing.T, capture *requestCoderabbitCapture) {
	t.Helper()
	stub(t, &coderabbitRequest, func(
		_ context.Context,
		options coderabbit.RequestOptions,
		deps coderabbit.Deps,
		stdout, stderr io.Writer,
	) int {
		capture.called = true
		capture.options = options
		capture.deps = deps
		_, _ = io.WriteString(stdout, "request-out\n")
		_, _ = io.WriteString(stderr, "request-err\n")
		return capture.status
	})
}

func TestParseRequestCoderabbitArgs(t *testing.T) {
	zero := coderabbit.RequestOptions{}
	cases := []struct {
		name        string
		args        []string
		want        coderabbit.RequestOptions
		wantOutcome prReviewParseOutcome
		wantMessage string
	}{
		{
			"short help",
			[]string{"-h"},
			zero,
			prReviewParseHelp,
			"",
		},
		{
			"long help",
			[]string{"--help"},
			zero,
			prReviewParseHelp,
			"",
		},
		{
			"help keeps earlier options",
			[]string{"--comment", "--help"},
			coderabbit.RequestOptions{Comment: true},
			prReviewParseHelp,
			"",
		},
		{
			"pull request",
			[]string{"42"},
			coderabbit.RequestOptions{PullRequest: 42},
			prReviewParseOK,
			"",
		},
		{
			"pull request with comment",
			[]string{"42", "--comment"},
			coderabbit.RequestOptions{PullRequest: 42, Comment: true},
			prReviewParseOK,
			"",
		},
		{
			"no arguments",
			nil,
			zero,
			prReviewParseError,
			"expected a pull request number",
		},
		{
			"comment without pull request",
			[]string{"--comment"},
			coderabbit.RequestOptions{Comment: true},
			prReviewParseError,
			"expected a pull request number",
		},
		{
			"empty argument",
			[]string{""},
			zero,
			prReviewParseError,
			"expected a pull request number",
		},
		{
			"non-numeric pull request",
			[]string{"zero"},
			zero,
			prReviewParseError,
			"expected a pull request number: zero",
		},
		{
			"non-numeric pull request after comment",
			[]string{"--comment", "zero"},
			coderabbit.RequestOptions{Comment: true},
			prReviewParseError,
			"expected a pull request number: zero",
		},
		{
			"unknown option",
			[]string{"42", "--label"},
			zero,
			prReviewParseError,
			"unknown option --label",
		},
		{
			"unknown option before pull request",
			[]string{"--label"},
			zero,
			prReviewParseError,
			"unknown option --label",
		},
		{
			"unknown option after comment",
			[]string{"--comment", "--label"},
			coderabbit.RequestOptions{Comment: true},
			prReviewParseError,
			"unknown option --label",
		},
		{
			"single dash option",
			[]string{"-"},
			zero,
			prReviewParseError,
			"unknown option -",
		},
		{
			"single dash with letter",
			[]string{"-x"},
			zero,
			prReviewParseError,
			"unknown option -x",
		},
		{
			"extra argument",
			[]string{"42", "extra"},
			zero,
			prReviewParseError,
			"unexpected argument extra",
		},
		{
			"extra argument after comment",
			[]string{"--comment", "42", "extra"},
			coderabbit.RequestOptions{Comment: true},
			prReviewParseError,
			"unexpected argument extra",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got, outcome, message := parseRequestCoderabbitArgs(testCase.args)
			if got != testCase.want ||
				outcome != testCase.wantOutcome ||
				message != testCase.wantMessage {
				t.Fatalf(
					"parseRequestCoderabbitArgs(%v) = (%+v, %d, %q), want (%+v, %d, %q)",
					testCase.args, got, outcome, message,
					testCase.want, testCase.wantOutcome, testCase.wantMessage,
				)
			}
		})
	}
}

func TestRunRequestCoderabbit(t *testing.T) {
	t.Run("help", func(t *testing.T) {
		for _, arg := range []string{"-h", "--help"} {
			var capture requestCoderabbitCapture
			stubRequestCoderabbit(t, &capture)
			var stdout, stderr bytes.Buffer
			status := run([]string{"request-coderabbit", arg}, &stdout, &stderr, envMap())
			if status != 0 {
				t.Fatalf("%s status = %d, want 0", arg, status)
			}
			if capture.called {
				t.Errorf("%s ran the command instead of printing help", arg)
			}
			for _, want := range []string{
				"devtool request-coderabbit",
				"Usage:",
				"devtool request-coderabbit <PR_NUMBER> [--comment]",
				"--comment",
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
	})

	t.Run("passes options and propagates status and writers", func(t *testing.T) {
		var capture requestCoderabbitCapture
		capture.status = 4
		stubRequestCoderabbit(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"request-coderabbit", "42", "--comment"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 4 {
			t.Fatalf("status = %d, want 4", status)
		}
		if !capture.called {
			t.Fatal("coderabbit.Request was not called")
		}
		want := coderabbit.RequestOptions{PullRequest: 42, Comment: true}
		if capture.options != want {
			t.Errorf("options = %+v, want %+v", capture.options, want)
		}
		if capture.deps.GH == nil || capture.deps.Clock == nil {
			t.Errorf("deps = %+v, want default gh and clock", capture.deps)
		}
		if stdout.String() != "request-out\n" || stderr.String() != "request-err\n" {
			t.Errorf("stdout/stderr = %q/%q", stdout.String(), stderr.String())
		}
	})

	t.Run("usage errors", func(t *testing.T) {
		cases := map[string]struct {
			args    []string
			message string
		}{
			"no arguments":   {args: []string{}, message: expectedPullRequestNumber},
			"non-numeric PR": {args: []string{"zero"}, message: "expected a pull request number: zero"},
			"unknown option": {args: []string{"42", "--label"}, message: "unknown option --label"},
			"extra argument": {args: []string{"42", "extra"}, message: "unexpected argument extra"},
		}
		for name, testCase := range cases {
			t.Run(name, func(t *testing.T) {
				var capture requestCoderabbitCapture
				stubRequestCoderabbit(t, &capture)
				var stdout, stderr bytes.Buffer
				status := run(append([]string{"request-coderabbit"}, testCase.args...), &stdout, &stderr, envMap())
				if status != 2 {
					t.Fatalf("status = %d, want 2", status)
				}
				if capture.called {
					t.Error("coderabbit.Request ran on a usage error")
				}
				if stdout.Len() != 0 {
					t.Errorf("stdout = %q, want empty", stdout.String())
				}
				wantFirstLine := "request-coderabbit: " + testCase.message + "\n"
				if !strings.HasPrefix(stderr.String(), wantFirstLine) ||
					!strings.Contains(stderr.String(), "Usage:") {
					t.Errorf("stderr = %q, want prefix %q and usage", stderr.String(), wantFirstLine)
				}
			})
		}
	})
}

func TestParseRequestCoderabbitArgs(t *testing.T) {
	t.Run("keeps parsed flags on a missing PR", func(t *testing.T) {
		options, outcome, message := parseRequestCoderabbitArgs([]string{"--comment"})
		want := coderabbit.RequestOptions{PullRequest: 0, Comment: true}
		if options != want {
			t.Errorf("options = %+v, want %+v", options, want)
		}
		if outcome != prReviewParseError || message != expectedPullRequestNumber {
			t.Errorf("outcome/message = %v/%q, want error/%q", outcome, message, expectedPullRequestNumber)
		}
	})

	t.Run("parses the PR and comment flag", func(t *testing.T) {
		options, outcome, message := parseRequestCoderabbitArgs([]string{"42", "--comment"})
		want := coderabbit.RequestOptions{PullRequest: 42, Comment: true}
		if options != want {
			t.Errorf("options = %+v, want %+v", options, want)
		}
		if outcome != prReviewParseOK || message != "" {
			t.Errorf("outcome/message = %v/%q, want OK/empty", outcome, message)
		}
	})
}
