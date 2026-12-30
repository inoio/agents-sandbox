package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/inoio/agents-sandbox/internal/devtool/backport"
	"github.com/inoio/agents-sandbox/internal/devtool/changed"
	"github.com/inoio/agents-sandbox/internal/devtool/changelog"
	"github.com/inoio/agents-sandbox/internal/devtool/checks"
	"github.com/inoio/agents-sandbox/internal/devtool/coderabbit"
	"github.com/inoio/agents-sandbox/internal/devtool/drift"
	"github.com/inoio/agents-sandbox/internal/devtool/enqueue"
	"github.com/inoio/agents-sandbox/internal/devtool/git"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
	"github.com/inoio/agents-sandbox/internal/devtool/prreview"
	"github.com/inoio/agents-sandbox/internal/devtool/rebase"
	"github.com/inoio/agents-sandbox/internal/devtool/release"
)

var (
	gitIsRepository = git.IsRepositoryContext
	gitHeadExists   = git.HeadExistsContext
	gitStderr       = proc.Stderr
	gitExitStatus   = proc.ExitStatus

	changedFiles       = changed.Files
	changedPackages    = changed.Packages
	changedFullTargets = changed.FullTargets
	changedMapTargets  = changed.MapTargets
	changedSelectAll   = changed.SelectAll

	releaseLatestBranch = release.LatestBranch

	backportAudit = backport.RunAuditContext
	backportOpen  = backport.RunOpenContext
	nowEpoch      = func() int64 { return time.Now().Unix() }

	prReviewState   = prreview.State
	prReviewRecord  = prreview.Record
	prReviewResolve = prreview.Resolve
	prReviewGate    = prreview.Gate

	coderabbitAllowance               = coderabbit.Allowance
	coderabbitAllowanceForPullRequest = coderabbit.AllowanceForPullRequest
	coderabbitRequest                 = coderabbit.Request
	requestCoderabbitReview           = coderabbit.RequestReview

	waitForChecks   = checks.Wait
	waitForReview   = prreview.WaitReview
	waitForGreptile = prreview.WaitGreptile
	enqueuePR       = enqueue.Run

	rebaseStatus         = rebase.Run
	upstreamDrift        = drift.Run
	runChangelogFragment = changelog.Run

	workingDirectory = os.Getwd
)

const (
	changedFilesCommand    = "changed-files"
	changedPackagesCommand = "changed-packages"
	changedTargetsCommand  = "changed-targets"
	releaseBranchCommand   = "release-branch"
)

const changedFilesHelp = `devtool changed-files - print the paths a diff touched, one per line.

The single source of truth for "what changed" in the fast inner loop: it
resolves the same local/branch diffs ` + "`devtool changed-targets`" + ` maps to
targets, so a consumer that needs the raw paths (the changelog presence check)
does not re-derive the diff and drift from it.

Usage:
  devtool changed-files [options] <local|branch>

Arguments:
  local    The uncommitted working tree against HEAD, plus untracked files.
  branch   The working tree against the merge base of --base and HEAD
           (committed and uncommitted changes together), plus untracked files.

Options:
  --repo DIR   Repository worktree to inspect (default: the CWD).
  --base REF   Branch-mode base ref to merge-base against (default: origin/main).
               Ignored in local mode.
  --status     Prefix each path with its git status (A, M, D, T, or ?? for an
               untracked file), separated by a tab, as ` + "`git diff --name-status`" + `
               emits it.
  -h, --help   Show this help.

Exit status: 0 on success (including an empty list); 3 when branch mode cannot
resolve the base ref (the caller decides whether that is fatal — the map fails
safe to the full target set, the changelog presence check skips); 2 on a usage
error or a non-repository --repo; a git failure propagates git's non-zero
status.
`

