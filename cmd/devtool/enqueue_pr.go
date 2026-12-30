package main

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/enqueue"
	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/poll"
	"github.com/inoio/agents-sandbox/internal/devtool/prreview"
)

const enqueuePrHelp = `devtool enqueue-pr - put a pull request into the merge queue: wait for its required checks, then enqueue it.

main merges only through the merge queue and repo auto-merge is disabled, so gh pr merge is refused. The request goes through the REST async merge (PUT /repos/{owner}/{repo}/pulls/<n>/merge-async, merge_action=merge_queue, pinned to the PR's head SHA): unlike the GraphQL enqueuePullRequest mutation, it also accepts a PR that was stacked on another one. It fails until the required checks have passed, so this command waits for them first.

A single PR is enqueued and the command returns; it does not wait for the queue to merge it. A manual stack is landed one PR at a time: each PR whose base is the previous PR's branch is retargeted to the default branch once that PR merged, enqueued, and waited for until it merges, so a still-open PR below it is never taken along. The stack stops at the first PR that fails, is closed, or is dropped from the queue.

A native stack (GitHub's stacked pull requests) has no per-PR queue entry: the landing is requested through its top PR only, and that request pins only the top head. The stack, not the caller, owns membership: the PR given here is a handle, and the members come from GitHub. The command watches each pending member's required checks bottom-up and stops on the first failure, pins each head and re-reads it, re-reads each review decision, then requests the landing and waits for the pending members to merge. A member already merged is skipped, so a re-run after a partial landing continues from the pending members. The queue re-runs the members' checks on the ref it builds - integration, hermetic, and the msb suite do not run there - so the per-member watches are the only place those pass. A push after the request is not covered, exactly as for a single PR.

Usage:
  devtool enqueue-pr [--force] [--skip-review-gate] <PR_NUMBER>
  devtool enqueue-pr [--force] --stack <PR_NUMBER> <PR_NUMBER>...   (bottom first)
  devtool enqueue-pr [--force] --native-stack <PR_NUMBER>           (any member of the stack)

Options:
  --force              Skip waiting for the required checks and submit the current head immediately (for a native stack, every pending member's current head). The conflict, CHANGES_REQUESTED, and review-gate preflights still run; the merge queue still runs the required checks on its merge ref and ejects a failure.
  --skip-review-gate   Skip the in-process review-gate preflight and submit the PR without a review at its current content. Prints a warning. Single PRs only; merge conflicts and CHANGES_REQUESTED still refuse.
  --stack              Land a manual stack bottom first, one PR at a time.
  --native-stack       Land a GitHub stacked pull request through its top pending member.
  -h, --help           Show this help.

A --stack list starts at its bottom PR, the one based on the default branch; the command cannot tell which PR a merged base branch belonged to.

The review-gate preflight runs in-process and refuses on its verdict; a passing gate's warning line is printed to stderr. --skip-review-gate skips it for a single PR and prints a warning. The conflict and CHANGES_REQUESTED preflights are not queue guarantees: a decision or conflict changed after the read is not covered.

Environment:
  ENQUEUE_PR_RETRY_SECONDS   Poll interval while waiting for freshly pushed checks to register, in whole seconds (default: 10).
  ENQUEUE_PR_POLL_SECONDS    Poll interval while a stacked PR waits in the merge queue, in whole seconds (default: 30).
  ENQUEUE_PR_ADMIT_POLLS     Polls to wait for GitHub to admit an accepted merge before reporting an admission timeout, in positive whole polls (default: 10). Exhausting the budget is a timeout, not a drop.
  ENQUEUE_PR_SETTLE_SECONDS  How long a failed check watch waits before re-reading the PR's head, in whole seconds (default: 20).
  ENQUEUE_PR_API_VERSION     REST API version for the async merge (default: 2026-03-10).
  DEVTOOL_REPO_ROOT          Checkout holding the trusted ci/classify-changes.sh classifier the in-process review gate runs.

Exit status: 0 when every PR is merged or was enqueued (with --stack or --native-stack: merged); 1 when a PR's checks failed, a PR has merge conflicts, was closed, has a base outside the stack, was dropped from the queue, still has a CHANGES_REQUESTED review decision (or one that cannot be read), does not carry a review of its current content (or the review gate cannot read it), its head moved after its watch, or the enqueue request failed; 2 on a usage error.
`

const expectedPullRequestNumber = "expected a pull request number"

type enqueuePrArgs struct {
	mode           enqueue.Mode
	pullRequests   []int
	force          bool
	skipReviewGate bool
}

func runEnqueuePr(
	ctx context.Context,
	args []string,
	stdout, stderr io.Writer,
	getenv func(string) string,
) int {
	parsed, outcome, message := parseEnqueuePrArgs(args)
	switch outcome {
	case prReviewParseHelp:
		fmt.Fprint(stdout, enqueuePrHelp)
		return 0
	case prReviewParseError:
		fmt.Fprintf(stderr, "enqueue-pr: %s\n", message)
		fmt.Fprint(stderr, enqueuePrHelp)
		return 2
	case prReviewParseOK:
	}
	options, ok := buildEnqueuePrOptions(getenv, parsed, stderr)
	if !ok {
		return 2
	}
	return enqueuePR(ctx, options, gh.Default(), prreview.Gate, poll.Real{}, poll.Real{}, stdout, stderr)
}

