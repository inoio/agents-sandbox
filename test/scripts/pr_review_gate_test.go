package scripts

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

// TestReviewGate drives `devtool pr-review-gate` against a real git fixture and
// a fake gh: the decision whether a pull request may be enqueued, from the
// review it carries.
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
		h.writeReviews(newGateReview("coderabbitai[bot]", h.head.String(), reviewSummary))

		result := h.run("42")

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "review at head from coderabbit")
	})

	t.Run("an empty-bodied APPROVED CodeRabbit review is a record", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(approvedGateReview("coderabbitai[bot]", h.head.String(), ""))

		result := h.run("42")

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "review at head from coderabbit")
	})

	t.Run("an empty-bodied COMMENTED CodeRabbit review is a thread reply, not a record", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", h.head.String(), ""))

		result := h.run("42")

		assertReviewGateFail(t, result, "no-review", "request a review")
	})

	t.Run("a CodeRabbit summary comment at the head is a hosted record", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/sandbox/network/proxy.go")
		h.writeReviews()
		h.writeComments(fakeIssueComment{
			User: fakeIssueCommentUser{Login: "coderabbitai[bot]", Type: "Bot"},
			Body: codeRabbitSummaryBody(h.head.String()),
		})

		result := h.run("42")

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "review at head from coderabbit")
	})

	t.Run("a rate-limit summary notice with a reviewed risk block is not a review", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews()
		h.writeComments(fakeIssueComment{
			User: fakeIssueCommentUser{Login: "coderabbitai[bot]", Type: "Bot"},
			Body: "<!-- coderabbit-ai-generated:v1 -->\n" +
				"<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
				"<!-- This is an auto-generated comment: rate limited by coderabbit.ai -->\n\n" +
				"> [!WARNING]\n> ## Review limit reached\n>\n" +
				"> **Next included review available in 41 minutes.**\n\n" +
				"<!-- end of auto-generated comment: rate limited by coderabbit.ai -->\n\n" +
				codeRabbitRiskBlock(codeRabbitCoverageMarker(h.head.String(), "reviewed")),
		})

		result := h.run("42")

		assertReviewGateFail(t, result, "no-review", "request a review")
	})

	t.Run("an active skip notice with an injected coverage marker is not a review", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews()
		h.writeComments(fakeIssueComment{
			User: fakeIssueCommentUser{Login: "coderabbitai[bot]", Type: "Bot"},
			Body: codeRabbitActiveSkipBody(codeRabbitCoverageMarker(h.head.String(), "reviewed") + "\n"),
		})

		result := h.run("42")

		assertReviewGateFail(t, result, "no-review", "request a review")
	})

	t.Run("a reviewed summary retaining a closed skip section is a record", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews()
		h.writeComments(fakeIssueComment{
			User: fakeIssueCommentUser{Login: "coderabbitai[bot]", Type: "Bot"},
			Body: codeRabbitRetainedSkipSummaryBody(h.head.String()),
		})

		result := h.run("42")

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "review at head from coderabbit")
	})

	t.Run("a quoted or fenced summary marker is not a review", func(t *testing.T) {
		t.Parallel()
		for _, body := range map[string]string{
			"quoted": "> <!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n",
			"fenced": "```\n<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n```\n",
		} {
			h := newReviewGateHarness(t)
			h.writeView()
			h.writeFiles("internal/thing.go")
			h.writeReviews()
			h.writeComments(fakeIssueComment{
				User: fakeIssueCommentUser{Login: "coderabbitai[bot]", Type: "Bot"},
				Body: body + codeRabbitRiskBlock(codeRabbitCoverageMarker(h.head.String(), "reviewed")),
			})

			result := h.run("42")

			assertReviewGateFail(t, result, "no-review", "request a review")
		}
	})

	t.Run("a CodeRabbit summary comment with partial coverage is not a review", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews()
		h.writeComments(fakeIssueComment{
			User: fakeIssueCommentUser{Login: "coderabbitai[bot]", Type: "Bot"},
			Body: "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
				codeRabbitRiskBlock(codeRabbitCoverageMarker(h.head.String(), "partial")),
		})

		result := h.run("42")

		assertReviewGateFail(t, result, "no-review", "request a review")
	})

	t.Run("the gate runner's COMMENTED review without a marker is not a record", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(newGateReview("inoio", h.head.String(), "Fixed in "+h.head.String()+"."))

		result := h.run("42")

		assertReviewGateFail(t, result, "no-review", "request a review")
	})

	t.Run("a code file renamed to markdown is not trivial", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeRename("internal/thing.go", "notes.md")
		h.writeReviews()

		result := h.run("42")

		assertReviewGateFail(t, result, "no-review", "request a review")
	})

	t.Run("a delegated record on an ordinary path passes", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(delegatedReview(h.head.String()))

		result := h.run("42")

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "review at head from delegated")
	})

	t.Run("a delegated record on a high-risk path fails", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/sandbox/network/proxy.go")
		h.writeReviews(delegatedReview(h.head.String()))

		result := h.run("42")

		assertReviewGateFail(t, result, "hosted-review-required", "CodeRabbit")
	})

	t.Run("a CodeRabbit review on a high-risk path passes", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/sandbox/network/proxy.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", h.head.String(), reviewSummary))

		result := h.run("42")

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "review at head from coderabbit")
	})

	t.Run("a human review on a high-risk path passes", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/sandbox/network/proxy.go")
		h.writeReviews(newGateReview("magro", h.head.String(), "Reviewed the proxy path."))

		result := h.run("42")

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "review at head from human")
	})

	t.Run("a hosted review beside a delegated record covers a high-risk path", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/sandbox/network/proxy.go")
		h.writeReviews(
			delegatedReview(h.head.String()),
			newGateReview("coderabbitai[bot]", h.head.String(), reviewSummary),
		)

		result := h.run("42")

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "review at head from coderabbit")
	})

	t.Run("a deleted high-risk path still requires a hosted review", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/thing.go", "internal/sandbox/network/proxy.go")
		h.writeReviews(delegatedReview(h.head.String()))

		result := h.run("42")

		assertReviewGateFail(t, result, "hosted-review-required", "CodeRabbit")
	})

	t.Run("a rename out of a high-risk path still requires a hosted review", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeRename("internal/sandbox/network/proxy.go", "internal/movedproxy.go")
		h.writeReviews(delegatedReview(h.head.String()))

		result := h.run("42")

		assertReviewGateFail(t, result, "hosted-review-required", "CodeRabbit")
	})

	t.Run("marker and human permission rules", func(t *testing.T) {
		t.Parallel()
		cases := map[string]struct {
			login  string
			commit func(*reviewGateHarness) string
			body   func(*reviewGateHarness) string
			code   int
			reason string
		}{
			"owner reply quoting the marker": {
				login:  "inoio",
				commit: func(h *reviewGateHarness) string { return h.head.String() },
				body: func(h *reviewGateHarness) string {
					return "Resolved in abc123. The record looks like <!-- review-record source=greptile sha=" +
						h.head.String() + " --> ."
				},
				code: 1,
			},
			"placeholder marker does not hide a reviewer's own source": {
				login:  "coderabbitai[bot]",
				commit: func(h *reviewGateHarness) string { return h.head.String() },
				body: func(*reviewGateHarness) string {
					return "The record convention is `review-record source=<name> sha=<sha>`."
				},
				reason: "review at head from coderabbit",
			},
			"marker whose sha is not the review's commit": {
				login:  "inoio",
				commit: func(h *reviewGateHarness) string { return h.head.String() },
				body: func(h *reviewGateHarness) string {
					return "<!-- review-record source=greptile sha=" + h.base.String() + " -->\n\nAdopted a stale report."
				},
				code: 1,
			},
			"marker posted by a bot": {
				login:  "reviewer[bot]",
				commit: func(h *reviewGateHarness) string { return h.head.String() },
				body: func(h *reviewGateHarness) string {
					return "<!-- review-record source=greptile sha=" + h.head.String() + " -->"
				},
				code: 1,
			},
			"marker from a read-only account": {
				login:  "driveby",
				commit: func(h *reviewGateHarness) string { return h.head.String() },
				body: func(h *reviewGateHarness) string {
					return "<!-- review-record source=greptile sha=" + h.head.String() + " -->"
				},
				code: 1,
			},
			"marker from a maintainer": {
				login:  "maintainer",
				commit: func(h *reviewGateHarness) string { return h.head.String() },
				body: func(h *reviewGateHarness) string {
					return "<!-- review-record source=greptile sha=" + h.head.String() + " -->\n\nConfidence 4/5."
				},
				reason: "review at head from greptile",
			},
			"human from a read-only account": {
				login:  "driveby",
				commit: func(h *reviewGateHarness) string { return h.head.String() },
				body:   func(*reviewGateHarness) string { return "LGTM." },
				code:   1,
			},
			"unrelated bot": {
				login:  "dependabot[bot]",
				commit: func(h *reviewGateHarness) string { return h.head.String() },
				body:   func(*reviewGateHarness) string { return "Bumps lodash." },
				code:   1,
			},
		}
		for name, testCase := range cases {
			h := newReviewGateHarness(t)
			h.writeView()
			h.writeFiles("internal/sandbox/network/proxy.go")
			h.writeReviews(newGateReview(testCase.login, testCase.commit(h), testCase.body(h)))

			result := h.run("42")

			if testCase.code == 0 {
				assertStatus(t, result, 0)
				assertReviewGatePass(t, result, testCase.reason)
				continue
			}
			if result.Status != 1 || !strings.Contains(result.Stdout, "fail (no-review)") {
				t.Errorf("%s: status=%d stdout=%q, want no-review", name, result.Status, result.Stdout)
			}
		}
	})

	t.Run("a later fix commit invalidates the review", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		reviewed := h.head
		h.advance("package thing\n\nfunc Fixed() {}\n")
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", reviewed.String(), reviewSummary))

		result := h.run("42")

		assertReviewGateFail(t, result, "review-not-at-head", "request a review of the current head")
	})

	t.Run("an update-branch merge after the review keeps it valid", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		reviewed := h.head
		h.mergeMainIntoWork()
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", reviewed.String(), reviewSummary))

		result := h.run("42")

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "review at content from coderabbit")
	})

	t.Run("a rebase that preserves content keeps it valid", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		reviewed := h.head
		h.rebaseOntoMovedMain()
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", reviewed.String(), reviewSummary))

		result := h.run("42")

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "review at content from coderabbit")
	})

	t.Run("a same-file base change in a separate hunk keeps the review", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		reviewed := h.editReadme(readmeText("line1", "line10 head"))
		h.mergeSameFileIntoWork(readmeText("line1 main", "line10"), readmeText("line1 main", "line10 head"))
		h.writeView()
		h.writeFiles("README.md", "internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", reviewed.String(), reviewSummary))

		result := h.run("42")

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "review at content from coderabbit")
	})

	t.Run("a base insertion above the PR's hunk keeps the review", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		reviewed := h.editReadme(readmeText("line1", "line10 head"))
		inserted := "inserted1\ninserted2\ninserted3\n"
		h.mergeSameFileIntoWork(inserted+readmeText("line1", "line10"), inserted+readmeText("line1", "line10 head"))
		h.writeView()
		h.writeFiles("README.md", "internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", reviewed.String(), reviewSummary))

		result := h.run("42")

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "review at content from coderabbit")
	})

	t.Run("an edit moved to an identical block drops the review", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		reviewed := h.editRepeated("EDITED", "TARGET")
		h.head = h.editRepeated("TARGET", "EDITED")
		h.writeView()
		h.writeFiles("internal/repeated.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", reviewed.String(), reviewSummary))

		result := h.run("42")

		assertReviewGateFail(t, result, "review-not-at-head", "request a review of the current head")
	})

	t.Run("a base ahead of the merge keeps the review", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		reviewed := h.editReadme(readmeText("line1", "line10 head"))
		h.mergeSameFileIntoWork(readmeText("line1", "line10"), readmeText("line1", "line10 head"))
		h.advanceMainWith("main-moved-again.txt")
		h.writeView()
		h.writeFiles("README.md", "internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", reviewed.String(), reviewSummary))

		result := h.run("42")

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "review at content from coderabbit")
	})

	t.Run("a whitespace-only follow-up commit invalidates the review", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		reviewed := h.head
		h.advance("package thing \n")
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", reviewed.String(), reviewSummary))

		result := h.run("42")

		assertReviewGateFail(t, result, "review-not-at-head", "request a review of the current head")
	})

	t.Run("a clean filter cannot make different content merge alike", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.repo.Checkout("main")
		h.repo.Write("README.md", readmeText("line1 main", "line10 main"))
		h.repo.Commit("main moves the readme")
		h.repo.Checkout("work")
		reviewed := h.editReadme(readmeText("line1 reviewed", "line10 reviewed"))
		h.repo.Write("README.md", readmeText("line1 head", "line10 head"))
		h.head = h.repo.Commit("head moves the readme")
		h.writeView()
		h.writeFiles("README.md", "internal/thing.go")
		h.writeReviews(delegatedReview(reviewed.String()))
		h.configureCleanFilter()

		result := h.run("42")

		assertReviewGateFail(t, result, "review-not-at-head", "request a review")
	})

	t.Run("a stacked base whose lower branch advances keeps the review at content", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.repo.SetBranch("lower", h.base)
		h.repo.Checkout("lower")
		h.repo.Write("lower.txt", "lower\n")
		lower := h.repo.Commit("lower")
		h.repo.SetBranch("work", lower)
		h.repo.Checkout("work")
		h.repo.Write("internal/thing.go", "package thing\n")
		reviewed := h.repo.Commit("head")
		h.baseBranch = "lower"
		h.head = h.mergeAdvancedBranchIntoWork("lower", "lower-moved.txt", reviewed)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", reviewed.String(), reviewSummary))

		result := h.run("42")

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "review at content from coderabbit")
	})

	t.Run("a retarget after the lower PR merges keeps the review", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.repo.SetBranch("lower", h.base)
		h.repo.Checkout("lower")
		h.repo.Write("lower.txt", "lower\n")
		lower := h.repo.Commit("lower")
		h.repo.SetBranch("work", lower)
		h.repo.Checkout("work")
		h.repo.Write("internal/thing.go", "package thing\n")
		reviewed := h.repo.Commit("head")
		h.repo.SetBranch("main", lower)
		h.head = reviewed
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", reviewed.String(), reviewSummary))

		result := h.run("42")

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "review at head from coderabbit")
	})

	t.Run("the gate merges against the base commit GitHub reports", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		reviewed := h.editReadme(readmeText("line1", "line10 head"))
		h.repo.Checkout("main")
		h.repo.Write("base-only.txt", "base\n")
		advanced := h.repo.Commit("main moves")
		h.repo.SetBranch("union", advanced)
		h.repo.Checkout("union")
		h.repo.Write("README.md", readmeText("line1", "line10 head"))
		h.repo.Remove("base-only.txt")
		union := h.repo.Commit("union")
		h.repo.Checkout("work")
		h.head = h.repo.MergeCommit("Merge main into work", reviewed, union)
		h.repo.SetBranch("main", h.base)
		h.viewBase = advanced.String()
		h.writeView()
		h.writeFiles("README.md", "internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", reviewed.String(), reviewSummary))

		result := h.run("42")

		assertReviewGateFail(t, result, "review-not-at-head", "request a review of the current head")
	})

	t.Run("a review at the head passes without the base commit", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.viewBase = strings.Repeat("4", 40)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", h.head.String(), reviewSummary))

		result := h.run("42")

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "review at head from coderabbit")
	})

	t.Run("a base commit the checkout cannot fetch fails closed", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.viewBase = strings.Repeat("4", 40)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(delegatedReview(h.base.String()))

		result := h.run("42")

		assertReviewGateFail(t, result, "review-read-failed", "base commit")
	})

	t.Run("a textconv driver cannot hide a change from the comparison", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.repo.Write(".gitattributes", "README.md diff=hide\n")
		reviewed := h.editReadme(readmeText("line1", "line20"))
		h.mergeSameFileIntoWork(readmeText("line1", "line10"), readmeText("line1", "line20"))
		h.writeView()
		h.writeFiles(".gitattributes", "README.md", "internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", reviewed.String(), reviewSummary))
		h.extraEnv = map[string]string{
			"GIT_CONFIG_COUNT":   "1",
			"GIT_CONFIG_KEY_0":   "diff.hide.textconv",
			"GIT_CONFIG_VALUE_0": "tr -d 0-9",
		}

		result := h.run("42")

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "review at content from coderabbit")
	})

	t.Run("a noprefix setting cannot break the comparison", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		reviewed := h.editReadme(readmeText("line1", "line10 head"))
		h.mergeSameFileIntoWork(readmeText("line1 main", "line10"), readmeText("line1 main", "line10 head"))
		h.writeView()
		h.writeFiles("README.md", "internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", reviewed.String(), reviewSummary))
		h.extraEnv = map[string]string{
			"GIT_CONFIG_COUNT":   "1",
			"GIT_CONFIG_KEY_0":   "diff.noprefix",
			"GIT_CONFIG_VALUE_0": "true",
		}

		result := h.run("42")

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "review at content from coderabbit")
	})

	t.Run("an apply whitespace mode cannot keep a stale review", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.advance("package thing \n")
		reviewed := h.head
		h.advance("package thing\n")
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", reviewed.String(), reviewSummary))
		h.extraEnv = map[string]string{
			"GIT_CONFIG_COUNT":   "1",
			"GIT_CONFIG_KEY_0":   "apply.whitespace",
			"GIT_CONFIG_VALUE_0": "fix",
		}

		result := h.run("42")

		assertReviewGateFail(t, result, "review-not-at-head", "request a review of the current head")
	})

	t.Run("an external diff in the environment cannot change the comparison", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		reviewed := h.editReadme(readmeText("line1", "line10 head"))
		h.mergeSameFileIntoWork(readmeText("line1 main", "line10"), readmeText("line1 main", "line10 head"))
		h.writeView()
		h.writeFiles("README.md", "internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", reviewed.String(), reviewSummary))
		h.extraEnv = map[string]string{"GIT_EXTERNAL_DIFF": writeExternalDiffShim(t)}

		result := h.run("42")

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "review at content from coderabbit")
	})

	t.Run("a merge attribute or config driver refuses the comparison", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name      string
			attribute string
			env       map[string]string
			want      string
		}{
			{
				name:      "the built-in union driver, which needs no configuration",
				attribute: "internal/thing.go merge=union\n",
				want:      "merge: union",
			},
			{
				name:      "a configured driver",
				attribute: "internal/thing.go merge=keepours\n",
				env:       driverEnvironment("keepours"),
				want:      "merge: keepours",
			},
			{
				name:      "a disabled attribute",
				attribute: "internal/thing.go -merge\n",
				want:      "merge: unset",
			},
			{
				name:      "a driver named unset",
				attribute: "internal/thing.go merge=unset\n",
				env:       driverEnvironment("unset"),
				want:      "merge: unset",
			},
			{
				name:      "an explicit request for the default merge",
				attribute: "internal/thing.go merge=text\n",
				want:      "merge: text",
			},
			{
				name: "merge.default naming a configured driver",
				env:  defaultDriverEnvironment(),
				want: "merge.default=keepours",
			},
			{
				name: "merge.default naming the built-in union driver",
				env:  configEnvironment("merge.default", "union"),
				want: "merge.default=union",
			},
			{
				name:      "a driver named unspecified",
				attribute: "internal/thing.go merge=unspecified\n",
				env:       configEnvironment("merge.unspecified.driver", "true"),
				want:      "merge.unspecified.driver",
			},
			{
				name: "an empty merge.default naming an empty driver",
				env:  configEnvironments("merge.default", "", "merge..driver", "true"),
				want: "merge.default",
			},
		}
		for _, testCase := range cases {
			t.Run(testCase.name, func(t *testing.T) {
				t.Parallel()
				h := newReviewGateHarness(t)
				h.writeView()
				h.writeFiles("internal/thing.go")
				h.writeReviews(delegatedReview(h.base.String()))
				if testCase.attribute != "" {
					h.writeInfoAttributes(testCase.attribute)
				}
				h.extraEnv = testCase.env

				result := h.run("42")

				assertReviewGateFail(t, result, "review-read-failed", testCase.want)
			})
		}
	})

	t.Run("a relative diff cannot hide a merge driver", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.repo.Checkout("work")
		h.repo.Write("README.md", readmeText("line1", "line10 head"))
		h.head = h.repo.Commit("head edits the readme")
		h.writeView()
		h.writeFiles("README.md", "internal/thing.go")
		h.writeReviews(delegatedReview(h.base.String()))
		h.configureMergeDriver("README.md")
		h.extraEnv["GIT_CONFIG_COUNT"] = "2"
		h.extraEnv["GIT_CONFIG_KEY_1"] = "diff.relative"
		h.extraEnv["GIT_CONFIG_VALUE_1"] = "true"

		result := h.runIn(filepath.Join(h.repo.Dir(), "internal"), "42")

		assertReviewGateFail(t, result, "review-read-failed", "merge: keepours")
	})

	t.Run("a configured merge driver does not block a review at the head", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", h.head.String(), reviewSummary))
		h.configureMergeDriver("internal/thing.go")

		result := h.run("42")

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "review at head from coderabbit")
	})

	t.Run("a merge driver on a path the head removed refuses the comparison", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		reviewed := h.head
		h.repo.Checkout("work")
		h.repo.Remove("internal/thing.go")
		h.repo.Write("internal/repeated.go", repeatedBlocks("OTHER", "TARGET"))
		h.head = h.repo.Commit("head removes the thing change")
		h.writeView()
		h.writeFiles("internal/repeated.go")
		h.writeReviews(delegatedReview(reviewed.String()))
		h.configureMergeDriver("internal/thing.go")

		result := h.run("42")

		assertReviewGateFail(t, result, "review-read-failed", "merge: keepours")
	})

	t.Run("unreadable merge attributes fail closed", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(delegatedReview(h.base.String()))
		h.pathPrefix = writeGitShim(t, "check-attr", "printf 'simulated check-attr failure\\n' >&2\n    exit 1")

		result := h.run("42")

		assertReviewGateFail(t, result, "review-read-failed", "merge attributes")
	})

	t.Run("a comparison the gate cannot run fails closed", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", h.base.String(), reviewSummary))
		h.pathPrefix = writeFailingMergeTreeGitShim(t)

		result := h.run("42")

		assertReviewGateFail(t, result, "review-read-failed", "could not compare")
	})

	t.Run("an unresolved thread fails", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", h.head.String(), reviewSummary))
		h.writeThreads(1)

		result := h.run("42")

		assertReviewGateFail(t, result, "unresolved-threads", "resolve them")
	})

	t.Run("a fully resolved thread set passes", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", h.head.String(), reviewSummary))
		h.writeThreads(0)

		result := h.run("42")

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "review at head from coderabbit")
	})

	t.Run("a review-thread read failure fails closed", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", h.head.String(), reviewSummary))
		h.state.writeRawThreadPage(42, "{not json")

		result := h.run("42")

		assertReviewGateFail(t, result, "review-read-failed", "review threads")
	})

	t.Run("an unreadable issue-comment list fails", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews()
		h.commentsFail = true

		result := h.run("42")

		assertReviewGateFail(t, result, "review-read-failed", "issue comments")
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

	t.Run("a pass certifies the expected head it is asked about", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("docs/configuration/networking.md")
		h.writeReviews()

		result := h.run("42", h.head.String())

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "trivial: no code change")
	})

	t.Run("an expected head the PR is no longer at refuses the run", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("docs/configuration/networking.md")
		h.writeReviews()

		result := h.run("42", strings.Repeat("2", 40))

		assertReviewGateFail(t, result, "review-read-failed", "expected")
		assertContains(t, "stdout", result.Stdout, h.head.String())
	})

	t.Run("expected-head usage errors exit 2", func(t *testing.T) {
		t.Parallel()
		cases := map[string][]string{
			"an empty head":    {"42", ""},
			"a short head":     {"42", "abc123"},
			"a third argument": {"42", strings.Repeat("1", 40), "extra"},
			"not a number":     {"abc", strings.Repeat("1", 40)},
		}
		for name, args := range cases {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				h := newReviewGateHarness(t)

				result := h.run(args...)

				assertStatus(t, result, 2)
			})
		}
	})

	t.Run("help exits 0 with usage", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)

		for _, argument := range []string{"-h", "--help"} {
			result := h.run(argument)

			assertStatus(t, result, 0)
			assertContains(t, "stdout", result.Stdout, "Usage:")
			assertContains(t, "stdout", result.Stdout, "devtool pr-review-gate")
		}
	})

	t.Run("a changed-file list shorter than the PR's count fails closed", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.changedFiles = 3
		h.writeView()
		h.writeFiles("internal/thing.go", "README.md")
		h.writeReviews()

		result := h.run("42")

		assertReviewGateFail(t, result, "review-read-failed", "changed files")
	})

	t.Run("a head that moves while the gate reads fails closed", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		writeJSON(t, filepath.Join(h.dataDir, "view-moved.json"), map[string]any{
			"headRefOid": strings.Repeat("3", 40),
		})
		h.writeFiles("internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", h.head.String(), reviewSummary))
		h.extraEnv = map[string]string{"PR_REVIEW_GATE_VIEW_MOVES": "1"}

		result := h.run("42")

		assertReviewGateFail(t, result, "review-read-failed", "moved")
	})

	t.Run("a reviewed commit that cannot be resolved fails closed", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", strings.Repeat("1", 40), reviewSummary))

		result := h.run("42")

		assertReviewGateFail(t, result, "review-not-at-head", "cannot be resolved")
	})

	t.Run("a review at the head counts when the head is missing from the checkout", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		head := strings.Repeat("2", 40)
		h.viewHead = head
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(
			delegatedReview(h.base.String()),
			newGateReview("coderabbitai[bot]", head, reviewSummary),
		)

		result := h.run("42")

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "review at head from coderabbit")
	})

	t.Run("a head missing from the checkout is a read failure", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.viewHead = strings.Repeat("2", 40)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", h.head.String(), reviewSummary))

		result := h.run("42")

		assertReviewGateFail(t, result, "review-read-failed", "head")
	})

	t.Run("classification does not require DEVTOOL_REPO_ROOT", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews()
		h.extraEnv = map[string]string{"DEVTOOL_REPO_ROOT": ""}

		result := h.run("42")

		assertReviewGateFail(t, result, "no-review", "request a review")
	})

	t.Run("a docs-only PR passes without DEVTOOL_REPO_ROOT", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("docs/configuration/networking.md")
		h.writeReviews()
		h.extraEnv = map[string]string{"DEVTOOL_REPO_ROOT": ""}

		result := h.run("42")

		assertStatus(t, result, 0)
		assertReviewGatePass(t, result, "trivial: no code change")
	})
}

