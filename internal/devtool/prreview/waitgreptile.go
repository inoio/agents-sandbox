package prreview

import (
	"context"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/poll"
)

const (
	greptileAuthorLogin  = "greptile-apps[bot]"
	waitGreptileExitOK   = 0
	waitGreptileExitFail = 1
	waitGreptileExitUse  = 2
)

var greptileWaitSHAPattern = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)

// writeTemporaryGreptileBody is a filesystem seam: writing the temporary record
// body fails only on a full disk or a vanished file, which a test filesystem
// cannot produce.
var writeTemporaryGreptileBody = writeGreptileBody

// WaitGreptileOptions controls one wait-for-greptile run.
type WaitGreptileOptions struct {
	PullRequest  int
	HeadSHA      string
	Timeout      time.Duration
	PollInterval time.Duration
	BodyFile     string
	Record       bool
}

// RecordEvaluator posts a review record. Production wires Record.
type RecordEvaluator func(
	ctx context.Context,
	options RecordOptions,
	deps Deps,
	stdout, stderr io.Writer,
) int

// WaitGreptile waits for Greptile's in-place summary comment at one head,
// prints its score and adoption body, optionally writes the body to a file,
// and records it in-process when --record is set. It returns the command's
// documented exit status.
func WaitGreptile(
	ctx context.Context,
	options WaitGreptileOptions,
	record RecordEvaluator,
	deps Deps,
	stdout, stderr io.Writer,
) int {
	if code, message := validateWaitGreptileOptions(options); code != 0 {
		fmt.Fprintf(stderr, "wait-for-greptile: %s\n", message)
		return code
	}
	if ctx == nil {
		ctx = context.Background()
	}
	deps = deps.withDefaults()
	if record == nil {
		record = Record
	}
	sha := strings.ToLower(options.HeadSHA)
	summary, status := waitGreptileSummary(ctx, options, sha, deps, stderr)
	if status != 0 {
		return status
	}
	score, body := greptileAdoptionBody(summary, sha)
	fmt.Fprintf(
		stderr,
		"wait-for-greptile: PR #%d: Greptile summary for %s (confidence %s)\n",
		options.PullRequest,
		sha,
		score,
	)
	fmt.Fprintln(stdout, body)
	if options.BodyFile != "" {
		if err := writeGreptileBody(options.BodyFile, body); err != nil {
			fmt.Fprintf(stderr, "wait-for-greptile: could not write body file %s\n", options.BodyFile)
			return waitGreptileExitFail
		}
	}
	if !options.Record {
		return waitGreptileExitOK
	}
	return recordGreptile(ctx, options, sha, body, record, deps, stdout, stderr)
}

func waitGreptileSummary(
	ctx context.Context,
	options WaitGreptileOptions,
	sha string,
	deps Deps,
	stderr io.Writer,
) (string, int) {
	deadline := poll.NewDeadline(deps.Clock, options.Timeout)
	for {
		if ctx.Err() != nil {
			return "", waitGreptileExitFail
		}
		comments, err := gh.APIPaginatedSlurp[gh.IssueComment](
			ctx,
			deps.GH,
			fmt.Sprintf("repos/{owner}/{repo}/issues/%d/comments", options.PullRequest),
		)
		if ctx.Err() != nil {
			return "", waitGreptileExitFail
		}
		if err == nil {
			if summary := selectGreptileSummary(comments, sha); summary != "" {
				return summary, waitGreptileExitOK
			}
		} else {
			fmt.Fprintf(
				stderr,
				"wait-for-greptile: could not read the issue comments on PR #%d; retrying\n",
				options.PullRequest,
			)
		}
		remaining := deadline.Remaining()
		if remaining <= 0 {
			fmt.Fprintf(
				stderr,
				"wait-for-greptile: PR #%d: timed out after %ds: no Greptile summary for %s\n",
				options.PullRequest,
				int64(options.Timeout/time.Second),
				sha,
			)
			return "", waitGreptileExitFail
		}
		if sleepErr := deps.Sleeper.Sleep(ctx, min(options.PollInterval, remaining)); sleepErr != nil {
			return "", waitGreptileExitFail
		}
	}
}

func validateWaitGreptileOptions(options WaitGreptileOptions) (int, string) {
	if options.PullRequest <= 0 {
		return waitGreptileExitUse, fmt.Sprintf("expected a pull request number: %d", options.PullRequest)
	}
	if !greptileWaitSHAPattern.MatchString(options.HeadSHA) {
		return waitGreptileExitUse, "expected a 40-character commit sha: " + options.HeadSHA
	}
	if options.Timeout < 0 {
		return waitGreptileExitUse, "expected a timeout in whole seconds"
	}
	if options.PollInterval <= 0 {
		return waitGreptileExitUse, "expected a positive poll interval in seconds"
	}
	return 0, ""
}

func selectGreptileSummary(comments []gh.IssueComment, sha string) string {
	found := false
	selected := ""
	selectedAt := ""
	for _, comment := range comments {
		if comment.User.Login != greptileAuthorLogin || !GreptileSummaryFor(comment.Body, sha) {
			continue
		}
		at := comment.UpdatedAt
		if at == "" {
			at = comment.CreatedAt
		}
		if !found || at >= selectedAt {
			selected = comment.Body
			selectedAt = at
			found = true
		}
	}
	if !found {
		return ""
	}
	return strings.TrimRight(selected, "\n")
}

func writeGreptileBody(path, body string) error {
	return os.WriteFile(path, []byte(body+"\n"), 0o600)
}

func recordGreptile(
	ctx context.Context,
	options WaitGreptileOptions,
	sha, body string,
	record RecordEvaluator,
	deps Deps,
	stdout, stderr io.Writer,
) int {
	recordBody := options.BodyFile
	cleanup := func() {}
	if recordBody == "" {
		file, err := os.CreateTemp("", "wait-for-greptile.")
		if err != nil {
			fmt.Fprintln(stderr, "wait-for-greptile: could not create a temporary body file")
			return waitGreptileExitFail
		}
		recordBody = file.Name()
		_ = file.Close()
		cleanup = func() { _ = os.Remove(recordBody) }
		if writeErr := writeTemporaryGreptileBody(recordBody, body); writeErr != nil {
			_ = os.Remove(recordBody)
			fmt.Fprintf(stderr, "wait-for-greptile: could not write body file %s\n", recordBody)
			return waitGreptileExitFail
		}
	}
	defer cleanup()
	var output strings.Builder
	status := record(
		ctx,
		RecordOptions{PullRequest: options.PullRequest, Source: "greptile", SHA: sha, BodyFile: recordBody},
		deps,
		&output,
		&output,
	)
	trimmed := strings.TrimRight(output.String(), "\n")
	if status != 0 {
		fmt.Fprintf(stderr, "wait-for-greptile: could not record the Greptile review: %s\n", trimmed)
		return waitGreptileExitFail
	}
	fmt.Fprintln(stdout, trimmed)
	return waitGreptileExitOK
}
