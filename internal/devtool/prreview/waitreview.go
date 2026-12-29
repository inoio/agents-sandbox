package prreview

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/poll"
)

const (
	waitConfirmHeadAttempts = 3
	waitHeadTimeAttempts    = 3
	waitReadFailedLimit     = 3

	waitGateUsageExit = 2

	waitOutcomePass         = 0
	waitOutcomeTimeout      = 1
	waitOutcomeHeadMoved    = 3
	waitOutcomeRateLimited  = 4
	waitOutcomeCannotFix    = 5
	waitOutcomeTooManyFiles = 6
	waitNoticeRateLimit     = "rate-limit"
	waitNoticeTooManyFiles  = "too-many-files"
	waitCodeRabbitLogin     = "coderabbitai[bot]"
	waitEmptyVerdictMessage = "the gate printed nothing"
)

var (
	waitReviewRequestPattern = regexp.MustCompile(`(?i)@coderabbitai (full )?review`)
	waitSummaryPattern       = regexp.MustCompile(`(?i)summarize by coderabbit\.ai`)
)

// WaitOptions controls one wait-for-review run.
type WaitOptions struct {
	PullRequest int
	HeadSHA     string
	Timeout     time.Duration
	Interval    time.Duration
}

// GateEvaluator evaluates the review gate and returns its exit status, writing
// the verdict to the given writers. Production wires Gate.
type GateEvaluator func(ctx context.Context, options GateOptions, deps Deps, stdout, stderr io.Writer) int

type waitReviewRun struct {
	ctx         context.Context
	options     WaitOptions
	gate        GateEvaluator
	deps        Deps
	stdout      io.Writer
	stderr      io.Writer
	deadline    poll.Deadline
	lastVerdict string
	headTime    string
}

// WaitReview waits, bounded, for a review at one head. It runs the gate
// in-process under the remaining deadline, captures and replays the gate's
// verdict, and returns the command's documented exit status.
func WaitReview(
	ctx context.Context,
	options WaitOptions,
	gate GateEvaluator,
	deps Deps,
	stdout, stderr io.Writer,
) int {
	if ctx == nil {
		ctx = context.Background()
	}
	deps = deps.withDefaults()
	if gate == nil {
		gate = Gate
	}
	run := &waitReviewRun{
		ctx:         ctx,
		options:     options,
		gate:        gate,
		deps:        deps,
		stdout:      stdout,
		stderr:      stderr,
		deadline:    poll.NewDeadline(deps.Clock, options.Timeout),
		lastVerdict: "",
		headTime:    "",
	}
	return run.wait()
}

func (w *waitReviewRun) wait() int {
	w.headTime = w.readHeadTime()
	readFailedPolls := 0
	for {
		if w.ctx.Err() != nil {
			return waitOutcomeTimeout
		}
		if exit, done := w.pollHeadMoved(); done {
			return exit
		}
		status, childErr := w.runGate()
		if w.ctx.Err() != nil {
			return waitOutcomeTimeout
		}
		if childErr != nil && status != gatePassExit && !waitReviewReportedAtHead(w.lastVerdict) {
			return w.reportTimeout()
		}
		var exit int
		var done bool
		readFailedPolls, exit, done = w.handleGateStatus(status, readFailedPolls)
		if done {
			return exit
		}
		notice, found := w.readNotice()
		if w.ctx.Err() != nil {
			return waitOutcomeTimeout
		}
		if found {
			return w.reportNotice(notice)
		}
		if w.deadline.Expired() {
			return w.reportTimeout()
		}
		if exit, done := w.sleepUntilNextPoll(); done {
			return exit
		}
	}
}

func (w *waitReviewRun) pollHeadMoved() (int, bool) {
	current, err := w.readHead()
	if err == nil && current != w.options.HeadSHA {
		return w.refuseMovedHead(current), true
	}
	return 0, false
}

