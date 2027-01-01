package coderabbit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

const (
	changedFileLimit   = 100
	requestCommentBody = "@coderabbitai review"
	reviewReadyLabel   = "review-ready"
)

var (
	errReadPullRequest  = errors.New("read pull request")
	errChangedFileCount = errors.New("changed-file count")
)

// RequestOptions are the resolved inputs for request-coderabbit.
type RequestOptions struct {
	PullRequest int
	Comment     bool
}

// Request requests a CodeRabbit review after checking the changed-file limit and
// hourly allowance, returning the command's documented exit status.
func Request(
	ctx context.Context,
	options RequestOptions,
	deps Deps,
	stdout, stderr io.Writer,
) int {
	deps = deps.withDefaults()
	if options.PullRequest <= 0 {
		fmt.Fprintf(stderr, "request-coderabbit: expected a pull request number: %d\n", options.PullRequest)
		return 2
	}
	pullRequest := strconv.Itoa(options.PullRequest)
	preflight, detail, err := readPullRequestPreflight(ctx, deps.GH, pullRequest)
	if err != nil {
		if errors.Is(err, errChangedFileCount) {
			fmt.Fprintf(stderr, "request-coderabbit: could not read the changed-file count of PR #%s\n", pullRequest)
		} else {
			fmt.Fprintf(
				stderr,
				"request-coderabbit: could not read PR #%s: %s\n",
				pullRequest,
				detailOrFallback(detail, err.Error()),
			)
		}
		return 1
	}
	if preflight.ChangedFiles > changedFileLimit {
		fmt.Fprintf(
			stderr,
			"request-coderabbit: PR #%s has %d changed files (CodeRabbit limit: %d); request Greptile with @greptileai or run a delegated round instead\n",
			pullRequest,
			preflight.ChangedFiles,
			changedFileLimit,
		)
		return 4
	}
	if preflight.Author.Login == "" {
		fmt.Fprintf(stderr, "request-coderabbit: could not read the author of PR #%s\n", pullRequest)
		return 1
	}
	if status := requireAllowanceSlot(ctx, deps, preflight.Author.Login, stdout, stderr); status != 0 {
		return status
	}
	if options.Comment || hasLabel(preflight.Labels, reviewReadyLabel) {
		output, postErr := gh.Combined(
			ctx,
			deps.GH,
			"pr",
			"comment",
			pullRequest,
			"--body",
			requestCommentBody,
		)
		if postErr != nil {
			fmt.Fprintf(
				stderr,
				"request-coderabbit: could not comment on PR #%s: %s\n",
				pullRequest,
				failureDetail(output, postErr),
			)
			return 1
		}
		fmt.Fprintf(
			stdout,
			"request-coderabbit: PR #%s: requested a CodeRabbit review with a comment\n",
			pullRequest,
		)
		return 0
	}
	output, postErr := gh.Combined(
		ctx,
		deps.GH,
		"pr",
		"edit",
		pullRequest,
		"--add-label",
		reviewReadyLabel,
	)
	if postErr != nil {
		fmt.Fprintf(
			stderr,
			"request-coderabbit: could not add the review-ready label to PR #%s: %s\n",
			pullRequest,
			failureDetail(output, postErr),
		)
		return 1
	}
	fmt.Fprintf(
		stdout,
		"request-coderabbit: PR #%s: requested a CodeRabbit review with the review-ready label\n",
		pullRequest,
	)
	return 0
}

func requireAllowanceSlot(ctx context.Context, deps Deps, author string, stdout, stderr io.Writer) int {
	var allowanceStdout, allowanceStderr bytes.Buffer
	result, status := allowanceForLogin(ctx, deps, author, &allowanceStdout, &allowanceStderr)
	switch status {
	case 0:
		return 0
	case 3:
		fmt.Fprintln(stdout, result.Line)
		return 3
	default:
		combined := strings.TrimRight(allowanceStdout.String()+allowanceStderr.String(), "\n")
		fmt.Fprintf(stderr, "request-coderabbit: allowance check failed: %s\n", combined)
		return 1
	}
}

type pullRequestPreflight struct {
	ChangedFiles int
	Labels       []gh.Label
	Author       gh.User
}

func readPullRequestPreflight(
	ctx context.Context,
	runner gh.Runner,
	pullRequest string,
) (pullRequestPreflight, string, error) {
	combined, err := gh.Combined(
		ctx,
		runner,
		"pr",
		"view",
		pullRequest,
		"--json",
		"changedFiles,labels,author",
	)
	if err != nil {
		return pullRequestPreflight{}, combined, errReadPullRequest
	}
	var payload struct {
		ChangedFiles json.RawMessage `json:"changedFiles"`
		Labels       []gh.Label      `json:"labels"`
		Author       gh.User         `json:"author"`
	}
	if err := json.Unmarshal([]byte(combined), &payload); err != nil {
		return pullRequestPreflight{}, combined, errReadPullRequest
	}
	changedFiles := 0
	if len(payload.ChangedFiles) > 0 {
		if err := json.Unmarshal(payload.ChangedFiles, &changedFiles); err != nil {
			return pullRequestPreflight{}, "", errChangedFileCount
		}
	}
	return pullRequestPreflight{
		ChangedFiles: changedFiles,
		Labels:       payload.Labels,
		Author:       payload.Author,
	}, "", nil
}

func hasLabel(labels []gh.Label, name string) bool {
	for _, label := range labels {
		if label.Name == name {
			return true
		}
	}
	return false
}

func failureDetail(combined string, err error) string {
	if detail := strings.TrimSpace(combined); detail != "" {
		return detail
	}
	if detail := strings.TrimSpace(proc.Stderr(err)); detail != "" {
		return detail
	}
	return err.Error()
}

func detailOrFallback(detail, fallback string) string {
	trimmed := strings.TrimSpace(detail)
	if trimmed == "" {
		return fallback
	}
	return trimmed
}
