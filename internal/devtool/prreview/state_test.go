package prreview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/poll"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

func fixedStateClock() poll.Clock {
	return poll.ClockFunc(func() time.Time {
		return time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	})
}

func unitMetaJSON(pr int, mutate func(pull map[string]any)) string {
	pull := map[string]any{
		"number":           pr,
		"title":            fmt.Sprintf("PR %d", pr),
		"state":            "OPEN",
		"headRefOid":       "abc123def4567890",
		"reviewDecision":   "APPROVED",
		"mergeable":        "MERGEABLE",
		"mergeStateStatus": "CLEAN",
		"baseRefName":      "main",
		"headRefName":      "chore/work",
		"isInMergeQueue":   false,
		"mergeQueueEntry":  nil,
		"reviews": map[string]any{
			"pageInfo": map[string]any{"hasPreviousPage": false, "startCursor": ""},
			"nodes":    []any{},
		},
	}
	if mutate != nil {
		mutate(pull)
	}
	data, err := json.Marshal(map[string]any{
		"data": map[string]any{
			"repository": map[string]any{"pullRequest": pull},
		},
	})
	if err != nil {
		panic(err)
	}
	return string(data)
}

func unitChecksPageJSON(nodes []map[string]any, hasNext bool, endCursor string) string {
	if nodes == nil {
		nodes = []map[string]any{}
	}
	data, err := json.Marshal(map[string]any{
		"data": map[string]any{
			"repository": map[string]any{
				"pullRequest": map[string]any{
					"statusCheckRollup": map[string]any{
						"contexts": map[string]any{
							"pageInfo": map[string]any{"hasNextPage": hasNext, "endCursor": endCursor},
							"nodes":    nodes,
						},
					},
				},
			},
		},
	})
	if err != nil {
		panic(err)
	}
	return string(data)
}

func unitThreadsPageJSON(nodes []map[string]any, hasNext bool, endCursor string) string {
	if nodes == nil {
		nodes = []map[string]any{}
	}
	data, err := json.Marshal(map[string]any{
		"data": map[string]any{
			"repository": map[string]any{
				"pullRequest": map[string]any{
					"reviewThreads": map[string]any{
						"pageInfo": map[string]any{"hasNextPage": hasNext, "endCursor": endCursor},
						"nodes":    nodes,
					},
				},
			},
		},
	})
	if err != nil {
		panic(err)
	}
	return string(data)
}

func unitOlderReviewsPageJSON(nodes []map[string]any, hasPrevious bool, startCursor string) string {
	if nodes == nil {
		nodes = []map[string]any{}
	}
	data, err := json.Marshal(map[string]any{
		"data": map[string]any{
			"repository": map[string]any{
				"pullRequest": map[string]any{
					"reviews": map[string]any{
						"pageInfo": map[string]any{"hasPreviousPage": hasPrevious, "startCursor": startCursor},
						"nodes":    nodes,
					},
				},
			},
		},
	})
	if err != nil {
		panic(err)
	}
	return string(data)
}

func unitCommentsSlurpJSON(comments []map[string]any) string {
	if comments == nil {
		comments = []map[string]any{}
	}
	data, err := json.Marshal([][]map[string]any{comments})
	if err != nil {
		panic(err)
	}
	return string(data)
}

func unitCheckNode(typename, name, status, conclusion, contextName, state string) map[string]any {
	node := map[string]any{"__typename": typename}
	if name != "" {
		node["name"] = name
	}
	if status != "" {
		node["status"] = status
	}
	if conclusion != "" {
		node["conclusion"] = conclusion
	}
	if contextName != "" {
		node["context"] = contextName
	}
	if state != "" {
		node["state"] = state
	}
	return node
}

func unitThreadNode(id, path string, line int, resolved bool, title string) map[string]any {
	return map[string]any{
		"id":         id,
		"isResolved": resolved,
		"path":       path,
		"line":       line,
		"comments": map[string]any{
			"nodes": []map[string]any{{
				"author": map[string]any{"login": "coderabbitai[bot]"},
				"body":   title,
			}},
		},
	}
}

type fakeStateGH struct {
	meta          func(pr int) (string, error)
	olderReviews  map[string]string
	olderError    error
	comments      func(pr int) (string, error)
	checks        func(pr int, cursor string) (string, error)
	threads       func(pr int, cursor string) (string, error)
	list          func(args []string) (string, error)
	head          func(pr int) (string, error)
	calls         []string
	headCalls     int
	metaCallCount int
	olderCalls    int
}

func newFakeStateGH() *fakeStateGH {
	return &fakeStateGH{
		meta: func(pr int) (string, error) {
			return unitMetaJSON(pr, nil), nil
		},
		olderReviews: map[string]string{},
		comments: func(int) (string, error) {
			return unitCommentsSlurpJSON(nil), nil
		},
		checks: func(int, string) (string, error) {
			return unitChecksPageJSON(nil, false, ""), nil
		},
		threads: func(int, string) (string, error) {
			return unitThreadsPageJSON(nil, false, ""), nil
		},
		list: func([]string) (string, error) {
			return "[]", nil
		},
		head: func(int) (string, error) {
			return "abc123def4567890", nil
		},
	}
}

func (f *fakeStateGH) runner() gh.Runner {
	return gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		joined := strings.Join(args, " ")
		f.calls = append(f.calls, joined)
		if len(args) >= 2 && args[0] == "api" && args[1] == "graphql" {
			query, variables := unitGraphQLArgs(args)
			switch {
			case strings.Contains(query, "statusCheckRollup"):
				return f.checks(unitAtoi(variables["n"]), variables["cursor"])
			case strings.Contains(query, "reviewThreads"):
				return f.threads(unitAtoi(variables["n"]), variables["cursor"])
			case strings.Contains(query, "reviews(last:50,before:"):
				f.olderCalls++
				if f.olderError != nil {
					return "", f.olderError
				}
				page, ok := f.olderReviews[variables["cursor"]]
				if !ok {
					return "", &proc.Error{Stderr: "missing older reviews fixture", ExitCode: 1}
				}
				return page, nil
			default:
				f.metaCallCount++
				return f.meta(unitAtoi(variables["n"]))
			}
		}
		if len(args) >= 2 && args[0] == "api" && strings.Contains(joined, "/issues/") &&
			strings.Contains(joined, "/comments") {
			return f.comments(unitIssueNumber(args))
		}
		if len(args) >= 2 && args[0] == "pr" && args[1] == "view" {
			f.headCalls++
			head, err := f.head(unitAtoi(args[2]))
			if err != nil {
				return "", err
			}
			return fmt.Sprintf(`{"headRefOid":%q}`, head), nil
		}
		if len(args) >= 2 && args[0] == "pr" && args[1] == "list" {
			return f.list(args)
		}
		return "", fmt.Errorf("unexpected gh call: %s", joined)
	})
}

func unitGraphQLArgs(args []string) (string, map[string]string) {
	variables := map[string]string{}
	query := ""
	for index := 0; index+1 < len(args); index++ {
		if args[index] != "-f" && args[index] != "-F" {
			continue
		}
		key, value, ok := strings.Cut(args[index+1], "=")
		if !ok {
			continue
		}
		if key == "query" {
			query = value
		} else {
			variables[key] = value
		}
	}
	return query, variables
}

func unitIssueNumber(args []string) int {
	for _, arg := range args {
		parts := strings.Split(arg, "/")
		if len(parts) == 6 && parts[3] == "issues" && parts[5] == "comments" {
			return unitAtoi(parts[4])
		}
	}
	return 0
}

func unitAtoi(value string) int {
	number := 0
	for _, digit := range value {
		if digit < '0' || digit > '9' {
			return 0
		}
		number = number*10 + int(digit-'0')
	}
	return number
}

func stubGateCall(t *testing.T, fn func(context.Context, GateOptions, Deps) GateResult) {
	t.Helper()
	previous := gateCall
	gateCall = fn
	t.Cleanup(func() { gateCall = previous })
}

func runStateForTest(
	t *testing.T,
	fake *fakeStateGH,
	options StateOptions,
) (int, string, string, stateSnapshot, string, string) {
	t.Helper()
	tempDir := t.TempDir()
	t.Setenv("TMPDIR", tempDir)
	var stdout, stderr bytes.Buffer
	code := State(
		context.Background(),
		options,
		Deps{
			GH:         fake.runner(),
			Git:        nil,
			Clock:      fixedStateClock(),
			Sleeper:    poll.Real{},
			Classifier: nil,
		},
		&stdout,
		&stderr,
	)
	snapshotPath := ""
	for line := range strings.SplitSeq(stdout.String(), "\n") {
		if rest, ok := strings.CutPrefix(line, "snapshot: "); ok {
			snapshotPath = rest
			break
		}
	}
	var snapshot stateSnapshot
	if snapshotPath != "" {
		data, err := readFileForTest(t, snapshotPath)
		if err != nil {
			t.Fatalf("read snapshot %s: %v", snapshotPath, err)
		}
		if err := json.Unmarshal(data, &snapshot); err != nil {
			t.Fatalf("parse snapshot: %v\n%s", err, data)
		}
	}
	return code, stdout.String(), stderr.String(), snapshot, snapshotPath, tempDir
}

func readFileForTest(t *testing.T, path string) ([]byte, error) {
	t.Helper()
	return os.ReadFile(path)
}

