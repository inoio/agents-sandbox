package scripts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
)

// TestReviewGate drives scripts/pr-review-gate.sh: the decision whether a pull
// request may be enqueued, from the review it carries.
func TestReviewGate(t *testing.T) {
	t.Parallel()

	t.Run("a trivial docs-only PR passes without a review", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("docs/configuration/networking.md")
		h.writeReviews()

		result := h.run("42")

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "trivial: no code change")
	})

	t.Run("a non-trivial PR without a review fails", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews()

		result := h.run("42")

		assertReviewGateFail(t, result, "no-review", "request a review")
	})

	t.Run("a CodeRabbit review at the head passes", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", h.head.String(), ""))

		result := h.run("42")

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "review at head from coderabbit")
	})

	t.Run("an owner-account COMMENTED review without a marker does not count", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(newGateReview("inoio", h.head.String(), "Fixed in "+h.head.String()+"."))

		result := h.run("42")

		assertReviewGateFail(t, result, "no-review", "request a review")
	})

	t.Run("an unreadable review list fails", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews()
		h.reviewsFail = true

		result := h.run("42")

		assertReviewGateFail(t, result, "review-read-failed", "could not read the PR's reviews")
	})

	t.Run("an unreadable changed-file list fails", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeReviews()
		h.filesFail = true

		result := h.run("42")

		assertReviewGateFail(t, result, "review-read-failed", "could not read the PR's changed files")
	})

	t.Run("running outside a git checkout fails", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)

		result := h.runIn(t.TempDir(), "42")

		assertReviewGateFail(t, result, "review-read-failed", "not a git checkout")
	})
}

// reviewGateHarness drives the gate against a real git fixture and a fake gh.
// The fixture holds a base commit on `main` and a head commit on `work`, so a
// review's commit id can be a hash the gate resolves.
type reviewGateHarness struct {
	t        *testing.T
	repo     *Repo
	base     plumbing.Hash
	head     plumbing.Hash
	binDir   string
	dataDir  string
	argvPath string

	filesFail   bool
	reviewsFail bool
}

func newReviewGateHarness(t *testing.T) *reviewGateHarness {
	t.Helper()
	repo := New(t)
	repo.Write("README.md", "base\n")
	base := repo.Commit("base")
	repo.SetBranch("work", base)
	repo.Checkout("work")
	repo.Write("internal/thing.go", "package thing\n")
	head := repo.Commit("head")

	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		t.Fatalf("create data dir: %v", err)
	}
	writeJSON(t, filepath.Join(dataDir, "owner.json"), map[string]any{
		"owner": map[string]any{"login": "inoio"},
	})
	return &reviewGateHarness{
		t:        t,
		repo:     repo,
		base:     base,
		head:     head,
		binDir:   BinDir(t, "gh"),
		dataDir:  dataDir,
		argvPath: filepath.Join(root, "argv.txt"),
	}
}

func (h *reviewGateHarness) run(args ...string) ScriptResult {
	h.t.Helper()
	return h.runIn(h.repo.Dir(), args...)
}

func (h *reviewGateHarness) runIn(dir string, args ...string) ScriptResult {
	h.t.Helper()
	_ = os.Remove(h.argvPath)
	env := map[string]string{
		"PR_REVIEW_GATE_FAKE_GH":  "1",
		"PR_REVIEW_GATE_DIR":      h.dataDir,
		"PR_REVIEW_STATE_FAKE_GH": "1",
		"PR_REVIEW_STATE_DIR":     h.dataDir,
		"GH_ARGV":                 h.argvPath,
		"PATH":                    h.binDir + string(os.PathListSeparator) + envOption("PATH"),
	}
	if h.filesFail {
		env["PR_REVIEW_GATE_FILES_FAIL"] = "1"
	}
	if h.reviewsFail {
		env["PR_REVIEW_GATE_REVIEWS_FAIL"] = "1"
	}
	return RunScript(h.t, dir, env, repositoryScript(h.t, "pr-review-gate.sh"), args...)
}

// writeView records the pull request's head and base branch.
func (h *reviewGateHarness) writeView() {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.dataDir, "view.json"), map[string]any{
		"headRefOid":  h.head.String(),
		"baseRefName": "main",
	})
}

// writeFiles records the pull request's changed-file list.
func (h *reviewGateHarness) writeFiles(paths ...string) {
	h.t.Helper()
	list := ""
	if len(paths) > 0 {
		list = strings.Join(paths, "\n") + "\n"
	}
	writeDoc(h.t, filepath.Join(h.dataDir, "files.txt"), list)
}

