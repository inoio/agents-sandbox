// Package enqueue implements the enqueue-pr command.
package enqueue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/checks"
	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/poll"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
	"github.com/inoio/agents-sandbox/internal/devtool/prreview"
)

const (
	// DefaultRetryDelay is the default interval while waiting for freshly
	// pushed checks to register.
	DefaultRetryDelay = 10 * time.Second
	// DefaultPollDelay is the default interval while waiting in the merge queue.
	DefaultPollDelay = 30 * time.Second
	// DefaultSettleDelay is how long a failed check watch waits before
	// re-reading the PR's head.
	DefaultSettleDelay = 20 * time.Second
	// DefaultAdmitPolls is the default number of polls to wait for GitHub to
	// admit an accepted merge request.
	DefaultAdmitPolls = 10
	// DefaultAPIVersion is the REST API version the async merge is requested
	// under.
	DefaultAPIVersion = "2026-03-10"

	waitForChecksAttempts = 30
	watchAttempts         = 3
	dropStallPolls        = 3
	// gomutants:disable-next-line ARITHMETIC_BASE,INTEGER_DECREMENT,INTEGER_INCREMENT reason="only bounds a best-effort restore after cancellation; any positive bound restores the base before a test can observe it"
	retargetRestoreTimeout = 15 * time.Second

	stateMerged              = "MERGED"
	stateClosed              = "CLOSED"
	stateOpen                = "OPEN"
	decisionApproved         = "APPROVED"
	decisionChangesRequested = "CHANGES_REQUESTED"
)

const mergeQueueQuery = `query($owner:String!,$name:String!,$n:Int!){repository(owner:$owner,name:$name){pullRequest(number:$n){state isInMergeQueue}}}`

// Mode selects how enqueue-pr is invoked.
type Mode int

const (
	// ModeSingle enqueues one pull request.
	ModeSingle Mode = iota
	// ModeStack lands a manual stack bottom-up.
	ModeStack
	// ModeNativeStack lands a GitHub native stack through its top pending member.
	ModeNativeStack
)

// Deps bundles the external seams the enqueue command uses.
type Deps struct {
	GH       gh.Runner
	Gate     prreview.GateEvaluator
	GateDeps prreview.Deps
	Sleeper  poll.Sleeper
}

// DefaultDeps returns production seams.
func DefaultDeps() Deps {
	return Deps{
		GH:       gh.Default(),
		Gate:     prreview.Gate,
		GateDeps: prreview.DefaultDeps(),
		Sleeper:  poll.Real{},
	}
}

func (deps Deps) withDefaults() Deps {
	if deps.GH == nil {
		deps.GH = gh.Default()
	}
	if deps.Gate == nil {
		deps.Gate = prreview.Gate
	}
	if deps.Sleeper == nil {
		deps.Sleeper = poll.Real{}
	}
	return deps
}

// Options are the resolved inputs for enqueue-pr.
type Options struct {
	Mode           Mode
	PullRequests   []int
	Force          bool
	SkipReviewGate bool
	RetryDelay     time.Duration
	PollDelay      time.Duration
	SettleDelay    time.Duration
	AdmitPolls     int
	APIVersion     string
}

// DefaultOptions returns the production environment defaults.
func DefaultOptions() Options {
	return Options{
		Mode:           ModeSingle,
		PullRequests:   nil,
		Force:          false,
		SkipReviewGate: false,
		RetryDelay:     DefaultRetryDelay,
		PollDelay:      DefaultPollDelay,
		SettleDelay:    DefaultSettleDelay,
		AdmitPolls:     DefaultAdmitPolls,
		APIVersion:     DefaultAPIVersion,
	}
}

type runner struct {
	ctx      context.Context
	options  Options
	ghRunner gh.Runner
	monitor  *checks.Monitor
	gate     prreview.GateEvaluator
	gateDeps prreview.Deps
	sleeper  poll.Sleeper
	stdout   io.Writer
	stderr   io.Writer
}

// Run executes enqueue-pr and returns its documented exit status: 0 when every
// PR is merged or was enqueued, 1 on a refusal or failed enqueue, and 2 on an
// invalid invocation.
func Run(
	ctx context.Context,
	options Options,
	deps Deps,
	stdout, stderr io.Writer,
) int {
	if ctx == nil {
		ctx = context.Background()
	}
	deps = deps.withDefaults()
	if err := validateOptions(options); err != nil {
		fmt.Fprintf(stderr, "enqueue-pr: %s\n", err.Error())
		return 2
	}
	current := &runner{
		ctx:      ctx,
		options:  options,
		ghRunner: deps.GH,
		monitor:  checks.NewMonitor(deps.GH),
		gate:     deps.Gate,
		gateDeps: deps.GateDeps,
		sleeper:  deps.Sleeper,
		stdout:   stdout,
		stderr:   stderr,
	}
	if options.Mode == ModeSingle {
		head, outcome := current.preflightPR(options.PullRequests[0])
		if outcome == enqueueFailed {
			return 1
		}
		if outcome == enqueueAlreadyMerged {
			return 0
		}
		if current.enqueuePR(options.PullRequests[0], head) == enqueueFailed {
			return 1
		}
		return 0
	}
	if options.Mode == ModeStack {
		return current.runStack(options.PullRequests)
	}
	// validateOptions leaves ModeNativeStack as the only remaining mode.
	return current.landNativeStack(options.PullRequests[0])
}

func validateOptions(options Options) error {
	switch options.Mode {
	case ModeSingle, ModeNativeStack:
		if len(options.PullRequests) != 1 {
			return fmt.Errorf("expected one pull request number")
		}
	case ModeStack:
		if len(options.PullRequests) == 0 {
			return fmt.Errorf("expected at least one pull request number")
		}
	default:
		return fmt.Errorf("unknown mode")
	}
	for _, pullRequest := range options.PullRequests {
		if pullRequest <= 0 {
			return fmt.Errorf("expected a pull request number: %d", pullRequest)
		}
	}
	if options.SkipReviewGate && options.Mode != ModeSingle {
		return fmt.Errorf("--skip-review-gate only applies to a single pull request")
	}
	if options.AdmitPolls <= 0 {
		return fmt.Errorf("admit polls must be positive")
	}
	if options.RetryDelay < 0 {
		return fmt.Errorf("retry delay must not be negative")
	}
	if options.PollDelay < 0 {
		return fmt.Errorf("poll delay must not be negative")
	}
	if options.SettleDelay < 0 {
		return fmt.Errorf("settle delay must not be negative")
	}
	return nil
}

