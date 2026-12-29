package scripts

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

// TestRequestCoderabbit drives `devtool request-coderabbit` through a fake gh:
// the file-count preflight, the in-process allowance verdict, and the
// label-versus-comment request it posts.
func TestRequestCoderabbit(t *testing.T) {
	t.Parallel()

	t.Run("adds the review-ready label when the allowance is free", func(t *testing.T) {
		t.Parallel()
		h := newRequestCoderabbitHarness(t)
		h.writePR(12, false)

		result := h.run("42")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "review-ready label")
		assertContains(t, "argv", h.argv(), "pr edit 42 --add-label review-ready")
		assertNotContains(t, "argv", h.argv(), "pr comment")
		assertContains(t, "argv", h.argv(), "issues/comments")
	})

	t.Run("allows exactly one hundred files", func(t *testing.T) {
		t.Parallel()
		h := newRequestCoderabbitHarness(t)
		h.writePR(100, false)

		result := h.run("42")

		assertStatus(t, result, 0)
		assertContains(t, "argv", h.argv(), "pr edit 42 --add-label review-ready")
	})

	t.Run("refuses more than one hundred files before checking or posting", func(t *testing.T) {
		t.Parallel()
		h := newRequestCoderabbitHarness(t)
		h.writePR(103, false)

		result := h.run("42")

		assertStatus(t, result, 4)
		assertContains(t, "stderr", result.Stderr, "103")
		assertContains(t, "stderr", result.Stderr, "100")
		assertContains(t, "stderr", result.Stderr, "Greptile")
		assertNotContains(t, "argv", h.argv(), "pr edit")
		assertNotContains(t, "argv", h.argv(), "pr comment")
		assertNotContains(t, "argv", h.argv(), "issues/comments")
	})

	t.Run("requests by comment when the label is already present", func(t *testing.T) {
		t.Parallel()
		h := newRequestCoderabbitHarness(t)
		h.writePR(12, true)

		result := h.run("42")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "comment")
		assertContains(t, "argv", h.argv(), "pr comment 42 --body @coderabbitai review")
		assertNotContains(t, "argv", h.argv(), "pr edit")
	})

	t.Run("requests by comment when asked explicitly", func(t *testing.T) {
		t.Parallel()
		h := newRequestCoderabbitHarness(t)
		h.writePR(12, false)

		result := h.run("42", "--comment")

		assertStatus(t, result, 0)
		assertContains(t, "argv", h.argv(), "pr comment 42 --body @coderabbitai review")
		assertNotContains(t, "argv", h.argv(), "pr edit")
	})

	t.Run("refuses when the hourly allowance is spent", func(t *testing.T) {
		t.Parallel()
		h := newRequestCoderabbitHarness(t)
		h.writePR(12, false)
		now := time.Now().UTC()
		older := now.Add(-20 * time.Minute).Truncate(time.Second)
		newer := now.Add(-10 * time.Minute).Truncate(time.Second)
		h.writeComments(
			coderabbitComment(
				"me",
				"@coderabbitai review",
				older.Format(time.RFC3339),
				"https://example.test/pull/1#older",
			),
			coderabbitComment(
				"me",
				"@coderabbitai full review",
				newer.Format(time.RFC3339),
				"https://example.test/pull/2#newer",
			),
		)

		result := h.run("42")

		assertStatus(t, result, 3)
		assertContains(t, "stdout", result.Stdout,
			"spent until "+older.Add(time.Hour).Format(time.RFC3339)+" (https://example.test/pull/1#older)")
		assertNotContains(t, "argv", h.argv(), "pr edit")
		assertNotContains(t, "argv", h.argv(), "pr comment")
	})

	t.Run("anchors a charged trigger at its CodeRabbit check run start", func(t *testing.T) {
		t.Parallel()
		h := newRequestCoderabbitHarness(t)
		h.writePR(12, false)
		now := time.Now().UTC()
		older := now.Add(-20 * time.Minute).Truncate(time.Second)
		newer := now.Add(-10 * time.Minute).Truncate(time.Second)
		startedAt := older.Add(43 * time.Second)
		commit := strings.Repeat("a", 40)
		h.writeComments(
			coderabbitComment(
				"me",
				"@coderabbitai review",
				older.Format(time.RFC3339),
				"https://example.test/pull/1#older",
			),
			coderabbitComment(
				"me",
				"@coderabbitai review",
				newer.Format(time.RFC3339),
				"https://example.test/pull/2#newer",
			),
		)
		h.writeReviews(1, map[string]any{
			"user":         map[string]any{"login": "coderabbitai[bot]", "type": "Bot"},
			"state":        "COMMENTED",
			"body":         "review body",
			"commit_id":    commit,
			"submitted_at": older.Add(5 * time.Minute).Format(time.RFC3339),
		})
		h.writeCheckRuns(commit, map[string]any{
			"id":           float64(1),
			"name":         "CodeRabbit",
			"status":       "completed",
			"conclusion":   "success",
			"started_at":   startedAt.Format(time.RFC3339),
			"completed_at": startedAt.Add(2 * time.Minute).Format(time.RFC3339),
			"app":          map[string]any{"slug": "coderabbitai"},
			"output":       map[string]any{"title": "Finished"},
		})
		h.writeHead(1, commit)

		result := h.run("42")

		assertStatus(t, result, 3)
		assertContains(t, "stdout", result.Stdout,
			"spent until "+startedAt.Add(time.Hour).Format(time.RFC3339)+" (https://example.test/pull/1#older)")
		assertNotContains(t, "argv", h.argv(), "pr edit")
		assertNotContains(t, "argv", h.argv(), "pr comment")
	})

	t.Run("fails when the allowance check cannot read", func(t *testing.T) {
		t.Parallel()
		h := newRequestCoderabbitHarness(t)
		h.writePR(12, false)
		if err := os.Remove(filepath.Join(h.dataDir, "events-1.json")); err != nil {
			t.Fatalf("remove events fixture: %v", err)
		}

		result := h.run("42")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "allowance check failed")
		assertContains(t, "stderr", result.Stderr, "cannot read the issue events")
		assertNotContains(t, "argv", h.argv(), "pr edit")
		assertNotContains(t, "argv", h.argv(), "pr comment")
	})

	t.Run("fails when the pull request cannot be read", func(t *testing.T) {
		t.Parallel()
		h := newRequestCoderabbitHarness(t)

		result := h.run("42")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "could not read PR #42")
		assertNotContains(t, "argv", h.argv(), "pr edit")
	})

	t.Run("fails when posting the request fails", func(t *testing.T) {
		t.Parallel()
		h := newRequestCoderabbitHarness(t)
		h.writePR(12, false)
		h.writePostError("HTTP 422: Validation Failed\n")

		result := h.run("42")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "request-coderabbit:")
		assertContains(t, "stderr", result.Stderr, "could not add the review-ready label")
		assertContains(t, "stderr", result.Stderr, "Validation Failed")
	})

	t.Run("fails when posting the comment fails", func(t *testing.T) {
		t.Parallel()
		h := newRequestCoderabbitHarness(t)
		h.writePR(12, true)
		h.writePostError("HTTP 500: Internal Server Error\n")

		result := h.run("42")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "request-coderabbit:")
		assertContains(t, "stderr", result.Stderr, "could not comment on PR #42")
		assertContains(t, "stderr", result.Stderr, "Internal Server Error")
	})

	t.Run("usage errors", func(t *testing.T) {
		t.Parallel()
		cases := map[string][]string{
			"no arguments":   {},
			"non-numeric PR": {"zero"},
			"unknown option": {"42", "--label"},
			"extra argument": {"42", "extra"},
		}
		for name, args := range cases {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				h := newRequestCoderabbitHarness(t)

				result := h.run(args...)

				assertStatus(t, result, 2)
				assertContains(t, "stderr", result.Stderr, "request-coderabbit:")
				assertNotContains(t, "argv", h.argv(), "pr edit")
				assertNotContains(t, "argv", h.argv(), "pr comment")
			})
		}
	})

	t.Run("-h prints usage", func(t *testing.T) {
		t.Parallel()
		h := newRequestCoderabbitHarness(t)

		result := h.run("-h")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "Usage:")
		assertContains(t, "stdout", result.Stdout, "devtool request-coderabbit <PR_NUMBER> [--comment]")
	})
}