// reviewGateHarness drives the gate against a real git fixture and a fake gh.
// The fixture holds a base commit on `main` and a head commit on `work`, so a
// review's commit id can be a hash the gate resolves.
type reviewGateHarness struct {
	t          *testing.T
	repo       *Repo
	base       plumbing.Hash
	head       plumbing.Hash
	baseBranch string
	viewHead   string
	// viewBase overrides the base commit the API reports, for a server that is
	// ahead of the local branch.
	viewBase string
	// changedFiles is the pull request's own changed-file count, as the API
	// reports it; a list shorter than this one is incomplete.
	changedFiles int
	binDir       string
	dataDir      string
	argvPath     string
	// state writes the pr-review-state snapshot fixture files the fake serves
	// GraphQL review-thread pages from, into the same data dir.
	state *prReviewStateHarness

	filesFail    bool
	reviewsFail  bool
	commentsFail bool
	checksFail   bool
	// pathPrefix holds a directory to put in front of PATH, for a shim that must
	// shadow a command the gate runs.
	pathPrefix string
	// extraEnv is added to the command's environment, for a variable the gate
	// must not be steered by.
	extraEnv map[string]string
}

func newReviewGateHarness(t *testing.T) *reviewGateHarness {
	t.Helper()
	repo := New(t)
	repo.Write("README.md", readmeText("line1", "line10"))
	repo.Write("internal/repeated.go", repeatedBlocks("TARGET", "TARGET"))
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
	writeJSON(t, filepath.Join(dataDir, "user.json"), map[string]any{"login": "inoio"})
	writeJSON(t, filepath.Join(dataDir, "permissions.json"), map[string]string{
		"inoio":         "admin",
		"magro":         "admin",
		"maintainer":    "write",
		"driveby":       "read",
		"reviewer[bot]": "write",
	})
	binDir := BinDir(t, "gh")
	argvPath := filepath.Join(root, "argv.txt")
	h := &reviewGateHarness{
		t:          t,
		repo:       repo,
		base:       base,
		head:       head,
		baseBranch: "main",
		binDir:     binDir,
		dataDir:    dataDir,
		argvPath:   argvPath,
		state: &prReviewStateHarness{
			t:        t,
			binDir:   binDir,
			workDir:  repo.Dir(),
			dataDir:  dataDir,
			argvPath: argvPath,
		},
	}
	h.writeThreads(0)
	return h
}

