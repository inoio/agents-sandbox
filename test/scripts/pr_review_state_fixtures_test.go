package scripts

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// prReviewStateCheck is one check a case wants in the snapshot, named by the
// bucket the command derives from its CheckRun or StatusContext shape.
type prReviewStateCheck struct {
	Name   string
	Bucket string
}

// prReviewStateComment is one entry of a thread's first-page comments.
type prReviewStateComment struct {
	Author struct {
		Login string `json:"login"`
	} `json:"author"`
	Body string `json:"body"`
}

// prReviewStateThread is one reviewThreads node the fake serves.
type prReviewStateThread struct {
	ID         string `json:"id"`
	IsResolved bool   `json:"isResolved"`
	Path       string `json:"path"`
	Line       int    `json:"line"`
	Comments   struct {
		Nodes []prReviewStateComment `json:"nodes"`
	} `json:"comments"`
}

// prReviewStateThreadSnapshot is one unresolved thread in the snapshot JSON.
type prReviewStateThreadSnapshot struct {
	ID     string `json:"id"`
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Title  string `json:"title"`
	Author string `json:"author"`
}

// prReviewStateCheckSnapshot is one check in the snapshot JSON.
type prReviewStateCheckSnapshot struct {
	Name   string `json:"name"`
	Bucket string `json:"bucket"`
}

// prReviewStateReviewBody is the latest non-empty CodeRabbit review body the
// snapshot exposes, with its parsed findings and failed pre-merge checks.
type prReviewStateReviewBody struct {
	Author               string   `json:"author"`
	State                string   `json:"state"`
	CommitID             string   `json:"commit_id"`
	SubmittedAt          string   `json:"submitted_at"`
	AtHead               bool     `json:"at_head"`
	Body                 string   `json:"body"`
	Findings             []string `json:"findings"`
	FailedPreMergeChecks []string `json:"failed_pre_merge_checks"`
}

// prReviewStatePull mirrors the snapshot fields the tests read for one pull
// request.
type prReviewStatePull struct {
	Number                int                           `json:"number"`
	HeadRefOid            string                        `json:"headRefOid"`
	ReviewDecision        string                        `json:"reviewDecision"`
	Gate                  *string                       `json:"gate"`
	MergeState            string                        `json:"merge_state"`
	Checks                []prReviewStateCheckSnapshot  `json:"checks"`
	ReviewBody            *prReviewStateReviewBody      `json:"review_body"`
	UnresolvedThreadCount int                           `json:"unresolved_thread_count"`
	UnresolvedThreads     []prReviewStateThreadSnapshot `json:"unresolved_threads"`
	Stack                 *struct {
		Number   int `json:"number"`
		Size     int `json:"size"`
		Position int `json:"position"`
	} `json:"stack"`
}

// prReviewStateSnapshot mirrors the snapshot fields the tests read.
type prReviewStateSnapshot struct {
	GeneratedAt string              `json:"generated_at"`
	Pulls       []prReviewStatePull `json:"pulls"`
}

// prReviewStateReview is the review state a metadata envelope carries, so an
// attention case can vary one field at a time.
type prReviewStateReview struct {
	reviewDecision   string
	mergeStateStatus string
	mergeable        string
}

// prReviewStateCleanReview is a PR that needs no attention: approved, CLEAN,
// every check pass or skipping, no unresolved thread.
func prReviewStateCleanReview() prReviewStateReview {
	return prReviewStateReview{reviewDecision: "APPROVED", mergeStateStatus: "CLEAN", mergeable: "MERGEABLE"}
}

// prReviewStateHarness drives `devtool pr-review-state` with a fake gh whose
// answers come from files under PR_REVIEW_STATE_DIR.
type prReviewStateHarness struct {
	t        *testing.T
	binDir   string
	workDir  string
	dataDir  string
	argvPath string
}

func newPrReviewStateHarness(t *testing.T) *prReviewStateHarness {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		t.Fatalf("create data dir: %v", err)
	}
	return &prReviewStateHarness{
		t:        t,
		binDir:   BinDir(t, "gh"),
		workDir:  root,
		dataDir:  dataDir,
		argvPath: filepath.Join(root, "argv.txt"),
	}
}

func (h *prReviewStateHarness) run(args ...string) ScriptResult {
	h.t.Helper()
	return RunDevtool(h.t, h.workDir, h.env(), append([]string{"pr-review-state"}, args...)...)
}

