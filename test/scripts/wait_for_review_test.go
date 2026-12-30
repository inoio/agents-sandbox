package scripts

import (
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

// TestWaitForReview drives `devtool wait-for-review` through a fake gh and the
// real in-process review gate on a real git fixture: the bounded wait for a
// review at one head used by the feedback loop instead of a sleep loop.
func TestWaitForReview(t *testing.T) {
	t.Parallel()

	const head = "1111111111111111111111111111111111111111"
	const moved = "2222222222222222222222222222222222222222"

	t.Run("a pass at the head prints the gate's verdict", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeReviews(delegatedReview(h.head.String()))

		result := h.run("42", h.head.String(), "0")

		assertStatus(t, result, 0)
		if got := strings.TrimSuffix(result.Stdout, "\n"); got !=
			"review-gate: PR #42: pass (review at head from delegated)" {
			t.Errorf("stdout = %q, want the gate's verdict line", got)
		}
	})

	t.Run("a trivial pass exits 0 without a review", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeFiles("docs/configuration/networking.md")
		h.writeReviews()

		result := h.run("42", h.head.String(), "0")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "pass (trivial: no code change)")
	})

	t.Run("a review with unresolved threads returns at the head", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeReviews(newGateReview("coderabbitai[bot]", h.head.String(), reviewSummary))
		h.writeThreads(1)

		result := h.run("42", h.head.String(), "0")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "fail (unresolved-threads)")
		assertContains(t, "stdout", result.Stdout, "1 review thread(s) are unresolved")
	})

	t.Run("a review that needs a hosted source returns at the head", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeFiles("internal/sandbox/network/proxy.go")
		h.writeReviews(delegatedReview(h.head.String()))

		result := h.run("42", h.head.String(), "0")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "fail (hosted-review-required)")
	})

	t.Run("a head that moved ends the wait before the gate runs", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeWaitHead(moved)

		result := h.run("42", head, "60")

		assertStatus(t, result, 3)
		assertContains(t, "stdout", result.Stdout, "the head moved from "+head+" to "+moved)
		assertNotContains(t, "argv", h.argv(), "baseRefOid")
	})

	t.Run("a transient head read failure does not lose the pass", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeReviews(delegatedReview(h.head.String()))
		// Reads: the waiter's pre-gate read, the gate's pass confirmation, then
		// the waiter's three confirmation attempts; reads 3 and 4 fail.
		h.extraEnv = map[string]string{"WAIT_FOR_REVIEW_HEAD_FAIL_READS": "3,4"}

		result := h.run("42", h.head.String(), "60")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "pass (review at head from delegated)")
	})

	t.Run("a warning on a successful head read does not become the head", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeReviews(delegatedReview(h.head.String()))
		h.extraEnv = map[string]string{"WAIT_FOR_REVIEW_HEAD_WARN_ON_SUCCESS": "1"}

		result := h.run("42", h.head.String(), "60")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "pass (review at head from delegated)")
		assertNotContains(t, "stdout", result.Stdout, "token scope")
		assertNotContains(t, "stderr", result.Stderr, "token scope")
	})

	t.Run("a pass whose head cannot be confirmed is not reported", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeReviews(delegatedReview(h.head.String()))
		// Reads 1 and 2 succeed (pre-gate and the gate's own pass check); the
		// waiter's three confirmation attempts all fail.
		h.extraEnv = map[string]string{"WAIT_FOR_REVIEW_HEAD_FAIL_FROM": "3"}

		result := h.run("42", h.head.String(), "0")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "could not be re-read after 3 attempts")
		assertContains(t, "stdout", result.Stdout, "no confirmed review at "+h.head.String())
		if got := strings.TrimSpace(result.Stdout); got ==
			"review-gate: PR #42: pass (review at head from delegated)" {
			t.Errorf("the waiter reported the pass despite the head it could not confirm: %q", got)
		}
	})

	t.Run("a timeout prints the gate's last verdict", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeReviews()

		result := h.run("42", h.head.String(), "0")

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "no confirmed review at "+h.head.String()+" after 0s; last verdict:")
		assertContains(t, "stdout", result.Stdout, "fail (no-review)")
	})

	t.Run("a positive timeout polls and then times out", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeReviews()

		started := time.Now()
		result := h.run("42", h.head.String(), "1")

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "no confirmed review at "+h.head.String()+" after 1s")
		assertContains(t, "stdout", result.Stdout, "fail (no-review)")
		if elapsed := time.Since(started); elapsed > 5*time.Second {
			t.Errorf("the wait took %s, want it ended near its 1s timeout", elapsed)
		}
	})

	t.Run("a timeout with a leading zero still expires", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeReviews()

		result := h.run("42", h.head.String(), "00")

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "after 0s; last verdict:")
	})

	t.Run("a rate-limit notice after the request ends the wait and is printed", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeReviews()
		h.writeComments(
			waitReviewRequest(),
			waitCodeRabbitComment(waitNoticedAfterRequest, waitRateLimitNotice),
		)

		result := h.run("42", h.head.String(), "60")

		assertStatus(t, result, 4)
		assertContains(t, "stdout", result.Stdout, "Review limit reached")
		assertContains(t, "stdout", result.Stdout, "rate limited by coderabbit.ai")
		assertContains(t, "stdout", result.Stdout, "request Greptile or a delegated round instead")
		assertContains(t, "argv", h.argv(), "/issues/42/comments")
	})

	t.Run("a too-many-files skip after the request ends the wait and is printed", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeReviews()
		h.writeComments(
			waitReviewRequest(),
			waitCodeRabbitComment(waitNoticedAfterRequest, waitTooManyFilesNotice),
		)

		result := h.run("42", h.head.String(), "60")

		assertStatus(t, result, 6)
		assertContains(t, "stdout", result.Stdout, "Too many files!")
		assertContains(t, "stdout", result.Stdout, "too many files")
		assertContains(t, "stdout", result.Stdout, "request Greptile or a delegated round instead")
	})

	t.Run("a summary that quotes the notice wording does not end the wait", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeReviews()
		h.writeComments(
			waitReviewRequest(),
			waitCodeRabbitComment(waitNoticedAfterRequest, waitSummaryQuotingTheNotice),
		)

		result := h.run("42", h.head.String(), "0")

		assertStatus(t, result, 1)
		assertNotContains(t, "stdout", result.Stdout, "Review limit reached")
	})

	t.Run("a stale notice before the head does not end the wait", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeReviews()
		h.writeComments(waitCodeRabbitComment(waitBeforeHead, waitRateLimitNotice))

		result := h.run("42", h.head.String(), "0")

		assertStatus(t, result, 1)
		assertNotContains(t, "stdout", result.Stdout, "Review limit reached")
	})

	t.Run("a label request anchors the notice", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeReviews()
		h.writeComments(waitCodeRabbitComment(waitNoticedAfterHead, waitRateLimitNotice))
		h.writeWaitTimeline(map[string]any{
			"event":      "labeled",
			"label":      map[string]any{"name": "review-ready"},
			"created_at": waitLabeledBeforeNotice,
		})

		result := h.run("42", h.head.String(), "60")

		assertStatus(t, result, 4)
		assertContains(t, "stdout", result.Stdout, "Review limit reached")
		assertContains(t, "argv", h.argv(), "/issues/42/timeline")
	})

	t.Run("a gate that cannot read the PR ends the wait after three polls", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeReviews()
		// The waiter's own head read still sees the waited-for head, but the
		// gate's PR view reports a different head, so the bound gate refuses as
		// review-read-failed on every poll.
		h.viewHead = moved
		h.writeView()

		started := time.Now()
		result := h.run("42", h.head.String(), "10")

		assertStatus(t, result, 5)
		assertContains(t, "stdout", result.Stdout, "could not read the PR on 3 consecutive polls")
		assertContains(t, "stdout", result.Stdout, "fail (review-read-failed)")
		if elapsed := time.Since(started); elapsed > 8*time.Second {
			t.Errorf("the wait took %s, want three short polls", elapsed)
		}
	})

	t.Run("a hanging head read is killed at the timeout", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeReviews()
		ticksPath := filepath.Join(t.TempDir(), "head-ticks.txt")
		h.extraEnv = map[string]string{"WAIT_FOR_REVIEW_HEAD_TICKS": ticksPath}
		t.Cleanup(func() { killWaitForReviewFakeChild(t, ticksPath) })

		started := time.Now()
		result := h.run("42", h.head.String(), "1")

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "no confirmed review at "+h.head.String())
		assertWaitForReviewEndedWithin(t, time.Since(started))
		assertNotContains(t, "stdout", result.Stdout, "Terminated")
		assertNotContains(t, "stderr", result.Stderr, "Terminated")
		assertWaitForReviewTicksStopped(t, ticksPath)
	})

	t.Run("a hanging notice read is killed at the timeout", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeReviews()
		ticksPath := filepath.Join(t.TempDir(), "timeline-ticks.txt")
		h.extraEnv = map[string]string{"WAIT_FOR_REVIEW_TIMELINE_TICKS": ticksPath}
		t.Cleanup(func() { killWaitForReviewFakeChild(t, ticksPath) })

		started := time.Now()
		result := h.run("42", h.head.String(), "1")

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "no confirmed review at "+h.head.String())
		assertWaitForReviewEndedWithin(t, time.Since(started))
		assertWaitForReviewTicksStopped(t, ticksPath)
	})

	t.Run("a hanging gate child is killed at the timeout", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeReviews()
		ticksPath := filepath.Join(t.TempDir(), "gate-view-ticks.txt")
		h.extraEnv = map[string]string{"WAIT_FOR_REVIEW_GATE_VIEW_TICKS": ticksPath}
		t.Cleanup(func() { killWaitForReviewFakeChild(t, ticksPath) })

		started := time.Now()
		result := h.run("42", h.head.String(), "1")

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "no confirmed review at "+h.head.String())
		assertWaitForReviewEndedWithin(t, time.Since(started))
		assertNotContains(t, "stdout", result.Stdout, "Terminated")
		assertNotContains(t, "stderr", result.Stderr, "Terminated")
		assertWaitForReviewTicksStopped(t, ticksPath)
	})

	t.Run("the initial commit-time read is inside the budget", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.writeReviews()
		ticksPath := filepath.Join(t.TempDir(), "commit-ticks.txt")
		h.extraEnv = map[string]string{"WAIT_FOR_REVIEW_COMMIT_TICKS": ticksPath}
		t.Cleanup(func() { killWaitForReviewFakeChild(t, ticksPath) })

		started := time.Now()
		result := h.run("42", h.head.String(), "1")

		assertStatus(t, result, 1)
		assertContains(t, "stdout", result.Stdout, "no confirmed review at "+h.head.String())
		assertWaitForReviewEndedWithin(t, time.Since(started))
		assertWaitForReviewTicksStopped(t, ticksPath)
	})

	for _, testCase := range []struct {
		name     string
		signal   syscall.Signal
		expected int
	}{
		{name: "SIGTERM", signal: syscall.SIGTERM, expected: 143},
		{name: "SIGINT", signal: syscall.SIGINT, expected: 130},
	} {
		t.Run("a canceled waiter "+testCase.name+" ends the gate's process tree", func(t *testing.T) {
			t.Parallel()
			h := newWaitForReviewHarness(t)
			h.writeReviews()
			ticksPath := filepath.Join(t.TempDir(), "signal-gate-ticks.txt")
			h.extraEnv = map[string]string{"WAIT_FOR_REVIEW_GATE_VIEW_TICKS": ticksPath}
			t.Cleanup(func() { killWaitForReviewFakeChild(t, ticksPath) })

			cmd, stdoutPath, stderrPath := h.start("42", h.head.String(), "600")
			waitForReviewFirstTick(t, cmd, ticksPath)
			//testenv:allow the case signals the devtool process group it started
			if err := syscall.Kill(-cmd.Process.Pid, testCase.signal); err != nil {
				t.Fatalf("signal the waiter's group: %v", err)
			}
			if got := waitForReviewExitStatus(t, cmd, waitForReviewEndsWithin); got != testCase.expected {
				t.Errorf("waiter exit status = %d, want %d", got, testCase.expected)
			}
			stdout := readText(t, stdoutPath)
			stderr := readText(t, stderrPath)
			assertNotContains(t, "stdout", stdout, "Terminated")
			assertNotContains(t, "stderr", stderr, "Terminated")
			assertWaitForReviewTicksStopped(t, ticksPath)
		})
	}

	t.Run("-h prints usage", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)

		result := h.run("-h")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "Usage:")
		assertContains(t, "stdout", result.Stdout, "Exit status:")
	})

	t.Run("usage errors exit 2", func(t *testing.T) {
		t.Parallel()
		cases := map[string][]string{
			"no arguments":     {},
			"no head":          {"42"},
			"not a number":     {"abc", head},
			"not a full head":  {"42", "abc123"},
			"uppercase head":   {"42", strings.Repeat("A", 40)},
			"too many args":    {"42", head, "60", "extra"},
			"timeout nonsense": {"42", head, "soon"},
		}
		for name, args := range cases {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				h := newWaitForReviewHarness(t)

				result := h.run(args...)

				assertStatus(t, result, 2)
				assertContains(t, "stderr", result.Stderr, "wait-for-review:")
				assertContains(t, "stderr", result.Stderr, "Usage:")
			})
		}
	})

	t.Run("an invalid poll interval is a usage error", func(t *testing.T) {
		t.Parallel()
		h := newWaitForReviewHarness(t)
		h.extraEnv = map[string]string{"WAIT_FOR_REVIEW_POLL_SECONDS": "08"}

		result := h.run("42", head, "3")

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "positive whole number of seconds")
	})
}

