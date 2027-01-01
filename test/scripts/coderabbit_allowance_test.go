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

	t.Run("ignores a review-ready label filtered out by the repository configuration", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitAllowanceHarness(t)
		h.writeComments()
		h.writeEvents(
			coderabbitLabelEvent("me", "review-ready", stamp(recent.Add(-20*time.Minute)),
				"https://example.test/pull/8"),
			coderabbitLabelEvent("me", "review-ready", stamp(recent), "https://example.test/pull/8"),
		)
		h.writePull(8, "me", true, "main")

		result := h.run()

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "coderabbit-allowance: free - request CodeRabbit")
	})

	t.Run("counts a review-ready label on a stacked base", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitAllowanceHarness(t)
		older := recent.Add(-20 * time.Minute)
		h.writeComments(
			coderabbitComment("me", "@coderabbitai review", stamp(recent), "https://example.test/pull/13#c"),
		)
		h.writeEvents(coderabbitLabelEvent("me", "review-ready", stamp(older), "https://example.test/pull/12"))
		h.writePull(12, "me", false, "feat/stack-lower")

		result := h.run()

		assertStatus(t, result, 3)
		assertContains(t, "stdout", result.Stdout,
			"spent until "+older.Add(time.Hour).Format(time.RFC3339)+" (https://example.test/pull/12)")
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
				"documentation",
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

	t.Run("stops paging at a page that reaches past the lookback", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitAllowanceHarness(t)
		h.writeComments()
		lookbackStale := time.Now().UTC().Add(-25 * time.Hour)
		older := make([]map[string]any, 100)
		for index := range older {
			older[index] = coderabbitLabelEvent(
				"someone",
				"documentation",
				stamp(lookbackStale),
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

	t.Run("anchors a charged trigger at its CodeRabbit check run start", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitAllowanceHarness(t)
		recent := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Second)
		triggerAt := recent.Add(-20 * time.Minute)
		startedAt := triggerAt.Add(43 * time.Second)
		commit := strings.Repeat("a", 40)
		h.writeComments(
			coderabbitComment("me", "@coderabbitai review", stamp(triggerAt), "https://example.test/pull/6#a"),
			coderabbitComment("me", "@coderabbitai review", stamp(recent), "https://example.test/pull/7#b"),
		)
		h.writeEvents()
		h.writeReviews(6, map[string]any{
			"user":         map[string]any{"login": "coderabbitai[bot]", "type": "Bot"},
			"state":        "COMMENTED",
			"body":         "review body",
			"commit_id":    commit,
			"submitted_at": stamp(triggerAt.Add(5 * time.Minute)),
		})
		h.writeCheckRuns(commit, map[string]any{
			"id":           float64(1),
			"name":         "CodeRabbit",
			"status":       "completed",
			"conclusion":   "success",
			"started_at":   stamp(startedAt),
			"completed_at": stamp(startedAt.Add(2 * time.Minute)),
			"app":          map[string]any{"slug": "coderabbitai"},
			"output":       map[string]any{"title": "Finished"},
		})
		h.writeHead(6, commit)

		result := h.run()

		assertStatus(t, result, 3)
		assertContains(t, "stdout", result.Stdout,
			"spent until "+startedAt.Add(time.Hour).Format(time.RFC3339)+" (https://example.test/pull/6#a)")
	})

	t.Run("evaluates the named pull request author's pool", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitAllowanceHarness(t)
		earlier := recent.Add(-20 * time.Minute)
		h.writeComments(
			coderabbitComment("me", "@coderabbitai review", stamp(earlier), "https://example.test/pull/90#a"),
			coderabbitComment("me", "@coderabbitai review", stamp(recent), "https://example.test/pull/90#b"),
		)
		h.writeEvents()
		h.writePullAuthor(90, "other")

		free := h.run()
		assertStatus(t, free, 0)
		assertContains(t, "stdout", free.Stdout, "coderabbit-allowance: free - request CodeRabbit")

		spent := h.run("90")
		assertStatus(t, spent, 3)
		assertContains(t, "stdout", spent.Stdout,
			"spent until "+earlier.Add(time.Hour).Format(time.RFC3339)+" (https://example.test/pull/90#a)")
	})

	t.Run("refuses a non-numeric argument", func(t *testing.T) {
		t.Parallel()
		h := newCoderabbitAllowanceHarness(t)

		assertStatus(t, h.run("zero"), 2)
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
	if _, err := os.ReadFile(filepath.Join(repositoryRoot(h.t), ".coderabbit.yaml")); err != nil {
		h.t.Fatalf("track CodeRabbit configuration input: %v", err)
	}
	return RunDevtool(h.t, h.workDir, map[string]string{
		"CODERABBIT_ALLOWANCE_FAKE_GH": h.dataDir,
		"DEVTOOL_REPO_ROOT":            repositoryRoot(h.t),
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

func (h *coderabbitAllowanceHarness) writePullAuthor(pullRequest int, login string) {
	h.t.Helper()
	h.writePull(pullRequest, login, false, "main")
}

func (h *coderabbitAllowanceHarness) writePull(
	pullRequest int,
	login string,
	draft bool,
	base string,
) {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.dataDir, fmt.Sprintf("pull-%d-author.json", pullRequest)),
		map[string]any{
			"user":  map[string]any{"login": login},
			"draft": draft,
			"base":  map[string]any{"ref": base},
		})
}

func (h *coderabbitAllowanceHarness) writeReviews(pullRequest int, reviews ...map[string]any) {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.dataDir, fmt.Sprintf("pull-%d-reviews.json", pullRequest)),
		[][]map[string]any{append([]map[string]any{}, reviews...)})
}

func (h *coderabbitAllowanceHarness) writeCheckRuns(commit string, runs ...map[string]any) {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.dataDir, fmt.Sprintf("checkruns-%s.json", commit)),
		append([]map[string]any{}, runs...))
}

