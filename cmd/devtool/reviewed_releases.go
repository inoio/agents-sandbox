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
read; apart from the optional step summary and tracker body files, the
command changes nothing.

In GitHub Actions it also emits a ::warning:: per agent ahead and appends
the table to the step summary. With --tracker-body, it writes the tracking
issue body to FILE when at least one agent is ahead and writes an empty
FILE otherwise.

Usage:
  devtool reviewed-releases [--tracker-body <FILE>] [-h | --help]

Options:
  --tracker-body FILE  Write the tracking issue body to FILE.
  -h, --help           Show this help.

Exit status: 0 when the report ran, an agent ahead or not; 1 when an
agent's latest release or its comparison could not be resolved or the
tracker body could not be written; 2 on a usage error.
`

func runReviewedReleases(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	options := reviewed.Options{
		Report:      nil,
		StepSummary: getenv("GITHUB_STEP_SUMMARY"),
		TrackerBody: "",
	}
	for len(args) > 0 {
		argument := args[0]
		args = args[1:]
		switch argument {
		case helpShort, helpLong:
			fmt.Fprint(stdout, reviewedReleasesHelp)
			return 0
		case "--tracker-body":
			if len(args) == 0 {
				fmt.Fprintln(stderr, "reviewed-releases: --tracker-body needs a file")
				return 2
			}
			options.TrackerBody = args[0]
			args = args[1:]
		default:
			fmt.Fprintf(stderr, "reviewed-releases: unknown argument: %s\n", argument)
			return 2
		}
	}
	return reviewedReleases(ctx, options, stdout, stderr)
}
