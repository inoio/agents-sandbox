// Package basemerge verifies that HEAD merges with a base branch and that the
// merged tree compiles.
package basemerge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/basefetch"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

// DefaultCompileCommand is the command run in the merged worktree.
const DefaultCompileCommand = "make compile-all"

// Options controls a base-merge preflight run.
type Options struct {
	Base           string
	CompileCommand string
	SkipFetch      bool
}

var runCommand = proc.Run

// Run verifies that HEAD merges with the requested base and compiles the
// merged tree, returning its process exit status.
func Run(
	ctx context.Context,
	runner basefetch.Runner,
	repo string,
	options Options,
	stdout, stderr io.Writer,
) int {
	if _, err := runner.Run(ctx, repo, nil, "rev-parse", "--git-dir"); err != nil {
		fmt.Fprintf(stderr, "check-base-merge: not a git repository: %s\n", repo)
		return 1
	}
	scratch, err := os.MkdirTemp("", "check-base-merge-*")
	if err != nil {
		fmt.Fprintln(stderr, "check-base-merge: could not create a temporary directory")
		return 1
	}
	hooksDir := filepath.Join(scratch, "hooks")
	_ = os.Mkdir(hooksDir, 0o700)
	worktree := filepath.Join(scratch, "tree")
	status, worktreeCreated := mergeAndCompile(
		ctx,
		runner,
		repo,
		worktree,
		hooksDir,
		options,
		stdout,
		stderr,
	)
	return cleanup(ctx, runner, repo, scratch, worktree, worktreeCreated, status, stderr)
}

func mergeAndCompile(
	ctx context.Context,
	runner basefetch.Runner,
	repo, worktree, hooksDir string,
	options Options,
	stdout, stderr io.Writer,
) (int, bool) {
	resolved, status, ok := resolveBase(ctx, runner, repo, options, stderr)
	if !ok {
		return status, false
	}
	headOutput, headErr := runner.Run(
		ctx,
		repo,
		nil,
		"rev-parse",
		"--verify",
		"--quiet",
		"HEAD^{commit}",
	)
	if headErr != nil {
		fmt.Fprintln(stderr, "check-base-merge: cannot resolve HEAD")
		return 1, false
	}
	headTip := strings.TrimSpace(headOutput.Stdout)
	mergeBaseOutput, mergeBaseErr := runner.Run(ctx, repo, nil, "merge-base", headTip, resolved.Tip)
	if mergeBaseErr != nil {
		fmt.Fprintf(stderr, "check-base-merge: no merge-base between HEAD and %s\n", resolved.Base)
		return 1, false
	}
	if strings.TrimSpace(mergeBaseOutput.Stdout) == resolved.Tip {
		fmt.Fprintf(
			stdout,
			"check-base-merge: base %s (%s) is fresh; HEAD %s already contains it\n",
			resolved.Base,
			shortCommit(resolved.Tip),
			shortCommit(headTip),
		)
		return 0, false
	}
	if _, worktreeErr := runner.Run(
		ctx,
		repo,
		nil,
		"-c",
		"core.hooksPath="+hooksDir,
		"worktree",
		"add",
		"--quiet",
		"--detach",
		worktree,
		headTip,
	); worktreeErr != nil {
		fmt.Fprintln(stderr, "check-base-merge: could not create a temporary worktree at HEAD")
		return 1, false
	}
	mergeOutput, mergeErr := runner.Run(
		ctx,
		worktree,
		nil,
		"-c",
		"user.name=agents-sandbox check-base-merge",
		"-c",
		"user.email=check-base-merge@localhost",
		"-c",
		"commit.gpgsign=false",
		"-c",
		"core.hooksPath="+hooksDir,
		"-c",
		"maintenance.auto=false",
		"merge",
		"--quiet",
		"--ff",
		"--no-edit",
		"--no-gpg-sign",
		"--no-verify",
		resolved.Tip,
	)
	if mergeErr != nil {
		writeMergeFailure(ctx, runner, worktree, headTip, resolved, mergeOutput, stderr)
		return 1, true
	}
	compileCommand := options.CompileCommand
	if compileCommand == "" {
		compileCommand = DefaultCompileCommand
	}
	return runCompile(ctx, worktree, compileCommand, resolved, headTip, stdout, stderr), true
}

