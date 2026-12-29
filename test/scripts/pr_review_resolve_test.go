package scripts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestPrReviewResolve drives `devtool pr-review-resolve` through a fake gh: the
// thread owner, the review that owns the posted reply, and the resolve and
// submit mutations are all recorded in order.
func TestPrReviewResolve(t *testing.T) {
	t.Parallel()

	t.Run("submits a pending review after the reply and the resolve", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewResolveHarness(t)
		h.writeThreadOwner("PRRT_abc", 42, "inoio/agents-sandbox")
		h.writeReplyReview("PRR_pending", "PENDING")

		result := h.run("42", "PRRT_abc", "--reply", "Fixed in abc123.")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "reply posted and thread resolved")
		assertContains(t, "stdout", result.Stdout, "review: submitted PRR_pending")
		calls := h.calls()
		reply := prReviewResolveCallIndex(calls, "addPullRequestReviewThreadReply")
		owner := prReviewResolveCallIndex(calls, "PullRequestReviewThread")
		review := prReviewResolveCallIndex(calls, "PullRequestReviewComment")
		resolve := prReviewResolveCallIndex(calls, "resolveReviewThread")
		submit := prReviewResolveCallIndex(calls, "submitPullRequestReview")
		if reply < 0 || owner < 0 || review < 0 || resolve < 0 || submit < 0 {
			t.Fatalf("missing call: reply=%d owner=%d review=%d resolve=%d submit=%d\n%s",
				reply, owner, review, resolve, submit, strings.Join(calls, "\n"))
		}
		if owner >= reply || reply >= review || review >= resolve || resolve >= submit {
			t.Errorf(
				"call order owner=%d reply=%d review=%d resolve=%d submit=%d, want owner, reply, review, resolve, submit",
				owner,
				reply,
				review,
				resolve,
				submit,
			)
		}
		assertContains(
			t,
			"reply call",
			calls[reply],
			"addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$threadId,body:$body}){comment{id url}}",
		)
		assertContains(t, "reply call", calls[reply], "threadId=PRRT_abc")
		assertContains(t, "reply call", calls[reply], "body=Fixed in abc123.")
		assertContains(t, "review call", calls[review], "node(id:$id)")
		assertContains(t, "review call", calls[review], "pullRequestReview{id state}")
		// The declared variable is the one supplied: `query($id:ID!)` needs
		// `-F id=`, and any other name leaves `$id` unset.
		assertContains(t, "review call", calls[review], "id=C_reply")
		assertContains(
			t,
			"submit call",
			calls[submit],
			"submitPullRequestReview(input:{pullRequestReviewId:$id,event:COMMENT}){pullRequestReview{id state}}",
		)
		assertContains(t, "submit call", calls[submit], "id=PRR_pending")
	})

	t.Run("an already-submitted review is left alone", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewResolveHarness(t)
		h.writeThreadOwner("PRRT_abc", 42, "inoio/agents-sandbox")
		h.writeReplyReview("PRR_done", "COMMENTED")

		result := h.run("42", "PRRT_abc", "--reply", "Fixed in abc123.")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "review: PRR_done COMMENTED")
		assertNotContains(t, "argv", h.argv(), "submitPullRequestReview")
		assertContains(t, "argv", h.argv(), "resolveReviewThread")
	})

	t.Run("a failed submit reports the reply is hidden", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewResolveHarness(t)
		h.writeThreadOwner("PRRT_abc", 42, "inoio/agents-sandbox")
		h.writeReplyReview("PRR_pending", "PENDING")
		h.writeSubmitError("HTTP 422: Unprocessable Entity\n")

		result := h.run("42", "PRRT_abc", "--reply", "Fixed in abc123.")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "hidden until")
		assertContains(t, "stderr", result.Stderr, "PRR_pending")
		assertContains(t, "argv", h.argv(), "addPullRequestReviewThreadReply")
		assertContains(t, "argv", h.argv(), "resolveReviewThread")
		assertContains(t, "argv", h.argv(), "submitPullRequestReview")
	})

	t.Run("refuses a thread from another pull request", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewResolveHarness(t)
		h.writeThreadOwner("PRRT_elsewhere", 999, "inoio/agents-sandbox")

		result := h.run("42", "PRRT_elsewhere", "--reply", "Fixed.")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "not inoio/agents-sandbox#42")
		assertContains(t, "stderr", result.Stderr, "999")
		assertContains(t, "stderr", result.Stderr, "#42")
		assertNotContains(t, "argv", h.argv(), "addPullRequestReviewThreadReply")
		assertNotContains(t, "argv", h.argv(), "resolveReviewThread")
		assertNotContains(t, "argv", h.argv(), "submitPullRequestReview")
	})

	t.Run("refuses a thread from another repository", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewResolveHarness(t)
		h.writeThreadOwner("PRRT_foreign", 42, "someone/else")

		result := h.run("42", "PRRT_foreign", "--reply", "Fixed.")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "someone/else")
		assertNotContains(t, "argv", h.argv(), "resolveReviewThread")
	})

	t.Run("refuses a thread it cannot read", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewResolveHarness(t)

		result := h.run("42", "PRRT_unreadable", "--reply", "Fixed.")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "could not read thread PRRT_unreadable")
		assertNotContains(t, "argv", h.argv(), "addPullRequestReviewThreadReply")
	})

	t.Run("reads a multi-paragraph reply from a file", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewResolveHarness(t)
		h.writeThreadOwner("PRRT_abc", 42, "inoio/agents-sandbox")
		h.writeReplyReview("PRR_done", "COMMENTED")
		replyPath := filepath.Join(h.workDir, "reply.md")
		writeDoc(t, replyPath, "Fixed in the guide; the anchor resolves.\n\nThe second paragraph names the test.\n")

		result := h.run("42", "PRRT_abc", "--reply-file", replyPath)

		assertStatus(t, result, 0)
		calls := h.calls()
		reply := prReviewResolveCallIndex(calls, "addPullRequestReviewThreadReply")
		if reply < 0 {
			t.Fatalf("no reply call\n%s", strings.Join(calls, "\n"))
		}
		assertContains(t, "reply call", calls[reply], "body=Fixed in the guide; the anchor resolves.")
		assertContains(t, "argv", h.argv(), "The second paragraph names the test.")
	})

	t.Run("reads reply files whose names look like options", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{"-", "-reply.md"} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				h := newPrReviewResolveHarness(t)
				h.writeThreadOwner("PRRT_abc", 42, "inoio/agents-sandbox")
				h.writeReplyReview("PRR_done", "COMMENTED")
				writeDoc(t, filepath.Join(h.workDir, name), "Fixed from "+name+".\n")

				result := h.run("42", "PRRT_abc", "--reply-file", name)

				assertStatus(t, result, 0)
				calls := h.calls()
				reply := prReviewResolveCallIndex(calls, "addPullRequestReviewThreadReply")
				if reply < 0 {
					t.Fatalf("no reply call\n%s", strings.Join(calls, "\n"))
				}
				assertContains(t, "reply call", calls[reply], "body=Fixed from "+name+".")
			})
		}
	})

	t.Run("refuses an empty reply file", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewResolveHarness(t)
		h.writeThreadOwner("PRRT_abc", 42, "inoio/agents-sandbox")
		replyPath := filepath.Join(h.workDir, "empty.md")
		writeDoc(t, replyPath, "")

		result := h.run("42", "PRRT_abc", "--reply-file", replyPath)

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "is empty")
		assertNotContains(t, "argv", h.argv(), "addPullRequestReviewThreadReply")
	})

	t.Run("refuses a reply file it cannot read", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewResolveHarness(t)
		h.writeThreadOwner("PRRT_abc", 42, "inoio/agents-sandbox")

		result := h.run("42", "PRRT_abc", "--reply-file", filepath.Join(h.workDir, "absent.md"))

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "cannot read --reply-file")
		assertNotContains(t, "argv", h.argv(), "addPullRequestReviewThreadReply")
	})

	t.Run("refuses both reply forms", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewResolveHarness(t)
		h.writeThreadOwner("PRRT_abc", 42, "inoio/agents-sandbox")
		replyPath := filepath.Join(h.workDir, "reply.md")
		writeDoc(t, replyPath, "Fixed.\n")

		result := h.run("42", "PRRT_abc", "--reply", "Fixed.", "--reply-file", replyPath)

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "pass only one of --reply")
		assertNotContains(t, "argv", h.argv(), "addPullRequestReviewThreadReply")
	})

	t.Run("does not report a newer glob-matching sibling as the fixing commit", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewResolveHarness(t)
		repo := NewAt(t, h.workDir)
		repo.Write("docs/example[1].md", "guide\n")
		commit := repo.Commit("fix the bracketed guide")
		repo.Write("docs/example1.md", "sibling\n")
		repo.Commit("update the sibling")
		h.writeThreadOwnerAt("PRRT_abc", 42, "inoio/agents-sandbox", "docs/example[1].md")
		h.writeReplyReview("PRR_done", "COMMENTED")

		result := h.run("42", "PRRT_abc", "--reply", "Fixed.")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout,
			"fixing commit: "+commit.String()[:7]+" fix the bracketed guide")
		assertNotContains(t, "stdout", result.Stdout, "update the sibling")
	})

	t.Run("prints the fixing commit without posting or resolving", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewResolveHarness(t)
		repo := NewAt(t, h.workDir)
		repo.Write("docs/example.md", "guide\n")
		commit := repo.Commit("fix the guide")
		h.writeThreadOwner("PRRT_abc", 42, "inoio/agents-sandbox")

		result := h.run("42", "PRRT_abc", "--print-fixing-commit")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "thread: docs/example.md")
		assertContains(t, "stdout", result.Stdout,
			"fixing commit: "+commit.String()[:7]+" fix the guide")
		assertNotContains(t, "argv", h.argv(), "addPullRequestReviewThreadReply")
		assertNotContains(t, "argv", h.argv(), "resolveReviewThread")
		assertNotContains(t, "argv", h.argv(), "submitPullRequestReview")
	})

	t.Run("prints the last commit that touched the thread's path", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewResolveHarness(t)
		repo := NewAt(t, h.workDir)
		repo.Write("docs/example.md", "guide\n")
		first := repo.Commit("first pass at the guide")
		repo.Write("docs/example.md", "guide, fixed\n")
		second := repo.Commit("fix the guide")
		repo.Write("README.md", "unrelated\n")
		repo.Commit("update the readme")
		h.writeThreadOwner("PRRT_abc", 42, "inoio/agents-sandbox")
		h.writeReplyReview("PRR_done", "COMMENTED")

		result := h.run("42", "PRRT_abc", "--reply", "Fixed.")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "thread: docs/example.md")
		assertContains(t, "stdout", result.Stdout,
			"fixing commit: "+second.String()[:7]+" fix the guide")
		assertNotContains(t, "stdout", result.Stdout, first.String()[:7])
		assertNotContains(t, "stdout", result.Stdout, "update the readme")
	})

	t.Run("finds the fixing commit from a subdirectory", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewResolveHarness(t)
		repo := NewAt(t, h.workDir)
		repo.Write("docs/example.md", "guide\n")
		commit := repo.Commit("fix the guide")
		h.writeThreadOwner("PRRT_abc", 42, "inoio/agents-sandbox")
		h.writeReplyReview("PRR_done", "COMMENTED")
		h.workDir = filepath.Join(h.workDir, "docs")

		result := h.run("42", "PRRT_abc", "--reply", "Fixed.")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout,
			"fixing commit: "+commit.String()[:7]+" fix the guide")
	})

	t.Run("reports a path with no commit instead of failing", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewResolveHarness(t)
		h.writeThreadOwner("PRRT_abc", 42, "inoio/agents-sandbox")
		h.writeReplyReview("PRR_done", "COMMENTED")

		result := h.run("42", "PRRT_abc", "--reply", "Fixed.")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "fixing commit: (none for docs/example.md)")
	})

	t.Run("usage errors", func(t *testing.T) {
		t.Parallel()
		cases := map[string][]string{
			"no arguments":       {},
			"missing reply flag": {"42", "PRRT_abc"},
			"bad PR number":      {"zero", "PRRT_abc", "--reply", "Fixed."},
			"empty thread id":    {"42", "", "--reply", "Fixed."},
		}
		for name, args := range cases {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				h := newPrReviewResolveHarness(t)

				result := h.run(args...)

				assertStatus(t, result, 2)
				assertContains(t, "stderr", result.Stderr, "pr-review-resolve:")
				assertNotContains(t, "argv", h.argv(), "addPullRequestReviewThreadReply")
			})
		}
	})

	t.Run("-h prints usage", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewResolveHarness(t)

		result := h.run("-h")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "Usage:")
		assertContains(t, "stdout", result.Stdout, "devtool pr-review-resolve <PR> <THREAD_ID>")
	})
}