// waitForReviewHarness drives the waiter through RunDevtool on the gate's real
// git fixture and fake gh: the runner's head, commit-time, and timeline reads
// plus the in-process gate's own reads come from the same data directory.
type waitForReviewHarness struct {
	*reviewGateHarness
}

func newWaitForReviewHarness(t *testing.T) *waitForReviewHarness {
	t.Helper()
	// Build devtool before a caller starts timing a wait: the one-time build
	// otherwise lands inside a deadline subtest's elapsed measurement.
	_ = devtoolBinary(t)
	h := &waitForReviewHarness{reviewGateHarness: newReviewGateHarness(t)}
	h.writeView()
	h.writeFiles("internal/thing.go")
	h.writeReviews()
	h.writeComments()
	h.writeWaitHead(h.head.String())
	h.writeWaitCommit(waitHeadCommitTime)
	h.writeWaitTimeline()
	return h
}

func (h *waitForReviewHarness) environment() map[string]string {
	env := map[string]string{
		"WAIT_FOR_REVIEW_FAKE_GH":      "1",
		"WAIT_FOR_REVIEW_DIR":          h.dataDir,
		"WAIT_FOR_REVIEW_POLL_SECONDS": "1",
		"PR_REVIEW_GATE_FAKE_GH":       "1",
		"PR_REVIEW_GATE_DIR":           h.dataDir,
		"PR_REVIEW_GATE_FILES_FAIL":    "",
		"PR_REVIEW_GATE_REVIEWS_FAIL":  "",
		"PR_REVIEW_GATE_COMMENTS_FAIL": "",
		"PR_REVIEW_GATE_VIEW_MOVES":    "",
		"PR_REVIEW_STATE_FAKE_GH":      "1",
		"PR_REVIEW_STATE_DIR":          h.dataDir,
		"DEVTOOL_REPO_ROOT":            repositoryRoot(h.t),
		"GH_ARGV":                      h.argvPath,
		"PATH":                         pathWith("", h.binDir, envOption("PATH")),
	}
	maps.Copy(env, h.extraEnv)
	if h.filesFail {
		env["PR_REVIEW_GATE_FILES_FAIL"] = "1"
	}
	if h.reviewsFail {
		env["PR_REVIEW_GATE_REVIEWS_FAIL"] = "1"
	}
	if h.commentsFail {
		env["PR_REVIEW_GATE_COMMENTS_FAIL"] = "1"
	}
	return env
}