func resolveBase(
	ctx context.Context,
	runner basefetch.Runner,
	repo string,
	options Options,
	stderr io.Writer,
) (basefetch.Resolved, int, bool) {
	resolved, err := basefetch.Resolve(ctx, runner, repo, options.Base, options.SkipFetch)
	if err != nil {
		return basefetch.Resolved{}, reportBaseResolveError(stderr, err), false
	}
	return resolved, 0, true
}

func reportBaseResolveError(stderr io.Writer, err error) int {
	if fetchErr, ok := errors.AsType[*basefetch.FetchError](err); ok {
		fmt.Fprint(stderr, proc.Stderr(fetchErr.Err))
		fmt.Fprintf(
			stderr,
			"check-base-merge: git fetch %s %s failed (set CHECK_BASE_MERGE_SKIP_FETCH=1 to use local refs)\n",
			fetchErr.Remote,
			fetchErr.Branch,
		)
		return 1
	}
	if resolveErr, ok := errors.AsType[*basefetch.ResolveError](err); ok {
		fmt.Fprintf(stderr, "check-base-merge: cannot resolve base ref: %s\n", resolveErr.Base)
		return 1
	}
	return fail(stderr, err)
}

func writeMergeFailure(
	ctx context.Context,
	runner basefetch.Runner,
	worktree, headTip string,
	resolved basefetch.Resolved,
	mergeOutput proc.Output,
	stderr io.Writer,
) {
	unmergedOutput, _ := runner.Run(ctx, worktree, nil, "ls-files", "-u")
	kind := "merge failed"
	if strings.TrimSpace(unmergedOutput.Stdout) != "" {
		kind = "merge conflict"
	}
	fmt.Fprintf(
		stderr,
		"check-base-merge: %s between HEAD (%s) and %s (%s):\n",
		kind,
		shortCommit(headTip),
		resolved.Base,
		shortCommit(resolved.Tip),
	)
	text := strings.TrimRight(mergeOutput.Stdout+mergeOutput.Stderr, "\n")
	if text == "" {
		return
	}
	for line := range strings.SplitSeq(text, "\n") {
		fmt.Fprintf(stderr, "  %s\n", line)
	}
}

func runCompile(
	ctx context.Context,
	worktree, compileCommand string,
	resolved basefetch.Resolved,
	headTip string,
	stdout, stderr io.Writer,
) int {
	output, err := runCommand(
		ctx,
		[]string{"bash", "-c", compileCommand},
		proc.Options{
			Dir:         worktree,
			Env:         basefetch.Environment(nil),
			Stdin:       nil,
			Grace:       0,
			Interactive: false,
		},
	)
	fmt.Fprint(stdout, output.Stdout)
	fmt.Fprint(stderr, output.Stderr)
	if err != nil {
		fmt.Fprintf(
			stderr,
			"check-base-merge: compile failed on the merged tree (base %s %s merged into HEAD %s); command: %s\n",
			resolved.Base,
			shortCommit(resolved.Tip),
			shortCommit(headTip),
			compileCommand,
		)
		return 1
	}
	fmt.Fprintf(
		stdout,
		"check-base-merge: merged base %s (%s) into a temporary copy of HEAD (%s); %s passed\n",
		resolved.Base,
		shortCommit(resolved.Tip),
		shortCommit(headTip),
		compileCommand,
	)
	return 0
}

func cleanup(
	ctx context.Context,
	runner basefetch.Runner,
	repo, scratch, worktree string,
	worktreeCreated bool,
	status int,
	stderr io.Writer,
) int {
	if worktreeCreated {
		if _, err := runner.Run(ctx, repo, nil, "worktree", "remove", "--force", worktree); err != nil {
			fmt.Fprintf(stderr, "check-base-merge: failed to remove temporary worktree: %s\n", worktree)
			fmt.Fprintf(
				stderr,
				"check-base-merge: retry with: git -C %s worktree remove --force --force %s\n",
				shellQuote(repo),
				shellQuote(worktree),
			)
			if status == 0 {
				status = 1
			}
			return status
		}
	}
	_ = os.RemoveAll(scratch)
	return status
}

func shortCommit(commit string) string {
	return commit[:min(12, len(commit))]
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func fail(stderr io.Writer, err error) int {
	fmt.Fprintf(stderr, "check-base-merge: %v\n", err)
	return 1
}
