// Package coderabbit implements the CodeRabbit allowance and request commands.
package coderabbit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/poll"
	"github.com/inoio/agents-sandbox/internal/devtool/prreview"
)

const (
	allowanceWindowSeconds = int64(3600)
	triggerLookbackSeconds = int64(24 * 60 * 60)
	recentPageSize         = 100
	triggerLimit           = 2
	unknownHead            = "unknown"
	commentsListing        = "repos/{owner}/{repo}/issues/comments?sort=created&direction=desc"
	eventsListing          = "repos/{owner}/{repo}/issues/events"
	committedEvent         = "committed"
	freeLine               = "coderabbit-allowance: free - request CodeRabbit"
	spentLineFormat        = "coderabbit-allowance: spent until %s (%s) - request Greptile with @greptileai or run a delegated round"
)

var pullURLPattern = regexp.MustCompile(`/pull/([0-9]+)`)

// Deps bundles the external seams the CodeRabbit commands use.
type Deps struct {
	GH         gh.Runner
	Clock      poll.Clock
	Sleeper    poll.Sleeper
	RepoRoot   string
	Classifier prreview.Classifier
}

// DefaultDeps returns production seams.
func DefaultDeps() Deps {
	return Deps{
		GH:         gh.Default(),
		Clock:      poll.Real{},
		Sleeper:    poll.Real{},
		RepoRoot:   "",
		Classifier: nil,
	}
}

func (deps Deps) withDefaults() Deps {
	if deps.GH == nil {
		deps.GH = gh.Default()
	}
	if deps.Clock == nil {
		deps.Clock = poll.Real{}
	}
	if deps.Sleeper == nil {
		deps.Sleeper = poll.Real{}
	}
	return deps
}

// AllowanceResult is the outcome of the pool owner's hourly CodeRabbit allowance.
type AllowanceResult struct {
	Free  bool
	Until time.Time
	URL   string
	Line  string
}

// Allowance evaluates the gh account's own two-review hourly CodeRabbit
// allowance, writes the one-line verdict or failure diagnostic, and returns
// the parsed result with the documented exit status: 0 free, 3 spent, 1 read
// failure.
func Allowance(ctx context.Context, deps Deps, stdout, stderr io.Writer) (AllowanceResult, int) {
	deps = deps.withDefaults()
	login, err := gh.AccountLogin(ctx, deps.GH)
	if err != nil {
		// gomutants:disable-next-line ERRORF_WRAP reason="failAllowance formats the error with %s and returns no chain, so %w and %v are indistinguishable"
		return failAllowance(stderr, fmt.Errorf("cannot read the gh account: %w", err))
	}
	return allowanceForLogin(ctx, deps, login, stdout, stderr)
}

// AllowanceForPullRequest evaluates the two-review hourly CodeRabbit allowance
// of pullRequest's author, writing the same verdict as Allowance.
func AllowanceForPullRequest(
	ctx context.Context,
	pullRequest int,
	deps Deps,
	stdout, stderr io.Writer,
) (AllowanceResult, int) {
	deps = deps.withDefaults()
	login, err := pullRequestAuthor(ctx, deps.GH, pullRequest)
	if err != nil {
		// gomutants:disable-next-line ERRORF_WRAP reason="failAllowance formats the error with %s and returns no chain, so %w and %v are indistinguishable"
		return failAllowance(stderr, fmt.Errorf("cannot read pull request #%d: %w", pullRequest, err))
	}
	return allowanceForLogin(ctx, deps, login, stdout, stderr)
}

func allowanceForLogin(
	ctx context.Context,
	deps Deps,
	login string,
	stdout, stderr io.Writer,
) (AllowanceResult, int) {
	result, err := evaluateAllowance(ctx, deps, login)
	if err != nil {
		return failAllowance(stderr, err)
	}
	fmt.Fprintln(stdout, result.Line)
	if result.Free {
		return result, 0
	}
	return result, 3
}

