package coderabbit

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/poll"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
	"github.com/inoio/agents-sandbox/internal/devtool/prreview"
)

const sweepLandingQuery = `query($owner:String!,$name:String!,$n:Int!){repository(owner:$owner,name:$name){pullRequest(number:$n){state isInMergeQueue autoMergeRequest(includeStack:true){enabledAt} stackEntry{position} stack{entries(first:100){nodes{position pullRequest{isInMergeQueue}}}}}}}`

const (
	sweepOpenLimit          = 1000
	sweepInflightSeconds    = int64(3600)
	sweepMaxChangedFiles    = 100
	sweepReviewChurnLabel   = "review-churn"
	sweepApprovedState      = "APPROVED"
	sweepCodeRabbitLogin    = "coderabbitai[bot]"
	sweepNothingNoCandidate = "nothing: no PR needs a CodeRabbit review"
	sweepContinuousInterval = 5 * time.Minute
)

var (
	sweepBotAuthorPattern  = regexp.MustCompile(`^(app/)?(dependabot|github-actions)(\[bot\])?$`)
	sweepSpentUntilPattern = regexp.MustCompile(`.*spent until ([^ ]*).*`)
)

// RequestReviewOptions controls one request-coderabbit-review pass.
type RequestReviewOptions struct {
	Continuous   bool
	Once         bool
	DryRun       bool
	List         bool
	SettleWindow time.Duration
}

type sweepPullRequest struct {
	Number       int        `json:"number"`
	IsDraft      bool       `json:"isDraft"`
	HeadRefOid   string     `json:"headRefOid"`
	HeadRefName  string     `json:"headRefName"`
	BaseRefName  string     `json:"baseRefName"`
	Author       gh.User    `json:"author"`
	Labels       []gh.Label `json:"labels"`
	ChangedFiles int        `json:"changedFiles"`
}

type sweepCandidate struct {
	number           int
	head             string
	base             string
	ready            bool
	commentTrigger   bool
	changedFiles     int
	depth            int
	lastReviewedHead string
	headEpoch        int64
	score            sweepScore
}

type sweepCheck struct {
	Typename string  `json:"__typename"`
	Name     *string `json:"name"`
	Context  *string `json:"context"`
	Status   string  `json:"status"`
	State    string  `json:"state"`
}

type sweepRun struct {
	ctx           context.Context
	options       RequestReviewOptions
	deps          Deps
	stdout        io.Writer
	stderr        io.Writer
	login         string
	now           int64
	settleSeconds int64
	candidates    []sweepCandidate
	eligible      []sweepCandidate
}

// RequestReview runs one request-coderabbit-review pass: wait for a free
// allowance slot, select at most one eligible open pull request, and trigger
// its review. It returns the command's documented exit status.
func RequestReview(
	ctx context.Context,
	options RequestReviewOptions,
	deps Deps,
	stdout, stderr io.Writer,
) int {
	if ctx == nil {
		ctx = context.Background()
	}
	deps = deps.withDefaults()
	if options.SettleWindow < 0 {
		fmt.Fprintf(
			stderr,
			"%s settle window must not be negative: %s\n",
			timestamp(deps),
			options.SettleWindow,
		)
		return 2
	}
	//exhaustruct:ignore // now is populated from the clock after the allowance wait
	run := &sweepRun{
		ctx:           ctx,
		options:       options,
		deps:          deps,
		stdout:        stdout,
		stderr:        stderr,
		login:         "",
		settleSeconds: int64(options.SettleWindow / time.Second),
		candidates:    nil,
		eligible:      nil,
	}
	return run.run()
}

func (r *sweepRun) run() int {
	for {
		code := r.runPass()
		if !r.options.Continuous || code != 0 {
			return code
		}
		if err := r.deps.Sleeper.Sleep(r.ctx, sweepContinuousInterval); err != nil {
			return 1
		}
	}
}

