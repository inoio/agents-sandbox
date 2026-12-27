package prreview

import (
	"context"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
)

var recordSHAPattern = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)

// RecordOptions are the resolved inputs for pr-review-record.
type RecordOptions struct {
	PullRequest int
	Source      string
	SHA         string
	BodyFile    string
}

// Record posts a review record at the current head, returning the script's
// exit status.
func Record(ctx context.Context, options RecordOptions, deps Deps, stdout, stderr io.Writer) int {
	deps = deps.withDefaults()
	sha, code := validateRecordOptions(options, stderr)
	if code != 0 {
		return code
	}
	head, err := gh.PullRequestHead(ctx, deps.GH, options.PullRequest)
	if err != nil {
		writeGHStderr(stderr, err)
		fmt.Fprintf(stderr, "pr-review-record: could not read the head of PR #%d\n", options.PullRequest)
		return 1
	}
	head = strings.TrimRight(head, "\r\n")
	if head != sha {
		fmt.Fprintf(
			stderr,
			"pr-review-record: PR #%d is at head %s, not %s; refusing to record a review for another commit\n",
			options.PullRequest,
			head,
			sha,
		)
		return 1
	}
	login, err := gh.AccountLogin(ctx, deps.GH)
	if err != nil {
		writeGHStderr(stderr, err)
		fmt.Fprintln(stderr, "pr-review-record: could not read the account running this script")
		return 1
	}
	login = strings.TrimRight(login, "\r\n")
	reviews, err := gh.Reviews(ctx, deps.GH, options.PullRequest)
	if err != nil {
		fmt.Fprintf(
			stderr,
			"pr-review-record: could not read the reviews on PR #%d: %s\n",
			options.PullRequest,
			firstLineError(err),
		)
		return 1
	}
	if pending, found := pendingReviewID(reviews, login); found {
		fmt.Fprintf(
			stderr,
			"pr-review-record: PR #%d has a PENDING review by %s (id %d); submit it before posting a record:\n",
			options.PullRequest,
			login,
			pending,
		)
		fmt.Fprintf(
			stderr,
			"  gh api --method POST repos/{owner}/{repo}/pulls/%d/reviews/%d/events -f event=COMMENT\n",
			options.PullRequest,
			pending,
		)
		return 1
	}
	body, err := readRecordBodyFile(options.BodyFile)
	if err != nil {
		fmt.Fprintf(stderr, "pr-review-record: could not read the body file: %v\n", err)
		return 1
	}
	bodyPath, cleanup, err := writeRecordBody(options.Source, sha, body)
	if err != nil {
		fmt.Fprintf(stderr, "pr-review-record: could not create a temporary body file: %v\n", err)
		return 1
	}
	defer cleanup()
	if _, err := deps.GH.Run(
		ctx,
		"pr",
		"review",
		strconv.Itoa(options.PullRequest),
		"--comment",
		"--body-file",
		bodyPath,
	); err != nil {
		writeGHStderr(stderr, err)
		fmt.Fprintf(stderr, "pr-review-record: could not post the record to PR #%d\n", options.PullRequest)
		return 1
	}
	fmt.Fprintf(
		stdout,
		"pr-review-record: PR #%d: posted %s record at %s\n",
		options.PullRequest,
		options.Source,
		sha,
	)
	return 0
}

func validateRecordOptions(options RecordOptions, stderr io.Writer) (string, int) {
	if options.PullRequest <= 0 {
		fmt.Fprintf(stderr, "pr-review-record: expected a pull request number: %d\n", options.PullRequest)
		return "", 2
	}
	if options.Source != "delegated" && options.Source != "greptile" {
		fmt.Fprintf(stderr, "pr-review-record: expected a source of delegated or greptile: %s\n", options.Source)
		return "", 2
	}
	if !recordSHAPattern.MatchString(options.SHA) {
		fmt.Fprintf(stderr, "pr-review-record: expected a 40-character commit sha: %s\n", options.SHA)
		return "", 2
	}
	info, err := os.Stat(options.BodyFile)
	if err != nil || !info.Mode().IsRegular() {
		fmt.Fprintf(stderr, "pr-review-record: body file does not exist: %s\n", options.BodyFile)
		return "", 2
	}
	if info.Size() == 0 {
		fmt.Fprintf(stderr, "pr-review-record: body file is empty: %s\n", options.BodyFile)
		return "", 2
	}
	return strings.ToLower(options.SHA), 0
}

func pendingReviewID(reviews []gh.Review, login string) (int64, bool) {
	for _, review := range reviews {
		if review.Login() == login && review.State == reviewStatePending {
			return review.ID, true
		}
	}
	return 0, false
}

var (
	readRecordBodyFile = os.ReadFile
	createRecordTemp   = os.CreateTemp
	closeRecordFile    = func(file *os.File) error { return file.Close() }
)

func writeRecordBody(source, sha string, body []byte) (string, func(), error) {
	file, err := createRecordTemp("", "pr-review-record-body.")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.Remove(file.Name()) }
	fail := func(err error) (string, func(), error) {
		_ = file.Close()
		cleanup()
		return "", nil, err
	}
	content := fmt.Sprintf("<!-- review-record source=%s sha=%s -->\n", source, sha) + string(body)
	if _, err := file.WriteString(content); err != nil {
		return fail(err)
	}
	if err := closeRecordFile(file); err != nil {
		cleanup()
		return "", nil, err
	}
	return file.Name(), cleanup, nil
}
