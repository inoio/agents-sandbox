package prreview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

const (
	stateDiscoveryLimit = 1000
	statePageLimit      = 1000
	stateRowAttempts    = 3
)

// StateOptions are the resolved inputs for pr-review-state.
type StateOptions struct {
	Attention    bool
	NoGate       bool
	Mine         bool
	Search       string
	PullRequests []int
}

// gateCall is the seam the state GATE column evaluates through. It calls the
// review gate in-process, and tests replace it to isolate state from git.
var gateCall = evaluateGateCall

var (
	marshalStateSnapshot = json.MarshalIndent
	writeStateSnapshot   = os.WriteFile
)

func evaluateGateCall(ctx context.Context, options GateOptions, deps Deps) GateResult {
	return EvaluateGate(ctx, options, deps)
}

const metaQuery = `query($owner:String!,$name:String!,$n:Int!){repository(owner:$owner,name:$name){pullRequest(number:$n){number title state headRefOid reviewDecision mergeable mergeStateStatus baseRefName headRefName isInMergeQueue mergeQueueEntry{position state} stack{number size} stackEntry{position} reviews(last:50){pageInfo{hasPreviousPage startCursor} nodes{author{login} state body commit{oid} submittedAt}}}}}`

const olderReviewsQuery = `query($owner:String!,$name:String!,$n:Int!,$cursor:String){repository(owner:$owner,name:$name){pullRequest(number:$n){reviews(last:50,before:$cursor){pageInfo{hasPreviousPage startCursor} nodes{author{login} state body commit{oid} submittedAt}}}}}`

const checksQuery = `query($owner:String!,$name:String!,$n:Int!,$cursor:String){repository(owner:$owner,name:$name){pullRequest(number:$n){statusCheckRollup{contexts(first:100,after:$cursor){pageInfo{hasNextPage endCursor} nodes{__typename ... on CheckRun{name status conclusion} ... on StatusContext{context state}}}}}}}`

const threadsQuery = `query($owner:String!,$name:String!,$n:Int!,$cursor:String){repository(owner:$owner,name:$name){pullRequest(number:$n){reviewThreads(first:100,after:$cursor){pageInfo{hasNextPage endCursor} nodes{id isResolved path line comments(first:1){nodes{author{login} body}}}}}}}`

// State prints the review-state table and writes the full JSON snapshot,
// returning the script-compatible exit status.
func State(ctx context.Context, options StateOptions, deps Deps, stdout, stderr io.Writer) int {
	deps = deps.withDefaults()
	numbers, discovering, code := resolveStatePullNumbers(ctx, deps, options, stderr)
	if code != 0 {
		return code
	}
	computingGate := !discovering && !options.NoGate
	dir, err := os.MkdirTemp("", "pr-review-state.")
	if err != nil {
		fmt.Fprintln(stderr, "pr-review-state: could not create a temporary directory")
		return 1
	}
	pulls, code := snapshotPulls(ctx, deps, numbers, computingGate, stderr)
	if code != 0 {
		return code
	}
	snapshot := stateSnapshot{
		GeneratedAt: deps.Clock.Now().UTC().Format("2006-01-02T15:04:05Z"),
		Pulls:       pulls,
	}
	data, err := marshalStateSnapshot(snapshot, "", "  ")
	if err != nil {
		fmt.Fprintf(stderr, "pr-review-state: could not encode the snapshot: %v\n", err)
		return 1
	}
	data = append(data, '\n')
	snapshotPath := filepath.Join(dir, "snapshot.json")
	if err := writeStateSnapshot(snapshotPath, data, 0o600); err != nil {
		fmt.Fprintf(stderr, "pr-review-state: could not write the snapshot: %v\n", err)
		return 1
	}
	printStateTable(stdout, snapshot, options.Attention)
	fmt.Fprintf(stdout, "snapshot: %s\n", snapshotPath)
	return 0
}

