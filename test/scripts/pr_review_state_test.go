package scripts

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestPrReviewState drives scripts/pr-review-state.sh with a fake gh: every
// thread and check answer is written to a file, so a snapshot case cannot come
// from truncated terminal output.
func TestPrReviewState(t *testing.T) {
	t.Parallel()

	t.Run("a PR with many unresolved threads keeps every id in the snapshot", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewStateHarness(t)
		h.writeMeta(42)
		h.writeChecks(42, prReviewStateRequiredChecks()...)
		h.writeThreads(42, prReviewStateThreads(40, 2)...)

		result := h.run("42")

		assertStatus(t, result, 0)
		snapshot := h.readSnapshot(result.Stdout)
		if snapshot.Pulls[0].UnresolvedThreadCount != 40 {
			t.Errorf("unresolved_thread_count = %d, want 40", snapshot.Pulls[0].UnresolvedThreadCount)
		}
		if len(snapshot.Pulls[0].UnresolvedThreads) != 40 {
			t.Fatalf("unresolved_threads has %d entries, want 40", len(snapshot.Pulls[0].UnresolvedThreads))
		}
		for i := 1; i <= 40; i++ {
			want := fmt.Sprintf("PRRT_%d", i)
			if !snapshotHasThread(snapshot.Pulls[0].UnresolvedThreads, want) {
				t.Errorf("snapshot is missing unresolved thread %s", want)
			}
		}
		if snapshot.Pulls[0].UnresolvedThreads[0].Title != "Fix the race" {
			t.Errorf(
				"title = %q, want %q (heading stripped of tags)",
				snapshot.Pulls[0].UnresolvedThreads[0].Title,
				"Fix the race",
			)
		}
		if got := prReviewStateTableCount(t, result.Stdout, "42"); got != "40" {
			t.Errorf("table unresolved count = %q, want 40", got)
		}
	})

	t.Run("required and advisory checks are labelled separately", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewStateHarness(t)
		h.writeMeta(7)
		h.writeChecks(7,
			append(prReviewStateRequiredChecks(),
				prReviewStateCheck{"hermetic", "fail"},
				prReviewStateCheck{"codecov/patch", "pass"},
			)...,
		)
		h.writeThreads(7)

		result := h.run("7")

		assertStatus(t, result, 0)
		snapshot := h.readSnapshot(result.Stdout)
		pull := snapshot.Pulls[0]
		if got := pull.Checks["lint"]; got != "pass" {
			t.Errorf("required checks[lint] = %q, want pass", got)
		}
		if got := pull.Checks["integration (docker build)"]; got != "pass" {
			t.Errorf("required checks[integration (docker build)] = %q, want pass", got)
		}
		if got := pull.AdvisoryChecks["hermetic"]; got != "fail" {
			t.Errorf("advisory checks[hermetic] = %q, want fail", got)
		}
		if _, ok := pull.Checks["hermetic"]; ok {
			t.Error("hermetic is in the required checks; it is advisory on a PR")
		}
		assertContains(t, "table", result.Stdout, "KNOWN_CHECKS")
		assertContains(t, "table", result.Stdout, "ADVISORY_CHECKS")
		assertContains(t, "table", result.Stdout, "hermetic=fail")
	})

	t.Run("resolve mode posts the reply and resolves the thread", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewStateHarness(t)
		h.writeThreadOwner("PRRT_abc", 42, "inoio/agents-sandbox")

		result := h.run("--resolve", "42", "PRRT_abc", "--reply", "Fixed in abc123.")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "resolved")
		assertContains(t, "argv", h.argv(), "PullRequestReviewThread")
		assertContains(t, "argv", h.argv(), "addPullRequestReviewThreadReply")
		assertContains(t, "argv", h.argv(), "resolveReviewThread")
		assertContains(t, "argv", h.argv(), "threadId=PRRT_abc")
		assertContains(t, "argv", h.argv(), "Fixed in abc123.")
	})

	t.Run("the metadata query reads the stack position from stackEntry", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewStateHarness(t)
		h.writeMetaWithStack(42, map[string]any{"number": 1161, "size": 2}, 2)
		h.writeChecks(42, prReviewStateRequiredChecks()...)
		h.writeThreads(42)

		result := h.run("42")

		assertStatus(t, result, 0)
		assertContains(t, "argv", h.argv(), "stack{number size}")
		assertContains(t, "argv", h.argv(), "stackEntry{position}")
		assertNotContains(t, "argv", h.argv(), "repos/{owner}/{repo}/pulls/42")
		stack := h.readSnapshot(result.Stdout).Pulls[0].Stack
		if stack == nil {
			t.Fatal("stack is null, want the metadata stack")
		}
		if stack.Number != 1161 || stack.Size != 2 || stack.Position != 2 {
			t.Errorf("stack = %+v, want number 1161 size 2 position 2", stack)
		}
	})

	t.Run("a PR with more than one review-thread page is complete", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewStateHarness(t)
		h.writeMeta(55)
		h.writeChecks(55, prReviewStateRequiredChecks()...)
		h.writeThreadPageAt(55, "", true, "CURSOR_1", prReviewStateThreadsNamed("PRRT_page1_", 60, 0)...)
		h.writeThreadPageAt(55, "-page-CURSOR_1", false, "", prReviewStateThreadsNamed("PRRT_page2_", 45, 0)...)

		result := h.run("55")

		assertStatus(t, result, 0)
		snapshot := h.readSnapshot(result.Stdout)
		pull := snapshot.Pulls[0]
		if pull.UnresolvedThreadCount != 105 || len(pull.UnresolvedThreads) != 105 {
			t.Fatalf("resolved %d threads, want 105", len(pull.UnresolvedThreads))
		}
		if !snapshotHasThread(pull.UnresolvedThreads, "PRRT_page1_60") {
			t.Error("snapshot is missing the last thread of page 1")
		}
		if !snapshotHasThread(pull.UnresolvedThreads, "PRRT_page2_45") {
			t.Error("snapshot is missing the last thread of page 2")
		}
	})

	t.Run("a truncated review-thread page fails loudly", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewStateHarness(t)
		h.writeMeta(9)
		h.writeChecks(9, prReviewStateRequiredChecks()...)
		h.writeThreadPageAt(9, "", true, "", prReviewStateThreads(1, 0)...)

		result := h.run("9")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "refusing an incomplete snapshot")
		assertNotContains(t, "stdout", result.Stdout, "snapshot:")
	})

	t.Run("an unreadable hasNextPage fails loudly instead of ending pagination", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewStateHarness(t)
		h.writeMeta(17)
		h.writeChecks(17, prReviewStateRequiredChecks()...)
		h.writeRawThreadPage(17, "{not json")

		result := h.run("17")

		// `snapshot_pr` runs in an OR-list, so errexit is off inside it: an
		// empty `has_next` would otherwise read as the last page and aggregate
		// only the pages fetched so far.
		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "could not read whether reviewThreads has another page")
		assertNotContains(t, "stdout", result.Stdout, "snapshot:")
	})

	t.Run("a PR with no check contexts keeps an empty check set", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewStateHarness(t)
		h.writeMeta(21)
		h.writeMissingChecks(21)
		h.writeThreads(21, prReviewStateThreads(2, 0)...)

		result := h.run("21")

		// gh exits 1 with "no checks reported" before emitting JSON; that is an
		// empty set, not a failed read, so the snapshot must survive it.
		assertStatus(t, result, 0)
		pull := h.readSnapshot(result.Stdout).Pulls[0]
		if len(pull.Checks) != len(prReviewStateRequiredChecks()) {
			t.Fatalf("checks = %v, want every required check marked missing", pull.Checks)
		}
		for name, bucket := range pull.Checks {
			if bucket != "missing" {
				t.Errorf("check %q = %q, want missing", name, bucket)
			}
		}
		if pull.UnresolvedThreadCount != 2 {
			t.Errorf(
				"unresolved thread count = %d, want 2 (thread enumeration must continue)",
				pull.UnresolvedThreadCount,
			)
		}
	})

	t.Run("an unreadable check state fails loudly", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewStateHarness(t)
		h.writeMeta(23)
		h.writeChecksError(23, "HTTP 401: Bad credentials (https://api.github.com/graphql)")
		h.writeThreads(23)

		result := h.run("23")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "could not read its checks")
		assertContains(t, "stderr", result.Stderr, "Bad credentials")
		assertNotContains(t, "stdout", result.Stdout, "snapshot:")
	})

	t.Run("a failing thread-page aggregation fails loudly", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewStateHarness(t)
		h.writeMeta(11)
		h.writeChecks(11, prReviewStateRequiredChecks()...)
		h.writeThreads(11, prReviewStateThreads(3, 0)...)
		h.breakAggregation()

		result := h.run("11")

		// The caller runs snapshot_pr as `… || exit 1`, which disables errexit
		// inside it: without an explicit return the failing aggregation leaves an
		// empty file and the PR reads as zero unresolved threads.
		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "could not aggregate")
		assertNotContains(t, "stdout", result.Stdout, "snapshot:")
	})

	t.Run("the check split is labelled as the known gate list, not the ruleset", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewStateHarness(t)
		h.writeMeta(13)
		h.writeChecks(13, prReviewStateRequiredChecks()...)
		h.writeThreads(13)

		result := h.run("13")

		assertStatus(t, result, 0)
		snapshot := h.readSnapshot(result.Stdout)
		source := snapshot.Pulls[0].KnownGateListSource
		assertContains(t, "known_gate_list_source", source, "not authoritative")
		assertContains(t, "known_gate_list_source", source, "gh pr checks")
		assertNotContains(t, "known_gate_list_source", source, "ruleset")
		// The table says so once, on a footer line, so a reader of the compact
		// view cannot take KNOWN_CHECKS for GitHub's required set.
		assertContains(t, "table header", result.Stdout, "KNOWN_CHECKS")
		assertContains(t, "table footer", result.Stdout, "non-authoritative")
		assertContains(t, "table footer", result.Stdout, "gh pr checks <PR> --required")
		assertNotContains(t, "table header", result.Stdout, "REQUIRED_CHECKS")
	})

	t.Run("resolve mode refuses a thread from another pull request", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewStateHarness(t)
		h.writeThreadOwner("PRRT_elsewhere", 999, "inoio/agents-sandbox")

		result := h.run("--resolve", "42", "PRRT_elsewhere", "--reply", "Fixed.")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "not inoio/agents-sandbox#42")
		assertContains(t, "stderr", result.Stderr, "999")
		assertContains(t, "stderr", result.Stderr, "#42")
		assertNotContains(t, "argv", h.argv(), "addPullRequestReviewThreadReply")
		assertNotContains(t, "argv", h.argv(), "resolveReviewThread")
	})

	t.Run("resolve mode refuses a thread from another repository", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewStateHarness(t)
		h.writeThreadOwner("PRRT_foreign", 42, "someone/else")

		result := h.run("--resolve", "42", "PRRT_foreign", "--reply", "Fixed.")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "someone/else")
		assertNotContains(t, "argv", h.argv(), "resolveReviewThread")
	})

	t.Run("resolve mode refuses a thread it cannot read", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewStateHarness(t)

		result := h.run("--resolve", "42", "PRRT_unreadable", "--reply", "Fixed.")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "could not read thread PRRT_unreadable")
		assertNotContains(t, "argv", h.argv(), "addPullRequestReviewThreadReply")
	})
}

