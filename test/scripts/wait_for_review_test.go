package scripts

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestWaitForReview drives scripts/wait-for-review.sh: the bounded wait for a
// review at one head - the gate's `pass`, or a fail clause reachable only after
// it found a review of the content - used by the feedback loop instead of a
// sleep loop.
func TestWaitForReview(t *testing.T) {
	t.Parallel()

	const head = "1111111111111111111111111111111111111111"
	const moved = "2222222222222222222222222222222222222222"

	t.Run("passes at the head and prints the gate's verdict", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments()
		h.writeGate(1, "")

		result := h.run("42", head, "0")

		assertStatus(t, result, 0)
		if got := strings.TrimSuffix(
			result.Stdout,
			"\n",
		); got != "review-gate: PR #42: pass (review at head from delegated)" {
			t.Errorf("stdout = %q, want the gate's verdict line", got)
		}
		if got := h.gateCalls(); got != 1 {
			t.Errorf("gate ran %d times, want 1", got)
		}
	})

	t.Run("polls until the gate passes", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments()
		h.writeGate(2, "")

		result := h.run("42", head, "60")

		assertStatus(t, result, 0)
		if got := h.gateCalls(); got != 2 {
			t.Errorf("gate ran %d times, want 2", got)
		}
	})

	t.Run("a review with unresolved threads returns at the head", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments()
		// The review landed; its findings are still open. The gate fails clause 3,
		// which it reaches only after clause 2 found a review at the content, so a
		// review exists at the head and the waiter must return instead of burning
		// its timeout waiting for the gate to pass.
		h.writeGateScript(
			"printf 'review-gate: PR #%s: fail (unresolved-threads)\\n' \"$1\"\n" +
				"printf 'review-gate: PR #%s: next: 2 review thread(s) are unresolved; reply with the fix, resolve them, and re-run\\n' \"$1\"\n" +
				"exit 1\n",
		)

		result := h.run("42", head, "0")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "fail (unresolved-threads)")
		assertContains(t, "stdout", result.Stdout, "2 review thread(s) are unresolved")
		if got := h.gateCalls(); got != 1 {
			t.Errorf("gate ran %d times, want 1 (the review is the event)", got)
		}
	})

	t.Run("a review that needs a hosted source returns at the head", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments()
		// Clause 4 also follows clause 2: a delegated review covers the content,
		// so the review this wait is for has landed and only the source remains.
		h.writeGateScript(
			"printf 'review-gate: PR #%s: fail (hosted-review-required)\\n' \"$1\"\n" +
				"printf 'review-gate: PR #%s: next: this change touches a high-risk path and only a delegated review covers it\\n' \"$1\"\n" +
				"exit 1\n",
		)

		result := h.run("42", head, "0")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "fail (hosted-review-required)")
		if got := h.gateCalls(); got != 1 {
			t.Errorf("gate ran %d times, want 1 (the review is the event)", got)
		}
	})

	t.Run("a review at the head still waits for a head that moved with it", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments()
		// The review names the waited-for head, but the head moves while the gate
		// runs: the confirmation still applies, so the review is not reported for
		// a revision no longer at the head.
		h.writeGateScript(
			fmt.Sprintf("printf '{\"headRefOid\":\"%s\"}\\n' > %s\n", moved, shellQuote(h.headPath())) +
				"printf 'review-gate: PR #%s: fail (unresolved-threads)\\n' \"$1\"\n" +
				"exit 1\n",
		)

		result := h.run("42", head, "0")

		assertStatus(t, result, 3)
		assertContains(t, "stdout", result.Stdout, "the head moved")
	})

	t.Run("a review that is not at the head keeps waiting", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments()
		// A review exists, but not at this content: the wait is for a review at the
		// head, so this verdict is not the event.
		h.writeGateScript(
			"printf 'review-gate: PR #%s: fail (review-not-at-head)\\n' \"$1\"\n" +
				"printf 'review-gate: PR #%s: next: request a review of the current head\\n' \"$1\"\n" +
				"exit 1\n",
		)

		result := h.run("42", head, "0")

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "no confirmed review at "+head)
	})

	t.Run("a head that moved ends the wait", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(moved)
		h.writeComments()
		h.writeGate(1, "")

		result := h.run("42", head, "60")

		assertStatus(t, result, 3)
		assertContains(t, "stdout", result.Stdout, "the head moved")
		assertContains(t, "stdout", result.Stdout, head)
		assertContains(t, "stdout", result.Stdout, moved)
	})

	t.Run("a pass is not reported for a head that moved while the gate ran", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments()
		// The gate passes, but the head moves before the waiter can report it:
		// the review it names belongs to a revision no longer at the head.
		h.writeGate(1, fmt.Sprintf("printf '{\"headRefOid\":\"%s\"}\\n' > %s\n", moved, shellQuote(h.headPath())))

		result := h.run("42", head, "0")

		assertStatus(t, result, 3)
		assertContains(t, "stdout", result.Stdout, "the head moved")
	})

	t.Run("a transient failure to confirm the head does not lose the pass", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments()
		h.writeGate(1, "")
		// The read before the gate succeeds; the confirming read fails once and
		// its retry succeeds, so the pass is reported.
		h.extraEnv = map[string]string{"WAIT_FOR_REVIEW_HEAD_FAIL_READS": "2"}

		result := h.run("42", head, "60")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "pass (review at head from delegated)")
	})

	t.Run("a warning on a successful head read does not become the head", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments()
		h.writeGate(1, "")
		// A real gh warns on stderr while succeeding. Merged into the read's
		// stdout, the warning would be part of the value compared against the
		// head, and the waiter would report a head that never moved.
		h.extraEnv = map[string]string{"WAIT_FOR_REVIEW_HEAD_WARN_ON_SUCCESS": "1"}

		result := h.run("42", head, "60")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "pass (review at head from delegated)")
		assertNotContains(t, "stdout", result.Stdout, "token scope")
	})

	t.Run("a pass is not reported when the head cannot be confirmed", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments()
		h.writeGate(1, "")
		// Every read after the first one fails: the gate keeps passing, but the
		// waiter never reports a head it could not verify.
		h.extraEnv = map[string]string{"WAIT_FOR_REVIEW_HEAD_FAIL_FROM": "2"}

		result := h.run("42", head, "0")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "could not be re-read")
		if got := strings.TrimSpace(result.Stdout); got == "review-gate: PR #42: pass (review at head from delegated)" {
			t.Errorf("the waiter reported the pass despite the head it could not confirm: %q", got)
		}
	})

	t.Run("a rate-limit notice after the review request ends the wait and is printed", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments(
			reviewRequest(),
			codeRabbitComment(noticedAfterRequest, rateLimitNotice),
		)
		h.writeGate(99, "")

		result := h.run("42", head, "60")

		assertStatus(t, result, 4)
		assertContains(t, "stdout", result.Stdout, "Review limit reached")
		assertContains(t, "stdout", result.Stdout, "rate limited by coderabbit.ai")
		assertContains(t, "argv", h.argv(), "/issues/42/comments")
	})

	t.Run("a too-many-files skip after the request ends the wait and is printed", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments(
			reviewRequest(),
			codeRabbitComment(noticedAfterRequest, tooManyFilesNotice),
		)
		h.writeGate(99, "")

		result := h.run("42", head, "60")

		assertStatus(t, result, 6)
		assertContains(t, "stdout", result.Stdout, "Too many files!")
		assertContains(t, "stdout", result.Stdout, "too many files")
		assertContains(t, "stdout", result.Stdout, "request Greptile or a delegated round instead")
	})

	t.Run("a too-many-files skip before the head does not end the wait", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments(codeRabbitComment(beforeHead, tooManyFilesNotice))
		h.writeGate(2, "")

		result := h.run("42", head, "60")

		assertStatus(t, result, 0)
	})

	t.Run("a summary that quotes the too-many-files wording does not end the wait", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments(
			reviewRequest(),
			codeRabbitComment(noticedAfterRequest,
				"<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n\n"+
					"> [!NOTE]\n> The docs quote \"Too many files!\" as the skip wording.\n"),
		)
		h.writeGate(2, "")

		result := h.run("42", head, "60")

		assertStatus(t, result, 0)
	})

	t.Run("a notice quoted in a code block does not end the wait", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments(
			reviewRequest(),
			codeRabbitComment(noticedAfterRequest,
				"<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n\n"+
					"```\n> ## Review limit reached\n> ## Too many files!\n```\n"),
		)
		h.writeGate(2, "")

		result := h.run("42", head, "60")

		assertStatus(t, result, 0)
	})

	t.Run("a notice before the head does not end the wait", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		// The notice predates the head it would have to cover.
		h.writeComments(codeRabbitComment(beforeHead, rateLimitNotice))
		h.writeGate(2, "")

		result := h.run("42", head, "60")

		assertStatus(t, result, 0)
		if got := h.gateCalls(); got != 2 {
			t.Errorf("gate ran %d times, want 2 (the wait kept polling)", got)
		}
	})

	t.Run("a notice after the head but before the last request does not end the wait", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		// The notice answers the earlier round; the request that follows it is
		// the round this wait is for.
		h.writeComments(
			codeRabbitComment(noticedAfterHead, rateLimitNotice),
			reviewRequest(),
		)
		h.writeGate(2, "")

		result := h.run("42", head, "60")

		assertStatus(t, result, 0)
	})

	t.Run("with a label request, a notice after the label ends the wait", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		// No request comment: the round was asked for by adding the review-ready
		// label, so the label add is the anchor a notice has to follow.
		h.writeComments(codeRabbitComment(noticedAfterHead, rateLimitNotice))
		h.writeLabeledReviewReady(labeledBeforeNotice)
		h.writeGate(99, "")

		result := h.run("42", head, "60")

		assertStatus(t, result, 4)
	})

	t.Run("a stale notice is ignored after a fresh label add", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		// The notice answered an earlier round on this head; the label was added
		// again for this one, and no comment says so.
		h.writeComments(codeRabbitComment(noticedAfterHead, rateLimitNotice))
		h.writeLabeledReviewReady(requestedAt)
		h.writeGateScript("printf 'review-gate: PR #%s: fail (no-review)\\n' \"$1\"\nexit 1\n")

		result := h.run("42", head, "1")

		assertStatus(t, result, 1)
		assertNotContains(t, "stdout", result.Stdout, "Review limit reached")
	})

	t.Run("a notice updated after a label re-add ends the wait", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments(editedRateLimitNotice(noticedAfterRequest))
		h.writeLabeledReviewReady(requestedAt)
		h.writeGateScript("printf 'review-gate: PR #%s: fail (no-review)\\n' \"$1\"\nexit 1\n")

		result := h.run("42", head, "1")

		assertStatus(t, result, 4)
		assertContains(t, "stdout", result.Stdout, "Review limit reached")
	})

	t.Run("a summary that quotes the notice wording does not end the wait", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		// This branch's own docs describe the notice's wording, and a review
		// summarizes them; the summary is not the notice.
		h.writeComments(
			reviewRequest(),
			codeRabbitComment(noticedAfterRequest, summaryQuotingTheNotice),
		)
		h.writeGate(2, "")

		result := h.run("42", head, "60")

		assertStatus(t, result, 0)
	})

	t.Run("a CodeRabbit prose mention of rate limits does not end the wait", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		// A summary sentence, not the notice: it merely mentions the limits.
		h.writeComments(
			reviewRequest(),
			codeRabbitComment(
				noticedAfterRequest,
				"They also document token sources for launcher and prebuild lookups, with anonymous rate limits when no token is available.",
			),
		)
		h.writeGate(2, "")

		result := h.run("42", head, "60")

		assertStatus(t, result, 0)
	})

	t.Run("a notice from another author does not end the wait", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments(humanComment(noticedAfterRequest, rateLimitNotice))
		h.writeGate(2, "")

		result := h.run("42", head, "60")

		assertStatus(t, result, 0)
	})

	t.Run("a gate usage error ends the wait", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments()
		h.writeGateScript("printf 'review-gate: expected one PR number\\n' >&2\nexit 2\n")

		result := h.run("42", head, "60")

		assertStatus(t, result, 5)
		assertContains(t, "stdout", result.Stdout, "exited 2")
		if got := h.gateCalls(); got != 1 {
			t.Errorf("gate ran %d times, want 1 (a usage error is not retried)", got)
		}
	})

	t.Run("a gate that cannot read the PR ends the wait after three polls", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments()
		h.writeGateVerdict(99, "review-read-failed", "")

		result := h.run("42", head, "60")

		assertStatus(t, result, 5)
		assertContains(t, "stdout", result.Stdout, "could not read the PR on 3 consecutive polls")
		if got := h.gateCalls(); got != 3 {
			t.Errorf("gate ran %d times, want 3", got)
		}
	})

	t.Run("a timeout prints the gate's last verdict", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments()
		h.writeGate(99, "")

		result := h.run("42", head, "0")

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "no confirmed review at "+head)
		assertContains(t, "stdout", result.Stdout, "fail (no-review)")
	})

	t.Run("a timeout with a leading zero still expires", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments()
		h.writeGateScript("printf 'review-gate: PR #%s: fail (no-review)\\n' \"$1\"\nexit 1\n")
		h.extraEnv = map[string]string{"WAIT_FOR_REVIEW_POLL_SECONDS": "1"}

		// `08` passes the whole-seconds validation; read as arithmetic without
		// a decimal base it is an invalid octal literal, and the wait would
		// never time out.
		result := h.run("42", head, "08")

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "after 8s")
	})

	t.Run("the gate is asked about the head the waiter read", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments()
		// Only a gate asked about the waited-for head can certify it: a gate
		// called with the PR number alone answers for whatever head it reads.
		h.writeGateScript(
			"if [[ \"${2:-}\" != \"" + head + "\" ]]; then\n" +
				"  printf 'review-gate: PR #%s: fail (review-read-failed)\\n' \"$1\"\n" +
				"  exit 1\n" +
				"fi\n" +
				"printf 'review-gate: PR #%s: pass (review at head from delegated)\\n' \"$1\"\n",
		)

		result := h.run("42", head, "0")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "pass (review at head from delegated)")
	})

	t.Run("a failed commit-time read is retried before a label-requested round is abandoned", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		// No request comment and no label event: the head's own time is the only
		// anchor a notice can follow. One failed read of it must not turn the
		// notice into a timeout.
		h.writeComments(codeRabbitComment(noticedAfterHead, rateLimitNotice))
		h.writeGateScript("printf 'review-gate: PR #%s: fail (no-review)\\n' \"$1\"\nexit 1\n")
		h.extraEnv = map[string]string{"WAIT_FOR_REVIEW_COMMIT_FAIL_READS": "1"}

		result := h.run("42", head, "1")

		assertStatus(t, result, 4)
		assertContains(t, "stdout", result.Stdout, "Review limit reached")
	})

	t.Run("an unconfirmed review resets the read-failure count", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments()
		// Polls 1, 3, and 5 report a read failure; polls 2 and 4 pass with a head
		// that cannot be confirmed. Each reported review breaks the run, even
		// unconfirmed, so the wait is ended by three consecutive failures only
		// after the reset, not by three failures spread across five polls.
		h.writeGateScript(
			"calls=\"$(wc -l < \"$WAIT_FAKE_GATE_CALLS\")\"\n" +
				"if (( calls == 2 || calls == 4 )); then\n" +
				"  printf 'review-gate: PR #%s: pass (review at head from delegated)\\n' \"$1\"\n" +
				"  exit 0\n" +
				"fi\n" +
				"printf 'review-gate: PR #%s: fail (review-read-failed)\\n' \"$1\"\n" +
				"exit 1\n",
		)
		// Reads: poll 1's head read is read 1; poll 2's is read 2 and its three
		// confirmation attempts are reads 3-5; poll 3's is read 6; poll 4's is
		// read 7 and its confirmations 8-10; poll 5's is read 11.
		h.extraEnv = map[string]string{
			"WAIT_FOR_REVIEW_HEAD_FAIL_READS": "3,4,5,8,9,10",
			// macOS `wc -l` pads its count, which the arithmetic comparison
			// accepts and a quoted string match would not.
			"PATH": writePaddedWcShim(t) + string(os.PathListSeparator) + h.binDir +
				string(os.PathListSeparator) + envOption("PATH"),
		}

		result := h.run("42", head, "60")

		assertStatus(t, result, 5)
		assertContains(t, "stdout", result.Stdout, "on 3 consecutive polls")
		if got := h.gateCalls(); got != 7 {
			t.Errorf("gate ran %d times, want 7 (the reviews reset the count)", got)
		}
	})

	t.Run("a review whose head cannot be confirmed still resets the read-failure count", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments()
		// Poll 1 reports a read failure. Poll 2 reports a review through its
		// unresolved-threads clause, but its head cannot be confirmed: that
		// review is the event that resets the count, so polls 3 and 4 count from
		// zero again. Without the reset, poll 4's failure would be the third
		// consecutive one and end the wait instead of letting poll 5's pass
		// report the review.
		h.writeGateScript(
			"calls=\"$(wc -l < \"$WAIT_FAKE_GATE_CALLS\")\"\n" +
				"if (( calls == 1 || calls == 3 || calls == 4 )); then\n" +
				"  printf 'review-gate: PR #%s: fail (review-read-failed)\\n' \"$1\"\n" +
				"  exit 1\n" +
				"fi\n" +
				"if (( calls == 2 )); then\n" +
				"  printf 'review-gate: PR #%s: fail (unresolved-threads)\\n' \"$1\"\n" +
				"  exit 1\n" +
				"fi\n" +
				"printf 'review-gate: PR #%s: pass (review at head from delegated)\\n' \"$1\"\n" +
				"exit 0\n",
		)
		// Poll 2's three confirmation reads fail; every other head read succeeds.
		h.extraEnv = map[string]string{"WAIT_FOR_REVIEW_HEAD_FAIL_READS": "3,4,5"}

		result := h.run("42", head, "60")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "pass (review at head from delegated)")
		assertContains(t, "stderr", result.Stderr, "could not be re-read")
		if got := h.gateCalls(); got != 5 {
			t.Errorf("gate ran %d times, want 5 (the unconfirmed review reset the count)", got)
		}
	})

	t.Run("a notice edited into a summary after the request ends the wait", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		// CodeRabbit answers a round by editing its summary in place, so the
		// notice keeps the summary's creation time, which predates the request.
		h.writeComments(
			editedRateLimitNotice(noticedAfterRequest),
			reviewRequest(),
		)
		h.writeGateScript("printf 'review-gate: PR #%s: fail (no-review)\\n' \"$1\"\nexit 1\n")

		result := h.run("42", head, "1")

		assertStatus(t, result, 4)
		assertContains(t, "stdout", result.Stdout, "Review limit reached")
	})

	t.Run("a stale notice is ignored after a full-review request", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		// `@coderabbitai full review` asks for another round on an already
		// reviewed head, so it moves the anchor like the plain request does: the
		// notice that answered the earlier round is not about this one.
		h.writeComments(
			codeRabbitComment(noticedAfterHead, rateLimitNotice),
			fullReviewRequest(),
		)
		h.writeGateScript("printf 'review-gate: PR #%s: fail (no-review)\\n' \"$1\"\nexit 1\n")

		result := h.run("42", head, "1")

		assertStatus(t, result, 1)
		assertNotContains(t, "stdout", result.Stdout, "Review limit reached")
	})

	t.Run("a notice updated after a full-review request ends the wait", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments(
			editedRateLimitNotice(noticedAfterRequest),
			fullReviewRequest(),
		)
		h.writeGateScript("printf 'review-gate: PR #%s: fail (no-review)\\n' \"$1\"\nexit 1\n")

		result := h.run("42", head, "1")

		assertStatus(t, result, 4)
		assertContains(t, "stdout", result.Stdout, "Review limit reached")
	})

	t.Run("a hanging gate cannot hold the wait past its timeout", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments()
		// The gate blocks for longer than the whole wait, in a child of its own:
		// ending only the gate's shell would leave that child holding the output
		// the waiter is reading.
		h.writeGateScript("sleep 20 &\nwait\n")

		started := time.Now()
		result := h.run("42", head, "1")

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "no confirmed review at "+head)
		assertEndedWithin(t, time.Since(started))
		// Job control puts the gate in its own group; its status reports must not
		// join the verdict text.
		assertNotContains(t, "stdout", result.Stdout, "Terminated")
		assertNotContains(t, "stderr", result.Stderr, "Terminated")
	})

	t.Run("the gate's process tree is gone when the wait times out", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments()
		// The gate's child keeps ticking while it lives: ticks after the wait has
		// returned mean the tree outlived the deadline, and a `gh` or `git`
		// grandchild would hold the wait the same way.
		ticksPath := filepath.Join(h.workDir, "gate-child-ticks.txt")
		h.extraEnv = map[string]string{"WAIT_FAKE_GATE_CHILD_TICKS": ticksPath}
		h.writeGateScript(
			"(\n" +
				"  i=0\n" +
				"  while (( i < 200 )); do\n" +
				"    printf 'tick\\n' >> \"$WAIT_FAKE_GATE_CHILD_TICKS\"\n" +
				"    sleep 0.1\n" +
				"    i=$((i + 1))\n" +
				"  done\n" +
				") &\n" +
				"wait\n",
		)

		started := time.Now()
		result := h.run("42", head, "1")
		assertStatus(t, result, 1)
		assertEndedWithin(t, time.Since(started))

		ticks := strings.Count(readText(t, ticksPath), "tick\n")
		time.Sleep(
			500 * time.Millisecond,
		) //testenv:allow a negative observation needs a window to see the child tick again
		if later := strings.Count(readText(t, ticksPath), "tick\n"); later != ticks {
			t.Errorf("the gate's child kept running after the wait returned: %d ticks, then %d", ticks, later)
		}
	})

	t.Run("a gate child that left the group cannot hold the wait", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments()
		// The gate's child takes a process group of its own with job control, so
		// the waiter's cleanup never reaches it, and it keeps the gate's stderr
		// open while it lives. Stdout already goes to a file the waiter owns, and
		// stderr must too: left on the caller's pipe, a child the cleanup cannot
		// reach would keep the caller's command substitution waiting past the
		// deadline.
		escapedPIDPath := filepath.Join(h.workDir, "escaped-child-pid.txt")
		h.extraEnv = map[string]string{"WAIT_FAKE_GATE_ESCAPED_PID": escapedPIDPath}
		h.writeGateScript(
			"set -m\n" +
				"(\n" +
				"  printf 'gate: escaped child on stderr\\n' >&2\n" +
				"  sleep 10\n" +
				") &\n" +
				"printf '%s\\n' \"$!\" > \"$WAIT_FAKE_GATE_ESCAPED_PID\"\n" +
				"wait\n",
		)
		t.Cleanup(func() { killEscapedChild(t, escapedPIDPath) })

		started := time.Now()
		result := h.run("42", head, "1")

		assertStatus(t, result, 1)
		assertEndedWithin(t, time.Since(started))
		// The gate's stderr is still replayed to the caller's `2>&1` capture, so
		// the diagnostic belongs to the verdict the timeout prints.
		assertContains(t, "stdout", result.Stdout, "escaped child on stderr")
	})

	t.Run("a canceled waiter ends the gate's process tree", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments()
		// The gate's child keeps ticking while it lives. It sits in the gate's own
		// process group, so a SIGTERM to the waiter's group takes the waiter and
		// its watchdog but not the gate: only the waiter's own cleanup can end it,
		// and without one the gate runs on with no deadline at all.
		ticksPath := filepath.Join(h.workDir, "gate-child-ticks.txt")
		h.extraEnv = map[string]string{"WAIT_FAKE_GATE_CHILD_TICKS": ticksPath}
		h.writeGateScript(
			"(\n" +
				"  i=0\n" +
				"  while (( i < 200 )); do\n" +
				"    printf 'tick\\n' >> \"$WAIT_FAKE_GATE_CHILD_TICKS\"\n" +
				"    sleep 0.1\n" +
				"    i=$((i + 1))\n" +
				"  done\n" +
				") &\n" +
				"wait\n",
		)

		waiter := h.start("42", head, "600")
		waitForFirstTick(t, waiter, ticksPath)
		// The supervisor cancels the waiter's process group, the way it gives up on
		// a run: the waiter and its watchdog get the signal, the gate does not.
		if err := syscall.Kill(
			-waiter.Process.Pid, syscall.SIGTERM,
		); err != nil { //testenv:allow the case cancels the process group it started
			t.Fatalf("signal the waiter's group: %v", err)
		}
		if got := assertExits(t, waiter, waitEndsWithin); got != 143 {
			t.Errorf("the waiter's exit status = %d, want 143 (SIGTERM)", got)
		}

		// The cleanup ends the gate's group before the waiter exits, escalating to
		// SIGKILL after a second: the grace is waited out first so a tick already
		// in flight is not read as a survivor.
		assertGateTreeStopped(t, ticksPath)
	})

	t.Run("a second signal during cleanup still ends the gate's tree", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments()
		// The gate ignores TERM, so its group only ends on the cleanup's SIGKILL,
		// a second after the first TERM. A second TERM landing in that window must
		// not kill the cleanup shell with the watchdog already gone: the gate's
		// group would then run on with no deadline at all.
		ticksPath := filepath.Join(h.workDir, "gate-child-ticks.txt")
		h.extraEnv = map[string]string{"WAIT_FAKE_GATE_CHILD_TICKS": ticksPath}
		h.writeGateScript(
			"trap '' TERM\n" +
				"(\n" +
				"  i=0\n" +
				"  while (( i < 200 )); do\n" +
				"    printf 'tick\\n' >> \"$WAIT_FAKE_GATE_CHILD_TICKS\"\n" +
				"    sleep 0.1\n" +
				"    i=$((i + 1))\n" +
				"  done\n" +
				") &\n" +
				"wait\n",
		)

		waiter := h.start("42", head, "600")
		waitForFirstTick(t, waiter, ticksPath)
		if err := syscall.Kill(
			-waiter.Process.Pid, syscall.SIGTERM,
		); err != nil { //testenv:allow the case cancels the process group it started
			t.Fatalf("signal the waiter's group: %v", err)
		}
		time.Sleep(
			250 * time.Millisecond,
		) //testenv:allow the second signal lands while the first cleanup runs
		// The group leader may already be gone; the cleanup shell still holds the
		// group, and ESRCH here means the cleanup ended first, which is the healthy
		// outcome.
		_ = syscall.Kill(
			-waiter.Process.Pid,
			syscall.SIGTERM,
		) //testenv:allow the second signal races the cleanup's own exit
		if got := assertExits(t, waiter, waitEndsWithin); got != 143 {
			t.Errorf("the waiter's exit status = %d, want 143 (SIGTERM)", got)
		}

		assertGateTreeStopped(t, ticksPath)
	})

	t.Run("a poll interval with a leading zero is a usage error", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		// The accepted form is a nonzero digit followed by digits, so a leading
		// zero is refused the same way zero is.
		h.extraEnv = map[string]string{"WAIT_FOR_REVIEW_POLL_SECONDS": "08"}

		result := h.run("42", head, "3")

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "positive whole number of seconds")
	})

	t.Run("a poll interval of zero is a usage error", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		// A zero interval would spin the poll loop with no sleep at all.
		h.extraEnv = map[string]string{"WAIT_FOR_REVIEW_POLL_SECONDS": "0"}

		result := h.run("42", head, "60")

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "positive whole number of seconds")
	})

	t.Run("a hanging head read cannot hold the wait past its timeout", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments()
		h.writeGateScript("printf 'review-gate: PR #%s: fail (no-review)\\n' \"$1\"\nexit 1\n")
		h.extraEnv = map[string]string{"WAIT_FOR_REVIEW_HEAD_SLEEP_SECONDS": "20"}

		started := time.Now()
		result := h.run("42", head, "1")

		assertStatus(t, result, 1)
		assertEndedWithin(t, time.Since(started))
	})

	t.Run("a hanging notice read cannot hold the wait past its timeout", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments()
		h.writeGateScript("printf 'review-gate: PR #%s: fail (no-review)\\n' \"$1\"\nexit 1\n")
		h.extraEnv = map[string]string{"WAIT_FOR_REVIEW_COMMENTS_SLEEP_SECONDS": "20"}

		started := time.Now()
		result := h.run("42", head, "1")

		assertStatus(t, result, 1)
		assertEndedWithin(t, time.Since(started))
	})

	t.Run("the initial commit-time read is inside the budget", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		h.writeComments()
		h.writeGateScript("printf 'review-gate: PR #%s: fail (no-review)\\n' \"$1\"\nexit 1\n")
		// The anchor reads run before the loop: they must not outlast the wait.
		h.extraEnv = map[string]string{"WAIT_FOR_REVIEW_COMMIT_SLEEP_SECONDS": "10"}

		started := time.Now()
		result := h.run("42", head, "1")

		assertStatus(t, result, 1)
		assertEndedWithin(t, time.Since(started))
	})

	t.Run("a notice whose latest update predates the request is ignored", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeHead(head)
		// An earlier round's notice, edited before this round was asked for: the
		// anchor is what the comment was last updated at, not when it appeared.
		h.writeComments(
			editedRateLimitNotice(noticedAfterHead),
			reviewRequest(),
		)
		h.writeGateScript("printf 'review-gate: PR #%s: fail (no-review)\\n' \"$1\"\nexit 1\n")

		result := h.run("42", head, "1")

		assertStatus(t, result, 1)
		assertNotContains(t, "stdout", result.Stdout, "Review limit reached")
	})

	t.Run("usage errors exit 2", func(t *testing.T) {
		t.Parallel()
		cases := map[string][]string{
			"no arguments":     {},
			"no head":          {"42"},
			"not a number":     {"abc", head},
			"not a full head":  {"42", "abc123"},
			"too many args":    {"42", head, "60", "extra"},
			"timeout nonsense": {"42", head, "soon"},
		}
		for name, args := range cases {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				h := newWaitForReviewHarness(t)

				result := h.run(args...)

				assertStatus(t, result, 2)
				assertContains(t, "stderr", result.Stderr, "Usage:")
			})
		}
	})

	t.Run("a temporary file that cannot be created leaves none behind", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		tmpDir := t.TempDir()
		// The waiter's second temporary file cannot be created: the first one,
		// already on disk, must not survive the exit.
		h.extraEnv = map[string]string{
			"TMPDIR": tmpDir,
			"PATH": writeFailingSecondMktempShim(t) + string(os.PathListSeparator) + h.binDir +
				string(os.PathListSeparator) + envOption("PATH"),
		}

		result := h.run("42", head, "60")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "could not create a temporary file")
		if entries, err := os.ReadDir(tmpDir); err != nil {
			t.Fatalf("read the temporary directory: %v", err)
		} else if len(entries) != 0 {
			names := make([]string, 0, len(entries))
			for _, entry := range entries {
				names = append(names, entry.Name())
			}
			t.Errorf("the failed run left temporary files behind: %v", names)
		}
	})
}

