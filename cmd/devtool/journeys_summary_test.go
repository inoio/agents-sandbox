package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const journeysSummarySampleStream = `{"Action":"run","Test":"TestHarnessJourneys/alpha/opencode2"}
{"Action":"output","Test":"TestHarnessJourneys/alpha/opencode2","Output":"    runner.go:1: journey \"alpha\": Then it works: broken\n","OutputType":"error"}
{"Action":"fail","Test":"TestHarnessJourneys/alpha/opencode2","Elapsed":2}
{"Action":"fail","Test":"TestHarnessJourneys","Elapsed":3}
{"Action":"fail","Elapsed":3}
`

func TestJourneysSummaryArgs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
		want journeysSummaryOptions
	}{
		{"empty", nil, journeysSummaryOptions{}},
		{"help", []string{"--help"}, journeysSummaryOptions{}},
		{"markdown", []string{"--markdown"}, journeysSummaryOptions{Markdown: true}},
		{
			"all options",
			[]string{"--markdown", "--html", "out.html", "--note", "hello", "stream.jsonl"},
			journeysSummaryOptions{
				Markdown: true, HTMLPath: "out.html", Note: "hello", StreamPath: "stream.jsonl",
			},
		},
		{"empty note value", []string{"--note", ""}, journeysSummaryOptions{Note: ""}},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			var stderr bytes.Buffer
			got, status := parseJourneysSummaryArgs(testCase.args, &stderr)
			if status != 0 {
				t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
			}
			if got != testCase.want {
				t.Fatalf("options = %+v, want %+v", got, testCase.want)
			}
		})
	}
	errorCases := []struct {
		args    []string
		want    journeysSummaryOptions
		message string
	}{
		{
			[]string{"--markdown", "--html"},
			journeysSummaryOptions{Markdown: true},
			"journeys-summary: --html needs a path",
		},
		{
			[]string{"--markdown", "--note"},
			journeysSummaryOptions{Markdown: true},
			"journeys-summary: --note needs a note",
		},
		{
			[]string{"--markdown", "--unknown"},
			journeysSummaryOptions{Markdown: true},
			"journeys-summary: unknown flag: --unknown",
		},
		{
			[]string{"--markdown", "one", "two"},
			journeysSummaryOptions{Markdown: true, StreamPath: "one"},
			"journeys-summary: unexpected argument: two",
		},
	}
	for _, testCase := range errorCases {
		var stderr bytes.Buffer
		got, status := parseJourneysSummaryArgs(testCase.args, &stderr)
		if status != 2 {
			t.Errorf("%v status = %d, want 2", testCase.args, status)
		}
		if got != testCase.want {
			t.Errorf("%v options = %+v, want %+v", testCase.args, got, testCase.want)
		}
		wantStderr := testCase.message + "\n" +
			"usage: journeys-summary [--markdown] [--html <path>] [--note <text>] [<stream>]\n"
		if stderr.String() != wantStderr {
			t.Errorf("%v stderr = %q, want %q", testCase.args, stderr.String(), wantStderr)
		}
	}
}

func TestJourneysSummaryHelpDetectsOnlyFlags(t *testing.T) {
	t.Parallel()
	if !journeysSummaryHelpRequested([]string{"-h"}) || !journeysSummaryHelpRequested([]string{"--help"}) {
		t.Fatal("help flags must request help")
	}
	for _, args := range [][]string{
		{"--note", "--help"},
		{"--html", "-h"},
	} {
		if journeysSummaryHelpRequested(args) {
			t.Errorf("%v treated an option value as a help flag", args)
		}
	}
}