func (r *runner) apiVersion() string {
	if r.options.APIVersion != "" {
		return r.options.APIVersion
	}
	return DefaultAPIVersion
}

func (r *runner) sleep(delay time.Duration) bool {
	if err := r.sleeper.Sleep(r.ctx, delay); err != nil {
		return false
	}
	return r.ctx.Err() == nil
}

func writeCommandStderr(stderr io.Writer, err error) {
	if text := proc.Stderr(err); text != "" {
		fmt.Fprint(stderr, text)
	}
}

func (r *runner) readPRState(pr int) (string, error) {
	var view struct {
		State string `json:"state"`
	}
	if err := gh.RunJSON(
		r.ctx,
		r.ghRunner,
		&view,
		"pr",
		"view",
		strconv.Itoa(pr),
		"--json",
		"state",
	); err != nil {
		return "", err
	}
	return view.State, nil
}

func (r *runner) loadPR(pr int) (string, bool) {
	state, err := r.readPRState(pr)
	if err != nil {
		writeCommandStderr(r.stderr, err)
	}
	switch state {
	case stateMerged:
		fmt.Fprintf(r.stdout, "enqueue-pr: PR #%d is already merged\n", pr)
		return stateMerged, false
	case stateClosed:
		fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d is closed\n", pr)
		// gomutants:disable-next-line RETURN_ZERO reason="callers only compare the state with MERGED, so the closed state value is not read"
		return stateClosed, false
	case stateOpen:
		// gomutants:disable-next-line RETURN_ZERO reason="callers ignore the state when ready is true"
		return stateOpen, true
	default:
		fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d is in an unexpected state: %s\n", pr, state)
		// gomutants:disable-next-line RETURN_ZERO reason="callers compare the state with MERGED, and the default case is never MERGED"
		return state, false
	}
}

func (r *runner) reportTerminalWaitState(pr int) bool {
	state, err := r.readPRState(pr)
	if err != nil || state == stateOpen {
		return false
	}
	switch state {
	case stateMerged:
		fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d was merged while waiting for its checks\n", pr)
	case stateClosed:
		fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d was closed while waiting for its checks\n", pr)
	default:
		fmt.Fprintf(
			r.stderr,
			"enqueue-pr: PR #%d was in an unexpected state while waiting for its checks: %s\n",
			pr,
			state,
		)
	}
	return true
}

func (r *runner) headCommit(pr int) string {
	head, _ := gh.PullRequestHead(r.ctx, r.ghRunner, pr)
	return head
}

func (r *runner) refuseIfConflicted(pr int) bool {
	var view struct {
		Mergeable        string `json:"mergeable"`
		MergeStateStatus string `json:"mergeStateStatus"`
	}
	if err := gh.RunJSON(
		r.ctx,
		r.ghRunner,
		&view,
		"pr",
		"view",
		strconv.Itoa(pr),
		"--json",
		"mergeable,mergeStateStatus",
	); err != nil {
		return r.ctx.Err() == nil
	}
	combined := view.Mergeable + " " + view.MergeStateStatus
	if strings.HasPrefix(combined, "CONFLICTING") || strings.HasSuffix(combined, "DIRTY") {
		fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d has merge conflicts; rebase it before enqueueing\n", pr)
		return false
	}
	return true
}

func (r *runner) refuseIfChangesRequested(pr int) bool {
	var decisionView struct {
		ReviewDecision string `json:"reviewDecision"`
	}
	if err := gh.RunJSON(
		r.ctx,
		r.ghRunner,
		&decisionView,
		"pr",
		"view",
		strconv.Itoa(pr),
		"--json",
		"reviewDecision",
	); err != nil {
		fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d: could not read its review decision; not enqueueing\n", pr)
		return false
	}
	if decisionView.ReviewDecision != decisionChangesRequested {
		return true
	}
	requesters := r.requestingReviewers(pr)
	if requesters != "" {
		fmt.Fprintf(
			r.stderr,
			"enqueue-pr: PR #%d has a CHANGES_REQUESTED review from %s; resolve the addressed threads and request a re-review before enqueueing\n",
			pr,
			requesters,
		)
	} else {
		fmt.Fprintf(
			r.stderr,
			"enqueue-pr: PR #%d has a CHANGES_REQUESTED review; resolve the addressed threads and request a re-review before enqueueing\n",
			pr,
		)
	}
	return false
}

func (r *runner) requestingReviewers(pr int) string {
	var reviewsView struct {
		Reviews []struct {
			Author struct {
				Login string `json:"login"`
			} `json:"author"`
			State       string `json:"state"`
			SubmittedAt string `json:"submittedAt"`
		} `json:"reviews"`
	}
	if err := gh.RunJSON(
		r.ctx,
		r.ghRunner,
		&reviewsView,
		"pr",
		"view",
		strconv.Itoa(pr),
		"--json",
		"reviews",
	); err != nil {
		return ""
	}
	type effectiveReview struct {
		state       string
		submittedAt string
	}
	latest := map[string]effectiveReview{}
	for _, review := range reviewsView.Reviews {
		if review.State != decisionApproved && review.State != decisionChangesRequested {
			continue
		}
		login := review.Author.Login
		current := latest[login]
		if review.SubmittedAt >= current.submittedAt {
			latest[login] = effectiveReview{state: review.State, submittedAt: review.SubmittedAt}
		}
	}
	var requesters []string
	for _, login := range slices.Sorted(maps.Keys(latest)) {
		review := latest[login]
		if review.state == decisionChangesRequested {
			requesters = append(requesters, login+" at "+review.submittedAt)
		}
	}
	return strings.Join(requesters, ", ")
}

func (r *runner) refuseIfUnreviewed(pr int) bool {
	var output strings.Builder
	status := r.gate(
		r.ctx,
		prreview.GateOptions{PullRequest: pr, ExpectedHead: ""},
		r.gateDeps,
		&output,
		&output,
	)
	if status == 0 {
		if strings.Contains(output.String(), ": warning: ") {
			fmt.Fprintln(r.stderr, strings.TrimRight(output.String(), "\n"))
		}
		return r.ctx.Err() == nil
	}
	if r.ctx.Err() != nil {
		return false
	}
	fmt.Fprintln(r.stderr, strings.TrimRight(output.String(), "\n"))
	fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d: not enqueueing; the review gate names what is missing\n", pr)
	return false
}

func (r *runner) watchChecks(pr int) (string, bool) {
	for range watchAttempts {
		head, finished, ok := r.watchAttempt(pr)
		if finished {
			return head, ok
		}
	}
	return r.giveUpWatching(pr)
}

