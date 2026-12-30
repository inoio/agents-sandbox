package main

import (
	"context"
	"fmt"
	"io"

	"github.com/inoio/agents-sandbox/internal/devtool/prreview"
)

const prReviewGateHelp = `devtool pr-review-gate - decide whether a pull request may enter the merge queue, from the review it carries.

Usage:
  devtool pr-review-gate <PR> [<EXPECTED_HEAD>]

Prints a verdict and, on a failure, the next action, plus a fail-open
advisory warning when codecov/patch is not passing at the head:

  review-gate: PR #<n>: pass (<reason>)
  review-gate: PR #<n>: fail (<clause>)
  review-gate: PR #<n>: next: <action>
  review-gate: PR #<n>: warning: codecov/patch <bucket|missing> at <sha>; ...

The warning never changes the verdict or the exit status; an unreadable checks
list is reported in the warning too. Trivial pull requests read no checks.

EXPECTED_HEAD, a full 40-character commit, names the revision the caller read:
a pass then certifies that revision, and a head the gate reads that differs is
refused as a read failure (review-read-failed), so a caller that pairs its own
read with the verdict never describes one revision with another's. A caller
that only wants the current head omits it; an empty or malformed second argument
is a usage error, never the one-argument form.

The gate decides clauses 2-4 of the landing gate; clause 1, no standing
CHANGES_REQUESTED, is enqueue-pr's own check.

  2. it is trivial - the in-process classifier reports code=false for its
     changed files, so the change cannot alter behaviour - or it carries a review of its
     current content from an accepted source: CodeRabbit, Greptile, a review
     whose body starts with a review-record marker naming a commit the review is
     attached to, or a review by a non-bot account with write permission, other
     than the account running this gate;
  3. it is trivial, or every review thread on it is resolved; and
  4. it is trivial, or its diff touches no high-risk path, or one of its
     covering reviews is hosted (CodeRabbit, Greptile, or a human). A delegated
     review counts for an ordinary change but not for a secrets, network,
     trust-gate, mount, image-build, or state-locking one.

"Current content" is what merging the PR gives: the tree git produces from the
base commit GitHub reports for the pull request and the reviewed commit, against
the tree it produces from that same base and the head. A base-only merge and a
content-preserving rebase keep a review valid while any commit that changes the
pull request's content drops it.

A marker and a human review are both the author's own claim, so only a trusted
recorder may make one: a non-bot account with write, maintain, or admin
permission on the repository. A marker counts only as a complete HTML comment at
the start of the body, with source greptile or delegated and a sha equal to the
review's own commit.

The runner exclusion keeps the feedback loop from reviewing its own work: the
account running this gate's unmarked COMMENTED reviews are neither records nor
human reviews.

A CodeRabbit review counts when its review object carries a body or is an
approval, or when its generated summary issue comment carries a reviewed
final_review_risk_coverage marker in its risk block; an empty-bodied COMMENTED
reply is not a review. Quoted or fenced markers and rate-limit, skip, or
partial-coverage notices do not count.

A merge driver can turn a conflict into a clean merge, so a merge-tree
comparison is refused when any compared path sets the merge attribute, when
merge.default is set, or when the driver named unspecified is configured; the
exact-head review needs no comparison. The compared paths come from both merges,
not the PR's changed files.

The verdict describes one revision: the head is read before the changed files
and re-read before a pass. A changed-file list shorter than the pull request's
own count fails closed.

The command writes nothing to GitHub and does not change the working tree; it
may fetch the reviewed commit or the base branch into the local object
database. It is a preflight, not a merge-queue guarantee: a state change after
the read is not covered.

Environment:
  DEVTOOL_REPO_ROOT  Checkout holding the trusted ci/classify-changes.sh
                     classifier (exported by scripts/devtool.sh). A missing root
                     fails the gate as review-read-failed naming it.

Exit status: 0 pass, 1 fail (including a read failure), 2 on a usage error.
`

func runPrReviewGate(
	ctx context.Context,
	args []string,
	stdout, stderr io.Writer,
	getenv func(string) string,
) int {
	options, outcome, message := parsePrReviewGateArgs(args)
	switch outcome {
	case prReviewParseHelp:
		fmt.Fprint(stdout, prReviewGateHelp)
		return 0
	case prReviewParseError:
		fmt.Fprintf(stderr, "pr-review-gate: %s\n", message)
		fmt.Fprint(stderr, prReviewGateHelp)
		return 2
	case prReviewParseOK:
	}
	deps := prreview.DefaultDeps()
	deps.RepoRoot = getenv("DEVTOOL_REPO_ROOT")
	return prReviewGate(ctx, options, deps, stdout, stderr)
}

func parsePrReviewGateArgs(args []string) (prreview.GateOptions, prReviewParseOutcome, string) {
	empty := prreview.GateOptions{PullRequest: 0, ExpectedHead: ""}
	if len(args) == 1 && (args[0] == helpShort || args[0] == helpLong) {
		return empty, prReviewParseHelp, ""
	}
	if len(args) < 1 || len(args) > 2 {
		return empty, prReviewParseError, "expected <PR> [<EXPECTED_HEAD>]"
	}
	number, ok := parsePullRequestNumber(args[0])
	if !ok {
		return empty, prReviewParseError, "expected a pull request number: " + args[0]
	}
	options := prreview.GateOptions{PullRequest: number, ExpectedHead: ""}
	if len(args) == 2 {
		if !isGateExpectedHead(args[1]) {
			return empty, prReviewParseError, "expected a full 40-character lowercase commit: " + args[1]
		}
		options.ExpectedHead = args[1]
	}
	// gomutants:disable-next-line RETURN_ZERO reason="prReviewParseOK is the zero prReviewParseOutcome"
	return options, prReviewParseOK, ""
}

func isGateExpectedHead(value string) bool {
	if len(value) != 40 {
		return false
	}
	for index := range len(value) {
		char := value[index]
		switch {
		case char >= '0' && char <= '9', char >= 'a' && char <= 'f':
		default:
			return false
		}
	}
	return true
}