// waitForReviewHarness drives the waiter with a fake gh, a fake gate, and the
// smallest poll interval the waiter accepts, so only the polls a case exercises
// sleep.
type waitForReviewHarness struct {
	t        *testing.T
	binDir   string
	workDir  string
	dataDir  string
	argvPath string
	gatePath string
	// extraEnv overrides the harness's environment, for the fake gh's head-read
	// failure knobs.
	extraEnv map[string]string
}

func newWaitForReviewHarness(t *testing.T) *waitForReviewHarness {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		t.Fatalf("create data dir: %v", err)
	}
	h := &waitForReviewHarness{
		t:        t,
		binDir:   BinDir(t, "gh"),
		workDir:  root,
		dataDir:  dataDir,
		argvPath: filepath.Join(root, "argv.txt"),
	}
	h.writeCommit(headCommitTime)
	h.writeLabeledReviewReady()
	return h
}

func (h *waitForReviewHarness) run(args ...string) ScriptResult {
	h.t.Helper()
	_ = os.Remove(h.argvPath)
	return RunScript(
		h.t, h.workDir, h.environment(), repositoryScript(h.t, "wait-for-review.sh"), args...)
}

// start launches the waiter as run does and leaves it running, in a process group
// of its own, so a case can cancel it the way a supervisor does. Its output goes
// to files rather than pipes: a copy through a pipe would wait for every writer
// the canceled tree still holds, not for the waiter.
func (h *waitForReviewHarness) start(args ...string) *exec.Cmd {
	h.t.Helper()
	_ = os.Remove(h.argvPath)
	stdout, err := os.Create(filepath.Join(h.workDir, "waiter-stdout.txt"))
	if err != nil {
		h.t.Fatalf("create the waiter's stdout file: %v", err)
	}
	stderr, err := os.Create(filepath.Join(h.workDir, "waiter-stderr.txt"))
	if err != nil {
		h.t.Fatalf("create the waiter's stderr file: %v", err)
	}
	cmd := scriptCommand(
		h.t, h.workDir, h.environment(), repositoryScript(h.t, "wait-for-review.sh"), args...)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		h.t.Fatalf("start the waiter: %v", err)
	}
	for _, file := range []*os.File{stdout, stderr} {
		if err := file.Close(); err != nil {
			h.t.Fatalf("close the waiter's output file: %v", err)
		}
	}
	return cmd
}