func (h *reviewGateHarness) advance(content string) {
	h.t.Helper()
	h.repo.Write("internal/thing.go", content)
	h.head = h.repo.Commit("fix")
}

func (h *reviewGateHarness) advanceMainWith(file string) {
	h.t.Helper()
	h.repo.Checkout("main")
	h.repo.Write(file, "main moved\n")
	h.repo.Commit("main moves")
	h.repo.Checkout("work")
}

func (h *reviewGateHarness) editReadme(content string) plumbing.Hash {
	h.t.Helper()
	h.repo.Checkout("work")
	h.repo.Write("README.md", content)
	return h.repo.Commit("head edits the readme")
}

func (h *reviewGateHarness) editRepeated(first, second string) plumbing.Hash {
	h.t.Helper()
	h.repo.Checkout("work")
	h.repo.Write("internal/repeated.go", repeatedBlocks(first, second))
	return h.repo.Commit("head edits a repeated block")
}

func repeatedBlocks(first, second string) string {
	const block = "a1\na2\na3\n"
	const after = "a4\na5\na6\n"
	return block + first + "\n" + after + strings.Repeat("filler\n", 11) +
		block + second + "\n" + after
}

func readmeText(first, last string) string {
	lines := make([]string, 0, 10)
	lines = append(lines, first)
	for number := 2; number <= 9; number++ {
		lines = append(lines, fmt.Sprintf("line%d", number))
	}
	return strings.Join(append(lines, last), "\n") + "\n"
}

