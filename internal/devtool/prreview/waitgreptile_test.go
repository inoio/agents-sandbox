package prreview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

const (
	greptileTestHead  = "5a1edcb8985e8364b918328248b89143f85979d5"
	greptileOtherHead = "1111111111111111111111111111111111111111"
)

func greptileComment(sha, updatedAt, finding string) gh.IssueComment {
	body := "<!-- greptile_summary -->\n\n" +
		"<h2>Confidence Score: 5/5<a href=\"https://example.test\">Retrigger</a></h2>\n\n" +
		"**[High impact]** The PR appears safe to merge.\n\n" +
		"<h2>Findings</h2>\n\n" +
		"1. **" + finding + "** <a href=\"https://example.test/thread\">▶</a>\n\n" +
		"<!-- greptile_confidence_score:5 -->\n\n" +
		"<sub>Reviews (2) · Last reviewed commit: [\"fix\"](https://github.com/inoio/agents-sandbox/commit/" +
		sha + ") · [Reviewed by Greptile v5](https://www.greptile.com)</sub>"
	return gh.IssueComment{
		User:      gh.User{Login: "greptile-apps[bot]"},
		Body:      body,
		CreatedAt: "2026-12-20T11:00:00Z",
		UpdatedAt: updatedAt,
	}
}

func greptileCommentsBody(t *testing.T, comments ...gh.IssueComment) string {
	t.Helper()
	payload, err := json.Marshal([][]gh.IssueComment{comments})
	if err != nil {
		t.Fatalf("marshal comments: %v", err)
	}
	return string(payload)
}

type greptileRunnerFunc func(ctx context.Context, args ...string) (string, error)

func (f greptileRunnerFunc) Run(ctx context.Context, args ...string) (string, error) {
	return f(ctx, args...)
}

type greptileHarness struct {
	t       *testing.T
	clock   *waitFakeClock
	sleeper *waitFakeSleeper
	stdout  bytes.Buffer
	stderr  bytes.Buffer
}

func newGreptileHarness(t *testing.T) *greptileHarness {
	t.Helper()
	clock := newWaitFakeClock()
	return &greptileHarness{
		t:       t,
		clock:   clock,
		sleeper: &waitFakeSleeper{clock: clock},
	}
}

func (h *greptileHarness) deps(runner greptileRunnerFunc) Deps {
	return Deps{GH: runner, Clock: h.clock, Sleeper: h.sleeper}
}

func (h *greptileHarness) run(
	options WaitGreptileOptions,
	record RecordEvaluator,
	runner greptileRunnerFunc,
) int {
	h.t.Helper()
	return WaitGreptile(context.Background(), options, record, h.deps(runner), &h.stdout, &h.stderr)
}