func (h *prReviewStateHarness) env() map[string]string {
	h.t.Helper()
	_ = os.Remove(h.argvPath)
	return map[string]string{
		"PR_REVIEW_STATE_FAKE_GH": "1",
		"PR_REVIEW_STATE_DIR":     h.dataDir,
		"GH_ARGV":                 h.argvPath,
		"PATH":                    h.binDir + string(os.PathListSeparator) + envOption("PATH"),
		"TMPDIR":                  h.workDir,
	}
}

func (h *prReviewStateHarness) argv() string {
	return readText(h.t, h.argvPath)
}

// writeMeta writes the GraphQL metadata envelope for PR number with the
// harness's default review state.
func (h *prReviewStateHarness) writeMeta(number int) {
	h.t.Helper()
	h.writeMetaReview(number, prReviewStateReview{
		reviewDecision:   "CHANGES_REQUESTED",
		mergeStateStatus: "BLOCKED",
		mergeable:        "MERGEABLE",
	}, nil, 0)
}

// writeMetaWithStack writes the metadata envelope with a non-null stack and its
// stackEntry position.
func (h *prReviewStateHarness) writeMetaWithStack(number int, stack map[string]any, position int) {
	h.t.Helper()
	h.writeMetaReview(number, prReviewStateReview{
		reviewDecision:   "CHANGES_REQUESTED",
		mergeStateStatus: "BLOCKED",
		mergeable:        "MERGEABLE",
	}, stack, position)
}

// writeMetaReview writes the metadata envelope with review's decision, merge
// state, and mergeability.
func (h *prReviewStateHarness) writeMetaReview(
	number int,
	review prReviewStateReview,
	stack map[string]any,
	position int,
) {
	h.t.Helper()
	pull := prReviewStateMetaPull(number, review)
	if stack != nil {
		pull["stack"] = stack
		pull["stackEntry"] = map[string]any{"position": position}
	}
	writeJSON(h.t, h.dataFile(fmt.Sprintf("meta-%d.json", number)), map[string]any{
		"data": map[string]any{
			"repository": map[string]any{"pullRequest": pull},
		},
	})
}

// writeMetaQueue writes the metadata envelope for a PR the merge queue holds,
// with the entry's state.
func (h *prReviewStateHarness) writeMetaQueue(number int, review prReviewStateReview, state string) {
	h.t.Helper()
	pull := prReviewStateMetaPull(number, review)
	pull["isInMergeQueue"] = true
	pull["mergeQueueEntry"] = map[string]any{"position": 1, "state": state}
	writeJSON(h.t, h.dataFile(fmt.Sprintf("meta-%d.json", number)), map[string]any{
		"data": map[string]any{
			"repository": map[string]any{"pullRequest": pull},
		},
	})
}

// prReviewStateReviewEntry is one review node the metadata envelope serves.
type prReviewStateReviewEntry struct {
	Author      string
	State       string
	Body        string
	CommitID    string
	SubmittedAt string
}

// prReviewStateReviewNodes converts review entries to the GraphQL review nodes
// the metadata and older-review fixtures serve.
func prReviewStateReviewNodes(reviews ...prReviewStateReviewEntry) []map[string]any {
	nodes := make([]map[string]any, 0, len(reviews))
	for _, review := range reviews {
		nodes = append(nodes, map[string]any{
			"author":      map[string]any{"login": review.Author},
			"state":       review.State,
			"body":        review.Body,
			"commit":      map[string]any{"oid": review.CommitID},
			"submittedAt": review.SubmittedAt,
		})
	}
	return nodes
}