func (r *runner) watchChecksOnBase(pr int, base string, stackNumber int) (string, bool) {
	for range watchAttempts {
		head, finished, ok := r.watchAttemptOnBase(pr, base, false, stackNumber)
		if finished {
			return head, ok
		}
	}
	return r.giveUpWatching(pr)
}

func (r *runner) giveUpWatching(pr int) (string, bool) {
	fmt.Fprintf(
		r.stderr,
		"enqueue-pr: PR #%d: gave up after %d watches; its head, base, or checks kept changing\n",
		pr,
		watchAttempts,
	)
	return "", false
}

type snapshotAction int

const (
	snapshotReady snapshotAction = iota
	snapshotRetry
	snapshotRetryTemporary
	snapshotFail
)

type watchRefsAction int

const (
	watchRefsStable watchRefsAction = iota
	watchRefsRetryAttempt
	watchRefsFail
)

func (r *runner) watchAttempt(pr int) (string, bool, bool) {
	base, ok := r.readWatchBase(pr)
	if !ok {
		return "", true, false
	}
	return r.watchAttemptOnBase(pr, base, true, 0)
}

func (r *runner) watchAttemptOnBase(
	pr int,
	base string,
	trackBase bool,
	stackNumber int,
) (string, bool, bool) {
	headBefore, ok := r.readWatchHead(pr)
	if !ok {
		return "", true, false
	}
	retryAttempts := 0
	for {
		if !r.refuseIfConflicted(pr) {
			return "", true, false
		}
		snapshot, action := r.acquireSnapshot(pr, base, &retryAttempts)
		switch action {
		case snapshotFail:
			return "", true, false
		case snapshotRetryTemporary:
			continue
		case snapshotRetry, snapshotReady:
		}
		headNow, refsAction := r.verifyWatchRefs(pr, headBefore, base, trackBase, stackNumber)
		switch refsAction {
		case watchRefsRetryAttempt:
			// gomutants:disable-next-line RETURN_TRUE reason="ok is ignored when finished is false"
			return "", false, false
		case watchRefsFail:
			return "", true, false
		case watchRefsStable:
		}
		if action == snapshotRetry {
			continue
		}
		switch snapshot.Required {
		case checks.RequiredPending:
			if r.reportTerminalWaitState(pr) {
				return "", true, false
			}
			if !r.sleep(r.options.RetryDelay) {
				return "", true, false
			}
		case checks.RequiredFail:
			return r.settleFailedAttempt(pr, headBefore, base, snapshot.FailedRequired, trackBase)
		case checks.RequiredPass:
			return headNow, true, true
		}
	}
}

func (r *runner) readWatchBase(pr int) (string, bool) {
	base, err, ok := r.readTemporaryRef(func() (string, error) {
		return gh.PullRequestBase(r.ctx, r.ghRunner, pr)
	})
	if !ok || r.ctx.Err() != nil {
		return "", false
	}
	// PullRequestBase returns an empty base on error, so errors enter here too.
	if base == "" {
		if err != nil {
			writeCommandStderr(r.stderr, err)
		}
		fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d: could not read its base branch\n", pr)
		return "", false
	}
	return base, true
}

func (r *runner) readWatchHead(pr int) (string, bool) {
	head, err, ok := r.readTemporaryRef(func() (string, error) {
		return gh.PullRequestHead(r.ctx, r.ghRunner, pr)
	})
	if !ok || r.ctx.Err() != nil {
		return "", false
	}
	if err != nil {
		if temporarySnapshotReadError(err) {
			writeCommandStderr(r.stderr, err)
			fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d: could not read its head commit\n", pr)
			return "", false
		}
		return "", true
	}
	return head, true
}

// readTemporaryRef runs a GitHub ref read, retrying temporary HTTP failures up
// to waitForChecksAttempts times with RetryDelay between attempts. The returned
// ok is false when the context ended or a retry sleep was interrupted.
func (r *runner) readTemporaryRef(read func() (string, error)) (string, error, bool) {
	for attempt := 0; ; attempt++ {
		value, err := read()
		if r.ctx.Err() != nil {
			return "", err, false
		}
		if err == nil || !temporarySnapshotReadError(err) {
			return value, err, true
		}
		if attempt >= waitForChecksAttempts {
			return "", err, true
		}
		if !r.sleep(r.options.RetryDelay) {
			return "", err, false
		}
	}
}

func (r *runner) acquireSnapshot(pr int, base string, retryAttempts *int) (checks.Snapshot, snapshotAction) {
	snapshot, err := r.monitor.Snapshot(r.ctx, pr, base)
	if r.ctx.Err() != nil {
		return checks.Snapshot{}, snapshotFail
	}
	if err == nil {
		*retryAttempts = 0
		// gomutants:disable-next-line RETURN_ZERO reason="snapshotReady is the zero snapshotAction value, so *new(snapshotAction) equals snapshotReady"
		return snapshot, snapshotReady
	}
	noChecks := strings.Contains(err.Error(), "no checks reported")
	temporary := temporarySnapshotReadError(err)
	if !noChecks && !temporary {
		writeCommandStderr(r.stderr, err)
		fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d: could not read its required checks\n", pr)
		return checks.Snapshot{}, snapshotFail
	}
	if r.reportTerminalWaitState(pr) {
		return checks.Snapshot{}, snapshotFail
	}
	*retryAttempts++
	if *retryAttempts > waitForChecksAttempts {
		if temporary {
			writeCommandStderr(r.stderr, err)
		}
		fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d: could not read its required checks\n", pr)
		return checks.Snapshot{}, snapshotFail
	}
	if !r.sleep(r.options.RetryDelay) {
		return checks.Snapshot{}, snapshotFail
	}
	if temporary && !noChecks {
		return checks.Snapshot{}, snapshotRetryTemporary
	}
	return checks.Snapshot{}, snapshotRetry
}

// temporarySnapshotReadError reports whether a failed GitHub read is worth
// retrying: a gh command that exited with a transient HTTP status (a 5xx, 408,
// or 429). Client errors, malformed output, and missing configuration are
// permanent.
func temporarySnapshotReadError(err error) bool {
	procErr, ok := errors.AsType[*proc.Error](err)
	if !ok {
		return false
	}
	message := procErr.Stderr
	for {
		_, after, found := strings.Cut(message, "HTTP ")
		if !found {
			return false
		}
		message = after
		code, digits := 0, 0
		for digits < 3 && digits < len(message) &&
			message[digits] >= '0' && message[digits] <= '9' {
			code = code*10 + int(message[digits]-'0')
			digits++
		}
		if digits == 3 {
			return code == 408 || code == 429 || (code >= 500 && code <= 599)
		}
	}
}

