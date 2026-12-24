package scripts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWaitForGreptile drives `devtool wait-for-greptile` through a fake gh: it
// polls the issue comments for a greptile_summary comment whose footer names
// the requested head, prints its score and findings, writes the adoption body,
// and records it in-process through pr-review-record.
func TestWaitForGreptile(t *testing.T) {
	t.Parallel()

	const head = "5a1edcb8985e8364b918328248b89143f85979a1"
	const otherHead = "1111111111111111111111111111111111111111"

	t.Run("finds the in-place-updated summary for the head and prints it", func(t *testing.T) {
		t.Parallel()
		h := newWaitForGreptileHarness(t)
		h.writeComments(1,
			greptileComment(otherHead, "2026-12-20T11:15:53Z", "Old finding"),
			greptileComment(head, "2026-12-20T13:23:13Z", "Stream switch loses notification events"),
			map[string]any{"user": map[string]any{"login": "human"}, "body": "chat"},
		)

		result := h.run("42", head)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "Confidence score: 5/5")
		assertContains(t, "stdout", result.Stdout, "Reviewed commit: "+head)
		assertContains(t, "stdout", result.Stdout, "Stream switch loses notification events")
		assertNotContains(t, "stdout", result.Stdout, "Old finding")
		assertContains(t, "stderr", result.Stderr, "Greptile summary for "+head)
		assertContains(t, "stderr", result.Stderr, "confidence 5/5")
	})

	t.Run("writes the adoption body to a file", func(t *testing.T) {
		t.Parallel()
		h := newWaitForGreptileHarness(t)
		h.writeComments(1, greptileComment(head, "2026-12-20T13:23:13Z", "Fix the parser"))
		bodyPath := filepath.Join(h.workDir, "adoption.md")

		result := h.run("42", head, "--body-file", bodyPath)

		assertStatus(t, result, 0)
		body := readText(t, bodyPath)
		assertContains(t, "body", body, "## Greptile review")
		assertContains(t, "body", body, "Confidence score: 5/5")
		assertContains(t, "body", body, "Reviewed commit: "+head)
		assertContains(t, "body", body, "Fix the parser")
		assertNotContains(t, "body", body, "<!-- greptile_summary -->")
	})

	t.Run("falls back to the marker-only confidence score", func(t *testing.T) {
		t.Parallel()
		h := newWaitForGreptileHarness(t)
		comment := greptileComment(head, "2026-12-20T13:23:13Z", "Marker-only finding")
		comment["body"] = "<!-- greptile_summary -->\n\nMarker-only body.\n\n" +
			"<!-- greptile_confidence_score:4 -->\n\n" +
			"<sub>Last reviewed commit: [\"fix\"](https://example.test/commit/" + head + ")</sub>"
		h.writeComments(1, comment)

		result := h.run("42", head)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "Confidence score: 4")
	})

	t.Run("fails when the body file cannot be written", func(t *testing.T) {
		t.Parallel()
		h := newWaitForGreptileHarness(t)
		h.writeComments(1, greptileComment(head, "2026-12-20T13:23:13Z", "Finding"))

		result := h.run("42", head, "--body-file", filepath.Join(h.workDir, "missing", "adoption.md"))

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "could not write body file")
	})

	t.Run("polls until the existing comment is updated for the head", func(t *testing.T) {
		t.Parallel()
		h := newWaitForGreptileHarness(t)
		h.writeComments(1, greptileComment(otherHead, "2026-12-20T11:15:53Z", "Old finding"))
		h.writeComments(2, greptileComment(head, "2026-12-20T13:23:13Z", "New finding"))

		result := h.run("42", head, "--poll", "1")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "New finding")
		assertNotContains(t, "stdout", result.Stdout, "Old finding")
		if got := readText(t, filepath.Join(h.dataDir, "read-count")); strings.TrimSpace(got) != "2" {
			t.Errorf("comment reads = %q, want 2", got)
		}
	})

	t.Run("picks the latest matching summary when several reference the head", func(t *testing.T) {
		t.Parallel()
		h := newWaitForGreptileHarness(t)
		h.writeComments(1,
			greptileComment(head, "2026-12-20T11:00:00Z", "Earlier finding"),
			greptileComment(head, "2026-12-20T13:00:00Z", "Later finding"),
		)

		result := h.run("42", head)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "Later finding")
		assertNotContains(t, "stdout", result.Stdout, "Earlier finding")
	})

	t.Run("ignores a summary whose footer names another commit", func(t *testing.T) {
		t.Parallel()
		h := newWaitForGreptileHarness(t)
		h.writeComments(1, greptileComment(otherHead, "2026-12-20T13:00:00Z", "Wrong commit finding"))

		result := h.run("42", head, "0")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "no Greptile summary for "+head)
		assertNotContains(t, "stdout", result.Stdout, "Wrong commit finding")
	})

	t.Run("ignores a forged summary from another author at the head", func(t *testing.T) {
		t.Parallel()
		h := newWaitForGreptileHarness(t)
		forged := greptileComment(head, "2026-12-20T13:00:00Z", "Forged finding")
		forged["user"] = map[string]any{"login": "attacker"}
		h.writeComments(1, forged)

		result := h.run("42", head, "0")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "no Greptile summary for "+head)
		assertNotContains(t, "stdout", result.Stdout, "Forged finding")
	})

	t.Run("retries a transient comment-read failure", func(t *testing.T) {
		t.Parallel()
		h := newWaitForGreptileHarness(t)
		h.writeCommentsError(1, "HTTP 502: Bad Gateway\n")
		h.writeComments(2, greptileComment(head, "2026-12-20T13:23:13Z", "Finding after retry"))

		result := h.run("42", head, "--poll", "1")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "Finding after retry")
		assertContains(t, "stderr", result.Stderr, "could not read the issue comments")
	})

	t.Run("times out on persistent read failures", func(t *testing.T) {
		t.Parallel()
		h := newWaitForGreptileHarness(t)
		h.writeCommentsErrorAlways("HTTP 502: Bad Gateway\n")

		result := h.run("42", head, "1", "--poll", "1")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "timed out after 1s")
	})

	t.Run("--record posts the adoption body through pr-review-record", func(t *testing.T) {
		t.Parallel()
		h := newWaitForGreptileHarness(t)
		h.writeComments(1, greptileComment(head, "2026-12-20T13:23:13Z", "Recorded finding"))

		result := h.run("42", head, "--record")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "pr-review-record: PR #42: posted greptile record at "+head)
		assertContains(t, "argv", h.argv(), "pr review 42 --comment --body-file ")
		posted := readText(t, filepath.Join(h.dataDir, "posted-body"))
		assertContains(t, "posted body", posted, "<!-- review-record source=greptile sha="+head+" -->")
		assertContains(t, "posted body", posted, "Recorded finding")
		assertContains(t, "posted body", posted, "Reviewed commit: "+head)
	})

	t.Run("fails when recording fails", func(t *testing.T) {
		t.Parallel()
		h := newWaitForGreptileHarness(t)
		h.writeComments(1, greptileComment(head, "2026-12-20T13:23:13Z", "Finding"))
		writeDoc(t, filepath.Join(h.dataDir, "post-error.txt"), "HTTP 422: Validation Failed\n")

		result := h.run("42", head, "--record")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "could not record the Greptile review")
		assertContains(t, "stderr", result.Stderr, "Validation Failed")
	})

	t.Run("usage errors", func(t *testing.T) {
		t.Parallel()
		cases := map[string][]string{
			"no arguments":       {},
			"no head":            {"42"},
			"bad PR":             {"zero", head},
			"short head":         {"42", "abc123"},
			"bad timeout":        {"42", head, "soon"},
			"unknown option":     {"42", head, "--fast"},
			"body file no value": {"42", head, "--body-file"},
			"poll no value":      {"42", head, "--poll"},
			"zero poll":          {"42", head, "--poll", "0"},
			"extra argument":     {"42", head, "60", "extra"},
		}
		for name, args := range cases {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				h := newWaitForGreptileHarness(t)

				result := h.run(args...)

				assertStatus(t, result, 2)
				assertContains(t, "stderr", result.Stderr, "wait-for-greptile:")
				assertContains(t, "stderr", result.Stderr, "Usage:")
			})
		}
	})

	t.Run("-h prints usage", func(t *testing.T) {
		t.Parallel()
		h := newWaitForGreptileHarness(t)

		result := h.run("-h")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "Usage:")
		assertContains(t, "stdout", result.Stdout, "devtool wait-for-greptile <PR> <SHA>")
		assertContains(t, "stdout", result.Stdout, "Exit status:")
	})
}

