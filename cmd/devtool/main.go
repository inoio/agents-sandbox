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

The full check target set is read from the Makefile at the repository work tree
root (resolved through git from --repo, or DEVTOOL_REPO_ROOT when Make sets it).

Usage:
  devtool changed-targets [options] <local|branch>

Arguments:
  local    Diff the uncommitted working tree against HEAD.
  branch   Diff the working tree against the merge base of --base and HEAD
           (committed and uncommitted changes together).

Options:
  --repo DIR   Repository worktree to inspect (default: the CWD).
  --base REF   Branch-mode base ref to merge-base against (default: origin/main).
               Ignored in local mode.
  -h, --help   Show this help.

Exit status: 0 on success (including an empty selection), 2 on a usage error
or a non-repository --repo; a git failure propagates git's non-zero status.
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
	options := parseChangedOptions("changed-files", args, stdout, stderr, true)
	if options.status != 0 {
		return options.status
	}
	if options.mode == "" {
		return 0
	}
	if !git.IsRepository(options.repo) {
		fmt.Fprintf(stderr, "changed-files: not a git repository: %s\n", options.repo)
		return 2
	}
	files, err := changed.Files(changed.Options{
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
		return git.ExitStatus(err)
	}
	for _, file := range files {
		fmt.Fprintln(stdout, file)
	}
	return 0
}

func runChangedPackages(args []string, stdout, stderr io.Writer) int {
	options := parseChangedOptions("changed-packages", args, stdout, stderr, false)
	if options.status != 0 {
		return options.status
	}
	if options.mode == "" {
		return 0
	}
	if !git.IsRepository(options.repo) {
		fmt.Fprintf(stderr, "changed-packages: not a git repository: %s\n", options.repo)
		return 2
	}
	packages, err := changed.Packages(options.repo, options.base, changed.Mode(options.mode))
	if err != nil {
		writeGitStderr(stderr, err)
		return git.ExitStatus(err)
	}
	for _, directory := range packages {
		fmt.Fprintln(stdout, directory)
	}
	return 0
}

func runChangedTargets(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	options := parseChangedOptions("changed-targets", args, stdout, stderr, false)
	if options.status != 0 {
		return options.status
	}
	if options.mode == "" {
		return 0
	}
	if !git.IsRepository(options.repo) {
		fmt.Fprintf(stderr, "changed-targets: not a git repository: %s\n", options.repo)
		return 2
	}
	repoRoot := resolveTargetsRoot(options.repo, getenv)
	allTargets, err := changed.FullTargets(repoRoot, getenv("MAKE"))
	if err != nil {
		fmt.Fprintf(stderr, "changed-targets: cannot read CHECK_TARGETS from %s\n", filepath.Join(repoRoot, "Makefile"))
		return 2
	}

	var targets []string
	if changed.Mode(options.mode) == changed.Local && !git.HeadExists(options.repo) {
		targets = changed.SelectAll(allTargets)
	}
	if len(targets) == 0 {
		files, filesErr := changed.Files(changed.Options{
			Repo:       options.repo,
			Base:       options.base,
			Mode:       changed.Mode(options.mode),
			WithStatus: false,
		})
		switch {
		case changed.Mode(options.mode) == changed.Branch && errors.Is(filesErr, changed.ErrUnresolvableBase):
			targets = changed.SelectAll(allTargets)
		case filesErr != nil:
			writeGitStderr(stderr, filesErr)
			return git.ExitStatus(filesErr)
		default:
			targets = changed.MapTargets(files, allTargets)
		}
	}
	for _, target := range targets {
		fmt.Fprintln(stdout, target)
	}
	return 0
}

// resolveTargetsRoot finds the checkout holding the Makefile: an explicit
// DEVTOOL_REPO_ROOT from Make wins, otherwise the target repository's work tree
// top so direct invocation from another directory or with --repo still works.
func resolveTargetsRoot(repo string, getenv func(string) string) string {
	if root := getenv("DEVTOOL_REPO_ROOT"); root != "" {
		return root
	}
	if topLevel, err := git.TopLevel(repo); err == nil && topLevel != "" {
		return topLevel
	}
	return repo
}

func writeGitStderr(stderr io.Writer, err error) {
	if text := git.Stderr(err); text != "" {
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
		workdir, err := os.Getwd()
		if err != nil {
			fmt.Fprintf(stderr, "release-branch: cannot determine working directory: %v\n", err)
			return 2
		}
		repo = workdir
	}
	branch, found, err := release.LatestBranch(repo)
	if err != nil {
		fmt.Fprintf(stderr, "release-branch: %v\n", err)
		return 1
	}
	if !found {
		return 1
	}
	fmt.Fprintln(stdout, branch.Line())
	return 0
}

type changedOptions struct {
	repo       string
	base       string
	mode       string
	withStatus bool
	status     int
}

func parseChangedOptions(
	program string,
	args []string,
	stdout, stderr io.Writer,
	allowStatus bool,
) changedOptions {
	options := changedOptions{repo: "", base: "origin/main", mode: "", withStatus: false, status: 0}
	for index := 0; index < len(args); index++ {
		switch args[index] {
		case "--repo":
			if index+1 >= len(args) {
				fmt.Fprintf(stderr, "%s: --repo needs a directory\n", program)
				return changedOptions{repo: "", base: "", mode: "", withStatus: false, status: 2}
			}
			options.repo = args[index+1]
			index++
		case "--base":
			if index+1 >= len(args) {
				fmt.Fprintf(stderr, "%s: --base needs a ref\n", program)
				return changedOptions{repo: "", base: "", mode: "", withStatus: false, status: 2}
			}
			options.base = args[index+1]
			index++
		case "--status":
			if !allowStatus {
				fmt.Fprintf(stderr, "%s: unknown argument: --status\n", program)
				return changedOptions{repo: "", base: "", mode: "", withStatus: false, status: 2}
			}
			options.withStatus = true
		case "-h", "--help":
			switch program {
			case "changed-files":
				fmt.Fprint(stdout, changedFilesHelp)
			case "changed-packages":
				fmt.Fprint(stdout, changedPackagesHelp)
			default:
				fmt.Fprint(stdout, changedTargetsHelp)
			}
			return changedOptions{repo: "", base: "", mode: "", withStatus: false, status: 0}
		case "local", "branch":
			options.mode = args[index]
		default:
			fmt.Fprintf(stderr, "%s: unknown argument: %s\n", program, args[index])
			return changedOptions{repo: "", base: "", mode: "", withStatus: false, status: 2}
		}
	}
	if options.mode == "" {
		fmt.Fprintf(stderr, "%s: expected a mode: local or branch\n", program)
		return changedOptions{repo: "", base: "", mode: "", withStatus: false, status: 2}
	}
	if options.repo == "" {
		workdir, err := os.Getwd()
		if err != nil {
			fmt.Fprintf(stderr, "%s: cannot determine working directory: %v\n", program, err)
			return changedOptions{repo: "", base: "", mode: "", withStatus: false, status: 2}
		}
		options.repo = workdir
	}
	return options
}