func (r *sweepRun) runPass() int {
	r.eligible = r.eligible[:0]
	if code := r.readAccount(); code != 0 {
		return code
	}
	if !r.options.List {
		if free, code := r.waitForAllowance(); !free {
			return code
		}
	}
	if code := r.discoverCandidates(); code != 0 {
		return code
	}
	r.now = r.deps.Clock.Now().Unix()
	for index := range r.candidates {
		if r.ctx.Err() != nil {
			return 1
		}
		if eligible, code := r.evaluateCandidate(&r.candidates[index]); code != 0 {
			return code
		} else if eligible {
			r.eligible = append(r.eligible, r.candidates[index])
		}
	}
	if len(r.eligible) == 0 {
		r.message(sweepNothingNoCandidate)
		return 0
	}
	r.sortEligible()
	if r.options.List {
		for _, candidate := range r.eligible {
			breakdown := fmt.Sprintf(
				" (score %d: %s)",
				candidate.score.total(),
				candidate.score.breakdown(),
			)
			if candidate.commentTrigger {
				r.messagef("PR #%d: would comment @coderabbitai review%s", candidate.number, breakdown)
			} else {
				r.messagef("PR #%d: would label review-ready%s", candidate.number, breakdown)
			}
		}
		return 0
	}
	return r.triggerSelected(r.eligible[0])
}

func timestamp(deps Deps) string {
	clock := deps.Clock
	if clock == nil {
		clock = poll.Real{}
	}
	return clock.Now().Format("15:04:05")
}

func (r *sweepRun) message(text string) {
	fmt.Fprintf(r.stdout, "%s %s\n", timestamp(r.deps), text)
}

func (r *sweepRun) messagef(format string, args ...any) {
	r.message(fmt.Sprintf(format, args...))
}

func (r *sweepRun) readAccount() int {
	login, err := gh.AccountLogin(r.ctx, r.deps.GH)
	if err != nil {
		return r.fail("could not read gh account: " + firstLine(commandErrorText(err)))
	}
	login = strings.TrimRight(login, "\r\n")
	if login == "" {
		return r.fail("gh account login is empty")
	}
	r.login = login
	return 0
}

type sweepAllowanceOutcome int

const (
	sweepAllowanceFree sweepAllowanceOutcome = iota
	sweepAllowanceWait
	sweepAllowanceStop
)

func (r *sweepRun) waitForAllowance() (bool, int) {
	for {
		if r.ctx.Err() != nil {
			return false, 1
		}
		outcome, code := r.checkAllowance()
		if code != 0 {
			return false, code
		}
		switch outcome {
		case sweepAllowanceFree:
			return true, 0
		case sweepAllowanceStop:
			return false, 0
		case sweepAllowanceWait:
		}
	}
}

func (r *sweepRun) checkAllowance() (sweepAllowanceOutcome, int) {
	var allowanceOut, allowanceErr strings.Builder
	_, status := Allowance(r.ctx, r.deps, &allowanceOut, &allowanceErr)
	if r.ctx.Err() != nil {
		return sweepAllowanceWait, 1
	}
	switch status {
	case 0:
		// gomutants:disable-next-line RETURN_ZERO reason="sweepAllowanceFree is the zero value of sweepAllowanceOutcome"
		return sweepAllowanceFree, 0
	case 3:
		return r.spentAllowance(allowanceOut.String())
	default:
		return sweepAllowanceWait, r.fail(firstLine(allowanceErr.String()))
	}
}

func (r *sweepRun) spentAllowance(output string) (sweepAllowanceOutcome, int) {
	spentLine := firstLine(output)
	if r.options.Once || r.options.DryRun {
		r.messagef("nothing: %s", spentLine)
		return sweepAllowanceStop, 0
	}
	untilText, ok := parseSpentUntilText(spentLine)
	if !ok {
		return sweepAllowanceWait, r.fail("could not parse CodeRabbit allowance reset time: " + spentLine)
	}
	until, err := time.Parse(time.RFC3339, untilText)
	if err != nil {
		return sweepAllowanceWait, r.fail("could not parse CodeRabbit allowance reset time: " + err.Error())
	}
	untilEpoch := until.Unix()
	now := r.deps.Clock.Now().Unix()
	if untilEpoch > now {
		r.messagef("waiting until %s for CodeRabbit allowance", untilText)
		if sleepErr := r.deps.Sleeper.Sleep(
			r.ctx,
			time.Duration(untilEpoch-now)*time.Second,
		); sleepErr != nil {
			return sweepAllowanceWait, 1
		}
	}
	return sweepAllowanceWait, 0
}

func parseSpentUntilText(line string) (string, bool) {
	match := sweepSpentUntilPattern.FindStringSubmatch(line)
	if match == nil || match[1] == "" {
		return "", false
	}
	return match[1], true
}