func (h *waitForReviewHarness) run(args ...string) ScriptResult {
	h.t.Helper()
	_ = os.Remove(h.argvPath)
	return RunDevtool(
		h.t,
		h.repo.Dir(),
		h.environment(),
		append([]string{"wait-for-review"}, args...)...,
	)
}

func (h *waitForReviewHarness) start(args ...string) (*exec.Cmd, string, string) {
	h.t.Helper()
	_ = os.Remove(h.argvPath)
	root := h.t.TempDir()
	stdoutPath := filepath.Join(root, "waiter-stdout.txt")
	stderrPath := filepath.Join(root, "waiter-stderr.txt")
	stdoutFile, err := os.Create(stdoutPath)
	if err != nil {
		h.t.Fatalf("create the waiter's stdout file: %v", err)
	}
	stderrFile, err := os.Create(stderrPath)
	if err != nil {
		h.t.Fatalf("create the waiter's stderr file: %v", err)
	}
	cmd := exec.Command(
		devtoolBinary(h.t),
		append([]string{"wait-for-review"}, args...)...,
	)
	cmd.Dir = h.repo.Dir()
	cmd.Env = withRaceExitSleepDisabled(
		overlayEnvironment(testutil.GitIsolationEnvironment(os.Environ()), isolatedConfigOverlay(h.environment())),
	) //testenv:allow devtool runs against the same isolated environment as RunDevtool
	cmd.Stdout = stdoutFile
	cmd.Stderr = stderrFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		h.t.Fatalf("start the waiter: %v", err)
	}
	for _, file := range []*os.File{stdoutFile, stderrFile} {
		if err := file.Close(); err != nil {
			h.t.Fatalf("close the waiter's output file: %v", err)
		}
	}
	return cmd, stdoutPath, stderrPath
}

