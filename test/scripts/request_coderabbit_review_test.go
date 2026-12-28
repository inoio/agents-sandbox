package scripts

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestRequestCoderabbitReview drives `devtool request-coderabbit-review`
// through a fake gh and the real in-process allowance, summary parser, and
// classifier: candidate filters, ordering, allowance waiting, and trigger
// writes.
func TestRequestCoderabbitReview(t *testing.T) {
	t.Parallel()

	t.Run("spent allowance is a no-op with --once", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitSweepHarness(t)
		h.addPR(coderabbitSweepPR{number: 42, head: "head42", headDate: time.Now().UTC().Add(-30 * time.Minute)})
		now := time.Now().UTC()
		h.setAllowanceSpent(now.Add(-20*time.Minute), now.Add(-10*time.Minute))

		result := h.run("--once")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout,
			"request-coderabbit-review: nothing - coderabbit-allowance: spent until")
		assertNoWrites(t, h)
	})

	t.Run("labels once a spent allowance frees by default", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitSweepHarness(t)
		h.addPR(coderabbitSweepPR{number: 42, head: "head42", headDate: time.Now().UTC().Add(-30 * time.Minute)})
		// The older trigger frees the next slot shortly after the command
		// starts; whether it has already expired or the command waits it out,
		// the default (without --once) run labels the PR. Waiting itself is
		// pinned deterministically with a fake clock and sleeper in the
		// coderabbit.RequestReview tests.
		nowEpoch := time.Now().UTC().Unix()
		h.setAllowanceSpent(
			time.Unix(nowEpoch-3600+3, 0).UTC(),
			time.Unix(nowEpoch-3600+4, 0).UTC(),
		)

		result := h.run()

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "request-coderabbit-review: PR #42 - labelled review-ready")
		assertWrites(t, h, "pr edit 42 --add-label review-ready")
	})

	t.Run("dry-run does not wait out a spent allowance", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitSweepHarness(t)
		h.addPR(coderabbitSweepPR{number: 42, head: "head42", headDate: time.Now().UTC().Add(-30 * time.Minute)})
		now := time.Now().UTC()
		h.setAllowanceSpent(now.Add(-20*time.Minute), now.Add(-10*time.Minute))

		result := h.run("--dry-run")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout,
			"request-coderabbit-review: nothing - coderabbit-allowance: spent until")
		assertNoWrites(t, h)
	})

	t.Run("allowance failure exits 1", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitSweepHarness(t)
		h.addPR(coderabbitSweepPR{number: 42, head: "head42", headDate: time.Now().UTC().Add(-30 * time.Minute)})
		if err := os.Remove(filepath.Join(h.dataDir, "allowance-events-1.json")); err != nil {
			t.Fatalf("remove allowance events fixture: %v", err)
		}

		result := h.run()

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "request-coderabbit-review: ")
		assertContains(t, "stderr", result.Stderr, "cannot read the issue events")
		assertNoWrites(t, h)
	})

	t.Run("nothing eligible prints a nothing line", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitSweepHarness(t)

		result := h.run()

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout,
			"request-coderabbit-review: nothing - no pull request needs a CodeRabbit review")
		assertNoWrites(t, h)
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
			"request-coderabbit-review: nothing - no pull request needs a CodeRabbit review")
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
				"request-coderabbit-review: nothing - no pull request needs a CodeRabbit review")
			assertNoWrites(t, h)
		}
	})

	t.Run("a CodeRabbit summary covering the head suppresses the trigger", func(t *testing.T) {
		t.Parallel()
		head := strings.Repeat("a", 40)
		older := strings.Repeat("b", 40)
		coverage := func(commit string) string {
			return `<!-- final_review_risk_coverage:{"kind":"reviewed","coveredCommitId":"` + commit + `"} -->`
		}
		riskBlock := func(commit string) string {
			return "<!-- final_review_risk_start -->\n" + coverage(commit) + "\n<!-- final_review_risk_end -->\n"
		}
		summaryMarker := "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n"
		for _, tc := range []struct {
			name      string
			body      string
			wantWrite bool
		}{
			{
				name: "matching head",
				body: summaryMarker + riskBlock(head) + "No actionable comments were generated.",
			},
			{
				name:      "older head",
				body:      summaryMarker + riskBlock(older),
				wantWrite: true,
			},
			{
				name: "quoted marker",
				body: summaryMarker + "<!-- final_review_risk_start -->\n> " + coverage(head) +
					"\n<!-- final_review_risk_end -->\n",
				wantWrite: true,
			},
			{
				name: "rate-limit notice carrying a coverage marker",
				body: summaryMarker + "<!-- This is an auto-generated comment: rate limited by coderabbit.ai -->\n\n" +
					"> ## Review limit reached\n\n" + riskBlock(head),
				wantWrite: true,
			},
			{
				name:      "fenced summary marker",
				body:      "```\n" + summaryMarker + "```\n" + riskBlock(head),
				wantWrite: true,
			},
		} {
			h := newCoderabbitSweepHarness(t)
			h.addPR(coderabbitSweepPR{
				number: 42, head: head, headDate: time.Now().UTC().Add(-30 * time.Minute),
			})
			h.setComments(42, map[string]any{
				"user":       map[string]any{"login": "coderabbitai[bot]"},
				"body":       tc.body,
				"created_at": time.Now().UTC().Add(-20 * time.Minute).Format(time.RFC3339),
			})

			result := h.run()

			assertStatus(t, result, 0)
			if !tc.wantWrite {
				assertContains(t, "tc "+tc.name+" stdout", result.Stdout,
					"request-coderabbit-review: nothing - no pull request needs a CodeRabbit review")
				assertNoWrites(t, h)
				continue
			}
			assertContains(t, "tc "+tc.name+" stdout", result.Stdout,
				"request-coderabbit-review: PR #42 - labelled review-ready")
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
		assertContains(t, "stdout", result.Stdout, "request-coderabbit-review: PR #42 - labelled review-ready")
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
			"request-coderabbit-review: nothing - no pull request needs a CodeRabbit review")
		assertNoWrites(t, h)
	})

	t.Run("skips recent requests at or after head and ignores other accounts or code", func(t *testing.T) {
		t.Parallel()
		now := time.Now().UTC()
		cases := []struct {
			name     string
			headDate time.Time
			events   []map[string]any
			comments []map[string]any
			wantWork bool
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
			{
				name:     "other account and quoted trigger",
				headDate: now.Add(-3 * time.Hour),
				events: []map[string]any{{
					"event": "labeled", "label": map[string]any{"name": "review-ready"},
					"actor":      map[string]any{"login": "someone-else"},
					"created_at": now.Add(-10 * time.Minute).Format(time.RFC3339),
				}},
				comments: []map[string]any{
					{
						"user":       map[string]any{"login": "coderabbitai[bot]"},
						"body":       "Use `@coderabbitai full review` to rerun.",
						"created_at": now.Add(-10 * time.Minute).Format(time.RFC3339),
					},
					{
						"user":       map[string]any{"login": "me"},
						"body":       "```\n@coderabbitai review\n```",
						"created_at": now.Add(-10 * time.Minute).Format(time.RFC3339),
					},
				},
				wantWork: true,
			},
			{
				name:     "request older than an hour",
				headDate: now.Add(-3 * time.Hour),
				events: []map[string]any{{
					"event": "labeled", "label": map[string]any{"name": "review-ready"},
					"actor":      map[string]any{"login": "me"},
					"created_at": now.Add(-90 * time.Minute).Format(time.RFC3339),
				}},
				wantWork: true,
			},
		}
		for _, tc := range cases {
			h := newCoderabbitSweepHarness(t)
			h.addPR(coderabbitSweepPR{number: 42, head: "head42", headDate: tc.headDate})
			h.setEvents(42, tc.events...)
			h.setComments(42, tc.comments...)

			result := h.run()

			assertStatus(t, result, 0)
			if tc.wantWork {
				assertContains(t, "tc "+tc.name+" stdout", result.Stdout,
					"request-coderabbit-review: PR #42 - labelled review-ready")
				assertWrites(t, h, "pr edit 42 --add-label review-ready")
				continue
			}
			assertContains(t, "tc "+tc.name+" stdout", result.Stdout,
				"request-coderabbit-review: nothing - no pull request needs a CodeRabbit review")
			assertNoWrites(t, h)
		}
	})

	t.Run("labels an unlabelled eligible PR", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitSweepHarness(t)
		h.addPR(coderabbitSweepPR{number: 42, head: "head42", headDate: time.Now().UTC().Add(-30 * time.Minute)})

		result := h.run()

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "request-coderabbit-review: PR #42 - labelled review-ready")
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
		assertContains(t, "stdout", result.Stdout, "request-coderabbit-review: PR #42 - commented @coderabbitai review")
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
				check: "PR #5 - commented",
			},
			{
				name: "oldest head wins among unlabelled",
				prs: []coderabbitSweepPR{
					{number: 8, head: "head8", headDate: now.Add(-20 * time.Minute)},
					{number: 4, head: "head4", headDate: now.Add(-40 * time.Minute)},
				},
				want:  "pr edit 4 --add-label review-ready",
				check: "PR #4 - labelled",
			},
			{
				name: "lowest number breaks a head tie",
				prs: []coderabbitSweepPR{
					{number: 9, head: "head9", headDate: now.Add(-40 * time.Minute)},
					{number: 4, head: "head4", headDate: now.Add(-40 * time.Minute)},
				},
				want:  "pr edit 4 --add-label review-ready",
				check: "PR #4 - labelled",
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
			{name: "label", want: "PR #42 - would label review-ready", wantWrite: ""},
			{
				name: "comment", labels: []string{"review-ready"},
				want: "PR #42 - would comment @coderabbitai review", wantWrite: "",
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

	t.Run("list prints every eligible PR in selection order without allowance or writes", func(t *testing.T) {
		t.Parallel()
		now := time.Now().UTC()
		h := newCoderabbitSweepHarness(t)
		h.addPR(coderabbitSweepPR{number: 3, head: "head3", headDate: now.Add(-40 * time.Minute)})
		h.addPR(coderabbitSweepPR{number: 2, head: "head2", headDate: now.Add(-40 * time.Minute)})
		h.addPR(coderabbitSweepPR{
			number: 5, head: "head5", labels: []string{"review-ready"},
			headDate: now.Add(-20 * time.Minute),
		})
		for _, name := range []string{"allowance-comments-1.json", "allowance-events-1.json"} {
			if err := os.Remove(filepath.Join(h.dataDir, name)); err != nil {
				t.Fatalf("remove %s: %v", name, err)
			}
		}

		result := h.run("--list")

		assertStatus(t, result, 0)
		want := "request-coderabbit-review: PR #5 - would comment @coderabbitai review\n" +
			"request-coderabbit-review: PR #2 - would label review-ready\n" +
			"request-coderabbit-review: PR #3 - would label review-ready\n"
		if result.Stdout != want {
			t.Fatalf("stdout = %q, want %q", result.Stdout, want)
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
			"request-coderabbit-review: nothing - PR #42 head moved before trigger")
		assertNoWrites(t, h)
	})

	t.Run("post failure exits 1", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitSweepHarness(t)
		h.addPR(coderabbitSweepPR{number: 42, head: "head42", headDate: time.Now().UTC().Add(-30 * time.Minute)})
		writeDoc(t, filepath.Join(h.dataDir, "post-error.txt"), "HTTP 422: Validation Failed\n")

		result := h.run()

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "request-coderabbit-review: ")
		assertContains(t, "stderr", result.Stderr, "could not add review-ready to PR #42")
	})

	t.Run("usage error exits 2", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitSweepHarness(t)

		result := h.run("--bogus")

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "request-coderabbit-review: ")
		assertContains(t, "stderr", result.Stderr, "Usage:")
	})

	t.Run("-h prints usage", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitSweepHarness(t)

		result := h.run("-h")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "Usage:")
		assertContains(t, "stdout", result.Stdout, "devtool request-coderabbit-review [--once] [--dry-run] [--list]")
		assertContains(t, "stdout", result.Stdout, "Exit status:")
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

