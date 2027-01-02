package main

import (
	"context"
	"fmt"
	"io"

	"github.com/inoio/agents-sandbox/internal/devtool/drift"
	"github.com/inoio/agents-sandbox/internal/devtool/git"
)

const upstreamDriftHelp = `devtool upstream-drift - report how far the upstream branch has moved past this branch.

Answers whether the upstream ref moved and whether it touched the same files: it
prints each side's commits and changed files since their merge-base, then the
overlap - the likely conflict sites on the next rebase. It never rebases and
exits 0 on every successful report, drift or not.

Usage:
  devtool upstream-drift [--base <ref>] [--repo <dir>] [--no-fetch] [--quiet]

Options:
  --base <ref>   Upstream ref to compare against (default: origin/main).
  --repo <dir>   Repository worktree to inspect (default: the CWD).
  --no-fetch     Do not run "git fetch origin" first (offline or already fresh).
  --quiet        Print only the summary counts and the overlap paths.
  -h, --help     Show this help.

Exit status: 0 on success (drift or not); 2 on a usage or repository error;
later git failures propagate their stderr and non-zero exit status.
`

func runUpstreamDrift(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	base := defaultBaseRef
	repo := ""
	noFetch := false
	quiet := false
	remaining := args
	for len(remaining) > 0 {
		argument := remaining[0]
		remaining = remaining[1:]
		switch argument {
		case baseFlag:
			if len(remaining) == 0 {
				fmt.Fprintln(stderr, "upstream-drift: --base needs a ref")
				return 2
			}
			base = remaining[0]
			remaining = remaining[1:]
		case repoFlag:
			if len(remaining) == 0 {
				fmt.Fprintln(stderr, "upstream-drift: --repo needs a directory")
				return 2
			}
			repo = remaining[0]
			remaining = remaining[1:]
		case "--no-fetch":
			noFetch = true
		case "--quiet":
			quiet = true
		case helpShort, helpLong:
			fmt.Fprint(stdout, upstreamDriftHelp)
			return 0
		default:
			fmt.Fprintf(stderr, "upstream-drift: unknown argument: %s\n", argument)
			return 2
		}
	}
	if repo == "" {
		workdir, err := workingDirectory()
		if err != nil {
			fmt.Fprintf(stderr, "upstream-drift: cannot determine working directory: %v\n", err)
			return 2
		}
		repo = workdir
	}
	options := drift.Options{
		Base:    base,
		Repo:    repo,
		NoFetch: noFetch,
		Quiet:   quiet,
	}
	return upstreamDrift(ctx, git.DefaultRunner(), options, stdout, stderr)
}
