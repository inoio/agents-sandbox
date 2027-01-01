package main

import (
	"context"
	"fmt"
	"io"

	"github.com/inoio/agents-sandbox/internal/devtool/basefetch"
	"github.com/inoio/agents-sandbox/internal/devtool/coveragepatch"
)

const coveragePatchHelp = `devtool coverage-patch - report uncovered added Go lines from a coverage profile.

Computes patch coverage for the committed diff BASE...HEAD using a per-package
Go coverage profile (no -coverpkg, matching CI). It excludes files matched by
the ignore globs in .codecov.yml, omits lines outside statement blocks, and
prints each uncovered added line sorted by path and line. It rejects
uncommitted changes to Go files, .codecov.yml, and go.mod so the profile, the
config read from the working tree, and the committed diff describe the same
tree.

The diff is taken with plumbing git diff-tree between the merge-base and HEAD,
so diff drivers, textconv or binary attributes, color or prefix settings, and
diff.external cannot alter or hide added lines.

An unprefixed --base branch name is resolved as origin/<BASE> when an origin
remote exists. Any BASE under origin/ (normalized or explicit) is fetched
first; explicit refs such as upstream/<branch>, refs/..., or a full commit SHA
are used as given without fetching their remote.

Usage:
  devtool coverage-patch [options]

Options:
  --profile PATH   Coverage profile to read (default: coverage.out).
  --base REF       Base ref, full commit SHA, or branch name for the diff
                   BASE...HEAD (default: origin/main). An unprefixed branch
                   name resolves under origin/.
  --repo DIR       Repository worktree to inspect (default: the CWD).
  --check-clean    Only verify the working tree has no uncommitted Go,
                   .codecov.yml, or go.mod changes, then exit 0 or 2.
  --resolve-base   Normalize and fetch the base as above, print its full
                   commit SHA, and exit 0 or 2.
  -h, --help       Show this help.

Environment:
  COVERAGE_PATCH_SKIP_FETCH=1  Use local refs instead of fetching the origin
                               base branch.

Exit status: 0 when every coverable added line is covered (or --check-clean or
--resolve-base succeeds), 1 when any added line is uncovered, 2 on a usage,
input, fetch, or resolution error.
`

var (
	coveragePatch                        = coveragepatch.Run
	coveragePatchRunner basefetch.Runner = basefetch.DefaultRunner()
)

func runCoveragePatch(
	ctx context.Context,
	args []string,
	stdout, stderr io.Writer,
	getenv func(string) string,
	getwd func() (string, error),
) int {
	options := coveragepatch.Options{
		Repo:        "",
		Profile:     "coverage.out",
		Base:        defaultBaseRef,
		CheckClean:  false,
		ResolveBase: false,
		SkipFetch:   false,
	}
	repoSet := false
	for index := 0; index < len(args); {
		argument := args[index]
		switch argument {
		case "--profile":
			if index+1 >= len(args) {
				fmt.Fprintln(stderr, "coverage-patch: --profile requires a path")
				return 2
			}
			options.Profile = args[index+1]
			index += 2
		case baseFlag:
			if index+1 >= len(args) {
				fmt.Fprintln(stderr, "coverage-patch: --base requires a ref")
				return 2
			}
			options.Base = args[index+1]
			index += 2
		case "--repo":
			if index+1 >= len(args) {
				fmt.Fprintln(stderr, "coverage-patch: --repo requires a directory")
				return 2
			}
			options.Repo = args[index+1]
			repoSet = true
			index += 2
		case "--check-clean":
			options.CheckClean = true
			index++
		case "--resolve-base":
			options.ResolveBase = true
			index++
		case helpShort, helpLong:
			fmt.Fprint(stdout, coveragePatchHelp)
			return 0
		default:
			fmt.Fprintf(stderr, "coverage-patch: unknown argument: %s\n", argument)
			return 2
		}
	}
	invocationDir, err := getwd()
	if err != nil {
		fmt.Fprintf(stderr, "coverage-patch: cannot determine working directory: %v\n", err)
		return 2
	}
	if !repoSet {
		options.Repo = invocationDir
	}
	options.SkipFetch = getenv("COVERAGE_PATCH_SKIP_FETCH") == "1"
	return coveragePatch(ctx, coveragePatchRunner, invocationDir, options, stdout, stderr)
}
