package prreview

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/checks"
	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/git"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

const (
	gatePassExit = 0
	gateFailExit = 1

	gateCoderabbitLogin = "coderabbitai[bot]"
	gateGreptileLogin   = "greptile-apps[bot]"

	sourceCodeRabbit = "coderabbit"
	sourceGreptile   = "greptile"
	sourceDelegated  = "delegated"
	sourceHuman      = "human"
	sourceNone       = "none"

	codecovPatchCheck = "codecov/patch"
)

// codecovPatchReadTimeout bounds each advisory codecov/patch read so a stalled
// gh invocation cannot hold the gate verdict or a wait-for-review poll.
var codecovPatchReadTimeout = 10 * time.Second // gomutants:disable INTEGER_DECREMENT,INTEGER_INCREMENT,ARITHMETIC_BASE reason="a ceiling on a hung advisory read, not a contract; tests set their own"

var (
	reviewRecordMarkerPattern = regexp.MustCompile(
		`^\s*<!--\s*review-record\s+source=(greptile|delegated)\s+sha=([0-9a-f]{40})\s*-->`,
	)
	highRiskPathPattern = regexp.MustCompile(
		`^(internal/sandbox/envsecret/|internal/sandbox/secretbinding/|internal/sandbox/network/|internal/projectguard/|internal/projecttrust/|internal/sandbox/mounts/|internal/sandbox/image/|internal/upgrade/|internal/atomicwrite/|internal/sandbox/state/)`,
	)
)

// GateOptions names the pull request and revision the review gate evaluates.
type GateOptions struct {
	PullRequest  int
	ExpectedHead string
}

// GateResult is the review gate's verdict for one pull request. Exit 0 with
// Detail is a pass, Exit 1 with Clause is a refusal, and anything else prints
// "error".
type GateResult struct {
	Exit   int
	Detail string
	Clause string
}

type gateOutcome struct {
	result GateResult
	lines  []string
}

type reviewSource struct {
	source string
	commit string
	login  string
}

type contentComparison int

const (
	comparisonContentChanged contentComparison = iota
	comparisonCovered
	comparisonUnresolvable
	comparisonUnreadable
)

type gateRun struct {
	ctx                context.Context
	deps               Deps
	options            GateOptions
	head               string
	base               string
	baseOID            string
	baseCommit         string
	changedFiles       int
	permissions        map[string]string
	includeWarnings    bool
	coverageWarningDue bool
}

type sourceAuthorization int

const (
	sourceAuthorized sourceAuthorization = iota
	sourceDenied
	sourcePermissionUnreadable
)

type sourceAssessment struct {
	countingSource     string
	countingCommit     string
	hostedSource       string
	hostedCommit       string
	unresolvable       string
	unresolvableReason string
	unreadable         string
	unreadableReason   string
	reviewed           int
}

// Gate evaluates clauses 2-4 of the landing gate, prints the verdict and, on a
// failure, the next action, and returns the exit status (0 pass, 1 fail). It
// also prints a fail-open advisory warning when codecov/patch is not passing at
// the head.
func Gate(ctx context.Context, options GateOptions, deps Deps, stdout, stderr io.Writer) int {
	run := newGateRun(ctx, options, deps, true)
	outcome := run.evaluate()
	if run.coverageWarningDue {
		if warning := run.codecovPatchWarning(); warning != "" {
			outcome.lines = append(outcome.lines, warning)
		}
	}
	for _, line := range outcome.lines {
		fmt.Fprintln(stdout, line)
	}
	return outcome.result.Exit
}

// EvaluateGate evaluates clauses 2-4 without writing output, for in-process
// callers such as the pr-review-state GATE column.
func EvaluateGate(ctx context.Context, options GateOptions, deps Deps) GateResult {
	return newGateRun(ctx, options, deps, false).evaluate().result
}

func newGateRun(ctx context.Context, options GateOptions, deps Deps, includeWarnings bool) *gateRun {
	deps = deps.withDefaults()
	return &gateRun{
		ctx:        ctx,
		deps:       deps,
		options:    options,
		head:       "",
		base:       "",
		baseOID:    "",
		baseCommit: "",
		// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="evaluate overwrites changedFiles from the PR view before reading it, so the initializer is unobservable"
		changedFiles:       0,
		permissions:        map[string]string{},
		includeWarnings:    includeWarnings,
		coverageWarningDue: false,
	}
}