func stateTableRow(t *testing.T, stdout, number string) []string {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	if len(lines) < 2 {
		t.Fatalf("stdout has no table:\n%s", stdout)
	}
	header := strings.Split(lines[0], "\t")
	for _, line := range lines[1:] {
		fields := strings.Split(line, "\t")
		if len(fields) == len(header) && fields[0] == number {
			return fields
		}
	}
	t.Fatalf("no table row for PR %s:\n%s", number, stdout)
	return nil
}

func stateTableCell(t *testing.T, stdout, number, column string) string {
	t.Helper()
	header := strings.Split(strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")[0], "\t")
	row := stateTableRow(t, stdout, number)
	for index, name := range header {
		if name == column {
			return row[index]
		}
	}
	t.Fatalf("no %s column", column)
	return ""
}

//nolint:gocyclo,cyclop // one fixture builds the full snapshot and asserts every field and table cell.
func TestStateSnapshotTableAndJSON(t *testing.T) {
	longHead := "abcdef0123456789abcdef0123456789abcdef01"
	fake := newFakeStateGH()
	fake.meta = func(pr int) (string, error) {
		return unitMetaJSON(pr, func(pull map[string]any) {
			pull["headRefOid"] = longHead
			pull["reviewDecision"] = "NONE"
			pull["isInMergeQueue"] = true
			pull["mergeQueueEntry"] = map[string]any{"position": 1, "state": "LOCKED"}
			pull["stack"] = map[string]any{"number": 1161, "size": 2}
			pull["stackEntry"] = map[string]any{"position": 2}
		}), nil
	}
	fake.checks = func(int, string) (string, error) {
		return unitChecksPageJSON([]map[string]any{
			unitCheckNode("CheckRun", "lint", "COMPLETED", "SUCCESS", "", ""),
			unitCheckNode("CheckRun", "hermetic", "COMPLETED", "FAILURE", "", ""),
			unitCheckNode("CheckRun", "mutation (changed lines)", "IN_PROGRESS", "", "", ""),
			unitCheckNode("CheckRun", "mystery", "COMPLETED", "NEW_CONCLUSION", "", ""),
			unitCheckNode("CheckRun", "attest", "COMPLETED", "SKIPPED", "", ""),
			unitCheckNode("StatusContext", "", "", "", "codecov/patch", "SUCCESS"),
			unitCheckNode("StatusContext", "", "", "", "coverage", "FAILURE"),
		}, false, ""), nil
	}
	fake.threads = func(int, string) (string, error) {
		return unitThreadsPageJSON([]map[string]any{
			unitThreadNode("PRRT_1", "internal/example.go", 1, false, "### <b>Fix</b> the race\n\nThe details."),
			unitThreadNode("PRRT_2", "internal/example.go", 2, false, "## Second thread"),
			unitThreadNode("PRRT_resolved", "internal/example.go", 3, true, "### Done"),
		}, false, ""), nil
	}

	code, stdout, stderr, snapshot, snapshotPath, tempDir := runStateForTest(t, fake, StateOptions{
		Attention:    false,
		NoGate:       true,
		Mine:         false,
		Search:       "",
		PullRequests: []int{42},
	})
	if code != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", code, stderr)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want empty", stderr)
	}
	if filepath.Dir(filepath.Dir(snapshotPath)) != tempDir {
		t.Errorf("snapshot dir = %q, want under TMPDIR %q", snapshotPath, tempDir)
	}
	if snapshot.GeneratedAt != "2026-12-24T10:00:00Z" {
		t.Errorf("generated_at = %q, want fixed clock value", snapshot.GeneratedAt)
	}
	if len(snapshot.Pulls) != 1 {
		t.Fatalf("pulls = %d, want 1", len(snapshot.Pulls))
	}
	pull := snapshot.Pulls[0]
	if pull.Number != 42 || pull.HeadRefOid != longHead {
		t.Errorf("pull identity = %d %q, want 42 %q", pull.Number, pull.HeadRefOid, longHead)
	}
	if pull.ReviewDecision != "NONE" || pull.MergeState != "CLEAN" {
		t.Errorf("decision/merge = %q/%q, want NONE/CLEAN", pull.ReviewDecision, pull.MergeState)
	}
	if pull.Gate != nil {
		t.Errorf("gate = %v, want nil for --no-gate", *pull.Gate)
	}
	if pull.Mergeable == nil || *pull.Mergeable != "MERGEABLE" ||
		pull.MergeStateStatus == nil || *pull.MergeStateStatus != "CLEAN" {
		t.Errorf("mergeable/status = %v/%v, want MERGEABLE/CLEAN", pull.Mergeable, pull.MergeStateStatus)
	}
	if len(pull.Checks) != 7 {
		t.Fatalf("checks = %d, want 7", len(pull.Checks))
	}
	wantBuckets := map[string]string{
		"lint": "pass", "hermetic": "fail", "mutation (changed lines)": "pending",
		"mystery": "unknown", "attest": "skipping", "codecov/patch": "pass", "coverage": "fail",
	}
	for _, check := range pull.Checks {
		if wantBuckets[check.Name] != check.Bucket {
			t.Errorf("check %q bucket = %q, want %q", check.Name, check.Bucket, wantBuckets[check.Name])
		}
	}
	if pull.UnresolvedThreadCount != 2 || len(pull.UnresolvedThreads) != 2 {
		t.Fatalf("unresolved = %d/%d, want 2", pull.UnresolvedThreadCount, len(pull.UnresolvedThreads))
	}
	if pull.UnresolvedThreads[0].Title != "Fix the race" ||
		pull.UnresolvedThreads[0].Author != "coderabbitai[bot]" {
		t.Errorf("thread = %+v, want title Fix the race", pull.UnresolvedThreads[0])
	}
	if !pull.Queue.InQueue || pull.Queue.Position == nil || *pull.Queue.Position != 1 ||
		pull.Queue.State == nil || *pull.Queue.State != "LOCKED" {
		t.Errorf("queue = %+v, want queued 1/LOCKED", pull.Queue)
	}
	if pull.Stack == nil || pull.Stack.Number != 1161 || pull.Stack.Size != 2 ||
		pull.Stack.Position == nil || *pull.Stack.Position != 2 {
		t.Errorf("stack = %+v, want number 1161 size 2 position 2", pull.Stack)
	}

	if got := stateTableCell(t, stdout, "42", "HEAD"); got != longHead[:12] {
		t.Errorf("HEAD = %q, want %q", got, longHead[:12])
	}
	if got := stateTableCell(t, stdout, "42", "DECISION"); got != "NONE" {
		t.Errorf("DECISION = %q, want NONE", got)
	}
	if got := stateTableCell(t, stdout, "42", "GATE"); got != "-" {
		t.Errorf("GATE = %q, want -", got)
	}
	if got := stateTableCell(t, stdout, "42", "CHECKS"); got !=
		"ok=3/7 fail=hermetic,coverage pending=mutation (changed lines) unknown=mystery" {
		t.Errorf("CHECKS = %q", got)
	}
	if got := stateTableCell(t, stdout, "42", "BODY"); got != "-" {
		t.Errorf("BODY = %q, want -", got)
	}
	if got := stateTableCell(t, stdout, "42", "UNRESOLVED"); got != "2" {
		t.Errorf("UNRESOLVED = %q, want 2", got)
	}
	if got := stateTableCell(t, stdout, "42", "QUEUE"); got != "queued 1/LOCKED" {
		t.Errorf("QUEUE = %q, want queued 1/LOCKED", got)
	}
	if got := stateTableCell(t, stdout, "42", "STACK"); got != "stack #1161 2/2" {
		t.Errorf("STACK = %q, want stack #1161 2/2", got)
	}
	if !strings.Contains(stdout, "PR\tHEAD\tDECISION\tGATE\tMERGE\tCHECKS\tBODY\tUNRESOLVED\tQUEUE\tSTACK") {
		t.Errorf("stdout missing table header:\n%s", stdout)
	}
	if !strings.Contains(stdout, "checks: the full statusCheckRollup set") {
		t.Errorf("stdout missing checks footnote:\n%s", stdout)
	}
	if !strings.Contains(stdout, "body: CodeRabbit review or reviewed summary comment") {
		t.Errorf("stdout missing body footnote:\n%s", stdout)
	}
	if !strings.Contains(stdout, "gate: ./scripts/devtool.sh pr-review-gate") {
		t.Errorf("stdout missing gate footnote:\n%s", stdout)
	}
	if strings.Contains(stdout, "attention:") {
		t.Errorf("stdout has attention footer without --attention:\n%s", stdout)
	}
	raw, err := readFileForTest(t, snapshotPath)
	if err != nil {
		t.Fatalf("read raw snapshot: %v", err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("parse raw snapshot: %v", err)
	}
	pulls, ok := document["pulls"].([]any)
	if !ok || len(pulls) != 1 {
		t.Fatalf("raw pulls = %v", document["pulls"])
	}
	rawPull := pulls[0].(map[string]any)
	for _, key := range []string{
		"number", "title", "state", "headRefOid", "reviewDecision", "gate", "mergeable",
		"mergeStateStatus", "merge_state", "baseRefName", "headRefName", "checks", "review_body",
		"unresolved_thread_count", "unresolved_threads", "queue", "stack",
	} {
		if _, present := rawPull[key]; !present {
			t.Errorf("raw snapshot pull missing key %q", key)
		}
	}
	if rawPull["gate"] != nil || rawPull["review_body"] != nil {
		t.Errorf("raw gate/review_body = %v/%v, want null", rawPull["gate"], rawPull["review_body"])
	}
	rawChecks := rawPull["checks"].([]any)
	if fields := rawChecks[0].(map[string]any); len(fields) != 2 {
		t.Errorf("raw check object keys = %v, want only name and bucket", fields)
	}
}