const changedTargetsHelp = `devtool changed-targets - map the changed files to the ` + "`make check`" + ` targets to run.

Prints, one per line and sorted, the targets a change can affect: the
` + "`make check`" + ` gate targets plus the selectable-only ` + "`*-test`" + ` harnesses (a full
` + "`make check`" + ` covers those through ` + "`test`" + `, but a scripting change selects one on
its own). Go changes select ` + "`test-changed`" + ` and ` + "`compile-changed`" + `, which
scope the test and tagged-compile flags to the packages the diff touches;
` + "`lint-changed`" + ` scopes lint the same way. The full-module ` + "`test`" + `,
` + "`compile-all`" + `, and ` + "`lint`" + ` stay the gate and drop the matching scoped targets
when both would run. An unrecognized path selects the
full ` + "`make check`" + ` set (fail safe), as does an
unresolvable base ref; that set is printed by make's ` + "`print-check-targets`" + `
(the accumulated ` + "`CHECK_TARGETS`" + `) so the fail-safe cannot drift from what
` + "`make check`" + ` actually runs.

This backs ` + "`make check-local-changes`" + ` and ` + "`make check-branch-changes`" + `, the
fast inner loop while iterating. It is not a gate: run ` + "`make check`" + ` before
finalizing.

The full check target set is read from the Makefile at the trusted repository
root, separate from the repository being inspected: --make-root, then
DEVTOOL_REPO_ROOT (set by the devtool launcher). The Makefile root is never derived from
--repo or the caller's working directory.

Usage:
  devtool changed-targets [options] <local|branch>

Arguments:
  local    Diff the uncommitted working tree against HEAD.
  branch   Diff the working tree against the merge base of --base and HEAD
           (committed and uncommitted changes together).

Options:
  --repo DIR       Repository worktree to inspect (default: the CWD).
  --base REF       Branch-mode base ref to merge-base against (default:
                   origin/main). Ignored in local mode.
  --make-root DIR  Checkout whose Makefile supplies the full target set.
  -h, --help       Show this help.

Exit status: 0 on success (including an empty selection), 2 on a usage error,
a non-repository --repo, or a missing Makefile root (neither --make-root nor
DEVTOOL_REPO_ROOT); a git failure propagates git's non-zero status.
`

const changedPackagesHelp = `devtool changed-packages - print the Go package directories a diff touched.

The package-level projection of changed-files for the fast inner loop:
lint-changed, test-changed, compile-changed, and coverage-patch-changed scope
their work to these directories instead of the whole module. A change to the
module's own inputs (go.mod, go.sum, .golangci.yml) affects every package and
prints ./...; so does an unresolvable branch base, since the diff is then
undecidable.

A changed Go file whose directory no longer exists, or holds no *.go files, is
skipped: a deletion does not select a package that is gone. With --tags, a
directory whose Go files are all disabled by those build constraints is also
skipped, matching how Go expands ./... instead of failing an explicit package
that has no enabled files. The output is unique and sorted.

Usage:
  devtool changed-packages [options] <local|branch>

Arguments:
  local    The uncommitted working tree against HEAD, plus untracked files.
  branch   The working tree against the merge base of --base and HEAD
           (committed and uncommitted changes together), plus untracked files.

Options:
  --repo DIR   Repository worktree to inspect (default: the CWD).
  --base REF   Branch-mode base ref to merge-base against (default: origin/main).
               Ignored in local mode.
  --tags LIST  Comma- or space-separated Go build tags (repeatable); skip
               packages with no Go file enabled under them.
  -h, --help   Show this help.

Exit status: 0 on success (including an empty list); the diff comes from
changed-files, whose exit 3 (unresolvable branch base) becomes ./... here while
its other failures propagate; 2 on a usage error or a non-repository --repo.
`

const (
	helpShort = "-h"
	helpLong  = "--help"
	repoFlag  = "--repo"
)

const rootHelp = `devtool - repository maintenance helpers.

Usage:
  devtool <subcommand> [options]

Subcommands:
  changed-files       Print the paths a diff touched, one per line.
  changed-packages    Print the Go package directories a diff touched.
  changed-targets     Map the changed files to the make check targets to run.
  release-branch      Print the highest release branch as "major minor ref name".
  backport-audit      Report merged needs-backport PRs missing from the newest release line.
  open-backport-pr    Port a merged PR onto the newest release line and open its backport PR.
  pr-review-state     Snapshot a pull request's review state to a table and JSON file.
  pr-review-record    Post a review record marker at the current head.
  pr-review-resolve   Reply to and resolve a pull request review thread.
  pr-review-gate      Decide whether a pull request may enter the merge queue.
  coderabbit-allowance  Report whether a pull request author's hourly CodeRabbit allowance is free or spent
                        (with no PR: the gh account's own pool).
  request-coderabbit    Request a CodeRabbit review after the file and allowance preflights.
  request-coderabbit-review Use a free CodeRabbit allowance slot for one head.
  wait-for-checks           Wait for a pull request's checks to settle at one head.
  wait-for-review           Wait, bounded, for a review at one head.
  wait-for-greptile         Wait for Greptile's summary at one head and print its adoption body.
  enqueue-pr                Enqueue a pull request or stack into the merge queue.
  journeys-summary          Render the harness-journey test2json stream as a report.
  brain-check               Check the Operator brain's structural rules.
  rebase-status             Summarize a rebase in progress: step, unmerged paths, and conflict markers.
  upstream-drift            Report how far the upstream branch moved and which overlapping files changed.
  new-changelog-fragment    Create a changelog fragment under changelog.d/.
  classify-changes          Classify a changed-file list into code, exec, and harness flags.

Exit status: 0 on success (each command documents its other clean or domain
exit codes); 2 on a usage error; git and gh failures propagate their stderr and
non-zero exit status.
`