func (r *gateRun) evaluate() gateOutcome {
	if !git.IsInsideWorkTree(r.ctx, r.deps.Git, ".") {
		return r.fail(
			"review-read-failed",
			"not a git checkout: the gate resolves the reviewed commit in the local object database; run it inside the pull request's worktree",
		)
	}
	var view struct {
		HeadRefOid   string `json:"headRefOid"`
		BaseRefName  string `json:"baseRefName"`
		BaseRefOid   string `json:"baseRefOid"`
		ChangedFiles int    `json:"changedFiles"`
	}
	if err := gh.RunJSON(
		r.ctx,
		r.deps.GH,
		&view,
		"pr",
		"view",
		strconv.Itoa(r.options.PullRequest),
		"--json",
		"headRefOid,baseRefName,baseRefOid,changedFiles",
	); err != nil {
		return r.fail("review-read-failed", "could not read the PR's head and base: "+firstLineError(err))
	}
	r.head = view.HeadRefOid
	r.base = view.BaseRefName
	r.baseOID = view.BaseRefOid
	r.changedFiles = view.ChangedFiles
	if r.head == "" || r.base == "" || r.baseOID == "" {
		return r.fail("review-read-failed", "the PR's head, base, or base commit is empty")
	}
	if r.options.ExpectedHead != "" && r.head != r.options.ExpectedHead {
		return r.fail(
			"review-read-failed",
			fmt.Sprintf(
				"the PR's head is %s, not the expected %s; re-read the pull request and re-run",
				r.head,
				r.options.ExpectedHead,
			),
		)
	}

	files, err := gh.ChangedFiles(r.ctx, r.deps.GH, r.options.PullRequest)
	if err != nil {
		return r.fail("review-read-failed", "could not read the PR's changed files: "+firstLineError(err))
	}
	if len(files) < r.changedFiles {
		return r.fail(
			"review-read-failed",
			fmt.Sprintf(
				"GitHub listed %d of the PR's %d changed files, so the trivial and high-risk clauses cannot be decided from this list",
				len(files),
				r.changedFiles,
			),
		)
	}
	changedPaths := changedFilePaths(files)
	hasCode, err := r.classify(changedPaths)
	if err != nil {
		return r.fail("review-read-failed", "could not classify the PR's changed files: "+firstLineOf(err.Error()))
	}
	if !hasCode {
		return r.pass("trivial: no code change")
	}
	if r.includeWarnings {
		r.coverageWarningDue = true
	}

	runner, err := gh.AccountLogin(r.ctx, r.deps.GH)
	if err != nil {
		return r.fail("review-read-failed", "could not read the account running the gate: "+firstLineError(err))
	}
	if runner == "" {
		return r.fail("review-read-failed", "the account running the gate is empty")
	}
	reviews, err := gh.Reviews(r.ctx, r.deps.GH, r.options.PullRequest)
	if err != nil {
		return r.fail("review-read-failed", "could not read the PR's reviews: "+firstLineError(err))
	}
	comments, err := gh.IssueComments(r.ctx, r.deps.GH, r.options.PullRequest)
	if err != nil {
		return r.fail("review-read-failed", "could not read the PR's issue comments: "+firstLineError(err))
	}
	sources := classifyReviewSources(reviews, comments, runner)

	if !git.CommitExistsContext(r.ctx, r.deps.Git, ".", r.head) {
		_ = git.FetchCommit(r.ctx, r.deps.Git, ".", r.head)
	}
	return r.evaluateSources(sources, changedPaths)
}