func TestStateRowEscapesTSVFields(t *testing.T) {
	name := "lint\tlinux\\path\r\nnext"
	row := stateRow(statePull{
		Number:     1,
		HeadRefOid: "abcdef0123456789abcdef0123456789abcdef01",
		Checks:     []stateCheck{{Name: name, Bucket: checkBucketFail}},
	})
	fields := strings.Split(row, "\t")
	if len(fields) != 10 {
		t.Fatalf("row has %d tab-separated fields, want 10: %q", len(fields), row)
	}
	if got, want := fields[5], `ok=0/1 fail=lint\tlinux\\path\r\nnext`; got != want {
		t.Errorf("CHECKS = %q, want %q", got, want)
	}
}

func TestStateAttention(t *testing.T) {
	fake := newFakeStateGH()
	fake.meta = func(pr int) (string, error) {
		return unitMetaJSON(pr, func(pull map[string]any) {
			switch pr {
			case 10:
				pull["reviewDecision"] = "NONE"
			case 11:
				pull["mergeable"] = "CONFLICTING"
				pull["mergeStateStatus"] = nil
			case 12:
				pull["reviewDecision"] = "CHANGES_REQUESTED"
			}
		}), nil
	}
	fake.checks = func(pr int, _ string) (string, error) {
		if pr == 12 {
			return unitChecksPageJSON([]map[string]any{
				unitCheckNode("CheckRun", "test", "COMPLETED", "FAILURE", "", ""),
			}, false, ""), nil
		}
		return unitChecksPageJSON(nil, false, ""), nil
	}
	fake.threads = func(pr int, _ string) (string, error) {
		if pr == 13 {
			return unitThreadsPageJSON([]map[string]any{
				unitThreadNode("PRRT_1", "file.go", 1, false, "### Open"),
			}, false, ""), nil
		}
		return unitThreadsPageJSON(nil, false, ""), nil
	}
	code, stdout, stderr, snapshot, _, _ := runStateForTest(t, fake, StateOptions{
		Attention:    true,
		NoGate:       true,
		Mine:         false,
		Search:       "",
		PullRequests: []int{10, 11, 12, 13},
	})
	if code != 0 {
		t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
	}
	if strings.Contains(stdout, "\n10\t") {
		t.Errorf("clean PR 10 should be filtered:\n%s", stdout)
	}
	for _, number := range []string{"11", "12", "13"} {
		if !slices.ContainsFunc(strings.Split(stdout, "\n"), func(line string) bool {
			return strings.HasPrefix(line, number+"\t")
		}) {
			t.Errorf("PR %s should need attention:\n%s", number, stdout)
		}
	}
	if !strings.Contains(stdout, "attention: 3 of 4 pull requests") {
		t.Errorf("stdout missing attention footer:\n%s", stdout)
	}
	if len(snapshot.Pulls) != 4 {
		t.Errorf("snapshot pulls = %d, want all 4", len(snapshot.Pulls))
	}
	if snapshot.Pulls[1].MergeState != "CONFLICTING" {
		t.Errorf("PR 11 merge_state = %q, want CONFLICTING", snapshot.Pulls[1].MergeState)
	}
}

