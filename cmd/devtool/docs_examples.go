package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/inoio/agents-sandbox/internal/docsexamples"
)

const docsExamplesHelp = `devtool docs-examples - validate fenced YAML examples in the documentation.

Every top-level column-0 fenced yaml or yml block in root-level Markdown and
under docs/ must carry a marker on the nearest preceding non-blank line naming
its schema:

  <!-- doc-example: config -->  Validate as launcher config with the production loader.
  <!-- doc-example: secret -->  Validate as a secret spec with the production loader.
  <!-- doc-example: yaml -->    Validate YAML syntax only.

A fence Goldmark keeps inside a raw HTML block (no blank line before it) is
outside this check; one after a blank line is checked as top-level Markdown.

Usage:
  devtool docs-examples [ROOT]

Arguments:
  ROOT   Checkout whose Markdown files to validate (default: DEVTOOL_REPO_ROOT
         when set, otherwise the working directory).

Options:
  -h, --help   Show this help.

Exit status: 0 clean; 1 violations or a check failure; 2 on a usage error.
`

func runDocsExamples(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	for _, argument := range args {
		if argument == helpShort || argument == helpLong {
			fmt.Fprint(stdout, docsExamplesHelp)
			return 0
		}
		if strings.HasPrefix(argument, "-") {
			fmt.Fprintf(stderr, "docs-examples: unknown flag: %s\n", argument)
			return 2
		}
	}
	if len(args) > 1 {
		fmt.Fprintf(stderr, "docs-examples: unexpected argument: %s\n", args[1])
		return 2
	}
	var root string
	if len(args) == 1 {
		root = args[0]
	} else if envRoot := getenv("DEVTOOL_REPO_ROOT"); envRoot != "" {
		root = envRoot
	} else {
		workdir, err := workingDirectory()
		if err != nil {
			fmt.Fprintf(stderr, "docs-examples: working directory: %v\n", err)
			return 1
		}
		root = workdir
	}
	violations, err := docsexamples.Check(root)
	if err != nil {
		fmt.Fprintf(stderr, "docs-examples: %v\n", err)
		return 1
	}
	if len(violations) > 0 {
		for _, violation := range violations {
			fmt.Fprintln(stdout, violation.String())
		}
		fmt.Fprintf(stderr, "docs-examples: %d violation(s)\n", len(violations))
		return 1
	}
	fmt.Fprintln(stdout, "docs-examples: ok")
	return 0
}
