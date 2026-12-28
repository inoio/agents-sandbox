package main

import (
	"context"
	"fmt"
	"io"

	"github.com/inoio/agents-sandbox/internal/devtool/coderabbit"
)

const coderabbitAllowanceHelp = `devtool coderabbit-allowance - report whether this account may request a CodeRabbit review now.

CodeRabbit allows two reviews per developer per hour in this repository,
counted from the request. The command reads this account's CodeRabbit triggers
of the last hour on any pull request - an @coderabbitai review or full review
comment outside code (fenced or indented blocks and inline spans, which
CodeRabbit ignores), or a review-ready label add - and prints one line:

  coderabbit-allowance: free - request CodeRabbit
  coderabbit-allowance: spent until <UTC time> (<trigger url>) - request Greptile with @greptileai or run a delegated round

When both slots are spent, it names the trigger whose expiry frees the next
slot (the older of the two most recent). It pages the repository's issue
comments and issue events, newest first, until a page reaches past the hour.

Usage:
  devtool coderabbit-allowance

Options:
  -h, --help   Show this help.

Exit status: 0 when a slot is free, 3 when both are spent, 1 when a read
fails, 2 on a usage error.
`

func runCoderabbitAllowance(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	for _, argument := range args {
		switch argument {
		case helpShort, helpLong:
			fmt.Fprint(stdout, coderabbitAllowanceHelp)
			return 0
		default:
			fmt.Fprintf(stderr, "coderabbit-allowance: unexpected argument: %s\n", argument)
			fmt.Fprint(stderr, coderabbitAllowanceHelp)
			return 2
		}
	}
	_, status := coderabbitAllowance(ctx, coderabbit.DefaultDeps(), stdout, stderr)
	return status
}
