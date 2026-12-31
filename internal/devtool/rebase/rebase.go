package rebase

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/git"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

// Options configures a rebase status report.
type Options struct {
	Repo string
}

// Run prints a summary of the rebase state in options.Repo and returns the
// process exit status. Repository probe failures return 2; later git failures
// propagate captured stderr and the git exit status.
func Run(
	ctx context.Context,
	runner git.Runner,
	options Options,
	stdout, stderr io.Writer,
) int {
	repo := options.Repo
	if _, err := runner.Run(ctx, repo, "rev-parse", "--git-dir"); err != nil {
		fmt.Fprintf(stderr, "rebase-status: not a git repository: %s\n", repo)
		return 2
	}

	fmt.Fprintf(stdout, "rebase status: %s\n", repo)

	rebaseMerge, err := runner.Run(
		ctx, repo, "rev-parse", "--path-format=absolute", "--git-path", "rebase-merge",
	)
	if err != nil {
		return writeGitFailure(stderr, err)
	}
	rebaseApply, err := runner.Run(
		ctx, repo, "rev-parse", "--path-format=absolute", "--git-path", "rebase-apply",
	)
	if err != nil {
		return writeGitFailure(stderr, err)
	}

	writeStateLine(ctx, runner, repo, activeStateDirectory(rebaseMerge, rebaseApply), stdout)

	unmergedOutput, err := runner.Run(ctx, repo, "diff", "--name-only", "--diff-filter=U")
	if err != nil {
		return writeGitFailure(stderr, err)
	}
	unmerged := nonEmptyLines(unmergedOutput)
	fmt.Fprintf(stdout, "  unmerged paths: %d\n", len(unmerged))
	for _, path := range unmerged {
		fmt.Fprintf(stdout, "    %s\n", path)
	}

	markers := scanConflictMarkers(ctx, os.DirFS(repo))
	if ctxErr := ctx.Err(); ctxErr != nil {
		fmt.Fprintf(stderr, "rebase-status: %v\n", ctxErr)
		return 1
	}
	fmt.Fprintf(stdout, "  files with conflict markers: %d\n", len(markers))
	for _, path := range markers {
		fmt.Fprintf(stdout, "    %s\n", path)
	}

	statusOutput, err := runner.Run(ctx, repo, "status", "--short")
	if err != nil {
		return writeGitFailure(stderr, err)
	}
	staged, untracked := countWorkingTree(statusOutput)
	fmt.Fprintf(stdout, "  working tree: %d staged, %d untracked\n", staged, untracked)
	return 0
}

func writeGitFailure(stderr io.Writer, err error) int {
	if text := proc.Stderr(err); text != "" {
		fmt.Fprint(stderr, text)
	}
	return proc.ExitStatus(err)
}

func activeStateDirectory(rebaseMerge, rebaseApply string) string {
	if isDirectory(rebaseMerge) {
		return rebaseMerge
	}
	if isDirectory(rebaseApply) {
		return rebaseApply
	}
	return ""
}

func writeStateLine(
	ctx context.Context,
	runner git.Runner,
	repo, stateDir string,
	stdout io.Writer,
) {
	if stateDir == "" {
		fmt.Fprintln(stdout, "  state: no rebase in progress")
		return
	}
	step := storedOrDefault(stateDir, "msgnum")
	total := storedOrDefault(stateDir, "end")
	onto := "?"
	if storedOnto, ok := readStored(stateDir, "onto"); ok {
		if short, err := runner.Run(ctx, repo, "rev-parse", "--short", storedOnto); err == nil {
			onto = short
		}
	}
	headName, _ := readStored(stateDir, "head-name")
	fmt.Fprintf(stdout, "  state: rebase in progress (step %s/%s), onto %s", step, total, onto)
	if headName != "" {
		fmt.Fprintf(stdout, "  (%s)", headName)
	}
	fmt.Fprintln(stdout)
}

func isDirectory(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func readStored(dir, name string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return "", false
	}
	return strings.TrimRight(string(data), "\n"), true
}

func storedOrDefault(dir, name string) string {
	value, ok := readStored(dir, name)
	if !ok {
		return "?"
	}
	return value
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

func countWorkingTree(statusOutput string) (int, int) {
	staged, untracked := 0, 0
	for line := range strings.SplitSeq(statusOutput, "\n") {
		if line == "" {
			continue
		}
		if strings.ContainsRune("MADRC", rune(line[0])) {
			staged++
		}
		if strings.HasPrefix(line, "??") {
			untracked++
		}
	}
	return staged, untracked
}
