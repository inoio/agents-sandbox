package main

import (
	"bytes"
	"context"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/prreview"
)

type stateCapture struct {
	options prreview.StateOptions
	deps    prreview.Deps
	called  bool
	status  int
}

func stubState(t *testing.T, capture *stateCapture) {
	t.Helper()
	stub(t, &prReviewState, func(
		_ context.Context,
		options prreview.StateOptions,
		deps prreview.Deps,
		stdout, stderr io.Writer,
	) int {
		capture.called = true
		capture.options = options
		capture.deps = deps
		_, _ = io.WriteString(stdout, "state-out\n")
		_, _ = io.WriteString(stderr, "state-err\n")
		return capture.status
	})
}

func TestParsePrReviewStateArgs(t *testing.T) {
	cases := []struct {
		name        string
		args        []string
		want        prreview.StateOptions
		wantOutcome prReviewParseOutcome
		wantMessage string
	}{
		{
			"short help",
			[]string{"-h"},
			prreview.StateOptions{},
			prReviewParseHelp,
			"",
		},
		{
			"long help",
			[]string{"--help"},
			prreview.StateOptions{},
			prReviewParseHelp,
			"",
		},
		{
			"help keeps earlier options",
			[]string{"--attention", "--help"},
			prreview.StateOptions{Attention: true},
			prReviewParseHelp,
			"",
		},
		{
			"named pull requests",
			[]string{"12", "34", "--attention", "--no-gate"},
			prreview.StateOptions{
				Attention: true, NoGate: true, PullRequests: []int{12, 34},
			},
			prReviewParseOK,
			"",
		},
		{
			"search keeps following options",
			[]string{"--search", "label:bug", "--attention"},
			prreview.StateOptions{Attention: true, Search: "label:bug"},
			prReviewParseOK,
			"",
		},
		{
			"mine",
			[]string{"--mine"},
			prreview.StateOptions{Mine: true},
			prReviewParseOK,
			"",
		},
		{
			"no arguments",
			nil,
			prreview.StateOptions{},
			prReviewParseError,
			"expected a pull request number or a discovery flag",
		},
		{
			"bad number",
			[]string{"zero"},
			prreview.StateOptions{},
			prReviewParseError,
			"expected a pull request number or a discovery flag, got: zero",
		},
		{
			"unknown option",
			[]string{"--bogus"},
			prreview.StateOptions{},
			prReviewParseError,
			"expected a pull request number or a discovery flag, got: --bogus",
		},
		{
			"duplicate no-gate",
			[]string{"--no-gate", "--no-gate"},
			prreview.StateOptions{NoGate: true},
			prReviewParseError,
			"--no-gate given more than once",
		},
		{
			"duplicate mine",
			[]string{"--mine", "--mine"},
			prreview.StateOptions{Mine: true},
			prReviewParseError,
			"--mine given more than once",
		},
		{
			"duplicate search",
			[]string{"--search", "a", "--search", "b"},
			prreview.StateOptions{Search: "a"},
			prReviewParseError,
			"--search given more than once",
		},
		{
			"search missing query",
			[]string{"--search"},
			prreview.StateOptions{},
			prReviewParseError,
			"--search needs a query",
		},
		{
			"search empty query",
			[]string{"--search", ""},
			prreview.StateOptions{},
			prReviewParseError,
			"--search needs a query",
		},
		{
			"search flag as query",
			[]string{"--search", "--attention"},
			prreview.StateOptions{},
			prReviewParseError,
			"--search needs a query",
		},
		{
			"mine and search",
			[]string{"--mine", "--search", "label:bug"},
			prreview.StateOptions{Mine: true, Search: "label:bug"},
			prReviewParseError,
			"--mine and --search are mutually exclusive",
		},
		{
			"numbers with mine",
			[]string{"42", "--mine"},
			prreview.StateOptions{Mine: true, PullRequests: []int{42}},
			prReviewParseError,
			"pull request numbers are not allowed with --mine or --search",
		},
		{
			"numbers with search",
			[]string{"42", "--search", "label:bug"},
			prreview.StateOptions{Search: "label:bug", PullRequests: []int{42}},
			prReviewParseError,
			"pull request numbers are not allowed with --mine or --search",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got, outcome, message := parsePrReviewStateArgs(testCase.args)
			if !reflect.DeepEqual(got, testCase.want) ||
				outcome != testCase.wantOutcome ||
				message != testCase.wantMessage {
				t.Fatalf(
					"parsePrReviewStateArgs(%v) = (%+v, %d, %q), want (%+v, %d, %q)",
					testCase.args, got, outcome, message,
					testCase.want, testCase.wantOutcome, testCase.wantMessage,
				)
			}
		})
	}
}

