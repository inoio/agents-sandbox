package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/basefetch"
	"github.com/inoio/agents-sandbox/internal/devtool/basemerge"
)

const checkBaseMergeHelp = `devtool check-base-merge - verify HEAD merges with the base branch and compiles.

If the base is already contained in HEAD, reports it fresh and exits 0
without compiling. Otherwise it merges the base into a temporary detached
worktree at HEAD: a textual conflict exits 1 before compiling, and a clean
merge runs ` + "`make compile-all`" + ` on the merged tree so a break that merges
cleanly but fails to compile is caught before pushing. The compile command
runs on the merged tree with the invoking account's authority, and the Git
commands honor the checkout's repository-local configuration, so only run it
in a trusted checkout and pass a base revision you trust. Automatic
maintenance is suppressed during the trial merge so it cannot prune worktree
registrations. The temporary worktree is removed on exit; if removal fails,
the worktree path and a targeted retry command are reported and the temporary
directory is preserved.

An unprefixed BASE branch name is resolved as origin/<BASE> when an origin
remote exists. Any BASE under origin/ (normalized or explicit) is fetched
first; explicit refs such as upstream/<branch>, refs/..., or a full commit
SHA are used as given without fetching their remote. Set
CHECK_BASE_MERGE_SKIP_FETCH=1 to compare against local refs. Override the
compile command with
CHECK_BASE_MERGE_COMPILE_CMD (default: make compile-all).

Usage:
  devtool check-base-merge [options] [BASE]

Arguments:
  BASE   Base ref, full commit SHA, or branch name to merge and compile
         against (default: origin/main). An unprefixed branch name resolves
         under origin/.

Options:
  -h, --help   Show this help.

Exit status: 0 when the base is fresh or the merged tree compiles, 1 on a
merge conflict, compile failure, or git/read error, 2 on a usage error.
`

var (
	checkBaseMerge                        = basemerge.Run
	checkBaseMergeRunner basefetch.Runner = basefetch.DefaultRunner()
)

func runCheckBaseMerge(
	ctx context.Context,
	args []string,
	stdout, stderr io.Writer,
	getenv func(string) string,
	getwd func() (string, error),
) int {
	base := defaultBaseRef
	if len(args) > 0 {
		switch {
		case args[0] == helpShort || args[0] == helpLong:
			fmt.Fprint(stdout, checkBaseMergeHelp)
			return 0
		case strings.HasPrefix(args[0], "-"):
			fmt.Fprintf(stderr, "check-base-merge: unknown option: %s\n", args[0])
			return 2
		}
		if len(args) > 1 {
			fmt.Fprintln(stderr, "check-base-merge: expected at most one base ref")
			return 2
		}
		base = args[0]
	}
	repository, err := getwd()
	if err != nil {
		fmt.Fprintf(stderr, "check-base-merge: cannot determine working directory: %v\n", err)
		return 2
	}
	options := basemerge.Options{
		Base:           base,
		CompileCommand: getenv("CHECK_BASE_MERGE_COMPILE_CMD"),
		SkipFetch:      getenv("CHECK_BASE_MERGE_SKIP_FETCH") == "1",
	}
	return checkBaseMerge(ctx, checkBaseMergeRunner, repository, options, stdout, stderr)
}