// environment is the harness's environment for a waiter run.
func (h *waitForReviewHarness) environment() map[string]string {
	env := map[string]string{
		"WAIT_FOR_REVIEW_FAKE_GH":      "1",
		"WAIT_FOR_REVIEW_DIR":          h.dataDir,
		"WAIT_FOR_REVIEW_GATE":         h.gatePath,
		"WAIT_FOR_REVIEW_POLL_SECONDS": "1",
		"WAIT_FAKE_GATE_CALLS":         filepath.Join(h.workDir, "gate-calls.txt"),
		"GH_ARGV":                      h.argvPath,
		"PATH":                         h.binDir + string(os.PathListSeparator) + envOption("PATH"),
	}
	maps.Copy(env, h.extraEnv)
	return env
}

func (h *waitForReviewHarness) argv() string {
	return readText(h.t, h.argvPath)
}

func (h *waitForReviewHarness) headPath() string {
	return filepath.Join(h.dataDir, "head.json")
}

// writeHead records the head GitHub reports for the PR.
func (h *waitForReviewHarness) writeHead(sha string) {
	h.t.Helper()
	writeJSON(h.t, h.headPath(), map[string]any{"headRefOid": sha})
}

// writeCommit records the head commit's committer time, the anchor a notice for
// a label-requested round has to follow.
func (h *waitForReviewHarness) writeCommit(committedAt string) {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.dataDir, "commit.json"), map[string]any{
		"commit": map[string]any{"committer": map[string]any{"date": committedAt}},
	})
}