type coderabbitSweepHarness struct {
	t        *testing.T
	binDir   string
	workDir  string
	dataDir  string
	argvPath string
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
	_ = devtoolBinary(t)
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		t.Fatalf("create data dir: %v", err)
	}
	h := &coderabbitSweepHarness{
		t:        t,
		binDir:   BinDir(t, "gh"),
		workDir:  root,
		dataDir:  dataDir,
		argvPath: filepath.Join(root, "argv.txt"),
	}
	writeJSON(t, filepath.Join(dataDir, "prs.json"), []any{})
	writeDoc(t, filepath.Join(dataDir, "allowance-comments-1.json"), "[]")
	writeDoc(t, filepath.Join(dataDir, "allowance-events-1.json"), "[]")
	return h
}

func (h *coderabbitSweepHarness) run(args ...string) ScriptResult {
	h.t.Helper()
	_ = os.Remove(h.argvPath)
	return RunDevtool(h.t, h.workDir, map[string]string{
		"REQUEST_CODERABBIT_REVIEW_FAKE_GH": "1",
		"REQUEST_CODERABBIT_REVIEW_DIR":     h.dataDir,
		"DEVTOOL_REPO_ROOT":                 repositoryRoot(h.t),
		"GH_ARGV":                           h.argvPath,
		"PATH":                              h.binDir + string(os.PathListSeparator) + envOption("PATH"),
	}, append([]string{"request-coderabbit-review"}, args...)...)
}