// prReviewResolveHarness drives the resolve command with a fake gh whose
// answers come from files under PR_REVIEW_STATE_DIR.
type prReviewResolveHarness struct {
	t        *testing.T
	binDir   string
	workDir  string
	dataDir  string
	argvPath string
}

func newPrReviewResolveHarness(t *testing.T) *prReviewResolveHarness {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		t.Fatalf("create data dir: %v", err)
	}
	return &prReviewResolveHarness{
		t:        t,
		binDir:   BinDir(t, "gh"),
		workDir:  root,
		dataDir:  dataDir,
		argvPath: filepath.Join(root, "argv.txt"),
	}
}

func (h *prReviewResolveHarness) run(args ...string) ScriptResult {
	h.t.Helper()
	_ = os.Remove(h.argvPath)
	return RunDevtool(h.t, h.workDir, map[string]string{
		"PR_REVIEW_STATE_FAKE_GH": "1",
		"PR_REVIEW_STATE_DIR":     h.dataDir,
		"GH_ARGV":                 h.argvPath,
		"PATH":                    h.binDir + string(os.PathListSeparator) + envOption("PATH"),
	}, append([]string{"pr-review-resolve"}, args...)...)
}

// writeThreadOwner makes the fake answer the thread-scope query for id, naming
// the pull request and repository it belongs to and the reviewed path.
func (h *prReviewResolveHarness) writeThreadOwner(id string, number int, repository string) {
	h.t.Helper()
	h.writeThreadOwnerAt(id, number, repository, "docs/example.md")
}