type requestCoderabbitHarness struct {
	t        *testing.T
	workDir  string
	dataDir  string
	binDir   string
	argvPath string
}

func newRequestCoderabbitHarness(t *testing.T) *requestCoderabbitHarness {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		t.Fatalf("create data dir: %v", err)
	}
	h := &requestCoderabbitHarness{
		t:        t,
		workDir:  root,
		dataDir:  dataDir,
		binDir:   BinDir(t, "gh"),
		argvPath: filepath.Join(root, "argv.txt"),
	}
	h.writeComments()
	h.writeEvents()
	return h
}

func (h *requestCoderabbitHarness) run(args ...string) ScriptResult {
	h.t.Helper()
	_ = os.Remove(h.argvPath)
	return RunDevtool(h.t, h.workDir, map[string]string{
		"REQUEST_CODERABBIT_FAKE_GH": "1",
		"REQUEST_CODERABBIT_DIR":     h.dataDir,
		"GH_ARGV":                    h.argvPath,
		"PATH":                       h.binDir + string(os.PathListSeparator) + envOption("PATH"),
	}, append([]string{"request-coderabbit"}, args...)...)
}

func (h *requestCoderabbitHarness) writePR(changedFiles int, labeled bool) {
	h.t.Helper()
	labels := []map[string]any{}
	if labeled {
		labels = append(labels, map[string]any{"name": "review-ready"})
	}
	writeJSON(h.t, filepath.Join(h.dataDir, "pr.json"), map[string]any{
		"changedFiles": changedFiles,
		"labels":       labels,
		"author":       map[string]any{"login": "me"},
	})
}