// mutateMetaPull edits PR number's metadata pullRequest object in place,
// preserving the envelope's other fields.
func (h *prReviewStateHarness) mutateMetaPull(number int, mutate func(pull map[string]any)) {
	h.t.Helper()
	path := h.dataFile(fmt.Sprintf("meta-%d.json", number))
	raw, err := os.ReadFile(path)
	if err != nil {
		h.t.Fatalf("read meta %d: %v", number, err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		h.t.Fatalf("parse meta %d: %v", number, err)
	}
	data := document["data"].(map[string]any)
	repository := data["repository"].(map[string]any)
	mutate(repository["pullRequest"].(map[string]any))
	writeJSON(h.t, path, document)
}

// writeComments records PR 42's issue comments.
func (h *prReviewStateHarness) writeComments(comments ...fakeIssueComment) {
	h.t.Helper()
	if comments == nil {
		comments = []fakeIssueComment{}
	}
	writeJSON(h.t, h.dataFile("comments-42.json"), comments)
}

// writeCommentsError makes PR 42's issue-comment read fail.
func (h *prReviewStateHarness) writeCommentsError(message string) {
	h.t.Helper()
	writeDoc(h.t, h.dataFile("comments-error-42.txt"), message)
}

// writeReviews attaches reviews to PR number's metadata envelope.
func (h *prReviewStateHarness) writeReviews(number int, reviews ...prReviewStateReviewEntry) {
	h.t.Helper()
	h.mutateMetaPull(number, func(pull map[string]any) {
		pull["reviews"] = map[string]any{"nodes": prReviewStateReviewNodes(reviews...)}
	})
}

// setReviewsPageInfo records whether the metadata review page has older pages
// and the cursor to request the next one.
func (h *prReviewStateHarness) setReviewsPageInfo(number int, hasPrevious bool, startCursor string) {
	h.t.Helper()
	h.mutateMetaPull(number, func(pull map[string]any) {
		reviews := pull["reviews"].(map[string]any)
		reviews["pageInfo"] = map[string]any{"hasPreviousPage": hasPrevious, "startCursor": startCursor}
	})
}

// writeReviewPage writes an older reviews page the fake GraphQL read serves for
// the given before-cursor.
func (h *prReviewStateHarness) writeReviewPage(number int, cursor string, reviews ...prReviewStateReviewEntry) {
	h.t.Helper()
	writeJSON(h.t, h.dataFile(fmt.Sprintf("reviews-%d-page-%s.json", number, cursor)), map[string]any{
		"data": map[string]any{
			"repository": map[string]any{
				"pullRequest": map[string]any{
					"number": number,
					"reviews": map[string]any{
						"pageInfo": map[string]any{"hasPreviousPage": false, "startCursor": ""},
						"nodes":    prReviewStateReviewNodes(reviews...),
					},
				},
			},
		},
	})
}

// prReviewStateMetaPull is the pullRequest object the metadata envelopes start
// from, not queued and without a stack.
func prReviewStateMetaPull(number int, review prReviewStateReview) map[string]any {
	return map[string]any{
		"number":           number,
		"title":            fmt.Sprintf("PR %d", number),
		"state":            "OPEN",
		"headRefOid":       "abc123def4567890",
		"reviewDecision":   review.reviewDecision,
		"mergeable":        review.mergeable,
		"mergeStateStatus": review.mergeStateStatus,
		"baseRefName":      "main",
		"headRefName":      "chore/work",
		"isInMergeQueue":   false,
		"mergeQueueEntry":  nil,
	}
}

// writeMetaMergeable writes a clean metadata envelope whose merge state is null
// and whose mergeable field carries mergeable, the shape GitHub uses while it
// still computes the merge state.
func (h *prReviewStateHarness) writeMetaMergeable(number int, mergeable string) {
	h.t.Helper()
	writeJSON(h.t, h.dataFile(fmt.Sprintf("meta-%d.json", number)), map[string]any{
		"data": map[string]any{
			"repository": map[string]any{"pullRequest": map[string]any{
				"number":           number,
				"title":            fmt.Sprintf("PR %d", number),
				"state":            "OPEN",
				"headRefOid":       "abc123def4567890",
				"reviewDecision":   "APPROVED",
				"mergeable":        mergeable,
				"mergeStateStatus": nil,
				"baseRefName":      "main",
				"headRefName":      "chore/work",
			}},
		},
	})
}

func (h *prReviewStateHarness) writeChecks(number int, checks ...prReviewStateCheck) {
	h.t.Helper()
	nodes := make([]map[string]any, 0, len(checks))
	for _, check := range checks {
		nodes = append(nodes, prReviewStateCheckNode(check))
	}
	h.writeCheckNodes(number, "", false, "", nodes...)
}

// prReviewStateCheckNode renders a check as the CheckRun shape statusCheckRollup
// reports.
func prReviewStateCheckNode(check prReviewStateCheck) map[string]any {
	node := map[string]any{"__typename": "CheckRun", "name": check.Name, "status": "COMPLETED", "conclusion": nil}
	switch check.Bucket {
	case "pass":
		node["conclusion"] = "SUCCESS"
	case "fail":
		node["conclusion"] = "FAILURE"
	case "skipping":
		node["conclusion"] = "SKIPPED"
	case "pending":
		node["status"] = "IN_PROGRESS"
	case "unknown":
		node["conclusion"] = "SOMETHING_NEW"
	}
	return node
}

// writeCheckNodes writes one statusCheckRollup page with arbitrary nodes.
func (h *prReviewStateHarness) writeCheckNodes(
	number int,
	suffix string,
	hasNextPage bool,
	endCursor string,
	nodes ...map[string]any,
) {
	h.t.Helper()
	if nodes == nil {
		nodes = []map[string]any{}
	}
	writeJSON(h.t, h.dataFile(fmt.Sprintf("checks-%d%s.json", number, suffix)), map[string]any{
		"data": map[string]any{
			"repository": map[string]any{
				"pullRequest": map[string]any{
					"statusCheckRollup": map[string]any{
						"contexts": map[string]any{
							"pageInfo": map[string]any{"hasNextPage": hasNextPage, "endCursor": endCursor},
							"nodes":    nodes,
						},
					},
				},
			},
		},
	})
}

// writeCheckPageAt writes one statusCheckRollup page; suffix selects the file
// the fake serves for the endCursor.
func (h *prReviewStateHarness) writeCheckPageAt(
	number int,
	suffix string,
	hasNextPage bool,
	endCursor string,
	checks ...map[string]any,
) {
	h.t.Helper()
	h.writeCheckNodes(number, suffix, hasNextPage, endCursor, checks...)
}

func (h *prReviewStateHarness) writeThreads(number int, threads ...prReviewStateThread) {
	h.t.Helper()
	h.writeThreadPage(number, false, threads...)
}

// writeRawThreadPage writes a page the command cannot decode, to exercise a
// failed page read.
func (h *prReviewStateHarness) writeRawThreadPage(number int, content string) {
	h.t.Helper()
	writeDoc(h.t, h.dataFile(fmt.Sprintf("threads-%d.json", number)), content+"\n")
}

// writeMissingChecks records a PR whose head has no status check rollup.
func (h *prReviewStateHarness) writeMissingChecks(number int) {
	h.t.Helper()
	writeJSON(h.t, h.dataFile(fmt.Sprintf("checks-%d.json", number)), map[string]any{
		"data": map[string]any{
			"repository": map[string]any{
				"pullRequest": map[string]any{"statusCheckRollup": nil},
			},
		},
	})
}

// writeChecksError makes the fake's check read fail with message, as an auth or
// API failure does.
func (h *prReviewStateHarness) writeChecksError(number int, message string) {
	h.t.Helper()
	writeDoc(h.t, h.dataFile(fmt.Sprintf("checks-error-%d.txt", number)), message+"\n")
}

// writeList makes the fake's `gh pr list` answer with numbers.
func (h *prReviewStateHarness) writeList(numbers ...int) {
	h.t.Helper()
	list := make([]map[string]any, 0, len(numbers))
	for _, number := range numbers {
		list = append(list, map[string]any{"number": number})
	}
	writeJSON(h.t, h.dataFile("list.json"), list)
}

func (h *prReviewStateHarness) writeThreadPage(number int, hasNextPage bool, threads ...prReviewStateThread) {
	h.t.Helper()
	h.writeThreadPageAt(number, "", hasNextPage, "", threads...)
}

// writeThreadPageAt writes one reviewThreads page; suffix selects the page file
// the fake serves for the endCursor.
func (h *prReviewStateHarness) writeThreadPageAt(
	number int,
	suffix string,
	hasNextPage bool,
	endCursor string,
	threads ...prReviewStateThread,
) {
	h.t.Helper()
	if threads == nil {
		threads = []prReviewStateThread{}
	}
	writeJSON(h.t, h.dataFile(fmt.Sprintf("threads-%d%s.json", number, suffix)), map[string]any{
		"data": map[string]any{
			"repository": map[string]any{
				"pullRequest": map[string]any{
					"reviewThreads": map[string]any{
						"pageInfo": map[string]any{"hasNextPage": hasNextPage, "endCursor": endCursor},
						"nodes":    threads,
					},
				},
			},
		},
	})
}

func (h *prReviewStateHarness) dataFile(name string) string {
	return filepath.Join(h.dataDir, name)
}

// readSnapshot returns the snapshot path printed on stdout, parsed.
func (h *prReviewStateHarness) readSnapshot(stdout string) prReviewStateSnapshot {
	h.t.Helper()
	path := h.snapshotPath(stdout)
	data, err := os.ReadFile(path)
	if err != nil {
		h.t.Fatalf("read snapshot %s: %v", path, err)
	}
	var snapshot prReviewStateSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		h.t.Fatalf("parse snapshot %s: %v\n%s", path, err, data)
	}
	return snapshot
}

