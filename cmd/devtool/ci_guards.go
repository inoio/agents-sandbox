package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/git"
)

const ciGuardsHelp = `devtool ci-guards - validate the CI gate's path classification and workflow invariants.

Checks that the non-code path set agrees across internal/devtool/classify/rules.go,
mutation.yml and codeql.yml, and that the changelog presence rule keeps its
shared inert classification plus *_test.go exemption; that ci.yml's event conditions
name declared events and repeat the pull_request default types plus labeled; that
the fast-path and fail-closed job gates, timeouts, release invariants, and hosted
msb workflows keep their required shape; and that no tracked shell script pipes a
producer into an early-exit reader.

Usage:
  devtool ci-guards [ROOT]

Arguments:
  ROOT    Repository root to check (default: DEVTOOL_REPO_ROOT when set,
          otherwise the current working directory).

Options:
  -h, --help   Show this help.

Exit status: 0 when clean; 1 when any violation is found; 2 on a usage error.
`

func writeCIGuardsUsage(stderr io.Writer) {
	fmt.Fprintln(stderr, "usage: ci-guards [ROOT]")
}

func runCIGuards(
	ctx context.Context,
	args []string,
	stdout, stderr io.Writer,
	getenv func(string) string,
	getwd func() (string, error),
) int {
	for _, argument := range args {
		if argument == helpShort || argument == helpLong {
			fmt.Fprint(stdout, ciGuardsHelp)
			return 0
		}
	}
	root := ""
	sawPositional := false
	for _, argument := range args {
		if strings.HasPrefix(argument, "-") {
			fmt.Fprintf(stderr, "ci-guards: unknown flag: %s\n", argument)
			writeCIGuardsUsage(stderr)
			return 2
		}
		if sawPositional {
			fmt.Fprintf(stderr, "ci-guards: unexpected argument: %s\n", argument)
			writeCIGuardsUsage(stderr)
			return 2
		}
		root = argument
		sawPositional = true
	}
	if root == "" {
		root = getenv("DEVTOOL_REPO_ROOT")
	}
	if root == "" {
		workdir, err := getwd()
		if err != nil {
			fmt.Fprintf(stderr, "ci-guards: cannot determine working directory: %v\n", err)
			return 2
		}
		root = workdir
	}
	violations := ciGuards(ctx, git.DefaultRunner(), root)
	for _, violation := range violations {
		fmt.Fprintf(stderr, "ci-guards: %s\n", violation)
	}
	if len(violations) > 0 {
		fmt.Fprintf(stdout, "ci-guards: %d violation(s) found\n", len(violations))
		return 1
	}
	return 0
}