func (h *waitForReviewHarness) argv() string {
	return readText(h.t, h.argvPath)
}

func (h *waitForReviewHarness) writeWaitHead(sha string) {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.dataDir, "head.json"), map[string]any{"headRefOid": sha})
}

func (h *waitForReviewHarness) writeWaitCommit(committedAt string) {
	h.t.Helper()
	writeJSON(h.t, filepath.Join(h.dataDir, "commit.json"), map[string]any{
		"commit": map[string]any{"committer": map[string]any{"date": committedAt}},
	})
}

func (h *waitForReviewHarness) writeWaitTimeline(events ...map[string]any) {
	h.t.Helper()
	if events == nil {
		events = []map[string]any{}
	}
	writeJSON(h.t, filepath.Join(h.dataDir, "timeline.json"), events)
}

const (
	waitHeadCommitTime          = "2026-06-01T00:00:00Z"
	waitBeforeHead              = "2026-05-31T23:59:59Z"
	waitLabeledBeforeNotice     = "2026-06-01T00:00:20Z"
	waitNoticedAfterHead        = "2026-06-01T00:00:30Z"
	waitRequestedAt             = "2026-06-01T00:01:00Z"
	waitNoticedAfterRequest     = "2026-06-01T00:02:00Z"
	waitRateLimitNotice         = "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" + "<!-- This is an auto-generated comment: rate limited by coderabbit.ai -->\n\n" + "> [!WARNING]\n> ## Review limit reached\n>\n" + "> **Next included review available in 7 minutes.**"
	waitTooManyFilesNotice      = "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" + "<!-- This is an auto-generated comment: skip review by coderabbit.ai -->\n\n" + "> [!WARNING]\n> ## Too many files!\n>\n" + "> This pull request has more files than the review limit.\n\n" + "<!-- end of auto-generated comment: skip review by coderabbit.ai -->"
	waitSummaryQuotingTheNotice = "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n\n" + "> [!NOTE]\n> The waiting docs quote \"rate limited by coderabbit.ai\" and\n" + "> \"Review limit reached\" as the notice's wording.\n"
)

