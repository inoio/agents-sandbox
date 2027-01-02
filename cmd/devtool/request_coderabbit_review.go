package main

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/coderabbit"
)

const requestCoderabbitReviewHelp = `devtool request-coderabbit-review - use a free CodeRabbit allowance slot for one head.

Runs one pass over the open pull requests. It asks coderabbit-allowance whether
the gh account's own PR pool has a free slot in its hourly CodeRabbit allowance;
each charged trigger is anchored at its CodeRabbit check run's started_at, falling
back to the trigger time, and trigger discovery looks back 24 hours so a delayed
start counts. When both slots are spent, the default mode idles until the reported reset time (re-checking the
allowance after sleeping) and then runs its pass. --once returns immediately
with a nothing line when both slots are spent, which is the mode for cron or a
systemd timer. --continuous repeats the pass every 5 minutes after each completed
pass, including one that found no PR; a spent allowance still waits for its reset
first. It cannot be combined with --once, --dry-run, or --list. Each pass selects
at most one open pull request that lacks a CodeRabbit review at its exact head
commit and triggers it:

  - an unlabelled pull request gets the review-ready label, whose label path
    in .coderabbit.yaml accepts every base branch;
  - an already-labelled pull request gets a @coderabbitai review comment.

Candidates are filtered: drafts, pull requests not
authored by the gh account, dependabot and github-actions authors (app/ or
[bot] login), bases outside main or release/* unless the base is another open
pull request's head branch (a stack member), PRs in the merge queue or with
auto-merge set
(including a queued stack member at or above the PR or a stack auto-merge covering the PR),
review-churn PRs, more than 100 changed files, trivial changes
(in-process classifier code=false), heads
quieter than the settle window (REQUEST_CODERABBIT_REVIEW_SETTLE_SECONDS,
default 900), a pending CodeRabbit check, and a trigger from any account newer
than max(head, now-3600) are skipped. A CodeRabbit review counts at the exact
head when its review body is non-empty or its state is APPROVED, or its summary
comment carries a standalone summarize marker and, inside its risk block, a
standalone final_review_risk_coverage marker line naming the head as reviewed,
without an active rate-limit or skip notice.

Selection prefers labelled candidates, then the highest preference score
(lower stack depth, functional changes, semantic changes since the last review,
larger diff since the last review; a PR with a prior review that is stacked or
whose base changed since that review leaves the since-review components neutral,
and a per-file comparison over 1,000,000 changed-line cells contributes zero
changed lines for that file), then the oldest head commit, then the lowest
PR number. Preference-only compare, timeline, and secondary-classification read
failures degrade the affected components to neutral without blocking a request. --list prints every eligible pull request in that order, one
would-label or would-comment line each with its score breakdown, without
checking the allowance or writing. The head and landing state are re-read before writing; a push, or a PR
that becomes queued, auto-merged, merged, or closed in between prints a nothing
line, ends the pass, and exits 0. --dry-run prints the chosen action without
writing and does not wait out a spent allowance. Each pass triggers at most one
pull request, so when both slots are free a later pass uses the second. Messages
carry a local HH:MM:SS timestamp.

Usage:
  devtool request-coderabbit-review [--continuous] [--once] [--dry-run] [--list]

Options:
  --continuous Repeat the pass every 5 minutes after each completed pass.
  --once       Return immediately with a nothing line when both slots are spent.
  --dry-run    Preview the chosen action without writing or waiting out an allowance.
  --list       Print every eligible pull request in selection order without
               checking the allowance or writing.
  -h, --help   Show this help.

Environment:
  REQUEST_CODERABBIT_REVIEW_SETTLE_SECONDS  Settle window in non-negative whole
                                            seconds (default: 900).

Exit status: 0 when a trigger was written, dry-run printed, or nothing was
needed; 1 on a read/write/allowance failure (preference-only compare, timeline,
and secondary-classification failures degrade to neutral instead); 2 on a usage
error.
`

func runRequestCoderabbitReview(
	ctx context.Context,
	args []string,
	stdout, stderr io.Writer,
	getenv func(string) string,
) int {
	deps := coderabbit.DefaultDeps()
	deps.RepoRoot = getenv("DEVTOOL_REPO_ROOT")
	return runRequestCoderabbitReviewWithDeps(ctx, args, deps, stdout, stderr, getenv)
}

func runRequestCoderabbitReviewWithDeps(
	ctx context.Context,
	args []string,
	deps coderabbit.Deps,
	stdout, stderr io.Writer,
	getenv func(string) string,
) int {
	options, outcome, message := parseRequestCoderabbitReviewArgs(args, getenv)
	switch outcome {
	case prReviewParseHelp:
		fmt.Fprint(stdout, requestCoderabbitReviewHelp)
		return 0
	case prReviewParseError:
		fmt.Fprintf(stderr, "%s %s\n", deps.Clock.Now().Format("15:04:05"), message)
		fmt.Fprint(stderr, requestCoderabbitReviewHelp)
		return 2
	case prReviewParseOK:
	}
	return requestCoderabbitReview(ctx, options, deps, stdout, stderr)
}

func parseRequestCoderabbitReviewArgs(
	args []string,
	getenv func(string) string,
) (coderabbit.RequestReviewOptions, prReviewParseOutcome, string) {
	empty := coderabbit.RequestReviewOptions{
		Continuous:   false,
		Once:         false,
		DryRun:       false,
		List:         false,
		SettleWindow: 0,
	}
	if len(args) > 0 && (args[0] == helpShort || args[0] == helpLong) {
		// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero RequestReviewOptions; exhaustruct spells it out"
		return empty, prReviewParseHelp, ""
	}
	options := empty
	for _, argument := range args {
		switch argument {
		case "--continuous":
			options.Continuous = true
		case "--once":
			options.Once = true
		case "--dry-run":
			options.DryRun = true
		case "--list":
			options.List = true
		default:
			// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero RequestReviewOptions; exhaustruct spells it out"
			return empty, prReviewParseError, "unexpected argument: " + argument
		}
	}
	for _, combination := range []struct {
		set      bool
		argument string
	}{
		{set: options.Once, argument: "--once"},
		{set: options.DryRun, argument: "--dry-run"},
		{set: options.List, argument: "--list"},
	} {
		if options.Continuous && combination.set {
			// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero RequestReviewOptions; exhaustruct spells it out"
			return empty, prReviewParseError,
				"cannot combine --continuous and " + combination.argument
		}
	}
	settleText := "900"
	if raw := getenv("REQUEST_CODERABBIT_REVIEW_SETTLE_SECONDS"); raw != "" {
		settleText = raw
	}
	settleSeconds, ok := parseWholeSecondsAllowZero(settleText)
	if !ok {
		// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero RequestReviewOptions; exhaustruct spells it out"
		return empty, prReviewParseError,
			"REQUEST_CODERABBIT_REVIEW_SETTLE_SECONDS must be a non-negative integer: " + settleText
	}
	options.SettleWindow = time.Duration(settleSeconds) * time.Second
	// gomutants:disable-next-line RETURN_ZERO reason="prReviewParseOK is the zero prReviewParseOutcome, identical to *new(prReviewParseOutcome)"
	return options, prReviewParseOK, ""
}