// writeLabeledReviewReady records when the review-ready label was added to the
// issue, the other event a round can be asked for with. No addition leaves an
// empty timeline, which is what a round asked for by comment has.
func (h *waitForReviewHarness) writeLabeledReviewReady(labeledAt ...string) {
	h.t.Helper()
	events := make([]map[string]any, 0, len(labeledAt))
	for _, created := range labeledAt {
		events = append(events, map[string]any{
			"event":      "labeled",
			"label":      map[string]any{"name": "review-ready"},
			"created_at": created,
		})
	}
	writeJSON(h.t, filepath.Join(h.dataDir, "timeline.json"), events)
}

// writeComments records the PR's issue comments, one page.
func (h *waitForReviewHarness) writeComments(comments ...waitForReviewComment) {
	h.t.Helper()
	if comments == nil {
		comments = []waitForReviewComment{}
	}
	writeJSON(h.t, filepath.Join(h.dataDir, "comments.json"), comments)
}

// waitForReviewComment is one issue comment the fake gh serves.
type waitForReviewComment struct {
	User struct {
		Login string `json:"login"`
	} `json:"user"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at,omitempty"`
	Body      string `json:"body"`
}

// codeRabbitComment is a comment by the hosted reviewer.
func codeRabbitComment(createdAt, body string) waitForReviewComment {
	comment := waitForReviewComment{CreatedAt: createdAt, Body: body}
	comment.User.Login = "coderabbitai[bot]"
	return comment
}