func resolveStatePullNumbers(
	ctx context.Context,
	deps Deps,
	options StateOptions,
	stderr io.Writer,
) ([]int, bool, int) {
	discovering := options.Mine || options.Search != ""
	if !discovering {
		if len(options.PullRequests) == 0 {
			return nil, false, 2
		}
		return options.PullRequests, false, 0
	}
	discoveryArgs := []string{"--search", options.Search}
	if options.Mine {
		discoveryArgs = []string{"--author", "@me"}
	}
	numbers, code := discoverStatePulls(ctx, deps, discoveryArgs, stderr)
	if code != 0 {
		return nil, discovering, code
	}
	if len(numbers) == 0 {
		fmt.Fprintf(
			stderr,
			"pr-review-state: no pull requests found for gh pr list %s\n",
			strings.Join(discoveryArgs, " "),
		)
		return nil, discovering, 2
	}
	return numbers, discovering, 0
}

func discoverStatePulls(
	ctx context.Context,
	deps Deps,
	discoveryArgs []string,
	stderr io.Writer,
) ([]int, int) {
	args := append([]string{"pr", "list"}, discoveryArgs...)
	args = append(args, "--state", "open", "--limit", strconv.Itoa(stateDiscoveryLimit), "--json", "number")
	var listed []struct {
		Number int `json:"number"`
	}
	if err := gh.RunJSON(ctx, deps.GH, &listed, args...); err != nil {
		writeGHStderr(stderr, err)
		fmt.Fprintf(
			stderr,
			"pr-review-state: gh pr list %s failed: %s\n",
			strings.Join(discoveryArgs, " "),
			firstLineError(err),
		)
		return nil, 1
	}
	if len(listed) >= stateDiscoveryLimit {
		fmt.Fprintf(
			stderr,
			"pr-review-state: gh pr list %s returned %d pull requests, the discovery limit; refusing a possibly truncated set (pass explicit numbers instead)\n",
			strings.Join(discoveryArgs, " "),
			len(listed),
		)
		return nil, 1
	}
	seen := make(map[int]struct{}, len(listed))
	numbers := make([]int, 0, len(listed))
	for _, entry := range listed {
		if _, ok := seen[entry.Number]; ok {
			continue
		}
		seen[entry.Number] = struct{}{}
		numbers = append(numbers, entry.Number)
	}
	sort.Ints(numbers)
	return numbers, 0
}

func snapshotPulls(
	ctx context.Context,
	deps Deps,
	numbers []int,
	computingGate bool,
	stderr io.Writer,
) ([]statePull, int) {
	pulls := make([]statePull, 0, len(numbers))
	for _, pr := range numbers {
		pull, code := snapshotStatePull(ctx, deps, pr, computingGate, stderr)
		if code != 0 {
			return nil, code
		}
		pulls = append(pulls, pull)
	}
	return pulls, 0
}

func snapshotStatePull(
	ctx context.Context,
	deps Deps,
	pr int,
	computingGate bool,
	stderr io.Writer,
) (statePull, int) {
	var pull statePull
	verdict := ""
	for range stateRowAttempts {
		var code int
		pull, code = snapshotPR(ctx, deps, pr, stderr)
		if code != 0 {
			return statePull{}, code
		}
		if computingGate {
			verdict = gateVerdict(ctx, deps, pr, pull.HeadRefOid)
		}
		if verdict != "fail(review-read-failed)" {
			break
		}
		currentHead, err := gh.PullRequestHead(ctx, deps.GH, pr)
		if err != nil || currentHead == pull.HeadRefOid {
			break
		}
	}
	if verdict != "" {
		pull.Gate = &verdict
	}
	return pull, 0
}

func gateVerdict(ctx context.Context, deps Deps, pr int, head string) string {
	if head == "" {
		return gateVerdictError
	}
	result := gateCall(ctx, GateOptions{PullRequest: pr, ExpectedHead: head}, deps)
	switch result.Exit {
	case 0:
		if result.Detail == "" {
			return gateVerdictError
		}
		return "pass(" + result.Detail + ")"
	case 1:
		if result.Clause == "" {
			return gateVerdictError
		}
		return "fail(" + result.Clause + ")"
	default:
		return gateVerdictError
	}
}