func waitReviewRequest() fakeIssueComment {
	return waitHumanComment(waitRequestedAt, "@coderabbitai review")
}

func waitHumanComment(createdAt, body string) fakeIssueComment {
	return fakeIssueComment{
		User:      fakeIssueCommentUser{Login: "maintainer", Type: ""},
		Body:      body,
		UpdatedAt: "",
		CreatedAt: createdAt,
	}
}

func waitCodeRabbitComment(createdAt, body string) fakeIssueComment {
	return fakeIssueComment{
		User:      fakeIssueCommentUser{Login: "coderabbitai[bot]", Type: "Bot"},
		Body:      body,
		UpdatedAt: "",
		CreatedAt: createdAt,
	}
}

// waitForReviewFakeGh serves the waiter's own reads - the exact head read, the
// head commit's time, and the timeline - and the blocking knobs a case uses to
// hold or move the waiter. It activates only under WAIT_FOR_REVIEW_FAKE_GH and
// leaves the gate's PR view and fixture reads to prReviewGateFakeGh and the
// thread query to prReviewStateFakeGh.
func waitForReviewFakeGh(args []string) (handled bool, stdout, stderr string, status int) {
	if envOption("WAIT_FOR_REVIEW_FAKE_GH") == "" || len(args) < 2 {
		return false, "", "", 0
	}
	dir := envOption("WAIT_FOR_REVIEW_DIR")
	joined := strings.Join(args, " ")
	switch {
	case args[0] == "pr" && args[1] == "view" && slices.Contains(args, "headRefOid"):
		return waitForReviewServeHead(args, dir)
	case args[0] == "pr" && args[1] == "view" && strings.Contains(joined, "baseRefOid"):
		if ticks := envOption("WAIT_FOR_REVIEW_GATE_VIEW_TICKS"); ticks != "" {
			waitForReviewBlockUntilKilled(ticks)
			return true, "", "", 1
		}
		return false, "", "", 0
	case args[0] == "api" && strings.Contains(joined, "/commits/"):
		return waitForReviewServeCommit(args, dir)
	case args[0] == "api" && strings.Contains(joined, "/timeline"):
		return waitForReviewServeTimeline(args, dir)
	default:
		return false, "", "", 0
	}
}

