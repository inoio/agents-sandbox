package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/prreview"
)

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

func TestReadReplyFileReadFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "reply.md")
	if err := os.WriteFile(path, []byte("fixed"), 0o600); err != nil {
		t.Fatalf("write reply file: %v", err)
	}
	stub(t, &replyFileRead, func(string) ([]byte, error) {
		return nil, errors.New("read failed")
	})
	_, _, message := parsePrReviewResolveArgs([]string{"42", "PRRT_1", "--reply-file", path})
	if !strings.Contains(message, "cannot read --reply-file") {
		t.Fatalf("message = %q, want read failure", message)
	}
}
