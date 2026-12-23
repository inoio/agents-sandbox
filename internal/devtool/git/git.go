package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

// CommandError is the error a failed git invocation returns, carrying the
// stderr it wrote and its process exit status.
type CommandError struct {
	Stderr   string
	ExitCode int
}

// Error returns the captured stderr, or a generic message when git failed
// without writing any.
func (e *CommandError) Error() string {
	if message := strings.TrimSpace(e.Stderr); message != "" {
		return message
	}
	return fmt.Sprintf("git exited with status %d", e.ExitCode)
}

type processCommand interface {
	Run() error
}

var (
	runCommand      = defaultRunCommand
	runInputCommand = defaultRunInputCommand
	newExecCommand  = defaultNewExecCommand
)

func defaultNewExecCommand(name string, args []string, stdout, stderr io.Writer) processCommand {
	command := exec.CommandContext(context.Background(), name, args...)
	command.Stdout = stdout
	command.Stderr = stderr
	return command
}

func defaultRunCommand(repo string, args ...string) (string, error) {
	fullArgs := append([]string{"-C", repo}, args...)
	var stdout, stderr bytes.Buffer
	if err := newExecCommand("git", fullArgs, &stdout, &stderr).Run(); err != nil {
		return "", &CommandError{Stderr: stderr.String(), ExitCode: commandExitCode(err)}
	}
	return stdout.String(), nil
}

func defaultRunInputCommand(repo, input string, args ...string) (string, error) {
	fullArgs := append([]string{"-C", repo}, args...)
	var stdout, stderr bytes.Buffer
	command := exec.CommandContext(context.Background(), "git", fullArgs...)
	command.Stdin = strings.NewReader(input)
	command.Stdout = &stdout
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		return "", &CommandError{Stderr: stderr.String(), ExitCode: commandExitCode(err)}
	}
	return stdout.String(), nil
}

func commandExitCode(err error) int {
	exitErr, ok := errors.AsType[*exec.ExitError](err)
	if !ok {
		return 1
	}
	return max(exitErr.ExitCode(), 1)
}

// IsRepository reports whether repo is inside a git work tree.
func IsRepository(repo string) bool {
	_, err := runCommand(repo, "rev-parse", "--git-dir")
	return err == nil
}

// HeadExists reports whether the repository at repo has a resolvable HEAD.
func HeadExists(repo string) bool {
	_, err := runCommand(repo, "rev-parse", "--verify", "--quiet", "HEAD")
	return err == nil
}

// MergeBase returns the merge base of base and HEAD.
func MergeBase(repo, base string) (string, error) {
	return Run(repo, "merge-base", base, "HEAD")
}

// Run executes git in repo and returns its stdout without trailing newlines.
func Run(repo string, args ...string) (string, error) {
	output, err := runCommand(repo, args...)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(output, "\n"), nil
}

// PatchIDs returns the set of stable patch-ids in the commits reachable from
// revision, excluding merges.
func PatchIDs(repo, revision string) (map[string]struct{}, error) {
	patches, err := runCommand(repo, "log", "-p", "--no-merges", revision)
	if err != nil {
		return nil, err
	}
	output, err := runInputCommand(repo, patches, "patch-id", "--stable")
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

// PatchID returns the stable patch-id of object, or an empty string when the
// object changes nothing.
func PatchID(repo, object string) (string, error) {
	patch, err := runCommand(repo, "show", object)
	if err != nil {
		return "", err
	}
	output, err := runInputCommand(repo, patch, "patch-id", "--stable")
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

// LogHashes returns the non-merge commit hashes in a git revision range, in
// reverse chronological order as git emits them.
func LogHashes(repo, revision string) ([]string, error) {
	output, err := Run(repo, "log", "--no-merges", "--reverse", "--format=%H", revision)
	if err != nil {
		return nil, err
	}
	var hashes []string
	for line := range strings.SplitSeq(output, "\n") {
		if line != "" {
			hashes = append(hashes, line)
		}
	}
	return hashes, nil
}

// CommitExists reports whether object resolves to a commit in repo.
func CommitExists(repo, object string) bool {
	_, err := runCommand(repo, "cat-file", "-e", object+"^{commit}")
	return err == nil
}

// Stderr returns the stderr a failed git invocation wrote.
func Stderr(err error) string {
	if commandErr, ok := errors.AsType[*CommandError](err); ok {
		return commandErr.Stderr
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return string(exitErr.Stderr)
	}
	return ""
}

// ExitStatus maps a command error to the process exit status it should carry.
func ExitStatus(err error) int {
	if commandErr, ok := errors.AsType[*CommandError](err); ok {
		return max(commandErr.ExitCode, 1)
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return max(exitErr.ExitCode(), 1)
	}
	return 1
}
