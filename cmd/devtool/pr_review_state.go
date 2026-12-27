package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/prreview"
)

const prReviewStateHelp = `devtool pr-review-state - one complete, file-backed snapshot of a pull request's review state.

Usage:
  devtool pr-review-state <PR>... [--attention] [--no-gate]
  devtool pr-review-state --mine [--attention]
  devtool pr-review-state --search <QUERY> [--attention]

Prints a compact table (PR, head, GitHub's review decision, the review gate's
verdict, merge state, checks, latest CodeRabbit review-body summary, unresolved
thread count, queue position/state, and stack) and writes the full JSON snapshot
to a temporary file, then prints that path.

Options:
  --attention   Filter the table to rows that need action and add an attention
                count footer; the JSON snapshot keeps every requested PR.
  --no-gate     Skip the GATE column for named PRs.
  --mine        Snapshot the open PRs authored by the authenticated account.
  --search Q    Snapshot the open PRs matching the gh pr list search query Q.
  -h, --help    Show this help.

The GATE column is read for named PRs only; a discovered row shows '-'.
--mine and --search are mutually exclusive and cannot be combined with PR
numbers. Discovered numbers are sorted and deduplicated; a discovery that
reaches the list limit is refused rather than truncated.

Exit status: 0 on success, 1 when a read fails or a page is malformed or
incomplete, or a discovery hits its limit; 2 on a usage error (including mixing
numbers with a discovery flag, --search without a query, and a discovery that
resolves no PR).
`

type prReviewParseOutcome int

const (
	prReviewParseOK prReviewParseOutcome = iota
	prReviewParseHelp
	prReviewParseError
)

func runPrReviewState(
	ctx context.Context,
	args []string,
	stdout, stderr io.Writer,
	getenv func(string) string,
) int {
	options, outcome, message := parsePrReviewStateArgs(args)
	switch outcome {
	case prReviewParseHelp:
		fmt.Fprint(stdout, prReviewStateHelp)
		return 0
	case prReviewParseError:
		if message != "" {
			fmt.Fprintf(stderr, "pr-review-state: %s\n", message)
		}
		fmt.Fprint(stderr, prReviewStateHelp)
		return 2
	case prReviewParseOK:
	}
	deps := prreview.DefaultDeps()
	deps.RepoRoot = getenv("DEVTOOL_REPO_ROOT")
	return prReviewState(ctx, options, deps, stdout, stderr)
}

type prReviewStateSeen struct {
	noGate bool
	mine   bool
	search bool
}

func parsePrReviewStateArgs(args []string) (prreview.StateOptions, prReviewParseOutcome, string) {
	options := prreview.StateOptions{
		Attention:    false,
		NoGate:       false,
		Mine:         false,
		Search:       "",
		PullRequests: nil,
	}
	var seen prReviewStateSeen
	for index := 0; index < len(args); index++ {
		outcome, message, consumed := applyStateOption(args, index, &options, &seen)
		if outcome != prReviewParseOK {
			return options, outcome, message
		}
		index += consumed
	}
	if message := validateStateOptions(options); message != "" {
		return options, prReviewParseError, message
	}
	// gomutants:disable-next-line RETURN_ZERO reason="prReviewParseOK is the zero prReviewParseOutcome"
	return options, prReviewParseOK, ""
}

func applyStateOption(
	args []string,
	index int,
	options *prreview.StateOptions,
	seen *prReviewStateSeen,
) (prReviewParseOutcome, string, int) {
	argument := args[index]
	switch argument {
	case helpShort, helpLong:
		// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="consumed is discarded because a non-OK outcome returns before the index is advanced"
		return prReviewParseHelp, "", 0
	case "--attention":
		options.Attention = true
	case "--no-gate":
		if seen.noGate {
			// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="consumed is discarded because a non-OK outcome returns before the index is advanced"
			return prReviewParseError, "--no-gate given more than once", 0
		}
		seen.noGate = true
		options.NoGate = true
	case "--mine":
		if seen.mine {
			// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="consumed is discarded because a non-OK outcome returns before the index is advanced"
			return prReviewParseError, "--mine given more than once", 0
		}
		seen.mine = true
		options.Mine = true
	case "--search":
		if index+1 >= len(args) || args[index+1] == "" || strings.HasPrefix(args[index+1], "--") {
			// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="consumed is discarded because a non-OK outcome returns before the index is advanced"
			return prReviewParseError, "--search needs a query", 0
		}
		if seen.search {
			// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="consumed is discarded because a non-OK outcome returns before the index is advanced"
			return prReviewParseError, "--search given more than once", 0
		}
		seen.search = true
		options.Search = args[index+1]
		// gomutants:disable-next-line RETURN_ZERO reason="prReviewParseOK is the zero prReviewParseOutcome"
		return prReviewParseOK, "", 1
	default:
		number, ok := parsePullRequestNumber(argument)
		if !ok {
			return prReviewParseError,
				// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="consumed is discarded because a non-OK outcome returns before the index is advanced"
				"expected a pull request number or a discovery flag, got: " + argument, 0
		}
		options.PullRequests = append(options.PullRequests, number)
	}
	// gomutants:disable-next-line RETURN_ZERO reason="prReviewParseOK is the zero prReviewParseOutcome"
	return prReviewParseOK, "", 0
}

func validateStateOptions(options prreview.StateOptions) string {
	if options.Mine && options.Search != "" {
		return "--mine and --search are mutually exclusive"
	}
	discovering := options.Mine || options.Search != ""
	if discovering && len(options.PullRequests) > 0 {
		return "pull request numbers are not allowed with --mine or --search"
	}
	if !discovering && len(options.PullRequests) == 0 {
		return "expected a pull request number or a discovery flag"
	}
	return ""
}