// editedRateLimitNotice is the hosted reviewer's summary, created before the head
// and last updated at updatedAt to carry the rate-limit notice: CodeRabbit answers
// a round by editing its summary in place, so the notice keeps the summary's
// creation time.
func editedRateLimitNotice(updatedAt string) waitForReviewComment {
	comment := codeRabbitComment(beforeHead, rateLimitNotice)
	comment.UpdatedAt = updatedAt
	return comment
}

// humanComment is a comment by any other account.
func humanComment(createdAt, body string) waitForReviewComment {
	comment := waitForReviewComment{CreatedAt: createdAt, Body: body}
	comment.User.Login = "maintainer"
	return comment
}

// reviewRequest is the comment the loop posts to start a round.
func reviewRequest() waitForReviewComment {
	return humanComment(requestedAt, "@coderabbitai review")
}

// fullReviewRequest is the comment that asks for another round on a head the
// reviewer has already covered.
func fullReviewRequest() waitForReviewComment {
	return humanComment(requestedAt, "@coderabbitai full review")
}

// The fixture's head was committed at headCommitTime; the other timestamps place
// a comment before the head, between the head and the review request, and after
// that request.
const (
	headCommitTime      = "2026-06-01T00:00:00Z"
	beforeHead          = "2026-05-31T23:59:59Z"
	labeledBeforeNotice = "2026-06-01T00:00:20Z"
	noticedAfterHead    = "2026-06-01T00:00:30Z"
	requestedAt         = "2026-06-01T00:01:00Z"
	noticedAfterRequest = "2026-06-01T00:02:00Z"
)

