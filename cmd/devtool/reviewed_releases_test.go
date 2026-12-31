package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/reviewed"
)

func stubReviewedReleases(
	t *testing.T,
	fake func(context.Context, reviewed.Options, io.Writer, io.Writer) int,
) {
	t.Helper()
	stub(t, &reviewedReleases, fake)
}

func TestRunReviewedReleasesHelp(t *testing.T) {
	for _, argument := range []string{"-h", "--help"} {
		t.Run(argument, func(t *testing.T) {
			stubReviewedReleases(t, func(context.Context, reviewed.Options, io.Writer, io.Writer) int {
				t.Fatal("reviewedReleases must not be called for help")
				return 1
			})
			var stdout, stderr bytes.Buffer
			status := runReviewedReleases(context.Background(), []string{argument}, &stdout, &stderr, envMap())
			if status != 0 {
				t.Fatalf("status = %d, want 0", status)
			}
			if !strings.Contains(stdout.String(), "devtool reviewed-releases") ||
				!strings.Contains(stdout.String(), "Usage:") ||
				!strings.Contains(stdout.String(), "--tracker-body") {
				t.Fatalf("stdout = %q, want help", stdout.String())
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestRunReviewedReleasesUsageErrors(t *testing.T) {
	stubReviewedReleases(t, func(context.Context, reviewed.Options, io.Writer, io.Writer) int {
		t.Fatal("reviewedReleases must not be called on a usage error")
		return 1
	})
	var stdout, stderr bytes.Buffer
	status := runReviewedReleases(context.Background(), []string{"--bogus"}, &stdout, &stderr, envMap())
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
	want := "reviewed-releases: unknown argument: --bogus\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
}

func TestRunReviewedReleasesTrackerBodyNeedsAFile(t *testing.T) {
	stubReviewedReleases(t, func(context.Context, reviewed.Options, io.Writer, io.Writer) int {
		t.Fatal("reviewedReleases must not be called when --tracker-body lacks a file")
		return 1
	})
	var stdout, stderr bytes.Buffer
	status := runReviewedReleases(context.Background(), []string{"--tracker-body"}, &stdout, &stderr, envMap())
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
	want := "reviewed-releases: --tracker-body needs a file\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
}

func TestRunReviewedReleasesForwardsSeam(t *testing.T) {
	var gotOptions reviewed.Options
	stubReviewedReleases(t, func(
		callCtx context.Context,
		options reviewed.Options,
		stdout, _ io.Writer,
	) int {
		if callCtx != context.Background() {
			t.Errorf("context = %v, want context.Background()", callCtx)
		}
		gotOptions = options
		_, _ = io.WriteString(stdout, "seam stdout\n")
		return 7
	})
	var stdout, stderr bytes.Buffer
	status := runReviewedReleases(
		context.Background(),
		[]string{"--tracker-body", "/tmp/tracker.md"},
		&stdout, &stderr,
		envValues(map[string]string{"GITHUB_STEP_SUMMARY": "/gh/summary.md"}),
	)
	if status != 7 {
		t.Fatalf("status = %d, want 7", status)
	}
	if gotOptions.StepSummary != "/gh/summary.md" {
		t.Errorf("StepSummary = %q, want /gh/summary.md", gotOptions.StepSummary)
	}
	if gotOptions.TrackerBody != "/tmp/tracker.md" {
		t.Errorf("TrackerBody = %q, want /tmp/tracker.md", gotOptions.TrackerBody)
	}
	if gotOptions.Report != nil {
		t.Errorf("seams = %#v, want the defaults", gotOptions)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
	if stdout.String() != "seam stdout\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestRunContextDispatchesReviewedReleases(t *testing.T) {
	stubReviewedReleases(t, func(context.Context, reviewed.Options, io.Writer, io.Writer) int {
		return 7
	})
	var stdout, stderr bytes.Buffer
	status := runContext(context.Background(), []string{"reviewed-releases"}, &stdout, &stderr, envMap())
	if status != 7 || stderr.Len() != 0 {
		t.Fatalf("status = %d stderr = %q, want 7 and empty", status, stderr.String())
	}
}