func TestStateNeedsAttention(t *testing.T) {
	t.Parallel()
	gate := func(value string) *string { return &value }
	stateAt := func(state string) *string { return &state }
	passing := []stateCheck{{Name: "lint", Bucket: "pass"}, {Name: "attest", Bucket: "skipping"}}
	cases := []struct {
		name string
		pull statePull
		want bool
	}{
		{"clean", statePull{Checks: passing, ReviewDecision: "APPROVED", MergeState: "CLEAN"}, false},
		{"decision NONE is no signal", statePull{Checks: passing, ReviewDecision: "NONE", MergeState: "CLEAN"}, false},
		{"decision required", statePull{Checks: passing, ReviewDecision: "REVIEW_REQUIRED", MergeState: "CLEAN"}, true},
		{
			"failing check",
			statePull{
				Checks:         []stateCheck{{Name: "fail", Bucket: "fail"}},
				ReviewDecision: "NONE",
				MergeState:     "CLEAN",
			},
			true,
		},
		{
			"pending check",
			statePull{
				Checks:         []stateCheck{{Name: "pending", Bucket: "pending"}},
				ReviewDecision: "NONE",
				MergeState:     "CLEAN",
			},
			true,
		},
		{"merge dirty", statePull{Checks: passing, ReviewDecision: "NONE", MergeState: "DIRTY"}, true},
		{"merge blocked", statePull{Checks: passing, ReviewDecision: "NONE", MergeState: "BLOCKED"}, true},
		{"merge conflicting", statePull{Checks: passing, ReviewDecision: "NONE", MergeState: "CONFLICTING"}, true},
		{
			"unresolved thread",
			statePull{Checks: passing, ReviewDecision: "NONE", MergeState: "CLEAN", UnresolvedThreadCount: 1},
			true,
		},
		{"body finding", statePull{
			Checks: passing, ReviewDecision: "NONE", MergeState: "CLEAN",
			ReviewBody: &reviewBody{Findings: []string{"finding"}},
		}, true},
		{"empty review body", statePull{
			Checks: passing, ReviewDecision: "NONE", MergeState: "CLEAN",
			ReviewBody: &reviewBody{},
		}, false},
		{"body failed premerge", statePull{
			Checks: passing, ReviewDecision: "NONE", MergeState: "CLEAN",
			ReviewBody: &reviewBody{FailedPreMergeChecks: []string{"Title check"}},
		}, true},
		{"queue unmergeable", statePull{
			Checks: passing, ReviewDecision: "NONE", MergeState: "CLEAN",
			Queue: stateQueue{InQueue: true, State: stateAt("UNMERGEABLE")},
		}, true},
		{"queue locked", statePull{
			Checks: passing, ReviewDecision: "NONE", MergeState: "CLEAN",
			Queue: stateQueue{InQueue: true, State: stateAt("LOCKED")},
		}, false},
		{"not queued with unmergeable state", statePull{
			Checks: passing, ReviewDecision: "NONE", MergeState: "CLEAN",
			Queue: stateQueue{InQueue: false, State: stateAt("UNMERGEABLE")},
		}, false},
		{"queued without state", statePull{
			Checks: passing, ReviewDecision: "NONE", MergeState: "CLEAN",
			Queue: stateQueue{InQueue: true, State: nil},
		}, false},
		{
			"gate pass",
			statePull{Checks: passing, ReviewDecision: "NONE", MergeState: "CLEAN", Gate: gate("pass(ok)")},
			false,
		},
		{
			"gate fail",
			statePull{Checks: passing, ReviewDecision: "NONE", MergeState: "CLEAN", Gate: gate("fail(no-review)")},
			true,
		},
		{
			"gate error",
			statePull{Checks: passing, ReviewDecision: "NONE", MergeState: "CLEAN", Gate: gate("error")},
			true,
		},
		{"gate absent", statePull{Checks: passing, ReviewDecision: "NONE", MergeState: "CLEAN"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := stateNeedsAttention(tc.pull); got != tc.want {
				t.Errorf("stateNeedsAttention = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestStateGateColumn(t *testing.T) {
	t.Run("pass, fail, and error verdicts render in the table and snapshot", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			result    GateResult
			want      string
			attention bool
		}{
			{"pass", GateResult{Exit: 0, Detail: "review at head from delegated", Clause: ""}, "pass(review at head from delegated)", false},
			{"fail", GateResult{Exit: 1, Detail: "", Clause: "no-review"}, "fail(no-review)", true},
			{"error", GateResult{Exit: 2, Detail: "", Clause: ""}, "error", true},
			{"error without detail", GateResult{Exit: 0, Detail: "", Clause: ""}, "error", true},
			{"error without clause", GateResult{Exit: 1, Detail: "", Clause: ""}, "error", true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fake := newFakeStateGH()
				stubGateCall(t, func(context.Context, GateOptions, Deps) GateResult { return tc.result })
				code, stdout, stderr, snapshot, _, _ := runStateForTest(t, fake, StateOptions{
					Attention:    tc.attention,
					NoGate:       false,
					Mine:         false,
					Search:       "",
					PullRequests: []int{42},
				})
				if code != 0 {
					t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
				}
				if got := stateTableCell(t, stdout, "42", "GATE"); got != tc.want {
					t.Errorf("GATE = %q, want %q", got, tc.want)
				}
				if snapshot.Pulls[0].Gate == nil || *snapshot.Pulls[0].Gate != tc.want {
					t.Errorf("snapshot gate = %v, want %q", snapshot.Pulls[0].Gate, tc.want)
				}
			})
		}
	})

	t.Run("discovery and --no-gate do not ask the gate", func(t *testing.T) {
		for name, options := range map[string]StateOptions{
			"discovery": {Attention: false, NoGate: false, Mine: true, Search: "", PullRequests: nil},
			"no-gate":   {Attention: false, NoGate: true, Mine: false, Search: "", PullRequests: []int{42}},
		} {
			t.Run(name, func(t *testing.T) {
				fake := newFakeStateGH()
				fake.list = func([]string) (string, error) { return `[{"number":42}]`, nil }
				gateCalls := 0
				stubGateCall(t, func(context.Context, GateOptions, Deps) GateResult {
					gateCalls++
					return GateResult{Exit: 0, Detail: "unexpected", Clause: ""}
				})
				code, stdout, stderr, snapshot, _, _ := runStateForTest(t, fake, options)
				if code != 0 {
					t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
				}
				if gateCalls != 0 {
					t.Errorf("gate calls = %d, want 0", gateCalls)
				}
				if got := stateTableCell(t, stdout, "42", "GATE"); got != "-" {
					t.Errorf("GATE = %q, want -", got)
				}
				if snapshot.Pulls[0].Gate != nil {
					t.Errorf("snapshot gate = %q, want nil", *snapshot.Pulls[0].Gate)
				}
			})
		}
	})

	t.Run("a row with no head does not ask the gate", func(t *testing.T) {
		fake := newFakeStateGH()
		fake.meta = func(pr int) (string, error) {
			return unitMetaJSON(pr, func(pull map[string]any) { pull["headRefOid"] = "" }), nil
		}
		gateCalls := 0
		stubGateCall(t, func(context.Context, GateOptions, Deps) GateResult {
			gateCalls++
			return GateResult{Exit: 0, Detail: "unexpected", Clause: ""}
		})
		code, stdout, stderr, _, _, _ := runStateForTest(t, fake, StateOptions{
			Attention:    false,
			NoGate:       false,
			Mine:         false,
			Search:       "",
			PullRequests: []int{42},
		})
		if code != 0 {
			t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
		}
		if gateCalls != 0 {
			t.Errorf("gate calls = %d, want 0", gateCalls)
		}
		if got := stateTableCell(t, stdout, "42", "GATE"); got != "error" {
			t.Errorf("GATE = %q, want error", got)
		}
	})

	t.Run("the gate is asked about the row's head and the row is re-read when it moves", func(t *testing.T) {
		fake := newFakeStateGH()
		currentHead := "abc123def4567890"
		const moved = "def456abc1234567"
		fake.meta = func(pr int) (string, error) {
			return unitMetaJSON(pr, func(pull map[string]any) { pull["headRefOid"] = currentHead }), nil
		}
		fake.head = func(int) (string, error) { return currentHead, nil }
		var asked []string
		stubGateCall(t, func(_ context.Context, options GateOptions, _ Deps) GateResult {
			asked = append(asked, options.ExpectedHead)
			if len(asked) == 1 {
				currentHead = moved
				return GateResult{Exit: 1, Detail: "", Clause: "review-read-failed"}
			}
			return GateResult{Exit: 0, Detail: "review at head from delegated", Clause: ""}
		})
		code, stdout, stderr, snapshot, _, _ := runStateForTest(t, fake, StateOptions{
			Attention:    false,
			NoGate:       false,
			Mine:         false,
			Search:       "",
			PullRequests: []int{42},
		})
		if code != 0 {
			t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
		}
		if diff := cmp.Diff([]string{"abc123def4567890", moved}, asked); diff != "" {
			t.Errorf("gate asked about %v, want %v (-want +got):\n%s", asked, []string{"abc123def4567890", moved}, diff)
		}
		if got := stateTableCell(t, stdout, "42", "HEAD"); got != moved[:12] {
			t.Errorf("HEAD = %q, want %q", got, moved[:12])
		}
		if got := stateTableCell(t, stdout, "42", "GATE"); got != "pass(review at head from delegated)" {
			t.Errorf("GATE = %q", got)
		}
		if snapshot.Pulls[0].HeadRefOid != moved {
			t.Errorf("snapshot head = %q, want %q", snapshot.Pulls[0].HeadRefOid, moved)
		}
	})

	t.Run("a head race is not retried when the head did not move", func(t *testing.T) {
		fake := newFakeStateGH()
		gateCalls := 0
		stubGateCall(t, func(context.Context, GateOptions, Deps) GateResult {
			gateCalls++
			return GateResult{Exit: 1, Detail: "", Clause: "review-read-failed"}
		})
		code, stdout, stderr, _, _, _ := runStateForTest(t, fake, StateOptions{
			Attention:    false,
			NoGate:       false,
			Mine:         false,
			Search:       "",
			PullRequests: []int{42},
		})
		if code != 0 {
			t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
		}
		if gateCalls != 1 {
			t.Errorf("gate calls = %d, want 1", gateCalls)
		}
		if got := stateTableCell(t, stdout, "42", "GATE"); got != "fail(review-read-failed)" {
			t.Errorf("GATE = %q, want fail(review-read-failed)", got)
		}
	})

	t.Run("a head that keeps moving is re-read up to the bound", func(t *testing.T) {
		fake := newFakeStateGH()
		currentHead := "start"
		fake.meta = func(pr int) (string, error) {
			return unitMetaJSON(pr, func(pull map[string]any) { pull["headRefOid"] = currentHead }), nil
		}
		fake.head = func(int) (string, error) { return currentHead, nil }
		var asked []string
		stubGateCall(t, func(_ context.Context, options GateOptions, _ Deps) GateResult {
			asked = append(asked, options.ExpectedHead)
			currentHead = fmt.Sprintf("moved%d", len(asked))
			return GateResult{Exit: 1, Detail: "", Clause: "review-read-failed"}
		})
		code, stdout, stderr, snapshot, _, _ := runStateForTest(t, fake, StateOptions{
			Attention:    false,
			NoGate:       false,
			Mine:         false,
			Search:       "",
			PullRequests: []int{42},
		})
		if code != 0 {
			t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
		}
		if diff := cmp.Diff([]string{"start", "moved1", "moved2"}, asked); diff != "" {
			t.Errorf(
				"gate asked about %v, want %v (-want +got):\n%s",
				asked,
				[]string{"start", "moved1", "moved2"},
				diff,
			)
		}
		if got := stateTableCell(t, stdout, "42", "GATE"); got != "fail(review-read-failed)" {
			t.Errorf("GATE = %q, want fail(review-read-failed)", got)
		}
		if snapshot.Pulls[0].HeadRefOid != "moved2" {
			t.Errorf("snapshot head = %q, want moved2", snapshot.Pulls[0].HeadRefOid)
		}
	})

	t.Run("a failed head re-read keeps the first verdict", func(t *testing.T) {
		fake := newFakeStateGH()
		fake.head = func(int) (string, error) {
			return "", &proc.Error{Stderr: "head read failed", ExitCode: 1}
		}
		gateCalls := 0
		stubGateCall(t, func(context.Context, GateOptions, Deps) GateResult {
			gateCalls++
			return GateResult{Exit: 1, Detail: "", Clause: "review-read-failed"}
		})
		code, stdout, stderr, _, _, _ := runStateForTest(t, fake, StateOptions{
			Attention:    false,
			NoGate:       false,
			Mine:         false,
			Search:       "",
			PullRequests: []int{42},
		})
		if code != 0 {
			t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
		}
		if gateCalls != 1 {
			t.Errorf("gate calls = %d, want 1", gateCalls)
		}
		if got := stateTableCell(t, stdout, "42", "GATE"); got != "fail(review-read-failed)" {
			t.Errorf("GATE = %q", got)
		}
	})
}

func TestStateGatePassingVerdictStopsRetry(t *testing.T) {
	t.Run("a passing verdict does not re-read the head", func(t *testing.T) {
		fake := newFakeStateGH()
		fake.head = func(int) (string, error) {
			return "moved-head", nil
		}
		gateCalls := 0
		stubGateCall(t, func(context.Context, GateOptions, Deps) GateResult {
			gateCalls++
			return GateResult{Exit: 0, Detail: "review at head from delegated", Clause: ""}
		})
		code, stdout, stderr, _, _, _ := runStateForTest(t, fake, StateOptions{
			Attention:    false,
			NoGate:       false,
			Mine:         false,
			Search:       "",
			PullRequests: []int{42},
		})
		if code != 0 {
			t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
		}
		if gateCalls != 1 {
			t.Errorf("gate calls = %d, want 1", gateCalls)
		}
		if fake.headCalls != 0 {
			t.Errorf("head calls = %d, want 0", fake.headCalls)
		}
		if got := stateTableCell(t, stdout, "42", "GATE"); got != "pass(review at head from delegated)" {
			t.Errorf("GATE = %q", got)
		}
	})
}

func TestStatePagination(t *testing.T) {
	t.Run("multi-page checks and threads complete", func(t *testing.T) {
		fake := newFakeStateGH()
		fake.checks = func(_ int, cursor string) (string, error) {
			if cursor == "" {
				return unitChecksPageJSON([]map[string]any{
					unitCheckNode("CheckRun", "lint", "COMPLETED", "SUCCESS", "", ""),
				}, true, "CHECKS_1"), nil
			}
			if cursor == "CHECKS_1" {
				return unitChecksPageJSON([]map[string]any{
					unitCheckNode("CheckRun", "race", "COMPLETED", "FAILURE", "", ""),
				}, false, ""), nil
			}
			return "", fmt.Errorf("unexpected cursor %q", cursor)
		}
		fake.threads = func(_ int, cursor string) (string, error) {
			if cursor == "" {
				return unitThreadsPageJSON([]map[string]any{
					unitThreadNode("PRRT_page1", "a.go", 1, false, "### One"),
				}, true, "THREADS_1"), nil
			}
			if cursor == "THREADS_1" {
				return unitThreadsPageJSON([]map[string]any{
					unitThreadNode("PRRT_page2", "b.go", 2, false, "### Two"),
				}, false, ""), nil
			}
			return "", fmt.Errorf("unexpected cursor %q", cursor)
		}
		code, _, stderr, snapshot, _, _ := runStateForTest(t, fake, StateOptions{
			Attention: false, NoGate: true, Mine: false, Search: "", PullRequests: []int{42},
		})
		if code != 0 {
			t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
		}
		if len(snapshot.Pulls[0].Checks) != 2 || len(snapshot.Pulls[0].UnresolvedThreads) != 2 {
			t.Errorf(
				"checks/threads = %d/%d, want 2/2",
				len(snapshot.Pulls[0].Checks),
				len(snapshot.Pulls[0].UnresolvedThreads),
			)
		}
		joined := strings.Join(fake.calls, "\n")
		if !strings.Contains(joined, "cursor=CHECKS_1") || !strings.Contains(joined, "cursor=THREADS_1") {
			t.Errorf("calls did not supply cursors:\n%s", joined)
		}
	})

	t.Run("older review pages load until a CodeRabbit body is found", func(t *testing.T) {
		fake := newFakeStateGH()
		fake.meta = func(pr int) (string, error) {
			return unitMetaJSON(pr, func(pull map[string]any) {
				pull["headRefOid"] = unitHead
				pull["reviews"] = map[string]any{
					"pageInfo": map[string]any{"hasPreviousPage": true, "startCursor": "cursor-old"},
					"nodes": []map[string]any{{
						"author":      map[string]any{"login": "coderabbitai"},
						"state":       "COMMENTED",
						"body":        "",
						"commit":      map[string]any{"oid": unitHead},
						"submittedAt": "2026-12-17T19:05:00Z",
					}},
				}
			}), nil
		}
		fake.olderReviews["cursor-old"] = unitOlderReviewsPageJSON([]map[string]any{{
			"author":      map[string]any{"login": "coderabbitai"},
			"state":       "COMMENTED",
			"body":        unitPromptBody,
			"commit":      map[string]any{"oid": unitHead},
			"submittedAt": "2026-12-17T19:00:00Z",
		}}, false, "")
		code, _, stderr, snapshot, _, _ := runStateForTest(t, fake, StateOptions{
			Attention: false, NoGate: true, Mine: false, Search: "", PullRequests: []int{42},
		})
		if code != 0 {
			t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
		}
		if snapshot.Pulls[0].ReviewBody == nil || len(snapshot.Pulls[0].ReviewBody.Findings) != 1 {
			t.Errorf("review_body = %+v, want older page's CodeRabbit finding", snapshot.Pulls[0].ReviewBody)
		}
		joined := strings.Join(fake.calls, "\n")
		if !strings.Contains(joined, "reviews(last:50,before:$cursor)") ||
			!strings.Contains(joined, "cursor=cursor-old") {
			t.Errorf("older review page was not requested:\n%s", joined)
		}
	})

	t.Run("a latest CodeRabbit body stops older review paging", func(t *testing.T) {
		fake := newFakeStateGH()
		fake.meta = func(pr int) (string, error) {
			return unitMetaJSON(pr, func(pull map[string]any) {
				pull["reviews"] = map[string]any{
					"pageInfo": map[string]any{"hasPreviousPage": true, "startCursor": "cursor-old"},
					"nodes": []map[string]any{{
						"author":      map[string]any{"login": "coderabbitai"},
						"state":       "COMMENTED",
						"body":        unitPromptBody,
						"commit":      map[string]any{"oid": "abc123def4567890"},
						"submittedAt": "2026-12-17T19:05:00Z",
					}},
				}
			}), nil
		}
		code, _, stderr, _, _, _ := runStateForTest(t, fake, StateOptions{
			Attention: false, NoGate: true, Mine: false, Search: "", PullRequests: []int{42},
		})
		if code != 0 {
			t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
		}
		if strings.Contains(strings.Join(fake.calls, "\n"), "reviews(last:50,before:") {
			t.Errorf("older reviews fetched despite latest CodeRabbit body:\n%s", strings.Join(fake.calls, "\n"))
		}
	})

	t.Run("older review paging stops when the older page has no previous page", func(t *testing.T) {
		fake := newFakeStateGH()
		fake.meta = func(pr int) (string, error) {
			return unitMetaJSON(pr, func(pull map[string]any) {
				pull["reviews"] = map[string]any{
					"pageInfo": map[string]any{"hasPreviousPage": true, "startCursor": "cursor-old"},
					"nodes":    []map[string]any{},
				}
			}), nil
		}
		fake.olderReviews["cursor-old"] = unitOlderReviewsPageJSON([]map[string]any{{
			"author":      map[string]any{"login": "coderabbitai"},
			"state":       "COMMENTED",
			"body":        "",
			"commit":      map[string]any{"oid": unitHead},
			"submittedAt": "2026-12-17T19:00:00Z",
		}}, false, "")
		code, _, stderr, snapshot, _, _ := runStateForTest(t, fake, StateOptions{
			Attention: false, NoGate: true, Mine: false, Search: "", PullRequests: []int{42},
		})
		if code != 0 {
			t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
		}
		if fake.olderCalls != 1 {
			t.Errorf("older review calls = %d, want 1", fake.olderCalls)
		}
		if snapshot.Pulls[0].ReviewBody != nil {
			t.Errorf("review_body = %+v, want nil", snapshot.Pulls[0].ReviewBody)
		}
	})

	t.Run("a non-CodeRabbit review body does not stop older review paging", func(t *testing.T) {
		fake := newFakeStateGH()
		fake.meta = func(pr int) (string, error) {
			return unitMetaJSON(pr, func(pull map[string]any) {
				pull["reviews"] = map[string]any{
					"pageInfo": map[string]any{"hasPreviousPage": true, "startCursor": "cursor-old"},
					"nodes": []map[string]any{{
						"author":      map[string]any{"login": "human"},
						"state":       "COMMENTED",
						"body":        "human review body",
						"commit":      map[string]any{"oid": unitHead},
						"submittedAt": "2026-12-17T19:05:00Z",
					}},
				}
			}), nil
		}
		fake.olderReviews["cursor-old"] = unitOlderReviewsPageJSON([]map[string]any{{
			"author":      map[string]any{"login": "coderabbitai"},
			"state":       "COMMENTED",
			"body":        unitPromptBody,
			"commit":      map[string]any{"oid": unitHead},
			"submittedAt": "2026-12-17T19:00:00Z",
		}}, false, "")
		code, _, stderr, snapshot, _, _ := runStateForTest(t, fake, StateOptions{
			Attention: false, NoGate: true, Mine: false, Search: "", PullRequests: []int{42},
		})
		if code != 0 {
			t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
		}
		if fake.olderCalls != 1 {
			t.Errorf("older review calls = %d, want 1", fake.olderCalls)
		}
		if snapshot.Pulls[0].ReviewBody == nil || len(snapshot.Pulls[0].ReviewBody.Findings) != 1 {
			t.Errorf("review_body = %+v, want older page's CodeRabbit finding", snapshot.Pulls[0].ReviewBody)
		}
	})
}

func TestStateIncompleteReadsFailClosed(t *testing.T) {
	baseOptions := StateOptions{Attention: false, NoGate: true, Mine: false, Search: "", PullRequests: []int{42}}
	cases := []struct {
		name       string
		setup      func(*fakeStateGH)
		wantStatus int
		wantStderr string
	}{
		{
			"metadata read failure",
			func(fake *fakeStateGH) {
				fake.meta = func(int) (string, error) {
					return "", &proc.Error{Stderr: "HTTP 401: Bad credentials", ExitCode: 1}
				}
			},
			1, "could not read its metadata: HTTP 401: Bad credentials",
		},
		{
			"missing reviews start cursor",
			func(fake *fakeStateGH) {
				fake.meta = func(pr int) (string, error) {
					return unitMetaJSON(pr, func(pull map[string]any) {
						pull["reviews"].(map[string]any)["pageInfo"] = map[string]any{
							"hasPreviousPage": true, "startCursor": "",
						}
					}), nil
				}
			},
			1, "no startCursor",
		},
		{
			"older reviews read failure",
			func(fake *fakeStateGH) {
				fake.meta = func(pr int) (string, error) {
					return unitMetaJSON(pr, func(pull map[string]any) {
						pull["reviews"].(map[string]any)["pageInfo"] = map[string]any{
							"hasPreviousPage": true, "startCursor": "cursor-old",
						}
					}), nil
				}
				fake.olderError = &proc.Error{Stderr: "HTTP 500", ExitCode: 1}
			},
			1, "could not read its older reviews: HTTP 500",
		},
		{
			"comments read failure",
			func(fake *fakeStateGH) {
				fake.comments = func(int) (string, error) {
					return "", &proc.Error{
						Stderr:   "HTTP 401: Bad credentials (https://api.github.com)",
						ExitCode: 1,
					}
				}
			},
			1, "could not read its issue comments",
		},
		{
			"comments invalid JSON",
			func(fake *fakeStateGH) {
				fake.comments = func(int) (string, error) { return "{not json", nil }
			},
			1, "could not read its issue comments",
		},
		{
			"checks read failure",
			func(fake *fakeStateGH) {
				fake.checks = func(int, string) (string, error) {
					return "", &proc.Error{
						Stderr:   "HTTP 401: Bad credentials (https://api.github.com/graphql)",
						ExitCode: 1,
					}
				}
			},
			1, "Bad credentials",
		},
		{
			"checks missing end cursor",
			func(fake *fakeStateGH) {
				fake.checks = func(int, string) (string, error) {
					return unitChecksPageJSON(nil, true, ""), nil
				}
			},
			1, "no endCursor",
		},
		{
			"threads read failure",
			func(fake *fakeStateGH) {
				fake.threads = func(int, string) (string, error) {
					return "", &proc.Error{Stderr: "HTTP 500", ExitCode: 1}
				}
			},
			1, "could not read its review threads: HTTP 500",
		},
		{
			"threads invalid JSON",
			func(fake *fakeStateGH) {
				fake.threads = func(int, string) (string, error) { return "{not json", nil }
			},
			1, "could not read its review threads",
		},
		{
			"threads missing end cursor",
			func(fake *fakeStateGH) {
				fake.threads = func(int, string) (string, error) {
					return unitThreadsPageJSON(nil, true, ""), nil
				}
			},
			1, "no endCursor",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeStateGH()
			tc.setup(fake)
			code, stdout, stderr, _, snapshotPath, _ := runStateForTest(t, fake, baseOptions)
			if code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; stderr %s", code, tc.wantStatus, stderr)
			}
			if !strings.Contains(stderr, tc.wantStderr) {
				t.Errorf("stderr %q does not contain %q", stderr, tc.wantStderr)
			}
			if snapshotPath != "" || strings.Contains(stdout, "snapshot:") {
				t.Errorf("a failed snapshot printed a path: %q", stdout)
			}
		})
	}

	t.Run("checks page cap fails closed", func(t *testing.T) {
		fake := newFakeStateGH()
		checksCalls := 0
		fake.checks = func(int, string) (string, error) {
			checksCalls++
			return unitChecksPageJSON(nil, true, "cursor"), nil
		}
		code, stdout, stderr, _, _, _ := runStateForTest(t, fake, baseOptions)
		if code != 1 || !strings.Contains(stderr, "did not finish after 1000 pages") {
			t.Fatalf("status = %d, stderr = %q, want page-cap failure", code, stderr)
		}
		if checksCalls != 1000 {
			t.Errorf("checks pages fetched = %d, want 1000", checksCalls)
		}
		if strings.Contains(stdout, "snapshot:") {
			t.Errorf("failed snapshot printed path: %s", stdout)
		}
	})

	t.Run("reviews page cap fails closed", func(t *testing.T) {
		fake := newFakeStateGH()
		fake.meta = func(pr int) (string, error) {
			return unitMetaJSON(pr, func(pull map[string]any) {
				pull["reviews"].(map[string]any)["pageInfo"] = map[string]any{
					"hasPreviousPage": true, "startCursor": "cursor",
				}
			}), nil
		}
		fake.olderReviews["cursor"] = unitOlderReviewsPageJSON(nil, true, "cursor")
		code, stdout, stderr, _, _, _ := runStateForTest(t, fake, baseOptions)
		if code != 1 || !strings.Contains(stderr, "reviews did not finish after 1000 pages") {
			t.Fatalf("status = %d, stderr = %q, want page-cap failure", code, stderr)
		}
		if fake.olderCalls != 1000 {
			t.Errorf("older review pages fetched = %d, want 1000", fake.olderCalls)
		}
		if strings.Contains(stdout, "snapshot:") {
			t.Errorf("failed snapshot printed path: %s", stdout)
		}
	})

	t.Run("threads page cap fails closed", func(t *testing.T) {
		fake := newFakeStateGH()
		threadsCalls := 0
		fake.threads = func(int, string) (string, error) {
			threadsCalls++
			return unitThreadsPageJSON(nil, true, "cursor"), nil
		}
		code, stdout, stderr, _, _, _ := runStateForTest(t, fake, baseOptions)
		if code != 1 || !strings.Contains(stderr, "reviewThreads did not finish after 1000 pages") {
			t.Fatalf("status = %d, stderr = %q, want page-cap failure", code, stderr)
		}
		if threadsCalls != 1000 {
			t.Errorf("thread pages fetched = %d, want 1000", threadsCalls)
		}
		if strings.Contains(stdout, "snapshot:") {
			t.Errorf("failed snapshot printed path: %s", stdout)
		}
	})
}