// rateLimitNotice is the shape CodeRabbit's OSS review-limit comment has: both
// generated markers, the warning heading, and the next-review line.
const rateLimitNotice = "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
	"<!-- This is an auto-generated comment: rate limited by coderabbit.ai -->\n\n" +
	"> [!WARNING]\n> ## Review limit reached\n>\n" +
	"> **Next included review available in 7 minutes.**"

// tooManyFilesNotice is the shape CodeRabbit's file-count skip comment has:
// the generated skip marker inside its summary comment, with the hint heading.
const tooManyFilesNotice = "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
	"<!-- This is an auto-generated comment: skip review by coderabbit.ai -->\n\n" +
	"> [!WARNING]\n> ## Too many files!\n>\n" +
	"> This pull request has more files than the review limit.\n\n" +
	"<!-- end of auto-generated comment: skip review by coderabbit.ai -->"

// summaryQuotingTheNotice is a review summary that quotes this branch's own
// description of the wording: a summary, not the notice.
const summaryQuotingTheNotice = "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n\n" +
	"> [!NOTE]\n> The waiting docs quote \"rate limited by coderabbit.ai\" and\n" +
	"> \"Review limit reached\" as the notice's wording.\n"

// writeGate writes the fake gate: it counts its calls, runs beforePass (which a
// case uses to move the head mid-run), then prints a pass from the passAfter-th
// call on and a fail before it.
func (h *waitForReviewHarness) writeGate(passAfter int, beforePass string) {
	h.t.Helper()
	h.writeGateVerdict(passAfter, "no-review", beforePass)
}