const backportAuditHelp = `devtool backport-audit - report fixes merged to the default branch but not ported to the latest release line.

Usage:
  devtool backport-audit

Environment:
  BACKPORT_AUDIT_REPO            Repository to inspect (default: .).
  BACKPORT_AUDIT_DEFAULT_BRANCH  Base branch fixes merge into (default: main).
  BACKPORT_AUDIT_LABEL           Label marking a fix for backporting (default: needs-backport).
  BACKPORT_AUDIT_GRACE_SECONDS   Skip PRs merged this recently (default: 7200).
  BACKPORT_AUDIT_NOW             Current time in epoch seconds (default: now).
  BACKPORT_AUDIT_PAGE_LIMIT      Rows requested per expected-set query and the truncation cap (default: 5000).

Output: one "#<number>	<title>	<url>	missing:<n>	open:<url>" line per debt PR.

Exit status: 0 clean or no release branch; 1 debt found; 2 usage error, a
truncated page, a merge commit absent from the local clone, or an unreadable
commit/patch-id; other gh/git failures propagate their stderr and exit status.
`

const openBackportPRHelp = `devtool open-backport-pr - port a fix merged to the default branch onto the newest release line and open the backport pull request.

Usage:
  devtool open-backport-pr <PR_NUMBER>

Environment:
  BACKPORT_REPO            Repository to operate on (default: .).
  BACKPORT_RELEASE_BRANCH  Release branch to port onto (default: latest release/<major>.<minor>).
  BACKPORT_BRANCH_PREFIX   Prefix for the backport branch (default: backport/).
  BACKPORT_TRACKER_ISSUE   Issue number referenced as "Part of #<n>" in the PR body.

Exit status: 0 branch pushed and PR opened; 1 cannot port (no release branch,
unknown or unmerged PR, no commits, conflict, or not a repository); 2 usage
error; 3 already fully ported; 4 PR opened but the carried changelog fragment
could not be renamed and pushed, or another gh/git failure propagates its stderr
and exit status.
`

var cancellationAwareCommands = map[string]struct{}{
	"backport-audit":            {},
	"open-backport-pr":          {},
	"pr-review-state":           {},
	"pr-review-record":          {},
	"pr-review-resolve":         {},
	"pr-review-gate":            {},
	"coderabbit-allowance":      {},
	"request-coderabbit":        {},
	"request-coderabbit-review": {},
	"wait-for-checks":           {},
	"wait-for-review":           {},
	"wait-for-greptile":         {},
	"enqueue-pr":                {},
}

func commandHonorsCancellation(args []string) bool {
	if len(args) == 0 {
		return false
	}
	_, known := cancellationAwareCommands[args[0]]
	return known
}

// commandCancelsChildrenOnSignal reports whether a foreground command runs
// process-group-isolated children that must be torn down when the foreground
// process group receives a signal.
func commandCancelsChildrenOnSignal(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case changedFilesCommand, changedPackagesCommand, changedTargetsCommand, releaseBranchCommand:
		return true
	default:
		return false
	}
}

func main() {
	os.Exit(runEntry(
		os.Args[1:], os.Stdout, os.Stderr, os.Getenv,
		signal.Notify, signal.Stop,
	))
}

