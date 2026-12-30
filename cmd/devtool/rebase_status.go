package main

import (
	"context"
	"fmt"
	"io"

	"github.com/inoio/agents-sandbox/internal/devtool/git"
	"github.com/inoio/agents-sandbox/internal/devtool/rebase"
)

const rebaseStatusHelp = `devtool rebase-status - summarize a rebase in progress: step, unmerged paths, and conflict markers.

Usage:
  devtool rebase-status [--repo <dir>]

Options:
  --repo <dir>   Repository worktree to inspect (default: the CWD).
  -h, --help     Show this help.

Exit status: 0 on success; 2 on a usage or repository error; unexpected
git failures propagate their stderr and non-zero exit status.
`

func runRebaseStatus(args []string, stdout, stderr io.Writer) int {
	repo := ""
	for index := 0; index < len(args); index++ {
		switch argument := args[index]; argument {
		case "--repo":
			if index+1 >= len(args) {
				fmt.Fprintln(stderr, "rebase-status: --repo needs a directory")
				return 2
			}
			index++
			repo = args[index]
		case helpShort, helpLong:
			fmt.Fprint(stdout, rebaseStatusHelp)
			return 0
		default:
			fmt.Fprintf(stderr, "rebase-status: unknown argument: %s\n", argument)
			return 2
		}
	}
	if repo == "" {
		workdir, err := workingDirectory()
		if err != nil {
			fmt.Fprintf(stderr, "rebase-status: cannot determine working directory: %v\n", err)
			return 2
		}
		repo = workdir
	}
	return rebaseStatus(context.Background(), git.DefaultRunner(), rebase.Options{Repo: repo}, stdout, stderr)
}
