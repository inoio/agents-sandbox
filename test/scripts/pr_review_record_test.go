package scripts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	prReviewRecordHead    = "0123456789abcdef0123456789abcdef01234567"
	prReviewRecordNewHead = "89abcdef89abcdef89abcdef89abcdef89abcdef"
	// prReviewRecordSubmitCommand is the recovery command the pending-review
	// refusal prints: the REST submit-review call, which takes the numeric review
	// id the diagnostic names (GraphQL's pullRequestReviewId needs the node id).
	prReviewRecordSubmitCommand = "gh api --method POST repos/{owner}/{repo}/pulls/42/reviews/123/events -f event=COMMENT"
)

// TestPrReviewRecord drives scripts/pr-review-record.sh through a fake gh: the
// head and pending-review reads, the posted body, and their order are recorded.
func TestPrReviewRecord(t *testing.T) {
	t.Parallel()

	t.Run("posts the marker and the body at the current head", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewRecordHarness(t)
		body := "## Delegated review\n\nFindings.\n"
		bodyFile := h.writeBody(body)

		result := h.run("42", "delegated", prReviewRecordHead, "--body-file", bodyFile)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "posted delegated record")
		want := "<!-- review-record source=delegated sha=" + prReviewRecordHead + " -->\n" + body
		if got := h.postedBody(); got != want {
			t.Errorf("posted body = %q, want %q", got, want)
		}
		calls := h.calls()
		head := prReviewResolveCallIndex(calls, "pr view 42 --json headRefOid --jq .headRefOid")
		login := prReviewResolveCallIndex(calls, "api user --jq .login")
		reviews := prReviewResolveCallIndex(calls, "api repos/{owner}/{repo}/pulls/42/reviews --paginate --slurp")
		post := prReviewResolveCallIndex(calls, "pr review 42 --comment --body-file ")
		if head < 0 || login < 0 || reviews < 0 || post < 0 {
			t.Fatalf("missing call: head=%d login=%d reviews=%d post=%d\n%s",
				head, login, reviews, post, strings.Join(calls, "\n"))
		}
		if head >= login || login >= reviews || reviews >= post {
			t.Errorf("call order head=%d login=%d reviews=%d post=%d, want head, login, reviews, post",
				head, login, reviews, post)
		}
	})

	t.Run("a body without a trailing newline is kept as written", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewRecordHarness(t)
		bodyFile := h.writeBody("No trailing newline")

		result := h.run("42", "greptile", prReviewRecordHead, "--body-file", bodyFile)

		assertStatus(t, result, 0)
		want := "<!-- review-record source=greptile sha=" + prReviewRecordHead + " -->\nNo trailing newline"
		if got := h.postedBody(); got != want {
			t.Errorf("posted body = %q, want %q", got, want)
		}
	})

	t.Run("refuses a sha that is not the current head", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewRecordHarness(t)
		h.writeHead(prReviewRecordNewHead)
		bodyFile := h.writeBody("The findings.\n")

		result := h.run("42", "delegated", prReviewRecordHead, "--body-file", bodyFile)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, prReviewRecordHead)
		assertContains(t, "stderr", result.Stderr, prReviewRecordNewHead)
		assertNotContains(t, "argv", h.argv(), "api user")
		assertNotContains(t, "argv", h.argv(), "pr review 42")
		if got := h.postedBody(); got != "" {
			t.Errorf("posted body = %q, want no post", got)
		}
	})

	t.Run("refuses while the running account has a pending review", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewRecordHarness(t)
		h.writeReviews(map[string]any{
			"id":    123,
			"state": "PENDING",
			"user":  map[string]any{"login": "loop-bot"},
		})
		bodyFile := h.writeBody("The findings.\n")

		result := h.run("42", "delegated", prReviewRecordHead, "--body-file", bodyFile)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "PENDING")
		assertContains(t, "stderr", result.Stderr, "loop-bot")
		assertContains(t, "stderr", result.Stderr, "123")
		assertContains(t, "stderr", result.Stderr, "submit it before posting a record")
		assertContains(t, "stderr", result.Stderr, prReviewRecordSubmitCommand)
		assertNotContains(t, "stderr", result.Stderr, "pullRequestReviewId")
		assertNotContains(t, "argv", h.argv(), "pr review 42")
		if got := h.postedBody(); got != "" {
			t.Errorf("posted body = %q, want no post", got)
		}
	})

	t.Run("a pending review by another account does not block", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewRecordHarness(t)
		h.writeReviews(
			map[string]any{"id": 7, "state": "PENDING", "user": map[string]any{"login": "someone-else"}},
			map[string]any{"id": 8, "state": "COMMENTED", "user": map[string]any{"login": "loop-bot"}},
		)
		bodyFile := h.writeBody("The findings.\n")

		result := h.run("42", "delegated", prReviewRecordHead, "--body-file", bodyFile)

		assertStatus(t, result, 0)
		assertContains(t, "argv", h.argv(), "pr review 42 --comment --body-file ")
	})

	t.Run("a failed post exits 1", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewRecordHarness(t)
		h.writePostError("HTTP 422: Unprocessable Entity\n")
		bodyFile := h.writeBody("The findings.\n")

		result := h.run("42", "delegated", prReviewRecordHead, "--body-file", bodyFile)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "could not post")
		assertContains(t, "stderr", result.Stderr, "Unprocessable Entity")
	})

	t.Run("a missing body file is a usage error", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewRecordHarness(t)

		result := h.run("42", "delegated", prReviewRecordHead, "--body-file", filepath.Join(h.workDir, "nope"))

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "does not exist")
		assertNotContains(t, "argv", h.argv(), "pr review 42")
	})

	t.Run("an empty body file is a usage error", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewRecordHarness(t)
		bodyFile := h.writeBody("")

		result := h.run("42", "delegated", prReviewRecordHead, "--body-file", bodyFile)

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "is empty")
		assertNotContains(t, "argv", h.argv(), "pr review 42")
	})

	t.Run("usage errors", func(t *testing.T) {
		t.Parallel()
		bodyFile := filepath.Join(t.TempDir(), "body.md")
		if err := os.WriteFile(bodyFile, []byte("The findings.\n"), 0o600); err != nil {
			t.Fatalf("write body: %v", err)
		}
		cases := map[string][]string{
			"no arguments":        {},
			"bad PR number":       {"zero", "delegated", prReviewRecordHead, "--body-file", bodyFile},
			"unknown source":      {"42", "human", prReviewRecordHead, "--body-file", bodyFile},
			"short sha":           {"42", "delegated", "0123456", "--body-file", bodyFile},
			"non-hex sha":         {"42", "delegated", strings.Repeat("g", 40), "--body-file", bodyFile},
			"missing body flag":   {"42", "delegated", prReviewRecordHead},
			"body flag no value":  {"42", "delegated", prReviewRecordHead, "--body-file"},
			"unexpected argument": {"42", "delegated", prReviewRecordHead, "--body-file", bodyFile, "extra"},
		}
		for name, args := range cases {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				h := newPrReviewRecordHarness(t)

				result := h.run(args...)

				assertStatus(t, result, 2)
				assertContains(t, "stderr", result.Stderr, "pr-review-record:")
				assertNotContains(t, "argv", h.argv(), "pr review 42")
			})
		}
	})

	t.Run("-h prints usage", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewRecordHarness(t)

		result := h.run("-h")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "Usage:")
		assertContains(t, "stdout", result.Stdout, "pr-review-record.sh <PR> <SOURCE> <SHA> --body-file <FILE>")
	})
}