func snapshotPR(ctx context.Context, deps Deps, pr int, stderr io.Writer) (statePull, int) {
	meta, reviews, code := fetchPullMetadata(ctx, deps, pr, stderr)
	if code != 0 {
		return statePull{}, code
	}
	comments, err := gh.IssueComments(ctx, deps.GH, pr)
	if err != nil {
		writeGHStderr(stderr, err)
		fmt.Fprintf(stderr, "pr-review-state: PR #%d: could not read its issue comments: %s\n", pr, firstLineError(err))
		return statePull{}, 1
	}
	checks, code := fetchChecks(ctx, deps, pr, stderr)
	if code != 0 {
		return statePull{}, code
	}
	threads, err := readReviewThreads(ctx, deps, pr)
	if err != nil {
		writeGHStderr(stderr, err)
		fmt.Fprintf(
			stderr,
			"pr-review-state: PR #%d: could not read its review threads: %s\n",
			pr,
			firstLineError(err),
		)
		return statePull{}, 1
	}
	return buildStatePull(meta, reviews, comments, checks, threads), 0
}

func fetchPullMetadata(
	ctx context.Context,
	deps Deps,
	pr int,
	stderr io.Writer,
) (graphQLPullRequest, []stateReview, int) {
	var meta metaResponse
	if err := gh.GraphQLJSON(ctx, deps.GH, &meta, metaQuery, stateQueryVariables(pr)...); err != nil {
		writeGHStderr(stderr, err)
		fmt.Fprintf(
			stderr,
			"pr-review-state: PR #%d: could not read its metadata: %s\n",
			pr,
			firstLineError(err),
		)
		return graphQLPullRequest{}, nil, 1
	}
	pullMeta := meta.Data.Repository.PullRequest
	reviews, code := extendReviewHistory(ctx, deps, pr, pullMeta.Reviews, stderr)
	if code != 0 {
		return graphQLPullRequest{}, nil, code
	}
	return pullMeta, reviews, 0
}

func stateQueryVariables(pr int) []gh.Variable {
	return []gh.Variable{
		gh.TypedVar("owner", "{owner}"),
		gh.TypedVar("name", "{repo}"),
		gh.TypedVar("n", strconv.Itoa(pr)),
	}
}

func extendReviewHistory(
	ctx context.Context,
	deps Deps,
	pr int,
	latest graphQLReviewConnection,
	stderr io.Writer,
) ([]stateReview, int) {
	reviews := append([]stateReview(nil), latest.Nodes...)
	pageInfo := latest.PageInfo
	pageIndex := 0
	for pageInfo.HasPreviousPage {
		if hasCodeRabbitReviewBody(reviews) {
			break
		}
		cursor := pageInfo.StartCursor
		if cursor == "" {
			fmt.Fprintf(
				stderr,
				"pr-review-state: PR #%d: reviews report another page but no startCursor; refusing an incomplete snapshot\n",
				pr,
			)
			return nil, 1
		}
		variables := append(stateQueryVariables(pr), gh.StringVar("cursor", cursor))
		var page olderReviewsResponse
		if err := gh.GraphQLJSON(ctx, deps.GH, &page, olderReviewsQuery, variables...); err != nil {
			writeGHStderr(stderr, err)
			fmt.Fprintf(
				stderr,
				"pr-review-state: PR #%d: could not read its older reviews: %s\n",
				pr,
				firstLineError(err),
			)
			return nil, 1
		}
		older := page.Data.Repository.PullRequest.Reviews
		reviews = append(append([]stateReview(nil), older.Nodes...), reviews...)
		pageInfo = older.PageInfo
		pageIndex++
		if pageIndex >= statePageLimit {
			fmt.Fprintf(
				stderr,
				"pr-review-state: PR #%d: reviews did not finish after 1000 pages; refusing an incomplete snapshot\n",
				pr,
			)
			return nil, 1
		}
	}
	return reviews, 0
}