func (r *sweepRun) discoverCandidates() int {
	output, err := r.deps.GH.Run(
		r.ctx,
		"pr", "list", "--state", "open", "--limit", strconv.Itoa(sweepOpenLimit),
		"--json", "number,isDraft,headRefOid,headRefName,baseRefName,author,labels,changedFiles",
	)
	if err != nil {
		return r.fail("could not list open PRs: " + firstLine(commandErrorText(err)))
	}
	var pullRequests []sweepPullRequest
	if decodeErr := json.Unmarshal([]byte(output), &pullRequests); decodeErr != nil {
		return r.fail("could not parse open PR list: " + decodeErr.Error())
	}
	if len(pullRequests) >= sweepOpenLimit {
		return r.fail("open PRs reach the 1000-row limit")
	}
	openHeadBranches := make(map[string]struct{}, len(pullRequests))
	openBases := make(map[string]string, len(pullRequests))
	for _, pullRequest := range pullRequests {
		if pullRequest.HeadRefName != "" {
			openHeadBranches[pullRequest.HeadRefName] = struct{}{}
			openBases[pullRequest.HeadRefName] = pullRequest.BaseRefName
		}
	}
	r.candidates = r.candidates[:0]
	for _, pullRequest := range pullRequests {
		if !r.isCandidate(pullRequest, openHeadBranches) {
			continue
		}
		ready := hasLabel(pullRequest.Labels, reviewReadyLabel)
		//exhaustruct:ignore // unset preference fields keep their zero values
		r.candidates = append(r.candidates, sweepCandidate{
			number:         pullRequest.Number,
			head:           pullRequest.HeadRefOid,
			base:           pullRequest.BaseRefName,
			ready:          ready,
			commentTrigger: ready,
			changedFiles:   pullRequest.ChangedFiles,
			depth:          stackDepth(pullRequest.BaseRefName, openBases),
		})
	}
	return 0
}

func sweepBaseAllowsLabel(base string) bool {
	return base == "main" || strings.HasPrefix(base, "release/")
}

func (r *sweepRun) isCandidate(pullRequest sweepPullRequest, openHeadBranches map[string]struct{}) bool {
	if pullRequest.IsDraft {
		return false
	}
	author := pullRequest.Author.Login
	if author != r.login || sweepBotAuthorPattern.MatchString(author) {
		return false
	}
	if !sweepBaseAllowsLabel(pullRequest.BaseRefName) {
		if _, isStackMember := openHeadBranches[pullRequest.BaseRefName]; !isStackMember {
			return false
		}
	}
	if hasLabel(pullRequest.Labels, sweepReviewChurnLabel) {
		return false
	}
	return pullRequest.ChangedFiles <= sweepMaxChangedFiles
}

func (r *sweepRun) evaluateCandidate(candidate *sweepCandidate) (bool, int) {
	landing, code := r.readLandingState(*candidate)
	if code != 0 {
		return false, code
	}
	if landing {
		return false, 0
	}
	headEpoch, code := r.readHeadCommitTime(*candidate)
	if code != 0 {
		return false, code
	}
	if r.now-headEpoch < r.settleSeconds {
		return false, 0
	}
	candidate.headEpoch = headEpoch
	reviews, code := r.readReviews(*candidate)
	if code != 0 {
		return false, code
	}
	if reviewedAtHead(reviews, candidate.head) {
		return false, 0
	}
	comments, code := r.readComments(*candidate)
	if code != 0 {
		return false, code
	}
	if summarizedAtHead(comments, candidate.head) {
		return false, 0
	}
	pending, code := r.readPendingCheck(*candidate)
	if code != 0 {
		return false, code
	}
	if pending {
		return false, 0
	}
	events, code := r.readEvents(*candidate)
	if code != 0 {
		return false, code
	}
	timeline, timelineRead := r.readTimeline(*candidate)
	lastReviewedHead, reviewedEpoch := latestReviewedHead(reviews, comments, timeline)
	candidate.lastReviewedHead = lastReviewedHead
	baseChanged := !timelineRead ||
		baseChangedSince(events, reviewedEpoch) ||
		baseChangedSince(timeline, reviewedEpoch)
	recent, code := r.hasRecentTrigger(*candidate, headEpoch, comments, events)
	if code != 0 {
		// gomutants:disable-next-line RETURN_TRUE reason="the run loop returns on code != 0 without reading the eligible flag"
		return false, code
	}
	if recent {
		return false, 0
	}
	hasCode, functional, code := r.classification(candidate)
	if code != 0 {
		return false, code
	}
	if !hasCode {
		return false, 0
	}
	r.fillPreference(candidate, functional, baseChanged)
	return true, 0
}

