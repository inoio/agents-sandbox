package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/basefetch"
)

const fetchBaseHelp = `devtool fetch-base - fetch a base branch into its remote-tracking ref with hooks disabled.

Fetches refs/heads/<branch> from <remote> into refs/remotes/<remote>/<branch>
using an empty core.hooksPath so a repository-writable hook such as
reference-transaction cannot run with the invoking account's authority,
suppressing automatic maintenance so a fetch cannot prune worktree
registrations, then prints the tracking ref. Run only in a checkout whose Git
configuration you trust; the fetch honors the checkout's repository-local
configuration.

Usage:
  devtool fetch-base [options] <remote> <branch>

Options:
  --repo DIR   Repository worktree to fetch in (default: the CWD).
  -h, --help   Show this help.

Exit status: 0 on success, 2 on a usage or fetch error.
`

var (
	fetchBaseRunner       basefetch.Runner = basefetch.DefaultRunner()
	fetchBaseIsRepository                  = basefetch.IsRepository
	fetchBaseFetch                         = basefetch.Fetch
)

func runFetchBase(
	ctx context.Context,
	args []string,
	stdout, stderr io.Writer,
	getwd func() (string, error),
) int {
	repoArgument := ""
	repoSet := false
	remaining := args
parse:
	for len(remaining) > 0 {
		argument := remaining[0]
		switch {
		case argument == repoFlag:
			if len(remaining) < 2 {
				fmt.Fprintln(stderr, "fetch-base: --repo requires a directory")
				return 2
			}
			repoArgument = remaining[1]
			repoSet = true
			remaining = remaining[2:]
		case argument == helpShort || argument == helpLong:
			fmt.Fprint(stdout, fetchBaseHelp)
			return 0
		case argument == "--":
			remaining = remaining[1:]
			break parse
		case len(argument) > 1 && strings.HasPrefix(argument, "-"):
			fmt.Fprintf(stderr, "fetch-base: unknown option: %s\n", argument)
			return 2
		default:
			break parse
		}
	}
	if len(remaining) != 2 {
		fmt.Fprintln(stderr, "fetch-base: expected <remote> <branch>")
		return 2
	}
	remote, branch := remaining[0], remaining[1]
	if remote == "" || branch == "" {
		fmt.Fprintln(stderr, "fetch-base: remote and branch must be non-empty")
		return 2
	}
	repository := repoArgument
	if !repoSet {
		workdir, err := getwd()
		if err != nil {
			fmt.Fprintf(stderr, "fetch-base: cannot determine working directory: %v\n", err)
			return 2
		}
		repository = workdir
	}
	// filepath.Abs leaves the resolved path empty on error, which Stat rejects below.
	resolved, _ := filepath.Abs(repository)
	directoryInfo, statErr := os.Stat(resolved)
	if repository == "" || statErr != nil || !directoryInfo.IsDir() {
		fmt.Fprintf(stderr, "fetch-base: directory not found: %s\n", repository)
		return 2
	}
	if !fetchBaseIsRepository(ctx, fetchBaseRunner, resolved) {
		fmt.Fprintf(stderr, "fetch-base: not a git repository: %s\n", resolved)
		return 2
	}
	trackingRef, err := fetchBaseFetch(ctx, fetchBaseRunner, resolved, remote, branch)
	if err != nil {
		writeGitStderr(stderr, err)
		fmt.Fprintf(stderr, "fetch-base: %v\n", err)
		return 2
	}
	return emitLines("fetch-base", stdout, stderr, []string{trackingRef})
}