func failAllowance(stderr io.Writer, err error) (AllowanceResult, int) {
	fmt.Fprintf(stderr, "coderabbit-allowance: %s\n", err)
	// gomutants:disable-next-line RETURN_ZERO reason="AllowanceResult{} is the zero AllowanceResult, identical to *new(AllowanceResult)"
	return AllowanceResult{}, 1
}

type trigger struct {
	at            time.Time
	url           string
	head          string
	commit        string
	pullRequest   int
	pending       bool
	anchor        time.Time
	reviewedAt    time.Time
	label         bool
	labelFiltered bool
	runAnchored   bool
}

func emptyTrigger() trigger {
	// gomutants:disable-next-line RETURN_ZERO reason="the explicit empty trigger is the zero value; exhaustruct requires spelling it out"
	return trigger{
		at:     time.Time{},
		url:    "",
		head:   "",
		commit: "",
		// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="non-trigger events ignore the trigger field, so its zero pullRequest is unobservable"
		pullRequest:   0,
		pending:       false,
		anchor:        time.Time{},
		reviewedAt:    time.Time{},
		label:         false,
		labelFiltered: false,
		runAnchored:   false,
	}
}

type timelineEvent struct {
	Event     string `json:"event"`
	CreatedAt string `json:"created_at"`
	SHA       string `json:"sha"`
	CommitID  string `json:"commit_id"`
	Committer struct {
		Date string `json:"date"`
	} `json:"committer"`
}

func evaluateAllowance(ctx context.Context, deps Deps, login string) (AllowanceResult, error) {
	login = strings.TrimRight(login, "\r\n")
	now := deps.Clock.Now()
	cutoff := now.Unix() - triggerLookbackSeconds
	var comments []gh.IssueComment
	var events []gh.IssueEvent
	var commentsErr error
	var eventsErr error
	reads := []func(){
		func() {
			comments, commentsErr = readRecent(
				ctx,
				deps.GH,
				commentsListing,
				cutoff,
				func(comment gh.IssueComment) string { return comment.CreatedAt },
			)
		},
		func() {
			events, eventsErr = readRecent(
				ctx,
				deps.GH,
				eventsListing,
				cutoff,
				func(event gh.IssueEvent) string { return event.CreatedAt },
			)
		},
	}
	forEachConcurrently(len(reads), func(index int) {
		reads[index]()
	})
	if commentsErr != nil {
		return AllowanceResult{}, fmt.Errorf("cannot read the issue comments: %w", commentsErr)
	}
	if eventsErr != nil {
		return AllowanceResult{}, fmt.Errorf("cannot read the issue events: %w", eventsErr)
	}
	triggersByPullRequest, err := collectTriggers(comments, events, cutoff)
	if err != nil {
		return AllowanceResult{}, fmt.Errorf("cannot parse the comments and events: %w", err)
	}
	return evaluatePullRequestTriggers(ctx, deps, login, triggersByPullRequest, cutoff, now)
}

// readRecent pages a newest-first listing from page 1 through the first page
// that is short or reaches past cutoff.
func readRecent[T any](
	ctx context.Context,
	runner gh.Runner,
	listing string,
	cutoff int64,
	createdAt func(T) string,
) ([]T, error) {
	separator := "?"
	if strings.Contains(listing, "?") {
		separator = "&"
	}
	var records []T
	for page := 1; ; page++ {
		var batch []T
		path := fmt.Sprintf("%s%sper_page=100&page=%d", listing, separator, page)
		if err := gh.RunJSON(ctx, runner, &batch, "api", path); err != nil {
			return nil, err
		}
		records = append(records, batch...)
		if len(batch) != recentPageSize || !pageReachesPastCutoff(batch, createdAt, cutoff) {
			break
		}
	}
	return records, nil
}

func pageReachesPastCutoff[T any](batch []T, createdAt func(T) string, cutoff int64) bool {
	if len(batch) == 0 {
		return false
	}
	minimum := int64(math.MaxInt64)
	for _, record := range batch {
		parsed, err := parseTimestamp(createdAt(record))
		if err != nil {
			return false
		}
		minimum = min(minimum, parsed.Unix())
	}
	return minimum >= cutoff
}

