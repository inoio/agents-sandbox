package main

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/prreview"
)

const waitForReviewHelp = `devtool wait-for-review - wait, bounded, for a review at one head.

The feedback loop needs one event: devtool pr-review-gate reporting a review at
the head it asked about. The gate is given that head, not just the PR, so its
verdict cannot describe a push this wait never read. This waits for the event:

  - exit 0 as soon as the gate reports a review at the head, printing the gate's
    output: a pass (...), or a fail (...) whose clause (unresolved-threads,
    hosted-review-required) is reachable only after clause 2 found a review of
    the content. A trivial pass - pass (trivial: no code change), which the gate
    prints before it reads any review - also exits 0: such a PR needs no review.
    The verdict says whether the PR may be enqueued; only a fail carries a next:
    line naming what remains;
  - exit 1 on timeout, printing the gate's last verdict, when no confirmed review
    arrived within TIMEOUT_SECONDS;
  - exit 2 on a usage error, including an invalid WAIT_FOR_REVIEW_POLL_SECONDS;
  - exit 3 when gh pr view <PR> --json headRefOid no longer reports HEAD_SHA: the
    head moved, so a review of it is void and the new head needs its own wait;
  - exit 4 when CodeRabbit has answered this round with a rate-limit notice: one
    of its own comments, from this round on, carrying its generated notice marker
    or the notice's own Review limit reached heading. Waiting longer spends the
    window, so the notice is printed and the caller switches reviewer;
  - exit 5 when waiting cannot fix the gate: it exited 2 (a usage error), or it
    reported review-read-failed on three consecutive polls;
  - exit 6 when CodeRabbit has skipped this round because the pull request has
    too many files: one of its own comments, from this round on, carrying a
    Too many files! heading. Waiting cannot fix it, so the notice is printed and
    the caller switches reviewer.

"From this round" is the later of the head commit's own time and the newest
event asking for a round: a comment (@coderabbitai review or @coderabbitai full
review, any author) or an addition of the review-ready label. A comment counts
when its latest update is at or after that anchor, so a notice left by an
earlier round on the same head stays ignored while a summary edited in place to
carry the notice is seen. The head time is retried when its read fails; with no
anchor at all no comment counts as a notice. A summary that merely quotes the
notice's wording is not a notice.

The wait has one deadline, set before its first read. Every read, the gate, and
the poll sleep are bounded by what is left of it; a hanging gh or git child is
ended with its whole process group, so it cannot hold the wait past its timeout.
The timeout is not a strict upper bound: a child that starts with nothing left
gets one second, the deadline's granularity, plus its one-second kill grace, and
a last poll that ends in a review runs five children, so even a zero-second
timeout can take several seconds past TIMEOUT_SECONDS. The head is read before
the gate and again, with retries, before a review is reported: a review whose
head cannot be re-read is not reported, and a push during a wait ends the wait
instead of returning a verdict for a head the caller did not ask about.

Usage:
  devtool wait-for-review <PR> <HEAD_SHA> [TIMEOUT_SECONDS]

Arguments:
  PR               Pull request number.
  HEAD_SHA         Full 40-character lowercase head commit.
  TIMEOUT_SECONDS  Give up after this many whole seconds (default: 900).

Environment:
  WAIT_FOR_REVIEW_POLL_SECONDS  Poll interval in positive whole seconds
                                (default: 20).
  DEVTOOL_REPO_ROOT             Checkout holding the trusted ci/classify-changes.sh
                                classifier the gate runs.

Exit status: 0 a review at the head or a trivial pass, with the gate's output;
1 timeout; 2 usage error; 3 the head moved; 4 a rate-limit notice for this
round; 5 waiting cannot fix the gate; 6 a Too many files! skip for this round.
`

type waitForReviewArgs struct {
	PullRequest    int
	HeadSHA        string
	TimeoutSeconds int64
}

func emptyWaitForReviewArgs() waitForReviewArgs {
	// gomutants:disable-next-line RETURN_ZERO reason="the explicit zero waitForReviewArgs equals *new(waitForReviewArgs)"
	return waitForReviewArgs{PullRequest: 0, HeadSHA: "", TimeoutSeconds: 0}
}