func (h *reviewGateHarness) mergeSameFileIntoWork(mainReadme, mergedReadme string) {
	h.t.Helper()
	h.repo.Checkout("main")
	h.repo.Write("README.md", mainReadme)
	advanced := h.repo.Commit("main edits the same file")
	h.repo.SetBranch("union", advanced)
	h.repo.Checkout("union")
	h.repo.Write("README.md", mergedReadme)
	h.repo.Write("internal/thing.go", "package thing\n")
	union := h.repo.Commit("union")
	h.repo.Checkout("work")
	h.head = h.repo.MergeCommit("Merge main into work", h.head, union)
}

func (h *reviewGateHarness) mergeMainIntoWork() {
	h.t.Helper()
	h.head = h.mergeAdvancedBranchIntoWork("main", "main-moved.txt", h.head)
}

func (h *reviewGateHarness) mergeAdvancedBranchIntoWork(
	branch string,
	file string,
	reviewed plumbing.Hash,
) plumbing.Hash {
	h.t.Helper()
	h.repo.Checkout(branch)
	h.repo.Write(file, branch+" moved\n")
	advanced := h.repo.Commit(branch + " moves")
	h.repo.SetBranch("union", advanced)
	h.repo.Checkout("union")
	h.repo.Write("internal/thing.go", "package thing\n")
	union := h.repo.Commit("union")
	h.repo.Checkout("work")
	return h.repo.MergeCommit("Merge "+branch+" into work", reviewed, union)
}