func collectTriggers(
	comments []gh.IssueComment,
	events []gh.IssueEvent,
	cutoff int64,
) (map[int][]trigger, error) {
	triggers := map[int][]trigger{}
	for _, comment := range comments {
		if prreview.IsCodeRabbitAuthor(comment.User.Login) {
			continue
		}
		pullRequest, ok := pullRequestNumber(comment.HTMLURL)
		if !ok || !prreview.IsCodeRabbitTrigger(comment.Body) {
			continue
		}
		at, err := parseTimestamp(comment.CreatedAt)
		if err != nil {
			return nil, err
		}
		if at.Unix() > cutoff {
			triggers[pullRequest] = append(
				triggers[pullRequest],
				trigger{
					at:            at,
					url:           comment.HTMLURL,
					head:          "",
					commit:        "",
					pullRequest:   pullRequest,
					pending:       false,
					anchor:        time.Time{},
					reviewedAt:    time.Time{},
					label:         false,
					labelFiltered: false,
					runAnchored:   false,
				},
			)
		}
	}
	for _, event := range events {
		if event.Event != "labeled" ||
			event.Label.Name != "review-ready" ||
			event.Issue.PullRequest == nil ||
			prreview.IsCodeRabbitAuthor(event.Actor.Login) {
			continue
		}
		pullRequest, ok := pullRequestNumber(event.Issue.HTMLURL)
		if !ok {
			continue
		}
		at, err := parseTimestamp(event.CreatedAt)
		if err != nil {
			return nil, err
		}
		if at.Unix() > cutoff {
			triggers[pullRequest] = append(
				triggers[pullRequest],
				trigger{
					at:            at,
					url:           event.Issue.HTMLURL,
					head:          "",
					commit:        "",
					pullRequest:   pullRequest,
					pending:       false,
					anchor:        time.Time{},
					reviewedAt:    time.Time{},
					label:         true,
					labelFiltered: false,
					runAnchored:   false,
				},
			)
		}
	}
	return triggers, nil
}

func pullRequestNumber(url string) (int, bool) {
	match := pullURLPattern.FindStringSubmatch(url)
	if match == nil {
		return 0, false
	}
	number, err := strconv.Atoi(match[1])
	if err != nil || number <= 0 {
		return 0, false
	}
	return number, true
}

func evaluatePullRequestTriggers(
	ctx context.Context,
	deps Deps,
	login string,
	triggersByPullRequest map[int][]trigger,
	cutoff int64,
	now time.Time,
) (AllowanceResult, error) {
	runner := deps.GH
	pullRequests := make([]int, 0, len(triggersByPullRequest))
	for pullRequest := range triggersByPullRequest {
		pullRequests = append(pullRequests, pullRequest)
	}
	slices.Sort(pullRequests)
	type pullRequestResult struct {
		charged []trigger
		pending []trigger
		err     error
	}
	results := make([]pullRequestResult, len(pullRequests))
	var labelFilters labelPathFilterState
	forEachConcurrently(len(pullRequests), func(index int) {
		pullRequest := pullRequests[index]
		metadata, err := readPullRequest(ctx, runner, pullRequest)
		if err != nil {
			results[index].err = fmt.Errorf("cannot read the pull request #%d: %w", pullRequest, err)
			return
		}
		if strings.TrimRight(metadata.author, "\r\n") != login {
			return
		}
		triggers := triggersByPullRequest[pullRequest]
		allowed, err := labelFilters.allows(ctx, runner, triggers, metadata, deps.RepoRoot)
		if err != nil {
			results[index].err = err
			return
		}
		pullRequestCharged, pullRequestPending, err := collectPullRequestTriggers(
			ctx,
			runner,
			pullRequest,
			triggers,
			cutoff,
		)
		if err != nil {
			results[index].err = err
			return
		}
		if !allowed {
			markFilteredLabelTriggers(pullRequestPending)
		}
		results[index].charged = pullRequestCharged
		results[index].pending = pullRequestPending
	})
	var charged []trigger
	for _, result := range results {
		if result.err != nil {
			return AllowanceResult{}, result.err
		}
		charged = append(charged, result.charged...)
		charged = append(charged, result.pending...)
	}
	resolved, err := resolveSlotAnchors(ctx, runner, charged, now)
	if err != nil {
		return AllowanceResult{}, fmt.Errorf("cannot resolve check runs: %w", err)
	}
	return allowanceFromTriggers(windowSlots(dropUnexecutedFilteredLabels(resolved), now)), nil
}

