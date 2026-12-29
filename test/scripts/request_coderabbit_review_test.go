package scripts

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

// TestRequestCoderabbitReview drives scripts/request-coderabbit-review.sh
// through a fake gh and a stubbed allowance script.
func TestRequestCoderabbitReview(t *testing.T) {
	t.Parallel()

	t.Run("spent allowance is a no-op with --once", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitSweepHarness(t)
		h.addPR(coderabbitSweepPR{number: 42, head: "head42", headDate: time.Now().UTC().Add(-30 * time.Minute)})
		h.setAllowance(3, "coderabbit-allowance: spent until 2026-12-20T13:00:00Z "+
			"(https://example.test/pull/1#c) - request Greptile with @greptileai or run a delegated round\n", "")

		result := h.run("--once")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout,
			"nothing: coderabbit-allowance: spent until")
		assertNoWrites(t, h)
	})

	t.Run("waits for a spent allowance to free by default", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitSweepHarness(t)
		h.addPR(coderabbitSweepPR{number: 42, head: "head42", headDate: time.Now().UTC().Add(-30 * time.Minute)})
		h.setAllowanceSequence(
			"coderabbit-allowance: spent until "+time.Now().UTC().Add(time.Second).Format(time.RFC3339)+
				" (https://example.test/pull/1#c) - request Greptile with @greptileai or run a delegated round",
			"coderabbit-allowance: free - request CodeRabbit",
		)

		result := h.run()

		assertStatus(t, result, 0)
		assertTimestampedLines(t, "stdout", result.Stdout)
		assertContains(t, "stdout", result.Stdout, "PR #42: labelled review-ready")
		assertWrites(t, h, "pr edit 42 --add-label review-ready")
	})

	t.Run("dry-run does not wait out a spent allowance", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitSweepHarness(t)
		h.addPR(coderabbitSweepPR{number: 42, head: "head42", headDate: time.Now().UTC().Add(-30 * time.Minute)})
		h.setAllowance(3, "coderabbit-allowance: spent until 2099-01-01T00:00:00Z "+
			"(https://example.test/pull/1#c) - request Greptile with @greptileai or run a delegated round\n", "")

		result := h.run("--dry-run")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout,
			"nothing: coderabbit-allowance: spent until")
		assertNoWrites(t, h)
	})

	t.Run("allowance failure exits 1", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitSweepHarness(t)
		h.addPR(coderabbitSweepPR{number: 42, head: "head42", headDate: time.Now().UTC().Add(-30 * time.Minute)})
		h.setAllowance(1, "", "coderabbit-allowance: cannot read the issue comments\n")

		result := h.run()

		assertStatus(t, result, 1)
		assertFirstLineTimestamped(t, "stderr", result.Stderr)
		assertContains(t, "stderr", result.Stderr, "cannot read the issue comments")
		assertNotContains(t, "stderr", result.Stderr, "request-coderabbit-review:")
		assertNoWrites(t, h)
	})

	t.Run("nothing eligible prints a nothing line", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitSweepHarness(t)

		result := h.run()

		assertStatus(t, result, 0)
		assertTimestampedLines(t, "stdout", result.Stdout)
		assertContains(t, "stdout", result.Stdout,
			"nothing: no PR needs a CodeRabbit review")
		assertNotContains(t, "stdout", result.Stdout, "request-coderabbit-review:")
		assertNoWrites(t, h)
	})

	t.Run("continuous repeats after a nothing pass every five minutes", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitSweepHarness(t)
		h.useStoppingSleep(1)

		result := h.run("--continuous")

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout,
			"nothing: no PR needs a CodeRabbit review")
		assertContains(t, "stderr", result.Stderr, "gh: simulated read failure")
		sleeps := strings.Split(strings.TrimSuffix(readText(t, h.sleepLogPath), "\n"), "\n")
		if len(sleeps) != 1 || sleeps[0] != "300" {
			t.Fatalf("sleep calls = %q, want [\"300\"]", sleeps)
		}
	})

	t.Run("continuous waits out a spent allowance before the next pass", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitSweepHarness(t)
		h.useStoppingSleep(2)
		h.setAllowanceSequence(
			"coderabbit-allowance: spent until "+time.Now().UTC().Add(2*time.Minute).Format(time.RFC3339)+
				" (https://example.test/pull/1#c) - request Greptile with @greptileai or run a delegated round",
			"coderabbit-allowance: free - request CodeRabbit",
		)

		result := h.run("--continuous")

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout,
			"nothing: no PR needs a CodeRabbit review")
		assertNotContains(t, "stdout", result.Stdout, "nothing: coderabbit-allowance")
		assertContains(t, "stderr", result.Stderr, "gh: simulated read failure")
		sleeps := strings.Split(strings.TrimSuffix(readText(t, h.sleepLogPath), "\n"), "\n")
		if len(sleeps) != 2 || sleeps[1] != "300" {
			t.Fatalf("sleep calls = %q, want allowance wait then 300", sleeps)
		}
		allowanceSleep, err := strconv.Atoi(sleeps[0])
		if err != nil || allowanceSleep < 60 || allowanceSleep > 120 {
			t.Fatalf("allowance sleep = %q, want about 120 seconds", sleeps[0])
		}
	})

	t.Run("continuous rejects one-shot flags", func(t *testing.T) {
		t.Parallel()
		for _, flag := range []string{"--once", "--dry-run", "--list"} {
			h := newCoderabbitSweepHarness(t)

			result := h.run("--continuous", flag)

			assertStatus(t, result, 2)
			assertContains(t, "stderr", result.Stderr, "cannot combine --continuous and "+flag)
		}
	})

	t.Run("skips excluded pull requests", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitSweepHarness(t)
		old := time.Now().UTC().Add(-30 * time.Minute)
		h.addPR(coderabbitSweepPR{number: 1, head: "head1", draft: true, headDate: old})
		h.addPR(coderabbitSweepPR{number: 2, head: "head2", author: "dependabot[bot]", headDate: old})
		h.addPR(coderabbitSweepPR{number: 3, head: "head3", author: "github-actions[bot]", headDate: old})
		manyFiles := make([]string, 101)
		for index := range manyFiles {
			manyFiles[index] = fmt.Sprintf("internal/file%d.go", index)
		}
		h.addPR(coderabbitSweepPR{number: 10, head: "head10", changedFiles: manyFiles, headDate: old})
		h.addPR(coderabbitSweepPR{number: 4, head: "head4", base: "feat/x", headDate: old})
		h.addPR(coderabbitSweepPR{number: 5, head: "head5", labels: []string{"review-churn"}, headDate: old})
		h.addPR(coderabbitSweepPR{
			number: 6, head: "head6", changedFiles: []string{"docs/guide.md"}, headDate: old,
		})
		h.addPR(coderabbitSweepPR{number: 7, head: "head7", headDate: time.Now().UTC().Add(-5 * time.Minute)})
		h.addPR(coderabbitSweepPR{number: 8, head: "head8", author: "app/dependabot", headDate: old})
		h.addPR(coderabbitSweepPR{number: 9, head: "head9", author: "app/github-actions", headDate: old})
		h.addPR(coderabbitSweepPR{
			number: 11, head: "head11", author: "another-maintainer",
			labels: []string{"review-ready"}, headDate: old,
		})

		result := h.run()

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout,
			"nothing: no PR needs a CodeRabbit review")
		assertNoWrites(t, h)
	})

	t.Run("a non-empty or approved CodeRabbit review at head suppresses the trigger", func(t *testing.T) {
		t.Parallel()
		for _, review := range []map[string]any{
			coderabbitSweepReview("findings", "COMMENTED", "head42"),
			coderabbitSweepReview("", "APPROVED", "head42"),
		} {
			h := newCoderabbitSweepHarness(t)
			h.addPR(coderabbitSweepPR{
				number: 42, head: "head42", headDate: time.Now().UTC().Add(-30 * time.Minute),
			})
			h.setReviews(42, review)

			result := h.run()

			assertStatus(t, result, 0)
			assertContains(t, "stdout", result.Stdout,
				"nothing: no PR needs a CodeRabbit review")
			assertNoWrites(t, h)
		}
	})

	t.Run("a CodeRabbit summary covering the head suppresses the trigger", func(t *testing.T) {
		t.Parallel()
		head := strings.Repeat("a", 40)
		older := strings.Repeat("b", 40)
		coverage := codeRabbitCoverageMarker(head, "reviewed") + "\n"
		riskBlock := codeRabbitRiskBlock(codeRabbitCoverageMarker(head, "reviewed"))
		summaryWithRisk := "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" + riskBlock
		for _, tc := range []struct {
			name      string
			body      string
			wantWrite bool
		}{
			{
				name: "matching head",
				body: summaryWithRisk + "No actionable comments were generated in the recent review.",
			},
			{
				name: "older head",
				body: "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
					codeRabbitRiskBlock(codeRabbitCoverageMarker(older, "reviewed")),
				wantWrite: true,
			},
			{
				name: "quoted marker",
				body: "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
					"<!-- final_review_risk_start -->\n" +
					"> " + coverage +
					"<!-- final_review_risk_end -->\n",
				wantWrite: true,
			},
			{
				name: "notice carrying a coverage marker",
				body: "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
					"<!-- This is an auto-generated comment: rate limited by coderabbit.ai -->\n\n" +
					"> ## Review limit reached\n\n" +
					"<!-- end of auto-generated comment: rate limited by coderabbit.ai -->\n" +
					riskBlock,
				wantWrite: true,
			},
			{
				name: "summary quoting the notice wording",
				body: summaryWithRisk + "\n" +
					"> [!NOTE]\n> The docs quote \"rate limited by coderabbit.ai\" and \"Review limit reached\".\n",
			},
			{
				name: "reviewed summary retaining a closed skip section",
				body: codeRabbitRetainedSkipSummaryBody(head),
			},
			{
				name: "rate-limit marker alone",
				body: "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
					"<!-- This is an auto-generated comment: rate limited by coderabbit.ai -->\n" + riskBlock,
				wantWrite: true,
			},
			{
				name: "skip-review marker alone",
				body: "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
					"<!-- This is an auto-generated comment: skip review by coderabbit.ai -->\n" +
					"<!-- end of auto-generated comment: skip review by coderabbit.ai -->\n" + coverage,
				wantWrite: true,
			},
			{
				name: "review-limit heading alone",
				body: "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
					"> ## Review limit reached\n" + riskBlock,
				wantWrite: true,
			},
			{
				name: "review-skipped heading alone",
				body: "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
					"> ## Review skipped\n<!-- end of auto-generated comment: skip review by coderabbit.ai -->\n" + coverage,
				wantWrite: true,
			},
			{
				name: "too-many-files heading alone",
				body: "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
					"> ## Too many files!\n" + coverage,
				wantWrite: true,
			},
			{
				name:      "active skip notice with real end marker and injected reviewed marker",
				body:      codeRabbitActiveSkipBody(coverage),
				wantWrite: true,
			},
			{
				name:      "quoted summary marker",
				body:      "> <!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" + riskBlock,
				wantWrite: true,
			},
			{
				name:      "fenced summary marker",
				body:      "```\n<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n```\n" + riskBlock,
				wantWrite: true,
			},
		} {
			h := newCoderabbitSweepHarness(t)
			h.addPR(coderabbitSweepPR{number: 42, head: head, headDate: time.Now().UTC().Add(-30 * time.Minute)})
			h.setComments(map[string]any{
				"user":       map[string]any{"login": "coderabbitai[bot]"},
				"body":       tc.body,
				"created_at": time.Now().UTC().Add(-20 * time.Minute).Format(time.RFC3339),
			})

			result := h.run()

			assertStatus(t, result, 0)
			if !tc.wantWrite {
				assertContains(t, "tc "+tc.name+" stdout", result.Stdout,
					"nothing: no PR needs a CodeRabbit review")
				assertNoWrites(t, h)
				continue
			}
			assertContains(t, "tc "+tc.name+" stdout", result.Stdout,
				"PR #42: labelled review-ready")
			assertWrites(t, h, "pr edit 42 --add-label review-ready")
		}
	})

	t.Run("empty commented and older-commit reviews do not count at head", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitSweepHarness(t)
		h.addPR(coderabbitSweepPR{number: 42, head: "head42", headDate: time.Now().UTC().Add(-30 * time.Minute)})
		h.setReviews(42,
			coderabbitSweepReview("", "COMMENTED", "head42"),
			coderabbitSweepReview("old findings", "COMMENTED", "older"),
		)

		result := h.run()

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "PR #42: labelled review-ready")
		assertWrites(t, h, "pr edit 42 --add-label review-ready")
	})

	t.Run("skips a pending CodeRabbit check", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitSweepHarness(t)
		h.addPR(coderabbitSweepPR{number: 42, head: "head42", headDate: time.Now().UTC().Add(-30 * time.Minute)})
		h.setChecks(42, map[string]any{
			"__typename": "CheckRun", "name": "CodeRabbit", "status": "IN_PROGRESS", "conclusion": "",
		})

		result := h.run()

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout,
			"nothing: no PR needs a CodeRabbit review")
		assertNoWrites(t, h)
	})

	t.Run("skips recent requests at or after head", func(t *testing.T) {
		t.Parallel()
		now := time.Now().UTC()
		cases := []struct {
			name     string
			headDate time.Time
			events   []map[string]any
			comments []map[string]any
		}{
			{
				name:     "label event",
				headDate: now.Add(-30 * time.Minute),
				events: []map[string]any{{
					"event": "labeled", "label": map[string]any{"name": "review-ready"},
					"actor":      map[string]any{"login": "me"},
					"created_at": now.Add(-10 * time.Minute).Format(time.RFC3339),
				}},
			},
			{
				name:     "review comment",
				headDate: now.Add(-30 * time.Minute),
				comments: []map[string]any{{
					"user":       map[string]any{"login": "me"},
					"body":       "@coderabbitai review",
					"created_at": now.Add(-10 * time.Minute).Format(time.RFC3339),
				}},
			},
			{
				name:     "request within the hour",
				headDate: now.Add(-3 * time.Hour),
				events: []map[string]any{{
					"event": "labeled", "label": map[string]any{"name": "review-ready"},
					"actor":      map[string]any{"login": "me"},
					"created_at": now.Add(-20 * time.Minute).Format(time.RFC3339),
				}},
			},
		}
		for _, tc := range cases {
			h := newCoderabbitSweepHarness(t)
			h.addPR(coderabbitSweepPR{number: 42, head: "head42", headDate: tc.headDate})
			h.setEvents(42, tc.events...)
			h.setComments(tc.comments...)

			result := h.run()

			assertStatus(t, result, 0)
			assertContains(t, "tc "+tc.name+" stdout", result.Stdout,
				"nothing: no PR needs a CodeRabbit review")
			assertNoWrites(t, h)
		}
	})

	t.Run("counts triggers from other accounts on the author's PR", func(t *testing.T) {
		t.Parallel()
		now := time.Now().UTC()
		h := newCoderabbitSweepHarness(t)
		h.addPR(coderabbitSweepPR{number: 42, head: "head42", headDate: now.Add(-3 * time.Hour)})
		h.setComments(
			map[string]any{
				"user":       map[string]any{"login": "someone-else"},
				"body":       "@coderabbitai review",
				"created_at": now.Add(-10 * time.Minute).Format(time.RFC3339),
			},
		)

		result := h.run()

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "nothing: no PR needs a CodeRabbit review")
		assertNoWrites(t, h)
	})

	t.Run("ignores CodeRabbit notices and quoted triggers in code", func(t *testing.T) {
		t.Parallel()
		now := time.Now().UTC()
		h := newCoderabbitSweepHarness(t)
		h.addPR(coderabbitSweepPR{number: 42, head: "head42", headDate: now.Add(-3 * time.Hour)})
		h.setEvents(42, map[string]any{
			"event": "labeled", "label": map[string]any{"name": "review-ready"},
			"actor":      map[string]any{"login": "coderabbitai[bot]"},
			"created_at": now.Add(-10 * time.Minute).Format(time.RFC3339),
		})
		h.setComments(
			map[string]any{
				"user":       map[string]any{"login": "coderabbitai[bot]"},
				"body":       "@coderabbitai review",
				"created_at": now.Add(-10 * time.Minute).Format(time.RFC3339),
			},
			map[string]any{
				"user":       map[string]any{"login": "coderabbitai[bot]"},
				"body":       "Already reviewed the last commit. Use `@coderabbitai full review` to rerun.",
				"created_at": now.Add(-9 * time.Minute).Format(time.RFC3339),
			},
			map[string]any{
				"user":       map[string]any{"login": "me"},
				"body":       "```\n@coderabbitai review\n```",
				"created_at": now.Add(-8 * time.Minute).Format(time.RFC3339),
			},
		)

		result := h.run()

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "PR #42: labelled review-ready")
		assertWrites(t, h, "pr edit 42 --add-label review-ready")
	})

	t.Run("retries a request older than an hour", func(t *testing.T) {
		t.Parallel()
		now := time.Now().UTC()
		h := newCoderabbitSweepHarness(t)
		h.addPR(coderabbitSweepPR{number: 42, head: "head42", headDate: now.Add(-3 * time.Hour)})
		h.setEvents(42, map[string]any{
			"event": "labeled", "label": map[string]any{"name": "review-ready"},
			"actor":      map[string]any{"login": "me"},
			"created_at": now.Add(-90 * time.Minute).Format(time.RFC3339),
		})

		result := h.run()

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "PR #42: labelled review-ready")
		assertWrites(t, h, "pr edit 42 --add-label review-ready")
	})

	t.Run("labels an unlabelled eligible PR", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitSweepHarness(t)
		h.addPR(coderabbitSweepPR{number: 42, head: "head42", headDate: time.Now().UTC().Add(-30 * time.Minute)})

		result := h.run()

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "PR #42: labelled review-ready")
		assertWrites(t, h, "pr edit 42 --add-label review-ready")
	})

	t.Run("comments on a labelled eligible PR", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitSweepHarness(t)
		h.addPR(coderabbitSweepPR{
			number: 42, head: "head42", labels: []string{"review-ready"},
			headDate: time.Now().UTC().Add(-30 * time.Minute),
		})

		result := h.run()

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "PR #42: commented @coderabbitai review")
		assertWrites(t, h, "pr comment 42 --body @coderabbitai review")
	})

	t.Run("selection prefers labelled, then oldest head, then lowest number", func(t *testing.T) {
		t.Parallel()
		now := time.Now().UTC()
		tests := []struct {
			name  string
			prs   []coderabbitSweepPR
			want  string
			check string
		}{
			{
				name: "labelled beats older unlabelled",
				prs: []coderabbitSweepPR{
					{number: 3, head: "head3", headDate: now.Add(-40 * time.Minute)},
					{number: 5, head: "head5", labels: []string{"review-ready"}, headDate: now.Add(-20 * time.Minute)},
				},
				want:  "pr comment 5 --body @coderabbitai review",
				check: "PR #5: commented",
			},
			{
				name: "oldest head wins among unlabelled",
				prs: []coderabbitSweepPR{
					{number: 8, head: "head8", headDate: now.Add(-20 * time.Minute)},
					{number: 4, head: "head4", headDate: now.Add(-40 * time.Minute)},
				},
				want:  "pr edit 4 --add-label review-ready",
				check: "PR #4: labelled",
			},
			{
				name: "lowest number breaks a head tie",
				prs: []coderabbitSweepPR{
					{number: 9, head: "head9", headDate: now.Add(-40 * time.Minute)},
					{number: 4, head: "head4", headDate: now.Add(-40 * time.Minute)},
				},
				want:  "pr edit 4 --add-label review-ready",
				check: "PR #4: labelled",
			},
		}
		for _, tc := range tests {
			h := newCoderabbitSweepHarness(t)
			for _, pr := range tc.prs {
				h.addPR(pr)
			}

			result := h.run()

			assertStatus(t, result, 0)
			assertContains(t, "tc "+tc.name+" stdout", result.Stdout, tc.check)
			assertWrites(t, h, tc.want)
		}
	})

	t.Run("dry-run previews the action without writing", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			labels    []string
			want      string
			wantWrite string
		}{
			{name: "label", want: "PR #42: would label review-ready", wantWrite: ""},
			{
				name: "comment", labels: []string{"review-ready"},
				want: "PR #42: would comment @coderabbitai review", wantWrite: "",
			},
		} {
			h := newCoderabbitSweepHarness(t)
			h.addPR(coderabbitSweepPR{
				number: 42, head: "head42", labels: tc.labels,
				headDate: time.Now().UTC().Add(-30 * time.Minute),
			})

			result := h.run("--dry-run")

			assertStatus(t, result, 0)
			assertContains(t, "tc "+tc.name+" stdout", result.Stdout, tc.want)
			assertNoWrites(t, h)
		}
	})

	t.Run("list prints every eligible PR in selection order without waiting or writing", func(t *testing.T) {
		t.Parallel()
		now := time.Now().UTC()
		h := newCoderabbitSweepHarness(t)
		h.addPR(coderabbitSweepPR{number: 3, head: "head3", headDate: now.Add(-40 * time.Minute)})
		h.addPR(coderabbitSweepPR{number: 2, head: "head2", headDate: now.Add(-40 * time.Minute)})
		h.addPR(coderabbitSweepPR{
			number: 5, head: "head5", labels: []string{"review-ready"},
			headDate: now.Add(-20 * time.Minute),
		})
		h.setAllowance(1, "", "coderabbit-allowance: boom\n")

		result := h.run("--list")

		assertStatus(t, result, 0)
		assertTimestampedLines(t, "stdout", result.Stdout)
		want := "PR #5: would comment @coderabbitai review\n" +
			"PR #2: would label review-ready\n" +
			"PR #3: would label review-ready\n"
		if stripped := stripTimestampPrefixes(t, "stdout", result.Stdout); stripped != want {
			t.Fatalf("stdout without timestamps = %q, want %q", stripped, want)
		}
		assertNoWrites(t, h)
	})

	t.Run("head moved before trigger writes nothing", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitSweepHarness(t)
		h.addPR(coderabbitSweepPR{number: 42, head: "head42", headDate: time.Now().UTC().Add(-30 * time.Minute)})
		h.setHeadRead(42, "newhead")

		result := h.run()

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout,
			"nothing: PR #42 head moved before trigger")
		assertNoWrites(t, h)
	})

	t.Run("usage error exits 2", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitSweepHarness(t)

		result := h.run("--bogus")

		assertStatus(t, result, 2)
		assertFirstLineTimestamped(t, "stderr", result.Stderr)
		assertContains(t, "stderr", result.Stderr, "unexpected argument: --bogus")
		assertNotContains(t, "stderr", result.Stderr, "request-coderabbit-review:")
	})

	t.Run("refuses a full open list", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitSweepHarness(t)
		prs := make([]map[string]any, 1000)
		for index := range prs {
			prs[index] = map[string]any{
				"number": index + 1, "isDraft": false, "headRefOid": "head",
				"baseRefName": "main", "author": map[string]any{"login": "me"},
				"labels": []any{}, "changedFiles": 1,
			}
		}
		writeJSON(t, filepath.Join(h.dataDir, "prs.json"), prs)

		result := h.run()

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "1000")
		assertNoWrites(t, h)
	})
}