// writeGateVerdict writes the fake gate with clause as the fail clause.
func (h *waitForReviewHarness) writeGateVerdict(passAfter int, clause, beforePass string) {
	h.t.Helper()
	h.writeGateScript(
		"calls=\"$(wc -l < \"$WAIT_FAKE_GATE_CALLS\")\"\n" +
			fmt.Sprintf("if (( calls >= %d )); then\n", passAfter) +
			beforePass +
			"  printf 'review-gate: PR #%s: pass (review at head from delegated)\\n' \"$1\"\n" +
			"  exit 0\n" +
			"fi\n" +
			"printf 'review-gate: PR #%s: fail (" + clause + ")\\n' \"$1\"\n" +
			"printf 'review-gate: PR #%s: next: request a review\\n' \"$1\"\n" +
			"exit 1\n",
	)
}

// writeGateScript writes a custom gate body, after the call counter.
func (h *waitForReviewHarness) writeGateScript(body string) {
	h.t.Helper()
	script := "#!/usr/bin/env bash\n" +
		"printf 'call\\n' >> \"$WAIT_FAKE_GATE_CALLS\"\n" +
		body
	path := filepath.Join(h.workDir, "pr-review-gate.sh")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		h.t.Fatalf("write fake gate: %v", err)
	}
	h.gatePath = path
}

// gateCalls returns how often the fake gate ran.
func (h *waitForReviewHarness) gateCalls() int {
	h.t.Helper()
	return strings.Count(readText(h.t, filepath.Join(h.workDir, "gate-calls.txt")), "call\n")
}

// waitForReviewFakeGh serves the waiter's reads - the head, the head commit's
// time, and the issue comments - through the gate harness's file-backed serving.
// It activates only under WAIT_FOR_REVIEW_FAKE_GH.
func waitForReviewFakeGh(args []string) (handled bool, stdout, stderr string, status int) {
	if envOption("WAIT_FOR_REVIEW_FAKE_GH") == "" || len(args) < 2 {
		return false, "", "", 0
	}
	dir := envOption("WAIT_FOR_REVIEW_DIR")
	joined := strings.Join(args, " ")
	switch {
	case args[0] == "pr" && args[1] == "view":
		return waitForReviewServeHead(args, dir)
	case args[0] == "api" && strings.Contains(joined, "/commits/"):
		return waitForReviewServeCommit(args, dir)
	case args[0] == "api" && strings.Contains(joined, "/timeline"):
		return waitForReviewServeTimeline(args, dir)
	case args[0] == "api" && strings.Contains(joined, "/comments"):
		return waitForReviewServeComments(args, dir)
	}
	return true, "", "fake gh: unexpected call: " + joined + "\n", 1
}

// waitForReviewServeHead serves the head read, failing the reads its knobs name
// so a case can drive a transient or persistent read failure. WAIT_FOR_REVIEW_
// HEAD_FAIL_READS lists 1-based read numbers; WAIT_FOR_REVIEW_HEAD_FAIL_FROM
// fails every read from that number on; WAIT_FOR_REVIEW_HEAD_WARN_ON_SUCCESS
// writes a warning to stderr on a read that succeeds, the way a real gh does.
func waitForReviewServeHead(args []string, dir string) (bool, string, string, int) {
	readsPath := filepath.Join(dir, "head-reads.txt")
	read := strings.Count(readTextNoTest(readsPath), "read\n") + 1
	if err := appendLine(readsPath, "read"); err != nil {
		return true, "", "fake gh: record head read: " + err.Error() + "\n", 1
	}
	waitForReviewReadSleep("WAIT_FOR_REVIEW_HEAD")
	if waitForReviewReadFails("WAIT_FOR_REVIEW_HEAD", read) {
		return true, "", "gh: HTTP 502: Bad Gateway (transient)\n", 1
	}
	handled, stdout, stderr, status := prReviewGateServe(args, filepath.Join(dir, "head.json"))
	if status == 0 && envOption("WAIT_FOR_REVIEW_HEAD_WARN_ON_SUCCESS") != "" {
		stderr = "gh: warning: the token's scope does not include project\n"
	}
	return handled, stdout, stderr, status
}

// waitForReviewServeCommit serves the head commit's committer time, failing the
// reads its knobs name the way a transient API error does.
func waitForReviewServeCommit(args []string, dir string) (bool, string, string, int) {
	readsPath := filepath.Join(dir, "commit-reads.txt")
	read := strings.Count(readTextNoTest(readsPath), "read\n") + 1
	if err := appendLine(readsPath, "read"); err != nil {
		return true, "", "fake gh: record commit read: " + err.Error() + "\n", 1
	}
	waitForReviewReadSleep("WAIT_FOR_REVIEW_COMMIT")
	if waitForReviewReadFails("WAIT_FOR_REVIEW_COMMIT", read) {
		return true, "", "gh: HTTP 502: Bad Gateway (transient)\n", 1
	}
	return prReviewGateServe(args, filepath.Join(dir, "commit.json"))
}

// waitForReviewServeComments serves the issue-comment read the notice scan reads.
func waitForReviewServeComments(args []string, dir string) (bool, string, string, int) {
	waitForReviewReadSleep("WAIT_FOR_REVIEW_COMMENTS")
	return prReviewGateServeSlurped(args, filepath.Join(dir, "comments.json"))
}

// waitForReviewServeTimeline serves the issue timeline the label anchor reads.
func waitForReviewServeTimeline(args []string, dir string) (bool, string, string, int) {
	waitForReviewReadSleep("WAIT_FOR_REVIEW_TIMELINE")
	return prReviewGateServeSlurped(args, filepath.Join(dir, "timeline.json"))
}

// waitForReviewReadSleep makes a fake read take the seconds its knobs name, so a
// case can drive a read that outlasts the wait. The sleep runs in the fake's own
// process: a child the waiter ends then closes the pipe its output is read from.
func waitForReviewReadSleep(prefix string) {
	seconds, err := strconv.Atoi(envOption(prefix + "_SLEEP_SECONDS"))
	if err != nil || seconds <= 0 {
		return
	}
	time.Sleep(
		time.Duration(seconds) * time.Second,
	) //testenv:allow the fake occupies the clock for a read the waiter must end
}