func (r *runner) verifyWatchRefs(
	pr int,
	headBefore, base string,
	trackBase bool,
	stackNumber int,
) (string, watchRefsAction) {
	headNow, ok := r.readWatchHead(pr)
	if !ok {
		return "", watchRefsFail
	}
	if headNow == "" || headNow != headBefore {
		r.reportMovedHead(pr, headNow)
		if !r.refuseIfConflicted(pr) {
			return "", watchRefsFail
		}
		return "", watchRefsRetryAttempt
	}
	action := watchRefsStable
	switch {
	case trackBase:
		action = r.verifyTrackedBase(pr, base)
	case stackNumber != 0:
		action = r.verifyNativeStackBase(stackNumber, base)
	}
	if action != watchRefsStable {
		return "", action
	}
	// gomutants:disable-next-line RETURN_ZERO reason="watchRefsStable is the zero watchRefsAction value, so *new(watchRefsAction) equals watchRefsStable"
	return headNow, watchRefsStable
}

func (r *runner) verifyTrackedBase(pr int, base string) watchRefsAction {
	baseNow, err, ok := r.readTemporaryRef(func() (string, error) {
		return gh.PullRequestBase(r.ctx, r.ghRunner, pr)
	})
	if !ok || r.ctx.Err() != nil {
		return watchRefsFail
	}
	// PullRequestBase returns an empty base on error, so errors enter here too.
	if baseNow == "" {
		if err != nil {
			writeCommandStderr(r.stderr, err)
		}
		fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d: could not read its base branch\n", pr)
		return watchRefsFail
	}
	if baseNow != base {
		fmt.Fprintf(
			r.stdout,
			"enqueue-pr: PR #%d: its base moved to %s; waiting on the new base\n",
			pr,
			baseNow,
		)
		return watchRefsRetryAttempt
	}
	// gomutants:disable-next-line RETURN_ZERO reason="watchRefsStable is the zero watchRefsAction value, so *new(watchRefsAction) equals watchRefsStable"
	return watchRefsStable
}

func (r *runner) settleFailedAttempt(
	pr int,
	headBefore, base string,
	failed []string,
	trackBase bool,
) (string, bool, bool) {
	fmt.Fprintf(
		r.stderr,
		"enqueue-pr: PR #%d: required checks failed: %s\n",
		pr,
		strings.Join(failed, ","),
	)
	if r.reportTerminalWaitState(pr) {
		return "", true, false
	}
	if !r.sleep(r.options.SettleDelay) {
		return "", true, false
	}
	headAfter := r.headCommit(pr)
	if headAfter == "" || headAfter != headBefore {
		r.reportMovedHead(pr, headAfter)
		if !r.refuseIfConflicted(pr) {
			return "", true, false
		}
		// gomutants:disable-next-line RETURN_TRUE reason="ok is ignored when finished is false"
		return "", false, false
	}
	if trackBase {
		switch r.verifySettleBase(pr, base) {
		case watchRefsFail:
			// gomutants:disable-next-line RETURN_TRUE reason="the canceled context fails the next preflight refusal either way, so ok is unobservable"
			return "", true, false
		case watchRefsRetryAttempt:
			// gomutants:disable-next-line RETURN_TRUE reason="ok is ignored when finished is false"
			return "", false, false
		case watchRefsStable:
		}
	}
	confirm, err := r.monitor.Snapshot(r.ctx, pr, base)
	if r.ctx.Err() != nil {
		// gomutants:disable-next-line RETURN_TRUE reason="the canceled context fails the next preflight refusal either way, so ok is unobservable"
		return "", true, false
	}
	if err != nil {
		writeCommandStderr(r.stderr, err)
		fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d: could not read its required checks\n", pr)
		return "", true, false
	}
	if confirm.Required == checks.RequiredFail {
		fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d checks did not pass\n", pr)
		return "", true, false
	}
	fmt.Fprintf(r.stdout, "enqueue-pr: PR #%d: its checks changed after the watch; watching again\n", pr)
	if !r.refuseIfConflicted(pr) {
		return "", true, false
	}
	// gomutants:disable-next-line RETURN_TRUE reason="ok is ignored when finished is false"
	return "", false, false
}

func (r *runner) verifySettleBase(pr int, base string) watchRefsAction {
	baseAfter, err := gh.PullRequestBase(r.ctx, r.ghRunner, pr)
	if r.ctx.Err() != nil {
		return watchRefsFail
	}
	// PullRequestBase returns an empty base on error, so errors enter here too.
	if baseAfter == "" {
		if err != nil {
			writeCommandStderr(r.stderr, err)
		}
		fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d: could not read its base branch\n", pr)
		return watchRefsFail
	}
	if baseAfter != base {
		fmt.Fprintf(
			r.stdout,
			"enqueue-pr: PR #%d: its base moved to %s; waiting on the new base\n",
			pr,
			baseAfter,
		)
		return watchRefsRetryAttempt
	}
	// gomutants:disable-next-line RETURN_ZERO reason="watchRefsStable is the zero watchRefsAction value, so *new(watchRefsAction) equals watchRefsStable"
	return watchRefsStable
}

func (r *runner) reportMovedHead(pr int, headAfter string) {
	displayHead := headAfter
	if displayHead == "" {
		displayHead = "?"
	}
	fmt.Fprintf(
		r.stdout,
		"enqueue-pr: PR #%d: its head moved to %s; watching the new commit\n",
		pr,
		displayHead,
	)
}

func (r *runner) requestAsyncMerge(pr int, head string) (string, error) {
	output, err := r.ghRunner.Run(
		r.ctx,
		"api",
		"-X",
		"PUT",
		fmt.Sprintf("repos/{owner}/{repo}/pulls/%d/merge-async", pr),
		"-H",
		"X-GitHub-Api-Version: "+r.apiVersion(),
		"-f",
		"merge_action=merge_queue",
		"-f",
		"sha="+head,
	)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(output) == "" {
		return "", nil
	}
	var response struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal([]byte(output), &response); err != nil {
		return "", err
	}
	return response.Status, nil
}

func (r *runner) prepareHead(pr int) (string, bool) {
	return r.prepareHeadOnBase(pr, "", 0)
}