type waitForGreptileHarness struct {
	t        *testing.T
	workDir  string
	dataDir  string
	binDir   string
	argvPath string
}

func newWaitForGreptileHarness(t *testing.T) *waitForGreptileHarness {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		t.Fatalf("create data dir: %v", err)
	}
	h := &waitForGreptileHarness{
		t:        t,
		workDir:  root,
		dataDir:  dataDir,
		binDir:   BinDir(t, "gh"),
		argvPath: filepath.Join(root, "argv.txt"),
	}
	h.writeHead(waitForGreptileHead)
	writeJSON(t, filepath.Join(dataDir, "user.json"), map[string]any{"login": "loop-bot"})
	writeJSON(t, filepath.Join(dataDir, "reviews.json"), []any{})
	return h
}

const waitForGreptileHead = "5a1edcb8985e8364b918328248b89143f85979a1"

func (h *waitForGreptileHarness) run(args ...string) ScriptResult {
	h.t.Helper()
	_ = os.Remove(h.argvPath)
	return RunDevtool(h.t, h.workDir, map[string]string{
		"WAIT_FOR_GREPTILE_FAKE_GH": "1",
		"WAIT_FOR_GREPTILE_DIR":     h.dataDir,
		"GH_ARGV":                   h.argvPath,
		"PATH":                      h.binDir + string(os.PathListSeparator) + envOption("PATH"),
	}, append([]string{"wait-for-greptile"}, args...)...)
}

