package scripts

import (
	"encoding/json"
	"fmt"
	"os"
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
		assertContains(t, "table", result.Stdout, "REQUIRED_CHECKS")
		assertContains(t, "table", result.Stdout, "ADVISORY_CHECKS")
		assertContains(t, "table", result.Stdout, "hermetic=fail")
	})

	t.Run("resolve mode posts the reply and resolves the thread", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewStateHarness(t)

		result := h.run("--resolve", "42", "PRRT_abc", "--reply", "Fixed in abc123.")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "resolved")
		assertContains(t, "argv", h.argv(), "addPullRequestReviewThreadReply")
		assertContains(t, "argv", h.argv(), "resolveReviewThread")
		assertContains(t, "argv", h.argv(), "threadId=PRRT_abc")
		assertContains(t, "argv", h.argv(), "Fixed in abc123.")
	})

	t.Run("the metadata query leaves stack position to the REST PR", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewStateHarness(t)
		h.writeMeta(42)
		h.writeRest(42, map[string]any{"number": 1161, "size": 2, "position": 2})
		h.writeChecks(42, prReviewStateRequiredChecks()...)
		h.writeThreads(42)

		result := h.run("42")

		assertStatus(t, result, 0)
		assertNotContains(t, "argv", h.argv(), "stack{")
		assertContains(t, "argv", h.argv(), "repos/{owner}/{repo}/pulls/42")
		stack := h.readSnapshot(result.Stdout).Pulls[0].Stack
		if stack == nil {
			t.Fatal("stack is null, want the REST stack")
		}
		if stack.Number != 1161 || stack.Size != 2 || stack.Position != 2 {
			t.Errorf("stack = %+v, want number 1161 size 2 position 2", stack)
		}
	})

	t.Run("a truncated review-thread page fails loudly", func(t *testing.T) {
		t.Parallel()
		h := newPrReviewStateHarness(t)
		h.writeMeta(9)
		h.writeChecks(9, prReviewStateRequiredChecks()...)
		h.writeThreadPage(9, true, prReviewStateThreads(1, 0)...)

		result := h.run("9")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "refusing a truncated snapshot")
		assertNotContains(t, "stdout", result.Stdout, "snapshot:")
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
	env := map[string]string{
		"PR_REVIEW_STATE_FAKE_GH": "1",
		"PR_REVIEW_STATE_DIR":     h.dataDir,
		"GH_ARGV":                 h.argvPath,
		"PATH":                    h.binDir + string(os.PathListSeparator) + envOption("PATH"),
	}
	return RunScript(h.t, h.workDir, env, repositoryScript(h.t, "pr-review-state.sh"), args...)
}

func (h *prReviewStateHarness) argv() string {
	return readText(h.t, h.argvPath)
}

// writeMeta writes the GraphQL metadata envelope for PR number.
func (h *prReviewStateHarness) writeMeta(number int) {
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
		"stack":            nil,
	}
	writeJSON(h.t, h.dataFile(fmt.Sprintf("meta-%d.json", number)), map[string]any{
		"data": map[string]any{
			"repository": map[string]any{"pullRequest": pull},
		},
	})
	h.writeRest(number, nil)
}

// writeRest writes the REST PR's stack object for number.
func (h *prReviewStateHarness) writeRest(number int, stack any) {
	h.t.Helper()
	writeJSON(h.t, h.dataFile(fmt.Sprintf("rest-%d.json", number)), map[string]any{"stack": stack})
}

func (h *prReviewStateHarness) writeChecks(number int, checks ...prReviewStateCheck) {
	h.t.Helper()
	writeJSON(h.t, h.dataFile(fmt.Sprintf("checks-%d.json", number)), checks)
}

func (h *prReviewStateHarness) writeThreads(number int, threads ...prReviewStateThread) {
	h.t.Helper()
	h.writeThreadPage(number, false, threads...)
}

func (h *prReviewStateHarness) writeThreadPage(number int, hasNextPage bool, threads ...prReviewStateThread) {
	h.t.Helper()
	writeJSON(h.t, h.dataFile(fmt.Sprintf("threads-%d.json", number)), map[string]any{
		"data": map[string]any{
			"repository": map[string]any{
				"pullRequest": map[string]any{
					"reviewThreads": map[string]any{
						"pageInfo": map[string]any{"hasNextPage": hasNextPage, "endCursor": ""},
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
	threads := make([]prReviewStateThread, 0, unresolved+resolved)
	for i := 1; i <= unresolved; i++ {
		thread := prReviewStateThread{
			ID:   fmt.Sprintf("PRRT_%d", i),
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
			ID:         fmt.Sprintf("PRRT_resolved_%d", i),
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
	case args[0] == "api" && args[1] == "graphql":
		name := "meta-"
		if strings.Contains(joined, "reviewThreads") {
			name = "threads-"
		}
		return prReviewStateServe(name + prReviewStateGraphQLNumber(args) + ".json")
	case args[0] == "api" && strings.Contains(joined, "/pulls/"):
		return prReviewStateServe("rest-" + prReviewStatePathNumber(joined) + ".json")
	case args[0] == "pr" && args[1] == "checks":
		return prReviewStateServe("checks-" + prReviewStateFirstNumber(args) + ".json")
	}
	return true, "", "fake gh: unexpected call: " + joined + "\n", 1
}

func prReviewStateServe(name string) (bool, string, string, int) {
	data, err := os.ReadFile(filepath.Join(envOption("PR_REVIEW_STATE_DIR"), name))
	if err != nil {
		return true, "", "fake gh: read " + name + ": " + err.Error() + "\n", 1
	}
	return true, string(data), "", 0
}

// prReviewStateGraphQLNumber returns the `n` variable a GraphQL call passes.
func prReviewStateGraphQLNumber(args []string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-F" || args[i] == "-f" {
			if value, ok := strings.CutPrefix(args[i+1], "n="); ok {
				return value
			}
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

// prReviewStatePathNumber returns the PR number in a .../pulls/<n> path.
func prReviewStatePathNumber(joined string) string {
	_, rest, ok := strings.Cut(joined, "/pulls/")
	if !ok {
		return ""
	}
	number, _, _ := strings.Cut(rest, " ")
	number, _, _ = strings.Cut(number, "?")
	if _, err := strconv.Atoi(number); err != nil {
		return ""
	}
	return number
}
