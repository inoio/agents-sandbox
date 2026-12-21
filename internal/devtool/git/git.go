package git

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"strings"
)

// IsRepository reports whether repo is inside a git work tree.
func IsRepository(repo string) bool {
	cmd := exec.CommandContext(context.Background(), "git", "-C", repo, "rev-parse", "--git-dir")
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	return cmd.Run() == nil
}

// HeadExists reports whether the repository at repo has a resolvable HEAD.
func HeadExists(repo string) bool {
	cmd := exec.CommandContext(context.Background(), "git", "-C", repo, "rev-parse", "--verify", "--quiet", "HEAD")
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	return cmd.Run() == nil
}

// MergeBase returns the merge base of base and HEAD.
func MergeBase(repo, base string) (string, error) {
	return Run(repo, "merge-base", base, "HEAD")
}

// Run executes git in repo and returns its stdout without trailing newlines.
func Run(repo string, args ...string) (string, error) {
	fullArgs := append([]string{"-C", repo}, args...)
	cmd := exec.CommandContext(context.Background(), "git", fullArgs...)
	output, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(output), "\n"), nil
}

// ExitStatus maps a command error to the process exit status it should carry.
func ExitStatus(err error) int {
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		status := exitErr.ExitCode()
		if status >= 0 {
			return status
		}
	}
	return 1
}