func TestSelectGreptileSummary(t *testing.T) {
	t.Run("picks the latest matching summary for the head", func(t *testing.T) {
		older := greptileComment(greptileTestHead, "2026-12-20T11:00:00Z", "Earlier finding")
		newer := greptileComment(greptileTestHead, "2026-12-20T13:00:00Z", "Later finding")
		got := selectGreptileSummary([]gh.IssueComment{newer, older}, greptileTestHead)
		if !strings.Contains(got, "Later finding") || strings.Contains(got, "Earlier finding") {
			t.Errorf("selected summary = %q, want the later finding", got)
		}
		if strings.HasSuffix(got, "\n") {
			t.Errorf("selected summary has a trailing newline: %q", got)
		}
	})

	t.Run("falls back to created_at when updated_at is absent", func(t *testing.T) {
		withoutUpdate := greptileComment(greptileTestHead, "", "No update")
		withoutUpdate.CreatedAt = "2026-12-20T14:00:00Z"
		updated := greptileComment(greptileTestHead, "2026-12-20T13:00:00Z", "Updated")
		got := selectGreptileSummary([]gh.IssueComment{updated, withoutUpdate}, greptileTestHead)
		if !strings.Contains(got, "No update") {
			t.Errorf("selected summary = %q, want the fallback created_at summary", got)
		}
	})

	t.Run("matches the head case-insensitively and trims trailing newlines", func(t *testing.T) {
		comment := greptileComment(strings.ToUpper(greptileTestHead), "2026-12-20T13:00:00Z", "Upper head")
		comment.Body += "\n\n"
		got := selectGreptileSummary([]gh.IssueComment{comment}, greptileTestHead)
		if !strings.Contains(got, "Upper head") {
			t.Errorf("selected summary = %q, want a case-insensitive match", got)
		}
		if strings.HasSuffix(got, "\n") {
			t.Errorf("selected summary has a trailing newline: %q", got)
		}
	})

	t.Run("prefers the later comment on an equal timestamp", func(t *testing.T) {
		first := greptileComment(greptileTestHead, "2026-12-20T13:00:00Z", "Earlier tie")
		second := greptileComment(greptileTestHead, "2026-12-20T13:00:00Z", "Later tie")
		got := selectGreptileSummary([]gh.IssueComment{first, second}, greptileTestHead)
		if !strings.Contains(got, "Later tie") || strings.Contains(got, "Earlier tie") {
			t.Errorf("selected summary = %q, want the later tie", got)
		}
	})

	t.Run("rejects another author, another head, or a missing marker", func(t *testing.T) {
		forged := greptileComment(greptileTestHead, "2026-12-20T13:00:00Z", "Forged")
		forged.User.Login = "attacker"
		oldHead := greptileComment(greptileOtherHead, "2026-12-20T13:00:00Z", "Old head")
		missingMarker := greptileComment(greptileTestHead, "2026-12-20T13:00:00Z", "No marker")
		missingMarker.Body = strings.TrimPrefix(missingMarker.Body, "<!-- greptile_summary -->")
		if got := selectGreptileSummary(
			[]gh.IssueComment{forged, oldHead, missingMarker},
			greptileTestHead,
		); got != "" {
			t.Errorf("selected summary = %q, want none", got)
		}
	})
}

