package main

import (
	"fmt"
	"io"
	"strings"
)

const checkDocsHelp = `devtool check-docs - validate internal documentation links, heading fragments, and terminology.

Checks root-level Markdown for rendered documentation HTML links, pages under
docs/ for Jekyll {% link %} tags and in-page anchors, fragments against
headings and explicit HTML anchors on the target page, Go doc links under cmd/
and internal/, and forbidden documentation terminology.

Usage:
  devtool check-docs [ROOT]

Arguments:
  ROOT    Repository root to check (default: DEVTOOL_REPO_ROOT when set,
          otherwise the current working directory).

Options:
  -h, --help   Show this help.

Exit status: 0 when clean; 1 when any violation is found or the check fails;
2 on a usage error.
`

func writeCheckDocsUsage(stderr io.Writer) {
	fmt.Fprintln(stderr, "usage: check-docs [ROOT]")
}

func runCheckDocs(
	args []string,
	stdout, stderr io.Writer,
	getenv func(string) string,
	getwd func() (string, error),
) int {
	for _, argument := range args {
		if argument == helpShort || argument == helpLong {
			fmt.Fprint(stdout, checkDocsHelp)
			return 0
		}
	}
	root := ""
	sawPositional := false
	for _, argument := range args {
		if strings.HasPrefix(argument, "-") {
			fmt.Fprintf(stderr, "check-docs: unknown flag: %s\n", argument)
			writeCheckDocsUsage(stderr)
			return 2
		}
		if sawPositional {
			fmt.Fprintf(stderr, "check-docs: unexpected argument: %s\n", argument)
			writeCheckDocsUsage(stderr)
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
			fmt.Fprintf(stderr, "check-docs: cannot determine working directory: %v\n", err)
			return 2
		}
		root = workdir
	}
	violations, err := checkDocs(root)
	if err != nil {
		fmt.Fprintf(stderr, "check-docs: %v\n", err)
		return 1
	}
	for _, violation := range violations {
		fmt.Fprintf(stderr, "check-docs: %s\n", violation.String())
	}
	if len(violations) > 0 {
		fmt.Fprintf(stdout, "check-docs: %d violation(s) found\n", len(violations))
		return 1
	}
	fmt.Fprintln(stdout, "check-docs: all internal links are valid")
	return 0
}