func (h *prReviewStateHarness) snapshotPath(stdout string) string {
	h.t.Helper()
	path := ""
	for line := range strings.SplitSeq(stdout, "\n") {
		if rest, ok := strings.CutPrefix(line, "snapshot: "); ok {
			path = rest
			break
		}
	}
	if path == "" {
		h.t.Fatalf("stdout has no snapshot path:\n%s", stdout)
	}
	return path
}

// prReviewStatePassingChecks returns a passing check set for the repo's gate
// list plus one advisory check.
func prReviewStatePassingChecks() []prReviewStateCheck {
	return []prReviewStateCheck{
		{"lint", "pass"},
		{"test", "pass"},
		{"race", "pass"},
		{"deadcode", "pass"},
		{"changelog", "pass"},
		{"integration (docker build)", "pass"},
	}
}

// prReviewStateCheckBucket returns the bucket of the named check in pull.
func prReviewStateCheckBucket(pull prReviewStatePull, name string) string {
	for _, check := range pull.Checks {
		if check.Name == name {
			return check.Bucket
		}
	}
	return ""
}

// prReviewStateSnapshotNumbers returns the snapshot's pull request numbers in
// order.
func prReviewStateSnapshotNumbers(snapshot prReviewStateSnapshot) []int {
	numbers := make([]int, 0, len(snapshot.Pulls))
	for _, pull := range snapshot.Pulls {
		numbers = append(numbers, pull.Number)
	}
	return numbers
}