var shortTimestampPattern = regexp.MustCompile(`^[0-9]{2}:[0-9]{2}:[0-9]{2} `)

func assertTimestampedLines(t *testing.T, label, output string) {
	t.Helper()
	if output == "" {
		t.Fatalf("%s: expected timestamped output, got empty", label)
	}
	for line := range strings.SplitSeq(strings.TrimSuffix(output, "\n"), "\n") {
		if line != "" && !shortTimestampPattern.MatchString(line) {
			t.Errorf("%s: line %q lacks a HH:MM:SS timestamp", label, line)
		}
	}
}

func assertFirstLineTimestamped(t *testing.T, label, output string) {
	t.Helper()
	line, _, _ := strings.Cut(output, "\n")
	if !shortTimestampPattern.MatchString(line) {
		t.Errorf("%s: first line %q lacks a HH:MM:SS timestamp", label, line)
	}
}

func stripTimestampPrefixes(t *testing.T, label, output string) string {
	t.Helper()
	assertTimestampedLines(t, label, output)
	lines := strings.Split(strings.TrimSuffix(output, "\n"), "\n")
	for index, line := range lines {
		lines[index] = shortTimestampPattern.ReplaceAllString(line, "")
	}
	return strings.Join(lines, "\n") + "\n"
}

type coderabbitSweepHarness struct {
	t             *testing.T
	binDir        string
	workDir       string
	dataDir       string
	argvPath      string
	allowancePath string
	sleepLogPath  string
}