// prReviewRecordHarness drives the record script with a fake gh whose answers
// come from files under PR_REVIEW_RECORD_DIR.
type prReviewRecordHarness struct {
	t        *testing.T
	binDir   string
	workDir  string
	dataDir  string
	argvPath string
}

func newPrReviewRecordHarness(t *testing.T) *prReviewRecordHarness {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		t.Fatalf("create data dir: %v", err)
	}
	h := &prReviewRecordHarness{
		t:        t,
		binDir:   BinDir(t, "gh"),
		workDir:  root,
		dataDir:  dataDir,
		argvPath: filepath.Join(root, "argv.txt"),
	}
	h.writeHead(prReviewRecordHead)
	h.writeLogin("loop-bot")
	h.writeReviews()
	return h
}

func (h *prReviewRecordHarness) run(args ...string) ScriptResult {
	h.t.Helper()
	_ = os.Remove(h.argvPath)
	return RunScript(h.t, h.workDir, map[string]string{
		"PR_REVIEW_RECORD_FAKE_GH": "1",
		"PR_REVIEW_RECORD_DIR":     h.dataDir,
		"GH_ARGV":                  h.argvPath,
		"PATH":                     h.binDir + string(os.PathListSeparator) + envOption("PATH"),
	}, repositoryScript(h.t, "pr-review-record.sh"), args...)
}

