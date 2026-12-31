package main

import (
	"context"
	"fmt"
	"io"

	"github.com/inoio/agents-sandbox/internal/devtool/reviewed"
)

const reviewedReleasesHelp = `devtool reviewed-releases - report agents whose latest release is ahead of the release their strict transfer policy was reviewed against.

For every agent whose transfer policy carries a reviewed version, it
resolves the agent's latest release through the agent's own resolver and
prints a table of agent, reviewed, latest, and whether latest is ahead.
The versions come from the single source the strict transfer policies
read; the command changes nothing.

In GitHub Actions it also emits a ::warning:: per agent ahead and appends
the table to the step summary.

Usage:
  devtool reviewed-releases [-h | --help]

Options:
  -h, --help   Show this help.

Exit status: 0 when the report ran, an agent ahead or not; 1 when an
agent's latest release or its comparison could not be resolved; 2 on a
usage error.
`

func runReviewedReleases(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	for _, argument := range args {
		switch argument {
		case helpShort, helpLong:
			fmt.Fprint(stdout, reviewedReleasesHelp)
			return 0
		default:
			fmt.Fprintf(stderr, "reviewed-releases: unknown argument: %s\n", argument)
			return 2
		}
	}
	options := reviewed.Options{StepSummary: getenv("GITHUB_STEP_SUMMARY")}
	return reviewedReleases(ctx, options, stdout, stderr)
}