func TestStateDiscovery(t *testing.T) {
	t.Run("--mine resolves open PRs authored by me, sorted and deduped, without the gate", func(t *testing.T) {
		fake := newFakeStateGH()
		fake.list = func([]string) (string, error) {
			return `[{"number":57},{"number":12},{"number":57},{"number":3}]`, nil
		}
		gateCalls := 0
		stubGateCall(t, func(context.Context, GateOptions, Deps) GateResult {
			gateCalls++
			return GateResult{Exit: 2, Detail: "", Clause: ""}
		})
		code, stdout, stderr, snapshot, _, _ := runStateForTest(t, fake, StateOptions{
			Attention: false, NoGate: false, Mine: true, Search: "", PullRequests: nil,
		})
		if code != 0 {
			t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
		}
		if gateCalls != 0 {
			t.Errorf("gate calls = %d, want 0 for discovery", gateCalls)
		}
		if !strings.Contains(
			strings.Join(fake.calls, "\n"),
			"pr list --author @me --state open --limit 1000 --json number",
		) {
			t.Errorf("discovery argv wrong:\n%s", strings.Join(fake.calls, "\n"))
		}
		numbers := make([]int, 0, len(snapshot.Pulls))
		for _, pull := range snapshot.Pulls {
			numbers = append(numbers, pull.Number)
			if pull.Gate != nil {
				t.Errorf("PR %d gate = %q, want nil", pull.Number, *pull.Gate)
			}
		}
		if diff := cmp.Diff([]int{3, 12, 57}, numbers); diff != "" {
			t.Errorf("snapshot numbers = %v, want %v (-want +got):\n%s", numbers, []int{3, 12, 57}, diff)
		}
		for _, number := range []string{"3", "12", "57"} {
			if got := stateTableCell(t, stdout, number, "GATE"); got != "-" {
				t.Errorf("GATE for %s = %q, want -", number, got)
			}
		}
	})

	t.Run("--search passes the query through and sorts the result", func(t *testing.T) {
		fake := newFakeStateGH()
		fake.list = func([]string) (string, error) { return `[{"number":9},{"number":4}]`, nil }
		code, _, stderr, snapshot, _, _ := runStateForTest(t, fake, StateOptions{
			Attention: false, NoGate: false, Mine: false, Search: "stack:inoio/agents-sandbox/7", PullRequests: nil,
		})
		if code != 0 {
			t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
		}
		if !strings.Contains(
			strings.Join(fake.calls, "\n"),
			"pr list --search stack:inoio/agents-sandbox/7 --state open --limit 1000 --json number",
		) {
			t.Errorf("discovery argv wrong:\n%s", strings.Join(fake.calls, "\n"))
		}
		if got := []int{snapshot.Pulls[0].Number, snapshot.Pulls[1].Number}; !slices.Equal(got, []int{4, 9}) {
			t.Errorf("snapshot numbers = %v, want [4 9]", got)
		}
	})

	t.Run("a discovery at the limit is refused", func(t *testing.T) {
		fake := newFakeStateGH()
		fake.list = func([]string) (string, error) {
			var builder strings.Builder
			builder.WriteString("[")
			for index := range stateDiscoveryLimit {
				if index > 0 {
					builder.WriteString(",")
				}
				fmt.Fprintf(&builder, `{"number":%d}`, index+1)
			}
			builder.WriteString("]")
			return builder.String(), nil
		}
		code, stdout, stderr, _, _, _ := runStateForTest(t, fake, StateOptions{
			Attention: false, NoGate: false, Mine: true, Search: "", PullRequests: nil,
		})
		if code != 1 {
			t.Fatalf("status = %d, want 1", code)
		}
		if !strings.Contains(stderr, "discovery limit") {
			t.Errorf("stderr = %q, want discovery-limit refusal", stderr)
		}
		if strings.Contains(stdout, "snapshot:") {
			t.Errorf("refused discovery printed a snapshot path: %s", stdout)
		}
	})

	t.Run("an empty discovery is usage status 2", func(t *testing.T) {
		fake := newFakeStateGH()
		fake.list = func([]string) (string, error) { return "[]", nil }
		code, stdout, stderr, _, _, _ := runStateForTest(t, fake, StateOptions{
			Attention: false, NoGate: false, Mine: true, Search: "", PullRequests: nil,
		})
		if code != 2 {
			t.Fatalf("status = %d, want 2", code)
		}
		if !strings.Contains(stderr, "no pull requests") {
			t.Errorf("stderr = %q, want no-pull-requests message", stderr)
		}
		if strings.Contains(stdout, "snapshot:") {
			t.Errorf("empty discovery printed a snapshot path: %s", stdout)
		}
	})

	t.Run("a failed discovery reports the gh failure", func(t *testing.T) {
		fake := newFakeStateGH()
		fake.list = func([]string) (string, error) {
			return "", &proc.Error{Stderr: "HTTP 500", ExitCode: 1}
		}
		code, _, stderr, _, _, _ := runStateForTest(t, fake, StateOptions{
			Attention: false, NoGate: false, Mine: true, Search: "", PullRequests: nil,
		})
		if code != 1 || !strings.Contains(stderr, "gh pr list --author @me failed: HTTP 500") {
			t.Fatalf("status = %d, stderr = %q, want gh pr list failure", code, stderr)
		}
	})
}