func (r *gateRun) evaluateSources(sources []reviewSource, changedPaths []string) gateOutcome {
	assessment := sourceAssessment{
		countingSource:     "",
		countingCommit:     "",
		hostedSource:       "",
		hostedCommit:       "",
		unresolvable:       "",
		unresolvableReason: "",
		unreadable:         "",
		unreadableReason:   "",
		reviewed:           0,
	}
	for _, item := range sources {
		authorization, reason := r.authorizeSource(item)
		if authorization == sourceDenied {
			continue
		}
		if authorization == sourcePermissionUnreadable {
			assessment.recordUnreadable(item.commit, reason)
			continue
		}
		assessment.reviewed++
		status, reason := r.contentStatus(item.commit)
		assessment.record(item, status, reason)
	}

	if assessment.countingSource == "" {
		return r.noReviewVerdict(assessment)
	}

	threads, err := readReviewThreads(r.ctx, r.deps, r.options.PullRequest)
	if err != nil {
		return r.fail("review-read-failed", "could not read the PR's review threads: "+firstLineError(err))
	}
	unresolvedThreads := 0
	for _, thread := range threads {
		if !thread.IsResolved {
			unresolvedThreads++
		}
	}
	if unresolvedThreads != 0 {
		return r.fail(
			"unresolved-threads",
			fmt.Sprintf(
				"%d review thread(s) are unresolved; reply with the fix, resolve them, and re-run",
				unresolvedThreads,
			),
		)
	}

	if assessment.hostedSource == "" && requiresHostedReview(changedPaths) {
		return r.fail(
			"hosted-review-required",
			"this change touches a high-risk path and only a delegated review covers it; request a CodeRabbit, Greptile, or human review",
		)
	}

	reportingSource := assessment.countingSource
	reportingCommit := assessment.countingCommit
	if assessment.hostedSource != "" {
		reportingSource = assessment.hostedSource
		reportingCommit = assessment.hostedCommit
	}
	if reportingCommit == r.head {
		return r.pass("review at head from " + reportingSource)
	}
	return r.pass("review at content from " + reportingSource)
}

func (r *gateRun) authorizeSource(item reviewSource) (sourceAuthorization, string) {
	switch item.login {
	case gateCoderabbitLogin, gateGreptileLogin:
		// gomutants:disable-next-line RETURN_ZERO reason="sourceAuthorized is the zero sourceAuthorization, identical to *new(sourceAuthorization)"
		return sourceAuthorized, ""
	}
	permission, err := r.permissionOf(item.login)
	if err != nil {
		return sourcePermissionUnreadable, fmt.Sprintf(
			"could not read the permission of %s: %s",
			item.login,
			firstLineError(err),
		)
	}
	switch permission {
	case "write", "maintain", "admin":
		// gomutants:disable-next-line RETURN_ZERO reason="sourceAuthorized is the zero sourceAuthorization, identical to *new(sourceAuthorization)"
		return sourceAuthorized, ""
	default:
		return sourceDenied, ""
	}
}

func (r *gateRun) contentStatus(commit string) (contentComparison, string) {
	if commit == r.head {
		return comparisonCovered, ""
	}
	return r.reviewAtContent(commit)
}

func (a *sourceAssessment) recordUnreadable(commit, reason string) {
	if a.unreadable == "" {
		a.unreadable = commit
		a.unreadableReason = reason
	}
}

func (a *sourceAssessment) record(item reviewSource, status contentComparison, reason string) {
	switch status {
	case comparisonCovered:
		if a.countingSource == "" {
			a.countingSource = item.source
			a.countingCommit = item.commit
		}
		if a.hostedSource == "" && isHostedSource(item.source) {
			a.hostedSource = item.source
			a.hostedCommit = item.commit
		}
	case comparisonUnresolvable:
		if a.unresolvable == "" {
			a.unresolvable = item.commit
			a.unresolvableReason = reason
		}
	case comparisonUnreadable:
		a.recordUnreadable(item.commit, reason)
	case comparisonContentChanged:
	}
}

func (r *gateRun) noReviewVerdict(assessment sourceAssessment) gateOutcome {
	switch {
	case assessment.unreadable != "":
		return r.fail(
			"review-read-failed",
			fmt.Sprintf(
				"could not compare the review at %s with the head %s: %s",
				assessment.unreadable,
				r.head,
				assessment.unreadableReason,
			),
		)
	case assessment.unresolvable != "":
		return r.fail(
			"review-not-at-head",
			fmt.Sprintf(
				"the review at %s cannot be resolved locally and could not be fetched: %s; request a review of the current head",
				assessment.unresolvable,
				assessment.unresolvableReason,
			),
		)
	case assessment.reviewed > 0:
		return r.fail(
			"review-not-at-head",
			fmt.Sprintf(
				"a review exists but not at the content of the current head (%s); request a review of the current head",
				r.head,
			),
		)
	default:
		return r.fail(
			"no-review",
			"request a review: add the review-ready label or comment @coderabbitai review (fall back to @greptileai when rate-limited), or post a delegated review record",
		)
	}
}