type coderabbitSweepPR struct {
	number       int
	head         string
	draft        bool
	author       string
	base         string
	labels       []string
	changedFiles []string
	headDate     time.Time
}

func newCoderabbitSweepHarness(t *testing.T) *coderabbitSweepHarness {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		t.Fatalf("create data dir: %v", err)
	}
	h := &coderabbitSweepHarness{
		t:             t,
		binDir:        BinDir(t, "gh"),
		workDir:       root,
		dataDir:       dataDir,
		argvPath:      filepath.Join(root, "argv.txt"),
		allowancePath: filepath.Join(root, "allowance.sh"),
		sleepLogPath:  filepath.Join(root, "sleep.log"),
	}
	h.setAllowance(0, "coderabbit-allowance: free - request CodeRabbit\n", "")
	writeJSON(t, filepath.Join(dataDir, "prs.json"), []any{})
	return h
}

func (h *coderabbitSweepHarness) run(args ...string) ScriptResult {
	h.t.Helper()
	_ = os.Remove(h.argvPath)
	return RunScript(h.t, h.workDir, map[string]string{
		"GH_ARGV":                             h.argvPath,
		"REQUEST_CODERABBIT_REVIEW_ALLOWANCE": h.allowancePath,
		"REQUEST_CODERABBIT_REVIEW_FAKE_GH":   h.dataDir,
		"PATH":                                h.binDir + string(os.PathListSeparator) + envOption("PATH"),
	}, repositoryScript(h.t, "request-coderabbit-review.sh"), args...)
}