func markFilteredLabelTriggers(triggers []trigger) {
	for index := range triggers {
		if triggers[index].label {
			triggers[index].labelFiltered = true
		}
	}
}

func dropUnexecutedFilteredLabels(triggers []trigger) []trigger {
	return slices.DeleteFunc(triggers, func(item trigger) bool {
		return item.labelFiltered && !item.runAnchored
	})
}

func collectPullRequestTriggers(
	ctx context.Context,
	runner gh.Runner,
	pullRequest int,
	triggers []trigger,
	cutoff int64,
) ([]trigger, []trigger, error) {
	reviews, err := gh.Reviews(ctx, runner, pullRequest)
	if err != nil {
		return nil, nil, fmt.Errorf(
			"cannot read the pull request #%d reviews: %w",
			pullRequest,
			err,
		)
	}
	comments, err := gh.IssueComments(ctx, runner, pullRequest)
	if err != nil {
		return nil, nil, fmt.Errorf(
			"cannot read the pull request #%d comments: %w",
			pullRequest,
			err,
		)
	}
	timeline, err := gh.APIPaginatedSlurp[timelineEvent](
		ctx,
		runner,
		fmt.Sprintf("repos/{owner}/{repo}/issues/%d/timeline", pullRequest),
	)
	if err != nil {
		return nil, nil, fmt.Errorf(
			"cannot read the pull request #%d timeline: %w",
			pullRequest,
			err,
		)
	}
	charged, pending, err := pairChargedTriggers(
		triggers,
		reviews,
		comments,
		timeline,
		cutoff,
	)
	if err != nil {
		return nil, nil, fmt.Errorf(
			"cannot parse the pull request #%d: %w",
			pullRequest,
			err,
		)
	}
	for index := range pending {
		pending[index].pending = true
	}
	return charged, pending, nil
}

func windowSlots(slots []trigger, now time.Time) []trigger {
	cutoff := now.Unix() - allowanceWindowSeconds
	kept := make([]trigger, 0, len(slots))
	for _, item := range slots {
		if item.anchor.Unix() > cutoff && !item.anchor.After(now) {
			kept = append(kept, item)
		}
	}
	return kept
}

type pullRequestMetadata struct {
	author  string
	draft   bool
	baseRef string
}

func readPullRequest(
	ctx context.Context,
	runner gh.Runner,
	pullRequest int,
) (pullRequestMetadata, error) {
	var payload struct {
		User  gh.User `json:"user"`
		Draft bool    `json:"draft"`
		Base  struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	path := fmt.Sprintf("repos/{owner}/{repo}/pulls/%d", pullRequest)
	if err := gh.RunJSON(ctx, runner, &payload, "api", path); err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="the explicit zero pullRequestMetadata equals *new(pullRequestMetadata)"
		return pullRequestMetadata{author: "", draft: false, baseRef: ""}, err
	}
	if payload.User.Login == "" {
		// gomutants:disable-next-line RETURN_ZERO reason="the explicit zero pullRequestMetadata equals *new(pullRequestMetadata)"
		return pullRequestMetadata{author: "", draft: false, baseRef: ""}, errors.New(
			"pull request has no author login",
		)
	}
	return pullRequestMetadata{
		author:  payload.User.Login,
		draft:   payload.Draft,
		baseRef: payload.Base.Ref,
	}, nil
}