func (r *runner) prepareHeadOnBase(pr int, base string, stackNumber int) (string, bool) {
	if r.options.Force {
		fmt.Fprintf(r.stdout, "enqueue-pr: PR #%d: skipping check wait (--force)\n", pr)
		return r.headCommit(pr), true
	}
	fmt.Fprintf(r.stdout, "enqueue-pr: PR #%d: waiting for checks\n", pr)
	if base != "" {
		return r.watchChecksOnBase(pr, base, stackNumber)
	}
	return r.watchChecks(pr)
}

type enqueueOutcome int

const (
	// gomutants:disable-next-line ARITHMETIC_BASE,INTEGER_DECREMENT,INTEGER_INCREMENT reason="the enum values are only compared by constant identity; any distinct numbering behaves identically"
	enqueueFailed enqueueOutcome = iota + 1
	enqueueQueued
	enqueueAlreadyMerged
)

// preflightPR runs the read-only enqueue preflights: it loads the PR, refuses a
// reviewed, unreviewed, or conflicted PR, and waits for its required checks
// unless --force. It returns the pinned head and an outcome of
// enqueueAlreadyMerged, or enqueueFailed when a preflight refused. It never
// mutates the PR, so a caller that retargets the PR first can run this before
// the retarget and leave the base untouched on refusal.
func (r *runner) preflightPR(pr int) (string, enqueueOutcome) {
	if outcome := r.resolvePR(pr); outcome != enqueueQueued {
		return "", outcome
	}
	head, ready := r.prepareHead(pr)
	if !ready {
		return "", enqueueFailed
	}
	if !r.refuseIfConflicted(pr) {
		return "", enqueueFailed
	}
	return r.recheckDecisions(pr, head)
}

// resolvePR loads the PR and refuses one that is not open, has an outstanding
// change request, or lacks the review the gate requires. It does not touch
// merge conflicts or the required checks.
func (r *runner) resolvePR(pr int) enqueueOutcome {
	fmt.Fprintf(r.stdout, "enqueue-pr: PR #%d: resolving\n", pr)
	state, ready := r.loadPR(pr)
	if !ready {
		if state == "MERGED" {
			return enqueueAlreadyMerged
		}
		return enqueueFailed
	}
	if !r.refuseIfChangesRequested(pr) {
		return enqueueFailed
	}
	if r.options.SkipReviewGate {
		fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d: skipping review gate (--skip-review-gate)\n", pr)
	} else if !r.refuseIfUnreviewed(pr) {
		return enqueueFailed
	}
	// gomutants:disable-next-line RETURN_ZERO reason="zero is distinct from enqueueFailed and enqueueAlreadyMerged, so callers take the same ready path"
	return enqueueQueued
}

// recheckDecisions re-reads the review decision and the review gate after a
// wait and pins the head they were checked against.
func (r *runner) recheckDecisions(pr int, head string) (string, enqueueOutcome) {
	if !r.refuseIfChangesRequested(pr) {
		return "", enqueueFailed
	}
	if !r.options.SkipReviewGate && !r.refuseIfUnreviewed(pr) {
		return "", enqueueFailed
	}
	if head == "" {
		fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d: could not read its head commit\n", pr)
		return "", enqueueFailed
	}
	// gomutants:disable-next-line RETURN_ZERO reason="zero is distinct from enqueueFailed and enqueueAlreadyMerged, so callers take the same ready path"
	return head, enqueueQueued
}

// enqueuePR requests the async merge for a PR that already passed its
// preflight, given the pinned head commit.
func (r *runner) enqueuePR(pr int, head string) enqueueOutcome {
	fmt.Fprintf(r.stdout, "enqueue-pr: PR #%d: enqueueing\n", pr)
	status, err := r.requestAsyncMerge(pr, head)
	if err != nil {
		writeCommandStderr(r.stderr, err)
		fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d: enqueue request failed (its required checks must have passed)\n", pr)
		return enqueueFailed
	}
	if status == "" {
		status = "queued"
	}
	fmt.Fprintf(r.stdout, "enqueue-pr: PR #%d: enqueued (%s)\n", pr, status)
	r.carryBackportMarker(pr)
	// gomutants:disable-next-line RETURN_ZERO reason="callers only test for enqueueFailed, and zero is distinct from it, so the queued outcome is equivalent"
	return enqueueQueued
}

func (r *runner) carryBackportMarker(pr int) {
	if r.ctx.Err() != nil {
		return
	}
	var view struct {
		ClosingIssuesReferences []struct {
			Number int `json:"number"`
		} `json:"closingIssuesReferences"`
	}
	if err := gh.RunJSON(
		r.ctx,
		r.ghRunner,
		&view,
		"pr",
		"view",
		strconv.Itoa(pr),
		"--json",
		"closingIssuesReferences",
	); err != nil {
		return
	}
	for _, reference := range view.ClosingIssuesReferences {
		var labelsView struct {
			Labels []gh.Label `json:"labels"`
		}
		if err := gh.RunJSON(
			r.ctx,
			r.ghRunner,
			&labelsView,
			"issue",
			"view",
			strconv.Itoa(reference.Number),
			"--json",
			"labels",
		); err != nil {
			continue
		}
		if !hasLabel(labelsView.Labels, "needs-backport") {
			continue
		}
		if _, err := r.ghRunner.Run(
			r.ctx,
			"pr",
			"edit",
			strconv.Itoa(pr),
			"--add-label",
			"needs-backport",
		); err != nil {
			writeCommandStderr(r.stderr, err)
			fmt.Fprintf(
				r.stderr,
				"enqueue-pr: PR #%d: could not copy the marker; the issue label still governs the audit\n",
				pr,
			)
			return
		}
		fmt.Fprintf(
			r.stdout,
			"enqueue-pr: PR #%d: marked needs-backport (a backport PR will be opened by the backport audit)\n",
			pr,
		)
		return
	}
}

func hasLabel(labels []gh.Label, name string) bool {
	for _, label := range labels {
		if label.Name == name {
			return true
		}
	}
	return false
}