func (h *coderabbitAllowanceHarness) writeHead(pullRequest int, head string) {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.dataDir, fmt.Sprintf("pr-%d-head.json", pullRequest)),
		map[string]any{"headRefOid": head})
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
	if handled, stdout, stderr, status := coderabbitAllowanceServeHead(args, dataDir); handled {
		return true, stdout, stderr, status
	}
	if len(args) == 4 && args[0] == "repo" && args[1] == "view" &&
		args[2] == "--json" && args[3] == "defaultBranchRef" {
		return true, "{\"defaultBranchRef\":{\"name\":\"main\"}}\n", "", 0
	}
	if len(args) < 2 || args[0] != "api" {
		return true, "", "fake gh: unexpected call: " + strings.Join(args, " ") + "\n", 1
	}
	var listing string
	switch {
	case args[1] == "user":
		return true, "{\"login\":\"me\"}\n", "", 0
	case coderabbitAllowanceCheckRunsPattern.MatchString(args[1]):
		match := coderabbitAllowanceCheckRunsPattern.FindStringSubmatch(args[1])
		commit := match[1]
		page := coderabbitAllowancePageParameter.FindStringSubmatch(args[1])
		runs := "[]"
		if page != nil && page[1] == "1" {
			data, err := os.ReadFile(filepath.Join(dataDir, fmt.Sprintf("checkruns-%s.json", commit)))
			if err == nil {
				runs = strings.TrimSpace(string(data))
			} else if !errors.Is(err, os.ErrNotExist) {
				return true, "", "fake gh: " + err.Error() + "\n", 1
			}
		}
		return true, `{"total_count":0,"check_runs":` + runs + "}\n", "", 0
	case strings.HasPrefix(args[1], "repos/{owner}/{repo}/issues/comments?"):
		listing = "comments"
	case strings.HasPrefix(args[1], "repos/{owner}/{repo}/issues/events?"):
		listing = "events"
	case coderabbitAllowancePullAuthorPattern.MatchString(args[1]):
		number := coderabbitAllowancePullNumber(coderabbitAllowancePullAuthorPattern, args[1])
		data, err := os.ReadFile(filepath.Join(dataDir, fmt.Sprintf("pull-%s-author.json", number)))
		if errors.Is(err, os.ErrNotExist) {
			return true, "{\"user\":{\"login\":\"me\"},\"draft\":false,\"base\":{\"ref\":\"main\"}}\n", "", 0
		}
		if err != nil {
			return true, "", "fake gh: " + err.Error() + "\n", 1
		}
		return true, string(data), "", 0
	case coderabbitAllowancePullCommentsPattern.MatchString(args[1]):
		number := coderabbitAllowancePullNumber(coderabbitAllowancePullCommentsPattern, args[1])
		return coderabbitAllowanceSlurped(dataDir, fmt.Sprintf("pull-%s-comments.json", number))
	case coderabbitAllowancePullReviewsPattern.MatchString(args[1]):
		number := coderabbitAllowancePullNumber(coderabbitAllowancePullReviewsPattern, args[1])
		return coderabbitAllowanceSlurped(dataDir, fmt.Sprintf("pull-%s-reviews.json", number))
	case coderabbitAllowanceTimelinePattern.MatchString(args[1]):
		number := coderabbitAllowancePullNumber(coderabbitAllowanceTimelinePattern, args[1])
		return coderabbitAllowanceSlurped(dataDir, fmt.Sprintf("pull-%s-timeline.json", number))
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

func coderabbitAllowanceServeHead(args []string, dataDir string) (bool, string, string, int) {
	if len(args) < 5 || args[0] != "pr" || args[1] != "view" ||
		args[3] != "--json" || args[4] != "headRefOid" {
		return false, "", "", 0
	}
	path := filepath.Join(dataDir, fmt.Sprintf("pr-%s-head.json", args[2]))
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return true, `{"headRefOid":"` + strings.Repeat("0", 40) + `"}` + "\n", "", 0
	}
	if err != nil {
		return true, "", "fake gh: " + err.Error() + "\n", 1
	}
	return true, string(data), "", 0
}