// useStoppingSleep installs a fake sleep that records its arguments and makes
// the pass after the given sleep call fail, so a continuous loop terminates.
func (h *coderabbitSweepHarness) useStoppingSleep(stopOnCall int) {
	h.t.Helper()
	countPath := filepath.Join(h.workDir, "sleep-count")
	failReadsPath := filepath.Join(h.dataDir, "fail-reads.txt")
	script := fmt.Sprintf(
		"#!/usr/bin/env bash\n"+
			"printf '%%s\\n' \"$*\" >> %q\n"+
			"count=0\n"+
			"[ -f %q ] && count=\"$(cat %q)\"\n"+
			"count=$((count + 1))\n"+
			"printf '%%s\\n' \"$count\" > %q\n"+
			"if [ \"$count\" -ge %d ]; then printf 'list\\n' > %q; fi\n",
		h.sleepLogPath, countPath, countPath, countPath, stopOnCall, failReadsPath,
	)
	testutil.WriteExecutable(h.t, filepath.Join(h.binDir, "sleep"), []byte(script))
}

func (h *coderabbitSweepHarness) setAllowance(status int, stdout, stderr string) {
	h.t.Helper()
	script := fmt.Sprintf(
		"#!/usr/bin/env bash\ncat <<'ALLOWANCE_EOF'\n%sALLOWANCE_EOF\ncat >&2 <<'ALLOWANCE_ERR'\n%sALLOWANCE_ERR\nexit %d\n",
		stdout,
		stderr,
		status,
	)
	testutil.WriteExecutable(h.t, h.allowancePath, []byte(script))
}

