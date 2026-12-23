// Command coveragepatch reports uncovered added Go lines from a coverage
// profile and a unified diff; scripts/coverage-patch.sh supplies both.
package main

import (
	"os"

	"github.com/inoio/agents-sandbox/internal/coveragepatch"
)

var (
	run  = coveragepatch.Run
	exit = os.Exit
)

func main() {
	exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
