package git

import (
	"context"
	"errors"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

// Runner executes git in a repository. It is the seam the gate and other
// context-bounded callers use.
type Runner interface {
	Run(ctx context.Context, repo string, args ...string) (string, error)
	RunInput(ctx context.Context, repo, input string, args ...string) (string, error)
}

// DefaultRunner returns the production git runner.
func DefaultRunner() Runner { return productionRunner{} }

// RunContext runs git in repo under ctx through the production runner.
func RunContext(ctx context.Context, repo string, args ...string) (string, error) {
	return DefaultRunner().Run(ctx, repo, args...)
}

// RunInputContext runs git in repo under ctx with input on stdin through the
// production runner.
func RunInputContext(ctx context.Context, repo, input string, args ...string) (string, error) {
	return DefaultRunner().RunInput(ctx, repo, input, args...)
}

type productionRunner struct{}

func (productionRunner) Run(ctx context.Context, repo string, args ...string) (string, error) {
	return runWithProc(ctx, repo, nil, args)
}

func (productionRunner) RunInput(ctx context.Context, repo, input string, args ...string) (string, error) {
	return runWithProc(ctx, repo, []byte(input), args)
}

func runWithProc(ctx context.Context, repo string, stdin []byte, args []string) (string, error) {
	fullArgs := append([]string{"git", "-C", repo}, args...)
	output, err := proc.Run(ctx, fullArgs, proc.Options{Dir: "", Env: nil, Stdin: stdin, Grace: 0})
	if err != nil {
		if commandErr, ok := errors.AsType[*proc.Error](err); ok {
			return "", &CommandError{Stderr: commandErr.Stderr, ExitCode: commandErr.ExitCode}
		}
		return "", err
	}
	return strings.TrimRight(output.Stdout, "\n"), nil
}

// CommitExistsContext reports whether object resolves to a commit.
func CommitExistsContext(ctx context.Context, runner Runner, repo, object string) bool {
	_, err := runner.Run(ctx, repo, "cat-file", "-e", object+"^{commit}")
	return err == nil
}

// FetchCommit fetches one commit by SHA from origin.
func FetchCommit(ctx context.Context, runner Runner, repo, object string) error {
	_, err := runner.Run(ctx, repo, "fetch", "--quiet", "origin", object)
	return err
}

// IsInsideWorkTree reports whether repo is inside a git work tree.
func IsInsideWorkTree(ctx context.Context, runner Runner, repo string) bool {
	output, err := runner.Run(ctx, repo, "rev-parse", "--is-inside-work-tree")
	return err == nil && strings.TrimSpace(output) == "true"
}

// Toplevel returns the checkout root for repo.
func Toplevel(ctx context.Context, runner Runner, repo string) (string, error) {
	return runner.Run(ctx, repo, "rev-parse", "--show-toplevel")
}

// DiffNames lists paths differing between two commits, relative to repo root.
func DiffNames(ctx context.Context, runner Runner, repo, from, to string) ([]string, error) {
	output, err := runner.Run(
		ctx,
		repo,
		"diff",
		"--no-relative",
		"--no-renames",
		"--no-ext-diff",
		"--name-only",
		from,
		to,
	)
	if err != nil {
		return nil, err
	}
	return nonEmptyLines(output), nil
}

// MergeTreeResult classifies a merge-tree invocation.
type MergeTreeResult struct {
	Tree     string
	Conflict bool
}

// MergeTree merges base with commit without renormalization and returns the
// resulting tree, or Conflict when the merge conflicts.
func MergeTree(ctx context.Context, runner Runner, repo, base, commit string) (MergeTreeResult, error) {
	output, err := runner.Run(ctx, repo, "-c", "merge.renormalize=false", "merge-tree", "--write-tree", base, commit)
	if err != nil {
		if commandErr, ok := errors.AsType[*CommandError](err); ok && commandErr.ExitCode == 1 {
			return MergeTreeResult{Tree: "", Conflict: true}, nil
		}
		return MergeTreeResult{}, err
	}
	first, _, _ := strings.Cut(output, "\n")
	return MergeTreeResult{Tree: strings.TrimSpace(first), Conflict: false}, nil
}

// CheckAttrMerge returns `git check-attr merge --stdin` output for paths.
func CheckAttrMerge(ctx context.Context, runner Runner, repo string, paths []string) (string, error) {
	input := strings.Join(paths, "\n")
	if input != "" {
		input += "\n"
	}
	return runner.RunInput(ctx, repo, input, "check-attr", "merge", "--stdin")
}

// ConfigGet returns a git config value and whether it was set. Exit status 1
// from `git config --get` means unset, not a failure.
func ConfigGet(ctx context.Context, runner Runner, repo, setting string) (string, bool, error) {
	value, err := runner.Run(ctx, repo, "config", "--get", setting)
	if err != nil {
		if commandErr, ok := errors.AsType[*CommandError](err); ok && commandErr.ExitCode == 1 {
			return "", false, nil
		}
		return "", false, err
	}
	return value, true, nil
}

// LastCommitTouching returns `git log -1 --format='%h %s'` for a literal
// top-level path, or an error when the path has no commit or is outside the
// checkout.
func LastCommitTouching(ctx context.Context, runner Runner, repo, path string) (string, error) {
	return runner.Run(ctx, repo, "log", "-1", "--format=%h %s", "--", ":(top,literal)"+path)
}

func nonEmptyLines(output string) []string {
	var lines []string
	for line := range strings.SplitSeq(output, "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}