// setAllowanceSequence makes the stub answer spent on its first call and free
// on every later call, so a default-mode wait is exercised without a real clock.
func (h *coderabbitSweepHarness) setAllowanceSequence(spent, free string) {
	h.t.Helper()
	marker := filepath.Join(h.workDir, "allowance-called")
	script := fmt.Sprintf(
		"#!/usr/bin/env bash\n"+
			"if [ ! -f %q ]; then\n"+
			"  : > %q\n"+
			"  printf '%%s\\n' %q\n"+
			"  exit 3\n"+
			"fi\n"+
			"printf '%%s\\n' %q\n"+
			"exit 0\n",
		marker, marker, spent, free,
	)
	testutil.WriteExecutable(h.t, h.allowancePath, []byte(script))
}

func (h *coderabbitSweepHarness) addPR(pr coderabbitSweepPR) {
	h.t.Helper()
	if pr.author == "" {
		pr.author = "me"
	}
	if pr.base == "" {
		pr.base = "main"
	}
	if pr.changedFiles == nil {
		pr.changedFiles = []string{"internal/sweep.go"}
	}
	if pr.headDate.IsZero() {
		pr.headDate = time.Now().UTC().Add(-30 * time.Minute)
	}
	labels := make([]map[string]any, 0, len(pr.labels))
	for _, label := range pr.labels {
		labels = append(labels, map[string]any{"name": label})
	}
	summary := map[string]any{
		"number": pr.number, "isDraft": pr.draft, "headRefOid": pr.head,
		"baseRefName": pr.base, "author": map[string]any{"login": pr.author},
		"labels": labels, "changedFiles": len(pr.changedFiles),
	}
	existing := readSweepPRs(h.t, filepath.Join(h.dataDir, "prs.json"))
	existing = append(existing, summary)
	writeJSON(h.t, filepath.Join(h.dataDir, "prs.json"), existing)

	writeJSON(h.t, filepath.Join(h.dataDir, fmt.Sprintf("commit-%s.json", pr.head)), map[string]any{
		"commit": map[string]any{
			"committer": map[string]any{"date": pr.headDate.Format(time.RFC3339)},
		},
	})
	writeJSON(h.t, filepath.Join(h.dataDir, fmt.Sprintf("pr-%d-head.json", pr.number)),
		map[string]any{"headRefOid": pr.head})
	files := make([]map[string]any, 0, len(pr.changedFiles))
	for _, path := range pr.changedFiles {
		files = append(files, map[string]any{"filename": path})
	}
	writeJSON(h.t, filepath.Join(h.dataDir, fmt.Sprintf("pr-%d-files.json", pr.number)),
		[]any{files})
	writeJSON(h.t, filepath.Join(h.dataDir, fmt.Sprintf("pr-%d-reviews.json", pr.number)), []any{})
	writeJSON(h.t, filepath.Join(h.dataDir, fmt.Sprintf("pr-%d-checks.json", pr.number)),
		map[string]any{"statusCheckRollup": []any{}})
	writeJSON(h.t, filepath.Join(h.dataDir, fmt.Sprintf("pr-%d-comments.json", pr.number)), []any{})
	writeJSON(h.t, filepath.Join(h.dataDir, fmt.Sprintf("pr-%d-events.json", pr.number)), []any{})
}

