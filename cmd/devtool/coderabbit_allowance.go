package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/coderabbit"
)

const coderabbitAllowanceHelp = `devtool coderabbit-allowance - report whether a CodeRabbit review can be requested now.

CodeRabbit allows two reviews per PR author per hour in this repository. Each
charged trigger is anchored at the matching CodeRabbit check run's started_at,
falling back to the trigger time when no check run is available, so a third
request inside the hour only earns a rate-limit notice. The command reads
triggers from the last 24 hours on that author's pull requests - an
@coderabbitai review or full review comment outside code (fenced or indented
blocks and inline spans, which CodeRabbit ignores), or a review-ready label
add the repository's .coderabbit.yaml label path accepts (not a draft when
drafts is false, the repository default branch or a base branch matching
base_branches, and an author outside ignore_usernames) - and charges a trigger
only when a CodeRabbit review ran for
it; a pending trigger counts until a review, head/base move, or no-review
notice resolves it. Explicit review comments bypass the label filters.
It prints one line:

  coderabbit-allowance: free - request CodeRabbit
  coderabbit-allowance: spent until <UTC time> (<trigger url>) - request Greptile with @greptileai or run a delegated round

Without PR_NUMBER it evaluates the gh account's own pool; with PR_NUMBER it
evaluates that pull request author's pool. When both slots are spent, it names
the trigger whose anchored expiry frees the next slot (the older of the two
most recent).

Usage:
  devtool coderabbit-allowance [PR_NUMBER]

Options:
  -h, --help   Show this help.

Environment:
  DEVTOOL_REPO_ROOT  Checkout holding .coderabbit.yaml (default: the current
                     directory).

Exit status: 0 when a slot is free, 3 when both are spent, 1 when a read
fails, 2 on a usage error.
`

func runCoderabbitAllowance(
	ctx context.Context,
	args []string,
	stdout, stderr io.Writer,
	getenv func(string) string,
) int {
	pullRequest := 0
	for _, argument := range args {
		switch {
		case argument == helpShort || argument == helpLong:
			fmt.Fprint(stdout, coderabbitAllowanceHelp)
			return 0
		case strings.HasPrefix(argument, "-"):
			return coderabbitAllowanceUsageError(stderr, "unexpected argument: "+argument)
		default:
			if pullRequest != 0 {
				return coderabbitAllowanceUsageError(stderr, "unexpected argument: "+argument)
			}
			number, ok := parsePullRequestNumber(argument)
			if !ok {
				return coderabbitAllowanceUsageError(stderr, "expected a pull request number: "+argument)
			}
			pullRequest = number
		}
	}
	deps := coderabbit.DefaultDeps()
	deps.RepoRoot = getenv("DEVTOOL_REPO_ROOT")
	if pullRequest > 0 {
		_, status := coderabbitAllowanceForPullRequest(
			ctx,
			pullRequest,
			deps,
			stdout,
			stderr,
		)
		return status
	}
	_, status := coderabbitAllowance(ctx, deps, stdout, stderr)
	return status
}

func coderabbitAllowanceUsageError(stderr io.Writer, message string) int {
	fmt.Fprintf(stderr, "coderabbit-allowance: %s\n", message)
	fmt.Fprint(stderr, coderabbitAllowanceHelp)
	return 2
}
