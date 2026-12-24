package scripts

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestCoderabbitAllowance drives `devtool coderabbit-allowance` through a fake
// gh that serves the account, the issue comments, and the issue events.
func TestCoderabbitAllowance(t *testing.T) {
	t.Parallel()
	recent := time.Now().UTC().Add(-10 * time.Minute)
	stale := time.Now().UTC().Add(-90 * time.Minute)
	stamp := func(at time.Time) string { return at.Format(time.RFC3339) }

	t.Run("is free without a trigger in the last hour", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitAllowanceHarness(t)
		h.writeComments(
			coderabbitComment("me", "@coderabbitai review", stamp(stale), "https://example.test/pull/1#old"),
			coderabbitComment(
				"someone",
				"@coderabbitai full review",
				stamp(recent),
				"https://example.test/pull/2#theirs",
			),
			coderabbitComment("me", "looks good", stamp(recent), "https://example.test/pull/3#chat"),
		)
		h.writeEvents(
			coderabbitLabelEvent("me", "review-ready", stamp(stale), "https://example.test/pull/4"),
			coderabbitLabelEvent("me", "documentation", stamp(recent), "https://example.test/pull/5"),
		)

		result := h.run()

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "coderabbit-allowance: free - request CodeRabbit")
	})

	t.Run("is free with one trigger in the last hour", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitAllowanceHarness(t)
		h.writeComments(
			coderabbitComment("me", "@coderabbitai review", stamp(stale), "https://example.test/pull/89#stale"),
			coderabbitComment("me", "@coderabbitai review", stamp(recent), "https://example.test/pull/90#c"),
		)
		h.writeEvents()

		result := h.run()

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "coderabbit-allowance: free - request CodeRabbit")
	})

	t.Run("is spent by two review request comments and names the older one", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitAllowanceHarness(t)
		older := recent.Add(-20 * time.Minute)
		h.writeComments(
			coderabbitComment("me", "@coderabbitai review", stamp(older), "https://example.test/pull/6#old"),
			coderabbitComment("me", "@coderabbitai full review", stamp(recent), "https://example.test/pull/6#c"),
		)
		h.writeEvents()

		result := h.run()

		assertStatus(t, result, 3)
		assertContains(t, "stdout", result.Stdout,
			"spent until "+older.Add(time.Hour).Format(time.RFC3339)+" (https://example.test/pull/6#old)")
		assertContains(t, "stdout", result.Stdout, "request Greptile with @greptileai or run a delegated round")
	})

	t.Run("is spent by a review-ready label counted beside a comment", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitAllowanceHarness(t)
		earlier := recent.Add(-20 * time.Minute)
		h.writeComments(
			coderabbitComment("me", "@coderabbitai review", stamp(earlier), "https://example.test/pull/7#c"),
		)
		h.writeEvents(coderabbitLabelEvent("me", "review-ready", stamp(recent), "https://example.test/pull/8"))

		result := h.run()

		assertStatus(t, result, 3)
		assertContains(t, "stdout", result.Stdout,
			"spent until "+earlier.Add(time.Hour).Format(time.RFC3339)+" (https://example.test/pull/7#c)")
	})

	t.Run("stays spent until the second-newest trigger leaves the hour", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitAllowanceHarness(t)
		oldest := recent.Add(-30 * time.Minute)
		middle := recent.Add(-20 * time.Minute)
		h.writeComments(
			coderabbitComment("me", "@coderabbitai review", stamp(oldest), "https://example.test/pull/91#oldest"),
			coderabbitComment("me", "@coderabbitai review", stamp(middle), "https://example.test/pull/92#middle"),
			coderabbitComment("me", "@coderabbitai review", stamp(recent), "https://example.test/pull/93#newest"),
		)
		h.writeEvents()

		result := h.run()

		assertStatus(t, result, 3)
		assertContains(t, "stdout", result.Stdout,
			"spent until "+middle.Add(time.Hour).Format(time.RFC3339)+" (https://example.test/pull/92#middle)")
	})

	t.Run("is spent by triggers past a full first page", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitAllowanceHarness(t)
		h.writeComments()
		others := make([]map[string]any, 100)
		for index := range others {
			others[index] = coderabbitLabelEvent(
				"someone",
				"review-ready",
				stamp(recent),
				"https://example.test/pull/9",
			)
		}
		h.writeEvents(others...)
		older := recent.Add(-20 * time.Minute)
		h.writePage("events", 2,
			coderabbitLabelEvent("me", "review-ready", stamp(older), "https://example.test/pull/10"),
			coderabbitLabelEvent("me", "review-ready", stamp(recent), "https://example.test/pull/10b"))

		result := h.run()

		assertStatus(t, result, 3)
		assertContains(t, "stdout", result.Stdout,
			"spent until "+older.Add(time.Hour).Format(time.RFC3339)+" (https://example.test/pull/10)")
	})

	t.Run("stops paging at a page that reaches past the hour", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitAllowanceHarness(t)
		h.writeComments()
		older := make([]map[string]any, 100)
		for index := range older {
			older[index] = coderabbitLabelEvent(
				"someone",
				"documentation",
				stamp(stale),
				"https://example.test/pull/11",
			)
		}
		h.writeEvents(older...)
		h.writePage("events", 2,
			coderabbitLabelEvent("me", "review-ready", stamp(recent), "https://example.test/pull/12"),
			coderabbitLabelEvent("me", "review-ready", stamp(recent), "https://example.test/pull/13"))

		result := h.run()

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "coderabbit-allowance: free - request CodeRabbit")
	})

	t.Run("ignores a request inside code", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitAllowanceHarness(t)
		h.writeComments(
			coderabbitComment("me", "Request it with:\n\n```\n@coderabbitai review\n```\n",
				stamp(recent), "https://example.test/pull/12#fenced"),
			coderabbitComment("me", "Comment `@coderabbitai full review` when ready.",
				stamp(recent), "https://example.test/pull/13#inline"),
			coderabbitComment(
				"me",
				"~~~\n@coderabbitai review\n~~~",
				stamp(recent),
				"https://example.test/pull/15#tilde",
			),
			coderabbitComment("me", "Request it with:\n\n    @coderabbitai review\n",
				stamp(recent), "https://example.test/pull/16#indented"),
		)
		h.writeEvents()

		result := h.run()

		assertStatus(t, result, 0)
	})

	t.Run("ignores activity on an issue", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitAllowanceHarness(t)
		h.writeComments(
			coderabbitComment("me", "@coderabbitai review", stamp(recent), "https://example.test/issues/17#c"),
		)
		issueLabel := coderabbitLabelEvent("me", "review-ready", stamp(recent), "https://example.test/issues/18")
		delete(issueLabel["issue"].(map[string]any), "pull_request")
		h.writeEvents(issueLabel)

		result := h.run()

		assertStatus(t, result, 0)
	})

	t.Run("counts a request after a closed fence", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitAllowanceHarness(t)
		earlier := recent.Add(-20 * time.Minute)
		h.writeComments(
			coderabbitComment("me", "```\nmake check\n```\n@coderabbitai review",
				stamp(earlier), "https://example.test/pull/19#c"),
			coderabbitComment("me", "@coderabbitai review",
				stamp(recent), "https://example.test/pull/20#c"),
		)
		h.writeEvents()

		result := h.run()

		assertStatus(t, result, 3)
		assertContains(t, "stdout", result.Stdout,
			"spent until "+earlier.Add(time.Hour).Format(time.RFC3339)+" (https://example.test/pull/19#c)")
	})

	t.Run("counts a request beside a code example", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitAllowanceHarness(t)
		earlier := recent.Add(-20 * time.Minute)
		h.writeComments(
			coderabbitComment("me", "Run `make check` first.\n\n@coderabbitai review",
				stamp(earlier), "https://example.test/pull/14#c"),
			coderabbitComment("me", "@coderabbitai review",
				stamp(recent), "https://example.test/pull/15#c"),
		)
		h.writeEvents()

		result := h.run()

		assertStatus(t, result, 3)
		assertContains(t, "stdout", result.Stdout,
			"spent until "+earlier.Add(time.Hour).Format(time.RFC3339)+" (https://example.test/pull/14#c)")
	})

	t.Run("fails when a read fails", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitAllowanceHarness(t)
		h.writeComments()

		result := h.run()

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "cannot read the issue events")
	})

	t.Run("refuses arguments", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitAllowanceHarness(t)

		assertStatus(t, h.run("1207"), 2)
	})
}