func (h *coderabbitSweepHarness) setAllowanceSpent(older, newer time.Time) {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.dataDir, "allowance-comments-1.json"), []map[string]any{
		coderabbitComment(
			"me", "@coderabbitai review", older.UTC().Format(time.RFC3339),
			"https://example.test/pull/1#older",
		),
		coderabbitComment(
			"me", "@coderabbitai full review", newer.UTC().Format(time.RFC3339),
			"https://example.test/pull/2#newer",
		),
	})
	writeDoc(h.t, filepath.Join(h.dataDir, "allowance-events-1.json"), "[]")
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
			"committer": map[string]any{"date": pr.headDate.UTC().Format(time.RFC3339)},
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

func (h *coderabbitSweepHarness) setComments(number int, comments ...map[string]any) {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.dataDir, fmt.Sprintf("pr-%d-comments.json", number)), comments)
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

// requestCoderabbitReviewFakeGh serves the sweep's gh reads and writes from
// files in REQUEST_CODERABBIT_REVIEW_DIR plus the in-process allowance reads.
// It activates only when its own tests set REQUEST_CODERABBIT_REVIEW_FAKE_GH.
func requestCoderabbitReviewFakeGh(args []string) (handled bool, stdout, stderr string, status int) {
	if envOption("REQUEST_CODERABBIT_REVIEW_FAKE_GH") == "" {
		return false, "", "", 0
	}
	dir := envOption("REQUEST_CODERABBIT_REVIEW_DIR")
	if dir == "" {
		dir = envOption("REQUEST_CODERABBIT_REVIEW_FAKE_GH")
	}
	joined := strings.Join(args, " ")
	switch args[0] {
	case "pr":
		return requestCoderabbitReviewFakePR(dir, args, joined)
	case "api":
		return requestCoderabbitReviewFakeAPI(dir, args, joined)
	default:
		return sweepFakeGhFailure(joined)
	}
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
	if len(args) < 2 {
		return sweepFakeGhFailure(joined)
	}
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
		if message, err := os.ReadFile(filepath.Join(dir, "post-error.txt")); err == nil {
			return true, "", string(message), 1
		}
		return true, "", "", 0
	default:
		return sweepFakeGhFailure(joined)
	}
}