// waitForReviewReadFails reports whether the read at read should fail, from the
// knob prefix: <PREFIX>_FAIL_READS lists 1-based read numbers, and
// <PREFIX>_FAIL_FROM fails every read from that number on.
func waitForReviewReadFails(prefix string, read int) bool {
	if from := envOption(prefix + "_FAIL_FROM"); from != "" {
		if boundary, err := strconv.Atoi(from); err == nil && read >= boundary {
			return true
		}
	}
	for field := range strings.SplitSeq(envOption(prefix+"_FAIL_READS"), ",") {
		if number, err := strconv.Atoi(strings.TrimSpace(field)); err == nil && number == read {
			return true
		}
	}
	return false
}

// readTextNoTest reads path, returning "" when it does not exist: the fake runs
// without a testing.T.
func readTextNoTest(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(data)
}

// writePaddedWcShim writes a `wc` that pads its output the way Apple's does, and
// returns the directory holding it: a count read as a string then matches
// nothing, while arithmetic accepts the padding.
func writePaddedWcShim(t *testing.T) string {
	t.Helper()
	realWc, err := exec.LookPath("wc")
	if err != nil {
		t.Fatalf("find real wc: %v", err)
	}
	realWc, err = filepath.Abs(realWc)
	if err != nil {
		t.Fatalf("resolve real wc: %v", err)
	}
	shimDir := t.TempDir()
	shim := "#!/usr/bin/env bash\n" +
		"out=\"$(" + shellQuote(realWc) + " \"$@\")\"\n" +
		"printf '%7s\\n' \"$out\"\n"
	if err := os.WriteFile(filepath.Join(shimDir, "wc"), []byte(shim), 0o755); err != nil {
		t.Fatalf("write wc shim: %v", err)
	}
	return shimDir
}

// writeFailingSecondMktempShim writes an `mktemp` that serves its first call and
// fails the second, and returns the directory holding it: the waiter's second
// temporary file cannot be created, so a case can check what the first one
// leaves behind.
func writeFailingSecondMktempShim(t *testing.T) string {
	t.Helper()
	realMktemp, err := exec.LookPath("mktemp")
	if err != nil {
		t.Fatalf("find real mktemp: %v", err)
	}
	realMktemp, err = filepath.Abs(realMktemp)
	if err != nil {
		t.Fatalf("resolve real mktemp: %v", err)
	}
	shimDir := t.TempDir()
	shim := "#!/usr/bin/env bash\n" +
		"served=\"$(dirname \"$0\")/mktemp-served.txt\"\n" +
		"if [[ -e \"$served\" ]]; then\n" +
		"  printf 'mktemp: simulated failure\\n' >&2\n" +
		"  exit 1\n" +
		"fi\n" +
		": > \"$served\"\n" +
		"exec " + shellQuote(realMktemp) + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(shimDir, "mktemp"), []byte(shim), 0o755); err != nil {
		t.Fatalf("write mktemp shim: %v", err)
	}
	return shimDir
}

// waitEndsWithin bounds a deadline case: its fake child sleeps far longer, so a
// wait that ends inside this window was ended by its deadline. The anchor read
// spends up to three one-second budgets before the poll, which is the slowest
// legitimate case.
const waitEndsWithin = 5 * time.Second

// assertEndedWithin fails when the wait took longer than the deadline allows.
func assertEndedWithin(t *testing.T, elapsed time.Duration) {
	t.Helper()
	if elapsed > waitEndsWithin {
		t.Errorf("the wait took %s, want it ended near its timeout (under %s)", elapsed, waitEndsWithin)
	}
}

// waitForFirstTick blocks until the gate's ticking child has written a tick: the
// waiter installs its cleanup before it starts the gate, so a tick belongs to a
// waiter that owns the child the case is about to cancel. A gate that never ticks
// leaves nothing to cancel, so the case ends the group it started instead of
// leaving the waiter behind for its whole timeout.
func waitForFirstTick(t *testing.T, cmd *exec.Cmd, ticksPath string) {
	t.Helper()
	giveUp := time.Now().Add(waitEndsWithin)
	for !strings.Contains(readText(t, ticksPath), "tick\n") {
		if time.Now().After(giveUp) {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) //testenv:allow the case ends the group it started
			t.Fatal("the gate's child never started ticking")
		}
		time.Sleep(20 * time.Millisecond) //testenv:allow the tick is the event this case waits for
	}
}

// assertGateTreeStopped waits out the cleanup's one-second kill grace and fails
// when the gate's ticking child is still alive after it: the cleanup ends the
// tree with SIGKILL once the grace is spent, and a tick already in flight must
// not be read as a survivor.
func assertGateTreeStopped(t *testing.T, ticksPath string) {
	t.Helper()
	time.Sleep(
		2 * time.Second,
	) //testenv:allow a negative observation needs a window for the cleanup's kill grace
	ticks := strings.Count(readText(t, ticksPath), "tick\n")
	time.Sleep(
		500 * time.Millisecond,
	) //testenv:allow a negative observation needs a window to see the child tick again
	if later := strings.Count(readText(t, ticksPath), "tick\n"); later != ticks {
		t.Errorf("the gate's child kept running after the waiter was canceled: %d ticks, then %d", ticks, later)
	}
}

// killEscapedChild ends the gate child a case let out of the gate's process
// group, so a failed run does not leave it behind: it leads a group of its own,
// so the signal goes to that group.
func killEscapedChild(t *testing.T, pidPath string) {
	t.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(readTextNoTest(pidPath)))
	if err != nil || pid <= 0 {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL) //testenv:allow the case ends a child it let out of the gate's group
}

// assertExits waits for cmd to exit, killing its whole process group when it
// does not so a waiter that ignores the cancellation cannot hang the case or
// leave the gate's group behind. It returns the status a shell's `$?` reports -
// 128 plus the signal number for a process a signal ended - so the case can
// assert the exit the supervisor observed.
func assertExits(t *testing.T, cmd *exec.Cmd, within time.Duration) int {
	t.Helper()
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	select {
	case err := <-exited:
		return reportedStatus(t, err)
	case <-time.After(within):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) //testenv:allow the case ends the group it started
		t.Fatal("the signaled waiter did not exit")
		return 0
	}
}

// reportedStatus is the exit status a shell's `$?` reports for err: an ordinary
// exit keeps its code, and a signal's death reads as 128 plus the signal number.
func reportedStatus(t *testing.T, err error) int {
	t.Helper()
	if err == nil {
		return 0
	}
	exitErr, ok := errors.AsType[*exec.ExitError](err)
	if !ok {
		t.Fatalf("wait for the waiter: %v", err)
	}
	if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return exitErr.ExitCode()
}
