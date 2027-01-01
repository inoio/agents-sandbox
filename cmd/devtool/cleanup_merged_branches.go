package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/inoio/agents-sandbox/internal/devtool/cleanup"
)

const (
	cleanupDryRunFlag  = "--dry-run"
	cleanupFormatJSON  = "json"
	cleanupFormatText  = "text"
	cleanupColorAuto   = "auto"
	cleanupColorAlways = "always"
	cleanupColorNever  = "never"
)

const cleanupMergedBranchesUsage = `Usage:
  devtool cleanup-merged-branches [options]

Options:
  -n, --dry-run            Print the plan and change nothing. Skips the remote
                           refresh too, so remote-tracking refs stay untouched.
  -f, --force              Remove worktrees that have uncommitted/untracked changes.
  -y, --yes                Skip the interactive confirmation. Required when stdin
                           or stdout is not a terminal, or the run aborts.
  --older-than <dur>       Only act on entries whose tip is at least this old
                           (default 0 = no age filter). Suffixes: s m h d w.
  --stale <dur>            Age at/after which a remaining entry is stale (default 14d).
  --fresh <dur>            Window for keeping a just-created worktree with no commits
                           of its own (default 30m; 0 disables just this check). A
                           worktree at the local default branch or newer is always kept.
  --local-only             Do not delete origin branches.
  --remote-only            Do not touch worktrees or local branches.
  --exclude <glob>         Keep matching branches/worktrees (repeatable).
  --no-gh                  Do not use the GitHub CLI to detect merged PRs.
  --no-fetch               Do not run ` + "`git fetch --prune origin`" + ` first.
  --color <when>           auto (default), always, never. Also honours NO_COLOR.
  --format <kind>          text (default) or json.
  -q, --quiet              Print only the destructive-action plan and the summary;
                           omit the remaining inventory.
  --configure              Set fetch.prune=true in this repo and exit.
  -h, --help               Show this help.
`

const cleanupMergedBranchesHelp = `devtool cleanup-merged-branches - prune merged branches and their worktrees, then report what is left.

` + cleanupMergedBranchesUsage + `
Exit status: 0 on success (or after --configure); 1 on a runtime error; 2 on a
usage error; git and gh failures propagate their stderr and exit status.
`

func runCleanupMergedBranches(
	ctx context.Context,
	args []string,
	stdout, stderr io.Writer,
	getenv func(string) string,
) int {
	options, status, done := parseCleanupMergedBranchesArgs(args, stdout, stderr)
	if done {
		return status
	}
	if options.Configure {
		return runCleanupConfigure(ctx, options, stdout, stderr)
	}
	deps := cleanupDefaultDeps()
	options.Color = resolveCleanupColor(
		options.Color,
		options.Format,
		cleanupStdoutIsTerminal(),
		getenv("NO_COLOR") != "",
	)
	plan, status, ok := cleanupBuildPlan(ctx, options, deps, stdout, stderr)
	if !ok {
		return status
	}
	return cleanupExecute(ctx, plan, options, deps, os.Stdin, stdout, stderr)
}

func parseCleanupMergedBranchesArgs(
	args []string,
	stdout, stderr io.Writer,
) (cleanup.Options, int, bool) {
	options := cleanup.Options{
		DryRun:     false,
		Force:      false,
		AssumeYes:  false,
		LocalOnly:  false,
		RemoteOnly: false,
		NoGH:       false,
		NoFetch:    false,
		Quiet:      false,
		Configure:  false,
		OlderThan:  0,
		StaleAfter: 14 * 24 * time.Hour,
		FreshAfter: 30 * time.Minute,
		Excludes:   nil,
		Color:      cleanupColorAuto,
		Format:     cleanupFormatText,
	}
	for index := 0; index < len(args); {
		argument := args[index]
		if argument == helpShort || argument == helpLong {
			fmt.Fprint(stdout, cleanupMergedBranchesHelp)
			return options, 0, true
		}
		if matched, status := applyCleanupValueOption(
			args, &index, argument, &options, stderr,
		); matched {
			if status != 0 {
				return options, status, true
			}
			index++
			continue
		}
		if !applyCleanupBoolOption(argument, &options) {
			fmt.Fprintf(stderr, "error: unknown argument: %s\n\n", argument)
			fmt.Fprint(stderr, cleanupMergedBranchesUsage)
			return options, 2, true
		}
		index++
	}
	switch options.Color {
	case cleanupColorAuto, cleanupColorAlways, cleanupColorNever:
	default:
		fmt.Fprintf(stderr, "error: invalid --color value: %s\n", options.Color)
		return options, 2, true
	}
	switch options.Format {
	case cleanupFormatText, cleanupFormatJSON:
	default:
		fmt.Fprintf(stderr, "error: invalid --format value: %s\n", options.Format)
		return options, 2, true
	}
	return options, 0, false
}

func applyCleanupBoolOption(argument string, options *cleanup.Options) bool {
	switch argument {
	case "-n", cleanupDryRunFlag:
		options.DryRun = true
	case "-f", "--force":
		options.Force = true
	case "-y", "--yes":
		options.AssumeYes = true
	case "-q", "--quiet":
		options.Quiet = true
	case "--local-only":
		options.LocalOnly = true
	case "--remote-only":
		options.RemoteOnly = true
	case "--no-gh":
		options.NoGH = true
	case "--no-fetch":
		options.NoFetch = true
	case "--configure":
		options.Configure = true
	default:
		return false
	}
	return true
}