func TestJourneysSummaryDispatch(t *testing.T) {
	var stdout, stderr bytes.Buffer
	status := run([]string{"journeys-summary", "--help"}, &stdout, &stderr, envMap())
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr=%q", status, stderr.String())
	}
	if !strings.Contains(stdout.String(), "devtool journeys-summary") {
		t.Errorf("stdout = %q, want help text", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
}

func TestJourneysSummaryOutput(t *testing.T) {
	t.Parallel()
	t.Run("default stdin compact summary", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		status := runJourneysSummary(nil, strings.NewReader(journeysSummarySampleStream), &stdout, &stderr, false)
		if status != 0 {
			t.Fatalf("status = %d, stderr=%q", status, stderr.String())
		}
		want := "journeys: 1 cell: 0 passed, 1 failed, 0 skipped in 3s\n" +
			"journeys: fail alpha/opencode2: Then it works\n"
		if stdout.String() != want {
			t.Fatalf("stdout = %q, want %q", stdout.String(), want)
		}
	})

	t.Run("terminal stdout gets markdown", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		status := runJourneysSummary(nil, strings.NewReader(journeysSummarySampleStream), &stdout, &stderr, true)
		if status != 0 {
			t.Fatalf("status = %d, stderr=%q", status, stderr.String())
		}
		if !strings.HasPrefix(stdout.String(), "## Harness journeys\n") {
			t.Fatalf("stdout = %q, want markdown", stdout.String())
		}
	})

	t.Run("markdown flag selects markdown", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		status := runJourneysSummary(
			[]string{"--markdown"},
			strings.NewReader(journeysSummarySampleStream),
			&stdout,
			&stderr,
			false,
		)
		if status != 0 {
			t.Fatalf("status = %d, stderr=%q", status, stderr.String())
		}
		if !strings.HasPrefix(stdout.String(), "## Harness journeys\n") {
			t.Fatalf("stdout = %q, want markdown", stdout.String())
		}
	})

	t.Run("html writes a file and still prints stdout", func(t *testing.T) {
		t.Parallel()
		htmlPath := filepath.Join(t.TempDir(), "report.html")
		var stdout, stderr bytes.Buffer
		status := runJourneysSummary(
			[]string{"--html", htmlPath, "--note", "attempt note"},
			strings.NewReader(journeysSummarySampleStream),
			&stdout, &stderr, false,
		)
		if status != 0 {
			t.Fatalf("status = %d, stderr=%q", status, stderr.String())
		}
		if !strings.HasPrefix(stdout.String(), "journeys:") {
			t.Fatalf("stdout = %q, want summary", stdout.String())
		}
		info, err := os.Stat(htmlPath)
		if err != nil {
			t.Fatalf("stat html: %v", err)
		}
		if info.Mode().Perm()&^0o600 != 0 {
			t.Errorf("html mode = %o, want no wider than 600", info.Mode().Perm())
		}
		report, err := os.ReadFile(htmlPath)
		if err != nil {
			t.Fatalf("read html: %v", err)
		}
		if !strings.Contains(string(report), "⚠️ attempt note") {
			t.Errorf("html missing note:\n%s", report)
		}
		if !strings.Contains(
			string(report),
			"Rendered from the suite's test2json stream by devtool journeys-summary.",
		) {
			t.Errorf("html missing footer:\n%s", report)
		}
	})

	t.Run("note appears in all formats", func(t *testing.T) {
		t.Parallel()
		const note = "the note"
		htmlPath := filepath.Join(t.TempDir(), "report.html")
		var stdout, stderr bytes.Buffer
		status := runJourneysSummary(
			[]string{"--markdown", "--note", note, "--html", htmlPath},
			strings.NewReader(journeysSummarySampleStream),
			&stdout, &stderr, false,
		)
		if status != 0 {
			t.Fatalf("status = %d, stderr=%q", status, stderr.String())
		}
		if !strings.Contains(stdout.String(), "> ⚠️ "+note) {
			t.Errorf("markdown missing note: %q", stdout.String())
		}
		report, err := os.ReadFile(htmlPath)
		if err != nil {
			t.Fatalf("read html: %v", err)
		}
		if !strings.Contains(string(report), note) {
			t.Errorf("html missing note")
		}

		var summaryOut, summaryErr bytes.Buffer
		status = runJourneysSummary(
			[]string{"--note", note},
			strings.NewReader(journeysSummarySampleStream),
			&summaryOut, &summaryErr, false,
		)
		if status != 0 {
			t.Fatalf("summary status = %d, stderr=%q", status, summaryErr.String())
		}
		if !strings.Contains(summaryOut.String(), "journeys: warning: "+note+"\n") {
			t.Errorf("summary missing note: %q", summaryOut.String())
		}
	})

	t.Run("reads a named stream file", func(t *testing.T) {
		t.Parallel()
		streamPath := filepath.Join(t.TempDir(), "stream.jsonl")
		if err := os.WriteFile(streamPath, []byte(journeysSummarySampleStream), 0o600); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		status := runJourneysSummary([]string{streamPath}, strings.NewReader("ignored"), &stdout, &stderr, false)
		if status != 0 {
			t.Fatalf("status = %d, stderr=%q", status, stderr.String())
		}
		if !strings.Contains(stdout.String(), "journeys: 1 cell") {
			t.Fatalf("stdout = %q", stdout.String())
		}
	})
}