func requestCoderabbitReviewFakeAPI(dir string, args []string, joined string) (bool, string, string, int) {
	if len(args) < 2 {
		return sweepFakeGhFailure(joined)
	}
	if args[1] == "user" {
		return sweepServe(dir, "user.json", "{\"login\":\"me\"}\n")
	}
	path := args[1]
	if strings.HasPrefix(path, "repos/{owner}/{repo}/issues/comments?") ||
		strings.HasPrefix(path, "repos/{owner}/{repo}/issues/events?") {
		listing := "comments"
		if strings.Contains(path, "/issues/events?") {
			listing = "events"
		}
		page := coderabbitAllowancePageParameter.FindStringSubmatch(path)
		if page == nil {
			return sweepFakeGhFailure(joined)
		}
		data, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("allowance-%s-%s.json", listing, page[1])))
		switch {
		case err == nil:
			return true, string(data), "", 0
		case page[1] != "1" && errors.Is(err, os.ErrNotExist):
			return true, "[]\n", "", 0
		default:
			return true, "", "fake gh: " + err.Error() + "\n", 1
		}
	}
	parts := strings.Split(strings.TrimSuffix(path, "/"), "/")
	if len(parts) == 5 && parts[3] == "commits" {
		return sweepServe(dir, fmt.Sprintf("commit-%s.json", parts[4]), "{}\n")
	}
	if len(parts) != 6 || parts[0] != "repos" {
		return sweepFakeGhFailure(joined)
	}
	switch {
	case parts[3] == "pulls" && parts[5] == "reviews":
		return sweepServe(dir, fmt.Sprintf("pr-%s-reviews.json", parts[4]), "[]\n")
	case parts[3] == "pulls" && parts[5] == "files":
		return sweepServe(dir, fmt.Sprintf("pr-%s-files.json", parts[4]), "[[]]\n")
	case parts[3] == "issues" && parts[5] == "comments":
		return sweepServe(dir, fmt.Sprintf("pr-%s-comments.json", parts[4]), "[]\n")
	case parts[3] == "issues" && parts[5] == "events":
		return sweepServe(dir, fmt.Sprintf("pr-%s-events.json", parts[4]), "[]\n")
	default:
		return sweepFakeGhFailure(joined)
	}
}