// prReviewStateThreads builds unresolved threads followed by resolved ones.
func prReviewStateThreads(unresolved, resolved int) []prReviewStateThread {
	return prReviewStateThreadsNamed("PRRT_", unresolved, resolved)
}

// prReviewStateThreadsNamed builds threads with id prefix, then resolved ones.
func prReviewStateThreadsNamed(prefix string, unresolved, resolved int) []prReviewStateThread {
	threads := make([]prReviewStateThread, 0, unresolved+resolved)
	for i := 1; i <= unresolved; i++ {
		thread := prReviewStateThread{
			ID:   fmt.Sprintf("%s%d", prefix, i),
			Path: "internal/example.go",
			Line: i,
		}
		comment := prReviewStateComment{Body: "### <b>Fix</b> the race\n\nThe details."}
		comment.Author.Login = "coderabbitai[bot]"
		thread.Comments.Nodes = []prReviewStateComment{comment}
		threads = append(threads, thread)
	}
	for i := 1; i <= resolved; i++ {
		threads = append(threads, prReviewStateThread{
			ID:         fmt.Sprintf("%sresolved_%d", prefix, i),
			IsResolved: true,
			Path:       "internal/example.go",
			Line:       i,
		})
	}
	return threads
}

func snapshotHasThread(threads []prReviewStateThreadSnapshot, id string) bool {
	for _, thread := range threads {
		if thread.ID == id {
			return true
		}
	}
	return false
}

// prReviewStateTableCount returns the unresolved count of number's table row.
func prReviewStateTableCount(t *testing.T, stdout, number string) string {
	t.Helper()
	return prReviewStateTableCell(t, stdout, number, "UNRESOLVED")
}

// prReviewStateTableCell returns number's table cell under the named column, so
// a case reads a column without depending on its position.
func prReviewStateTableCell(t *testing.T, stdout, number, column string) string {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	if len(lines) < 2 {
		t.Fatalf("stdout has no table:\n%s", stdout)
	}
	header := strings.Split(lines[0], "\t")
	for _, line := range lines[1:] {
		fields := strings.Split(line, "\t")
		if len(fields) != len(header) || fields[0] != number {
			continue
		}
		for index, name := range header {
			if name == column {
				return fields[index]
			}
		}
		t.Fatalf("table has no %s column: %v", column, header)
	}
	t.Fatalf("no table row for PR %s:\n%s", number, stdout)
	return ""
}