func hasCodeRabbitReviewBody(reviews []stateReview) bool {
	for _, review := range reviews {
		if IsCodeRabbitAuthor(review.Author.Login) && strings.TrimSpace(review.Body) != "" {
			return true
		}
	}
	return false
}

func fetchChecks(ctx context.Context, deps Deps, pr int, stderr io.Writer) ([]stateCheck, int) {
	checks := make([]stateCheck, 0)
	cursor := ""
	for pageIndex := 0; ; pageIndex++ {
		var response checksResponse
		variables := append(stateQueryVariables(pr), checkCursorVariables(cursor)...)
		if err := gh.GraphQLJSON(ctx, deps.GH, &response, checksQuery, variables...); err != nil {
			writeGHStderr(stderr, err)
			fmt.Fprintf(stderr, "pr-review-state: PR #%d: could not read its checks: %s\n", pr, firstLineError(err))
			return nil, 1
		}
		contexts := response.Data.Repository.PullRequest.StatusCheckRollup.Contexts
		for _, node := range contexts.Nodes {
			name := node.Name
			if name == "" {
				name = node.Context
			}
			if name == "" {
				name = "?"
			}
			checks = append(checks, stateCheck{
				Name:   name,
				Bucket: checkBucket(node.Typename, node.Status, node.Conclusion, node.State),
			})
		}
		if !contexts.PageInfo.HasNextPage {
			break
		}
		if contexts.PageInfo.EndCursor == "" {
			fmt.Fprintf(
				stderr,
				"pr-review-state: PR #%d: statusCheckRollup reports another page but no endCursor; refusing an incomplete snapshot\n",
				pr,
			)
			return nil, 1
		}
		cursor = contexts.PageInfo.EndCursor
		if pageIndex+1 >= statePageLimit {
			fmt.Fprintf(
				stderr,
				"pr-review-state: PR #%d: statusCheckRollup did not finish after 1000 pages; refusing an incomplete snapshot\n",
				pr,
			)
			return nil, 1
		}
	}
	return checks, 0
}

func checkCursorVariables(cursor string) []gh.Variable {
	if cursor == "" {
		return nil
	}
	return []gh.Variable{gh.StringVar("cursor", cursor)}
}

// readReviewThreads pages every review thread on pr, refusing an incomplete
// read. The gate and the state snapshot share this query and count.
func readReviewThreads(ctx context.Context, deps Deps, pr int) ([]stateThread, error) {
	threads := make([]stateThread, 0)
	cursor := ""
	for pageIndex := 0; ; pageIndex++ {
		var response threadsResponse
		variables := append(stateQueryVariables(pr), checkCursorVariables(cursor)...)
		if err := gh.GraphQLJSON(ctx, deps.GH, &response, threadsQuery, variables...); err != nil {
			return nil, err
		}
		connection := response.Data.Repository.PullRequest.ReviewThreads
		threads = append(threads, connection.Nodes...)
		if !connection.PageInfo.HasNextPage {
			break
		}
		if connection.PageInfo.EndCursor == "" {
			return nil, errors.New(
				"reviewThreads reports another page but no endCursor; refusing an incomplete snapshot",
			)
		}
		cursor = connection.PageInfo.EndCursor
		if pageIndex+1 >= statePageLimit {
			return nil, errors.New(
				"reviewThreads did not finish after 1000 pages; refusing an incomplete snapshot",
			)
		}
	}
	return threads, nil
}