func TestWaitGreptileOutput(t *testing.T) {
	t.Run("prints the score, adoption body, and status line", func(t *testing.T) {
		h := newGreptileHarness(t)
		status := h.run(
			WaitGreptileOptions{
				PullRequest:  42,
				HeadSHA:      greptileTestHead,
				Timeout:      time.Second,
				PollInterval: time.Second,
			},
			nil,
			func(context.Context, ...string) (string, error) {
				return greptileCommentsBody(t,
					greptileComment(greptileOtherHead, "2026-12-20T11:15:53Z", "Old finding"),
					greptileComment(greptileTestHead, "2026-12-20T13:23:13Z", "Stream switch loses events"),
				), nil
			},
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
		}
		for _, want := range []string{
			"## Greptile review",
			"- Confidence score: 5/5",
			"- Reviewed commit: " + greptileTestHead,
			"Stream switch loses events",
		} {
			if !strings.Contains(h.stdout.String(), want) {
				t.Errorf("stdout = %q, want %q", h.stdout.String(), want)
			}
		}
		for _, unwanted := range []string{"Old finding", "<!-- greptile_summary -->"} {
			if strings.Contains(h.stdout.String(), unwanted) {
				t.Errorf("stdout = %q, must not contain %q", h.stdout.String(), unwanted)
			}
		}
		wantStatus := "wait-for-greptile: PR #42: Greptile summary for " + greptileTestHead + " (confidence 5/5)\n"
		if h.stderr.String() != wantStatus {
			t.Errorf("stderr = %q, want %q", h.stderr.String(), wantStatus)
		}
	})

	t.Run("falls back to the marker-only confidence score", func(t *testing.T) {
		h := newGreptileHarness(t)
		comment := greptileComment(greptileTestHead, "2026-12-20T13:23:13Z", "Marker-only")
		comment.Body = "<!-- greptile_summary -->\n\nMarker-only body.\n\n" +
			"<!-- greptile_confidence_score:4 -->\n\n" +
			"<sub>Last reviewed commit: [\"fix\"](https://example.test/commit/" + greptileTestHead + ")</sub>"
		status := h.run(
			WaitGreptileOptions{
				PullRequest:  42,
				HeadSHA:      greptileTestHead,
				Timeout:      time.Second,
				PollInterval: time.Second,
			},
			nil,
			func(context.Context, ...string) (string, error) {
				return greptileCommentsBody(t, comment), nil
			},
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0", status)
		}
		if !strings.Contains(h.stdout.String(), "- Confidence score: 4\n") {
			t.Errorf("stdout = %q, want the fallback score", h.stdout.String())
		}
	})

	t.Run("writes the adoption body to a file", func(t *testing.T) {
		h := newGreptileHarness(t)
		bodyPath := filepath.Join(t.TempDir(), "adoption.md")
		status := h.run(
			WaitGreptileOptions{
				PullRequest:  42,
				HeadSHA:      greptileTestHead,
				Timeout:      time.Second,
				PollInterval: time.Second,
				BodyFile:     bodyPath,
			},
			nil,
			func(context.Context, ...string) (string, error) {
				return greptileCommentsBody(t,
					greptileComment(greptileTestHead, "2026-12-20T13:23:13Z", "Fix the parser"),
				), nil
			},
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
		}
		content, err := os.ReadFile(bodyPath)
		if err != nil {
			t.Fatalf("read body file: %v", err)
		}
		body := string(content)
		if !strings.HasSuffix(body, "\n") {
			t.Errorf("body file = %q, want a trailing newline", body)
		}
		for _, want := range []string{
			"## Greptile review",
			"- Confidence score: 5/5",
			"- Reviewed commit: " + greptileTestHead,
			"Fix the parser",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("body file = %q, want %q", body, want)
			}
		}
		if strings.Contains(body, "<!-- greptile_summary -->") {
			t.Errorf("body file = %q, must not contain the marker", body)
		}
		info, err := os.Stat(bodyPath)
		if err != nil {
			t.Fatalf("stat body file: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("body file mode = %o, want 600", info.Mode().Perm())
		}
	})

	t.Run("fails when the body file cannot be written", func(t *testing.T) {
		h := newGreptileHarness(t)
		status := h.run(
			WaitGreptileOptions{
				PullRequest:  42,
				HeadSHA:      greptileTestHead,
				Timeout:      time.Second,
				PollInterval: time.Second,
				BodyFile:     filepath.Join(t.TempDir(), "missing", "adoption.md"),
			},
			nil,
			func(context.Context, ...string) (string, error) {
				return greptileCommentsBody(t,
					greptileComment(greptileTestHead, "2026-12-20T13:23:13Z", "Finding"),
				), nil
			},
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(h.stderr.String(), "could not write body file") {
			t.Errorf("stderr = %q, want the write failure", h.stderr.String())
		}
	})
}

func TestWaitGreptilePolling(t *testing.T) {
	baseOptions := WaitGreptileOptions{
		PullRequest:  42,
		HeadSHA:      greptileTestHead,
		Timeout:      10 * time.Second,
		PollInterval: 2 * time.Second,
	}

	t.Run("polls until the existing comment is updated for the head", func(t *testing.T) {
		h := newGreptileHarness(t)
		reads := 0
		status := h.run(baseOptions, nil, func(context.Context, ...string) (string, error) {
			reads++
			if reads == 1 {
				return greptileCommentsBody(t,
					greptileComment(greptileOtherHead, "2026-12-20T11:15:53Z", "Old finding"),
				), nil
			}
			return greptileCommentsBody(t,
				greptileComment(greptileTestHead, "2026-12-20T13:23:13Z", "New finding"),
			), nil
		})
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
		}
		if reads != 2 {
			t.Errorf("comment reads = %d, want 2", reads)
		}
		delays := h.sleeper.recordedDelays()
		if len(delays) != 1 || delays[0] != 2*time.Second {
			t.Errorf("sleeps = %v, want [2s]", delays)
		}
		if !strings.Contains(h.stdout.String(), "New finding") {
			t.Errorf("stdout = %q, want the new finding", h.stdout.String())
		}
	})

	t.Run("retries a transient read failure", func(t *testing.T) {
		h := newGreptileHarness(t)
		reads := 0
		status := h.run(baseOptions, nil, func(context.Context, ...string) (string, error) {
			reads++
			if reads == 1 {
				return "", &proc.Error{Stderr: "HTTP 502: Bad Gateway\n", ExitCode: 1}
			}
			return greptileCommentsBody(t,
				greptileComment(greptileTestHead, "2026-12-20T13:23:13Z", "Finding after retry"),
			), nil
		})
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
		}
		if !strings.Contains(h.stderr.String(), "could not read the issue comments on PR #42; retrying") {
			t.Errorf("stderr = %q, want the retry diagnostic", h.stderr.String())
		}
		if !strings.Contains(h.stdout.String(), "Finding after retry") {
			t.Errorf("stdout = %q, want the retried finding", h.stdout.String())
		}
	})

	t.Run("times out on persistent read failures", func(t *testing.T) {
		h := newGreptileHarness(t)
		options := WaitGreptileOptions{
			PullRequest:  42,
			HeadSHA:      greptileTestHead,
			Timeout:      5 * time.Second,
			PollInterval: 2 * time.Second,
		}
		reads := 0
		status := h.run(options, nil, func(context.Context, ...string) (string, error) {
			reads++
			return "", &proc.Error{Stderr: "HTTP 502: Bad Gateway\n", ExitCode: 1}
		})
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if reads != 4 {
			t.Errorf("comment reads = %d, want 4", reads)
		}
		delays := h.sleeper.recordedDelays()
		wantDelays := []time.Duration{2 * time.Second, 2 * time.Second, time.Second}
		if len(delays) != len(wantDelays) {
			t.Fatalf("sleeps = %v, want %v", delays, wantDelays)
		}
		for index := range wantDelays {
			if delays[index] != wantDelays[index] {
				t.Errorf("sleeps = %v, want %v", delays, wantDelays)
			}
		}
		if !strings.Contains(h.stderr.String(), "timed out after 5s: no Greptile summary for "+greptileTestHead) {
			t.Errorf("stderr = %q, want the timeout line", h.stderr.String())
		}
		if strings.Contains(h.stdout.String(), "Finding") {
			t.Errorf("stdout = %q, want no body", h.stdout.String())
		}
	})

	t.Run("a nanosecond of remaining time still sleeps before timing out", func(t *testing.T) {
		h := newGreptileHarness(t)
		reads := 0
		status := h.run(
			WaitGreptileOptions{
				PullRequest:  42,
				HeadSHA:      greptileTestHead,
				Timeout:      time.Nanosecond,
				PollInterval: time.Nanosecond,
			},
			nil,
			func(context.Context, ...string) (string, error) {
				reads++
				return greptileCommentsBody(t,
					greptileComment(greptileOtherHead, "2026-12-20T13:00:00Z", "Wrong commit"),
				), nil
			},
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if reads != 2 {
			t.Errorf("comment reads = %d, want 2", reads)
		}
		delays := h.sleeper.recordedDelays()
		if len(delays) != 1 || delays[0] != time.Nanosecond {
			t.Errorf("sleeps = %v, want [1ns]", delays)
		}
	})

	t.Run("zero timeout expires after the first read", func(t *testing.T) {
		h := newGreptileHarness(t)
		reads := 0
		status := h.run(
			WaitGreptileOptions{
				PullRequest:  42,
				HeadSHA:      greptileTestHead,
				Timeout:      0,
				PollInterval: time.Second,
			},
			nil,
			func(context.Context, ...string) (string, error) {
				reads++
				return greptileCommentsBody(t,
					greptileComment(greptileOtherHead, "2026-12-20T13:00:00Z", "Wrong commit"),
				), nil
			},
		)
		if status != 1 || reads != 1 {
			t.Fatalf("status = %d reads = %d, want 1 and 1", status, reads)
		}
		if len(h.sleeper.recordedDelays()) != 0 {
			t.Errorf("sleeps = %v, want none", h.sleeper.recordedDelays())
		}
		if !strings.Contains(h.stderr.String(), "timed out after 0s") {
			t.Errorf("stderr = %q, want the timeout line", h.stderr.String())
		}
	})
}

