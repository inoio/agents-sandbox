package cleanup

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/git"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

// Execute confirms and applies plan's removals, then renders the text or JSON
// result and returns the command's exit status.
func Execute(
	ctx context.Context,
	plan Plan,
	options Options,
	deps Deps,
	stdin io.Reader,
	stdout, stderr io.Writer,
) int {
	if ctx == nil {
		ctx = context.Background()
	}
	deps = deps.withDefaults()
	if stdin == nil {
		stdin = strings.NewReader("")
	}
	worktrees := removedEntries(plan.Worktrees)
	local := removedEntries(plan.Local)
	remote := removedEntries(plan.Remote)
	isJSON := options.Format == "json"

	if !isJSON {
		if !writeOutput(stdout, stderr, []byte(renderPlan(plan))) {
			return 1
		}
	}

	if status, ok := confirmRemovals(
		ctx, worktrees, local, remote, options, deps, stdin, stdout, stderr, isJSON,
	); !ok {
		return status
	}

	result := removalResult{
		Worktrees: nil,
		Local:     nil,
		Remote:    nil,
		Failures:  0,
	}
	if options.DryRun {
		result.Worktrees = worktrees
		result.Local = local
		result.Remote = remote
	} else {
		applyRemovals(ctx, worktrees, local, remote, deps, &result, stderr)
		if ctx.Err() != nil {
			return 1
		}
	}

	var wroteOutput bool
	if isJSON {
		output := renderJSONReport(plan, options, result)
		wroteOutput = writeOutput(stdout, stderr, output)
	} else {
		wroteOutput = writeOutput(
			stdout, stderr, []byte(renderTextReport(plan, options, result)),
		)
	}
	if result.Failures > 0 {
		fmt.Fprintf(stderr, "%d action(s) failed\n", result.Failures)
		return 1
	}
	if !wroteOutput {
		return 1
	}
	return 0
}

func writeOutput(stdout, stderr io.Writer, output []byte) bool {
	if _, err := stdout.Write(output); err != nil {
		fmt.Fprintf(stderr, "error: could not write output: %v\n", err)
		return false
	}
	return true
}

func confirmRemovals(
	ctx context.Context,
	worktrees, local, remote []Entry,
	options Options,
	deps Deps,
	stdin io.Reader,
	stdout, stderr io.Writer,
	isJSON bool,
) (int, bool) {
	if options.DryRun || options.AssumeYes || len(worktrees)+len(local)+len(remote) == 0 {
		return 0, true
	}
	if !deps.IsTerminal() {
		fmt.Fprintln(
			stderr,
			"error: refusing to delete without a terminal; re-run with --yes to confirm",
		)
		return 1, false
	}
	promptWriter := stdout
	if isJSON {
		promptWriter = stderr
	}
	prompt := fmt.Sprintf(
		"About to remove %d worktree(s), delete %d local and %d origin branch(es). Continue? [y/N] ",
		len(worktrees),
		len(local),
		len(remote),
	)
	if !writeOutput(promptWriter, stderr, []byte(prompt)) {
		return 1, false
	}
	type replyResult struct {
		text string
		err  error
	}
	replyChannel := make(chan replyResult, 1)
	go func() {
		text, err := bufio.NewReader(stdin).ReadString('\n')
		replyChannel <- replyResult{text: text, err: err}
	}()
	select {
	case result := <-replyChannel:
		if result.err != nil {
			return 1, false
		}
		reply := strings.Trim(result.text, " \t\n")
		if !strings.EqualFold(reply, "y") && !strings.EqualFold(reply, "yes") {
			fmt.Fprintln(stderr, "error: aborted")
			return 1, false
		}
		return 0, true
	case <-ctx.Done():
		return 1, false
	}
}

func applyRemovals(
	ctx context.Context,
	worktrees, local, remote []Entry,
	deps Deps,
	result *removalResult,
	stderr io.Writer,
) {
	for _, entry := range worktrees {
		if ctx.Err() != nil {
			return
		}
		args := []string{"worktree", "remove"}
		if entry.Force {
			args = append(args, "--force")
		}
		args = append(args, entry.Path)
		if !runRemoval(
			ctx, deps, stderr, result, args,
			"error: could not remove worktree "+entry.Path, false,
		) {
			continue
		}
		result.Worktrees = append(result.Worktrees, entry)
	}
	for _, entry := range local {
		if ctx.Err() != nil {
			return
		}
		if refreshed, ok := removeLocalBranch(ctx, deps, stderr, result, entry); ok {
			result.Local = append(result.Local, refreshed)
		}
	}
	for _, entry := range remote {
		if ctx.Err() != nil {
			return
		}
		args := []string{
			"push",
			"--quiet",
			"origin",
			"--delete",
			"--force-with-lease=refs/heads/" + entry.Branch + ":" + entry.SHA,
			entry.Branch,
		}
		if !runRemoval(
			ctx, deps, stderr, result, args,
			"error: could not delete origin/"+entry.Branch, true,
		) {
			continue
		}
		result.Remote = append(result.Remote, entry)
	}
}

func removeLocalBranch(
	ctx context.Context,
	deps Deps,
	stderr io.Writer,
	result *removalResult,
	entry Entry,
) (Entry, bool) {
	refreshed := entry
	if output, err := deps.Git.Run(
		ctx, ".", "rev-parse", "--short", entry.Branch,
	); err != nil {
		if ctx.Err() != nil {
			return Entry{}, false
		}
	} else if shortSHA := strings.TrimSpace(output); shortSHA != "" {
		refreshed.ShortSHA = shortSHA
	}
	if !runRemoval(
		ctx, deps, stderr, result, []string{"branch", "-D", entry.Branch},
		"error: could not delete local branch "+entry.Branch, false,
	) {
		return Entry{}, false
	}
	return refreshed, true
}

func runRemoval(
	ctx context.Context,
	deps Deps,
	stderr io.Writer,
	result *removalResult,
	args []string,
	failureMessage string,
	interactive bool,
) bool {
	var err error
	if interactive {
		_, err = git.RunInteractive(ctx, deps.Git, ".", args...)
	} else {
		_, err = deps.Git.Run(ctx, ".", args...)
	}
	if err != nil {
		if ctx.Err() != nil {
			return false
		}
		writeFailureStderr(stderr, err)
		fmt.Fprintln(stderr, failureMessage)
		result.Failures++
		return false
	}
	return true
}

func writeFailureStderr(stderr io.Writer, err error) {
	if text := proc.Stderr(err); text != "" {
		fmt.Fprint(stderr, text)
	}
}
