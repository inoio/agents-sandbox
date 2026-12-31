package main

import (
	"context"
	"fmt"
	"io"

	"github.com/inoio/agents-sandbox/internal/devtool/coderabbit"
)

const requestCoderabbitHelp = `devtool request-coderabbit - request a CodeRabbit review after the preflights that decide whether the request can produce a review at all.

CodeRabbit limits a review to 100 changed files and the pull request author to
two reviews per hour. Before posting anything the command reads the pull
request's changed-file count and author, refuses a pull request over the file
limit, then checks that author's hourly allowance and refuses while both slots
are spent. Only when both pass does it request the review: the review-ready label by default, a
@coderabbitai review comment when the label is already present (adding it
again would not trigger another round) or when --comment asks for an explicit
re-request (for example a release backport the label ignores).

Usage:
  devtool request-coderabbit <PR_NUMBER> [--comment]

Options:
  --comment    Request with a @coderabbitai review comment even when the
               review-ready label is absent.
  -h, --help   Show this help.

Exit status: 0 requested, 1 when a read or post fails or the allowance check
cannot read, 2 on a usage error, 3 when both hourly slots are spent, 4 when the
pull request has more than 100 changed files.
`

func runRequestCoderabbit(
	ctx context.Context,
	args []string,
	stdout, stderr io.Writer,
	getenv func(string) string,
) int {
	options, outcome, message := parseRequestCoderabbitArgs(args)
	switch outcome {
	case prReviewParseHelp:
		fmt.Fprint(stdout, requestCoderabbitHelp)
		return 0
	case prReviewParseError:
		fmt.Fprintf(stderr, "request-coderabbit: %s\n", message)
		fmt.Fprint(stderr, requestCoderabbitHelp)
		return 2
	case prReviewParseOK:
	}
	deps := coderabbit.DefaultDeps()
	deps.RepoRoot = getenv("DEVTOOL_REPO_ROOT")
	return coderabbitRequest(ctx, options, deps, stdout, stderr)
}

func parseRequestCoderabbitArgs(args []string) (coderabbit.RequestOptions, prReviewParseOutcome, string) {
	var options coderabbit.RequestOptions
	prText := ""
	for _, argument := range args {
		switch {
		case argument == helpShort || argument == helpLong:
			return options, prReviewParseHelp, ""
		case argument == "--comment":
			options.Comment = true
		case len(argument) > 0 && argument[0] == '-':
			return options, prReviewParseError, "unknown option " + argument
		default:
			if prText != "" {
				return options, prReviewParseError, "unexpected argument " + argument
			}
			prText = argument
		}
	}
	if prText == "" {
		return options, prReviewParseError, expectedPullRequestNumber
	}
	number, ok := parsePullRequestNumber(prText)
	if !ok {
		return options, prReviewParseError, "expected a pull request number: " + prText
	}
	options.PullRequest = number
	// gomutants:disable-next-line RETURN_ZERO reason="prReviewParseOK is the zero prReviewParseOutcome"
	return options, prReviewParseOK, ""
}