func applyCleanupValueOption(
	args []string,
	index *int,
	argument string,
	options *cleanup.Options,
	stderr io.Writer,
) (bool, int) {
	switch {
	case cleanupOptionMatches(argument, "--older-than"):
		return true, setCleanupDurationOption(
			args, index, argument, "--older-than", &options.OlderThan, stderr,
		)
	case cleanupOptionMatches(argument, "--stale"):
		return true, setCleanupDurationOption(
			args, index, argument, "--stale", &options.StaleAfter, stderr,
		)
	case cleanupOptionMatches(argument, "--fresh"):
		return true, setCleanupDurationOption(
			args, index, argument, "--fresh", &options.FreshAfter, stderr,
		)
	case cleanupOptionMatches(argument, "--exclude"):
		value, ok := cleanupOptionValue(args, index, argument, "--exclude")
		if !ok {
			fmt.Fprintln(stderr, "error: option --exclude requires a value")
			return true, 2
		}
		options.Excludes = append(options.Excludes, value)
		return true, 0
	case cleanupOptionMatches(argument, "--color"):
		value, ok := cleanupOptionValue(args, index, argument, "--color")
		if !ok {
			fmt.Fprintln(stderr, "error: option --color requires a value")
			return true, 2
		}
		options.Color = value
		return true, 0
	case cleanupOptionMatches(argument, "--format"):
		value, ok := cleanupOptionValue(args, index, argument, "--format")
		if !ok {
			fmt.Fprintln(stderr, "error: option --format requires a value")
			return true, 2
		}
		options.Format = value
		return true, 0
	default:
		return false, 0
	}
}

func setCleanupDurationOption(
	args []string,
	index *int,
	argument, option string,
	target *time.Duration,
	stderr io.Writer,
) int {
	value, ok := cleanupOptionValue(args, index, argument, option)
	if !ok {
		fmt.Fprintf(stderr, "error: option %s requires a value\n", option)
		return 2
	}
	duration, valid := parseCleanupDuration(value)
	if !valid {
		fmt.Fprintf(stderr, "error: invalid %s value: %s\n", option, value)
		return 2
	}
	*target = duration
	return 0
}

func cleanupOptionMatches(argument, option string) bool {
	return argument == option || strings.HasPrefix(argument, option+"=")
}

func cleanupOptionValue(args []string, index *int, argument, option string) (string, bool) {
	if value, found := strings.CutPrefix(argument, option+"="); found {
		return value, true
	}
	next := *index + 1
	if next >= len(args) {
		return "", false
	}
	*index = next
	return args[next], true
}

func parseCleanupDuration(value string) (time.Duration, bool) {
	if value == "" {
		return 0, false
	}
	digits := value
	unit := int64(86400)
	last := value[len(value)-1]
	if last < '0' || last > '9' {
		digits = value[:len(value)-1]
		switch last {
		case 's':
			unit = 1
		case 'm':
			unit = 60
		case 'h':
			unit = 3600
		case 'd':
			unit = 86400
		case 'w':
			unit = 7 * 86400
		default:
			return 0, false
		}
	}
	if digits == "" {
		return 0, false
	}
	for position := range len(digits) {
		if digits[position] < '0' || digits[position] > '9' {
			return 0, false
		}
	}
	number, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return 0, false
	}
	const maxSeconds = int64(1<<63-1) / int64(time.Second)
	if number > maxSeconds/unit {
		return 0, false
	}
	return time.Duration(number*unit) * time.Second, true
}

func defaultCleanupStdoutIsTerminal() bool {
	return term.IsTerminal(int(os.Stdout.Fd()))
}

func resolveCleanupColor(colorWhen, format string, stdoutIsTerminal, noColor bool) string {
	if format == cleanupFormatJSON {
		return cleanupColorNever
	}
	switch colorWhen {
	case cleanupColorAlways:
		return cleanupColorAlways
	case cleanupColorNever:
		return cleanupColorNever
	default:
		if stdoutIsTerminal && !noColor {
			return cleanupColorAlways
		}
		return cleanupColorNever
	}
}

func runCleanupConfigure(
	ctx context.Context,
	options cleanup.Options,
	stdout, stderr io.Writer,
) int {
	deps := cleanupDefaultDeps()
	if _, err := deps.Git.Run(ctx, ".", "rev-parse", "--git-dir"); err != nil {
		fmt.Fprintln(stderr, "error: not inside a git repository")
		return 1
	}
	if options.DryRun {
		return writeCleanupConfigureLine(stdout, stderr, "would set fetch.prune=true")
	}
	if _, err := deps.Git.Run(ctx, ".", "config", "fetch.prune", "true"); err != nil {
		writeGitStderr(stderr, err)
		return gitExitStatus(err)
	}
	return writeCleanupConfigureLine(stdout, stderr, "set fetch.prune=true")
}

func writeCleanupConfigureLine(stdout, stderr io.Writer, line string) int {
	if _, err := fmt.Fprintln(stdout, line); err != nil {
		fmt.Fprintf(stderr, "error: could not write output: %v\n", err)
		return 1
	}
	return 0
}