func (r *gateRun) fail(clause, next string) gateOutcome {
	return gateOutcome{
		result: GateResult{Exit: gateFailExit, Detail: "", Clause: clause},
		lines: []string{
			fmt.Sprintf("review-gate: PR #%d: fail (%s)", r.options.PullRequest, clause),
			fmt.Sprintf("review-gate: PR #%d: next: %s", r.options.PullRequest, next),
		},
	}
}

func (r *gateRun) pass(detail string) gateOutcome {
	if outcome, failed := r.verifyHeadUnchanged(); failed {
		return outcome
	}
	return gateOutcome{
		result: GateResult{Exit: gatePassExit, Detail: detail, Clause: ""},
		lines: []string{
			fmt.Sprintf("review-gate: PR #%d: pass (%s)", r.options.PullRequest, detail),
		},
	}
}

func (r *gateRun) codecovPatchBucket() (string, bool, error) {
	ctx, cancel := context.WithTimeout(r.ctx, codecovPatchReadTimeout)
	defer cancel()
	return checks.LatestBucket(ctx, r.deps.GH, r.options.PullRequest, codecovPatchCheck)
}

func (r *gateRun) codecovPatchHead() string {
	ctx, cancel := context.WithTimeout(r.ctx, codecovPatchReadTimeout)
	defer cancel()
	current, _ := gh.PullRequestHead(ctx, r.deps.GH, r.options.PullRequest)
	return current
}

func (r *gateRun) codecovPatchWarning() string {
	bucket, found, err := r.codecovPatchBucket()
	// LatestBucket reads the pull request's current checks. Discard the
	// advisory unless the head still matches the one the verdict evaluated.
	// PullRequestHead returns an empty string on error, which cannot equal r.head.
	current := r.codecovPatchHead()
	if current != r.head {
		return ""
	}
	if err != nil {
		return fmt.Sprintf(
			"review-gate: PR #%d: warning: codecov/patch unreadable at %s: %s",
			r.options.PullRequest,
			r.head,
			firstLineError(err),
		)
	}
	if !found {
		return fmt.Sprintf(
			"review-gate: PR #%d: warning: codecov/patch missing at %s; inspect the Codecov report",
			r.options.PullRequest,
			r.head,
		)
	}
	if bucket == "pass" || bucket == "skipping" {
		return ""
	}
	return fmt.Sprintf(
		"review-gate: PR #%d: warning: codecov/patch %s at %s; inspect the Codecov report",
		r.options.PullRequest,
		bucket,
		r.head,
	)
}

func (r *gateRun) verifyHeadUnchanged() (gateOutcome, bool) {
	current, err := gh.PullRequestHead(r.ctx, r.deps.GH, r.options.PullRequest)
	if err != nil {
		return r.fail(
			"review-read-failed",
			"could not re-read the PR's head before passing: "+firstLineError(err),
		), true
	}
	if current != r.head {
		return r.fail(
			"review-read-failed",
			fmt.Sprintf(
				"the PR's head moved from %s to %s while the gate was reading; re-run the gate",
				r.head,
				current,
			),
		), true
	}
	return gateOutcome{}, false
}

func (r *gateRun) classify(paths []string) (bool, error) {
	if r.deps.Classifier != nil {
		return r.deps.Classifier(r.ctx, paths)
	}
	return ClassifyChanges(r.ctx, r.deps, paths)
}

func (r *gateRun) permissionOf(login string) (string, error) {
	if cached, ok := r.permissions[login]; ok {
		return cached, nil
	}
	permission, err := gh.CollaboratorPermission(r.ctx, r.deps.GH, login)
	if err != nil {
		if !strings.Contains(proc.Stderr(err), "HTTP 404") {
			return "", err
		}
	}
	if permission == "" {
		permission = sourceNone
	}
	r.permissions[login] = permission
	return permission, nil
}

