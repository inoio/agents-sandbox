package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/braincheck"
)

const brainCheckHelp = `devtool brain-check - check the Operator brain's structural rules.

Checks frontmatter, relative links, backticked references, catalog coverage,
plan citations, Read If style, partition isolation, and injected-surface byte
budgets under ROOT/.operator-shared.

Usage:
  devtool brain-check [ROOT]

Arguments:
  ROOT    Repository root holding .operator-shared (default: DEVTOOL_REPO_ROOT
          when set, otherwise the current working directory).

Options:
  -h, --help   Show this help.

Exit status: 0 when clean; 1 when any violation is found; 2 on a usage error.
`

func writeBrainCheckUsage(stderr io.Writer) {
	fmt.Fprintln(stderr, "usage: brain-check [ROOT]")
}

func runBrainCheck(
	args []string,
	stdout, stderr io.Writer,
	getenv func(string) string,
	getwd func() (string, error),
) int {
	if len(args) == 1 && (args[0] == helpShort || args[0] == helpLong) {
		fmt.Fprint(stdout, brainCheckHelp)
		return 0
	}
	root := ""
	sawPositional := false
	for _, argument := range args {
		if strings.HasPrefix(argument, "-") {
			fmt.Fprintf(stderr, "brain-check: unknown flag: %s\n", argument)
			writeBrainCheckUsage(stderr)
			return 2
		}
		if sawPositional {
			fmt.Fprintf(stderr, "brain-check: unexpected argument: %s\n", argument)
			writeBrainCheckUsage(stderr)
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
			fmt.Fprintf(stderr, "brain-check: cannot determine working directory: %v\n", err)
			return 2
		}
		root = workdir
	}
	violations := braincheck.Check(root)
	for _, violation := range violations {
		fmt.Fprintf(stdout, "brain-check: %s\n", violation)
	}
	if size, ok := braincheck.CatalogSize(root); ok {
		fmt.Fprintf(stdout, "brain-check: catalog.md is %d bytes (reported, not gated)\n", size)
	}
	if len(violations) == 0 {
		fmt.Fprint(stdout, "brain-check: ok\n")
		return 0
	}
	fmt.Fprintf(stderr, "brain-check: %d violation(s)\n", len(violations))
	return 1
}
