package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/changelog"
)

const checkChangelogUsage = "usage: check-changelog [ROOT] [--changed-status FILE] [--pr NUMBER] [--author LOGIN]\n"

const checkChangelogHelp = `devtool check-changelog - validate changelog fragments and pull-request presence.

Checks every file under changelog.d/ and changelog.d/held/ for the
<slug>.<type>[-<n>].md name, a known type, no leading "- " list marker, and the
held/-only subdirectory rule. With --changed-status, a production-code
changeset must add a top-level fragment (unless --author is a dependency bot);
with --pr, each added fragment's slug must equal the pull-request number.

Usage:
  devtool check-changelog [ROOT] [options]

Arguments:
  ROOT    Repository root to check (default: DEVTOOL_REPO_ROOT when set,
          otherwise the current working directory).

Options:
  --changed-status FILE   Read <status>\t<path> changed lines from FILE.
  --pr NUMBER             Require added fragment slugs to equal this PR number.
  --author LOGIN          Pull-request author; dependency bots bypass the
                          presence rule while shape still applies.
  -h, --help              Show this help.

Exit status: 0 when clean; 1 when any violation is found or the changed list
cannot be read; 2 on a usage error.
`

var checkChangelog = changelog.Check

func runCheckChangelog(
	args []string,
	stdout, stderr io.Writer,
	getenv func(string) string,
	getwd func() (string, error),
) int {
	for _, argument := range args {
		if argument == helpShort || argument == helpLong {
			fmt.Fprint(stdout, checkChangelogHelp)
			return 0
		}
	}
	var options changelog.CheckOptions
	root := ""
	rootSet := false
	remaining := args
	for len(remaining) > 0 {
		argument := remaining[0]
		switch {
		case argument == "--changed-status", argument == "--pr", argument == "--author":
			if len(remaining) < 2 {
				fmt.Fprintf(stderr, "check-changelog: %s requires a value\n", argument)
				fmt.Fprint(stderr, checkChangelogUsage)
				return 2
			}
			value := remaining[1]
			switch argument {
			case "--changed-status":
				options.ChangedFile = value
			case "--pr":
				options.PullRequest = value
			case "--author":
				options.Author = value
			}
			remaining = remaining[2:]
		case strings.HasPrefix(argument, "-"):
			fmt.Fprintf(stderr, "check-changelog: unknown flag: %s\n", argument)
			fmt.Fprint(stderr, checkChangelogUsage)
			return 2
		default:
			if rootSet {
				fmt.Fprintf(stderr, "check-changelog: unexpected argument: %s\n", argument)
				fmt.Fprint(stderr, checkChangelogUsage)
				return 2
			}
			root = argument
			rootSet = true
			remaining = remaining[1:]
		}
	}
	if root == "" {
		root = getenv("DEVTOOL_REPO_ROOT")
	}
	if root == "" {
		workdir, err := getwd()
		if err != nil {
			fmt.Fprintf(stderr, "check-changelog: cannot determine working directory: %v\n", err)
			return 2
		}
		root = workdir
	}
	options.Root = root
	return checkChangelog(options, stdout, stderr)
}