func runEntry(
	args []string,
	stdout, stderr io.Writer,
	getenv func(string) string,
	notify func(chan<- os.Signal, ...os.Signal),
	stop func(chan<- os.Signal),
) int {
	if !commandHonorsCancellation(args) && !commandCancelsChildrenOnSignal(args) {
		return run(args, stdout, stderr, getenv)
	}
	return runCancellationAware(args, stdout, stderr, getenv, notify, stop)
}

func runCancellationAware(
	args []string,
	stdout, stderr io.Writer,
	getenv func(string) string,
	notify func(chan<- os.Signal, ...os.Signal),
	stop func(chan<- os.Signal),
) int {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// gomutants:disable-next-line INTEGER_INCREMENT reason="the function handles one signal and returns, so a second queued slot is never read"
	signals := make(chan os.Signal, 1)
	notify(signals, syscall.SIGTERM, os.Interrupt, syscall.SIGHUP)
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="one goroutine sends exactly one result and every select path receives it, so the buffer capacity only changes blocking timing"
	results := make(chan int, 1)
	go func() {
		results <- runContext(ctx, args, stdout, stderr, getenv)
	}()
	select {
	case receivedSignal := <-signals:
		cancel()
		<-results
		return signalExitStatus(receivedSignal)
	case status := <-results:
		stop(signals)
		select {
		case receivedSignal := <-signals:
			return signalExitStatus(receivedSignal)
		default:
		}
		return status
	}
}

func signalExitStatus(receivedSignal os.Signal) int {
	if number, ok := receivedSignal.(syscall.Signal); ok {
		return int(number) + 128
	}
	return 1
}

func run(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	return runContext(context.Background(), args, stdout, stderr, getenv)
}

func runContext(
	ctx context.Context,
	args []string,
	stdout, stderr io.Writer,
	getenv func(string) string,
) int {
	if len(args) == 0 {
		return writeMissingSubcommand(stderr)
	}
	return dispatchSubcommand(ctx, args[0], args[1:], stdout, stderr, getenv)
}

func dispatchSubcommand(
	ctx context.Context,
	command string,
	args []string,
	stdout, stderr io.Writer,
	getenv func(string) string,
) int {
	if status, handled := dispatchStandaloneSubcommand(ctx, command, args, stdout, stderr, getenv); handled {
		return status
	}
	switch command {
	case helpShort, helpLong:
		fmt.Fprint(stdout, rootHelp)
		return 0
	case "pr-review-state":
		return runPrReviewState(ctx, args, stdout, stderr)
	case "pr-review-record":
		return runPrReviewRecord(ctx, args, stdout, stderr)
	case "pr-review-resolve":
		return runPrReviewResolve(ctx, args, stdout, stderr)
	case "pr-review-gate":
		return runPrReviewGate(ctx, args, stdout, stderr)
	case "coderabbit-allowance":
		return runCoderabbitAllowance(ctx, args, stdout, stderr)
	case "request-coderabbit":
		return runRequestCoderabbit(ctx, args, stdout, stderr)
	case "request-coderabbit-review":
		return runRequestCoderabbitReview(ctx, args, stdout, stderr, getenv)
	case "wait-for-checks":
		return runWaitForChecks(ctx, args, stdout, stderr, getenv)
	case "wait-for-review":
		return runWaitForReview(ctx, args, stdout, stderr, getenv)
	case "wait-for-greptile":
		return runWaitForGreptile(ctx, args, stdout, stderr, getenv)
	case "enqueue-pr":
		return runEnqueuePr(ctx, args, stdout, stderr, getenv)
	case "journeys-summary":
		return runJourneysSummary(args, os.Stdin, stdout, stderr, term.IsTerminal(int(os.Stdout.Fd())))
	case "brain-check":
		return runBrainCheck(args, stdout, stderr, getenv, workingDirectory)
	case "rebase-status":
		return runRebaseStatus(args, stdout, stderr)
	case "upstream-drift":
		return runUpstreamDrift(args, stdout, stderr)
	case "new-changelog-fragment":
		return runNewChangelogFragment(args, stdout, stderr)
	case "classify-changes":
		return runClassifyChanges(args, stdout, stderr)
	default:
		return writeUnknownSubcommand(stderr, command)
	}
}