func TestRunPrReviewState(t *testing.T) {
	t.Run("help", func(t *testing.T) {
		for _, arg := range []string{"-h", "--help"} {
			var stdout, stderr bytes.Buffer
			status := run([]string{"pr-review-state", arg}, &stdout, &stderr, envMap())
			if status != 0 {
				t.Fatalf("%s status = %d, want 0", arg, status)
			}
			for _, want := range []string{
				"devtool pr-review-state", "Usage:", "--attention", "--no-gate", "--mine", "--search", "Exit status",
			} {
				if !strings.Contains(stdout.String(), want) {
					t.Errorf("stdout = %q, want %q", stdout.String(), want)
				}
			}
			if strings.Contains(stdout.String(), "or the gate errors") {
				t.Errorf("stdout = %q, must not claim the gate error changes the exit status", stdout.String())
			}
			if stderr.Len() != 0 {
				t.Errorf("stderr = %q, want empty", stderr.String())
			}
		}
	})

	t.Run("named PRs pass options and propagate status and writers", func(t *testing.T) {
		var capture stateCapture
		capture.status = 4
		stubState(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"pr-review-state", "12", "34", "--attention", "--no-gate"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 4 {
			t.Fatalf("status = %d, want 4", status)
		}
		if !capture.called {
			t.Fatal("prreview.State was not called")
		}
		want := prreview.StateOptions{
			Attention: true, NoGate: true, Mine: false, Search: "", PullRequests: []int{12, 34},
		}
		if capture.options.Attention != want.Attention || capture.options.NoGate != want.NoGate ||
			capture.options.Mine != want.Mine || capture.options.Search != want.Search ||
			len(capture.options.PullRequests) != 2 ||
			capture.options.PullRequests[0] != 12 || capture.options.PullRequests[1] != 34 {
			t.Errorf("options = %+v, want %+v", capture.options, want)
		}
		if stdout.String() != "state-out\n" {
			t.Errorf("stdout = %q", stdout.String())
		}
		if stderr.String() != "state-err\n" {
			t.Errorf("stderr = %q", stderr.String())
		}
	})

	t.Run("passes repo root from injected environment", func(t *testing.T) {
		var capture stateCapture
		stubState(t, &capture)
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"pr-review-state", "42"},
			&stdout,
			&stderr,
			envValues(map[string]string{"DEVTOOL_REPO_ROOT": "/trusted/checkout"}),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr %s", status, stderr.String())
		}
		if capture.deps.RepoRoot != "/trusted/checkout" {
			t.Errorf("deps.RepoRoot = %q, want /trusted/checkout", capture.deps.RepoRoot)
		}
	})

	t.Run("discovery options", func(t *testing.T) {
		cases := []struct {
			name string
			args []string
			want prreview.StateOptions
		}{
			{
				"mine",
				[]string{"--mine", "--attention"},
				prreview.StateOptions{Attention: true, NoGate: false, Mine: true, Search: "", PullRequests: nil},
			},
			{
				"search",
				[]string{"--search", "label:bug"},
				prreview.StateOptions{
					Attention:    false,
					NoGate:       false,
					Mine:         false,
					Search:       "label:bug",
					PullRequests: nil,
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var capture stateCapture
				stubState(t, &capture)
				var stdout, stderr bytes.Buffer
				status := run(append([]string{"pr-review-state"}, tc.args...), &stdout, &stderr, envMap())
				if status != 0 {
					t.Fatalf("status = %d, want 0; stderr %s", status, stderr.String())
				}
				if capture.options.Attention != tc.want.Attention ||
					capture.options.NoGate != tc.want.NoGate ||
					capture.options.Mine != tc.want.Mine ||
					capture.options.Search != tc.want.Search ||
					len(capture.options.PullRequests) != 0 {
					t.Errorf("options = %+v, want %+v", capture.options, tc.want)
				}
			})
		}
	})
}

func TestRunPrReviewStateUsageErrors(t *testing.T) {
	cases := map[string][]string{
		"no arguments":         {},
		"bad number":           {"zero"},
		"unknown option":       {"--bogus"},
		"duplicate no-gate":    {"42", "--no-gate", "--no-gate"},
		"duplicate mine":       {"--mine", "--mine"},
		"duplicate search":     {"--search", "a", "--search", "b"},
		"search missing query": {"--search"},
		"search empty query":   {"--search", ""},
		"search flag as query": {"--search", "--attention"},
		"mine and search":      {"--mine", "--search", "label:bug"},
		"numbers with mine":    {"42", "--mine"},
		"numbers with search":  {"42", "--search", "label:bug"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			var capture stateCapture
			stubState(t, &capture)
			var stdout, stderr bytes.Buffer
			status := run(append([]string{"pr-review-state"}, args...), &stdout, &stderr, envMap())
			if status != 2 {
				t.Fatalf("status = %d, want 2", status)
			}
			if capture.called {
				t.Error("prreview.State ran on a usage error")
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
			if !strings.Contains(stderr.String(), "Usage:") {
				t.Errorf("stderr = %q, want usage", stderr.String())
			}
			if name != "no arguments" && !strings.HasPrefix(stderr.String(), "pr-review-state: ") {
				t.Errorf("stderr = %q, want prefixed message", stderr.String())
			}
		})
	}
}