func (h *coderabbitSweepHarness) setReviews(number int, reviews ...map[string]any) {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.dataDir, fmt.Sprintf("pr-%d-reviews.json", number)), reviews)
}

func (h *coderabbitSweepHarness) setChecks(number int, checks ...map[string]any) {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.dataDir, fmt.Sprintf("pr-%d-checks.json", number)),
		map[string]any{"statusCheckRollup": checks})
}

func (h *coderabbitSweepHarness) setComments(comments ...map[string]any) {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.dataDir, "pr-42-comments.json"), comments)
}

func (h *coderabbitSweepHarness) setEvents(number int, events ...map[string]any) {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.dataDir, fmt.Sprintf("pr-%d-events.json", number)), events)
}

func (h *coderabbitSweepHarness) setHeadRead(number int, head string) {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.dataDir, fmt.Sprintf("pr-%d-head.json", number)),
		map[string]any{"headRefOid": head})
}

func (h *coderabbitSweepHarness) writes() []string {
	h.t.Helper()
	var writes []string
	for line := range strings.SplitSeq(readText(h.t, h.argvPath), "\n") {
		if strings.HasPrefix(line, "pr edit ") || strings.HasPrefix(line, "pr comment ") {
			writes = append(writes, line)
		}
	}
	return writes
}

