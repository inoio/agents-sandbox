package main

import (
	"fmt"
	"io"
	"strings"
)

const docsLinkcheckHelp = `devtool docs-linkcheck - run the documentation link and YAML-example checks together.

Runs devtool check-docs followed by devtool docs-examples at one root,
in-process, preserving each command's own output. Both checks always run; the
exit status is non-zero when either fails.

Usage:
  devtool docs-linkcheck [ROOT]

Arguments:
  ROOT    Repository root to check (default: DEVTOOL_REPO_ROOT when set,
          otherwise the current working directory).

Options:
  -h, --help   Show this help.

Exit status: 0 when both checks pass; 1 when either finds violations or fails;
2 on a usage error.
`

func writeDocsLinkcheckUsage(stderr io.Writer) {
	fmt.Fprintln(stderr, "usage: docs-linkcheck [ROOT]")
}

func runDocsLinkcheck(
	args []string,
	stdout, stderr io.Writer,
	getenv func(string) string,
	getwd func() (string, error),
) int {
	for _, argument := range args {
		if argument == helpShort || argument == helpLong {
			fmt.Fprint(stdout, docsLinkcheckHelp)
			return 0
		}
	}
	root := ""
	sawPositional := false
	for _, argument := range args {
		if strings.HasPrefix(argument, "-") {
			fmt.Fprintf(stderr, "docs-linkcheck: unknown flag: %s\n", argument)
			writeDocsLinkcheckUsage(stderr)
			return 2
		}
		if sawPositional {
			fmt.Fprintf(stderr, "docs-linkcheck: unexpected argument: %s\n", argument)
			writeDocsLinkcheckUsage(stderr)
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
			fmt.Fprintf(stderr, "docs-linkcheck: cannot determine working directory: %v\n", err)
			return 2
		}
		root = workdir
	}
	checkStatus := runCheckDocs([]string{root}, stdout, stderr, getenv, getwd)
	examplesStatus := runDocsExamples([]string{root}, stdout, stderr, getenv)
	if checkStatus != 0 || examplesStatus != 0 {
		return 1
	}
	return 0
}
