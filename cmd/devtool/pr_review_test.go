package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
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

type recordCapture struct {
	options prreview.RecordOptions
	called  bool
	status  int
}

func stubRecord(t *testing.T, capture *recordCapture) {
	t.Helper()
	stub(t, &prReviewRecord, func(
		_ context.Context,
		options prreview.RecordOptions,
		_ prreview.Deps,
		stdout, stderr io.Writer,
	) int {
		capture.called = true
		capture.options = options
		_, _ = io.WriteString(stdout, "record-out\n")
		_, _ = io.WriteString(stderr, "record-err\n")
		return capture.status
	})
}

func TestRunPrReviewRecord(t *testing.T) {
	t.Run("help", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		status := run([]string{"pr-review-record", "--help"}, &stdout, &stderr, envMap())
		if status != 0 {
			t.Fatalf("status = %d, want 0", status)
		}
		for _, want := range []string{"devtool pr-review-record", "Usage:", "--body-file", "Exit status"} {
			if !strings.Contains(stdout.String(), want) {
				t.Errorf("stdout = %q, want %q", stdout.String(), want)
			}
		}
		if stderr.Len() != 0 {
			t.Errorf("stderr = %q, want empty", stderr.String())
		}
	})

	t.Run("passes options and propagates status and writers", func(t *testing.T) {
		var capture recordCapture
		capture.status = 5
		stubRecord(t, &capture)
		bodyPath := filepath.Join(t.TempDir(), "body.md")
		sha := strings.Repeat("a", 40)
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"pr-review-record", "42", "delegated", sha, "--body-file", bodyPath},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 5 {
			t.Fatalf("status = %d, want 5", status)
		}
		if !capture.called {
			t.Fatal("prreview.Record was not called")
		}
		want := prreview.RecordOptions{PullRequest: 42, Source: "delegated", SHA: sha, BodyFile: bodyPath}
		if capture.options != want {
			t.Errorf("options = %+v, want %+v", capture.options, want)
		}
		if stdout.String() != "record-out\n" || stderr.String() != "record-err\n" {
			t.Errorf("stdout/stderr = %q/%q", stdout.String(), stderr.String())
		}
	})

	t.Run("usage errors", func(t *testing.T) {
		bodyPath := filepath.Join(t.TempDir(), "body.md")
		sha := strings.Repeat("a", 40)
		cases := map[string][]string{
			"no arguments":        {},
			"too few arguments":   {"42", "delegated"},
			"missing body flag":   {"42", "delegated", sha},
			"body flag no value":  {"42", "delegated", sha, "--body-file"},
			"unexpected argument": {"42", "delegated", sha, "--body-file", bodyPath, "extra"},
			"bad PR number":       {"zero", "delegated", sha, "--body-file", bodyPath},
		}
		for name, args := range cases {
			t.Run(name, func(t *testing.T) {
				var capture recordCapture
				stubRecord(t, &capture)
				var stdout, stderr bytes.Buffer
				status := run(append([]string{"pr-review-record"}, args...), &stdout, &stderr, envMap())
				if status != 2 {
					t.Fatalf("status = %d, want 2", status)
				}
				if capture.called {
					t.Error("prreview.Record ran on a usage error")
				}
				if !strings.HasPrefix(stderr.String(), "pr-review-record: ") {
					t.Errorf("stderr = %q, want prefixed usage error", stderr.String())
				}
			})
		}
	})
}

type resolveCapture struct {
	options prreview.ResolveOptions
	called  bool
	status  int
}

func stubResolve(t *testing.T, capture *resolveCapture) {
	t.Helper()
	stub(t, &prReviewResolve, func(
		_ context.Context,
		options prreview.ResolveOptions,
		_ prreview.Deps,
		stdout, stderr io.Writer,
	) int {
		capture.called = true
		capture.options = options
		_, _ = io.WriteString(stdout, "resolve-out\n")
		_, _ = io.WriteString(stderr, "resolve-err\n")
		return capture.status
	})
}