type coderabbitAllowanceHarness struct {
	t       *testing.T
	binDir  string
	workDir string
	dataDir string
}

func newCoderabbitAllowanceHarness(t *testing.T) *coderabbitAllowanceHarness {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		t.Fatalf("create data dir: %v", err)
	}
	return &coderabbitAllowanceHarness{t: t, binDir: BinDir(t, "gh"), workDir: root, dataDir: dataDir}
}

func (h *coderabbitAllowanceHarness) run(args ...string) ScriptResult {
	h.t.Helper()
	return RunDevtool(h.t, h.workDir, map[string]string{
		"CODERABBIT_ALLOWANCE_FAKE_GH": h.dataDir,
		"PATH":                         h.binDir + string(os.PathListSeparator) + envOption("PATH"),
	}, append([]string{"coderabbit-allowance"}, args...)...)
}

func (h *coderabbitAllowanceHarness) writeComments(comments ...map[string]any) {
	h.t.Helper()
	h.writePage("comments", 1, comments...)
}

func (h *coderabbitAllowanceHarness) writeEvents(events ...map[string]any) {
	h.t.Helper()
	h.writePage("events", 1, events...)
}

func (h *coderabbitAllowanceHarness) writePage(listing string, page int, records ...map[string]any) {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.dataDir, fmt.Sprintf("%s-%d.json", listing, page)),
		append([]map[string]any{}, records...))
}