func assertNoWrites(t *testing.T, h *coderabbitSweepHarness) {
	t.Helper()
	if writes := h.writes(); len(writes) != 0 {
		t.Fatalf("expected no gh writes, got %q", writes)
	}
}

func assertWrites(t *testing.T, h *coderabbitSweepHarness, want ...string) {
	t.Helper()
	writes := h.writes()
	if len(writes) != len(want) {
		t.Fatalf("expected gh writes %q, got %q", want, writes)
	}
	for index := range want {
		if writes[index] != want[index] {
			t.Fatalf("expected gh writes %q, got %q", want, writes)
		}
	}
}

func coderabbitSweepReview(body, state, commit string) map[string]any {
	return map[string]any{
		"user": map[string]any{"login": "coderabbitai[bot]"}, "body": body,
		"state": state, "commit_id": commit,
	}
}

func readSweepPRs(t *testing.T, path string) []map[string]any {
	t.Helper()
	content := readText(t, path)
	var prs []map[string]any
	if err := json.Unmarshal([]byte(content), &prs); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return prs
}

// requestCoderabbitReviewFakeGh serves the sweep script's gh reads and writes
// from files in REQUEST_CODERABBIT_REVIEW_FAKE_GH. It activates only when that
// variable is set.
func requestCoderabbitReviewFakeGh(args []string) (handled bool, stdout, stderr string, status int) {
	dir := envOption("REQUEST_CODERABBIT_REVIEW_FAKE_GH")
	if dir == "" {
		return false, "", "", 0
	}
	joined := strings.Join(args, " ")
	if sweepSimulatedReadFailure(dir, joined) {
		return true, "", "gh: simulated read failure\n", 1
	}
	if len(args) >= 2 {
		switch args[0] {
		case "pr":
			return requestCoderabbitReviewFakePR(dir, args, joined)
		case "api":
			return requestCoderabbitReviewFakeAPI(dir, args)
		}
	}
	return sweepFakeGhFailure(joined)
}