func (h *requestCoderabbitHarness) writeComments(comments ...map[string]any) {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.dataDir, "comments-1.json"), append([]map[string]any{}, comments...))
}

func (h *requestCoderabbitHarness) writeEvents(events ...map[string]any) {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.dataDir, "events-1.json"), append([]map[string]any{}, events...))
}

func (h *requestCoderabbitHarness) writeReviews(pullRequest int, reviews ...map[string]any) {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.dataDir, fmt.Sprintf("pull-%d-reviews.json", pullRequest)),
		[][]map[string]any{append([]map[string]any{}, reviews...)})
}

func (h *requestCoderabbitHarness) writeCheckRuns(commit string, runs ...map[string]any) {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.dataDir, fmt.Sprintf("checkruns-%s.json", commit)),
		append([]map[string]any{}, runs...))
}

func (h *requestCoderabbitHarness) writeHead(pullRequest int, head string) {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.dataDir, fmt.Sprintf("pr-%d-head.json", pullRequest)),
		map[string]any{"headRefOid": head})
}

func (h *requestCoderabbitHarness) writePostError(message string) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.dataDir, "post-error.txt"), message)
}

func (h *requestCoderabbitHarness) argv() string {
	return readText(h.t, h.argvPath)
}

func writeExecutable(tb testing.TB, path, content string) {
	tb.Helper()
	testutil.WriteExecutable(tb, path, []byte(content))
}

// requestCoderabbitFakeGh serves the PR metadata read, the label/comment post,
// and the in-process allowance reads for request-coderabbit. It activates only
// under its own env marker.
func requestCoderabbitFakeGh(args []string) (handled bool, stdout, stderr string, status int) {
	if envOption("REQUEST_CODERABBIT_FAKE_GH") == "" || len(args) < 2 {
		return false, "", "", 0
	}
	dir := envOption("REQUEST_CODERABBIT_DIR")
	joined := strings.Join(args, " ")
	switch {
	case args[0] == "pr" && args[1] == "view" && requestsJSONField(args, "headRefOid"):
		return coderabbitAllowanceServeHead(args, dir)
	case args[0] == "pr" && args[1] == "view":
		return prReviewRecordServe(args, filepath.Join(dir, "pr.json"))
	case (args[0] == "pr" && args[1] == "edit") || (args[0] == "pr" && args[1] == "comment"):
		if message, err := os.ReadFile(filepath.Join(dir, "post-error.txt")); err == nil {
			return true, "", string(message), 1
		}
		return true, "", "", 0
	case args[0] == "api":
		return coderabbitAllowanceServe(args, dir)
	default:
		return true, "", "fake gh: unexpected call: " + joined + "\n", 1
	}
}