// writeThreadOwnerAt is writeThreadOwner with an explicit repository-relative
// thread path.
func (h *prReviewResolveHarness) writeThreadOwnerAt(id string, number int, repository, path string) {
	h.t.Helper()
	writeJSON(h.t, h.dataFile("thread-owner-"+id+".json"), map[string]any{
		"data": map[string]any{
			"node": map[string]any{
				"path": path,
				"pullRequest": map[string]any{
					"number":     number,
					"repository": map[string]any{"nameWithOwner": repository},
				},
			},
		},
	})
}

// writeReplyReview makes the fake answer the reply-comment query with the review
// that owns the posted reply.
func (h *prReviewResolveHarness) writeReplyReview(id, state string) {
	h.t.Helper()
	writeJSON(h.t, h.dataFile("reply-review.json"), map[string]any{
		"data": map[string]any{
			"node": map[string]any{
				"pullRequestReview": map[string]any{"id": id, "state": state},
			},
		},
	})
}

// writeSubmitError makes the fake's submit mutation fail with message.
func (h *prReviewResolveHarness) writeSubmitError(message string) {
	h.t.Helper()
	writeDoc(h.t, h.dataFile("submit-error.txt"), message)
}

func (h *prReviewResolveHarness) dataFile(name string) string {
	return filepath.Join(h.dataDir, name)
}

// argv returns the recorded gh argv log.
func (h *prReviewResolveHarness) argv() string {
	return readText(h.t, h.argvPath)
}

// calls returns the recorded gh invocations, one per line.
func (h *prReviewResolveHarness) calls() []string {
	h.t.Helper()
	log := strings.TrimSuffix(h.argv(), "\n")
	if log == "" {
		return nil
	}
	return strings.Split(log, "\n")
}

// prReviewResolveCallIndex returns the index of the first call containing needle,
// or -1.
func prReviewResolveCallIndex(calls []string, needle string) int {
	for index, call := range calls {
		if strings.Contains(call, needle) {
			return index
		}
	}
	return -1
}