func (r *runner) mergeQueueFields(pr int) (string, bool, error) {
	var response struct {
		Data struct {
			Repository struct {
				PullRequest struct {
					State          string `json:"state"`
					IsInMergeQueue bool   `json:"isInMergeQueue"`
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := gh.GraphQLJSON(
		r.ctx,
		r.ghRunner,
		&response,
		mergeQueueQuery,
		gh.TypedVar("owner", "{owner}"),
		gh.TypedVar("name", "{repo}"),
		gh.TypedVar("n", strconv.Itoa(pr)),
	); err != nil {
		// gomutants:disable-next-line RETURN_TRUE reason="callers ignore the queued flag when err is non-nil"
		return "", false, err
	}
	pull := response.Data.Repository.PullRequest
	return pull.State, pull.IsInMergeQueue, nil
}

type queuePoll struct {
	allMerged bool
	queuedAny bool
	moved     bool
}

type queueWaitState struct {
	lastStates []string
	admitted   bool
	stalled    int
	polls      int
}

func (r *runner) waitMergedAll(members []int) bool {
	//exhaustruct:ignore // stalled starts at zero and resets on the first admitted poll
	state := &queueWaitState{
		lastStates: make([]string, len(members)),
		admitted:   false,
		polls:      0,
	}
	admitAfter := r.options.AdmitPolls
	fmt.Fprintln(r.stdout, "enqueue-pr: waiting for the merge queue")
	for {
		state.polls++
		poll, ok := r.pollQueueMembers(members, state.lastStates)
		if !ok {
			return false
		}
		if poll.allMerged {
			r.reportQueueMerged(members)
			return true
		}
		if done := r.checkQueueProgress(members, poll, admitAfter, state); done {
			return false
		}
		if !r.sleep(r.options.PollDelay) {
			return false
		}
	}
}

func (r *runner) pollQueueMembers(members []int, lastStates []string) (queuePoll, bool) {
	mergedCount := 0
	queuedAny := false
	moved := false
	for index, member := range members {
		state, queued, err := r.mergeQueueFields(member)
		if err != nil {
			if r.ctx.Err() == nil {
				writeCommandStderr(r.stderr, err)
				fmt.Fprintf(
					r.stderr,
					"enqueue-pr: PR #%d: could not read its state while it waits in the queue\n",
					member,
				)
			}
			// gomutants:disable-next-line RETURN_ZERO reason="all fields are already the zero queuePoll"
			return queuePoll{allMerged: false, queuedAny: false, moved: false}, false
		}
		switch state {
		case stateMerged:
			mergedCount++
		case stateClosed:
			fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d was closed while it waited in the merge queue\n", member)
			// gomutants:disable-next-line RETURN_ZERO reason="all fields are already the zero queuePoll"
			return queuePoll{allMerged: false, queuedAny: false, moved: false}, false
		}
		if queued {
			queuedAny = true
		}
		if lastStates[index] != state {
			moved = true
		}
		lastStates[index] = state
	}
	return queuePoll{
		allMerged: mergedCount == len(members),
		queuedAny: queuedAny,
		moved:     moved,
	}, true
}

func (r *runner) checkQueueProgress(
	members []int,
	poll queuePoll,
	admitAfter int,
	state *queueWaitState,
) bool {
	if poll.queuedAny {
		state.admitted = true
	}
	if state.admitted {
		if poll.queuedAny || poll.moved {
			state.stalled = 0
		} else {
			state.stalled++
		}
		if state.stalled >= dropStallPolls {
			r.reportQueueDropped(members)
			return true
		}
		return false
	}
	if state.polls <= admitAfter {
		return false
	}
	r.reportAdmissionTimeout(members, admitAfter)
	return true
}

func (r *runner) reportQueueMerged(members []int) {
	if len(members) == 1 {
		fmt.Fprintf(r.stdout, "enqueue-pr: PR #%d: merged\n", members[0])
		return
	}
	fmt.Fprintln(r.stdout, "enqueue-pr: stack: merged")
}

func (r *runner) reportQueueDropped(members []int) {
	if len(members) == 1 {
		fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d was dropped from the merge queue\n", members[0])
		return
	}
	fmt.Fprintln(r.stderr, "enqueue-pr: the stack was dropped from the merge queue")
}

func (r *runner) reportAdmissionTimeout(members []int, admitAfter int) {
	if len(members) == 1 {
		fmt.Fprintf(
			r.stderr,
			"enqueue-pr: PR #%d: the merge queue did not admit it within %d polls; re-run once it is queued\n",
			members[0],
			admitAfter,
		)
		return
	}
	fmt.Fprintf(
		r.stderr,
		"enqueue-pr: the merge queue did not admit the stack within %d polls; re-run once it is queued\n",
		admitAfter,
	)
}

// stackMemberBase validates a manual-stack member's base against the previous
// PR's head and the default branch, and returns the base branch it must be
// retargeted from. An empty string reports that no retarget is needed (the
// member already sits on the default branch).
func (r *runner) stackMemberBase(pr int, defaultBranch, previousHead string) (string, bool) {
	var view struct {
		BaseRefName string `json:"baseRefName"`
	}
	if err := gh.RunJSON(
		r.ctx,
		r.ghRunner,
		&view,
		"pr",
		"view",
		strconv.Itoa(pr),
		"--json",
		"baseRefName",
	); err != nil {
		writeCommandStderr(r.stderr, err)
		fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d: could not read its base branch\n", pr)
		return "", false
	}
	base := view.BaseRefName
	if base == "" {
		fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d: could not read its base branch\n", pr)
		return "", false
	}
	if base == defaultBranch {
		return "", true
	}
	if base == previousHead {
		return base, true
	}
	fmt.Fprintf(
		r.stderr,
		"enqueue-pr: PR #%d is based on %s, which is not the previous PR in the stack; land that first\n",
		pr,
		base,
	)
	return "", false
}

func (r *runner) setBase(pr int, base, detail string) error {
	return r.setBaseWithContext(r.ctx, pr, base, detail)
}

func (r *runner) setBaseWithContext(ctx context.Context, pr int, base, detail string) error {
	if _, err := r.ghRunner.Run(
		ctx,
		"pr",
		"edit",
		strconv.Itoa(pr),
		"--base",
		base,
	); err != nil {
		writeCommandStderr(r.stderr, err)
		fmt.Fprintf(
			r.stderr,
			"enqueue-pr: PR #%d: %s; not enqueueing it on %s\n",
			pr,
			detail,
			base,
		)
		return err
	}
	return nil
}

// retargetRestore puts a retargeted member back on its original base after a
// later step failed, so a refused enqueue does not leave its base changed. It
// runs on a fresh bounded context so cancellation still restores the base.
func (r *runner) retargetRestore(pr int, originalBase string) {
	restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), retargetRestoreTimeout)
	defer cancel()
	if err := r.setBaseWithContext(restoreCtx, pr, originalBase, "restoring the original base failed"); err != nil {
		fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d: could not restore base %s\n", pr, originalBase)
	}
}

// recheckLanding repeats the landing checks on a retargeted PR's new base:
// review decision, review gate, conflicts, and required checks. It returns the
// head verified after the wait so the enqueue request submits that commit.
func (r *runner) recheckLanding(pr int) (string, bool) {
	if outcome := r.resolvePR(pr); outcome != enqueueQueued {
		return "", false
	}
	if !r.refuseIfConflicted(pr) {
		return "", false
	}
	head, ready := r.prepareHead(pr)
	if !ready {
		return "", false
	}
	if !r.refuseIfChangesRequested(pr) {
		return "", false
	}
	if !r.refuseIfUnreviewed(pr) {
		return "", false
	}
	if head == "" {
		fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d: could not read its head commit\n", pr)
		return "", false
	}
	return head, true
}

func (r *runner) readHeadRefName(pr int) (string, error) {
	var headView struct {
		HeadRefName string `json:"headRefName"`
	}
	if err := gh.RunJSON(
		r.ctx,
		r.ghRunner,
		&headView,
		"pr",
		"view",
		strconv.Itoa(pr),
		"--json",
		"headRefName",
	); err != nil {
		writeCommandStderr(r.stderr, err)
		return "", err
	}
	return headView.HeadRefName, nil
}

// landStackMember lands one manual-stack PR: read-only preflight, retarget if
// needed, enqueue, and wait for the merge. It restores the original base when
// a step after the retarget fails. A retargetable member is first checked
// without watching its required checks, which still belong to the predecessor
// branch until the base changes.
func (r *runner) landStackMember(pr int, defaultBranch, previousHead string) (string, bool) {
	originalBase, ok := r.stackMemberBase(pr, defaultBranch, previousHead)
	if !ok {
		return "", false
	}
	head := ""
	var outcome enqueueOutcome
	if originalBase != "" {
		outcome = r.preflightBeforeRetarget(pr)
	} else {
		head, outcome = r.preflightPR(pr)
	}
	if outcome == enqueueFailed {
		return "", false
	}
	if outcome == enqueueAlreadyMerged {
		headRefName, err := r.readHeadRefName(pr)
		return headRefName, err == nil
	}
	if originalBase != "" {
		fmt.Fprintf(r.stdout, "enqueue-pr: PR #%d: retargeting from %s to %s\n", pr, originalBase, defaultBranch)
		if err := r.setBase(pr, defaultBranch, "retargeting to "+defaultBranch+" failed"); err != nil {
			r.retargetRestore(pr, originalBase)
			return "", false
		}
		verifiedHead, ready := r.recheckLanding(pr)
		if !ready {
			r.retargetRestore(pr, originalBase)
			return "", false
		}
		head = verifiedHead
	}
	fail := func() (string, bool) {
		if originalBase != "" {
			r.retargetRestore(pr, originalBase)
		}
		return "", false
	}
	headRefName, err := r.readHeadRefName(pr)
	if err != nil {
		return fail()
	}
	if r.enqueuePR(pr, head) == enqueueFailed {
		return fail()
	}
	if !r.waitMergedAll([]int{pr}) {
		return fail()
	}
	return headRefName, true
}

// preflightBeforeRetarget checks a stack member before its base changes: its
// state, outstanding change request, review, and conflicts, without watching
// required checks.
func (r *runner) preflightBeforeRetarget(pr int) enqueueOutcome {
	if outcome := r.resolvePR(pr); outcome != enqueueQueued {
		return outcome
	}
	if !r.refuseIfConflicted(pr) {
		return enqueueFailed
	}
	// gomutants:disable-next-line RETURN_ZERO reason="zero is distinct from enqueueFailed and enqueueAlreadyMerged, so callers take the same ready path"
	return enqueueQueued
}

func (r *runner) runStack(prs []int) int {
	var repoView struct {
		DefaultBranchRef struct {
			Name string `json:"name"`
		} `json:"defaultBranchRef"`
	}
	if err := gh.RunJSON(
		r.ctx,
		r.ghRunner,
		&repoView,
		"repo",
		"view",
		"--json",
		"defaultBranchRef",
	); err != nil {
		writeCommandStderr(r.stderr, err)
		return proc.ExitStatus(err)
	}
	defaultBranch := repoView.DefaultBranchRef.Name
	previousHead := ""
	for _, pr := range prs {
		headRefName, ok := r.landStackMember(pr, defaultBranch, previousHead)
		if !ok {
			return 1
		}
		previousHead = headRefName
	}
	fmt.Fprintf(r.stdout, "enqueue-pr: stack landed: %s\n", joinPullRequests(prs))
	return 0
}

func (r *runner) nativeStackNumber(pr int) (int, bool, error) {
	var view struct {
		Stack *struct {
			Number *int `json:"number"`
		} `json:"stack"`
	}
	if err := gh.RunJSON(
		r.ctx,
		r.ghRunner,
		&view,
		"api",
		fmt.Sprintf("repos/{owner}/{repo}/pulls/%d", pr),
	); err != nil {
		return 0, false, err
	}
	if view.Stack == nil || view.Stack.Number == nil {
		return 0, false, nil
	}
	return *view.Stack.Number, true, nil
}

func (r *runner) nativeStackPendingMembers(stackNumber int) ([]int, string, bool) {
	var stack struct {
		Base *struct {
			Ref *string `json:"ref"`
		} `json:"base"`
		PullRequests *[]struct {
			Number   *int    `json:"number"`
			State    *string `json:"state"`
			MergedAt string  `json:"merged_at"`
		} `json:"pull_requests"`
	}
	if err := gh.RunJSON(
		r.ctx,
		r.ghRunner,
		&stack,
		"api",
		fmt.Sprintf("repos/{owner}/{repo}/stacks/%d", stackNumber),
	); err != nil {
		writeCommandStderr(r.stderr, err)
		r.reportStackMembersReadFailure(stackNumber)
		return nil, "", false
	}
	if stack.PullRequests == nil {
		r.reportStackMembersReadFailure(stackNumber)
		return nil, "", false
	}
	members := make([]int, 0, len(*stack.PullRequests))
	for _, member := range *stack.PullRequests {
		if member.Number == nil || *member.Number <= 0 || member.State == nil || *member.State == "" {
			r.reportStackMembersReadFailure(stackNumber)
			return nil, "", false
		}
		number := *member.Number
		state := *member.State
		if state == "closed" && member.MergedAt == "" {
			fmt.Fprintf(
				r.stderr,
				"enqueue-pr: PR #%d was closed without merging; the stack cannot land\n",
				number,
			)
			return nil, "", false
		}
		if member.MergedAt != "" {
			continue
		}
		members = append(members, number)
	}
	if len(members) == 0 {
		// gomutants:disable-next-line RETURN_ZERO reason="callers only inspect len(members), so a nil slice and an empty slice behave identically"
		return members, "", true
	}
	if stack.Base == nil || stack.Base.Ref == nil || *stack.Base.Ref == "" {
		r.reportStackMembersReadFailure(stackNumber)
		return nil, "", false
	}
	return members, *stack.Base.Ref, true
}

func (r *runner) reportStackMembersReadFailure(stackNumber int) {
	fmt.Fprintf(r.stderr, "enqueue-pr: stack %d: could not read its members\n", stackNumber)
}

func (r *runner) readNativeStackBase(stackNumber int) (string, error) {
	var stack struct {
		Base *struct {
			Ref *string `json:"ref"`
		} `json:"base"`
	}
	if err := gh.RunJSON(
		r.ctx,
		r.ghRunner,
		&stack,
		"api",
		fmt.Sprintf("repos/{owner}/{repo}/stacks/%d", stackNumber),
	); err != nil {
		return "", err
	}
	if stack.Base != nil && stack.Base.Ref != nil {
		return *stack.Base.Ref, nil
	}
	return "", nil
}

func (r *runner) nativeStackBase(stackNumber int) (string, bool) {
	base, err := r.readNativeStackBase(stackNumber)
	if err != nil {
		writeCommandStderr(r.stderr, err)
		fmt.Fprintf(r.stderr, "enqueue-pr: stack %d: could not read its trunk base\n", stackNumber)
		return "", false
	}
	if base == "" {
		fmt.Fprintf(r.stderr, "enqueue-pr: stack %d: could not read its trunk base\n", stackNumber)
		return "", false
	}
	return base, true
}

func (r *runner) verifyNativeStackBase(stackNumber int, base string) watchRefsAction {
	current, err, ok := r.readTemporaryRef(func() (string, error) {
		return r.readNativeStackBase(stackNumber)
	})
	if !ok || r.ctx.Err() != nil {
		return watchRefsFail
	}
	if err != nil {
		writeCommandStderr(r.stderr, err)
		fmt.Fprintf(r.stderr, "enqueue-pr: stack %d: could not read its trunk base\n", stackNumber)
		return watchRefsFail
	}
	if current == "" {
		fmt.Fprintf(r.stderr, "enqueue-pr: stack %d: could not read its trunk base\n", stackNumber)
		return watchRefsFail
	}
	if current != base {
		fmt.Fprintf(
			r.stdout,
			"enqueue-pr: stack %d: its trunk base moved from %s to %s; run the landing again\n",
			stackNumber,
			base,
			current,
		)
		return watchRefsFail
	}
	// gomutants:disable-next-line RETURN_ZERO reason="watchRefsStable is the zero watchRefsAction value, so *new(watchRefsAction) equals watchRefsStable"
	return watchRefsStable
}

func (r *runner) watchNativeMembers(members []int, stackNumber int, base string) ([]string, bool) {
	heads := make([]string, 0, len(members))
	for _, pr := range members {
		fmt.Fprintf(r.stdout, "enqueue-pr: PR #%d: resolving\n", pr)
		if _, ok := r.loadPR(pr); !ok {
			return nil, false
		}
		if !r.refuseIfChangesRequested(pr) {
			return nil, false
		}
		if !r.refuseIfUnreviewed(pr) {
			return nil, false
		}
		head, ready := r.prepareHeadOnBase(pr, base, stackNumber)
		if !ready {
			return nil, false
		}
		if !r.refuseIfConflicted(pr) {
			return nil, false
		}
		if !r.refuseIfChangesRequested(pr) {
			return nil, false
		}
		if head == "" {
			fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d: could not read its head commit\n", pr)
			return nil, false
		}
		heads = append(heads, head)
	}
	return heads, true
}

func (r *runner) verifyNativeMembers(members []int, heads []string) bool {
	for index, pr := range members {
		head := r.headCommit(pr)
		if head == "" {
			fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d: could not read its head commit\n", pr)
			return false
		}
		if head != heads[index] {
			fmt.Fprintf(
				r.stderr,
				"enqueue-pr: PR #%d: its head moved to %s after its watch; run the landing again\n",
				pr,
				head,
			)
			return false
		}
		if !r.refuseIfChangesRequested(pr) {
			return false
		}
		if !r.refuseIfUnreviewed(pr) {
			return false
		}
	}
	return true
}

func (r *runner) landNativeStack(prNumber int) int {
	stackNumber, found, err := r.nativeStackNumber(prNumber)
	if err != nil {
		writeCommandStderr(r.stderr, err)
		fmt.Fprintf(r.stderr, "enqueue-pr: PR #%d: could not read its stack\n", prNumber)
		return 1
	}
	if !found {
		fmt.Fprintf(
			r.stderr,
			"enqueue-pr: PR #%d is not part of a native stack; use --stack for a manual stack\n",
			prNumber,
		)
		return 1
	}
	members, stackBase, ok := r.nativeStackPendingMembers(stackNumber)
	if !ok {
		return 1
	}
	if len(members) == 0 {
		fmt.Fprintf(r.stdout, "enqueue-pr: stack %d is already landed\n", stackNumber)
		return 0
	}
	fmt.Fprintf(r.stdout, "enqueue-pr: stack %d: landing %s\n", stackNumber, joinPullRequests(members))
	heads, watched := r.watchNativeMembers(members, stackNumber, stackBase)
	if !watched {
		return 1
	}
	if !r.verifyNativeMembers(members, heads) {
		return 1
	}
	if r.verifyNativeStackBase(stackNumber, stackBase) != watchRefsStable {
		return 1
	}
	top := members[len(members)-1]
	topHead := heads[len(heads)-1]
	fmt.Fprintf(r.stdout, "enqueue-pr: PR #%d: stack landing request\n", top)
	status, err := r.requestAsyncMerge(top, topHead)
	if err != nil {
		writeCommandStderr(r.stderr, err)
		fmt.Fprintf(
			r.stderr,
			"enqueue-pr: PR #%d: stack landing request failed (its required checks must have passed)\n",
			top,
		)
		return 1
	}
	if status == "" {
		status = "queued"
	}
	fmt.Fprintf(r.stdout, "enqueue-pr: PR #%d: stack landing accepted (%s)\n", top, status)
	if !r.waitMergedAll(members) {
		return 1
	}
	fmt.Fprintf(r.stdout, "enqueue-pr: stack landed: %s\n", joinPullRequests(members))
	return 0
}

func joinPullRequests(pullRequests []int) string {
	parts := make([]string, len(pullRequests))
	for index, pullRequest := range pullRequests {
		parts[index] = strconv.Itoa(pullRequest)
	}
	return strings.Join(parts, " ")
}