func dispatchStandaloneSubcommand(
	ctx context.Context,
	command string,
	args []string,
	stdout, stderr io.Writer,
	getenv func(string) string,
) (int, bool) {
	switch command {
	case changedFilesCommand:
		return runChangedFiles(ctx, args, stdout, stderr), true
	case changedPackagesCommand:
		return runChangedPackages(ctx, args, stdout, stderr), true
	case changedTargetsCommand:
		return runChangedTargets(ctx, args, stdout, stderr, getenv), true
	case releaseBranchCommand:
		return runReleaseBranch(ctx, args, stdout, stderr), true
	case "backport-audit":
		return runBackportAudit(ctx, args, stdout, stderr, getenv), true
	case "open-backport-pr":
		return runOpenBackportPR(ctx, args, stdout, stderr, getenv), true
	default:
		// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="the caller ignores the status when handled is false"
		return 0, false
	}
}

func writeMissingSubcommand(stderr io.Writer) int {
	fmt.Fprintln(
		stderr,
		"devtool: expected a subcommand: changed-files, changed-packages, changed-targets, release-branch, backport-audit, open-backport-pr, pr-review-state, pr-review-record, pr-review-resolve, pr-review-gate, coderabbit-allowance, request-coderabbit, request-coderabbit-review, wait-for-checks, wait-for-review, wait-for-greptile, enqueue-pr, journeys-summary, brain-check, rebase-status, upstream-drift, new-changelog-fragment, classify-changes",
	)
	return 2
}

func writeUnknownSubcommand(stderr io.Writer, name string) int {
	fmt.Fprintf(stderr, "devtool: unknown subcommand: %s\n", name)
	return 2
}

func runBackportAudit(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	for _, argument := range args {
		switch argument {
		case helpShort, helpLong:
			fmt.Fprint(stdout, backportAuditHelp)
			return 0
		default:
			fmt.Fprintf(stderr, "backport-audit: unexpected argument: %s\n", argument)
			return 2
		}
	}
	graceSeconds, ok := parseInt64Environment(getenv, "BACKPORT_AUDIT_GRACE_SECONDS", 7200, stderr)
	if !ok {
		return 2
	}
	now := nowEpoch()
	if raw := getenv("BACKPORT_AUDIT_NOW"); raw != "" {
		parsed, valid := parseEnvironmentInteger(raw, "BACKPORT_AUDIT_NOW", stderr)
		if !valid {
			return 2
		}
		now = parsed
	}
	pageLimit, ok := parseEnvironmentInt(getenv, "BACKPORT_AUDIT_PAGE_LIMIT", 5000, stderr)
	if !ok {
		return 2
	}
	options := backport.AuditOptions{
		Repo:          environmentOrDefault(getenv, "BACKPORT_AUDIT_REPO", "."),
		DefaultBranch: environmentOrDefault(getenv, "BACKPORT_AUDIT_DEFAULT_BRANCH", "main"),
		Label:         environmentOrDefault(getenv, "BACKPORT_AUDIT_LABEL", "needs-backport"),
		GraceSeconds:  graceSeconds,
		NowEpoch:      now,
		PageLimit:     pageLimit,
	}
	return backportAudit(ctx, options, stdout, stderr)
}

func runOpenBackportPR(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	if len(args) == 1 && (args[0] == helpShort || args[0] == helpLong) {
		fmt.Fprint(stdout, openBackportPRHelp)
		return 0
	}
	if len(args) != 1 {
		fmt.Fprintln(stderr, "open-backport-pr: expected a pull request number")
		return 2
	}
	number, ok := parsePullRequestNumber(args[0])
	if !ok {
		fmt.Fprintf(stderr, "open-backport-pr: expected a pull request number: %s\n", args[0])
		return 2
	}
	options := backport.OpenOptions{
		Repo:          environmentOrDefault(getenv, "BACKPORT_REPO", "."),
		ReleaseBranch: getenv("BACKPORT_RELEASE_BRANCH"),
		BranchPrefix:  environmentOrDefault(getenv, "BACKPORT_BRANCH_PREFIX", "backport/"),
		TrackerIssue:  getenv("BACKPORT_TRACKER_ISSUE"),
	}
	return backportOpen(ctx, options, number, stdout, stderr)
}

func environmentOrDefault(getenv func(string) string, name, fallback string) string {
	if value := getenv(name); value != "" {
		return value
	}
	return fallback
}