// prReviewStateTableHasRow reports whether stdout holds a table row for PR
// number (the header line also starts at column zero, so the row's first field
// must be exactly the number).
func prReviewStateTableHasRow(stdout, number string) bool {
	for line := range strings.SplitSeq(stdout, "\n") {
		if first, _, _ := strings.Cut(line, "\t"); first == number {
			return true
		}
	}
	return false
}

// prReviewStateFakeGh serves the state command and the resolve mutations. It
// activates only under PR_REVIEW_STATE_FAKE_GH so the other harnesses keep the
// shared fake's behaviour.
func prReviewStateFakeGh(args []string) (handled bool, stdout, stderr string, status int) {
	if envOption("PR_REVIEW_STATE_FAKE_GH") == "" || len(args) < 2 {
		return false, "", "", 0
	}
	joined := strings.Join(args, " ")
	if prReviewStateIsGraphQL(args) {
		// A GraphQL call must supply a variable under the name its query
		// declares; anything else reaches GitHub as an unused argument and fails
		// the call. Rejecting it here reports the mistake as the fake's error
		// instead of the command's read failure.
		if undeclared := prReviewStateUndeclaredVariable(args); undeclared != "" {
			return true, "", "fake gh: variable " + undeclared + " is not declared by the query: " + joined + "\n", 1
		}
	}
	switch {
	case args[0] == "api" && strings.Contains(joined, "/issues/") && strings.Contains(joined, "/comments"):
		return serveFakeIssueComments(args, envOption("PR_REVIEW_STATE_DIR"))
	case strings.Contains(joined, "addPullRequestReviewThreadReply"):
		return true, `{"data":{"addPullRequestReviewThreadReply":{"comment":{"id":"C_reply","url":"https://example.test/comment"}}}}`, "", 0
	case strings.Contains(joined, "submitPullRequestReview"):
		if message, err := os.ReadFile(
			filepath.Join(envOption("PR_REVIEW_STATE_DIR"), "submit-error.txt"),
		); err == nil {
			return true, "", string(message), 1
		}
		return true, `{"data":{"submitPullRequestReview":{"pullRequestReview":{"id":"PRR_pending","state":"COMMENTED"}}}}`, "", 0
	case strings.Contains(joined, "resolveReviewThread"):
		return true, `{"data":{"resolveReviewThread":{"thread":{"id":"PRRT_abc","isResolved":true}}}}`, "", 0
	case prReviewStateIsGraphQL(args) && strings.Contains(joined, "PullRequestReviewComment"):
		return prReviewStateServe("reply-review.json")
	case prReviewStateIsGraphQL(args) && strings.Contains(joined, "PullRequestReviewThread"):
		return prReviewStateServe("thread-owner-" + prReviewStateGraphQLVariable(args, "id") + ".json")
	case args[0] == "repo" && args[1] == "view":
		return true, `{"nameWithOwner":"` + prReviewStateRepoName() + `"}` + "\n", "", 0
	case args[0] == "pr" && args[1] == "view":
		return prReviewStateServeMetaHead(args)
	case args[0] == "pr" && args[1] == "list":
		return prReviewStateServe("list.json")
	case prReviewStateIsGraphQL(args):
		return prReviewStateServeQuery(args, joined)
	}
	return true, "", "fake gh: unexpected call: " + joined + "\n", 1
}

func prReviewStateIsGraphQL(args []string) bool {
	return args[0] == "api" && args[1] == "graphql"
}

// prReviewStatePaginationName returns base with a cursor page suffix when the
// call supplies one.
func prReviewStatePaginationName(base string, args []string) string {
	if cursor := prReviewStateGraphQLVariable(args, "cursor"); cursor != "" {
		return base + "-page-" + cursor
	}
	return base
}