func buildStatePull(
	meta graphQLPullRequest,
	reviews []stateReview,
	comments []gh.IssueComment,
	checks []stateCheck,
	threads []stateThread,
) statePull {
	reviewDecision := reviewDecisionNone
	if meta.ReviewDecision != nil {
		reviewDecision = *meta.ReviewDecision
	}
	queue := stateQueue{InQueue: meta.IsInMergeQueue, Position: nil, State: nil}
	if meta.MergeQueueEntry != nil {
		queue.Position = meta.MergeQueueEntry.Position
		queue.State = meta.MergeQueueEntry.State
	}
	var stack *stateStack
	if meta.Stack != nil {
		stack = &stateStack{Number: meta.Stack.Number, Size: meta.Stack.Size, Position: nil}
		if meta.StackEntry != nil {
			stack.Position = meta.StackEntry.Position
		}
	}
	unresolved := unresolvedThreads(threads)
	return statePull{
		Number:                meta.Number,
		Title:                 meta.Title,
		State:                 meta.State,
		HeadRefOid:            meta.HeadRefOid,
		ReviewDecision:        reviewDecision,
		Gate:                  nil,
		Mergeable:             meta.Mergeable,
		MergeStateStatus:      meta.MergeStateStatus,
		MergeState:            mergeStateFor(meta),
		BaseRefName:           meta.BaseRefName,
		HeadRefName:           meta.HeadRefName,
		Checks:                checks,
		ReviewBody:            selectReviewBody(reviews, comments, meta.HeadRefOid),
		UnresolvedThreadCount: len(unresolved),
		UnresolvedThreads:     unresolved,
		Queue:                 queue,
		Stack:                 stack,
	}
}

func mergeStateFor(meta graphQLPullRequest) string {
	if meta.Mergeable != nil && *meta.Mergeable == mergeStateConflicting {
		return mergeStateConflicting
	}
	if meta.MergeStateStatus != nil {
		return *meta.MergeStateStatus
	}
	if meta.Mergeable != nil {
		return *meta.Mergeable
	}
	return mergeStateUnknown
}

func unresolvedThreads(threads []stateThread) []stateUnresolvedThread {
	unresolved := make([]stateUnresolvedThread, 0)
	for _, thread := range threads {
		if thread.IsResolved {
			continue
		}
		title := ""
		author := ""
		if len(thread.Comments.Nodes) > 0 {
			title = threadTitle(thread.Comments.Nodes[0].Body)
			author = thread.Comments.Nodes[0].Author.Login
		}
		unresolved = append(unresolved, stateUnresolvedThread{
			ID:     thread.ID,
			Path:   thread.Path,
			Line:   thread.Line,
			Title:  title,
			Author: author,
		})
	}
	return unresolved
}

func firstLineError(err error) string {
	text := strings.TrimSpace(proc.Stderr(err))
	if text == "" {
		text = err.Error()
	}
	line, _, _ := strings.Cut(text, "\n")
	return line
}

func writeGHStderr(stderr io.Writer, err error) {
	text := proc.Stderr(err)
	if text == "" {
		return
	}
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	fmt.Fprint(stderr, text)
}

func stateNeedsAttention(pull statePull) bool {
	for _, check := range pull.Checks {
		if check.Bucket != checkBucketPass && check.Bucket != checkBucketSkipping {
			return true
		}
	}
	if pull.ReviewDecision != reviewDecisionNone && pull.ReviewDecision != reviewDecisionApproved {
		return true
	}
	if pull.MergeState == "DIRTY" || pull.MergeState == "BLOCKED" || pull.MergeState == mergeStateConflicting {
		return true
	}
	if pull.UnresolvedThreadCount > 0 {
		return true
	}
	if pull.ReviewBody != nil && (len(pull.ReviewBody.Findings) > 0 || len(pull.ReviewBody.FailedPreMergeChecks) > 0) {
		return true
	}
	if pull.Queue.InQueue && pull.Queue.State != nil && *pull.Queue.State == "UNMERGEABLE" {
		return true
	}
	return pull.Gate != nil &&
		(strings.HasPrefix(*pull.Gate, checkBucketFail) || *pull.Gate == gateVerdictError)
}

