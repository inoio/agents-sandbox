package main

import (
	"context"
	"fmt"
	"io"

	"github.com/inoio/agents-sandbox/internal/devtool/changelog"
	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/git"
)

const newChangelogFragmentHelp = `devtool new-changelog-fragment - create a changelog fragment for this change.

Usage:
  devtool new-changelog-fragment <type> <description> [<number>]

<type> is one of added, changed, deprecated, docs, fixed. <description> is the
bullet text; the command appends the (#<number>) reference unless the
description already ends with one. It writes changelog.d/<number>.<type>.md at
the repository root and prints the created path.

Without <number> it uses the next issue or pull-request number, which the two
share; that is a guess, so pass the real number once the pull request exists
(and rename the fragment, updating the (#<number>) reference it appended, if
the guess was wrong).

Options:
  -h, --help   Show this help.

Exit status: 0 on success; 1 when the destination already exists, the API
response is unusable, or another error occurs (git failures propagate the git
exit status); 2 on a usage error.
`

const newChangelogFragmentUsage = "usage: devtool new-changelog-fragment <type> <description> [<number>]\n" +
	"  type: added, changed, deprecated, docs, fixed\n"

func runNewChangelogFragment(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	for _, argument := range args {
		if argument == helpShort || argument == helpLong {
			fmt.Fprint(stdout, newChangelogFragmentHelp)
			return 0
		}
	}
	if len(args) < 2 || len(args) > 3 {
		fmt.Fprint(stderr, newChangelogFragmentUsage)
		return 2
	}
	workdir, err := workingDirectory()
	if err != nil {
		fmt.Fprintf(stderr, "new-changelog-fragment: cannot determine working directory: %v\n", err)
		return 2
	}
	options := changelog.Options{
		Type:        args[0],
		Description: args[1],
		Number:      "",
		Repo:        workdir,
	}
	if len(args) == 3 {
		options.Number = args[2]
	}
	return runChangelogFragment(
		ctx,
		git.DefaultRunner(),
		gh.Default(),
		options,
		stdout,
		stderr,
	)
}