func TestRunPrReviewResolve(t *testing.T) {
	t.Run("help", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		status := run([]string{"pr-review-resolve", "-h"}, &stdout, &stderr, envMap())
		if status != 0 {
			t.Fatalf("status = %d, want 0", status)
		}
		for _, want := range []string{
			"devtool pr-review-resolve", "Usage:", "--reply", "--reply-file", "--print-fixing-commit", "Exit status",
		} {
			if !strings.Contains(stdout.String(), want) {
				t.Errorf("stdout = %q, want %q", stdout.String(), want)
			}
		}
		if stderr.Len() != 0 {
			t.Errorf("stderr = %q, want empty", stderr.String())
		}
	})

	t.Run("reply, reply-file, and print modes pass options", func(t *testing.T) {
		replyFile := filepath.Join(t.TempDir(), "reply.md")
		if err := os.WriteFile(replyFile, []byte("File reply\n\nsecond paragraph\n"), 0o600); err != nil {
			t.Fatalf("write reply file: %v", err)
		}
		cases := []struct {
			name string
			args []string
			want prreview.ResolveOptions
		}{
			{
				"reply",
				[]string{"42", "PRRT_abc", "--reply", "Fixed."},
				prreview.ResolveOptions{
					PullRequest:       42,
					ThreadID:          "PRRT_abc",
					Reply:             "Fixed.",
					PrintFixingCommit: false,
				},
			},
			{
				"reply file",
				[]string{"42", "PRRT_abc", "--reply-file", replyFile},
				prreview.ResolveOptions{
					PullRequest: 42, ThreadID: "PRRT_abc", Reply: "File reply\n\nsecond paragraph\n",
					PrintFixingCommit: false,
				},
			},
			{
				"print fixing commit",
				[]string{"42", "PRRT_abc", "--print-fixing-commit"},
				prreview.ResolveOptions{PullRequest: 42, ThreadID: "PRRT_abc", Reply: "", PrintFixingCommit: true},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var capture resolveCapture
				capture.status = 3
				stubResolve(t, &capture)
				var stdout, stderr bytes.Buffer
				status := run(append([]string{"pr-review-resolve"}, tc.args...), &stdout, &stderr, envMap())
				if status != 3 {
					t.Fatalf("status = %d, want 3", status)
				}
				if !capture.called {
					t.Fatal("prreview.Resolve was not called")
				}
				if capture.options != tc.want {
					t.Errorf("options = %+v, want %+v", capture.options, tc.want)
				}
				if stdout.String() != "resolve-out\n" || stderr.String() != "resolve-err\n" {
					t.Errorf("stdout/stderr = %q/%q", stdout.String(), stderr.String())
				}
			})
		}
	})

	t.Run("usage errors", func(t *testing.T) {
		tempDir := t.TempDir()
		emptyFile := filepath.Join(tempDir, "empty.md")
		if err := os.WriteFile(emptyFile, nil, 0o600); err != nil {
			t.Fatalf("write empty reply file: %v", err)
		}
		replyFile := filepath.Join(tempDir, "reply.md")
		if err := os.WriteFile(replyFile, []byte("Fixed.\n"), 0o600); err != nil {
			t.Fatalf("write reply file: %v", err)
		}
		cases := map[string][]string{
			"no arguments":       {},
			"only PR":            {"42"},
			"missing reply flag": {"42", "PRRT_abc"},
			"bad PR number":      {"zero", "PRRT_abc", "--reply", "Fixed."},
			"empty thread id":    {"42", "", "--reply", "Fixed."},
			"reply missing text": {"42", "PRRT_abc", "--reply"},
			"reply-file no path": {"42", "PRRT_abc", "--reply-file"},
			"reply-file missing": {"42", "PRRT_abc", "--reply-file", filepath.Join(tempDir, "absent.md")},
			"reply-file empty":   {"42", "PRRT_abc", "--reply-file", emptyFile},
			"unknown option":     {"42", "PRRT_abc", "--bogus"},
			"both reply forms":   {"42", "PRRT_abc", "--reply", "Fixed.", "--reply-file", replyFile},
			"extra argument":     {"42", "PRRT_abc", "--print-fixing-commit", "extra"},
		}
		for name, args := range cases {
			t.Run(name, func(t *testing.T) {
				var capture resolveCapture
				stubResolve(t, &capture)
				var stdout, stderr bytes.Buffer
				status := run(append([]string{"pr-review-resolve"}, args...), &stdout, &stderr, envMap())
				if status != 2 {
					t.Fatalf("status = %d, want 2", status)
				}
				if capture.called {
					t.Error("prreview.Resolve ran on a usage error")
				}
				if stdout.Len() != 0 {
					t.Errorf("stdout = %q, want empty", stdout.String())
				}
				if !strings.HasPrefix(stderr.String(), "pr-review-resolve: ") {
					t.Errorf("stderr = %q, want prefixed usage error", stderr.String())
				}
			})
		}
	})
}