func TestWaitGreptileRecord(t *testing.T) {
	t.Run("records the adoption body in-process", func(t *testing.T) {
		h := newGreptileHarness(t)
		var recorded RecordOptions
		var recordedDeps Deps
		var recordedBody string
		var recordedPath string
		status := h.run(
			WaitGreptileOptions{
				PullRequest:  42,
				HeadSHA:      strings.ToUpper(greptileTestHead),
				Timeout:      time.Second,
				PollInterval: time.Second,
				Record:       true,
			},
			func(
				_ context.Context,
				options RecordOptions,
				deps Deps,
				stdout, stderr io.Writer,
			) int {
				recorded = options
				recordedDeps = deps
				recordedPath = options.BodyFile
				content, err := os.ReadFile(options.BodyFile)
				if err != nil {
					t.Errorf("read record body: %v", err)
				}
				recordedBody = string(content)
				_, _ = io.WriteString(stdout, "pr-review-record: recorded\n")
				_ = stderr
				return 0
			},
			func(context.Context, ...string) (string, error) {
				return greptileCommentsBody(t,
					greptileComment(greptileTestHead, "2026-12-20T13:23:13Z", "Recorded finding"),
				), nil
			},
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
		}
		wantOptions := RecordOptions{
			PullRequest: 42,
			Source:      "greptile",
			SHA:         greptileTestHead,
			BodyFile:    recorded.BodyFile,
		}
		if recorded != wantOptions {
			t.Errorf("record options = %+v, want %+v", recorded, wantOptions)
		}
		if recordedDeps.Git == nil {
			t.Errorf("record deps = %+v, want default Git", recordedDeps)
		}
		for _, want := range []string{"Recorded finding", "Reviewed commit: " + greptileTestHead} {
			if !strings.Contains(recordedBody, want) {
				t.Errorf("recorded body = %q, want %q", recordedBody, want)
			}
		}
		if !strings.HasSuffix(recordedBody, "\n") {
			t.Errorf("recorded body = %q, want a trailing newline", recordedBody)
		}
		if !strings.Contains(h.stdout.String(), "pr-review-record: recorded") {
			t.Errorf("stdout = %q, want the record output", h.stdout.String())
		}
		if _, err := os.Stat(recordedPath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("temporary record body %s still exists (err %v)", recordedPath, err)
		}
	})

	t.Run("reuses --body-file for the record", func(t *testing.T) {
		h := newGreptileHarness(t)
		bodyPath := filepath.Join(t.TempDir(), "adoption.md")
		var recordedPath string
		status := h.run(
			WaitGreptileOptions{
				PullRequest:  42,
				HeadSHA:      greptileTestHead,
				Timeout:      time.Second,
				PollInterval: time.Second,
				BodyFile:     bodyPath,
				Record:       true,
			},
			func(
				_ context.Context,
				options RecordOptions,
				_ Deps,
				stdout, _ io.Writer,
			) int {
				recordedPath = options.BodyFile
				_, _ = io.WriteString(stdout, "recorded\n")
				return 0
			},
			func(context.Context, ...string) (string, error) {
				return greptileCommentsBody(t,
					greptileComment(greptileTestHead, "2026-12-20T13:23:13Z", "Finding"),
				), nil
			},
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0", status)
		}
		if recordedPath != bodyPath {
			t.Errorf("record body file = %q, want %q", recordedPath, bodyPath)
		}
		if _, err := os.Stat(bodyPath); err != nil {
			t.Errorf("body file was removed: %v", err)
		}
	})

	t.Run("fails when recording fails", func(t *testing.T) {
		h := newGreptileHarness(t)
		status := h.run(
			WaitGreptileOptions{
				PullRequest:  42,
				HeadSHA:      greptileTestHead,
				Timeout:      time.Second,
				PollInterval: time.Second,
				Record:       true,
			},
			func(_ context.Context, _ RecordOptions, _ Deps, stdout, stderr io.Writer) int {
				_, _ = io.WriteString(stdout, "pr-review-record: refused\n")
				_, _ = io.WriteString(stderr, "more detail\n")
				return 1
			},
			func(context.Context, ...string) (string, error) {
				return greptileCommentsBody(t,
					greptileComment(greptileTestHead, "2026-12-20T13:23:13Z", "Finding"),
				), nil
			},
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(h.stderr.String(), "could not record the Greptile review") ||
			!strings.Contains(h.stderr.String(), "pr-review-record: refused") {
			t.Errorf("stderr = %q, want the record failure detail", h.stderr.String())
		}
		if strings.Contains(h.stdout.String(), "pr-review-record: refused") {
			t.Errorf("stdout = %q, failed record output must not be echoed", h.stdout.String())
		}
	})

	t.Run("posts through Record when no seam is supplied", func(t *testing.T) {
		h := newGreptileHarness(t)
		var postedBody string
		var postedPath string
		status := h.run(
			WaitGreptileOptions{
				PullRequest:  42,
				HeadSHA:      greptileTestHead,
				Timeout:      time.Second,
				PollInterval: time.Second,
				Record:       true,
			},
			nil,
			func(_ context.Context, args ...string) (string, error) {
				joined := strings.Join(args, " ")
				switch {
				case strings.HasPrefix(joined, "api repos/{owner}/{repo}/issues/42/comments"):
					return greptileCommentsBody(t,
						greptileComment(greptileTestHead, "2026-12-20T13:23:13Z", "Real record finding"),
					), nil
				case joined == "pr view 42 --json headRefOid":
					return `{"headRefOid":"` + greptileTestHead + `"}`, nil
				case joined == "api user":
					return `{"login":"me"}`, nil
				case strings.HasPrefix(joined, "api repos/{owner}/{repo}/pulls/42/reviews"):
					return `[[]]`, nil
				case strings.HasPrefix(joined, "pr review 42 --comment --body-file "):
					postedPath = args[len(args)-1]
					data, err := os.ReadFile(postedPath)
					if err != nil {
						return "", err
					}
					postedBody = string(data)
					return "", nil
				default:
					return "", errors.New("unexpected gh call: " + joined)
				}
			},
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
		}
		if !strings.HasPrefix(postedBody, "<!-- review-record source=greptile sha="+greptileTestHead+" -->\n") {
			t.Errorf("posted body = %q, want the greptile record marker", postedBody)
		}
		if !strings.Contains(postedBody, "Real record finding") {
			t.Errorf("posted body = %q, want the adoption body", postedBody)
		}
		if !strings.Contains(
			h.stdout.String(),
			"pr-review-record: PR #42: posted greptile record at "+greptileTestHead,
		) {
			t.Errorf("stdout = %q, want the record success line", h.stdout.String())
		}
		if _, err := os.Stat(postedPath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("temporary record body %s still exists (err %v)", postedPath, err)
		}
	})
}

func TestWaitGreptileValidationAndCancellation(t *testing.T) {
	t.Run("invalid options exit 2 without an API call", func(t *testing.T) {
		cases := []struct {
			options WaitGreptileOptions
			message string
		}{
			{
				options: WaitGreptileOptions{
					PullRequest:  0,
					HeadSHA:      greptileTestHead,
					Timeout:      time.Second,
					PollInterval: time.Second,
				},
				message: "expected a pull request number: 0",
			},
			{
				options: WaitGreptileOptions{
					PullRequest:  42,
					HeadSHA:      "abc123",
					Timeout:      time.Second,
					PollInterval: time.Second,
				},
				message: "expected a 40-character commit sha: abc123",
			},
			{
				options: WaitGreptileOptions{
					PullRequest:  42,
					HeadSHA:      greptileTestHead,
					Timeout:      -time.Second,
					PollInterval: time.Second,
				},
				message: "expected a timeout in whole seconds",
			},
			{
				options: WaitGreptileOptions{
					PullRequest:  42,
					HeadSHA:      greptileTestHead,
					Timeout:      -time.Nanosecond,
					PollInterval: time.Second,
				},
				message: "expected a timeout in whole seconds",
			},
			{
				options: WaitGreptileOptions{
					PullRequest:  42,
					HeadSHA:      greptileTestHead,
					Timeout:      time.Second,
					PollInterval: 0,
				},
				message: "expected a positive poll interval in seconds",
			},
		}
		for _, testCase := range cases {
			h := newGreptileHarness(t)
			calls := 0
			status := h.run(testCase.options, nil, func(context.Context, ...string) (string, error) {
				calls++
				return "", errors.New("unexpected call")
			})
			if status != 2 || calls != 0 {
				t.Errorf("options %+v: status = %d calls = %d, want 2 and 0", testCase.options, status, calls)
			}
			wantStderr := "wait-for-greptile: " + testCase.message + "\n"
			if h.stderr.String() != wantStderr {
				t.Errorf("options %+v: stderr = %q, want %q", testCase.options, h.stderr.String(), wantStderr)
			}
		}
	})

	t.Run("accepts boundary values", func(t *testing.T) {
		h := newGreptileHarness(t)
		status := h.run(
			WaitGreptileOptions{
				PullRequest:  1,
				HeadSHA:      greptileTestHead,
				Timeout:      0,
				PollInterval: time.Nanosecond,
			},
			nil,
			func(context.Context, ...string) (string, error) {
				return greptileCommentsBody(t,
					greptileComment(greptileTestHead, "2026-12-20T13:23:13Z", "Boundary finding"),
				), nil
			},
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
		}
	})

	t.Run("cancellation ends a blocking read", func(t *testing.T) {
		h := newGreptileHarness(t)
		ctx, cancel := context.WithCancel(context.Background())
		started := make(chan struct{})
		done := make(chan int, 1)
		go func() {
			done <- WaitGreptile(
				ctx,
				WaitGreptileOptions{
					PullRequest:  42,
					HeadSHA:      greptileTestHead,
					Timeout:      60 * time.Second,
					PollInterval: time.Second,
				},
				nil,
				h.deps(func(ctx context.Context, _ ...string) (string, error) {
					close(started)
					<-ctx.Done()
					return "", ctx.Err()
				}),
				&h.stdout,
				&h.stderr,
			)
		}()
		<-started
		cancel()
		select {
		case status := <-done:
			if status != 1 {
				t.Fatalf("status = %d, want 1", status)
			}
		case <-time.After(time.Second):
			t.Fatal("WaitGreptile did not return after cancellation")
		}
		if h.stderr.Len() != 0 {
			t.Errorf("stderr = %q, cancellation must not report a retry or timeout", h.stderr.String())
		}
	})
}

func TestWaitGreptileNilAndCancelledContext(t *testing.T) {
	options := WaitGreptileOptions{
		PullRequest:  42,
		HeadSHA:      greptileTestHead,
		Timeout:      time.Second,
		PollInterval: time.Second,
	}

	t.Run("nil context uses background", func(t *testing.T) {
		h := newGreptileHarness(t)
		status := WaitGreptile(
			nil, //nolint:staticcheck // exercises the nil-context default
			options,
			nil,
			h.deps(func(context.Context, ...string) (string, error) {
				return greptileCommentsBody(t,
					greptileComment(greptileTestHead, "2026-12-20T13:23:13Z", "Finding"),
				), nil
			}),
			&h.stdout,
			&h.stderr,
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, h.stderr.String())
		}
		if !strings.Contains(h.stdout.String(), "Finding") {
			t.Errorf("stdout = %q, want the adoption body", h.stdout.String())
		}
	})

	t.Run("cancelled context fails before reading", func(t *testing.T) {
		h := newGreptileHarness(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		calls := 0
		status := WaitGreptile(
			ctx,
			options,
			nil,
			h.deps(func(context.Context, ...string) (string, error) {
				calls++
				return "", nil
			}),
			&h.stdout,
			&h.stderr,
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if calls != 0 {
			t.Errorf("comment reads = %d, want none", calls)
		}
	})
}

func TestWaitGreptileSleepFailure(t *testing.T) {
	h := newGreptileHarness(t)
	h.sleeper.err = errors.New("sleep boom")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reads := 0
	status := WaitGreptile(
		ctx,
		WaitGreptileOptions{
			PullRequest:  42,
			HeadSHA:      greptileTestHead,
			Timeout:      10 * time.Second,
			PollInterval: 2 * time.Second,
		},
		nil,
		h.deps(func(context.Context, ...string) (string, error) {
			reads++
			if reads > 1 {
				cancel()
			}
			return greptileCommentsBody(t,
				greptileComment(greptileOtherHead, "2026-12-20T13:23:13Z", "Wrong head"),
			), nil
		}),
		&h.stdout,
		&h.stderr,
	)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if reads != 1 {
		t.Errorf("comment reads = %d, want 1", reads)
	}
	if strings.Contains(h.stderr.String(), "timed out") {
		t.Errorf("stderr = %q, sleep failure must not report a timeout", h.stderr.String())
	}
}

func TestWaitGreptileRecordTemporaryBodyFailures(t *testing.T) {
	options := WaitGreptileOptions{
		PullRequest:  42,
		HeadSHA:      greptileTestHead,
		Timeout:      time.Second,
		PollInterval: time.Second,
		Record:       true,
	}
	runner := func(t *testing.T) greptileRunnerFunc {
		return func(context.Context, ...string) (string, error) {
			return greptileCommentsBody(t,
				greptileComment(greptileTestHead, "2026-12-20T13:23:13Z", "Finding"),
			), nil
		}
	}

	t.Run("temp file creation fails", func(t *testing.T) {
		h := newGreptileHarness(t)
		t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
		status := h.run(options, nil, runner(t))
		if status != 1 {
			t.Fatalf("status = %d, want 1; stderr: %s", status, h.stderr.String())
		}
		if !strings.Contains(h.stderr.String(), "could not create a temporary body file") {
			t.Errorf("stderr = %q, want the creation failure", h.stderr.String())
		}
	})

	t.Run("temp file write fails", func(t *testing.T) {
		h := newGreptileHarness(t)
		original := writeTemporaryGreptileBody
		writeTemporaryGreptileBody = func(string, string) error {
			return errors.New("write boom")
		}
		t.Cleanup(func() { writeTemporaryGreptileBody = original })
		recordCalled := false
		status := h.run(
			options,
			func(context.Context, RecordOptions, Deps, io.Writer, io.Writer) int {
				recordCalled = true
				return 0
			},
			runner(t),
		)
		if status != 1 {
			t.Fatalf("status = %d, want 1; stderr: %s", status, h.stderr.String())
		}
		if !strings.Contains(h.stderr.String(), "could not write body file") {
			t.Errorf("stderr = %q, want the write failure", h.stderr.String())
		}
		if recordCalled {
			t.Error("record ran after the temporary body write failed")
		}
	})
}