func coderabbitAllowanceSlurped(dataDir, name string) (bool, string, string, int) {
	data, err := os.ReadFile(filepath.Join(dataDir, name))
	if errors.Is(err, os.ErrNotExist) {
		return true, "[[]]\n", "", 0
	}
	if err != nil {
		return true, "", "fake gh: " + err.Error() + "\n", 1
	}
	return true, string(data), "", 0
}

var (
	coderabbitAllowancePageParameter       = regexp.MustCompile(`[?&]page=([0-9]+)(?:&|$)`)
	coderabbitAllowancePullAuthorPattern   = regexp.MustCompile(`^repos/\{owner\}/\{repo\}/pulls/([0-9]+)$`)
	coderabbitAllowancePullCommentsPattern = regexp.MustCompile(`^repos/\{owner\}/\{repo\}/issues/([0-9]+)/comments$`)
	coderabbitAllowancePullReviewsPattern  = regexp.MustCompile(`^repos/\{owner\}/\{repo\}/pulls/([0-9]+)/reviews$`)
	coderabbitAllowanceTimelinePattern     = regexp.MustCompile(`^repos/\{owner\}/\{repo\}/issues/([0-9]+)/timeline$`)
	coderabbitAllowanceCheckRunsPattern    = regexp.MustCompile(
		`^repos/\{owner\}/\{repo\}/commits/([^/]+)/check-runs\?`,
	)
)

func coderabbitAllowancePullNumber(pattern *regexp.Regexp, path string) string {
	match := pattern.FindStringSubmatch(path)
	if match == nil {
		return "0"
	}
	return match[1]
}