type sweepLandingPullRequest struct {
	State            string                 `json:"state"`
	IsInMergeQueue   bool                   `json:"isInMergeQueue"`
	AutoMergeRequest *sweepAutoMergeRequest `json:"autoMergeRequest"`
	StackEntry       *sweepStackEntry       `json:"stackEntry"`
	Stack            *sweepPullRequestStack `json:"stack"`
}

type sweepAutoMergeRequest struct {
	EnabledAt string `json:"enabledAt"`
}

type sweepStackEntry struct {
	Position int `json:"position"`
}

type sweepPullRequestStack struct {
	Entries struct {
		Nodes []sweepStackEntryNode `json:"nodes"`
	} `json:"entries"`
}

type sweepStackEntryNode struct {
	Position    int                    `json:"position"`
	PullRequest *sweepStackPullRequest `json:"pullRequest"`
}

type sweepStackPullRequest struct {
	IsInMergeQueue bool `json:"isInMergeQueue"`
}

func (r *sweepRun) readLandingState(candidate sweepCandidate) (bool, int) {
	var response struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
		Data struct {
			Repository struct {
				PullRequest *sweepLandingPullRequest `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := gh.GraphQLJSON(
		r.ctx,
		r.deps.GH,
		&response,
		sweepLandingQuery,
		gh.TypedVar("owner", "{owner}"),
		gh.TypedVar("name", "{repo}"),
		gh.TypedVar("n", strconv.Itoa(candidate.number)),
	); err != nil {
		return false, r.fail(fmt.Sprintf(
			"could not read landing state of PR #%d: %s",
			candidate.number,
			firstLine(commandErrorText(err)),
		))
	}
	if len(response.Errors) > 0 {
		return false, r.fail(fmt.Sprintf(
			"could not read landing state of PR #%d: %s",
			candidate.number,
			firstLine(response.Errors[0].Message),
		))
	}
	pull := response.Data.Repository.PullRequest
	if pull == nil {
		return false, r.fail(fmt.Sprintf(
			"could not read landing state of PR #%d: missing pullRequest",
			candidate.number,
		))
	}
	return pull.landing(), 0
}

func (pull sweepLandingPullRequest) landing() bool {
	if pull.State != "OPEN" || pull.IsInMergeQueue || pull.AutoMergeRequest != nil {
		return true
	}
	return pull.stackQueuedCovering()
}

// stackQueuedCovering reports whether a queued member at or above this pull
// request in its native stack will land it. Merging a stacked pull request
// includes it and every open pull request below it.
func (pull sweepLandingPullRequest) stackQueuedCovering() bool {
	if pull.StackEntry == nil || pull.StackEntry.Position <= 0 || pull.Stack == nil {
		return false
	}
	for _, member := range pull.Stack.Entries.Nodes {
		if member.PullRequest != nil &&
			member.PullRequest.IsInMergeQueue &&
			member.Position >= pull.StackEntry.Position {
			return true
		}
	}
	return false
}

func (r *sweepRun) readHeadCommitTime(candidate sweepCandidate) (int64, int) {
	output, err := r.deps.GH.Run(
		r.ctx,
		"api",
		fmt.Sprintf("repos/{owner}/{repo}/commits/%s", candidate.head),
	)
	if err != nil {
		return 0, r.fail(fmt.Sprintf(
			"could not read PR #%d head commit %s: %s",
			candidate.number,
			candidate.head,
			firstLine(commandErrorText(err)),
		))
	}
	var payload struct {
		Commit struct {
			Committer struct {
				Date string `json:"date"`
			} `json:"committer"`
		} `json:"commit"`
	}
	if decodeErr := json.Unmarshal([]byte(output), &payload); decodeErr != nil {
		// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="callers check code != 0 before using the epoch, so the returned epoch is irrelevant"
		return 0, r.fail(fmt.Sprintf(
			"could not parse PR #%d head commit %s: %s",
			candidate.number,
			candidate.head,
			decodeErr.Error(),
		))
	}
	date := payload.Commit.Committer.Date
	if date == "" {
		// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="callers check code != 0 before using the epoch, so the returned epoch is irrelevant"
		return 0, r.fail(fmt.Sprintf(
			"PR #%d head commit %s has no timestamp",
			candidate.number,
			candidate.head,
		))
	}
	parsed, err := time.Parse(time.RFC3339, date)
	if err != nil {
		// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="callers check code != 0 before using the epoch, so the returned epoch is irrelevant"
		return 0, r.fail(fmt.Sprintf(
			"could not parse PR #%d head commit %s: %s",
			candidate.number,
			candidate.head,
			err.Error(),
		))
	}
	return parsed.Unix(), 0
}

func (r *sweepRun) readReviews(candidate sweepCandidate) ([]gh.Review, int) {
	reviews, err := gh.APIPaginatedRaw[gh.Review](
		r.ctx,
		r.deps.GH,
		fmt.Sprintf("repos/{owner}/{repo}/pulls/%d/reviews", candidate.number),
	)
	if err != nil {
		return nil, r.fail(fmt.Sprintf(
			"could not read PR #%d reviews: %s",
			candidate.number,
			firstLine(commandErrorText(err)),
		))
	}
	return reviews, 0
}

func reviewedAtHead(reviews []gh.Review, head string) bool {
	for _, review := range reviews {
		if review.User.Login != sweepCodeRabbitLogin || review.CommitID != head {
			continue
		}
		if strings.TrimSpace(review.Body) != "" || review.State == sweepApprovedState {
			return true
		}
	}
	return false
}

func (r *sweepRun) readComments(candidate sweepCandidate) ([]gh.IssueComment, int) {
	comments, err := gh.APIPaginatedRaw[gh.IssueComment](
		r.ctx,
		r.deps.GH,
		fmt.Sprintf("repos/{owner}/{repo}/issues/%d/comments", candidate.number),
	)
	if err != nil {
		return nil, r.fail(fmt.Sprintf(
			"could not read PR #%d comments: %s",
			candidate.number,
			firstLine(commandErrorText(err)),
		))
	}
	return comments, 0
}

func summarizedAtHead(comments []gh.IssueComment, head string) bool {
	for _, comment := range comments {
		if comment.User.Login == sweepCodeRabbitLogin &&
			prreview.CodeRabbitSummaryCommit(comment.Body) == head {
			return true
		}
	}
	return false
}

func (r *sweepRun) readPendingCheck(candidate sweepCandidate) (bool, int) {
	output, err := r.deps.GH.Run(
		r.ctx,
		"pr",
		"view",
		strconv.Itoa(candidate.number),
		"--json",
		"statusCheckRollup",
	)
	if err != nil {
		return false, r.fail(fmt.Sprintf(
			"could not read PR #%d checks: %s",
			candidate.number,
			firstLine(commandErrorText(err)),
		))
	}
	var payload struct {
		StatusCheckRollup []sweepCheck `json:"statusCheckRollup"`
	}
	if decodeErr := json.Unmarshal([]byte(output), &payload); decodeErr != nil {
		// gomutants:disable-next-line RETURN_TRUE reason="the caller returns on code != 0 without reading the pending flag"
		return false, r.fail(fmt.Sprintf(
			"could not parse PR #%d checks: %s",
			candidate.number,
			decodeErr.Error(),
		))
	}
	for _, check := range payload.StatusCheckRollup {
		if sweepCheckName(check) != "CodeRabbit" {
			continue
		}
		switch check.Typename {
		case "CheckRun":
			if check.Status != "COMPLETED" {
				return true, 0
			}
		case "StatusContext":
			if check.State == "PENDING" || check.State == "EXPECTED" {
				return true, 0
			}
		}
	}
	return false, 0
}

func (r *sweepRun) readEvents(candidate sweepCandidate) ([]gh.IssueEvent, int) {
	events, err := gh.APIPaginatedRaw[gh.IssueEvent](
		r.ctx,
		r.deps.GH,
		fmt.Sprintf("repos/{owner}/{repo}/issues/%d/events", candidate.number),
	)
	if err != nil {
		return nil, r.fail(fmt.Sprintf(
			"could not read PR #%d events: %s",
			candidate.number,
			firstLine(commandErrorText(err)),
		))
	}
	return events, 0
}

func (r *sweepRun) readTimeline(candidate sweepCandidate) ([]gh.IssueEvent, bool) {
	timeline, err := gh.APIPaginatedRaw[gh.IssueEvent](
		r.ctx,
		r.deps.GH,
		fmt.Sprintf("repos/{owner}/{repo}/issues/%d/timeline", candidate.number),
	)
	if err != nil {
		// Timeline only refines preference scoring; its failure must not block
		// the request. Reporting the read as failed makes the caller treat the
		// base as changed, keeping since-review scores neutral.
		return nil, false
	}
	return timeline, true
}

func (r *sweepRun) hasRecentTrigger(
	candidate sweepCandidate,
	headEpoch int64,
	comments []gh.IssueComment,
	events []gh.IssueEvent,
) (bool, int) {
	after := max(headEpoch, r.now-sweepInflightSeconds)
	for _, comment := range comments {
		if prreview.IsCodeRabbitAuthor(comment.User.Login) || !prreview.IsCodeRabbitTrigger(comment.Body) {
			continue
		}
		at, err := parseTimestamp(comment.CreatedAt)
		if err != nil {
			// gomutants:disable-next-line RETURN_TRUE reason="the caller returns on code != 0 without reading the recent flag"
			return false, r.fail(fmt.Sprintf(
				"could not inspect PR #%d activity: %s",
				candidate.number,
				err.Error(),
			))
		}
		if at.Unix() > after {
			return true, 0
		}
	}
	for _, event := range events {
		if event.Event != "labeled" ||
			event.Label.Name != reviewReadyLabel ||
			prreview.IsCodeRabbitAuthor(event.Actor.Login) {
			continue
		}
		at, err := parseTimestamp(event.CreatedAt)
		if err != nil {
			// gomutants:disable-next-line RETURN_TRUE reason="the caller returns on code != 0 without reading the recent flag"
			return false, r.fail(fmt.Sprintf(
				"could not inspect PR #%d activity: %s",
				candidate.number,
				err.Error(),
			))
		}
		if at.Unix() > after {
			return true, 0
		}
	}
	return false, 0
}

func (r *sweepRun) classification(candidate *sweepCandidate) (bool, bool, int) {
	files, err := gh.ChangedFiles(r.ctx, r.deps.GH, candidate.number)
	if err != nil {
		return false, false, r.fail(fmt.Sprintf(
			"could not read PR #%d changed files: %s",
			candidate.number,
			firstLine(commandErrorText(err)),
		))
	}
	if len(files) < candidate.changedFiles {
		return false, false, r.fail(fmt.Sprintf(
			"GitHub listed %d of %d changed files for PR #%d",
			len(files),
			candidate.changedFiles,
			candidate.number,
		))
	}
	paths := make([]string, 0, len(files))
	for _, file := range files {
		paths = append(paths, file.Filename)
		if file.PreviousFilename != "" {
			paths = append(paths, file.PreviousFilename)
		}
	}
	classifier := r.deps.Classifier
	if classifier == nil {
		classifier = func(ctx context.Context, paths []string) (bool, error) {
			return prreview.ClassifyChanges(ctx, prreview.Deps{
				GH:         nil,
				Git:        nil,
				Clock:      nil,
				Sleeper:    nil,
				Classifier: nil,
			}, paths)
		}
	}
	hasCode, classifyErr := classifier(r.ctx, paths)
	if classifyErr != nil {
		return false, false, r.fail(fmt.Sprintf(
			"could not classify PR #%d: %s",
			candidate.number,
			classifyErr.Error(),
		))
	}
	functional := false
	nonTestPaths := functionalPaths(paths)
	if hasCode && len(nonTestPaths) > 0 {
		if len(nonTestPaths) == len(paths) {
			functional = hasCode
		} else {
			functional, classifyErr = classifier(r.ctx, nonTestPaths)
			if classifyErr != nil {
				return hasCode, false, 0
			}
		}
	}
	return hasCode, functional, 0
}

func latestReviewedHead(
	reviews []gh.Review,
	comments []gh.IssueComment,
	timeline []gh.IssueEvent,
) (string, int64) {
	latestOrder := int64(-1)
	reviewEpoch := int64(-1)
	head := ""
	for _, review := range reviews {
		if review.Login() != sweepCodeRabbitLogin || review.CommitID == "" {
			continue
		}
		if strings.TrimSpace(review.Body) == "" && review.State != sweepApprovedState {
			continue
		}
		at, err := parseTimestamp(review.SubmittedAt)
		// gomutants:disable-next-line BRANCH_IF reason="parseTimestamp returns the zero time on error, whose Unix epoch precedes the initial latestOrder of -1, so letting it fall through selects nothing"
		if err != nil {
			continue
		}
		if at.Unix() > latestOrder {
			latestOrder = at.Unix()
			reviewEpoch = at.Unix()
			head = review.CommitID
		}
	}
	for _, comment := range comments {
		if comment.User.Login != sweepCodeRabbitLogin {
			continue
		}
		commit := prreview.CodeRabbitReviewedCommit(comment.Body)
		if commit == "" {
			continue
		}
		evidenceEpoch := summaryReviewEpoch(reviews, commit)
		order, ok := summaryOrder(comment, evidenceEpoch)
		if !ok {
			continue
		}
		if order > latestOrder {
			latestOrder = order
			head = commit
			reviewEpoch = summaryBaseChangeEpoch(timeline, commit)
		}
	}
	return head, reviewEpoch
}

// summaryOrder returns the order in which a summary comment is considered.
// Review evidence wins over the comment's own edit timestamp, which is
// unreliable because a summary can be created early and edited in place later.
func summaryOrder(comment gh.IssueComment, evidenceEpoch int64) (int64, bool) {
	if evidenceEpoch >= 0 {
		return evidenceEpoch, true
	}
	at, err := commentTimestamp(comment)
	// gomutants:disable-next-line BRANCH_IF reason="commentTimestamp returns the zero time on error, whose Unix epoch precedes the initial latestOrder of -1, so letting it fall through selects nothing"
	if err != nil {
		return 0, false
	}
	return at.Unix(), true
}

// summaryReviewEpoch dates a summary comment's review from the latest matching
// CodeRabbit review, or -1 when no review object carries a usable timestamp.
// A summary comment can be created early and edited in place later, so its
// own timestamps are not a reliable review epoch.
func summaryReviewEpoch(reviews []gh.Review, commit string) int64 {
	epoch := int64(-1)
	for _, review := range reviews {
		if review.Login() != sweepCodeRabbitLogin || review.CommitID != commit {
			continue
		}
		if strings.TrimSpace(review.Body) == "" && review.State != sweepApprovedState {
			continue
		}
		at, err := parseTimestamp(review.SubmittedAt)
		// gomutants:disable-next-line BRANCH_IF reason="parseTimestamp returns the zero time on error, whose Unix epoch precedes the initial epoch of -1, so letting it fall through updates nothing"
		if err != nil {
			continue
		}
		epoch = max(epoch, at.Unix())
	}
	return epoch
}

// summaryBaseChangeEpoch returns the conservative review time used to detect
// base changes for a summary-selected head. It dates the review from the
// covered commit, so a base change after that commit counts as after the
// review and keeps the since-review scores neutral.
func summaryBaseChangeEpoch(timeline []gh.IssueEvent, commit string) int64 {
	epoch := int64(-1)
	for _, event := range timeline {
		if event.Event != committedEvent || event.SHA != commit {
			continue
		}
		at, err := parseTimestamp(event.Committer.Date)
		// gomutants:disable-next-line BRANCH_IF reason="parseTimestamp returns the zero time on error, whose Unix epoch precedes the initial epoch of -1, so letting it fall through updates nothing"
		if err != nil {
			continue
		}
		epoch = max(epoch, at.Unix())
	}
	return epoch
}

func baseChangeEvent(event string) bool {
	switch event {
	case "base_ref_changed",
		"base_ref_force_pushed",
		"automatic_base_change_succeeded",
		"automatic_base_change_failed":
		return true
	default:
		return false
	}
}

func baseChangedSince(events []gh.IssueEvent, reviewEpoch int64) bool {
	for _, event := range events {
		if !baseChangeEvent(event.Event) {
			continue
		}
		at, err := parseTimestamp(event.CreatedAt)
		if err != nil {
			// An unparseable base-change time cannot show the base stayed stable
			// since the review, so treat it as changed.
			return true
		}
		if at.Unix() >= reviewEpoch {
			return true
		}
	}
	return false
}

func (r *sweepRun) fillPreference(
	candidate *sweepCandidate,
	functional bool,
	baseChanged bool,
) {
	score := sweepScore{
		stack:      stackScore(candidate.depth),
		functional: functionalScore(functional),
		semantic:   0,
		diff:       0,
	}
	// A stacked PR's review-time base was another PR's branch, and a PR whose
	// base changed since its last review has a different base now. In both
	// cases the historical compare cannot reconstruct what the review covered,
	// so leave the since-review components neutral without issuing compares.
	if candidate.lastReviewedHead != "" && (candidate.depth > 0 || baseChanged) {
		candidate.score = score
		return
	}
	current, err := compareContribution(r.ctx, r.deps.GH, candidate.base, candidate.head)
	if err != nil {
		candidate.score = score
		return
	}
	if candidate.lastReviewedHead == "" {
		score.semantic = semanticScore(true)
		score.diff = diffSizeScore(current.totalLines)
		candidate.score = score
		return
	}
	previous, err := compareContribution(
		r.ctx,
		r.deps.GH,
		candidate.base,
		candidate.lastReviewedHead,
	)
	if err != nil {
		candidate.score = score
		return
	}
	lines, semantic := current.changedSince(previous)
	score.semantic = semanticScore(semantic)
	score.diff = diffSizeScore(lines)
	candidate.score = score
}

func (r *sweepRun) sortEligible() {
	slices.SortFunc(r.eligible, func(left, right sweepCandidate) int {
		if left.ready != right.ready {
			if left.ready {
				// gomutants:disable-next-line INTEGER_INCREMENT reason="slices.SortFunc uses only the sign of the comparator result, so -1 and -2 sort identically"
				return -1
			}
			// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT,RETURN_ZERO reason="the mirrored branch: slices.SortFunc only orders by the comparator's sign and calls it in both directions, so 0, 1, and 2 all sort ready candidates first"
			return 1
		}
		leftScore := left.score.total()
		rightScore := right.score.total()
		if leftScore != rightScore {
			return cmp.Compare(rightScore, leftScore)
		}
		if left.headEpoch != right.headEpoch {
			return cmp.Compare(left.headEpoch, right.headEpoch)
		}
		return cmp.Compare(left.number, right.number)
	})
}

func (r *sweepRun) triggerSelected(selected sweepCandidate) int {
	output, err := r.deps.GH.Run(
		r.ctx,
		"pr",
		"view",
		strconv.Itoa(selected.number),
		"--json",
		"headRefOid",
	)
	if err != nil {
		return r.fail(fmt.Sprintf(
			"could not re-read PR #%d head: %s",
			selected.number,
			firstLine(commandErrorText(err)),
		))
	}
	var payload struct {
		HeadRefOid string `json:"headRefOid"`
	}
	if decodeErr := json.Unmarshal([]byte(output), &payload); decodeErr != nil {
		return r.fail(fmt.Sprintf(
			"could not parse PR #%d head: %s",
			selected.number,
			decodeErr.Error(),
		))
	}
	if payload.HeadRefOid != selected.head {
		r.messagef("nothing: PR #%d head moved before trigger", selected.number)
		return 0
	}
	landing, code := r.readLandingState(selected)
	if code != 0 {
		return code
	}
	if landing {
		r.messagef("nothing: PR #%d is already landing or not open", selected.number)
		return 0
	}
	if selected.commentTrigger {
		return r.commentOrPreview(selected)
	}
	return r.labelOrPreview(selected)
}

func (r *sweepRun) commentOrPreview(selected sweepCandidate) int {
	if r.options.DryRun {
		r.messagef("PR #%d: would comment @coderabbitai review", selected.number)
		return 0
	}
	if _, err := r.deps.GH.Run(
		r.ctx,
		"pr",
		"comment",
		strconv.Itoa(selected.number),
		"--body",
		requestCommentBody,
	); err != nil {
		return r.fail(fmt.Sprintf(
			"could not comment on PR #%d: %s",
			selected.number,
			firstLine(commandErrorText(err)),
		))
	}
	r.messagef("PR #%d: commented @coderabbitai review", selected.number)
	return 0
}

func (r *sweepRun) labelOrPreview(selected sweepCandidate) int {
	if r.options.DryRun {
		r.messagef("PR #%d: would label review-ready", selected.number)
		return 0
	}
	if _, err := r.deps.GH.Run(
		r.ctx,
		"pr",
		"edit",
		strconv.Itoa(selected.number),
		"--add-label",
		reviewReadyLabel,
	); err != nil {
		return r.fail(fmt.Sprintf(
			"could not label PR #%d review-ready: %s",
			selected.number,
			firstLine(commandErrorText(err)),
		))
	}
	r.messagef("PR #%d: labelled review-ready", selected.number)
	return 0
}

func (r *sweepRun) fail(message string) int {
	fmt.Fprintf(r.stderr, "%s %s\n", timestamp(r.deps), message)
	return 1
}

func sweepCheckName(check sweepCheck) string {
	if check.Name != nil {
		return *check.Name
	}
	if check.Context != nil {
		return *check.Context
	}
	return ""
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return strings.TrimRight(line, "\r")
}

func commandErrorText(err error) string {
	if detail := proc.Stderr(err); detail != "" {
		return detail
	}
	return err.Error()
}