func (w *waitReviewRun) handleGateStatus(status, readFailedPolls int) (int, int, bool) {
	if status == waitGateUsageExit {
		fmt.Fprintf(
			w.stdout,
			"wait-for-review: PR #%d: the gate exited 2 (a usage error); waiting cannot fix it:\n%s\n",
			w.options.PullRequest,
			w.lastVerdict,
		)
		return readFailedPolls, waitOutcomeCannotFix, true
	}
	if status == gatePassExit || waitReviewReportedAtHead(w.lastVerdict) {
		return w.handleReportedReview()
	}
	if strings.Contains(w.lastVerdict, "fail (review-read-failed)") {
		readFailedPolls++
	} else {
		readFailedPolls = 0
	}
	if readFailedPolls >= waitReadFailedLimit {
		fmt.Fprintf(
			w.stdout,
			"wait-for-review: PR #%d: the gate could not read the PR on %d consecutive polls; waiting cannot fix it:\n%s\n",
			w.options.PullRequest,
			readFailedPolls,
			w.lastVerdict,
		)
		return readFailedPolls, waitOutcomeCannotFix, true
	}
	return readFailedPolls, 0, false
}

func (w *waitReviewRun) handleReportedReview() (int, int, bool) {
	confirmed, movedTo := w.confirmHead()
	if w.ctx.Err() != nil {
		return 0, waitOutcomeTimeout, true
	}
	if movedTo != "" {
		return 0, w.refuseMovedHead(movedTo), true
	}
	if confirmed {
		fmt.Fprintln(w.stdout, w.lastVerdict)
		return 0, waitOutcomePass, true
	}
	fmt.Fprintf(
		w.stderr,
		"wait-for-review: PR #%d: the head could not be re-read after %d attempts; not reporting the review\n",
		w.options.PullRequest,
		waitConfirmHeadAttempts,
	)
	return 0, 0, false
}

func (w *waitReviewRun) sleepUntilNextPoll() (int, bool) {
	budget := w.deadline.ChildBudget()
	if w.options.Interval >= budget {
		_ = w.deps.Sleeper.Sleep(w.ctx, budget)
		if w.ctx.Err() != nil {
			return waitOutcomeTimeout, true
		}
		return w.reportTimeout(), true
	}
	if err := w.deps.Sleeper.Sleep(w.ctx, w.options.Interval); err != nil {
		return waitOutcomeTimeout, true
	}
	return 0, false
}

func (w *waitReviewRun) childContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(w.ctx, w.deadline.ChildBudget())
}

func (w *waitReviewRun) readHead() (string, error) {
	childCtx, cancel := w.childContext()
	defer cancel()
	return gh.PullRequestHead(childCtx, w.deps.GH, w.options.PullRequest)
}

func (w *waitReviewRun) readHeadTime() string {
	headTime := ""
	for attempt := 0; attempt < waitHeadTimeAttempts && headTime == ""; attempt++ {
		if w.ctx.Err() != nil {
			return ""
		}
		childCtx, cancel := w.childContext()
		output, err := w.deps.GH.Run(
			childCtx,
			"api",
			fmt.Sprintf("repos/{owner}/{repo}/commits/%s", w.options.HeadSHA),
		)
		cancel()
		if err != nil {
			continue
		}
		var response struct {
			Commit struct {
				Committer struct {
					Date string `json:"date"`
				} `json:"committer"`
			} `json:"commit"`
		}
		if decodeErr := json.Unmarshal([]byte(output), &response); decodeErr != nil {
			continue
		}
		headTime = response.Commit.Committer.Date
	}
	return headTime
}

func (w *waitReviewRun) runGate() (int, error) {
	var output strings.Builder
	childCtx, cancel := context.WithTimeout(w.ctx, w.deadline.ChildBudget())
	status := w.gate(
		childCtx,
		GateOptions{PullRequest: w.options.PullRequest, ExpectedHead: w.options.HeadSHA},
		w.deps,
		&output,
		&output,
	)
	childErr := childCtx.Err()
	cancel()
	w.lastVerdict = strings.TrimRight(output.String(), "\n")
	return status, childErr
}

func (w *waitReviewRun) confirmHead() (bool, string) {
	for range waitConfirmHeadAttempts {
		if w.ctx.Err() != nil {
			return false, ""
		}
		current, err := w.readHead()
		if err == nil {
			if current != w.options.HeadSHA {
				return false, current
			}
			return true, ""
		}
	}
	return false, ""
}

func waitReviewReportedAtHead(verdict string) bool {
	return strings.Contains(verdict, "fail (unresolved-threads)") ||
		strings.Contains(verdict, "fail (hosted-review-required)")
}