func (h *waitForGreptileHarness) argv() string {
	return readText(h.t, h.argvPath)
}

func (h *waitForGreptileHarness) writeHead(sha string) {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.dataDir, "head.json"), map[string]any{"headRefOid": sha})
}

func (h *waitForGreptileHarness) writeComments(read int, comments ...map[string]any) {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.dataDir, "comments-"+itoa(read)+".json"), comments)
}

func (h *waitForGreptileHarness) writeCommentsError(read int, message string) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.dataDir, "comments-"+itoa(read)+".error"), message)
}

func (h *waitForGreptileHarness) writeCommentsErrorAlways(message string) {
	h.t.Helper()
	writeDoc(h.t, filepath.Join(h.dataDir, "comments.error"), message)
}

func greptileComment(sha, updatedAt, finding string) map[string]any {
	body := "<!-- greptile_summary -->\n\n" +
		"<h2>Confidence Score: 5/5<a href=\"https://example.test\">Retrigger</a></h2>\n\n" +
		"**[High impact]** The PR appears safe to merge.\n\n" +
		"<h2>Findings</h2>\n\n" +
		"1. **" + finding + "** <a href=\"https://example.test/thread\">▶</a>\n\n" +
		"<details><summary><h3>Summary</h3></summary>\n\nSummary text.\n</details>\n\n" +
		"<!-- greptile_confidence_score:5 -->\n\n" +
		"<sub>Reviews (2) · Last reviewed commit: [\"fix\"](https://github.com/inoio/agents-sandbox/commit/" +
		sha + ") · [Reviewed by Greptile v5](https://www.greptile.com)</sub>"
	return map[string]any{
		"user":       map[string]any{"login": "greptile-apps[bot]"},
		"body":       body,
		"created_at": "2026-12-20T11:00:00Z",
		"updated_at": updatedAt,
	}
}

