package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"
)

type commandContext struct {
	ctx    context.Context
	args   []string
	stdout io.Writer
	stderr io.Writer
	getenv func(string) string
}

type command struct {
	name                    string
	helpLine                string
	cancellationAware       bool
	cancelsChildrenOnSignal bool
	run                     func(commandContext) int
}

var commands = []command{
	{
		name:                    "changed-files",
		helpLine:                "  changed-files       Print the paths a diff touched, one per line.",
		cancellationAware:       false,
		cancelsChildrenOnSignal: true,
		run: func(execution commandContext) int {
			return runChangedFiles(execution.ctx, execution.args, execution.stdout, execution.stderr)
		},
	},
	{
		name:                    "changed-packages",
		helpLine:                "  changed-packages    Print the Go package directories a diff touched.",
		cancellationAware:       false,
		cancelsChildrenOnSignal: true,
		run: func(execution commandContext) int {
			return runChangedPackages(execution.ctx, execution.args, execution.stdout, execution.stderr)
		},
	},
	{
		name:                    "changed-targets",
		helpLine:                "  changed-targets     Map the changed files to the make check targets to run.",
		cancellationAware:       false,
		cancelsChildrenOnSignal: true,
		run: func(execution commandContext) int {
			return runChangedTargets(
				execution.ctx,
				execution.args,
				execution.stdout,
				execution.stderr,
				execution.getenv,
			)
		},
	},
	{
		name:                    "release-branch",
		helpLine:                `  release-branch      Print the highest release branch as "major minor ref name".`,
		cancellationAware:       false,
		cancelsChildrenOnSignal: true,
		run: func(execution commandContext) int {
			return runReleaseBranch(execution.ctx, execution.args, execution.stdout, execution.stderr)
		},
	},
	{
		name:                    "backport-audit",
		helpLine:                "  backport-audit      Report merged needs-backport PRs missing from the newest release line.",
		cancellationAware:       true,
		cancelsChildrenOnSignal: false,
		run: func(execution commandContext) int {
			return runBackportAudit(
				execution.ctx,
				execution.args,
				execution.stdout,
				execution.stderr,
				execution.getenv,
			)
		},
	},
	{
		name:                    "open-backport-pr",
		helpLine:                "  open-backport-pr    Port a merged PR onto the newest release line and open its backport PR.",
		cancellationAware:       true,
		cancelsChildrenOnSignal: false,
		run: func(execution commandContext) int {
			return runOpenBackportPR(
				execution.ctx,
				execution.args,
				execution.stdout,
				execution.stderr,
				execution.getenv,
			)
		},
	},
	{
		name:                    "pr-review-state",
		helpLine:                "  pr-review-state     Snapshot a pull request's review state to a table and JSON file.",
		cancellationAware:       true,
		cancelsChildrenOnSignal: false,
		run: func(execution commandContext) int {
			return runPrReviewState(execution.ctx, execution.args, execution.stdout, execution.stderr)
		},
	},
	{
		name:                    "pr-review-record",
		helpLine:                "  pr-review-record    Post a review record marker at the current head.",
		cancellationAware:       true,
		cancelsChildrenOnSignal: false,
		run: func(execution commandContext) int {
			return runPrReviewRecord(execution.ctx, execution.args, execution.stdout, execution.stderr)
		},
	},
	{
		name:                    "pr-review-resolve",
		helpLine:                "  pr-review-resolve   Reply to and resolve a pull request review thread.",
		cancellationAware:       true,
		cancelsChildrenOnSignal: false,
		run: func(execution commandContext) int {
			return runPrReviewResolve(execution.ctx, execution.args, execution.stdout, execution.stderr)
		},
	},
	{
		name:                    "pr-review-gate",
		helpLine:                "  pr-review-gate      Decide whether a pull request may enter the merge queue.",
		cancellationAware:       true,
		cancelsChildrenOnSignal: false,
		run: func(execution commandContext) int {
			return runPrReviewGate(execution.ctx, execution.args, execution.stdout, execution.stderr)
		},
	},
	{
		name: "coderabbit-allowance",
		helpLine: "  coderabbit-allowance  Report whether a pull request author's hourly CodeRabbit allowance is free or spent\n" +
			"                        (with no PR: the gh account's own pool).",
		cancellationAware:       true,
		cancelsChildrenOnSignal: false,
		run: func(execution commandContext) int {
			return runCoderabbitAllowance(
				execution.ctx,
				execution.args,
				execution.stdout,
				execution.stderr,
				execution.getenv,
			)
		},
	},
	{
		name:                    "request-coderabbit",
		helpLine:                "  request-coderabbit    Request a CodeRabbit review after the file and allowance preflights.",
		cancellationAware:       true,
		cancelsChildrenOnSignal: false,
		run: func(execution commandContext) int {
			return runRequestCoderabbit(
				execution.ctx,
				execution.args,
				execution.stdout,
				execution.stderr,
				execution.getenv,
			)
		},
	},
	{
		name:                    "request-coderabbit-review",
		helpLine:                "  request-coderabbit-review Use a free CodeRabbit allowance slot for one head.",
		cancellationAware:       true,
		cancelsChildrenOnSignal: false,
		run: func(execution commandContext) int {
			return runRequestCoderabbitReview(
				execution.ctx,
				execution.args,
				execution.stdout,
				execution.stderr,
				execution.getenv,
			)
		},
	},
	{
		name:                    "wait-for-checks",
		helpLine:                "  wait-for-checks           Wait for a pull request's checks to settle at one head.",
		cancellationAware:       true,
		cancelsChildrenOnSignal: false,
		run: func(execution commandContext) int {
			return runWaitForChecks(
				execution.ctx,
				execution.args,
				execution.stdout,
				execution.stderr,
				execution.getenv,
			)
		},
	},
	{
		name:                    "wait-for-review",
		helpLine:                "  wait-for-review           Wait, bounded, for a review at one head.",
		cancellationAware:       true,
		cancelsChildrenOnSignal: false,
		run: func(execution commandContext) int {
			return runWaitForReview(
				execution.ctx,
				execution.args,
				execution.stdout,
				execution.stderr,
				execution.getenv,
			)
		},
	},
	{
		name:                    "wait-for-greptile",
		helpLine:                "  wait-for-greptile         Wait for Greptile's summary at one head and print its adoption body.",
		cancellationAware:       true,
		cancelsChildrenOnSignal: false,
		run: func(execution commandContext) int {
			return runWaitForGreptile(
				execution.ctx,
				execution.args,
				execution.stdout,
				execution.stderr,
				execution.getenv,
			)
		},
	},
	{
		name:                    "enqueue-pr",
		helpLine:                "  enqueue-pr                Enqueue a pull request or stack into the merge queue.",
		cancellationAware:       true,
		cancelsChildrenOnSignal: false,
		run: func(execution commandContext) int {
			return runEnqueuePr(
				execution.ctx,
				execution.args,
				execution.stdout,
				execution.stderr,
				execution.getenv,
			)
		},
	},
	{
		name:                    "journeys-summary",
		helpLine:                "  journeys-summary          Render the harness-journey test2json stream as a report.",
		cancellationAware:       false,
		cancelsChildrenOnSignal: false,
		run: func(execution commandContext) int {
			return runJourneysSummary(
				execution.args,
				os.Stdin,
				execution.stdout,
				execution.stderr,
				term.IsTerminal(int(os.Stdout.Fd())),
			)
		},
	},
	{
		name:                    "docs-examples",
		helpLine:                "  docs-examples             Validate fenced YAML examples in the documentation.",
		cancellationAware:       false,
		cancelsChildrenOnSignal: false,
		run: func(execution commandContext) int {
			return runDocsExamples(
				execution.args,
				execution.stdout,
				execution.stderr,
				execution.getenv,
			)
		},
	},
	{
		name:                    "check-docs",
		helpLine:                "  check-docs                Validate documentation links, fragments, and terminology.",
		cancellationAware:       false,
		cancelsChildrenOnSignal: false,
		run: func(execution commandContext) int {
			return runCheckDocs(
				execution.args,
				execution.stdout,
				execution.stderr,
				execution.getenv,
				workingDirectory,
			)
		},
	},
	{
		name:                    "docs-linkcheck",
		helpLine:                "  docs-linkcheck            Run the documentation link and YAML-example checks together.",
		cancellationAware:       false,
		cancelsChildrenOnSignal: false,
		run: func(execution commandContext) int {
			return runDocsLinkcheck(
				execution.args,
				execution.stdout,
				execution.stderr,
				execution.getenv,
				workingDirectory,
			)
		},
	},
	{
		name:                    "brain-check",
		helpLine:                "  brain-check               Check the Operator brain's structural rules.",
		cancellationAware:       false,
		cancelsChildrenOnSignal: false,
		run: func(execution commandContext) int {
			return runBrainCheck(
				execution.args,
				execution.stdout,
				execution.stderr,
				execution.getenv,
				workingDirectory,
			)
		},
	},
	{
		name:                    "rebase-status",
		helpLine:                "  rebase-status             Summarize a rebase in progress: step, unmerged paths, and conflict markers.",
		cancellationAware:       false,
		cancelsChildrenOnSignal: true,
		run: func(execution commandContext) int {
			return runRebaseStatus(execution.ctx, execution.args, execution.stdout, execution.stderr)
		},
	},
	{
		name:                    "upstream-drift",
		helpLine:                "  upstream-drift            Report how far the upstream branch moved and which overlapping files changed.",
		cancellationAware:       false,
		cancelsChildrenOnSignal: true,
		run: func(execution commandContext) int {
			return runUpstreamDrift(execution.ctx, execution.args, execution.stdout, execution.stderr)
		},
	},
	{
		name:                    "reviewed-releases",
		helpLine:                "  reviewed-releases         Report agents whose latest release is ahead of the release their transfer policy was reviewed against.",
		cancellationAware:       true,
		cancelsChildrenOnSignal: false,
		run: func(execution commandContext) int {
			return runReviewedReleases(
				execution.ctx,
				execution.args,
				execution.stdout,
				execution.stderr,
				execution.getenv,
			)
		},
	},
	{
		name:                    "new-changelog-fragment",
		helpLine:                "  new-changelog-fragment    Create a changelog fragment under changelog.d/.",
		cancellationAware:       false,
		cancelsChildrenOnSignal: true,
		run: func(execution commandContext) int {
			return runNewChangelogFragment(execution.ctx, execution.args, execution.stdout, execution.stderr)
		},
	},
	{
		name:                    "classify-changes",
		helpLine:                "  classify-changes          Classify a changed-file list into code, exec, and harness flags.",
		cancellationAware:       false,
		cancelsChildrenOnSignal: false,
		run: func(execution commandContext) int {
			return runClassifyChanges(execution.args, execution.stdout, execution.stderr)
		},
	},
	{
		name:                    "cleanup-merged-branches",
		helpLine:                "  cleanup-merged-branches   Prune merged branches and their worktrees, then report what is left.",
		cancellationAware:       false,
		cancelsChildrenOnSignal: true,
		run: func(execution commandContext) int {
			return runCleanupMergedBranches(
				execution.ctx,
				execution.args,
				execution.stdout,
				execution.stderr,
				execution.getenv,
			)
		},
	},
	{
		name:                    "ci-guards",
		helpLine:                "  ci-guards                 Validate the CI path classification and workflow invariants.",
		cancellationAware:       false,
		cancelsChildrenOnSignal: true,
		run: func(execution commandContext) int {
			return runCIGuards(
				execution.ctx,
				execution.args,
				execution.stdout,
				execution.stderr,
				execution.getenv,
				workingDirectory,
			)
		},
	},
	{
		name:                    "update-prs",
		helpLine:                "  update-prs                Update open pull request branches from their bases, bottom-up through a stack.",
		cancellationAware:       true,
		cancelsChildrenOnSignal: false,
		run: func(execution commandContext) int {
			return runUpdatePRs(execution.ctx, execution.args, execution.stdout, execution.stderr)
		},
	},
	{
		name:                    "fetch-base",
		helpLine:                "  fetch-base                Fetch a base branch into its remote-tracking ref with hooks disabled.",
		cancellationAware:       false,
		cancelsChildrenOnSignal: true,
		run: func(execution commandContext) int {
			return runFetchBase(
				execution.ctx,
				execution.args,
				execution.stdout,
				execution.stderr,
				workingDirectory,
			)
		},
	},
	{
		name:                    "coverage-patch",
		helpLine:                "  coverage-patch            Report uncovered added Go lines from a coverage profile.",
		cancellationAware:       false,
		cancelsChildrenOnSignal: true,
		run: func(execution commandContext) int {
			return runCoveragePatch(
				execution.ctx,
				execution.args,
				execution.stdout,
				execution.stderr,
				execution.getenv,
				workingDirectory,
			)
		},
	},
	{
		name:                    "check-base-merge",
		helpLine:                "  check-base-merge          Verify HEAD merges with the base branch and compiles.",
		cancellationAware:       false,
		cancelsChildrenOnSignal: true,
		run: func(execution commandContext) int {
			return runCheckBaseMerge(
				execution.ctx,
				execution.args,
				execution.stdout,
				execution.stderr,
				execution.getenv,
				workingDirectory,
			)
		},
	},
	{
		name:                    "check-deadcode",
		helpLine:                "  check-deadcode            Run the dead-code gate over the pinned analysis.",
		cancellationAware:       false,
		cancelsChildrenOnSignal: true,
		run: func(execution commandContext) int {
			return runCheckDeadcode(
				execution.ctx,
				execution.args,
				execution.stdout,
				execution.stderr,
				os.LookupEnv,
				workingDirectory,
			)
		},
	},
	{
		name:                    "check-changelog",
		helpLine:                "  check-changelog           Validate changelog fragment names, presence, and PR slugs.",
		cancellationAware:       false,
		cancelsChildrenOnSignal: false,
		run: func(execution commandContext) int {
			return runCheckChangelog(
				execution.args,
				execution.stdout,
				execution.stderr,
				execution.getenv,
				workingDirectory,
			)
		},
	},
	{
		name:                    "event-base",
		helpLine:                "  event-base                 Print the base commit SHA for the current GitHub event.",
		cancellationAware:       false,
		cancelsChildrenOnSignal: true,
		run: func(execution commandContext) int {
			return runEventBase(
				execution.ctx,
				execution.args,
				execution.stdout,
				execution.stderr,
				execution.getenv,
				workingDirectory,
			)
		},
	},
}

const (
	rootHelpPreamble = `devtool - repository maintenance helpers.

Usage:
  devtool <subcommand> [options]

Subcommands:
`
	rootHelpEpilogue = `

Exit status: 0 on success (each command documents its other clean or domain
exit codes); 2 on a usage error; git and gh failures propagate their stderr and
non-zero exit status.
`
)

func rootHelp() string {
	helpLines := make([]string, len(commands))
	for index, entry := range commands {
		helpLines[index] = entry.helpLine
	}
	return rootHelpPreamble + strings.Join(helpLines, "\n") + rootHelpEpilogue
}

func writeMissingSubcommand(stderr io.Writer) int {
	names := make([]string, len(commands))
	for index, entry := range commands {
		names[index] = entry.name
	}
	fmt.Fprintln(stderr, "devtool: expected a subcommand: "+strings.Join(names, ", "))
	return 2
}

func commandHonorsCancellation(args []string) bool {
	if len(args) == 0 {
		return false
	}
	for _, entry := range commands {
		if entry.name == args[0] {
			return entry.cancellationAware
		}
	}
	return false
}
