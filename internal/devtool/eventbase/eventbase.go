// Package eventbase resolves the base commit SHA for a GitHub event.
package eventbase

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/basefetch"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

// Options carries the GitHub event inputs for one base-SHA resolution.
type Options struct {
	Event              string
	SHA                string
	BaseRef            string
	PullRequestBaseRef string
	Before             string
	MergeGroupBaseSHA  string
}

// Run prints the event's base commit SHA and returns the process exit status.
// Input-decided undecidable cases exit 1; pull-request fetch and merge-base
// git failures forward captured stderr, keep the diagnostic, and propagate the
// git exit status.
func Run(
	ctx context.Context,
	runner basefetch.Runner,
	repo string,
	options Options,
	stdout, stderr io.Writer,
) int {
	switch options.Event {
	case "push":
		before := options.Before
		if before == "" || !commitExists(ctx, runner, repo, before) {
			fmt.Fprintf(
				stderr,
				"event-base: push without a resolvable 'before' commit (before='%s')\n",
				before,
			)
			return 1
		}
		_, _ = fmt.Fprintln(stdout, before)
		return 0
	case "pull_request":
		baseRef := options.PullRequestBaseRef
		if baseRef == "" {
			baseRef = options.BaseRef
		}
		if baseRef == "" {
			fmt.Fprintln(stderr, "event-base: pull_request without GITHUB_BASE_REF")
			return 1
		}
		if options.SHA == "" {
			fmt.Fprintln(stderr, "event-base: pull_request without GITHUB_SHA")
			return 1
		}
		trackingRef, err := basefetch.Fetch(ctx, runner, repo, "origin", baseRef)
		if err != nil {
			writeGitStderr(stderr, err)
			fmt.Fprintf(stderr, "event-base: pull_request: cannot fetch origin/%s\n", baseRef)
			return proc.ExitStatus(err)
		}
		output, err := runner.Run(ctx, repo, nil, "merge-base", trackingRef, options.SHA)
		if err != nil {
			writeGitStderr(stderr, err)
			fmt.Fprintf(
				stderr,
				"event-base: pull_request: no merge base for origin/%s and %s\n",
				baseRef,
				options.SHA,
			)
			return proc.ExitStatus(err)
		}
		mergeBase := strings.TrimSpace(output.Stdout)
		if mergeBase == "" {
			fmt.Fprintf(
				stderr,
				"event-base: pull_request: no merge base for origin/%s and %s\n",
				baseRef,
				options.SHA,
			)
			return 1
		}
		_, _ = fmt.Fprintln(stdout, mergeBase)
		return 0
	case "merge_group":
		baseSHA := options.MergeGroupBaseSHA
		if baseSHA == "" {
			fmt.Fprintln(stderr, "event-base: merge_group without GITHUB_MERGE_GROUP_BASE_SHA")
			return 1
		}
		_, _ = fmt.Fprintln(stdout, baseSHA)
		return 0
	default:
		fmt.Fprintf(stderr, "event-base: unsupported event '%s'\n", options.Event)
		return 1
	}
}

func commitExists(ctx context.Context, runner basefetch.Runner, repo, commit string) bool {
	_, err := runner.Run(ctx, repo, nil, "cat-file", "-e", commit+"^{commit}")
	return err == nil
}

func writeGitStderr(stderr io.Writer, err error) {
	if text := proc.Stderr(err); text != "" {
		_, _ = io.WriteString(stderr, text)
	}
}