func waitForReviewServeHead(args []string, dir string) (bool, string, string, int) {
	if ticks := envOption("WAIT_FOR_REVIEW_HEAD_TICKS"); ticks != "" {
		waitForReviewBlockUntilKilled(ticks)
	}
	readsPath := filepath.Join(dir, "head-reads.txt")
	read := strings.Count(readTextNoTest(readsPath), "read\n") + 1
	if err := appendLine(readsPath, "read"); err != nil {
		return true, "", "fake gh: record head read: " + err.Error() + "\n", 1
	}
	if waitForReviewReadFails("WAIT_FOR_REVIEW_HEAD", read) {
		return true, "", "gh: HTTP 502: Bad Gateway (transient)\n", 1
	}
	handled, stdout, stderr, status := prReviewGateServe(args, filepath.Join(dir, "head.json"))
	if status == 0 && envOption("WAIT_FOR_REVIEW_HEAD_WARN_ON_SUCCESS") != "" {
		stderr = "gh: warning: the token's scope does not include project\n"
	}
	return handled, stdout, stderr, status
}

func waitForReviewServeCommit(args []string, dir string) (bool, string, string, int) {
	if ticks := envOption("WAIT_FOR_REVIEW_COMMIT_TICKS"); ticks != "" {
		waitForReviewBlockUntilKilled(ticks)
	}
	readsPath := filepath.Join(dir, "commit-reads.txt")
	read := strings.Count(readTextNoTest(readsPath), "read\n") + 1
	if err := appendLine(readsPath, "read"); err != nil {
		return true, "", "fake gh: record commit read: " + err.Error() + "\n", 1
	}
	if waitForReviewReadFails("WAIT_FOR_REVIEW_COMMIT", read) {
		return true, "", "gh: HTTP 502: Bad Gateway (transient)\n", 1
	}
	return prReviewGateServe(args, filepath.Join(dir, "commit.json"))
}

func waitForReviewServeTimeline(args []string, dir string) (bool, string, string, int) {
	if ticks := envOption("WAIT_FOR_REVIEW_TIMELINE_TICKS"); ticks != "" {
		waitForReviewBlockUntilKilled(ticks)
	}
	return prReviewGateServeSlurped(args, filepath.Join(dir, "timeline.json"))
}

func waitForReviewBlockUntilKilled(ticksPath string) {
	_ = os.WriteFile(ticksPath+".pid", []byte(strconv.Itoa(os.Getpid())), 0o600)
	for {
		if err := appendLine(ticksPath, "tick"); err != nil {
			return
		}
		time.Sleep(25 * time.Millisecond) //testenv:allow the fake ticks until the waiter kills it
	}
}