func (h *reviewGateHarness) rebaseOntoMovedMain() {
	h.t.Helper()
	h.repo.Checkout("main")
	h.repo.Write("other.txt", "main moved\n")
	mainHead := h.repo.Commit("main moves")
	h.repo.SetBranch("work", mainHead)
	h.repo.Checkout("work")
	h.repo.Write("internal/thing.go", "package thing\n")
	h.head = h.repo.Commit("head rebased")
}

func (h *reviewGateHarness) run(args ...string) ScriptResult {
	h.t.Helper()
	return h.runIn(h.repo.Dir(), args...)
}

func (h *reviewGateHarness) runIn(dir string, args ...string) ScriptResult {
	h.t.Helper()
	_ = os.Remove(h.argvPath)
	env := map[string]string{
		"PR_REVIEW_GATE_FAKE_GH":       "1",
		"PR_REVIEW_GATE_DIR":           h.dataDir,
		"PR_REVIEW_GATE_FILES_FAIL":    "",
		"PR_REVIEW_GATE_REVIEWS_FAIL":  "",
		"PR_REVIEW_GATE_COMMENTS_FAIL": "",
		"PR_REVIEW_GATE_CHECKS_FAIL":   "",
		"PR_REVIEW_GATE_VIEW_MOVES":    "",
		"PR_REVIEW_STATE_FAKE_GH":      "1",
		"PR_REVIEW_STATE_DIR":          h.dataDir,
		"DEVTOOL_REPO_ROOT":            repositoryRoot(h.t),
		"GH_ARGV":                      h.argvPath,
		"PATH":                         pathWith(h.pathPrefix, h.binDir, envOption("PATH")),
	}
	maps.Copy(env, h.extraEnv)
	if h.filesFail {
		env["PR_REVIEW_GATE_FILES_FAIL"] = "1"
	}
	if h.reviewsFail {
		env["PR_REVIEW_GATE_REVIEWS_FAIL"] = "1"
	}
	if h.commentsFail {
		env["PR_REVIEW_GATE_COMMENTS_FAIL"] = "1"
	}
	if h.checksFail {
		env["PR_REVIEW_GATE_CHECKS_FAIL"] = "1"
	}
	return RunDevtool(h.t, dir, env, append([]string{"pr-review-gate"}, args...)...)
}