// writeReviews records the pull request's review list.
func (h *reviewGateHarness) writeReviews(reviews ...gateReview) {
	h.t.Helper()
	if reviews == nil {
		reviews = []gateReview{}
	}
	writeJSON(h.t, filepath.Join(h.dataDir, "reviews.json"), reviews)
}

// gateReview is one review the fake gh serves. The user is nested the way
// GitHub nests it, so the script's jq reads the same shape it reads live.
type gateReview struct {
	User     gateReviewUser `json:"user"`
	State    string         `json:"state"`
	CommitID string         `json:"commit_id"`
	Body     string         `json:"body"`
}

type gateReviewUser struct {
	Login string `json:"login"`
}

func newGateReview(login, commit, body string) gateReview {
	return gateReview{
		User:     gateReviewUser{Login: login},
		State:    "COMMENTED",
		CommitID: commit,
		Body:     body,
	}
}

// prReviewGateFakeGh serves the gate's reads: the reviews, the repository
// owner, the changed-file list, and the head/base view. It declines every other
// call, so a GraphQL read stays with pr-review-state's fake, which the thread
// cases need. It activates only under PR_REVIEW_GATE_FAKE_GH.
func prReviewGateFakeGh(args []string) (handled bool, stdout, stderr string, status int) {
	if envOption("PR_REVIEW_GATE_FAKE_GH") == "" || len(args) < 2 {
		return false, "", "", 0
	}
	joined := strings.Join(args, " ")
	dir := envOption("PR_REVIEW_GATE_DIR")
	switch {
	case args[0] == "pr" && args[1] == "diff":
		if envOption("PR_REVIEW_GATE_FILES_FAIL") != "" {
			return true, "", "HTTP 404: Not Found (https://api.github.com)\n", 1
		}
		data, err := os.ReadFile(filepath.Join(dir, "files.txt"))
		if err != nil {
			return true, "", "fake gh: read files.txt: " + err.Error() + "\n", 1
		}
		return true, string(data), "", 0
	case args[0] == "pr" && args[1] == "view":
		return prReviewGateServe(args, filepath.Join(dir, "view.json"))
	case args[0] == "api" && strings.Contains(joined, "/reviews"):
		if envOption("PR_REVIEW_GATE_REVIEWS_FAIL") != "" {
			return true, "", "HTTP 401: Bad credentials (https://api.github.com)\n", 1
		}
		data, err := os.ReadFile(filepath.Join(dir, "reviews.json"))
		if err != nil {
			return true, "", "fake gh: read reviews.json: " + err.Error() + "\n", 1
		}
		return true, "[" + string(data) + "]", "", 0
	case args[0] == "api" && strings.Contains(joined, "repos/"):
		return prReviewGateServe(args, filepath.Join(dir, "owner.json"))
	}
	return false, "", "", 0
}

// prReviewGateServe writes the canned document at path, applying the call's jq
// query the way gh does.
func prReviewGateServe(args []string, path string) (bool, string, string, int) {
	data, err := os.ReadFile(path)
	if err != nil {
		return true, "", "fake gh: read " + filepath.Base(path) + ": " + err.Error() + "\n", 1
	}
	stdout, stderr, status := serveDocument(args, string(data))
	return true, stdout, stderr, status
}

// assertReviewGatePass fails unless the gate printed exactly one pass line with
// reason.
func assertReviewGatePass(t *testing.T, result ScriptResult, reason string) {
	t.Helper()
	want := "review-gate: PR #42: pass (" + reason + ")"
	if got := strings.TrimSuffix(result.Stdout, "\n"); got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
}

// assertReviewGateFail fails unless the gate printed the clause line and a next
// action mentioning what is missing.
func assertReviewGateFail(t *testing.T, result ScriptResult, clause, nextMentions string) {
	t.Helper()
	assertStatus(t, result, 1)
	lines := strings.Split(strings.TrimSuffix(result.Stdout, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("stdout has %d lines, want the verdict and the next action:\n%s", len(lines), result.Stdout)
	}
	if want := "review-gate: PR #42: fail (" + clause + ")"; lines[0] != want {
		t.Errorf("verdict line = %q, want %q", lines[0], want)
	}
	const prefix = "review-gate: PR #42: next: "
	if !strings.HasPrefix(lines[1], prefix) {
		t.Errorf("next line = %q, want the prefix %q", lines[1], prefix)
	}
	if action := strings.TrimPrefix(lines[1], prefix); !strings.Contains(action, nextMentions) {
		t.Errorf("next action = %q, does not mention %q", action, nextMentions)
	}
}