func sweepSimulatedReadFailure(dir, joined string) bool {
	failures := readTextNoTest(filepath.Join(dir, "fail-reads.txt"))
	for pattern := range strings.SplitSeq(strings.TrimSpace(failures), "\n") {
		if pattern != "" && strings.Contains(joined, pattern) {
			return true
		}
	}
	return false
}

func sweepFakeGhFailure(joined string) (bool, string, string, int) {
	return true, "", "fake gh: unexpected call: " + joined + "\n", 1
}

func sweepServe(dir, name, fallback string) (bool, string, string, int) {
	data, err := os.ReadFile(filepath.Join(dir, name))
	switch {
	case err == nil:
		return true, string(data), "", 0
	case errors.Is(err, os.ErrNotExist):
		return true, fallback, "", 0
	default:
		return true, "", "fake gh: " + err.Error() + "\n", 1
	}
}

func requestCoderabbitReviewFakePR(dir string, args []string, joined string) (bool, string, string, int) {
	switch args[1] {
	case "list":
		return sweepServe(dir, "prs.json", "[]\n")
	case "view":
		if len(args) < 3 {
			return sweepFakeGhFailure(joined)
		}
		switch {
		case strings.Contains(joined, "--json statusCheckRollup"):
			return sweepServe(dir, fmt.Sprintf("pr-%s-checks.json", args[2]), "{\"statusCheckRollup\":[]}\n")
		case strings.Contains(joined, "--json headRefOid"):
			return sweepServe(dir, fmt.Sprintf("pr-%s-head.json", args[2]), "{\"headRefOid\":\"\"}\n")
		default:
			return sweepFakeGhFailure(joined)
		}
	case "edit", "comment":
		return true, "", "", 0
	default:
		return sweepFakeGhFailure(joined)
	}
}

func requestCoderabbitReviewFakeAPI(dir string, args []string) (bool, string, string, int) {
	joined := strings.Join(args, " ")
	if args[1] == "user" {
		return true, "me\n", "", 0
	}
	parts := strings.Split(strings.TrimSuffix(args[1], "/"), "/")
	if len(parts) < 5 || parts[0] != "repos" {
		return sweepFakeGhFailure(joined)
	}
	switch {
	case len(parts) == 6 && parts[3] == "pulls" && parts[5] == "reviews":
		return sweepServe(dir, fmt.Sprintf("pr-%s-reviews.json", parts[4]), "[]\n")
	case len(parts) == 6 && parts[3] == "pulls" && parts[5] == "files":
		return sweepServe(dir, fmt.Sprintf("pr-%s-files.json", parts[4]), "[[]]\n")
	case len(parts) == 6 && parts[3] == "issues" && parts[5] == "comments":
		return sweepServe(dir, fmt.Sprintf("pr-%s-comments.json", parts[4]), "[]\n")
	case len(parts) == 6 && parts[3] == "issues" && parts[5] == "events":
		return sweepServe(dir, fmt.Sprintf("pr-%s-events.json", parts[4]), "[]\n")
	case len(parts) == 5 && parts[3] == "commits":
		return sweepServe(dir, fmt.Sprintf("commit-%s.json", parts[4]), "{}\n")
	default:
		return sweepFakeGhFailure(joined)
	}
}
