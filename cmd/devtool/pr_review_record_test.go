package main

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/prreview"
)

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