func parseInt64Environment(
	getenv func(string) string,
	name string,
	fallback int64,
	stderr io.Writer,
) (int64, bool) {
	raw := getenv(name)
	if raw == "" {
		return fallback, true
	}
	return parseEnvironmentInteger(raw, name, stderr)
}

func parseEnvironmentInteger(raw, name string, stderr io.Writer) (int64, bool) {
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		fmt.Fprintf(stderr, "backport-audit: invalid %s: %v\n", name, err)
		return 0, false
	}
	return value, true
}

func parseEnvironmentInt(
	getenv func(string) string,
	name string,
	fallback int,
	stderr io.Writer,
) (int, bool) {
	raw := getenv(name)
	if raw == "" {
		return fallback, true
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		fmt.Fprintf(stderr, "backport-audit: invalid %s: %v\n", name, err)
		return 0, false
	}
	return value, true
}

func parsePullRequestNumber(value string) (int, bool) {
	if value == "" || value[0] < '1' {
		return 0, false
	}
	number, err := strconv.Atoi(value)
	if err != nil {
		return 0, false
	}
	return number, true
}

func runChangedFiles(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if ctx.Err() != nil {
		return 1
	}
	options := parseChangedOptions(changedFilesCommand, args, stdout, stderr, true, false, false)
	if options.status != 0 {
		return options.status
	}
	if options.mode == "" {
		return 0
	}
	gitRunner := git.DefaultRunner()
	repositoryExists := gitIsRepository(ctx, gitRunner, options.repo)
	if ctx.Err() != nil {
		return 1
	}
	if !repositoryExists {
		fmt.Fprintf(stderr, "changed-files: not a git repository: %s\n", options.repo)
		return 2
	}
	files, err := changedFiles(ctx, gitRunner, changed.Options{
		Repo:       options.repo,
		Base:       options.base,
		Mode:       changed.Mode(options.mode),
		WithStatus: options.withStatus,
	})
	if ctx.Err() != nil {
		return 1
	}
	if errors.Is(err, changed.ErrUnresolvableBase) {
		fmt.Fprintf(stderr, "changed-files: cannot resolve base ref: %s\n", options.base)
		return 3
	}
	if err != nil {
		writeGitStderr(stderr, err)
		return gitExitStatus(err)
	}
	return emitLines(changedFilesCommand, stdout, stderr, files)
}

func runChangedPackages(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if ctx.Err() != nil {
		return 1
	}
	options := parseChangedOptions(changedPackagesCommand, args, stdout, stderr, false, false, true)
	if options.status != 0 {
		return options.status
	}
	if options.mode == "" {
		return 0
	}
	gitRunner := git.DefaultRunner()
	repositoryExists := gitIsRepository(ctx, gitRunner, options.repo)
	if ctx.Err() != nil {
		return 1
	}
	if !repositoryExists {
		fmt.Fprintf(stderr, "changed-packages: not a git repository: %s\n", options.repo)
		return 2
	}
	packages, err := changedPackages(
		ctx,
		gitRunner,
		options.repo,
		options.base,
		changed.Mode(options.mode),
		options.tags...,
	)
	if ctx.Err() != nil {
		return 1
	}
	if err != nil {
		writeGitStderr(stderr, err)
		return gitExitStatus(err)
	}
	return emitLines(changedPackagesCommand, stdout, stderr, packages)
}

