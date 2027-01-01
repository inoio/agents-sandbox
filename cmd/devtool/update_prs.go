package main

import (
	"context"
	"fmt"
	"io"

	"github.com/inoio/agents-sandbox/internal/devtool/updateprs"
)

const updatePRsHelp = `devtool update-prs - update pull request branches from their bases, bottom-up through a stack.

Runs gh pr update-branch for each selected pull request, updating bases before
dependents: a pull request whose base is another selected pull request's head
branch is updated after that base pull request, so the base's merge commit is
pulled through the stack.

With no arguments, selects every open pull request authored by @me (up to 100;
a full page is refused as possibly truncated). With numbers, updates exactly
those pull requests. One failure does not stop the rest: conflicts and update
errors are reported and make the exit status 1.

Usage:
  devtool update-prs [<PR_NUMBER>...]

Options:
  -h, --help   Show this help.

Exit status: 0 when every selected pull request is updated or already
up-to-date; 1 when any pull request conflicts, its lookup or update fails, or
the list is truncated; 2 on a usage error.
`

func runUpdatePRs(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == helpShort || args[0] == helpLong) {
		fmt.Fprint(stdout, updatePRsHelp)
		return 0
	}
	var numbers []int
	for _, argument := range args {
		number, ok := parsePullRequestNumber(argument)
		if !ok {
			fmt.Fprintf(stderr, "update-prs: expected a pull request number: %s\n", argument)
			return 2
		}
		numbers = append(numbers, number)
	}
	return updatePRs(
		ctx,
		updateprs.Options{PullRequests: numbers},
		updateprs.DefaultDeps(),
		stdout,
		stderr,
	)
}