func printStateTable(stdout io.Writer, snapshot stateSnapshot, attention bool) {
	fmt.Fprintln(stdout, "PR\tHEAD\tDECISION\tGATE\tMERGE\tCHECKS\tBODY\tUNRESOLVED\tQUEUE\tSTACK")
	attentionCount := 0
	for _, pull := range snapshot.Pulls {
		needsAttention := stateNeedsAttention(pull)
		if needsAttention {
			attentionCount++
		}
		if attention && !needsAttention {
			continue
		}
		fmt.Fprintln(stdout, stateRow(pull))
	}
	fmt.Fprintln(
		stdout,
		"checks: the full statusCheckRollup set; attention flags any check not pass/skipping; scripts/devtool.sh enqueue-pr is the merge preflight",
	)
	fmt.Fprintln(
		stdout,
		"body: CodeRabbit review or reviewed summary comment (at-head review, at-head summary, then older); findings and failed pre-merge checks are in snapshot review_body",
	)
	fmt.Fprintln(
		stdout,
		"gate: ./scripts/devtool.sh pr-review-gate at that PR's head, read for named PRs only; a discovered row shows -",
	)
	if attention {
		fmt.Fprintf(stdout, "attention: %d of %d pull requests\n", attentionCount, len(snapshot.Pulls))
	}
}

func stateRow(pull statePull) string {
	gate := "-"
	if pull.Gate != nil {
		gate = *pull.Gate
	}
	head := pull.HeadRefOid
	head = head[:min(len(head), 12)]
	queue := "not-queued"
	if pull.Queue.InQueue {
		position := "?"
		if pull.Queue.Position != nil {
			position = strconv.Itoa(*pull.Queue.Position)
		}
		state := "?"
		if pull.Queue.State != nil {
			state = *pull.Queue.State
		}
		queue = "queued " + position + "/" + state
	}
	stack := "-"
	if pull.Stack != nil {
		position := "null"
		if pull.Stack.Position != nil {
			position = strconv.Itoa(*pull.Stack.Position)
		}
		stack = fmt.Sprintf("stack #%d %s/%d", pull.Stack.Number, position, pull.Stack.Size)
	}
	fields := []string{
		strconv.Itoa(pull.Number),
		head,
		pull.ReviewDecision,
		gate,
		pull.MergeState,
		stateCheckSummary(pull.Checks),
		stateReviewBodySummary(pull.ReviewBody),
		strconv.Itoa(pull.UnresolvedThreadCount),
		queue,
		stack,
	}
	escaped := make([]string, len(fields))
	for index, field := range fields {
		escaped[index] = tsvEscaper.Replace(field)
	}
	return strings.Join(escaped, "\t")
}

var tsvEscaper = strings.NewReplacer(
	"\\", `\\`,
	"\t", `\t`,
	"\r", `\r`,
	"\n", `\n`,
)

func stateCheckSummary(checks []stateCheck) string {
	ok := 0
	var failNames, pendingNames, unknownNames []string
	for _, check := range checks {
		switch check.Bucket {
		case checkBucketPass, checkBucketSkipping:
			ok++
		case checkBucketFail:
			failNames = append(failNames, check.Name)
		case checkBucketPending:
			pendingNames = append(pendingNames, check.Name)
		case checkBucketUnknown:
			unknownNames = append(unknownNames, check.Name)
		}
	}
	parts := []string{fmt.Sprintf("ok=%d/%d", ok, len(checks))}
	if len(failNames) > 0 {
		parts = append(parts, "fail="+strings.Join(failNames, ","))
	}
	if len(pendingNames) > 0 {
		parts = append(parts, "pending="+strings.Join(pendingNames, ","))
	}
	if len(unknownNames) > 0 {
		parts = append(parts, "unknown="+strings.Join(unknownNames, ","))
	}
	return strings.Join(parts, " ")
}

func stateReviewBodySummary(body *reviewBody) string {
	if body == nil {
		return "-"
	}
	var parts []string
	if len(body.Findings) > 0 {
		parts = append(parts, fmt.Sprintf("findings=%d", len(body.Findings)))
	}
	if len(body.FailedPreMergeChecks) > 0 {
		parts = append(parts, "premerge="+strings.Join(body.FailedPreMergeChecks, ","))
	}
	if len(parts) == 0 {
		return "body"
	}
	return strings.Join(parts, ";")
}