func TestJourneysSummaryErrors(t *testing.T) {
	t.Parallel()
	t.Run("unreadable stream", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		status := runJourneysSummary([]string{"missing.jsonl"}, strings.NewReader(""), &stdout, &stderr, false)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if stderr.String() != "journeys-summary: cannot read the stream: missing.jsonl\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("usage errors", func(t *testing.T) {
		t.Parallel()
		for _, args := range [][]string{
			{"--html"},
			{"--note"},
			{"--unknown"},
			{"one", "two"},
		} {
			var stdout, stderr bytes.Buffer
			status := runJourneysSummary(args, strings.NewReader(""), &stdout, &stderr, false)
			if status != 2 {
				t.Errorf("%v status = %d, want 2", args, status)
			}
			if !strings.Contains(stderr.String(), "usage:") {
				t.Errorf("%v stderr = %q, want usage:", args, stderr.String())
			}
		}
	})

	t.Run("malformed json is operational error", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		status := runJourneysSummary(nil, strings.NewReader("not json\n"), &stdout, &stderr, false)
		if status != 1 {
			t.Fatalf("status = %d, want 1; stderr=%q", status, stderr.String())
		}
		if stderr.Len() == 0 || strings.Contains(stderr.String(), "usage:") {
			t.Fatalf("stderr = %q, want non-empty diagnostic without usage:", stderr.String())
		}
	})

	t.Run("stdout write failure", func(t *testing.T) {
		t.Parallel()
		var stderr bytes.Buffer
		status := runJourneysSummary(
			nil,
			strings.NewReader(journeysSummarySampleStream),
			failingWriter{err: errors.New("write failed")},
			&stderr,
			false,
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if stderr.String() != "journeys-summary: cannot write output: write failed\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("html write failure", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		status := runJourneysSummary(
			[]string{"--html", t.TempDir()},
			strings.NewReader(journeysSummarySampleStream),
			&stdout, &stderr, false,
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(stderr.String(), "journeys-summary: cannot write the HTML report:") {
			t.Fatalf("stderr = %q, want diagnostic", stderr.String())
		}
	})

	t.Run("help", func(t *testing.T) {
		t.Parallel()
		for _, arg := range []string{"-h", "--help"} {
			var stdout, stderr bytes.Buffer
			status := runJourneysSummary([]string{arg}, strings.NewReader(""), &stdout, &stderr, false)
			if status != 0 {
				t.Fatalf("%s status = %d, want 0", arg, status)
			}
			if !strings.Contains(stdout.String(), "devtool journeys-summary") ||
				!strings.Contains(stdout.String(), "Usage:") {
				t.Errorf("%s stdout = %q", arg, stdout.String())
			}
			if stderr.Len() != 0 {
				t.Errorf("%s stderr = %q, want empty", arg, stderr.String())
			}
		}
	})
}