func pullRequestAuthor(ctx context.Context, runner gh.Runner, pullRequest int) (string, error) {
	metadata, err := readPullRequest(ctx, runner, pullRequest)
	if err != nil {
		return "", err
	}
	return metadata.author, nil
}

const codeRabbitConfigFileName = ".coderabbit.yaml"

type codeRabbitConfiguration struct {
	Reviews struct {
		AutoReview struct {
			Drafts          bool     `yaml:"drafts"`
			BaseBranches    []string `yaml:"base_branches"`
			IgnoreUsernames []string `yaml:"ignore_usernames"`
		} `yaml:"auto_review"`
	} `yaml:"reviews"`
}

type labelReviewFilters struct {
	includeDrafts  bool
	baseBranches   []*regexp.Regexp
	ignoredAuthors []string
}

func loadLabelReviewFilters(repoRoot string) (labelReviewFilters, error) {
	path := filepath.Join(repoRoot, codeRabbitConfigFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="the explicit zero labelReviewFilters equals *new(labelReviewFilters)"
		return labelReviewFilters{includeDrafts: false, baseBranches: nil, ignoredAuthors: nil}, fmt.Errorf(
			"cannot read %s: %w",
			codeRabbitConfigFileName,
			err,
		)
	}
	var configuration codeRabbitConfiguration
	if err := yaml.Unmarshal(data, &configuration); err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="the explicit zero labelReviewFilters equals *new(labelReviewFilters)"
		return labelReviewFilters{includeDrafts: false, baseBranches: nil, ignoredAuthors: nil}, fmt.Errorf(
			"cannot parse %s: %w",
			codeRabbitConfigFileName,
			err,
		)
	}
	autoReview := configuration.Reviews.AutoReview
	filters := labelReviewFilters{
		includeDrafts:  autoReview.Drafts,
		baseBranches:   make([]*regexp.Regexp, 0, len(autoReview.BaseBranches)),
		ignoredAuthors: autoReview.IgnoreUsernames,
	}
	for _, source := range autoReview.BaseBranches {
		compiled, compileErr := regexp.Compile(source)
		if compileErr != nil {
			// gomutants:disable-next-line RETURN_ZERO reason="the explicit zero labelReviewFilters equals *new(labelReviewFilters)"
			return labelReviewFilters{
				includeDrafts:  false,
				baseBranches:   nil,
				ignoredAuthors: nil,
			}, fmt.Errorf("cannot parse base_branches pattern %q: %w", source, compileErr)
		}
		filters.baseBranches = append(filters.baseBranches, compiled)
	}
	return filters, nil
}

func (filters labelReviewFilters) allows(metadata pullRequestMetadata, defaultBranch string) bool {
	if !filters.includeDrafts && metadata.draft {
		return false
	}
	for _, ignored := range filters.ignoredAuthors {
		if strings.TrimSpace(ignored) == metadata.author {
			return false
		}
	}
	if metadata.baseRef == defaultBranch {
		return true
	}
	for _, pattern := range filters.baseBranches {
		if pattern.MatchString(metadata.baseRef) {
			return true
		}
	}
	return false
}

func readDefaultBranch(ctx context.Context, runner gh.Runner) (string, error) {
	var payload struct {
		DefaultBranchRef struct {
			Name string `json:"name"`
		} `json:"defaultBranchRef"`
	}
	if err := gh.RunJSON(ctx, runner, &payload, "repo", "view", "--json", "defaultBranchRef"); err != nil {
		return "", err
	}
	if payload.DefaultBranchRef.Name == "" {
		return "", errors.New("repository has no default branch")
	}
	return payload.DefaultBranchRef.Name, nil
}

type labelPathFilterState struct {
	mu            sync.Mutex
	loaded        bool
	filters       labelReviewFilters
	defaultBranch string
}

