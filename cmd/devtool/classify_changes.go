package main

import (
	"fmt"
	"io"
	"os"

	"github.com/inoio/agents-sandbox/internal/devtool/classify"
)

const classifyChangesHelp = `devtool classify-changes - classify a changed-file list into code, exec, harness, and image flags.

Usage:
  devtool classify-changes <changed-files-list>

Reads newline-separated paths from the named file and prints exactly:

  code=<true|false>
  exec=<true|false>
  harness=<true|false>
  image=<true|false>

` + "`code`" + ` is false iff every path is inert. ` + "`exec`" + ` is true when code is true or a
path is under docs/. ` + "`harness`" + ` is true when a path can affect a real harness
start or the msb suite wiring. ` + "`image`" + ` is true when a path can change the rendered
runner image bytes. ` + "`go.mod`" + `, ` + "`Makefile`" + `, host notify assets, and non-rendering
sandbox state or docker helpers are excluded.

Options:
  -h, --help   Show this help.

Exit status: 0 on success; 1 when the changed-files list cannot be read; 2 on a
usage error.
`

const classifyChangesUsage = "classify-changes: usage: devtool classify-changes <changed-files-list>\n"

func runClassifyChanges(args []string, stdout, stderr io.Writer) int {
	for _, argument := range args {
		if argument == helpShort || argument == helpLong {
			fmt.Fprint(stdout, classifyChangesHelp)
			return 0
		}
	}
	if len(args) != 1 {
		fmt.Fprint(stderr, classifyChangesUsage)
		return 2
	}
	content, err := os.ReadFile(args[0]) // G703: the changed-files list is an operator-supplied CLI path
	if err != nil {
		fmt.Fprintf(stderr, "classify-changes: cannot read changed-files list: %s\n", args[0])
		return 1
	}
	result := classify.Paths(classify.Lines(string(content)))
	_, writeErr := fmt.Fprintf(
		stdout,
		"code=%t\nexec=%t\nharness=%t\nimage=%t\n",
		result.Code,
		result.Exec,
		result.Harness,
		result.Image,
	)
	if writeErr != nil {
		fmt.Fprintf(stderr, "classify-changes: cannot write output: %v\n", writeErr)
		return 1
	}
	return 0
}