func (r *gateRun) reviewAtContent(commit string) (contentComparison, string) {
	if !git.CommitExistsContext(r.ctx, r.deps.Git, ".", commit) {
		if err := git.FetchCommit(r.ctx, r.deps.Git, ".", commit); err != nil {
			return comparisonUnresolvable, firstLineGitError(err)
		}
		if !git.CommitExistsContext(r.ctx, r.deps.Git, ".", commit) {
			return comparisonUnresolvable, ""
		}
	}
	if !git.CommitExistsContext(r.ctx, r.deps.Git, ".", r.head) {
		return comparisonUnreadable, fmt.Sprintf(
			"the PR's head %s is not in the local object database",
			r.head,
		)
	}
	if err := r.resolveBase(); err != nil {
		return comparisonUnreadable, err.Error()
	}
	root, paths, err := r.comparisonPaths(commit)
	if err != nil {
		return comparisonUnreadable, err.Error()
	}
	if err := r.refuseMergeDrivers(root, paths); err != nil {
		return comparisonUnreadable, err.Error()
	}
	reviewedTree, conflict, errorReason := r.mergeTree(commit)
	if errorReason != "" {
		return comparisonUnreadable, errorReason
	}
	if conflict {
		// gomutants:disable-next-line RETURN_ZERO reason="comparisonContentChanged is the zero contentComparison, identical to *new(contentComparison)"
		return comparisonContentChanged, ""
	}
	headTree, conflict, errorReason := r.mergeTree(r.head)
	if errorReason != "" {
		return comparisonUnreadable, errorReason
	}
	if conflict {
		// gomutants:disable-next-line RETURN_ZERO reason="comparisonContentChanged is the zero contentComparison, identical to *new(contentComparison)"
		return comparisonContentChanged, ""
	}
	if reviewedTree == "" || headTree == "" {
		return comparisonUnreadable, "the comparison produced no tree"
	}
	if reviewedTree == headTree {
		return comparisonCovered, ""
	}
	// gomutants:disable-next-line RETURN_ZERO reason="comparisonContentChanged is the zero contentComparison, identical to *new(contentComparison)"
	return comparisonContentChanged, ""
}

func (r *gateRun) resolveBase() error {
	if r.baseCommit != "" {
		return nil
	}
	if !git.CommitExistsContext(r.ctx, r.deps.Git, ".", r.baseOID) {
		fetchErr := git.FetchCommit(r.ctx, r.deps.Git, ".", r.baseOID)
		if fetchErr != nil || !git.CommitExistsContext(r.ctx, r.deps.Git, ".", r.baseOID) {
			detail := ""
			if fetchErr != nil {
				detail = firstLineGitError(fetchErr)
			}
			return fmt.Errorf(
				"the base commit %s GitHub reports for %s is not in the local object database: %s",
				r.baseOID,
				r.base,
				detail,
			)
		}
	}
	r.baseCommit = r.baseOID
	return nil
}

func (r *gateRun) comparisonPaths(commit string) (string, []string, error) {
	root, err := git.Toplevel(r.ctx, r.deps.Git, ".")
	if err != nil {
		return "", nil, errors.New("the comparison paths do not resolve to a checkout")
	}
	reviewedPaths, err := git.DiffNames(r.ctx, r.deps.Git, root, r.baseCommit, commit)
	if err != nil {
		return "", nil, errors.New(firstLineGitError(err))
	}
	headPaths, err := git.DiffNames(r.ctx, r.deps.Git, root, r.baseCommit, r.head)
	if err != nil {
		return "", nil, errors.New(firstLineGitError(err))
	}
	paths := append(append([]string(nil), reviewedPaths...), headPaths...)
	slices.Sort(paths)
	paths = slices.Compact(paths)
	return root, paths, nil
}