func (state *labelPathFilterState) allows(
	ctx context.Context,
	runner gh.Runner,
	triggers []trigger,
	metadata pullRequestMetadata,
	repoRoot string,
) (bool, error) {
	if !hasLabelTrigger(triggers) {
		return true, nil
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if !state.loaded {
		filters, err := loadLabelReviewFilters(repoRoot)
		if err != nil {
			return false, fmt.Errorf("cannot read the CodeRabbit configuration: %w", err)
		}
		defaultBranch, err := readDefaultBranch(ctx, runner)
		if err != nil {
			return false, fmt.Errorf("cannot read the repository default branch: %w", err)
		}
		state.filters = filters
		state.defaultBranch = defaultBranch
		state.loaded = true
	}
	return state.filters.allows(metadata, state.defaultBranch), nil
}

func hasLabelTrigger(triggers []trigger) bool {
	for _, item := range triggers {
		if item.label {
			return true
		}
	}
	return false
}

type pullRequestEventKind int

const (
	pullRequestEventMove pullRequestEventKind = iota
	pullRequestEventTrigger
	pullRequestEventNotice
	pullRequestEventReview
	pullRequestEventReviewedNotice
)

type pullRequestEvent struct {
	at          time.Time
	kind        pullRequestEventKind
	trigger     trigger
	commit      string
	head        string
	changesHead bool
}

func pairChargedTriggers(
	triggers []trigger,
	reviews []gh.Review,
	comments []gh.IssueComment,
	timeline []timelineEvent,
	cutoff int64,
) ([]trigger, []trigger, error) {
	events := make([]pullRequestEvent, 0, len(triggers)+len(reviews)+len(comments)+len(timeline))
	for _, item := range triggers {
		events = append(events, pullRequestEvent{
			at:          item.at,
			kind:        pullRequestEventTrigger,
			trigger:     item,
			commit:      "",
			head:        "",
			changesHead: false,
		})
	}
	moves, err := pullRequestMoveEvents(timeline)
	if err != nil {
		return nil, nil, err
	}
	events = append(events, moves...)
	reviewEvents, reviewedCommits, err := pullRequestReviewEvents(reviews, cutoff)
	if err != nil {
		return nil, nil, err
	}
	events = append(events, reviewEvents...)
	commentEvents, err := pullRequestCommentEvents(comments, reviewedCommits, cutoff)
	if err != nil {
		return nil, nil, err
	}
	events = append(events, commentEvents...)
	slices.SortStableFunc(events, func(left, right pullRequestEvent) int {
		if compared := left.at.Compare(right.at); compared != 0 {
			return compared
		}
		return int(left.kind) - int(right.kind)
	})
	charged, pending := chargePairingEvents(events)
	return charged, pending, nil
}

func pullRequestMoveEvents(timeline []timelineEvent) ([]pullRequestEvent, error) {
	events := make([]pullRequestEvent, 0)
	for _, event := range timeline {
		if !moveEvent(event.Event) {
			continue
		}
		at, err := timelineEventTime(event)
		if err != nil {
			return nil, fmt.Errorf("timeline timestamp: %w", err)
		}
		head := ""
		changesHead := false
		switch event.Event {
		case committedEvent:
			head = event.SHA
			changesHead = true
		case "head_ref_force_pushed":
			head = event.CommitID
			changesHead = true
		}
		events = append(events, pullRequestEvent{
			at:          at,
			kind:        pullRequestEventMove,
			trigger:     emptyTrigger(),
			commit:      "",
			head:        head,
			changesHead: changesHead,
		})
	}
	return events, nil
}

func pullRequestReviewEvents(
	reviews []gh.Review,
	cutoff int64,
) ([]pullRequestEvent, map[string]bool, error) {
	events := make([]pullRequestEvent, 0)
	reviewedCommits := map[string]bool{}
	for _, review := range reviews {
		if !prreview.IsCodeRabbitAuthor(review.Login()) {
			continue
		}
		if strings.TrimSpace(review.Body) == "" && review.State != sweepApprovedState {
			continue
		}
		if review.CommitID != "" {
			reviewedCommits[review.CommitID] = true
		}
		at, err := parseTimestamp(review.SubmittedAt)
		if err != nil {
			return nil, nil, fmt.Errorf("reviews timestamp: %w", err)
		}
		if at.Unix() > cutoff {
			events = append(events, pullRequestEvent{
				at:          at,
				kind:        pullRequestEventReview,
				trigger:     emptyTrigger(),
				commit:      review.CommitID,
				head:        "",
				changesHead: false,
			})
		}
	}
	return events, reviewedCommits, nil
}

func pullRequestCommentEvents(
	comments []gh.IssueComment,
	reviewedCommits map[string]bool,
	cutoff int64,
) ([]pullRequestEvent, error) {
	events := make([]pullRequestEvent, 0)
	for _, comment := range comments {
		event, ok, err := pullRequestCommentEvent(comment, reviewedCommits, cutoff)
		if err != nil {
			return nil, err
		}
		if ok {
			events = append(events, event)
		}
	}
	return events, nil
}

func pullRequestCommentEvent(
	comment gh.IssueComment,
	reviewedCommits map[string]bool,
	cutoff int64,
) (pullRequestEvent, bool, error) {
	if !prreview.IsCodeRabbitAuthor(comment.User.Login) {
		return pullRequestEvent{}, false, nil
	}
	commit := prreview.CodeRabbitReviewedCommit(comment.Body)
	reviewed := commit != "" && !reviewedCommits[commit]
	notice := codeRabbitNoReviewNotice(comment.Body)
	if !reviewed && !notice {
		return pullRequestEvent{}, false, nil
	}
	at, err := commentTimestamp(comment)
	if err != nil {
		// gomutants:disable-next-line RETURN_TRUE reason="the non-nil error makes callers discard the event and ok, so true and false are indistinguishable"
		return pullRequestEvent{}, false, fmt.Errorf("comments timestamp: %w", err)
	}
	if at.Unix() <= cutoff {
		return pullRequestEvent{}, false, nil
	}
	kind := pullRequestEventNotice
	switch {
	case reviewed && notice:
		kind = pullRequestEventReviewedNotice
	case reviewed:
		kind = pullRequestEventReview
	}
	event := pullRequestEvent{
		at:          at,
		kind:        kind,
		trigger:     emptyTrigger(),
		commit:      "",
		head:        "",
		changesHead: false,
	}
	if reviewed {
		event.commit = commit
	}
	return event, true, nil
}

func chargePairingEvents(events []pullRequestEvent) ([]trigger, []trigger) {
	pending := make([]trigger, 0)
	cleared := make([]trigger, 0)
	charged := make([]trigger, 0)
	currentHead := ""
	for _, event := range events {
		switch event.kind {
		case pullRequestEventTrigger:
			item := event.trigger
			item.head = currentHead
			pending = append(pending, item)
		case pullRequestEventMove:
			applyMoveEvent(event, &pending, &cleared, &currentHead)
		case pullRequestEventNotice:
			pending = pending[:0]
		case pullRequestEventReview:
			index := latestMatchingTrigger(pending, event.commit)
			if index < 0 {
				index = latestMatchingTrigger(cleared, event.commit)
				if index < 0 {
					continue
				}
				item := cleared[index]
				item.commit = event.commit
				item.reviewedAt = event.at
				charged = append(charged, item)
				cleared = slices.Delete(cleared, index, index+1)
				continue
			}
			item := pending[index]
			item.commit = event.commit
			item.reviewedAt = event.at
			charged = append(charged, item)
			pending = pending[:0]
		case pullRequestEventReviewedNotice:
			chargeReviewedNotice(event.commit, event.at, &pending, &cleared, &charged)
		}
	}
	return charged, pending
}

func applyMoveEvent(
	event pullRequestEvent,
	pending, cleared *[]trigger,
	currentHead *string,
) {
	if event.head == "" {
		*pending = (*pending)[:0]
		if event.changesHead {
			*currentHead = unknownHead
		}
		return
	}
	for _, item := range *pending {
		if item.head != "" {
			*cleared = append(*cleared, item)
		}
	}
	*pending = (*pending)[:0]
	*currentHead = event.head
}

func latestMatchingTrigger(candidates []trigger, commit string) int {
	for index, item := range slices.Backward(candidates) {
		if headMatches(item.head, commit) {
			return index
		}
	}
	return -1
}

func headMatches(triggerHead, commit string) bool {
	return triggerHead == "" || commit == "" || triggerHead == commit
}

type pairingCandidate struct {
	item         trigger
	pendingIndex int
	clearedIndex int
}

func matchingReviewCandidates(
	pending, cleared []trigger,
	commit string,
) []pairingCandidate {
	candidates := make([]pairingCandidate, 0, len(pending)+len(cleared))
	for index, item := range pending {
		if headMatches(item.head, commit) {
			candidates = append(candidates, pairingCandidate{
				item:         item,
				pendingIndex: index,
				clearedIndex: -1,
			})
		}
	}
	for index, item := range cleared {
		if headMatches(item.head, commit) {
			candidates = append(candidates, pairingCandidate{
				item:         item,
				pendingIndex: -1,
				clearedIndex: index,
			})
		}
	}
	return candidates
}

func chargeReviewedNotice(
	commit string,
	reviewedAt time.Time,
	pending, cleared, charged *[]trigger,
) {
	candidates := matchingReviewCandidates(*pending, *cleared, commit)
	newestActive := len(*pending) - 1
	if newestActive >= 0 && len(candidates) > 1 {
		candidates = slices.DeleteFunc(candidates, func(item pairingCandidate) bool {
			return item.pendingIndex == newestActive
		})
	}
	if len(candidates) > 0 {
		best := slices.MaxFunc(candidates, func(left, right pairingCandidate) int {
			return left.item.at.Compare(right.item.at)
		})
		best.item.commit = commit
		best.item.reviewedAt = reviewedAt
		*charged = append(*charged, best.item)
		if best.clearedIndex >= 0 {
			*cleared = slices.Delete(*cleared, best.clearedIndex, best.clearedIndex+1)
		}
	}
	*pending = (*pending)[:0]
}

func moveEvent(event string) bool {
	switch event {
	case committedEvent, "head_ref_force_pushed", "base_ref_changed", "base_ref_force_pushed":
		return true
	default:
		return false
	}
}

func timelineEventTime(event timelineEvent) (time.Time, error) {
	value := event.CreatedAt
	if value == "" {
		value = event.Committer.Date
	}
	return parseTimestamp(value)
}

func commentTimestamp(comment gh.IssueComment) (time.Time, error) {
	value := comment.UpdatedAt
	if value == "" {
		value = comment.CreatedAt
	}
	return parseTimestamp(value)
}

func codeRabbitNoReviewNotice(body string) bool {
	plain := prreview.OutsideCode(body)
	if prreview.CodeRabbitNoticeKind(plain) != "" {
		return true
	}
	if strings.Contains(plain, "skip review by coderabbit.ai") {
		return true
	}
	lowered := strings.ToLower(plain)
	return strings.Contains(lowered, "already reviewed the last commit") ||
		strings.Contains(lowered, "base or head changed")
}

func allowanceFromTriggers(triggers []trigger) AllowanceResult {
	slices.SortStableFunc(triggers, func(left, right trigger) int {
		return left.anchor.Compare(right.anchor)
	})
	if len(triggers) < triggerLimit {
		return AllowanceResult{Free: true, Until: time.Time{}, URL: "", Line: freeLine}
	}
	blocking := triggers[len(triggers)-triggerLimit]
	until := blocking.anchor.Add(time.Hour).UTC()
	return AllowanceResult{
		Free:  false,
		Until: until,
		URL:   blocking.url,
		Line:  fmt.Sprintf(spentLineFormat, until.Format(time.RFC3339), blocking.url),
	}
}

func parseTimestamp(value string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(parsed.Unix(), 0).UTC(), nil
}