func (h *prReviewRecordHarness) dataFile(name string) string {
	return filepath.Join(h.dataDir, name)
}

// writeHead records the head GitHub reports for the PR.
func (h *prReviewRecordHarness) writeHead(sha string) {
	h.t.Helper()
	writeJSON(h.t, h.dataFile("head.json"), map[string]any{"headRefOid": sha})
}

// writeLogin records the account running the script.
func (h *prReviewRecordHarness) writeLogin(login string) {
	h.t.Helper()
	writeJSON(h.t, h.dataFile("user.json"), map[string]any{"login": login})
}

// writeReviews records the PR's reviews as a flat array; the fake wraps it the
// way `gh api --slurp` does.
func (h *prReviewRecordHarness) writeReviews(reviews ...map[string]any) {
	h.t.Helper()
	if reviews == nil {
		reviews = []map[string]any{}
	}
	writeJSON(h.t, h.dataFile("reviews.json"), reviews)
}

// writePostError makes the fake's review post fail with message.
func (h *prReviewRecordHarness) writePostError(message string) {
	h.t.Helper()
	writeDoc(h.t, h.dataFile("post-error.txt"), message)
}

// writeBody writes a body file for --body-file and returns its path.
func (h *prReviewRecordHarness) writeBody(body string) string {
	h.t.Helper()
	path := filepath.Join(h.workDir, "body.md")
	writeDoc(h.t, path, body)
	return path
}

// argv returns the recorded gh argv log.
func (h *prReviewRecordHarness) argv() string {
	return readText(h.t, h.argvPath)
}

// calls returns the recorded gh invocations, one per line.
func (h *prReviewRecordHarness) calls() []string {
	h.t.Helper()
	log := strings.TrimSuffix(h.argv(), "\n")
	if log == "" {
		return nil
	}
	return strings.Split(log, "\n")
}

// postedBody returns the body the fake received through --body-file, or "" when
// the script never posted.
func (h *prReviewRecordHarness) postedBody() string {
	return readText(h.t, h.dataFile("posted-body"))
}

// prReviewRecordFakeGh serves the record script: the head and account reads, the
// slurped review list, and the review post whose body is copied for inspection.
// It activates only under PR_REVIEW_RECORD_FAKE_GH.
func prReviewRecordFakeGh(args []string) (handled bool, stdout, stderr string, status int) {
	if envOption("PR_REVIEW_RECORD_FAKE_GH") == "" || len(args) < 2 {
		return false, "", "", 0
	}
	dir := envOption("PR_REVIEW_RECORD_DIR")
	joined := strings.Join(args, " ")
	switch {
	case args[0] == "pr" && args[1] == "view":
		return prReviewRecordServe(args, filepath.Join(dir, "head.json"))
	case args[0] == "api" && args[1] == "user":
		return prReviewRecordServe(args, filepath.Join(dir, "user.json"))
	case args[0] == "api" && strings.Contains(joined, "/reviews"):
		return prReviewRecordServeSlurped(args, filepath.Join(dir, "reviews.json"))
	case args[0] == "pr" && args[1] == "review":
		return prReviewRecordPost(args, dir)
	}
	return true, "", "fake gh: unexpected call: " + joined + "\n", 1
}

func prReviewRecordServe(args []string, path string) (bool, string, string, int) {
	data, err := os.ReadFile(path)
	if err != nil {
		return true, "", "fake gh: read " + filepath.Base(path) + ": " + err.Error() + "\n", 1
	}
	stdout, stderr, status := serveDocument(args, string(data))
	return true, stdout, stderr, status
}

func prReviewRecordServeSlurped(args []string, path string) (bool, string, string, int) {
	data, err := os.ReadFile(path)
	if err != nil {
		return true, "", "fake gh: read " + filepath.Base(path) + ": " + err.Error() + "\n", 1
	}
	stdout, stderr, status := serveDocument(args, "["+string(data)+"]")
	return true, stdout, stderr, status
}

// prReviewRecordPost records the body file the script passed and fails when the
// case wrote a post error.
func prReviewRecordPost(args []string, dir string) (bool, string, string, int) {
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