func TestStatePropagatesGHStderr(t *testing.T) {
	const (
		firstLine   = "HTTP 502: Bad Gateway"
		laterLine   = "gh: second diagnostic line"
		multiStderr = firstLine + "\n" + laterLine + "\n"
	)
	cases := []struct {
		name      string
		options   StateOptions
		setup     func(*fakeStateGH)
		wantError string
	}{
		{
			name:    "discovery pr list",
			options: StateOptions{Attention: false, NoGate: true, Mine: true, Search: "", PullRequests: nil},
			setup: func(fake *fakeStateGH) {
				fake.list = func([]string) (string, error) {
					return "", &proc.Error{Stderr: multiStderr, ExitCode: 1}
				}
			},
			wantError: "gh pr list --author @me failed: " + firstLine,
		},
		{
			name: "pull metadata",
			options: StateOptions{
				Attention: false, NoGate: true, Mine: false, Search: "", PullRequests: []int{42},
			},
			setup: func(fake *fakeStateGH) {
				fake.meta = func(int) (string, error) {
					return "", &proc.Error{Stderr: multiStderr, ExitCode: 1}
				}
			},
			wantError: "could not read its metadata: " + firstLine,
		},
		{
			name: "older review page",
			options: StateOptions{
				Attention: false, NoGate: true, Mine: false, Search: "", PullRequests: []int{42},
			},
			setup: func(fake *fakeStateGH) {
				fake.meta = func(pr int) (string, error) {
					return unitMetaJSON(pr, func(pull map[string]any) {
						pull["reviews"].(map[string]any)["pageInfo"] = map[string]any{
							"hasPreviousPage": true, "startCursor": "cursor-old",
						}
					}), nil
				}
				fake.olderError = &proc.Error{Stderr: multiStderr, ExitCode: 1}
			},
			wantError: "could not read its older reviews: " + firstLine,
		},
		{
			name: "issue comments",
			options: StateOptions{
				Attention: false, NoGate: true, Mine: false, Search: "", PullRequests: []int{42},
			},
			setup: func(fake *fakeStateGH) {
				fake.comments = func(int) (string, error) {
					return "", &proc.Error{Stderr: multiStderr, ExitCode: 1}
				}
			},
			wantError: "could not read its issue comments: " + firstLine,
		},
		{
			name: "checks",
			options: StateOptions{
				Attention: false, NoGate: true, Mine: false, Search: "", PullRequests: []int{42},
			},
			setup: func(fake *fakeStateGH) {
				fake.checks = func(int, string) (string, error) {
					return "", &proc.Error{Stderr: multiStderr, ExitCode: 1}
				}
			},
			wantError: "could not read its checks: " + firstLine,
		},
		{
			name: "review threads",
			options: StateOptions{
				Attention: false, NoGate: true, Mine: false, Search: "", PullRequests: []int{42},
			},
			setup: func(fake *fakeStateGH) {
				fake.threads = func(int, string) (string, error) {
					return "", &proc.Error{Stderr: multiStderr, ExitCode: 1}
				}
			},
			wantError: "could not read its review threads: " + firstLine,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeStateGH()
			tc.setup(fake)
			code, _, stderr, _, _, _ := runStateForTest(t, fake, tc.options)
			if code != 1 {
				t.Fatalf("status = %d, want 1; stderr: %s", code, stderr)
			}
			if !strings.Contains(stderr, tc.wantError) {
				t.Errorf("stderr = %q, want %q", stderr, tc.wantError)
			}
			if !strings.Contains(stderr, laterLine) {
				t.Errorf("stderr = %q, want the full gh stderr preserved", stderr)
			}
		})
	}
}

