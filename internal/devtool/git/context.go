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

// InteractiveRunner is implemented by a Runner that can let a child read
// credentials from the caller's terminal.
type InteractiveRunner interface {
	RunInteractive(ctx context.Context, repo string, args ...string) (string, error)
}

// RunInteractive runs git with terminal access when the runner supports it,
// falling back to Run for runners that do not.
func RunInteractive(ctx context.Context, runner Runner, repo string, args ...string) (string, error) {
	if interactive, ok := runner.(InteractiveRunner); ok {
		return interactive.RunInteractive(ctx, repo, args...)
	}
	return runner.Run(ctx, repo, args...)
}

// DefaultRunner returns the production git runner.
func DefaultRunner() Runner { return productionRunner{} }

var procRun = proc.Run

type productionRunner struct{}

func (productionRunner) Run(ctx context.Context, repo string, args ...string) (string, error) {
	return runWithProc(ctx, repo, nil, args, false)
}

func (productionRunner) RunInput(ctx context.Context, repo, input string, args ...string) (string, error) {
	return runWithProc(ctx, repo, []byte(input), args, false)
}

func (productionRunner) RunInteractive(ctx context.Context, repo string, args ...string) (string, error) {
	return runWithProc(ctx, repo, nil, args, true)
}

func runWithProc(
	ctx context.Context,
	repo string,
	stdin []byte,
	args []string,
	interactive bool,
) (string, error) {
	fullArgs := append([]string{"git", "-C", repo}, args...)
	output, err := procRun(ctx, fullArgs, proc.Options{
		Dir:         "",
		Env:         nil,
		Stdin:       stdin,
		Grace:       0,
		Interactive: interactive,
	})
	if err != nil {
		if procErr, ok := errors.AsType[*proc.Error](err); ok {
			procErr.Name = "git"
		}
		return "", err
	}
	return strings.TrimRight(output.Stdout, "\n"), nil
}

// IsRepositoryContext reports whether repo is inside a git work tree.
func IsRepositoryContext(ctx context.Context, runner Runner, repo string) bool {
	_, err := runner.Run(ctx, repo, "rev-parse", "--git-dir")
	return err == nil
}

// HeadExistsContext reports whether the repository at repo has a resolvable HEAD.
func HeadExistsContext(ctx context.Context, runner Runner, repo string) bool {
	_, err := runner.Run(ctx, repo, "rev-parse", "--verify", "--quiet", "HEAD")
	return err == nil
}

// LogHashesContext returns the non-merge commit hashes in a git revision
// range, in reverse chronological order as git emits them.
func LogHashesContext(ctx context.Context, runner Runner, repo, revision string) ([]string, error) {
	output, err := runner.Run(ctx, repo, "log", "--no-merges", "--reverse", "--format=%H", revision)
	if err != nil {
		return nil, err
	}
	return nonEmptyLines(output), nil
}

// PatchIDsContext returns the set of stable patch-ids in the commits reachable
// from revision, excluding merges.
func PatchIDsContext(ctx context.Context, runner Runner, repo, revision string) (map[string]struct{}, error) {
	patches, err := runner.Run(ctx, repo, "log", "-p", "--no-merges", revision)
	if err != nil {
		return nil, err
	}
	output, err := runner.RunInput(ctx, repo, patches, "patch-id", "--stable")
	if err != nil {
		return nil, err
	}
	ids := make(map[string]struct{})
	for line := range strings.SplitSeq(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		ids[fields[0]] = struct{}{}
	}
	return ids, nil
}

// PatchIDContext returns the stable patch-id of object, or an empty string
// when the object changes nothing.
func PatchIDContext(ctx context.Context, runner Runner, repo, object string) (string, error) {
	patch, err := runner.Run(ctx, repo, "show", object)
	if err != nil {
		return "", err
	}
	output, err := runner.RunInput(ctx, repo, patch, "patch-id", "--stable")
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 {
			return fields[0], nil
		}
	}
	return "", nil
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
		if ctxErr := ctx.Err(); ctxErr != nil {
			return MergeTreeResult{}, ctxErr
		}
		if procErr, ok := errors.AsType[*proc.Error](err); ok && procErr.ExitCode == 1 {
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
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", false, ctxErr
		}
		if procErr, ok := errors.AsType[*proc.Error](err); ok &&
			!proc.Signaled(err) &&
			procErr.ExitCode == 1 &&
			strings.TrimSpace(procErr.Stderr) == "" {
			return "", false, nil
		}
		return "", false, err
	}
	return value, true, nil
}

// LastCommitTouching returns `git log -1 --format='%h %s'` for a literal
// top-level path. It returns an empty string when the path has no commit and
// an error when the git command fails.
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