// prReviewStateServeQuery answers the snapshot's non-review GraphQL queries from
// their fixture files.
func prReviewStateServeQuery(args []string, joined string) (bool, string, string, int) {
	number := prReviewStateGraphQLVariable(args, "n")
	if strings.Contains(joined, "statusCheckRollup") {
		if message, err := os.ReadFile(
			filepath.Join(envOption("PR_REVIEW_STATE_DIR"), "checks-error-"+number+".txt"),
		); err == nil {
			return true, "", string(message), 1
		}
		return prReviewStateServe(prReviewStatePaginationName("checks-"+number, args) + ".json")
	}
	if strings.Contains(joined, "reviewThreads") {
		return prReviewStateServe(prReviewStatePaginationName("threads-"+number, args) + ".json")
	}
	if strings.Contains(joined, "reviews(last:50,before:") {
		cursor := prReviewStateGraphQLVariable(args, "cursor")
		return prReviewStateServe("reviews-" + number + "-page-" + cursor + ".json")
	}
	return prReviewStateServe("meta-" + number + ".json")
}

// prReviewStateRepoName is the repository the fake `gh repo view` reports.
func prReviewStateRepoName() string {
	return "inoio/agents-sandbox"
}

// prReviewStateServeMetaHead answers the cheap head read from the metadata file
// the snapshot reads, so a fixture that moves the head is what both see.
func prReviewStateServeMetaHead(args []string) (bool, string, string, int) {
	number := ""
	if len(args) > 2 {
		number = args[2]
	}
	data, err := os.ReadFile(filepath.Join(envOption("PR_REVIEW_STATE_DIR"), "meta-"+number+".json"))
	if err != nil {
		return true, "", "fake gh: read meta head: " + err.Error() + "\n", 1
	}
	var meta struct {
		Data struct {
			Repository struct {
				PullRequest struct {
					HeadRefOid string `json:"headRefOid"`
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &meta); err != nil {
		return true, "", "fake gh: decode meta head: " + err.Error() + "\n", 1
	}
	head, err := json.Marshal(map[string]string{"headRefOid": meta.Data.Repository.PullRequest.HeadRefOid})
	if err != nil {
		return true, "", "fake gh: encode meta head: " + err.Error() + "\n", 1
	}
	return true, string(head) + "\n", "", 0
}

func prReviewStateServe(name string) (bool, string, string, int) {
	data, err := os.ReadFile(filepath.Join(envOption("PR_REVIEW_STATE_DIR"), name))
	if err != nil {
		return true, "", "fake gh: read " + name + ": " + err.Error() + "\n", 1
	}
	return true, string(data), "", 0
}

// prReviewStateGraphQLVariable returns the value of a GraphQL variable passed
// as `-F name=value` or `-f name=value`. The name must match exactly: a plain
// prefix test reads `--jq` as the variable `id`.
func prReviewStateGraphQLVariable(args []string, name string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] != "-F" && args[i] != "-f" {
			continue
		}
		if key, value, ok := strings.Cut(args[i+1], "="); ok && key == name {
			return value
		}
	}
	return ""
}

// prReviewStateUndeclaredVariable returns the first variable a call supplies
// with `-F`/`-f` that its query does not declare, or "". `query` carries the
// document itself, so it is not a variable.
func prReviewStateUndeclaredVariable(args []string) string {
	supplied := make([]string, 0, len(args)/2)
	query := ""
	for i := 0; i+1 < len(args); i++ {
		if args[i] != "-F" && args[i] != "-f" {
			continue
		}
		name, value, ok := strings.Cut(args[i+1], "=")
		if !ok {
			continue
		}
		if name == "query" {
			query = value
			continue
		}
		supplied = append(supplied, name)
	}
	declared := prReviewStateDeclaredVariables(query)
	for _, name := range supplied {
		if !declared[name] {
			return name
		}
	}
	return ""
}

// prReviewStateDeclaredVariables returns the variable names a GraphQL document
// declares between the operation and its selection set.
func prReviewStateDeclaredVariables(query string) map[string]bool {
	declared := map[string]bool{}
	open := strings.Index(query, "(")
	if open < 0 {
		return declared
	}
	closing := strings.Index(query[open:], ")")
	if closing < 0 {
		return declared
	}
	for declaration := range strings.SplitSeq(query[open+1:open+closing], ",") {
		name, _, ok := strings.Cut(declaration, ":")
		if !ok {
			continue
		}
		declared[strings.TrimPrefix(strings.TrimSpace(name), "$")] = true
	}
	return declared
}