func (h *reviewGateHarness) writeView() {
	h.t.Helper()
	head := h.head.String()
	if h.viewHead != "" {
		head = h.viewHead
	}
	baseOID := h.repo.BranchHash(h.baseBranch).String()
	if h.viewBase != "" {
		baseOID = h.viewBase
	}
	writeJSON(h.t, filepath.Join(h.dataDir, "view.json"), map[string]any{
		"headRefOid":   head,
		"baseRefName":  h.baseBranch,
		"baseRefOid":   baseOID,
		"changedFiles": h.changedFiles,
	})
}

func (h *reviewGateHarness) writeThreads(unresolved int) {
	h.t.Helper()
	h.state.writeThreads(42, prReviewStateThreads(unresolved, 0)...)
}

func (h *reviewGateHarness) writeChecks(checks ...gateCheck) {
	h.t.Helper()
	if checks == nil {
		checks = []gateCheck{}
	}
	writeJSON(h.t, filepath.Join(h.dataDir, "checks.json"), checks)
}

type gateCheck struct {
	Name   string `json:"name"`
	Bucket string `json:"bucket"`
}

func (h *reviewGateHarness) writeFiles(paths ...string) {
	h.t.Helper()
	entries := make([]gateFile, 0, len(paths))
	for _, path := range paths {
		entries = append(entries, gateFile{Filename: path})
	}
	writeJSON(h.t, filepath.Join(h.dataDir, "files.json"), entries)
}

func (h *reviewGateHarness) configureMergeDriver(path string) {
	h.t.Helper()
	h.writeInfoAttributes(path + " merge=keepours\n")
	h.extraEnv = driverEnvironment("keepours")
}

func driverEnvironment(name string) map[string]string {
	return configEnvironment("merge."+name+".driver", "true")
}

func configEnvironment(key, value string) map[string]string {
	return configEnvironments(key, value)
}

func configEnvironments(keyValues ...string) map[string]string {
	env := map[string]string{"GIT_CONFIG_COUNT": strconv.Itoa(len(keyValues) / 2)}
	for index := 0; index < len(keyValues); index += 2 {
		env["GIT_CONFIG_KEY_"+strconv.Itoa(index/2)] = keyValues[index]
		env["GIT_CONFIG_VALUE_"+strconv.Itoa(index/2)] = keyValues[index+1]
	}
	return env
}

func (h *reviewGateHarness) configureCleanFilter() {
	h.t.Helper()
	script := filepath.Join(h.t.TempDir(), "clean.sh")
	testutil.WriteExecutable(h.t, script, []byte("#!/usr/bin/env bash\nprintf 'const\\n'\n"))
	h.writeInfoAttributes("README.md filter=const\n")
	h.extraEnv = configEnvironments(
		"merge.renormalize", "true",
		"filter.const.clean", script,
	)
}

func (h *reviewGateHarness) writeInfoAttributes(text string) {
	h.t.Helper()
	attributes := filepath.Join(h.repo.Dir(), ".git", "info", "attributes")
	if err := os.MkdirAll(filepath.Dir(attributes), 0o750); err != nil {
		h.t.Fatalf("create info dir: %v", err)
	}
	if err := os.WriteFile(attributes, []byte(text), 0o600); err != nil {
		h.t.Fatalf("write attributes: %v", err)
	}
}

func defaultDriverEnvironment() map[string]string {
	return map[string]string{
		"GIT_CONFIG_COUNT":   "2",
		"GIT_CONFIG_KEY_0":   "merge.default",
		"GIT_CONFIG_VALUE_0": "keepours",
		"GIT_CONFIG_KEY_1":   "merge.keepours.driver",
		"GIT_CONFIG_VALUE_1": "true",
	}
}

func (h *reviewGateHarness) writeRename(from, to string) {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.dataDir, "files.json"), []gateFile{
		{Filename: to, PreviousFilename: from},
	})
}

type gateFile struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename,omitempty"`
}

func (h *reviewGateHarness) writeComments(comments ...fakeIssueComment) {
	h.t.Helper()
	h.state.writeComments(comments...)
}