func (w *waitReviewRun) readNotice() (notice, bool) {
	commentsCtx, cancelComments := w.childContext()
	comments, commentsErr := gh.APIPaginatedSlurp[gh.IssueComment](
		commentsCtx,
		w.deps.GH,
		fmt.Sprintf("repos/{owner}/{repo}/issues/%d/comments", w.options.PullRequest),
	)
	cancelComments()
	if commentsErr != nil {
		return notice{}, false
	}
	timelineCtx, cancelTimeline := w.childContext()
	timeline, timelineErr := gh.APIPaginatedSlurp[gh.IssueEvent](
		timelineCtx,
		w.deps.GH,
		fmt.Sprintf("repos/{owner}/{repo}/issues/%d/timeline", w.options.PullRequest),
	)
	cancelTimeline()
	if timelineErr != nil {
		return notice{}, false
	}
	return selectWaitNotice(w.headTime, comments, timeline)
}

type notice struct {
	kind string
	body string
}

func selectWaitNotice(
	headTime string,
	comments []gh.IssueComment,
	timeline []gh.IssueEvent,
) (notice, bool) {
	since := waitNoticeAnchor(headTime, comments, timeline)
	if since == "" {
		return notice{}, false
	}
	return selectLatestNotice(comments, since)
}

func waitNoticeAnchor(
	headTime string,
	comments []gh.IssueComment,
	timeline []gh.IssueEvent,
) string {
	asked := ""
	for _, comment := range comments {
		if !waitReviewRequestPattern.MatchString(comment.Body) ||
			waitSummaryPattern.MatchString(comment.Body) {
			continue
		}
		asked = max(asked, comment.CreatedAt)
	}
	for _, event := range timeline {
		if event.Event != "labeled" || event.Label.Name != "review-ready" {
			continue
		}
		asked = max(asked, event.CreatedAt)
	}
	return max(headTime, asked)
}

func selectLatestNotice(comments []gh.IssueComment, since string) (notice, bool) {
	found := false
	var selected notice
	for _, comment := range comments {
		if comment.User.Login != waitCodeRabbitLogin {
			continue
		}
		updated := comment.UpdatedAt
		if updated == "" {
			updated = comment.CreatedAt
		}
		if updated < since {
			continue
		}
		kind := CodeRabbitNoticeKind(comment.Body)
		if kind == "" {
			continue
		}
		selected = notice{kind: kind, body: comment.Body}
		found = true
	}
	return selected, found
}

func (w *waitReviewRun) reportNotice(found notice) int {
	body := strings.TrimRight(found.body, "\n")
	switch found.kind {
	case waitNoticeTooManyFiles:
		fmt.Fprintf(
			w.stdout,
			"wait-for-review: PR #%d: CodeRabbit skipped the review because the PR has too many files; request Greptile or a delegated round instead:\n%s\n",
			w.options.PullRequest,
			body,
		)
		return waitOutcomeTooManyFiles
	case waitNoticeRateLimit:
		fmt.Fprintf(
			w.stdout,
			"wait-for-review: PR #%d: CodeRabbit is rate-limited; request Greptile or a delegated round instead:\n%s\n",
			w.options.PullRequest,
			body,
		)
		return waitOutcomeRateLimited
	default:
		return waitOutcomeTimeout
	}
}

func (w *waitReviewRun) reportTimeout() int {
	verdict := w.lastVerdict
	if verdict == "" {
		verdict = waitEmptyVerdictMessage
	}
	fmt.Fprintf(
		w.stdout,
		"wait-for-review: PR #%d: no confirmed review at %s after %ds; last verdict:\n%s\n",
		w.options.PullRequest,
		w.options.HeadSHA,
		int64(w.options.Timeout/time.Second),
		verdict,
	)
	return waitOutcomeTimeout
}

func (w *waitReviewRun) refuseMovedHead(current string) int {
	fmt.Fprintf(
		w.stdout,
		"wait-for-review: PR #%d: the head moved from %s to %s; a review of the old head is void, so wait on the new one\n",
		w.options.PullRequest,
		w.options.HeadSHA,
		current,
	)
	return waitOutcomeHeadMoved
}
