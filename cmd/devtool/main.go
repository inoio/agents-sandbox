package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/inoio/agents-sandbox/internal/devtool/changed"
	"github.com/inoio/agents-sandbox/internal/devtool/git"
	"github.com/inoio/agents-sandbox/internal/devtool/release"
)

var (
	gitIsRepository = git.IsRepository
	gitHeadExists   = git.HeadExists
	gitStderr       = git.Stderr
	gitExitStatus   = git.ExitStatus

	changedFiles       = changed.Files
	changedPackages    = changed.Packages
	changedFullTargets = changed.FullTargets
	changedMapTargets  = changed.MapTargets
	changedSelectAll   = changed.SelectAll

	releaseLatestBranch = release.LatestBranch

	workingDirectory = os.Getwd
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
its own). Whole targets are selected or skipped, except ` + "`lint-changed`" + `, which
lints only the packages the diff touches; ` + "`lint`" + ` stays the full-module gate
and drops ` + "`lint-changed`" + ` when both would run. An unrecognized path selects the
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
lint-changed lints only these directories instead of the whole module. A change
to the module's own inputs (go.mod, go.sum, .golangci.yml) affects every package
and prints ./...; so does an unresolvable branch base, since the diff is then
undecidable.

A changed Go file whose directory no longer exists, or holds no *.go files, is
skipped: a deletion does not select a package that is gone. The output is
unique and sorted.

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
  -h, --help   Show this help.

Exit status: 0 on success (including an empty list); the diff comes from
changed-files, whose exit 3 (unresolvable branch base) becomes ./... here while
its other failures propagate; 2 on a usage error or a non-repository --repo.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, os.Getenv))
}

func run(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	if len(args) == 0 {
		fmt.Fprintln(
			stderr,
			"devtool: expected a subcommand: changed-files, changed-packages, changed-targets, release-branch",
		)
		return 2
	}
	switch args[0] {
	case "changed-files":
		return runChangedFiles(args[1:], stdout, stderr)
	case "changed-packages":
		return runChangedPackages(args[1:], stdout, stderr)
	case "changed-targets":
		return runChangedTargets(args[1:], stdout, stderr, getenv)
	case "release-branch":
		return runReleaseBranch(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "devtool: unknown subcommand: %s\n", args[0])
		return 2
	}
}

func runChangedFiles(args []string, stdout, stderr io.Writer) int {
	options := parseChangedOptions("changed-files", args, stdout, stderr, true, false)
	if options.status != 0 {
		return options.status
	}
	if options.mode == "" {
		return 0
	}
	if !gitIsRepository(options.repo) {
		fmt.Fprintf(stderr, "changed-files: not a git repository: %s\n", options.repo)
		return 2
	}
	files, err := changedFiles(changed.Options{
		Repo:       options.repo,
		Base:       options.base,
		Mode:       changed.Mode(options.mode),
		WithStatus: options.withStatus,
	})
	if errors.Is(err, changed.ErrUnresolvableBase) {
		fmt.Fprintf(stderr, "changed-files: cannot resolve base ref: %s\n", options.base)
		return 3
	}
	if err != nil {
		writeGitStderr(stderr, err)
		return gitExitStatus(err)
	}
	return emitLines("changed-files", stdout, stderr, files)
}

func runChangedPackages(args []string, stdout, stderr io.Writer) int {
	options := parseChangedOptions("changed-packages", args, stdout, stderr, false, false)
	if options.status != 0 {
		return options.status
	}
	if options.mode == "" {
		return 0
	}
	if !gitIsRepository(options.repo) {
		fmt.Fprintf(stderr, "changed-packages: not a git repository: %s\n", options.repo)
		return 2
	}
	packages, err := changedPackages(options.repo, options.base, changed.Mode(options.mode))
	if err != nil {
		writeGitStderr(stderr, err)
		return gitExitStatus(err)
	}
	return emitLines("changed-packages", stdout, stderr, packages)
}

func runChangedTargets(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	options := parseChangedOptions("changed-targets", args, stdout, stderr, false, true)
	if options.status != 0 {
		return options.status
	}
	if options.mode == "" {
		return 0
	}
	if !gitIsRepository(options.repo) {
		fmt.Fprintf(stderr, "changed-targets: not a git repository: %s\n", options.repo)
		return 2
	}
	repoRoot, err := resolveTargetsRoot(options.makeRoot, getenv("DEVTOOL_REPO_ROOT"))
	if err != nil {
		fmt.Fprintf(stderr, "changed-targets: %v; pass --make-root DIR or set DEVTOOL_REPO_ROOT\n", err)
		return 2
	}
	allTargets, err := changedFullTargets(repoRoot, getenv("MAKE"))
	if err != nil {
		fmt.Fprintf(stderr, "changed-targets: cannot read CHECK_TARGETS from %s\n", filepath.Join(repoRoot, "Makefile"))
		return 2
	}

	var targets []string
	if changed.Mode(options.mode) == changed.Local && !gitHeadExists(options.repo) {
		targets = changedSelectAll(allTargets)
	}
	if len(targets) == 0 {
		files, filesErr := changedFiles(changed.Options{
			Repo:       options.repo,
			Base:       options.base,
			Mode:       changed.Mode(options.mode),
			WithStatus: false,
		})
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
	return emitLines("changed-targets", stdout, stderr, targets)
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

func runReleaseBranch(args []string, stdout, stderr io.Writer) int {
	repo := ""
	for remaining := args; len(remaining) > 0; {
		argument := remaining[0]
		remaining = remaining[1:]
		switch argument {
		case "--repo":
			if len(remaining) == 0 {
				fmt.Fprintln(stderr, "release-branch: --repo needs a directory")
				return 2
			}
			repo = remaining[0]
			remaining = remaining[1:]
		case "-h", "--help":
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
	branch, found, err := releaseLatestBranch(repo)
	if err != nil {
		writeGitStderr(stderr, err)
		return gitExitStatus(err)
	}
	if !found {
		return 1
	}
	return emitLines("release-branch", stdout, stderr, []string{branch.Line()})
}

type changedOptions struct {
	repo       string
	base       string
	mode       string
	makeRoot   string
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
	return changedOptions{repo: "", base: "origin/main", mode: "", makeRoot: "", withStatus: false, status: 0}
}

func failedChangedOptions() changedOptions {
	return changedOptions{repo: "", base: "", mode: "", makeRoot: "", withStatus: false, status: 2}
}

func helpChangedOptions() changedOptions {
	// gomutants:disable-next-line RETURN_ZERO reason="the zero changedOptions is the help-success result: status 0 and no mode to run, identical to *new(changedOptions)"
	return changedOptions{repo: "", base: "", mode: "", makeRoot: "", withStatus: false, status: 0}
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
	allowStatus, allowMakeRoot bool,
) changedOptionOutcome {
	argument := args[*index]
	switch argument {
	case "--repo":
		value, ok := takeChangedOptionValue(program, "--repo", "directory", args, index, stderr)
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
	case "-h", "--help":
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
	case "changed-files":
		fmt.Fprint(stdout, changedFilesHelp)
	case "changed-packages":
		fmt.Fprint(stdout, changedPackagesHelp)
	default:
		fmt.Fprint(stdout, changedTargetsHelp)
	}
}

func parseChangedOptions(
	program string,
	args []string,
	stdout, stderr io.Writer,
	allowStatus, allowMakeRoot bool,
) changedOptions {
	options := defaultChangedOptions()
	index := 0
	for index < len(args) {
		outcome := parseChangedOption(
			&options, program, args, &index, stdout, stderr, allowStatus, allowMakeRoot,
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