func runWaitForReview(
	ctx context.Context,
	args []string,
	stdout, stderr io.Writer,
	getenv func(string) string,
) int {
	parsed, outcome, message := parseWaitForReviewArgs(args)
	switch outcome {
	case prReviewParseHelp:
		fmt.Fprint(stdout, waitForReviewHelp)
		return 0
	case prReviewParseError:
		fmt.Fprintf(stderr, "wait-for-review: %s\n", message)
		fmt.Fprint(stderr, waitForReviewHelp)
		return 2
	case prReviewParseOK:
	}
	pollSeconds := int64(20)
	if raw := getenv("WAIT_FOR_REVIEW_POLL_SECONDS"); raw != "" {
		value, ok := parsePositiveWholeSeconds(raw)
		if !ok {
			fmt.Fprintf(
				stderr,
				"wait-for-review: WAIT_FOR_REVIEW_POLL_SECONDS must be a positive whole number of seconds: %s\n",
				raw,
			)
			return 2
		}
		pollSeconds = value
	}
	options := prreview.WaitOptions{
		PullRequest: parsed.PullRequest,
		HeadSHA:     parsed.HeadSHA,
		Timeout:     time.Duration(parsed.TimeoutSeconds) * time.Second,
		Interval:    time.Duration(pollSeconds) * time.Second,
	}
	deps := prreview.DefaultDeps()
	deps.RepoRoot = getenv("DEVTOOL_REPO_ROOT")
	return waitForReview(ctx, options, prreview.Gate, deps, stdout, stderr)
}

func parseWaitForReviewArgs(args []string) (waitForReviewArgs, prReviewParseOutcome, string) {
	empty := emptyWaitForReviewArgs()
	if len(args) == 1 && (args[0] == helpShort || args[0] == helpLong) {
		// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero waitForReviewArgs, identical to *new(waitForReviewArgs)"
		return empty, prReviewParseHelp, ""
	}
	if len(args) < 2 || len(args) > 3 {
		// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero waitForReviewArgs, identical to *new(waitForReviewArgs)"
		return empty, prReviewParseError, "expected a pull request number, a head commit, and an optional timeout"
	}
	prText := args[0]
	headText := args[1]
	timeoutText := "900"
	if len(args) == 3 {
		timeoutText = args[2]
	}
	if !isPositiveWholeNumber(prText) {
		// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero waitForReviewArgs, identical to *new(waitForReviewArgs)"
		return empty, prReviewParseError, "expected a pull request number: " + prText
	}
	pullRequest, err := strconv.Atoi(prText)
	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero waitForReviewArgs, identical to *new(waitForReviewArgs)"
		return empty, prReviewParseError, "expected a pull request number: " + prText
	}
	if !isLowercaseHeadSHA(headText) {
		// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero waitForReviewArgs, identical to *new(waitForReviewArgs)"
		return empty, prReviewParseError, "expected a full 40-character head commit: " + headText
	}
	timeoutSeconds, ok := parseWholeSecondsAllowZero(timeoutText)
	if !ok {
		// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero waitForReviewArgs, identical to *new(waitForReviewArgs)"
		return empty, prReviewParseError, "expected a timeout in whole seconds: " + timeoutText
	}
	return waitForReviewArgs{
		PullRequest:    pullRequest,
		HeadSHA:        headText,
		TimeoutSeconds: timeoutSeconds,
		// gomutants:disable-next-line RETURN_ZERO reason="prReviewParseOK is the zero prReviewParseOutcome"
	}, prReviewParseOK, ""
}

func isLowercaseHeadSHA(value string) bool {
	if len(value) != 40 {
		return false
	}
	for index := range len(value) {
		char := value[index]
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

func parseWholeSecondsAllowZero(value string) (int64, bool) {
	// ParseInt accepts a leading sign; only an unsigned digit string is valid here.
	if value == "" || value[0] == '+' || value[0] == '-' {
		return 0, false
	}
	// gomutants:disable-next-line INTEGER_DECREMENT reason="the maxSeconds bound fits in 33 bits, so a 63-bit parse limit rejects the same digit strings as 64-bit"
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, false
	}
	const maxSeconds = int64(time.Duration(1<<63-1) / time.Second)
	if parsed > maxSeconds {
		return 0, false
	}
	return parsed, true
}
