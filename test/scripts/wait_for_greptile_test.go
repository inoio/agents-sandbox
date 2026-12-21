package scripts

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestWaitForGreptile drives scripts/wait-for-greptile.sh through a fake gh:
// it polls the issue comments for a greptile_summary comment whose footer names
// the requested head, prints its score and findings, writes the adoption body,
// and optionally records it.
func TestWaitForGreptile(t *testing.T) {
	t.Parallel()

	const head = "5a1edcb8985e8364b918328248b89143f85979d5"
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

		result := h.runWithFakeSleep("42", head, "--poll", "1")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "New finding")
		assertNotContains(t, "stdout", result.Stdout, "Old finding")
		if got := h.fakeSleeps(); !slices.Equal(got, []string{"1"}) {
			t.Errorf("sleep calls = %v, want one 1s poll delay", got)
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

		result := h.runWithFakeSleep("42", head, "--poll", "1")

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

	t.Run("--record posts the adoption body through pr-review-record.sh", func(t *testing.T) {
		t.Parallel()
		h := newWaitForGreptileHarness(t)
		h.writeComments(1, greptileComment(head, "2026-12-20T13:23:13Z", "Recorded finding"))

		result := h.run("42", head, "--record")

		assertStatus(t, result, 0)
		log := readText(t, h.recordLog)
		assertContains(t, "record log", log, "42 greptile "+head+" --body-file ")
		assertContains(t, "recorded body", readText(t, h.recordedBody), "Recorded finding")
		assertContains(t, "recorded body", readText(t, h.recordedBody), "Reviewed commit: "+head)
	})

	t.Run("fails when recording fails", func(t *testing.T) {
		t.Parallel()
		h := newWaitForGreptileHarness(t)
		h.writeComments(1, greptileComment(head, "2026-12-20T13:23:13Z", "Finding"))
		h.extraEnv = map[string]string{"FAKE_RECORD_STATUS": "1"}

		result := h.run("42", head, "--record")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "could not record the Greptile review")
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
			"extra argument":     {"42", head, "60", "extra"},
		}
		for name, args := range cases {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				h := newWaitForGreptileHarness(t)

				result := h.run(args...)

				assertStatus(t, result, 2)
				assertContains(t, "stderr", result.Stderr, "wait-for-greptile:")
			})
		}
	})

	t.Run("-h prints usage", func(t *testing.T) {
		t.Parallel()
		h := newWaitForGreptileHarness(t)

		result := h.run("-h")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "Usage:")
		assertContains(t, "stdout", result.Stdout, "wait-for-greptile.sh <PR> <SHA>")
	})
}

type waitForGreptileHarness struct {
	t            *testing.T
	workDir      string
	dataDir      string
	argvPath     string
	sleepLogPath string
	recordLog    string
	recordedBody string
	recordScript string
	extraEnv     map[string]string
}

func newWaitForGreptileHarness(t *testing.T) *waitForGreptileHarness {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		t.Fatalf("create data dir: %v", err)
	}
	h := &waitForGreptileHarness{
		t:            t,
		workDir:      root,
		dataDir:      dataDir,
		argvPath:     filepath.Join(root, "argv.txt"),
		sleepLogPath: filepath.Join(root, "sleep.log"),
		recordLog:    filepath.Join(root, "record.log"),
		recordedBody: filepath.Join(root, "recorded-body.md"),
		recordScript: filepath.Join(root, "fake-record.sh"),
	}
	writeExecutable(t, h.recordScript, `#!/usr/bin/env bash
printf '%s\n' "$*" > "$FAKE_RECORD_LOG"
if [[ "${4:-}" == "--body-file" && -n "${5:-}" ]]; then
  cp "$5" "$FAKE_RECORDED_BODY"
fi
printf 'pr-review-record: recorded\n'
exit "${FAKE_RECORD_STATUS:-0}"
`)
	return h
}

func (h *waitForGreptileHarness) run(args ...string) ScriptResult {
	h.t.Helper()
	_ = os.Remove(h.argvPath)
	env := map[string]string{
		"WAIT_FOR_GREPTILE_FAKE_GH": "1",
		"WAIT_FOR_GREPTILE_DIR":     h.dataDir,
		"WAIT_FOR_GREPTILE_RECORD":  h.recordScript,
		"FAKE_RECORD_LOG":           h.recordLog,
		"FAKE_RECORDED_BODY":        h.recordedBody,
		"GH_ARGV":                   h.argvPath,
		"PATH":                      BinDir(h.t, "gh") + string(os.PathListSeparator) + envOption("PATH"),
	}
	maps.Copy(env, h.extraEnv)
	return RunScript(h.t, h.workDir, env, repositoryScript(h.t, "wait-for-greptile.sh"), args...)
}

func (h *waitForGreptileHarness) runWithFakeSleep(args ...string) ScriptResult {
	h.t.Helper()
	_ = os.Remove(h.argvPath)
	_ = os.Remove(h.sleepLogPath)
	env := map[string]string{
		"WAIT_FOR_GREPTILE_FAKE_GH":      "1",
		"WAIT_FOR_GREPTILE_DIR":          h.dataDir,
		"WAIT_FOR_GREPTILE_RECORD":       h.recordScript,
		"WAIT_FOR_GREPTILE_POLL_SECONDS": "1",
		"FAKE_RECORD_LOG":                h.recordLog,
		"FAKE_RECORDED_BODY":             h.recordedBody,
		"WAIT_FOR_GREPTILE_SLEEP_LOG":    h.sleepLogPath,
		"GH_ARGV":                        h.argvPath,
		"PATH": BinDir(h.t, "gh") + string(os.PathListSeparator) +
			BinDir(h.t, "sleep") + string(os.PathListSeparator) + envOption("PATH"),
	}
	maps.Copy(env, h.extraEnv)
	return RunScript(h.t, h.workDir, env, repositoryScript(h.t, "wait-for-greptile.sh"), args...)
}

func (h *waitForGreptileHarness) fakeSleeps() []string {
	h.t.Helper()
	data, err := os.ReadFile(h.sleepLogPath)
	if err != nil {
		return nil
	}
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "\n")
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

// waitForGreptileFakeGh serves the issue-comment read for the Greptile waiter.
func waitForGreptileFakeGh(args []string) (handled bool, stdout, stderr string, status int) {
	if envOption("WAIT_FOR_GREPTILE_FAKE_GH") == "" || len(args) < 2 {
		return false, "", "", 0
	}
	if args[0] != "api" || !strings.Contains(strings.Join(args, " "), "/issues/") {
		return false, "", "", 0
	}
	dir := envOption("WAIT_FOR_GREPTILE_DIR")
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