func runChangedTargets(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	if ctx.Err() != nil {
		return 1
	}
	options := parseChangedOptions(changedTargetsCommand, args, stdout, stderr, false, true, false)
	if options.status != 0 {
		return options.status
	}
	if options.mode == "" {
		return 0
	}
	gitRunner := git.DefaultRunner()
	repositoryExists := gitIsRepository(ctx, gitRunner, options.repo)
	if ctx.Err() != nil {
		return 1
	}
	if !repositoryExists {
		fmt.Fprintf(stderr, "changed-targets: not a git repository: %s\n", options.repo)
		return 2
	}
	repoRoot, err := resolveTargetsRoot(options.makeRoot, getenv("DEVTOOL_REPO_ROOT"))
	if err != nil {
		fmt.Fprintf(stderr, "changed-targets: %v; pass --make-root DIR or set DEVTOOL_REPO_ROOT\n", err)
		return 2
	}
	allTargets, err := changedFullTargets(ctx, proc.Default(), repoRoot, getenv("MAKE"))
	if ctx.Err() != nil {
		return 1
	}
	if err != nil {
		fmt.Fprintf(
			stderr,
			"changed-targets: cannot read CHECK_TARGETS from %s\n",
			filepath.Join(repoRoot, "Makefile"),
		)
		return 2
	}

	var targets []string
	if changed.Mode(options.mode) == changed.Local {
		headExists := gitHeadExists(ctx, gitRunner, options.repo)
		if ctx.Err() != nil {
			return 1
		}
		if !headExists {
			targets = changedSelectAll(allTargets)
		}
	}
	if len(targets) == 0 {
		files, filesErr := changedFiles(ctx, gitRunner, changed.Options{
			Repo:       options.repo,
			Base:       options.base,
			Mode:       changed.Mode(options.mode),
			WithStatus: false,
		})
		if ctx.Err() != nil {
			return 1
		}
		switch {
		case changed.Mode(options.mode) == changed.Branch && errors.Is(filesErr, changed.ErrUnresolvableBase):
			fmt.Fprintf(stderr, "changed-files: cannot resolve base ref: %s\n", options.base)
			targets = changedSelectAll(allTargets)
		case filesErr != nil:
			writeGitStderr(stderr, filesErr)
			return gitExitStatus(filesErr)
		default:
			targets = changedMapTargets(files, allTargets)
		}
	}
	return emitLines(changedTargetsCommand, stdout, stderr, targets)
}

// resolveTargetsRoot finds the trusted checkout holding the Makefile: an
// explicit --make-root wins, then DEVTOOL_REPO_ROOT from the launcher. The inspected
// --repo and the caller's working directory are never used.
func resolveTargetsRoot(makeRoot, environmentRoot string) (string, error) {
	if makeRoot != "" {
		return makeRoot, nil
	}
	if environmentRoot != "" {
		return environmentRoot, nil
	}
	return "", errors.New("missing Makefile root")
}

func emitLines(program string, stdout, stderr io.Writer, lines []string) int {
	for _, line := range lines {
		if _, err := fmt.Fprintln(stdout, line); err != nil {
			fmt.Fprintf(stderr, "%s: cannot write output: %v\n", program, err)
			return 1
		}
	}
	return 0
}

func writeGitStderr(stderr io.Writer, err error) {
	if text := gitStderr(err); text != "" {
		fmt.Fprint(stderr, text)
	}
}

func runReleaseBranch(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if ctx.Err() != nil {
		return 1
	}
	repo := ""
	for remaining := args; len(remaining) > 0; {
		argument := remaining[0]
		remaining = remaining[1:]
		switch argument {
		case repoFlag:
			if len(remaining) == 0 {
				fmt.Fprintln(stderr, "release-branch: --repo needs a directory")
				return 2
			}
			repo = remaining[0]
			remaining = remaining[1:]
		case helpShort, helpLong:
			fmt.Fprintln(stdout, "Usage: devtool release-branch [--repo DIR]")
			return 0
		default:
			fmt.Fprintf(stderr, "release-branch: unknown argument: %s\n", argument)
			return 2
		}
	}
	if repo == "" {
		workdir, err := workingDirectory()
		if err != nil {
			fmt.Fprintf(stderr, "release-branch: cannot determine working directory: %v\n", err)
			return 2
		}
		repo = workdir
	}
	branch, found, err := releaseLatestBranch(ctx, git.DefaultRunner(), repo)
	if ctx.Err() != nil {
		return 1
	}
	if err != nil {
		writeGitStderr(stderr, err)
		return gitExitStatus(err)
	}
	if !found {
		return 1
	}
	return emitLines(releaseBranchCommand, stdout, stderr, []string{branch.Line()})
}

type changedOptions struct {
	repo       string
	base       string
	mode       string
	makeRoot   string
	tags       []string
	withStatus bool
	status     int
}

type changedOptionOutcome int

const (
	changedOptionOK changedOptionOutcome = iota
	changedOptionHelp
	changedOptionFailure
)

func defaultChangedOptions() changedOptions {
	return changedOptions{
		repo:       "",
		base:       "origin/main",
		mode:       "",
		makeRoot:   "",
		tags:       nil,
		withStatus: false,
		status:     0,
	}
}

func failedChangedOptions() changedOptions {
	return changedOptions{repo: "", base: "", mode: "", makeRoot: "", tags: nil, withStatus: false, status: 2}
}