func (r *gateRun) refuseMergeDrivers(root string, paths []string) error {
	attributes, err := git.CheckAttrMerge(r.ctx, r.deps.Git, root, paths)
	if err != nil {
		return fmt.Errorf(
			"could not read the merge attributes of the compared paths: %s",
			firstLineGitError(err),
		)
	}
	for line := range strings.SplitSeq(attributes, "\n") {
		if line == "" || strings.HasSuffix(line, ": merge: unspecified") {
			continue
		}
		return fmt.Errorf(
			"%s; the merge queue applies no merge driver, and the gate does not distinguish a driver name from an attribute state - clear the attribute, or review the exact head and re-run",
			line,
		)
	}
	for _, setting := range []string{"merge.default", "merge.unspecified.driver"} {
		value, set, configErr := git.ConfigGet(r.ctx, r.deps.Git, root, setting)
		if configErr != nil {
			return fmt.Errorf("could not read %s: %s", setting, firstLineGitError(configErr))
		}
		if !set {
			continue
		}
		if value != "" {
			return fmt.Errorf(
				"the checkout sets %s=%s, which supplies a merge driver to paths in the comparison - unset it, or review the exact head and re-run",
				setting,
				value,
			)
		}
		return fmt.Errorf(
			"the checkout sets %s to an empty value, which names the empty merge driver - unset it, or review the exact head and re-run",
			setting,
		)
	}
	return nil
}

func (r *gateRun) mergeTree(commit string) (string, bool, string) {
	result, err := git.MergeTree(r.ctx, r.deps.Git, ".", r.baseCommit, commit)
	if err != nil {
		return "", false, firstLineGitError(err)
	}
	if result.Conflict {
		return "", true, ""
	}
	return result.Tree, false, ""
}

func changedFilePaths(files []gh.ChangedFile) []string {
	paths := make([]string, 0, len(files))
	for _, file := range files {
		paths = append(paths, file.Filename)
		if file.PreviousFilename != "" {
			paths = append(paths, file.PreviousFilename)
		}
	}
	return paths
}

func classifyReviewSources(reviews []gh.Review, comments []gh.IssueComment, runner string) []reviewSource {
	sources := make([]reviewSource, 0, len(reviews))
	for _, review := range reviews {
		login := review.Login()
		source := reviewSourceValue(review, login, runner)
		if source == sourceNone {
			continue
		}
		sources = append(sources, reviewSource{
			source: source,
			commit: review.CommitID,
			login:  login,
		})
	}
	for _, comment := range comments {
		if comment.User.Login != gateCoderabbitLogin {
			continue
		}
		commit := CodeRabbitSummaryCommit(comment.Body)
		if commit == "" {
			continue
		}
		sources = append(sources, reviewSource{
			source: sourceCodeRabbit,
			commit: commit,
			login:  gateCoderabbitLogin,
		})
	}
	return sources
}

func reviewSourceValue(review gh.Review, login, runner string) string {
	isBot := review.User.Type == "Bot" || strings.HasSuffix(login, "[bot]")
	if marker, ok := parseReviewRecordMarker(review.Body); ok &&
		marker.sha == review.CommitID &&
		!isBot {
		return marker.source
	}
	switch login {
	case gateCoderabbitLogin:
		if strings.TrimSpace(review.Body) != "" || review.State == "APPROVED" {
			return sourceCodeRabbit
		}
		return sourceNone
	case gateGreptileLogin:
		return sourceGreptile
	}
	if login != "" && login != runner && !isBot {
		return sourceHuman
	}
	return sourceNone
}

type recordMarker struct {
	source string
	sha    string
}

func parseReviewRecordMarker(body string) (recordMarker, bool) {
	match := reviewRecordMarkerPattern.FindStringSubmatch(body)
	if len(match) != 3 {
		// gomutants:disable-next-line RETURN_ZERO reason="a recordMarker with empty source and sha is the zero value, identical to *new(recordMarker)"
		return recordMarker{source: "", sha: ""}, false
	}
	return recordMarker{source: match[1], sha: match[2]}, true
}

func isHostedSource(source string) bool {
	switch source {
	case sourceCodeRabbit, sourceGreptile, sourceHuman:
		return true
	default:
		return false
	}
}

func requiresHostedReview(paths []string) bool {
	return slices.ContainsFunc(paths, highRiskPathPattern.MatchString)
}

func firstLineGitError(err error) string {
	text := proc.Stderr(err)
	if strings.TrimSpace(text) == "" {
		text = err.Error()
	}
	return firstLineOf(text)
}

func firstLineOf(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return line
}