func parseEnqueuePrArgs(args []string) (enqueuePrArgs, prReviewParseOutcome, string) {
	parsed := enqueuePrArgs{
		mode:           enqueue.ModeSingle,
		pullRequests:   nil,
		force:          false,
		skipReviewGate: false,
	}
	remaining := args
	for len(remaining) > 0 {
		switch remaining[0] {
		case "--stack":
			parsed.mode = enqueue.ModeStack
			remaining = remaining[1:]
		case "--native-stack":
			parsed.mode = enqueue.ModeNativeStack
			remaining = remaining[1:]
		case "--force":
			parsed.force = true
			remaining = remaining[1:]
		case "--skip-review-gate":
			parsed.skipReviewGate = true
			remaining = remaining[1:]
		default:
			goto positional
		}
	}
positional:
	if len(remaining) == 1 && (remaining[0] == helpShort || remaining[0] == helpLong) {
		return parsed, prReviewParseHelp, ""
	}
	if len(remaining) < 1 || (parsed.mode != enqueue.ModeStack && len(remaining) != 1) {
		return parsed, prReviewParseError, expectedPullRequestNumber
	}
	for _, argument := range remaining {
		number, ok := parsePullRequestNumber(argument)
		if !ok {
			return parsed, prReviewParseError, "expected a pull request number: " + argument
		}
		parsed.pullRequests = append(parsed.pullRequests, number)
	}
	// gomutants:disable-next-line RETURN_ZERO reason="prReviewParseOK is the zero prReviewParseOutcome, identical to *new(prReviewParseOutcome)"
	return parsed, prReviewParseOK, ""
}

func buildEnqueuePrOptions(
	getenv func(string) string,
	parsed enqueuePrArgs,
	stderr io.Writer,
) (enqueue.Options, bool) {
	options := enqueue.DefaultOptions()
	options.Mode = parsed.mode
	options.PullRequests = parsed.pullRequests
	options.Force = parsed.force
	options.SkipReviewGate = parsed.skipReviewGate
	retryDelay, ok := enqueueIntervalFromEnvironment(
		getenv,
		"ENQUEUE_PR_RETRY_SECONDS",
		enqueue.DefaultRetryDelay,
		stderr,
	)
	if !ok {
		// gomutants:disable-next-line RETURN_ZERO reason="runEnqueuePr discards options when ok is false"
		return options, false
	}
	pollDelay, ok := enqueueIntervalFromEnvironment(
		getenv,
		"ENQUEUE_PR_POLL_SECONDS",
		enqueue.DefaultPollDelay,
		stderr,
	)
	if !ok {
		// gomutants:disable-next-line RETURN_ZERO reason="runEnqueuePr discards options when ok is false"
		return options, false
	}
	settleDelay, ok := enqueueIntervalFromEnvironment(
		getenv,
		"ENQUEUE_PR_SETTLE_SECONDS",
		enqueue.DefaultSettleDelay,
		stderr,
	)
	if !ok {
		// gomutants:disable-next-line RETURN_ZERO reason="runEnqueuePr discards options when ok is false"
		return options, false
	}
	admitPolls := enqueue.DefaultAdmitPolls
	if raw := getenv("ENQUEUE_PR_ADMIT_POLLS"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || !isPositiveWholeNumber(raw) {
			fmt.Fprintf(
				stderr,
				"enqueue-pr: ENQUEUE_PR_ADMIT_POLLS must be a positive whole number: %s\n",
				raw,
			)
			// gomutants:disable-next-line RETURN_ZERO reason="runEnqueuePr discards options when ok is false"
			return options, false
		}
		admitPolls = value
	}
	options.RetryDelay = retryDelay
	options.PollDelay = pollDelay
	options.SettleDelay = settleDelay
	options.AdmitPolls = admitPolls
	if version := getenv("ENQUEUE_PR_API_VERSION"); version != "" {
		options.APIVersion = version
	}
	deps := prreview.DefaultDeps()
	deps.RepoRoot = getenv("DEVTOOL_REPO_ROOT")
	options.GateDeps = deps
	return options, true
}

func enqueueIntervalFromEnvironment(
	getenv func(string) string,
	name string,
	fallback time.Duration,
	stderr io.Writer,
) (time.Duration, bool) {
	raw := getenv(name)
	if raw == "" {
		return fallback, true
	}
	value, ok := parseWholeSecondsAllowZero(raw)
	if !ok {
		fmt.Fprintf(stderr, "enqueue-pr: %s must be a whole number of seconds: %s\n", name, raw)
		return 0, false
	}
	return time.Duration(value) * time.Second, true
}