func TestMergeStateFor(t *testing.T) {
	t.Parallel()
	ptr := func(value string) *string { return &value }
	cases := []struct {
		name string
		meta graphQLPullRequest
		want string
	}{
		{
			"conflicting overrides merge state",
			graphQLPullRequest{Mergeable: ptr("CONFLICTING"), MergeStateStatus: ptr("CLEAN")},
			"CONFLICTING",
		},
		{
			"merge state status wins",
			graphQLPullRequest{Mergeable: ptr("MERGEABLE"), MergeStateStatus: ptr("BLOCKED")},
			"BLOCKED",
		},
		{"mergeable fallback", graphQLPullRequest{Mergeable: ptr("MERGEABLE"), MergeStateStatus: nil}, "MERGEABLE"},
		{"unknown", graphQLPullRequest{Mergeable: nil, MergeStateStatus: nil}, "UNKNOWN"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := mergeStateFor(tc.meta); got != tc.want {
				t.Errorf("mergeStateFor = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestStateEdgeCases(t *testing.T) {
	t.Run("no pull requests is a usage error", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := State(context.Background(), StateOptions{}, Deps{
			GH:         newFakeStateGH().runner(),
			Git:        nil,
			Clock:      fixedStateClock(),
			Sleeper:    poll.Real{},
			Classifier: nil,
		}, &stdout, &stderr)
		if code != 2 {
			t.Fatalf("status = %d, want 2", code)
		}
	})

	t.Run("temporary directory failure", func(t *testing.T) {
		notDir := filepath.Join(t.TempDir(), "not-dir")
		if err := os.WriteFile(notDir, []byte("file"), 0o600); err != nil {
			t.Fatalf("write TMPDIR blocker: %v", err)
		}
		t.Setenv("TMPDIR", notDir)
		var stdout, stderr bytes.Buffer
		code := State(context.Background(), StateOptions{
			Attention: false, NoGate: true, Mine: false, Search: "", PullRequests: []int{42},
		}, Deps{
			GH:         newFakeStateGH().runner(),
			Git:        nil,
			Clock:      fixedStateClock(),
			Sleeper:    poll.Real{},
			Classifier: nil,
		}, &stdout, &stderr)
		if code != 1 || !strings.Contains(stderr.String(), "could not create a temporary directory") {
			t.Fatalf("status = %d stderr = %q", code, stderr.String())
		}
	})

	t.Run("default gate seam runs the gate", func(t *testing.T) {
		result := evaluateGateCall(context.Background(), GateOptions{PullRequest: 42}, Deps{
			GH: gh.RunnerFunc(func(context.Context, ...string) (string, error) {
				return "", fmt.Errorf("gh unavailable")
			}),
			Git:        nil,
			Clock:      fixedStateClock(),
			Sleeper:    poll.Real{},
			Classifier: nil,
		})
		if result.Exit == 0 {
			t.Fatalf("GateResult = %+v, want failure", result)
		}
	})

	t.Run("snapshot encode failure", func(t *testing.T) {
		previous := marshalStateSnapshot
		marshalStateSnapshot = func(any, string, string) ([]byte, error) {
			return nil, errors.New("encode failed")
		}
		t.Cleanup(func() { marshalStateSnapshot = previous })
		code, _, stderr, _, _, _ := runStateForTest(t, newFakeStateGH(), StateOptions{
			Attention: false, NoGate: true, Mine: false, Search: "", PullRequests: []int{42},
		})
		if code != 1 || !strings.Contains(stderr, "could not encode the snapshot") {
			t.Fatalf("status = %d stderr = %q", code, stderr)
		}
	})

	t.Run("snapshot write failure", func(t *testing.T) {
		previous := writeStateSnapshot
		writeStateSnapshot = func(string, []byte, os.FileMode) error {
			return errors.New("write failed")
		}
		t.Cleanup(func() { writeStateSnapshot = previous })
		code, _, stderr, _, _, _ := runStateForTest(t, newFakeStateGH(), StateOptions{
			Attention: false, NoGate: true, Mine: false, Search: "", PullRequests: []int{42},
		})
		if code != 1 || !strings.Contains(stderr, "could not write the snapshot") {
			t.Fatalf("status = %d stderr = %q", code, stderr)
		}
	})

	t.Run("review body summary fallback", func(t *testing.T) {
		cases := []struct {
			name string
			body *reviewBody
			want string
		}{
			{"nil", nil, "-"},
			{"empty", &reviewBody{}, "body"},
			{"one finding", &reviewBody{Findings: []string{"one"}}, "findings=1"},
			{"two findings", &reviewBody{Findings: []string{"one", "two"}}, "findings=2"},
			{"one premerge", &reviewBody{FailedPreMergeChecks: []string{"Title check"}}, "premerge=Title check"},
			{
				"findings and premerge",
				&reviewBody{
					Findings:             []string{"one"},
					FailedPreMergeChecks: []string{"Title check", "Lint"},
				},
				"findings=1;premerge=Title check,Lint",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if got := stateReviewBodySummary(tc.body); got != tc.want {
					t.Errorf("stateReviewBodySummary = %q, want %q", got, tc.want)
				}
			})
		}
	})

	t.Run("unnamed check is rendered as question mark", func(t *testing.T) {
		fake := newFakeStateGH()
		fake.checks = func(int, string) (string, error) {
			return unitChecksPageJSON([]map[string]any{
				unitCheckNode("CheckRun", "", "COMPLETED", "SUCCESS", "", ""),
			}, false, ""), nil
		}
		code, _, stderr, snapshot, _, _ := runStateForTest(t, fake, StateOptions{
			Attention: false, NoGate: true, Mine: false, Search: "", PullRequests: []int{42},
		})
		if code != 0 {
			t.Fatalf("status = %d, stderr %s", code, stderr)
		}
		if len(snapshot.Pulls[0].Checks) != 1 || snapshot.Pulls[0].Checks[0].Name != "?" {
			t.Fatalf("checks = %+v, want name ?", snapshot.Pulls[0].Checks)
		}
	})
}

func TestStateWritesOwnerOnlySnapshotWithTrailingNewline(t *testing.T) {
	fake := newFakeStateGH()
	var mode os.FileMode
	var written []byte
	previous := writeStateSnapshot
	writeStateSnapshot = func(path string, data []byte, perm os.FileMode) error {
		mode = perm
		written = append([]byte(nil), data...)
		return os.WriteFile(path, data, perm)
	}
	t.Cleanup(func() { writeStateSnapshot = previous })
	code, _, stderr, _, _, _ := runStateForTest(t, fake, StateOptions{
		Attention: false, NoGate: true, Mine: false, Search: "", PullRequests: []int{42},
	})
	if code != 0 {
		t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
	}
	if mode != 0o600 {
		t.Errorf("snapshot mode = %#o, want 0600", mode)
	}
	if len(written) == 0 || written[len(written)-1] != '\n' {
		t.Errorf("snapshot data = %q, want trailing newline", written)
	}
	var snapshot stateSnapshot
	if err := json.Unmarshal(written, &snapshot); err != nil {
		t.Errorf("snapshot data is not JSON: %v", err)
	}
}

func TestStateAppliesDepsDefaults(t *testing.T) {
	tempDir := t.TempDir()
	t.Setenv("TMPDIR", tempDir)
	var stdout, stderr bytes.Buffer
	code := State(
		context.Background(),
		StateOptions{Attention: false, NoGate: true, Mine: false, Search: "", PullRequests: []int{42}},
		Deps{GH: newFakeStateGH().runner()},
		&stdout,
		&stderr,
	)
	if code != 0 {
		t.Fatalf("status = %d, want 0; stderr %s", code, stderr.String())
	}
	snapshotPath := ""
	for line := range strings.SplitSeq(stdout.String(), "\n") {
		if rest, ok := strings.CutPrefix(line, "snapshot: "); ok {
			snapshotPath = rest
			break
		}
	}
	if snapshotPath == "" {
		t.Fatalf("stdout has no snapshot path:\n%s", stdout.String())
	}
	data, err := os.ReadFile(snapshotPath)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	var snapshot stateSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		t.Fatalf("parse snapshot: %v", err)
	}
	if snapshot.GeneratedAt == "" {
		t.Error("generated_at is empty; clock default was not applied")
	}
}

func TestResolveStatePullNumbers(t *testing.T) {
	t.Parallel()
	t.Run("no explicit numbers is usage without discovery", func(t *testing.T) {
		t.Parallel()
		var stderr bytes.Buffer
		numbers, discovering, code := resolveStatePullNumbers(
			context.Background(), Deps{}, StateOptions{}, &stderr,
		)
		if numbers != nil || discovering || code != 2 {
			t.Errorf(
				"resolveStatePullNumbers = %v, %v, %d; want nil, false, 2",
				numbers, discovering, code,
			)
		}
	})
	t.Run("discovery failure keeps discovery mode", func(t *testing.T) {
		t.Parallel()
		fake := newFakeStateGH()
		fake.list = func([]string) (string, error) {
			return "", &proc.Error{Stderr: "HTTP 500", ExitCode: 1}
		}
		var stderr bytes.Buffer
		numbers, discovering, code := resolveStatePullNumbers(
			context.Background(),
			Deps{GH: fake.runner()},
			StateOptions{Mine: true},
			&stderr,
		)
		if numbers != nil || !discovering || code != 1 {
			t.Errorf(
				"resolveStatePullNumbers = %v, %v, %d; want nil, true, 1",
				numbers, discovering, code,
			)
		}
	})
	t.Run("empty discovery keeps discovery mode", func(t *testing.T) {
		t.Parallel()
		fake := newFakeStateGH()
		fake.list = func([]string) (string, error) { return "[]", nil }
		var stderr bytes.Buffer
		numbers, discovering, code := resolveStatePullNumbers(
			context.Background(),
			Deps{GH: fake.runner()},
			StateOptions{Mine: true},
			&stderr,
		)
		if numbers != nil || !discovering || code != 2 {
			t.Errorf(
				"resolveStatePullNumbers = %v, %v, %d; want nil, true, 2",
				numbers, discovering, code,
			)
		}
	})
}

func TestCheckCursorVariables(t *testing.T) {
	t.Parallel()
	if got := checkCursorVariables(""); got != nil {
		t.Errorf("checkCursorVariables(\"\") = %v, want nil", got)
	}
	want := []gh.Variable{{Name: "cursor", Value: "next", Typed: false}}
	if got := checkCursorVariables("next"); !slices.Equal(got, want) {
		t.Errorf("checkCursorVariables(next) = %v, want %v", got, want)
	}
}

func TestBuildStatePullReviewDecision(t *testing.T) {
	t.Parallel()
	ptr := func(value string) *string { return &value }
	cases := []struct {
		name string
		meta graphQLPullRequest
		want string
	}{
		{"nil defaults to NONE", graphQLPullRequest{}, reviewDecisionNone},
		{"approved", graphQLPullRequest{ReviewDecision: ptr("APPROVED")}, "APPROVED"},
		{"changes requested", graphQLPullRequest{ReviewDecision: ptr("CHANGES_REQUESTED")}, "CHANGES_REQUESTED"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := buildStatePull(tc.meta, nil, nil, nil, nil).ReviewDecision; got != tc.want {
				t.Errorf("ReviewDecision = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestUnresolvedThreads(t *testing.T) {
	t.Parallel()
	resolved := stateThread{ID: "PRRT_resolved", IsResolved: true}
	open := stateThread{ID: "PRRT_open", Path: "a.go", Line: 7}
	open.Comments.Nodes = []stateThreadComment{{
		Author: stateActor{Login: "reviewer"},
		Body:   "### Title\n\nDetails.",
	}}
	got := unresolvedThreads([]stateThread{resolved, open})
	if len(got) != 1 || got[0].ID != "PRRT_open" || got[0].Path != "a.go" ||
		got[0].Line != 7 || got[0].Title != "Title" || got[0].Author != "reviewer" {
		t.Fatalf("unresolvedThreads = %+v, want the open thread after a resolved one", got)
	}
	withoutComments := stateThread{ID: "PRRT_empty", Path: "b.go", Line: 2}
	empty := unresolvedThreads([]stateThread{withoutComments})
	if len(empty) != 1 || empty[0].Title != "" || empty[0].Author != "" {
		t.Fatalf("unresolvedThreads without comments = %+v, want empty title and author", empty)
	}
}

func TestFirstLineError(t *testing.T) {
	t.Parallel()
	if got := firstLineError(&proc.Error{Name: "gh", ExitCode: 3}); got != "gh exited with status 3" {
		t.Fatalf("firstLineError = %q, want gh fallback", got)
	}
	if got := firstLineError(errors.New("plain failure\nsecond line")); got != "plain failure" {
		t.Fatalf("firstLineError = %q, want plain failure", got)
	}
}

func TestWriteGHStderr(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"no stderr", errors.New("plain error"), ""},
		{"adds missing newline", &proc.Error{Stderr: "single line"}, "single line\n"},
		{"keeps existing newline", &proc.Error{Stderr: "line\n"}, "line\n"},
		{"preserves full text", &proc.Error{Stderr: "first\nsecond"}, "first\nsecond\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stderr bytes.Buffer
			writeGHStderr(&stderr, tc.err)
			if got := stderr.String(); got != tc.want {
				t.Errorf("writeGHStderr = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestStateCheckSummary(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		checks []stateCheck
		want   string
	}{
		{"no checks", nil, "ok=0/0"},
		{"passing and skipping only", []stateCheck{
			{Name: "lint", Bucket: checkBucketPass},
			{Name: "attest", Bucket: checkBucketSkipping},
		}, "ok=2/2"},
		{"all buckets", []stateCheck{
			{Name: "lint", Bucket: checkBucketPass},
			{Name: "test", Bucket: checkBucketFail},
			{Name: "build", Bucket: checkBucketPending},
			{Name: "mystery", Bucket: checkBucketUnknown},
		}, "ok=1/4 fail=test pending=build unknown=mystery"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := stateCheckSummary(tc.checks); got != tc.want {
				t.Errorf("stateCheckSummary = %q, want %q", got, tc.want)
			}
		})
	}
}