func coderabbitComment(login, body, createdAt, url string) map[string]any {
	return map[string]any{
		"user": map[string]any{"login": login}, "body": body, "created_at": createdAt, "html_url": url,
	}
}

func coderabbitLabelEvent(login, label, createdAt, url string) map[string]any {
	return map[string]any{
		"event": "labeled", "label": map[string]any{"name": label}, "actor": map[string]any{"login": login},
		"created_at": createdAt,
		"issue":      map[string]any{"html_url": url, "pull_request": map[string]any{"html_url": url}},
	}
}

// coderabbitAllowanceFakeGh serves the account as "me" and each comment and
// event page from its file, <listing>-<page>.json; a missing first page fails
// the read and a missing later page is empty. It activates only when its own
// tests set CODERABBIT_ALLOWANCE_FAKE_GH.
func coderabbitAllowanceFakeGh(args []string) (handled bool, stdout, stderr string, status int) {
	dataDir := envOption("CODERABBIT_ALLOWANCE_FAKE_GH")
	if dataDir == "" {
		return false, "", "", 0
	}
	return coderabbitAllowanceServe(args, dataDir)
}

func coderabbitAllowanceServe(args []string, dataDir string) (bool, string, string, int) {
	if len(args) < 2 || args[0] != "api" {
		return true, "", "fake gh: unexpected call: " + strings.Join(args, " ") + "\n", 1
	}
	var listing string
	switch {
	case args[1] == "user":
		return true, "{\"login\":\"me\"}\n", "", 0
	case strings.HasPrefix(args[1], "repos/{owner}/{repo}/issues/comments?"):
		listing = "comments"
	case strings.HasPrefix(args[1], "repos/{owner}/{repo}/issues/events?"):
		listing = "events"
	default:
		return true, "", "fake gh: unexpected api path: " + args[1] + "\n", 1
	}
	page := coderabbitAllowancePageParameter.FindStringSubmatch(args[1])
	if page == nil {
		return true, "", "fake gh: no page parameter: " + args[1] + "\n", 1
	}
	data, err := os.ReadFile(filepath.Join(dataDir, listing+"-"+page[1]+".json"))
	switch {
	case err == nil:
		return true, string(data), "", 0
	case page[1] != "1" && errors.Is(err, os.ErrNotExist):
		return true, "[]\n", "", 0
	default:
		return true, "", "fake gh: " + err.Error() + "\n", 1
	}
}

var coderabbitAllowancePageParameter = regexp.MustCompile(`[?&]page=([0-9]+)(?:&|$)`)
