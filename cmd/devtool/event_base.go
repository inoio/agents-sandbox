package main

import (
	"context"
	"fmt"
	"io"

	"github.com/inoio/agents-sandbox/internal/devtool/basefetch"
	"github.com/inoio/agents-sandbox/internal/devtool/eventbase"
)

const eventBaseHelp = `devtool event-base - print the base commit SHA for the current GitHub event.

Resolves the base a change should be diffed against from the GitHub event:
push uses the payload's before commit when it resolves to a real commit;
pull_request fetches the target base branch (its tracking ref, hooks disabled,
no tags) and prints the merge base with GITHUB_SHA, preferring GH_PR_BASE_REF
over GITHUB_BASE_REF; merge_group prints its base_sha. There is deliberately no
HEAD^ fallback: anything undecidable fails with a diagnostic and exit 1.

Usage:
  devtool event-base

Options:
  -h, --help   Show this help.

Environment:
  GITHUB_EVENT_NAME            push, pull_request, or merge_group.
  GITHUB_SHA                   pull_request head commit.
  GITHUB_BASE_REF              pull_request base branch.
  GH_PR_BASE_REF               pull_request's direct base branch; preferred
                               over GITHUB_BASE_REF for a stacked PR.
  GITHUB_BEFORE                push before commit.
  GITHUB_MERGE_GROUP_BASE_SHA  merge_group base commit.

Exit status: 0 with the SHA on stdout; 1 when the event is undecidable; git
fetch/merge-base failures forward stderr and the git exit status; 2 on a usage
or working-directory error.
`

var (
	eventBase                        = eventbase.Run
	eventBaseRunner basefetch.Runner = basefetch.DefaultRunner()
)

func runEventBase(
	ctx context.Context,
	args []string,
	stdout, stderr io.Writer,
	getenv func(string) string,
	getwd func() (string, error),
) int {
	for _, argument := range args {
		if argument == helpShort || argument == helpLong {
			fmt.Fprint(stdout, eventBaseHelp)
			return 0
		}
	}
	if len(args) > 0 {
		fmt.Fprintf(stderr, "event-base: unexpected argument: %s\n", args[0])
		return 2
	}
	repository, err := getwd()
	if err != nil {
		fmt.Fprintf(stderr, "event-base: cannot determine working directory: %v\n", err)
		return 2
	}
	options := eventbase.Options{
		Event:              getenv("GITHUB_EVENT_NAME"),
		SHA:                getenv("GITHUB_SHA"),
		BaseRef:            getenv("GITHUB_BASE_REF"),
		PullRequestBaseRef: getenv("GH_PR_BASE_REF"),
		Before:             getenv("GITHUB_BEFORE"),
		MergeGroupBaseSHA:  getenv("GITHUB_MERGE_GROUP_BASE_SHA"),
	}
	return eventBase(ctx, eventBaseRunner, repository, options, stdout, stderr)
}