// waitForReviewReadFails reports whether the read at read should fail, from the
// knob prefix: <PREFIX>_FAIL_READS lists 1-based read numbers, and <PREFIX>_FAIL_FROM
// fails every read from that number on.
func waitForReviewReadFails(prefix string, read int) bool {
	if from := envOption(prefix + "_FAIL_FROM"); from != "" {
		if boundary, err := strconv.Atoi(from); err == nil && read >= boundary {
			return true
		}
	}
	for field := range strings.SplitSeq(envOption(prefix+"_FAIL_READS"), ",") {
		if number, err := strconv.Atoi(strings.TrimSpace(field)); err == nil && number == read {
			return true
		}
	}
	return false
}

func readTextNoTest(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(data)
}

func killWaitForReviewFakeChild(t *testing.T, ticksPath string) {
	t.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(readTextNoTest(ticksPath + ".pid")))
	if err != nil || pid <= 0 {
		return
	}
	//testenv:allow cleanup ends a fake child the test started
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	//testenv:allow cleanup ends a fake child the test started
	_ = syscall.Kill(pid, syscall.SIGKILL)
}

// waitForReviewEndsWithin bounds a deadline case: its fake child ticks far past
// the wait, so a wait that ends inside this window was ended by its deadline.
const waitForReviewEndsWithin = 6 * time.Second

func assertWaitForReviewEndedWithin(t *testing.T, elapsed time.Duration) {
	t.Helper()
	if elapsed > waitForReviewEndsWithin {
		t.Errorf("the wait took %s, want it ended near its timeout (under %s)", elapsed, waitForReviewEndsWithin)
	}
}

func waitForReviewFirstTick(t *testing.T, cmd *exec.Cmd, ticksPath string) {
	t.Helper()
	giveUp := time.Now().Add(waitForReviewEndsWithin)
	for !strings.Contains(readTextNoTest(ticksPath), "tick\n") {
		if time.Now().After(giveUp) {
			//testenv:allow the case ends the group it started
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			t.Fatal("the fake gh child never started ticking")
		}
		time.Sleep(20 * time.Millisecond) //testenv:allow the tick is the event this case waits for
	}
}

func assertWaitForReviewTicksStopped(t *testing.T, ticksPath string) {
	t.Helper()
	if ticks := strings.Count(readTextNoTest(ticksPath), "tick\n"); ticks == 0 {
		t.Errorf("the fake gh child never ticked")
	}
	time.Sleep(
		300 * time.Millisecond,
	) //testenv:allow a negative observation needs a window for the cleanup to settle
	ticks := strings.Count(readTextNoTest(ticksPath), "tick\n")
	time.Sleep(300 * time.Millisecond) //testenv:allow a negative observation needs a window to see the child tick again
	if later := strings.Count(readTextNoTest(ticksPath), "tick\n"); later != ticks {
		t.Errorf("the fake gh child kept running after the wait returned: %d ticks, then %d", ticks, later)
	}
}

type commandWait struct {
	cmd  *exec.Cmd
	done chan struct{}
	err  error
}

func watchCommand(cmd *exec.Cmd) *commandWait {
	waited := &commandWait{cmd: cmd, done: make(chan struct{})}
	go func() {
		waited.err = cmd.Wait()
		close(waited.done)
	}()
	return waited
}

func (waited *commandWait) wait(t *testing.T, within time.Duration) int {
	t.Helper()
	select {
	case <-waited.done:
		return waitForReviewReportedStatus(t, waited.err)
	case <-time.After(within):
		//testenv:allow the case ends the group it started
		if err := syscall.Kill(-waited.cmd.Process.Pid, syscall.SIGKILL); err != nil {
			_ = waited.cmd.Process.Kill()
		}
		select {
		case <-waited.done:
		case <-time.After(within):
			t.Fatal("the signaled waiter did not exit and could not be reaped")
			return 0
		}
		t.Fatal("the signaled waiter did not exit")
		return 0
	}
}

func waitForReviewExitStatus(t *testing.T, cmd *exec.Cmd, within time.Duration) int {
	t.Helper()
	return watchCommand(cmd).wait(t, within)
}

func waitForReviewReportedStatus(t *testing.T, err error) int {
	t.Helper()
	if err == nil {
		return 0
	}
	exitErr, ok := errors.AsType[*exec.ExitError](err)
	if !ok {
		t.Fatalf("wait for the waiter: %v", err)
	}
	if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return exitErr.ExitCode()
}