func codeRabbitCoverageMarker(commit, kind string) string {
	return "<!-- final_review_risk_coverage:{\"sourceCommitId\":\"" + commit +
		"\",\"coveredCommitId\":\"" + commit + "\",\"kind\":\"" + kind + "\"} -->"
}

func codeRabbitRiskBlock(coverageLine string) string {
	return "<!-- final_review_risk_start -->\n" + coverageLine + "\n<!-- final_review_risk_end -->\n"
}

func codeRabbitSummaryBody(commit string) string {
	return "<!-- coderabbit-ai-generated:v1 -->\n" +
		"<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
		codeRabbitRiskBlock(codeRabbitCoverageMarker(commit, "reviewed")) +
		"No actionable comments were generated in the recent review."
}

func codeRabbitActiveSkipBody(extra string) string {
	return "<!-- coderabbit-ai-generated:v1 -->\n\n" +
		"<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
		"<!-- This is an auto-generated comment: skip review by coderabbit.ai -->\n\n" +
		"> [!IMPORTANT]\n> ## Review skipped\n>\n" +
		"> Auto reviews are limited based on label configuration.\n\n" +
		"<!-- end of auto-generated comment: skip review by coderabbit.ai -->\n\n" +
		"<!-- autopilot:start -->\n- [ ] Autofix\n<!-- autopilot:end -->\n" +
		extra
}

func codeRabbitRetainedSkipSummaryBody(commit string) string {
	return "<!-- coderabbit-ai-generated:v1 -->\n\n" +
		"<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
		"<!-- review_stack_entry_start -->\n\n" +
		"<a href=\"https://app.coderabbit.ai/change-stack/inoio/agents-sandbox/pull/1322\">Explain Change</a>\n\n" +
		"<!-- review_stack_entry_end -->\n" +
		"<!-- This is an auto-generated comment: skip review by coderabbit.ai -->\n\n" +
		"> [!IMPORTANT]\n> ## Review skipped\n>\n" +
		"> Auto incremental reviews are disabled on this repository.\n\n" +
		"<!-- end of auto-generated comment: skip review by coderabbit.ai -->\n\n" +
		"<!-- recent_review_status_start -->\n\n" +
		"No actionable comments were generated in the recent review.\n\n" +
		"<!-- recent_review_status_end -->\n" +
		"<strong>Merge Risk:</strong> High · previous review\n\n" +
		codeRabbitRiskBlock(codeRabbitCoverageMarker(commit, "reviewed")) +
		"**Architecture findings**\n" +
		"- **Minor:** Retained skip summary finding.\n"
}

func (h *reviewGateHarness) writeReviews(reviews ...gateReview) {
	h.t.Helper()
	if reviews == nil {
		reviews = []gateReview{}
	}
	writeJSON(h.t, filepath.Join(h.dataDir, "reviews.json"), reviews)
}

type gateReview struct {
	User     gateReviewUser `json:"user"`
	State    string         `json:"state"`
	CommitID string         `json:"commit_id"`
	Body     string         `json:"body"`
}

type gateReviewUser struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

func newGateReview(login, commit, body string) gateReview {
	userType := "User"
	if strings.HasSuffix(login, "[bot]") {
		userType = "Bot"
	}
	return gateReview{
		User:     gateReviewUser{Login: login, Type: userType},
		State:    "COMMENTED",
		CommitID: commit,
		Body:     body,
	}
}

const reviewSummary = "Actionable comments posted: 1"

func approvedGateReview(login, commit, body string) gateReview {
	review := newGateReview(login, commit, body)
	review.State = "APPROVED"
	return review
}

func delegatedReview(commit string) gateReview {
	return newGateReview("inoio", commit, "<!-- review-record source=delegated sha="+commit+" -->\n\nNo defects found.")
}

func prReviewGateFakeGh(args []string) (handled bool, stdout, stderr string, status int) {
	if envOption("PR_REVIEW_GATE_FAKE_GH") == "" || len(args) < 2 {
		return false, "", "", 0
	}
	joined := strings.Join(args, " ")
	if containsArg(args, "--slurp") && (containsArg(args, "--jq") || containsArg(args, "-q")) {
		return true, "", "the `--slurp` option is not supported with `--jq` or `--template`\n", 1
	}
	dir := envOption("PR_REVIEW_GATE_DIR")
	switch {
	case args[0] == "api" && strings.Contains(joined, "/files"):
		if envOption("PR_REVIEW_GATE_FILES_FAIL") != "" {
			return true, "", "HTTP 404: Not Found (https://api.github.com)\n", 1
		}
		return prReviewGateServeSlurped(args, filepath.Join(dir, "files.json"))
	case args[0] == "pr" && args[1] == "view":
		if envOption("PR_REVIEW_GATE_VIEW_MOVES") != "" && !strings.Contains(joined, "baseRefOid") {
			return prReviewGateServe(args, filepath.Join(dir, "view-moved.json"))
		}
		return prReviewGateServe(args, filepath.Join(dir, "view.json"))
	case args[0] == "pr" && args[1] == "checks":
		if envOption("PR_REVIEW_GATE_CHECKS_FAIL") != "" {
			return true, "", "HTTP 500: Internal Server Error\n", 1
		}
		checksPath := filepath.Join(dir, "checks.json")
		if _, err := os.Stat(checksPath); err != nil {
			return true, `[{"name":"codecov/patch","bucket":"pass"}]`, "", 0
		}
		return prReviewGateServe(args, checksPath)
	case args[0] == "api" && strings.Contains(joined, "/permission"):
		return prReviewGateServePermission(args, dir)
	case args[0] == "api" && strings.Contains(joined, "/reviews"):
		if envOption("PR_REVIEW_GATE_REVIEWS_FAIL") != "" {
			return true, "", "HTTP 401: Bad credentials (https://api.github.com)\n", 1
		}
		return prReviewGateServeSlurped(args, filepath.Join(dir, "reviews.json"))
	case args[0] == "api" && strings.Contains(joined, "/issues/") && strings.Contains(joined, "/comments"):
		if envOption("PR_REVIEW_GATE_COMMENTS_FAIL") != "" {
			return true, "", "HTTP 500: Internal Server Error (https://api.github.com)\n", 1
		}
		return serveFakeIssueComments(args, dir)
	case args[0] == "api" && args[1] == "user":
		return prReviewGateServe(args, filepath.Join(dir, "user.json"))
	}
	return false, "", "", 0
}

func containsArg(args []string, name string) bool {
	return slices.Contains(args, name)
}