// waitForGreptileFakeGh serves the Greptile waiter's issue-comment reads and
// the in-process pr-review-record reads and post. It activates only when its
// own tests set WAIT_FOR_GREPTILE_FAKE_GH.
func waitForGreptileFakeGh(args []string) (handled bool, stdout, stderr string, status int) {
	if envOption("WAIT_FOR_GREPTILE_FAKE_GH") == "" || len(args) < 2 {
		return false, "", "", 0
	}
	dir := envOption("WAIT_FOR_GREPTILE_DIR")
	joined := strings.Join(args, " ")
	switch {
	case args[0] == "api" && strings.HasPrefix(args[1], "repos/{owner}/{repo}/issues/") &&
		strings.HasSuffix(args[1], "/comments"):
		return waitForGreptileFakeComments(dir)
	case args[0] == "api" && args[1] == "user":
		return waitForGreptileServeFile(dir, "user.json", "{\"login\":\"loop-bot\"}\n")
	case args[0] == "api" && strings.Contains(joined, "/reviews"):
		return waitForGreptileServeSlurped(dir, "reviews.json", "[]")
	case args[0] == "pr" && args[1] == "view":
		return waitForGreptileServeFile(dir, "head.json", "{\"headRefOid\":\""+waitForGreptileHead+"\"}\n")
	case args[0] == "pr" && args[1] == "review":
		return waitForGreptileRecordPost(args, dir)
	default:
		return true, "", "fake gh: unexpected call: " + joined + "\n", 1
	}
}

func waitForGreptileFakeComments(dir string) (bool, string, string, int) {
	read, err := waitForChecksBumpCount(filepath.Join(dir, "read-count"))
	if err != nil {
		return true, "", "fake gh: record comment read: " + err.Error() + "\n", 1
	}
	if message := waitForChecksReadOptional(filepath.Join(dir, "comments.error")); message != "" {
		return true, "", message, 1
	}
	if message := waitForChecksReadOptional(filepath.Join(dir, "comments-"+itoa(read)+".error")); message != "" {
		return true, "", message, 1
	}
	data, err := os.ReadFile(filepath.Join(dir, "comments-"+itoa(read)+".json"))
	if err != nil {
		return true, "", "fake gh: read comments: " + err.Error() + "\n", 1
	}
	return true, "[" + string(data) + "]\n", "", 0
}

func waitForGreptileServeFile(dir, name, fallback string) (bool, string, string, int) {
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err == nil {
		return true, string(data), "", 0
	}
	if os.IsNotExist(err) {
		return true, fallback, "", 0
	}
	return true, "", "fake gh: " + err.Error() + "\n", 1
}

func waitForGreptileServeSlurped(dir, name, fallback string) (bool, string, string, int) {
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err == nil {
		return true, "[" + string(data) + "]\n", "", 0
	}
	if os.IsNotExist(err) {
		return true, "[" + fallback + "]\n", "", 0
	}
	return true, "", "fake gh: " + err.Error() + "\n", 1
}

func waitForGreptileRecordPost(args []string, dir string) (bool, string, string, int) {
	bodyPath := ""
	for index := 0; index+1 < len(args); index++ {
		if args[index] == "--body-file" {
			bodyPath = args[index+1]
			break
		}
	}
	if bodyPath == "" {
		return true, "", "fake gh: post without --body-file\n", 1
	}
	body, err := os.ReadFile(bodyPath)
	if err != nil {
		return true, "", "fake gh: read body file: " + err.Error() + "\n", 1
	}
	if err := os.WriteFile(filepath.Join(dir, "posted-body"), body, 0o600); err != nil {
		return true, "", "fake gh: record posted body: " + err.Error() + "\n", 1
	}
	if message, err := os.ReadFile(filepath.Join(dir, "post-error.txt")); err == nil {
		return true, "", string(message), 1
	}
	return true, "", "", 0
}