// prReviewStateCheck is one row of `gh pr checks --json name,state,bucket`.
type prReviewStateCheck struct {
	Name   string `json:"name"`
	Bucket string `json:"bucket"`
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

// prReviewStateSnapshot mirrors the snapshot fields the tests read.
type prReviewStateSnapshot struct {
	GeneratedAt string `json:"generated_at"`
	Pulls       []struct {
		Number                int                           `json:"number"`
		HeadRefOid            string                        `json:"headRefOid"`
		ReviewDecision        string                        `json:"reviewDecision"`
		KnownGateListSource   string                        `json:"known_gate_list_source"`
		Checks                map[string]string             `json:"checks"`
		AdvisoryChecks        map[string]string             `json:"advisory_checks"`
		UnresolvedThreadCount int                           `json:"unresolved_thread_count"`
		UnresolvedThreads     []prReviewStateThreadSnapshot `json:"unresolved_threads"`
		Stack                 *struct {
			Number   int `json:"number"`
			Size     int `json:"size"`
			Position int `json:"position"`
		} `json:"stack"`
	} `json:"pulls"`
}

// prReviewStateHarness drives the snapshot script with a fake gh whose answers
// come from files under PR_REVIEW_STATE_DIR.
type prReviewStateHarness struct {
	t        *testing.T
	binDir   string
	workDir  string
	dataDir  string
	argvPath string
	shimDir  string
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
	_ = os.Remove(h.argvPath)
	searchPath := h.binDir + string(os.PathListSeparator) + envOption("PATH")
	if h.shimDir != "" {
		searchPath = h.shimDir + string(os.PathListSeparator) + searchPath
	}
	env := map[string]string{
		"PR_REVIEW_STATE_FAKE_GH": "1",
		"PR_REVIEW_STATE_DIR":     h.dataDir,
		"GH_ARGV":                 h.argvPath,
		"PATH":                    searchPath,
	}
	return RunScript(h.t, h.workDir, env, repositoryScript(h.t, "pr-review-state.sh"), args...)
}

func (h *prReviewStateHarness) argv() string {
	return readText(h.t, h.argvPath)
}

// writeMeta writes the GraphQL metadata envelope for PR number.
func (h *prReviewStateHarness) writeMeta(number int) {
	h.t.Helper()
	h.writeMetaWithStack(number, nil, 0)
}

// writeMetaWithStack writes the metadata envelope with a non-null stack and its
// stackEntry position.
func (h *prReviewStateHarness) writeMetaWithStack(number int, stack map[string]any, position int) {
	h.t.Helper()
	pull := map[string]any{
		"number":           number,
		"title":            fmt.Sprintf("PR %d", number),
		"state":            "OPEN",
		"headRefOid":       "abc123def4567890",
		"reviewDecision":   "CHANGES_REQUESTED",
		"mergeable":        "MERGEABLE",
		"mergeStateStatus": "BLOCKED",
		"baseRefName":      "main",
		"headRefName":      "chore/work",
		"isInMergeQueue":   false,
		"mergeQueueEntry":  nil,
	}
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

func (h *prReviewStateHarness) writeChecks(number int, checks ...prReviewStateCheck) {
	h.t.Helper()
	writeJSON(h.t, h.dataFile(fmt.Sprintf("checks-%d.json", number)), checks)
}

func (h *prReviewStateHarness) writeThreads(number int, threads ...prReviewStateThread) {
	h.t.Helper()
	h.writeThreadPage(number, false, threads...)
}

// writeRawThreadPage writes a page the script's jq cannot read, to exercise a
// failed pageInfo read.
func (h *prReviewStateHarness) writeRawThreadPage(number int, content string) {
	h.t.Helper()
	writeDoc(h.t, h.dataFile(fmt.Sprintf("threads-%d.json", number)), content+"\n")
}

// writeMissingChecks records a PR whose head has no check context: gh exits 1
// with "no checks reported" before it emits any JSON.
func (h *prReviewStateHarness) writeMissingChecks(number int) {
	h.t.Helper()
	writeJSON(h.t, h.dataFile(fmt.Sprintf("checks-%d.json", number)), nil)
}

// writeChecksError makes the fake's check read fail with message, as an auth or
// API failure does.
func (h *prReviewStateHarness) writeChecksError(number int, message string) {
	h.t.Helper()
	writeDoc(h.t, h.dataFile(fmt.Sprintf("checks-error-%d.txt", number)), message+"\n")
}

func (h *prReviewStateHarness) writeThreadPage(number int, hasNextPage bool, threads ...prReviewStateThread) {
	h.t.Helper()
	h.writeThreadPageAt(number, "", hasNextPage, "", threads...)
}

// writeThreadPageAt writes one reviewThreads page; suffix selects the page file
// the fake serves for the endCursor. An empty page writes `"nodes": []`, as the
// API answers, so a success case never depends on `jq -s` failing on a nil
// stream and leaving an empty aggregate behind.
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

// breakAggregation makes the snapshot script's review-thread aggregation fail.
// It writes an executable jq wrapper into a shim directory the harness prepends
// to PATH; the wrapper fails only the aggregation's `jq -s <program> <pages…>`
// form and execs the real jq for every other read.
func (h *prReviewStateHarness) breakAggregation() {
	h.t.Helper()
	shimDir := filepath.Join(h.workDir, "jq-aggregation-failure")
	if err := os.MkdirAll(shimDir, 0o750); err != nil {
		h.t.Fatalf("create jq dir: %v", err)
	}
	realJQ, err := exec.LookPath("jq")
	if err != nil {
		h.t.Fatalf("find real jq: %v", err)
	}
	realJQ, err = filepath.Abs(realJQ)
	if err != nil {
		h.t.Fatalf("resolve real jq: %v", err)
	}
	quotedJQ := "'" + strings.ReplaceAll(realJQ, "'", `'\''`) + "'"
	wrapper := "#!/usr/bin/env bash\n" +
		"if [ \"$1\" = -s ] && [ $# -ge 3 ]; then exit 1; fi\n" +
		"exec " + quotedJQ + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(shimDir, "jq"), []byte(wrapper), 0o755); err != nil {
		h.t.Fatalf("write jq wrapper: %v", err)
	}
	h.shimDir = shimDir
}

// writeThreadOwner makes the fake answer the thread-scope query for id, naming
// the pull request and repository it belongs to.
func (h *prReviewStateHarness) writeThreadOwner(id string, number int, repository string) {
	h.t.Helper()
	writeJSON(h.t, h.dataFile("thread-owner-"+id+".json"), map[string]any{
		"data": map[string]any{
			"node": map[string]any{
				"pullRequest": map[string]any{
					"number":     number,
					"repository": map[string]any{"nameWithOwner": repository},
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

// prReviewStateRequiredChecks returns passing rows for the ruleset's required
// checks.
func prReviewStateRequiredChecks() []prReviewStateCheck {
	return []prReviewStateCheck{
		{"lint", "pass"},
		{"test", "pass"},
		{"race", "pass"},
		{"deadcode", "pass"},
		{"changelog", "pass"},
		{"integration (docker build)", "pass"},
	}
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

// prReviewStateTableCount returns the unresolved count field of number's table
// row.
func prReviewStateTableCount(t *testing.T, stdout, number string) string {
	t.Helper()
	for line := range strings.SplitSeq(stdout, "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) < 8 || fields[0] != number {
			continue
		}
		return fields[6]
	}
	t.Fatalf("no table row for PR %s:\n%s", number, stdout)
	return ""
}

// prReviewStateFakeGh serves the snapshot script and its resolve mutations. It
// activates only under PR_REVIEW_STATE_FAKE_GH so the other harnesses keep the
// shared fake's behaviour.
func prReviewStateFakeGh(args []string) (handled bool, stdout, stderr string, status int) {
	if envOption("PR_REVIEW_STATE_FAKE_GH") == "" || len(args) < 2 {
		return false, "", "", 0
	}
	joined := strings.Join(args, " ")
	switch {
	case strings.Contains(joined, "addPullRequestReviewThreadReply"):
		return true, `{"data":{"addPullRequestReviewThreadReply":{"comment":{"id":"C_reply","url":"https://example.test/comment"}}}}`, "", 0
	case strings.Contains(joined, "resolveReviewThread"):
		return true, `{"data":{"resolveReviewThread":{"thread":{"id":"PRRT_abc","isResolved":true}}}}`, "", 0
	case args[0] == "api" && args[1] == "graphql" && strings.Contains(joined, "node(id:"):
		return prReviewStateServe("thread-owner-" + prReviewStateGraphQLVariable(args, "id") + ".json")
	case args[0] == "repo" && len(args) > 1 && args[1] == "view":
		return true, prReviewStateRepoName() + "\n", "", 0
	case args[0] == "api" && args[1] == "graphql":
		number := prReviewStateGraphQLVariable(args, "n")
		if strings.Contains(joined, "reviewThreads") {
			name := "threads-" + number
			if cursor := prReviewStateGraphQLVariable(args, "cursor"); cursor != "" {
				name += "-page-" + cursor
			}
			return prReviewStateServe(name + ".json")
		}
		return prReviewStateServe("meta-" + number + ".json")
	case args[0] == "pr" && args[1] == "checks":
		number := prReviewStateFirstNumber(args)
		if message, err := os.ReadFile(
			filepath.Join(envOption("PR_REVIEW_STATE_DIR"), "checks-error-"+number+".txt"),
		); err == nil {
			return true, "", string(message), 1
		}
		data, err := os.ReadFile(filepath.Join(envOption("PR_REVIEW_STATE_DIR"), "checks-"+number+".json"))
		if err != nil {
			return true, "", "fake gh: read checks-" + number + ".json: " + err.Error() + "\n", 1
		}
		// gh exits 1 with this message before emitting JSON when the head has no
		// check context.
		if string(data) == "null\n" {
			return true, "", "no checks reported on the '" + number + "' branch\n", 1
		}
		return true, string(data), "", 0
	}
	return true, "", "fake gh: unexpected call: " + joined + "\n", 1
}

// prReviewStateRepoName is the repository the fake `gh repo view` reports.
func prReviewStateRepoName() string {
	return "inoio/agents-sandbox"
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

// prReviewStateFirstNumber returns the first numeric argument.
func prReviewStateFirstNumber(args []string) string {
	for _, arg := range args {
		if number, err := strconv.Atoi(arg); err == nil {
			return strconv.Itoa(number)
		}
	}
	return ""
}