func helpChangedOptions() changedOptions {
	// gomutants:disable-next-line RETURN_ZERO reason="the zero changedOptions is the help-success result: status 0 and no mode to run, identical to *new(changedOptions)"
	return changedOptions{repo: "", base: "", mode: "", makeRoot: "", tags: nil, withStatus: false, status: 0}
}

func takeChangedOptionValue(
	program, option, noun string,
	args []string,
	index *int,
	stderr io.Writer,
) (string, bool) {
	next := *index + 1
	if next >= len(args) {
		fmt.Fprintf(stderr, "%s: %s needs a %s\n", program, option, noun)
		return "", false
	}
	*index = next
	return args[next], true
}

func parseChangedOption(
	options *changedOptions,
	program string,
	args []string,
	index *int,
	stdout, stderr io.Writer,
	allowStatus, allowMakeRoot, allowTags bool,
) changedOptionOutcome {
	argument := args[*index]
	switch argument {
	case repoFlag:
		value, ok := takeChangedOptionValue(program, repoFlag, "directory", args, index, stderr)
		if !ok {
			return changedOptionFailure
		}
		options.repo = value
	case "--base":
		value, ok := takeChangedOptionValue(program, "--base", "ref", args, index, stderr)
		if !ok {
			return changedOptionFailure
		}
		options.base = value
	case "--make-root":
		if !allowMakeRoot {
			fmt.Fprintf(stderr, "%s: unknown argument: --make-root\n", program)
			return changedOptionFailure
		}
		value, ok := takeChangedOptionValue(program, "--make-root", "directory", args, index, stderr)
		if !ok {
			return changedOptionFailure
		}
		options.makeRoot = value
	case "--status":
		if !allowStatus {
			fmt.Fprintf(stderr, "%s: unknown argument: --status\n", program)
			return changedOptionFailure
		}
		options.withStatus = true
	case "--tags":
		if !allowTags {
			fmt.Fprintf(stderr, "%s: unknown argument: --tags\n", program)
			return changedOptionFailure
		}
		value, ok := takeChangedOptionValue(program, "--tags", "tag list", args, index, stderr)
		if !ok {
			return changedOptionFailure
		}
		options.tags = append(options.tags, strings.Fields(strings.ReplaceAll(value, ",", " "))...)
	case helpShort, helpLong:
		writeChangedHelp(program, stdout)
		return changedOptionHelp
	case "local", "branch":
		options.mode = argument
	default:
		fmt.Fprintf(stderr, "%s: unknown argument: %s\n", program, argument)
		return changedOptionFailure
	}
	// gomutants:disable-next-line RETURN_ZERO reason="changedOptionOK is the iota zero value, identical to *new(changedOptionOutcome)"
	return changedOptionOK
}

func writeChangedHelp(program string, stdout io.Writer) {
	switch program {
	case changedFilesCommand:
		fmt.Fprint(stdout, changedFilesHelp)
	case changedPackagesCommand:
		fmt.Fprint(stdout, changedPackagesHelp)
	default:
		fmt.Fprint(stdout, changedTargetsHelp)
	}
}

func parseChangedOptions(
	program string,
	args []string,
	stdout, stderr io.Writer,
	allowStatus, allowMakeRoot, allowTags bool,
) changedOptions {
	options := defaultChangedOptions()
	index := 0
	for index < len(args) {
		outcome := parseChangedOption(
			&options, program, args, &index, stdout, stderr, allowStatus, allowMakeRoot, allowTags,
		)
		switch outcome {
		case changedOptionHelp:
			// gomutants:disable-next-line RETURN_ZERO reason="helpChangedOptions returns the zero changedOptions value, identical to *new(changedOptions)"
			return helpChangedOptions()
		case changedOptionFailure:
			return failedChangedOptions()
		case changedOptionOK:
		}
		index++
	}
	if options.mode == "" {
		fmt.Fprintf(stderr, "%s: expected a mode: local or branch\n", program)
		return failedChangedOptions()
	}
	if options.repo == "" {
		workdir, err := workingDirectory()
		if err != nil {
			fmt.Fprintf(stderr, "%s: cannot determine working directory: %v\n", program, err)
			return failedChangedOptions()
		}
		options.repo = workdir
	}
	return options
}