func pathWith(dirs ...string) string {
	parts := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		if dir != "" {
			parts = append(parts, dir)
		}
	}
	return strings.Join(parts, string(os.PathListSeparator))
}

func writeFailingMergeTreeGitShim(tb testing.TB) string {
	tb.Helper()
	return writeGitShim(tb, "merge-tree", "printf 'simulated merge-tree failure\\n' >&2\n    exit 128")
}

func writeExternalDiffShim(tb testing.TB) string {
	tb.Helper()
	path := filepath.Join(tb.TempDir(), "external-diff.sh")
	testutil.WriteExecutable(tb, path, []byte("#!/bin/sh\nprintf '%s\\n' \"$3\"\n"))
	return path
}

func writeGitShim(tb testing.TB, verb, body string) string {
	tb.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		tb.Fatalf("locate git: %v", err)
	}
	return writeGitShimAt(tb, realGit, verb, body)
}

func writeGitShimAt(tb testing.TB, gitPath, verb, body string) string {
	tb.Helper()
	shimDir := tb.TempDir()
	shim := "#!/usr/bin/env bash\n" +
		"for arg in \"$@\"; do\n" +
		"  if [[ \"$arg\" == \"" + verb + "\" ]]; then\n" +
		"    " + body + "\n" +
		"  fi\n" +
		"done\n" +
		"exec " + shellQuote(gitPath) + " \"$@\"\n"
	testutil.WriteExecutable(tb, filepath.Join(shimDir, "git"), []byte(shim))
	return shimDir
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

type fakeIssueComment struct {
	User      fakeIssueCommentUser `json:"user"`
	Body      string               `json:"body"`
	UpdatedAt string               `json:"updated_at,omitempty"`
	CreatedAt string               `json:"created_at,omitempty"`
}

type fakeIssueCommentUser struct {
	Login string `json:"login"`
	Type  string `json:"type,omitempty"`
}

func serveFakeIssueComments(args []string, dir string) (bool, string, string, int) {
	number := ""
	for _, arg := range args {
		if !strings.HasPrefix(arg, "repos/") {
			continue
		}
		parts := strings.Split(arg, "/")
		if len(parts) == 6 && parts[3] == "issues" && parts[5] == "comments" {
			number = parts[4]
		}
	}
	if number == "" {
		return false, "", "", 0
	}
	if message, err := os.ReadFile(filepath.Join(dir, "comments-error-"+number+".txt")); err == nil {
		return true, "", string(message), 1
	}
	path := filepath.Join(dir, "comments-"+number+".json")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return prReviewGateServeDocument(args, "[[]]")
	}
	return prReviewGateServeSlurped(args, path)
}

func prReviewGateServePermission(args []string, dir string) (bool, string, string, int) {
	login := ""
	for _, arg := range args {
		path, found := strings.CutPrefix(arg, "repos/")
		if !found {
			continue
		}
		parts := strings.Split(path, "/")
		if len(parts) == 5 && parts[2] == "collaborators" && parts[4] == "permission" {
			login = parts[3]
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "permissions.json"))
	if err != nil || login == "" {
		return true, "", "fake gh: read permissions.json: " + err.Error() + "\n", 1
	}
	permissions := map[string]string{}
	if unmarshalErr := json.Unmarshal(data, &permissions); unmarshalErr != nil {
		return true, "", "fake gh: decode permissions.json: " + unmarshalErr.Error() + "\n", 1
	}
	permission, ok := permissions[login]
	if !ok {
		return true, "", "gh: Not Found (HTTP 404)\n", 1
	}
	return prReviewGateServeDocument(args, `{"permission":"`+permission+`"}`)
}

func prReviewGateServeSlurped(args []string, path string) (bool, string, string, int) {
	data, err := os.ReadFile(path)
	if err != nil {
		return true, "", "fake gh: read " + filepath.Base(path) + ": " + err.Error() + "\n", 1
	}
	return prReviewGateServeDocument(args, "["+string(data)+"]")
}

func prReviewGateServe(args []string, path string) (bool, string, string, int) {
	data, err := os.ReadFile(path)
	if err != nil {
		return true, "", "fake gh: read " + filepath.Base(path) + ": " + err.Error() + "\n", 1
	}
	return prReviewGateServeDocument(args, string(data))
}

func prReviewGateServeDocument(args []string, doc string) (bool, string, string, int) {
	stdout, stderr, status := serveDocument(args, doc)
	return true, stdout, stderr, status
}

func assertReviewGatePass(t *testing.T, result ScriptResult, reason string) {
	t.Helper()
	want := "review-gate: PR #42: pass (" + reason + ")"
	if got := strings.TrimSuffix(result.Stdout, "\n"); got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
}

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

func TestReviewGateCoveragePatchWarning(t *testing.T) {
	t.Parallel()

	t.Run("a failed codecov/patch warns without failing the gate", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", h.head.String(), reviewSummary))
		h.writeChecks(gateCheck{Name: "codecov/patch", Bucket: "fail"})

		result := h.run("42")

		assertStatus(t, result, 0)
		want := "review-gate: PR #42: pass (review at head from coderabbit)\n" +
			"review-gate: PR #42: warning: codecov/patch fail at " + h.head.String() + "; inspect the Codecov report\n"
		if result.Stdout != want {
			t.Errorf("stdout = %q, want %q", result.Stdout, want)
		}
	})

	t.Run("a missing codecov/patch warns without failing the gate", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", h.head.String(), reviewSummary))
		h.writeChecks()

		result := h.run("42")

		assertStatus(t, result, 0)
		want := "review-gate: PR #42: pass (review at head from coderabbit)\n" +
			"review-gate: PR #42: warning: codecov/patch missing at " + h.head.String() + "; inspect the Codecov report\n"
		if result.Stdout != want {
			t.Errorf("stdout = %q, want %q", result.Stdout, want)
		}
	})

	t.Run("an unreadable checks list warns without failing the gate", func(t *testing.T) {
		t.Parallel()
		h := newReviewGateHarness(t)
		h.writeView()
		h.writeFiles("internal/thing.go")
		h.writeReviews(newGateReview("coderabbitai[bot]", h.head.String(), reviewSummary))
		h.checksFail = true

		result := h.run("42")

		assertStatus(t, result, 0)
		want := "review-gate: PR #42: pass (review at head from coderabbit)\n" +
			"review-gate: PR #42: warning: codecov/patch unreadable at " + h.head.String() +
			": HTTP 500: Internal Server Error\n"
		if result.Stdout != want {
			t.Errorf("stdout = %q, want %q", result.Stdout, want)
		}
	})
}
