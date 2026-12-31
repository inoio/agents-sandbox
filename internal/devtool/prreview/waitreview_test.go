package prreview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/poll"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

const (
	waitTestHead           = "1111111111111111111111111111111111111111"
	waitTestMoved          = "2222222222222222222222222222222222222222"
	waitHeadCommitTime     = "2026-06-01T00:00:00Z"
	waitBeforeHead         = "2026-05-31T23:59:59Z"
	waitLabeledBefore      = "2026-06-01T00:00:20Z"
	waitNoticedAfterHead   = "2026-06-01T00:00:30Z"
	waitRequestedAt        = "2026-06-01T00:01:00Z"
	waitNoticedAfterReq    = "2026-06-01T00:02:00Z"
	waitRateLimitNotice    = "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" + "<!-- This is an auto-generated comment: rate limited by coderabbit.ai -->\n\n" + "> [!WARNING]\n> ## Review limit reached\n>\n" + "> **Next included review available in 7 minutes.**"
	waitTooManyFilesNotice = "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" + "<!-- This is an auto-generated comment: skip review by coderabbit.ai -->\n\n" + "> [!WARNING]\n> ## Too many files!\n>\n" + "> This pull request has more files than the review limit.\n\n" + "<!-- end of auto-generated comment: skip review by coderabbit.ai -->"
	waitSummaryQuoting     = "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n\n" + "> [!NOTE]\n> The waiting docs quote \"rate limited by coderabbit.ai\" and\n" + "> \"Review limit reached\" as the notice's wording.\n"
	waitFencedNotice       = "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n\n" + "```\n> ## Review limit reached\n> ## Too many files!\n```\n"
	waitProseRateLimit     = "They also document token sources for launcher and prebuild lookups, with anonymous rate limits when no token is available."
)

type waitFakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newWaitFakeClock() *waitFakeClock {
	return &waitFakeClock{mu: sync.Mutex{}, now: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)}
}

func (c *waitFakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *waitFakeClock) advance(delay time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(delay)
}

type waitFakeSleeper struct {
	clock  *waitFakeClock
	mu     sync.Mutex
	delays []time.Duration
	err    error
}

func (s *waitFakeSleeper) Sleep(ctx context.Context, delay time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	s.delays = append(s.delays, delay)
	err := s.err
	s.mu.Unlock()
	if err != nil {
		return err
	}
	s.clock.advance(delay)
	return nil
}

func (s *waitFakeSleeper) recordedDelays() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Duration(nil), s.delays...)
}

type waitReply struct {
	body  string
	err   error
	block bool
}

func waitBody(body string) waitReply {
	return waitReply{body: body, err: nil, block: false}
}

func waitError(message string) waitReply {
	return waitReply{
		body:  "",
		err:   &proc.Error{Stderr: message, ExitCode: 1},
		block: false,
	}
}

type waitFakeGH struct {
	mu              sync.Mutex
	headReplies     []waitReply
	commitReplies   []waitReply
	commentReplies  []waitReply
	timelineReplies []waitReply
	counts          map[string]int
	calls           []string
}

func newWaitFakeGH(t *testing.T) *waitFakeGH {
	t.Helper()
	fake := &waitFakeGH{
		mu:              sync.Mutex{},
		headReplies:     nil,
		commitReplies:   nil,
		commentReplies:  nil,
		timelineReplies: nil,
		counts:          map[string]int{},
		calls:           nil,
	}
	fake.setHeadReplies(waitBody(`{"headRefOid":"` + waitTestHead + `"}`))
	fake.setCommitReplies(waitCommitBody(waitHeadCommitTime))
	fake.setCommentReplies(waitCommentsBody(t))
	fake.setTimelineReplies(waitTimelineBody(t))
	return fake
}

func waitCommitBody(date string) waitReply {
	return waitBody(`{"commit":{"committer":{"date":"` + date + `"}}}`)
}

func waitCommentsBody(t *testing.T, comments ...gh.IssueComment) waitReply {
	t.Helper()
	payload, err := json.Marshal([][]gh.IssueComment{comments})
	if err != nil {
		t.Fatalf("marshal comments: %v", err)
	}
	return waitBody(string(payload))
}

func waitTimelineBody(t *testing.T, events ...gh.IssueEvent) waitReply {
	t.Helper()
	payload, err := json.Marshal([][]gh.IssueEvent{events})
	if err != nil {
		t.Fatalf("marshal timeline: %v", err)
	}
	return waitBody(string(payload))
}

func (f *waitFakeGH) setHeadReplies(replies ...waitReply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.headReplies = replies
}

func (f *waitFakeGH) setCommitReplies(replies ...waitReply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commitReplies = replies
}

func (f *waitFakeGH) setCommentReplies(replies ...waitReply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commentReplies = replies
}

func (f *waitFakeGH) setTimelineReplies(replies ...waitReply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.timelineReplies = replies
}

func (f *waitFakeGH) count(kind string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts[kind]
}

func (f *waitFakeGH) Run(ctx context.Context, args ...string) (string, error) {
	joined := strings.Join(args, " ")
	f.mu.Lock()
	f.calls = append(f.calls, joined)
	kind := waitFakeGHRequestKind(args)
	if kind == "" {
		f.mu.Unlock()
		return "", errors.New("fake gh: unexpected call: " + joined)
	}
	f.counts[kind]++
	call := f.counts[kind]
	replies := f.repliesFor(kind)
	f.mu.Unlock()
	if len(replies) == 0 {
		return "", errors.New("fake gh: no replies for " + kind)
	}
	reply := replies[min(call-1, len(replies)-1)]
	if reply.block {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return reply.body, reply.err
}

func waitFakeGHRequestKind(args []string) string {
	if len(args) < 2 {
		return ""
	}
	switch {
	case args[0] == "pr" && args[1] == "view":
		return "head"
	case args[0] == "api" && strings.Contains(args[1], "/commits/"):
		return "commit"
	case args[0] == "api" && strings.Contains(args[1], "/issues/") &&
		strings.HasSuffix(args[1], "/comments"):
		return "comments"
	case args[0] == "api" && strings.HasSuffix(args[1], "/timeline"):
		return "timeline"
	default:
		return ""
	}
}

func (f *waitFakeGH) repliesFor(kind string) []waitReply {
	switch kind {
	case "head":
		return f.headReplies
	case "commit":
		return f.commitReplies
	case "comments":
		return f.commentReplies
	case "timeline":
		return f.timelineReplies
	default:
		return nil
	}
}

type waitGateReply struct {
	status int
	stdout string
	stderr string
}

type waitGateCall struct {
	options GateOptions
}

type waitFakeGate struct {
	calls   []waitGateCall
	replies []waitGateReply
	handler func(ctx context.Context, options GateOptions, call int, stdout, stderr io.Writer) int
}

func newWaitFakeGate(replies ...waitGateReply) *waitFakeGate {
	return &waitFakeGate{calls: nil, replies: replies, handler: nil}
}

func (g *waitFakeGate) evaluate(
	ctx context.Context,
	options GateOptions,
	_ Deps,
	stdout, stderr io.Writer,
) int {
	call := len(g.calls) + 1
	g.calls = append(g.calls, waitGateCall{options: options})
	if g.handler != nil {
		return g.handler(ctx, options, call, stdout, stderr)
	}
	if len(g.replies) == 0 {
		return 1
	}
	reply := g.replies[min(call-1, len(g.replies)-1)]
	if reply.stdout != "" {
		_, _ = io.WriteString(stdout, reply.stdout)
	}
	if reply.stderr != "" {
		_, _ = io.WriteString(stderr, reply.stderr)
	}
	return reply.status
}

func waitFailReply(clause string) waitGateReply {
	return waitGateReply{
		status: 1,
		stdout: "review-gate: PR #42: fail (" + clause + ")\n" +
			"review-gate: PR #42: next: request a review\n",
		stderr: "",
	}
}

func waitPassReply() waitGateReply {
	return waitGateReply{
		status: 0,
		stdout: "review-gate: PR #42: pass (review at head from delegated)\n",
		stderr: "",
	}
}

type waitHarness struct {
	t       *testing.T
	clock   *waitFakeClock
	sleeper *waitFakeSleeper
	gh      *waitFakeGH
	gate    *waitFakeGate
	options WaitOptions
}

func newWaitHarness(t *testing.T, replies ...waitGateReply) *waitHarness {
	t.Helper()
	clock := newWaitFakeClock()
	return &waitHarness{
		t:       t,
		clock:   clock,
		sleeper: &waitFakeSleeper{clock: clock, mu: sync.Mutex{}, delays: nil, err: nil},
		gh:      newWaitFakeGH(t),
		gate:    newWaitFakeGate(replies...),
		options: WaitOptions{
			PullRequest: 42,
			HeadSHA:     waitTestHead,
			Timeout:     0,
			Interval:    time.Second,
		},
	}
}

func (h *waitHarness) run() (int, string, string) {
	h.t.Helper()
	var stdout, stderr bytes.Buffer
	status := WaitReview(
		context.Background(),
		h.options,
		h.gate.evaluate,
		Deps{
			GH:         h.gh,
			Git:        nil,
			Clock:      h.clock,
			Sleeper:    h.sleeper,
			Classifier: nil,
		},
		&stdout,
		&stderr,
	)
	return status, stdout.String(), stderr.String()
}

func waitCodeRabbitComment(createdAt, body string) gh.IssueComment {
	var comment gh.IssueComment
	comment.User.Login = waitCodeRabbitLogin
	comment.Body = body
	comment.CreatedAt = createdAt
	return comment
}

func waitHumanComment(createdAt, body string) gh.IssueComment {
	var comment gh.IssueComment
	comment.User.Login = "maintainer"
	comment.Body = body
	comment.CreatedAt = createdAt
	return comment
}

func waitEditedComment(createdAt, updatedAt, body string) gh.IssueComment {
	comment := waitCodeRabbitComment(createdAt, body)
	comment.UpdatedAt = updatedAt
	return comment
}

func waitLabelEvent(createdAt string) gh.IssueEvent {
	return mustIssueEvent("labeled", "review-ready", createdAt)
}

func mustIssueEvent(eventName, label, createdAt string) gh.IssueEvent {
	var event gh.IssueEvent
	event.Event = eventName
	event.Label = gh.Label{Name: label}
	event.CreatedAt = createdAt
	return event
}

func TestWaitReviewPasses(t *testing.T) {
	t.Run("passes on the first poll and replays the captured gate output", func(t *testing.T) {
		h := newWaitHarness(t, waitGateReply{
			status: 0,
			stdout: "review-gate: PR #42: pass (review at head from delegated)\n",
			stderr: "gate warning\n",
		})

		status, stdout, stderr := h.run()

		if status != 0 {
			t.Fatalf("status = %d, want 0; stdout: %s stderr: %s", status, stdout, stderr)
		}
		want := "review-gate: PR #42: pass (review at head from delegated)\ngate warning\n"
		if stdout != want {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
		if stderr != "" {
			t.Errorf("stderr = %q, want empty", stderr)
		}
		if got := h.gate.calls[0].options; got.PullRequest != 42 || got.ExpectedHead != waitTestHead {
			t.Errorf("gate options = %+v, want PR 42 bound to %s", got, waitTestHead)
		}
		if got := len(h.sleeper.recordedDelays()); got != 0 {
			t.Errorf("sleeps = %d, want 0", got)
		}
	})

	t.Run("polls until the gate passes", func(t *testing.T) {
		h := newWaitHarness(t, waitFailReply("no-review"), waitPassReply())
		h.options.Timeout = 10 * time.Second

		status, stdout, _ := h.run()

		if status != 0 {
			t.Fatalf("status = %d, want 0", status)
		}
		if !strings.Contains(stdout, "pass (review at head from delegated)") {
			t.Errorf("stdout = %q, want the pass verdict", stdout)
		}
		if got := len(h.gate.calls); got != 2 {
			t.Errorf("gate calls = %d, want 2", got)
		}
		delays := h.sleeper.recordedDelays()
		if len(delays) != 1 || delays[0] != time.Second {
			t.Errorf("sleeps = %v, want [1s]", delays)
		}
	})

	for _, clause := range []string{"unresolved-threads", "hosted-review-required"} {
		t.Run("a review clause reachable after a review returns at the head: "+clause, func(t *testing.T) {
			h := newWaitHarness(t, waitFailReply(clause))

			status, stdout, _ := h.run()

			if status != 0 {
				t.Fatalf("status = %d, want 0", status)
			}
			if !strings.Contains(stdout, "fail ("+clause+")") {
				t.Errorf("stdout = %q, want the clause verdict", stdout)
			}
			if got := len(h.gate.calls); got != 1 {
				t.Errorf("gate calls = %d, want 1", got)
			}
		})
	}

	t.Run("heads bind the gate to the waited-for commit", func(t *testing.T) {
		h := newWaitHarness(t, waitPassReply())

		status, _, _ := h.run()

		if status != 0 {
			t.Fatalf("status = %d, want 0", status)
		}
		if got := h.gate.calls[0].options.ExpectedHead; got != waitTestHead {
			t.Errorf("expected head = %q, want %q", got, waitTestHead)
		}
	})
}

func TestWaitReviewHeadMobility(t *testing.T) {
	t.Run("a head that moved ends the wait before the gate runs", func(t *testing.T) {
		h := newWaitHarness(t, waitPassReply())
		h.gh.setHeadReplies(waitBody(`{"headRefOid":"` + waitTestMoved + `"}`))

		status, stdout, _ := h.run()

		if status != 3 {
			t.Fatalf("status = %d, want 3", status)
		}
		want := "wait-for-review: PR #42: the head moved from " + waitTestHead + " to " +
			waitTestMoved + "; a review of the old head is void, so wait on the new one\n"
		if stdout != want {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
		if got := len(h.gate.calls); got != 0 {
			t.Errorf("gate calls = %d, want 0", got)
		}
	})

	t.Run("a review whose head moved before confirmation is refused", func(t *testing.T) {
		h := newWaitHarness(t, waitFailReply("unresolved-threads"))
		h.gh.setHeadReplies(
			waitBody(`{"headRefOid":"`+waitTestHead+`"}`),
			waitBody(`{"headRefOid":"`+waitTestMoved+`"}`),
		)

		status, stdout, _ := h.run()

		if status != 3 {
			t.Fatalf("status = %d, want 3", status)
		}
		if !strings.Contains(stdout, "the head moved from "+waitTestHead+" to "+waitTestMoved) {
			t.Errorf("stdout = %q, want the head-moved message", stdout)
		}
	})

	t.Run("a pass whose head moves during the gate is refused", func(t *testing.T) {
		h := newWaitHarness(t, waitPassReply())
		h.gh.setHeadReplies(
			waitBody(`{"headRefOid":"`+waitTestHead+`"}`),
			waitBody(`{"headRefOid":"`+waitTestMoved+`"}`),
		)

		status, stdout, _ := h.run()

		if status != 3 {
			t.Fatalf("status = %d, want 3", status)
		}
		if !strings.Contains(stdout, "the head moved") {
			t.Errorf("stdout = %q, want the head-moved message", stdout)
		}
	})

	t.Run("a transient head read failure does not count as a moved head", func(t *testing.T) {
		h := newWaitHarness(t, waitPassReply())
		h.gh.setHeadReplies(
			waitError("HTTP 502\n"),
			waitBody(`{"headRefOid":"`+waitTestHead+`"}`),
		)

		status, stdout, stderr := h.run()

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr)
		}
		if !strings.Contains(stdout, "pass (review at head from delegated)") {
			t.Errorf("stdout = %q, want the pass verdict", stdout)
		}
	})

	t.Run("a transient confirmation failure retries and reports the pass", func(t *testing.T) {
		h := newWaitHarness(t, waitPassReply())
		h.gh.setHeadReplies(
			waitBody(`{"headRefOid":"`+waitTestHead+`"}`),
			waitError("HTTP 502\n"),
			waitError("HTTP 502\n"),
			waitBody(`{"headRefOid":"`+waitTestHead+`"}`),
		)

		status, stdout, stderr := h.run()

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr)
		}
		if !strings.Contains(stdout, "pass (review at head from delegated)") {
			t.Errorf("stdout = %q, want the pass verdict", stdout)
		}
		if got := h.gh.count("head"); got != 4 {
			t.Errorf("head reads = %d, want 4", got)
		}
	})

	t.Run("a pass whose head cannot be confirmed is not reported", func(t *testing.T) {
		h := newWaitHarness(t, waitPassReply())
		h.gh.setHeadReplies(
			waitBody(`{"headRefOid":"`+waitTestHead+`"}`),
			waitError("HTTP 502\n"),
		)

		status, stdout, stderr := h.run()

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(stderr, "could not be re-read after 3 attempts") {
			t.Errorf("stderr = %q, want the unconfirmed diagnostic", stderr)
		}
		if strings.TrimSpace(stdout) == "review-gate: PR #42: pass (review at head from delegated)" {
			t.Errorf("the waiter reported the pass despite the unconfirmed head: %q", stdout)
		}
		if !strings.Contains(stdout, "no confirmed review at "+waitTestHead+" after 0s") {
			t.Errorf("stdout = %q, want the timeout verdict", stdout)
		}
	})
}

func TestWaitReviewReadFailures(t *testing.T) {
	t.Run("a gate usage error ends the wait with exit 5", func(t *testing.T) {
		h := newWaitHarness(t, waitGateReply{
			status: 2,
			stdout: "review-gate: expected one PR number\n",
			stderr: "",
		})

		status, stdout, _ := h.run()

		if status != 5 {
			t.Fatalf("status = %d, want 5", status)
		}
		want := "wait-for-review: PR #42: the gate exited 2 (a usage error); waiting cannot fix it:\n" +
			"review-gate: expected one PR number\n"
		if stdout != want {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
		if got := len(h.gate.calls); got != 1 {
			t.Errorf("gate calls = %d, want 1", got)
		}
	})

	t.Run("three consecutive read failures end the wait", func(t *testing.T) {
		h := newWaitHarness(t, waitFailReply("review-read-failed"))
		h.options.Timeout = 60 * time.Second

		status, stdout, _ := h.run()

		if status != 5 {
			t.Fatalf("status = %d, want 5", status)
		}
		if !strings.Contains(stdout, "could not read the PR on 3 consecutive polls") {
			t.Errorf("stdout = %q, want the consecutive-polls message", stdout)
		}
		if got := len(h.gate.calls); got != 3 {
			t.Errorf("gate calls = %d, want 3", got)
		}
	})

	t.Run("an expired gate child reports timeout instead of exit 5", func(t *testing.T) {
		h := newWaitHarness(t, waitFailReply("review-read-failed"))
		h.options.Timeout = 3 * time.Second
		h.options.Interval = time.Second
		h.gate.handler = func(
			ctx context.Context,
			_ GateOptions,
			call int,
			stdout, _ io.Writer,
		) int {
			if call < 3 {
				_, _ = io.WriteString(
					stdout,
					"review-gate: PR #42: fail (review-read-failed)\n"+
						"review-gate: PR #42: next: request a review\n",
				)
				return 1
			}
			<-ctx.Done()
			_, _ = io.WriteString(stdout, "review-gate: PR #42: fail (review-read-failed)\n")
			return 1
		}
		status, stdout, _ := h.run()
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(stdout, "no confirmed review at "+waitTestHead+" after 3s") {
			t.Errorf("stdout = %q, want timeout verdict", stdout)
		}
		if strings.Contains(stdout, "waiting cannot fix it") {
			t.Errorf("stdout = %q, want timeout rather than exit 5 message", stdout)
		}
		if got := len(h.gate.calls); got != 3 {
			t.Errorf("gate calls = %d, want 3", got)
		}
	})

	for _, tc := range []struct {
		name    string
		verdict string
		status  int
	}{
		{
			name:    "pass",
			verdict: "review-gate: PR #42: pass (review at head from delegated)\n",
			status:  0,
		},
		{
			name:    "reported at head",
			verdict: "review-gate: PR #42: fail (unresolved-threads)\n",
			status:  1,
		},
	} {
		t.Run("an expired gate child with a "+tc.name+" verdict still confirms it", func(t *testing.T) {
			h := newWaitHarness(t)
			h.options.Timeout = 0
			h.gate.handler = func(ctx context.Context, _ GateOptions, _ int, stdout, _ io.Writer) int {
				<-ctx.Done()
				_, _ = io.WriteString(stdout, tc.verdict)
				return tc.status
			}
			status, stdout, _ := h.run()
			if status != 0 {
				t.Fatalf("status = %d, want 0; stdout=%q", status, stdout)
			}
			if !strings.Contains(stdout, strings.TrimSpace(tc.verdict)) {
				t.Fatalf("stdout = %q, want verdict %q", stdout, tc.verdict)
			}
		})
	}

	t.Run("an unconfirmed review resets the read-failure count", func(t *testing.T) {
		h := newWaitHarness(t,
			waitFailReply("review-read-failed"),
			waitPassReply(),
			waitFailReply("review-read-failed"),
			waitFailReply("review-read-failed"),
			waitFailReply("review-read-failed"),
		)
		h.options.Timeout = 60 * time.Second
		pass := waitBody(`{"headRefOid":"` + waitTestHead + `"}`)
		failure := waitError("HTTP 502\n")
		h.gh.setHeadReplies(pass, pass, failure, failure, failure, pass, pass, pass)

		status, stdout, stderr := h.run()

		if status != 5 {
			t.Fatalf("status = %d, want 5", status)
		}
		if !strings.Contains(stdout, "could not read the PR on 3 consecutive polls") {
			t.Errorf("stdout = %q, want the consecutive-polls message", stdout)
		}
		if !strings.Contains(stderr, "could not be re-read") {
			t.Errorf("stderr = %q, want the unconfirmed diagnostic", stderr)
		}
		if got := len(h.gate.calls); got != 5 {
			t.Errorf("gate calls = %d, want 5", got)
		}
	})

	t.Run("an unconfirmed review clause resets the count too", func(t *testing.T) {
		h := newWaitHarness(t,
			waitFailReply("review-read-failed"),
			waitFailReply("unresolved-threads"),
			waitFailReply("review-read-failed"),
			waitFailReply("review-read-failed"),
			waitPassReply(),
		)
		h.options.Timeout = 60 * time.Second
		pass := waitBody(`{"headRefOid":"` + waitTestHead + `"}`)
		failure := waitError("HTTP 502\n")
		h.gh.setHeadReplies(pass, pass, failure, failure, failure, pass, pass, pass, pass)

		status, stdout, stderr := h.run()

		if status != 0 {
			t.Fatalf("status = %d, want 0; stdout: %s stderr: %s", status, stdout, stderr)
		}
		if !strings.Contains(stdout, "pass (review at head from delegated)") {
			t.Errorf("stdout = %q, want the pass verdict", stdout)
		}
		if got := len(h.gate.calls); got != 5 {
			t.Errorf("gate calls = %d, want 5", got)
		}
	})
}

func TestWaitReviewTimeout(t *testing.T) {
	t.Run("a timeout prints the gate's last verdict", func(t *testing.T) {
		h := newWaitHarness(t, waitFailReply("no-review"))

		status, stdout, _ := h.run()

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		want := "wait-for-review: PR #42: no confirmed review at " + waitTestHead +
			" after 0s; last verdict:\n" +
			"review-gate: PR #42: fail (no-review)\n" +
			"review-gate: PR #42: next: request a review\n"
		if stdout != want {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
		if delays := h.sleeper.recordedDelays(); len(delays) != 0 {
			t.Errorf("sleeps = %v, want none after the deadline expired", delays)
		}
	})

	t.Run("a timeout with no gate output names that", func(t *testing.T) {
		h := newWaitHarness(t, waitGateReply{status: 1, stdout: "", stderr: ""})

		status, stdout, _ := h.run()

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(stdout, "the gate printed nothing") {
			t.Errorf("stdout = %q, want the empty-verdict message", stdout)
		}
	})

	t.Run("a positive timeout polls until the budget is spent", func(t *testing.T) {
		h := newWaitHarness(t, waitFailReply("no-review"))
		h.options.Timeout = 2 * time.Second
		h.options.Interval = time.Second

		status, stdout, _ := h.run()

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(stdout, "after 2s") {
			t.Errorf("stdout = %q, want after 2s", stdout)
		}
		if got := len(h.gate.calls); got != 2 {
			t.Errorf("gate calls = %d, want 2", got)
		}
		delays := h.sleeper.recordedDelays()
		if len(delays) != 2 || delays[0] != time.Second || delays[1] != time.Second {
			t.Errorf("sleeps = %v, want [1s 1s]", delays)
		}
	})

	t.Run("the final sleep is clamped to the remaining budget", func(t *testing.T) {
		h := newWaitHarness(t, waitFailReply("no-review"))
		h.options.Timeout = 5 * time.Second
		h.options.Interval = 2 * time.Second

		status, _, _ := h.run()

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		delays := h.sleeper.recordedDelays()
		want := []time.Duration{2 * time.Second, 2 * time.Second, time.Second}
		if len(delays) != len(want) {
			t.Fatalf("sleeps = %v, want %v", delays, want)
		}
		for index := range want {
			if delays[index] != want[index] {
				t.Errorf("sleep %d = %s, want %s", index, delays[index], want[index])
			}
		}
	})
}

func TestSelectWaitNotice(t *testing.T) {
	cases := []struct {
		name     string
		headTime string
		comments []gh.IssueComment
		timeline []gh.IssueEvent
		wantKind string
		wantBody string
	}{
		{
			name:     "rate-limit notice after the request",
			headTime: waitHeadCommitTime,
			comments: []gh.IssueComment{
				waitHumanComment(waitRequestedAt, "@coderabbitai review"),
				waitCodeRabbitComment(waitNoticedAfterReq, waitRateLimitNotice),
			},
			timeline: nil,
			wantKind: "rate-limit",
			wantBody: waitRateLimitNotice,
		},
		{
			name:     "too-many-files notice after the request",
			headTime: waitHeadCommitTime,
			comments: []gh.IssueComment{
				waitHumanComment(waitRequestedAt, "@coderabbitai review"),
				waitCodeRabbitComment(waitNoticedAfterReq, waitTooManyFilesNotice),
			},
			timeline: nil,
			wantKind: "too-many-files",
			wantBody: waitTooManyFilesNotice,
		},
		{
			name:     "too-many-files wins when both notices appear",
			headTime: waitHeadCommitTime,
			comments: []gh.IssueComment{
				waitHumanComment(waitRequestedAt, "@coderabbitai review"),
				waitCodeRabbitComment(
					waitNoticedAfterReq,
					waitTooManyFilesNotice+"\n"+waitRateLimitNotice,
				),
			},
			timeline: nil,
			wantKind: "too-many-files",
			wantBody: waitTooManyFilesNotice + "\n" + waitRateLimitNotice,
		},
		{
			name:     "summary quoting the notice wording is not a notice",
			headTime: waitHeadCommitTime,
			comments: []gh.IssueComment{
				waitHumanComment(waitRequestedAt, "@coderabbitai review"),
				waitCodeRabbitComment(waitNoticedAfterReq, waitSummaryQuoting),
			},
			timeline: nil,
			wantKind: "",
			wantBody: "",
		},
		{
			name:     "notice quoted in a code block is not a notice",
			headTime: waitHeadCommitTime,
			comments: []gh.IssueComment{
				waitHumanComment(waitRequestedAt, "@coderabbitai review"),
				waitCodeRabbitComment(waitNoticedAfterReq, waitFencedNotice),
			},
			timeline: nil,
			wantKind: "",
			wantBody: "",
		},
		{
			name:     "prose mention of rate limits is not a notice",
			headTime: waitHeadCommitTime,
			comments: []gh.IssueComment{
				waitHumanComment(waitRequestedAt, "@coderabbitai review"),
				waitCodeRabbitComment(waitNoticedAfterReq, waitProseRateLimit),
			},
			timeline: nil,
			wantKind: "",
			wantBody: "",
		},
		{
			name:     "notice before the head is ignored",
			headTime: waitHeadCommitTime,
			comments: []gh.IssueComment{
				waitCodeRabbitComment(waitBeforeHead, waitRateLimitNotice),
			},
			timeline: nil,
			wantKind: "",
			wantBody: "",
		},
		{
			name:     "notice after the head but before the request is ignored",
			headTime: waitHeadCommitTime,
			comments: []gh.IssueComment{
				waitCodeRabbitComment(waitNoticedAfterHead, waitRateLimitNotice),
				waitHumanComment(waitRequestedAt, "@coderabbitai review"),
			},
			timeline: nil,
			wantKind: "",
			wantBody: "",
		},
		{
			name:     "label request anchors the notice",
			headTime: waitHeadCommitTime,
			comments: []gh.IssueComment{
				waitCodeRabbitComment(waitNoticedAfterHead, waitRateLimitNotice),
			},
			timeline: []gh.IssueEvent{waitLabelEvent(waitLabeledBefore)},
			wantKind: "rate-limit",
			wantBody: waitRateLimitNotice,
		},
		{
			name:     "stale notice is ignored after a fresh label add",
			headTime: waitHeadCommitTime,
			comments: []gh.IssueComment{
				waitCodeRabbitComment(waitNoticedAfterHead, waitRateLimitNotice),
			},
			timeline: []gh.IssueEvent{waitLabelEvent(waitRequestedAt)},
			wantKind: "",
			wantBody: "",
		},
		{
			name:     "notice edited into a summary after the request counts",
			headTime: waitHeadCommitTime,
			comments: []gh.IssueComment{
				waitEditedComment(waitBeforeHead, waitNoticedAfterReq, waitRateLimitNotice),
				waitHumanComment(waitRequestedAt, "@coderabbitai review"),
			},
			timeline: nil,
			wantKind: "rate-limit",
			wantBody: waitRateLimitNotice,
		},
		{
			name:     "notice whose latest update predates the request is ignored",
			headTime: waitHeadCommitTime,
			comments: []gh.IssueComment{
				waitEditedComment(waitNoticedAfterHead, waitNoticedAfterHead, waitRateLimitNotice),
				waitHumanComment(waitRequestedAt, "@coderabbitai review"),
			},
			timeline: nil,
			wantKind: "",
			wantBody: "",
		},
		{
			name:     "full-review request anchors the notice",
			headTime: waitHeadCommitTime,
			comments: []gh.IssueComment{
				waitEditedComment(waitBeforeHead, waitNoticedAfterReq, waitRateLimitNotice),
				waitHumanComment(waitRequestedAt, "@coderabbitai full review"),
			},
			timeline: nil,
			wantKind: "rate-limit",
			wantBody: waitRateLimitNotice,
		},
		{
			name:     "stale notice is ignored after a full-review request",
			headTime: waitHeadCommitTime,
			comments: []gh.IssueComment{
				waitCodeRabbitComment(waitNoticedAfterHead, waitRateLimitNotice),
				waitHumanComment(waitRequestedAt, "@coderabbitai full review"),
			},
			timeline: nil,
			wantKind: "",
			wantBody: "",
		},
		{
			name:     "notice from another author is ignored",
			headTime: waitHeadCommitTime,
			comments: []gh.IssueComment{
				waitHumanComment(waitNoticedAfterReq, waitRateLimitNotice),
			},
			timeline: nil,
			wantKind: "",
			wantBody: "",
		},
		{
			name:     "a summary comment is not a request anchor",
			headTime: "",
			comments: []gh.IssueComment{
				waitCodeRabbitComment(
					waitRequestedAt,
					"<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n"+
						"<!-- This is an auto-generated comment: rate limited by coderabbit.ai -->\n"+
						"@coderabbitai review\n",
				),
			},
			timeline: nil,
			wantKind: "",
			wantBody: "",
		},
		{
			name:     "no anchor at all ignores every notice",
			headTime: "",
			comments: []gh.IssueComment{
				waitCodeRabbitComment(waitNoticedAfterHead, waitRateLimitNotice),
			},
			timeline: nil,
			wantKind: "",
			wantBody: "",
		},
		{
			name:     "ordinary comment is not a request anchor",
			headTime: "",
			comments: []gh.IssueComment{
				waitHumanComment(waitBeforeHead, "LGTM"),
				waitCodeRabbitComment(waitNoticedAfterHead, waitRateLimitNotice),
			},
			timeline: nil,
			wantKind: "",
			wantBody: "",
		},
		{
			name:     "non-labeled event with review-ready label is ignored",
			headTime: "",
			comments: []gh.IssueComment{
				waitCodeRabbitComment(waitNoticedAfterHead, waitRateLimitNotice),
			},
			timeline: []gh.IssueEvent{mustIssueEvent("closed", "review-ready", waitBeforeHead)},
			wantKind: "",
			wantBody: "",
		},
		{
			name:     "labeled event with another label is ignored",
			headTime: "",
			comments: []gh.IssueComment{
				waitCodeRabbitComment(waitNoticedAfterHead, waitRateLimitNotice),
			},
			timeline: []gh.IssueEvent{mustIssueEvent("labeled", "bug", waitBeforeHead)},
			wantKind: "",
			wantBody: "",
		},
		{
			name:     "a matching label after a non-matching event anchors",
			headTime: "",
			comments: []gh.IssueComment{
				waitCodeRabbitComment(waitNoticedAfterHead, waitRateLimitNotice),
			},
			timeline: []gh.IssueEvent{
				mustIssueEvent("closed", "", waitBeforeHead),
				waitLabelEvent(waitLabeledBefore),
			},
			wantKind: "rate-limit",
			wantBody: waitRateLimitNotice,
		},
		{
			name:     "notice updated at the anchor time is selected",
			headTime: "",
			comments: []gh.IssueComment{
				waitHumanComment(waitRequestedAt, "@coderabbitai review"),
				waitCodeRabbitComment(waitRequestedAt, waitRateLimitNotice),
			},
			timeline: nil,
			wantKind: "rate-limit",
			wantBody: waitRateLimitNotice,
		},
		{
			name:     "stale notice does not stop a later fresh notice",
			headTime: "",
			comments: []gh.IssueComment{
				waitHumanComment(waitRequestedAt, "@coderabbitai review"),
				waitCodeRabbitComment(waitNoticedAfterHead, waitRateLimitNotice),
				waitCodeRabbitComment(waitNoticedAfterReq, waitRateLimitNotice),
			},
			timeline: nil,
			wantKind: "rate-limit",
			wantBody: waitRateLimitNotice,
		},
		{
			name:     "a non-notice comment does not stop a later notice",
			headTime: "",
			comments: []gh.IssueComment{
				waitHumanComment(waitRequestedAt, "@coderabbitai review"),
				waitCodeRabbitComment(waitNoticedAfterReq, waitSummaryQuoting),
				waitCodeRabbitComment(waitNoticedAfterReq, waitRateLimitNotice),
			},
			timeline: nil,
			wantKind: "rate-limit",
			wantBody: waitRateLimitNotice,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got, found := selectWaitNotice(testCase.headTime, testCase.comments, testCase.timeline)
			if testCase.wantKind == "" {
				if found {
					t.Fatalf("notice = %+v, want none", got)
				}
				return
			}
			if !found {
				t.Fatalf("notice not found, want %s", testCase.wantKind)
			}
			if got.kind != testCase.wantKind || got.body != testCase.wantBody {
				t.Errorf("notice = %+v, want kind %q body %q", got, testCase.wantKind, testCase.wantBody)
			}
		})
	}
}

func TestWaitReviewNotices(t *testing.T) {
	t.Run("a rate-limit notice after the request exits 4 and prints the notice", func(t *testing.T) {
		h := newWaitHarness(t, waitFailReply("no-review"))
		h.options.Timeout = 60 * time.Second
		h.gh.setCommentReplies(waitCommentsBody(t,
			waitHumanComment(waitRequestedAt, "@coderabbitai review"),
			waitCodeRabbitComment(waitNoticedAfterReq, waitRateLimitNotice),
		))

		status, stdout, _ := h.run()

		if status != 4 {
			t.Fatalf("status = %d, want 4", status)
		}
		if !strings.Contains(stdout, "CodeRabbit is rate-limited; request Greptile or a delegated round instead") {
			t.Errorf("stdout = %q, want the rate-limit message", stdout)
		}
		if !strings.Contains(stdout, "Review limit reached") {
			t.Errorf("stdout = %q, want the notice body", stdout)
		}
		if got := len(h.gate.calls); got != 1 {
			t.Errorf("gate calls = %d, want 1", got)
		}
	})

	t.Run("a too-many-files skip after the request exits 6 and prints the notice", func(t *testing.T) {
		h := newWaitHarness(t, waitFailReply("no-review"))
		h.options.Timeout = 60 * time.Second
		h.gh.setCommentReplies(waitCommentsBody(t,
			waitHumanComment(waitRequestedAt, "@coderabbitai review"),
			waitCodeRabbitComment(waitNoticedAfterReq, waitTooManyFilesNotice),
		))

		status, stdout, _ := h.run()

		if status != 6 {
			t.Fatalf("status = %d, want 6", status)
		}
		if !strings.Contains(stdout, "too many files") ||
			!strings.Contains(stdout, "request Greptile or a delegated round instead") {
			t.Errorf("stdout = %q, want the too-many-files message", stdout)
		}
		if !strings.Contains(stdout, "Too many files!") {
			t.Errorf("stdout = %q, want the notice body", stdout)
		}
	})

	t.Run("a stale notice before the head does not end the wait", func(t *testing.T) {
		h := newWaitHarness(t, waitFailReply("no-review"))
		h.gh.setCommentReplies(waitCommentsBody(t,
			waitCodeRabbitComment(waitBeforeHead, waitRateLimitNotice),
		))

		status, stdout, _ := h.run()

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if strings.Contains(stdout, "Review limit reached") {
			t.Errorf("stdout = %q, stale notice leaked into output", stdout)
		}
		if got := len(h.gate.calls); got != 1 {
			t.Errorf("gate calls = %d, want 1", got)
		}
	})

	t.Run("a failed comments read is skipped and retried on the next poll", func(t *testing.T) {
		h := newWaitHarness(t, waitFailReply("no-review"))
		h.options.Timeout = 10 * time.Second
		h.gh.setCommentReplies(
			waitError("HTTP 502\n"),
			waitCommentsBody(t,
				waitHumanComment(waitRequestedAt, "@coderabbitai review"),
				waitCodeRabbitComment(waitNoticedAfterReq, waitRateLimitNotice),
			),
		)

		status, stdout, _ := h.run()

		if status != 4 {
			t.Fatalf("status = %d, want 4; stdout: %s", status, stdout)
		}
		if got := len(h.gate.calls); got != 2 {
			t.Errorf("gate calls = %d, want 2", got)
		}
		delays := h.sleeper.recordedDelays()
		if len(delays) != 1 || delays[0] != time.Second {
			t.Errorf("sleeps = %v, want [1s]", delays)
		}
		if got := h.gh.count("timeline"); got != 1 {
			t.Errorf("timeline reads = %d, want 1; a failed comments read must skip the timeline", got)
		}
	})

	t.Run("a failed timeline read skips the notice pass", func(t *testing.T) {
		h := newWaitHarness(t, waitFailReply("no-review"))
		h.gh.setTimelineReplies(waitError("HTTP 500\n"))
		h.gh.setCommentReplies(waitCommentsBody(t,
			waitHumanComment(waitRequestedAt, "@coderabbitai review"),
			waitCodeRabbitComment(waitNoticedAfterReq, waitRateLimitNotice),
		))

		status, stdout, _ := h.run()

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if strings.Contains(stdout, "Review limit reached") {
			t.Errorf("stdout = %q, notice should be skipped on timeline failure", stdout)
		}
		if !strings.Contains(stdout, "no confirmed review at "+waitTestHead) {
			t.Errorf("stdout = %q, want the timeout verdict after the skipped notice pass", stdout)
		}
	})

	t.Run("a failed commit-time read is retried before a label-requested round is abandoned", func(t *testing.T) {
		h := newWaitHarness(t, waitFailReply("no-review"))
		h.options.Timeout = 10 * time.Second
		h.gh.setCommitReplies(waitError("HTTP 502\n"), waitCommitBody(waitHeadCommitTime))
		h.gh.setCommentReplies(waitCommentsBody(t,
			waitCodeRabbitComment(waitNoticedAfterHead, waitRateLimitNotice),
		))
		h.gh.setTimelineReplies(waitTimelineBody(t, waitLabelEvent(waitLabeledBefore)))

		status, stdout, _ := h.run()

		if status != 4 {
			t.Fatalf("status = %d, want 4; stdout: %s", status, stdout)
		}
		if got := h.gh.count("commit"); got != 2 {
			t.Errorf("commit reads = %d, want 2", got)
		}
	})

	t.Run("commit-time read failure leaves the event anchor usable", func(t *testing.T) {
		h := newWaitHarness(t, waitFailReply("no-review"))
		h.gh.setCommitReplies(waitError("HTTP 502\n"))
		h.gh.setCommentReplies(waitCommentsBody(t,
			waitHumanComment(waitRequestedAt, "@coderabbitai review"),
			waitCodeRabbitComment(waitNoticedAfterReq, waitRateLimitNotice),
		))

		status, stdout, _ := h.run()

		if status != 4 {
			t.Fatalf("status = %d, want 4; stdout: %s", status, stdout)
		}
		if got := h.gh.count("commit"); got != 3 {
			t.Errorf("commit reads = %d, want 3", got)
		}
	})

	t.Run("a timeout is checked after the notice", func(t *testing.T) {
		h := newWaitHarness(t, waitFailReply("no-review"))
		h.gh.setCommentReplies(waitCommentsBody(t,
			waitHumanComment(waitRequestedAt, "@coderabbitai review"),
			waitCodeRabbitComment(waitNoticedAfterReq, waitTooManyFilesNotice),
		))

		status, _, _ := h.run()

		if status != 6 {
			t.Fatalf("status = %d, want 6", status)
		}
	})

	t.Run("the head commit time anchors notices after a request", func(t *testing.T) {
		h := newWaitHarness(t, waitFailReply("no-review"))
		h.gh.setCommitReplies(waitCommitBody("2026-06-01T00:03:00Z"))
		h.gh.setCommentReplies(waitCommentsBody(t,
			waitHumanComment(waitRequestedAt, "@coderabbitai review"),
			waitCodeRabbitComment("2026-06-01T00:02:00Z", waitRateLimitNotice),
		))

		status, stdout, _ := h.run()

		if status != 1 || strings.Contains(stdout, "Review limit reached") {
			t.Fatalf("status = %d stdout = %q, want notice before the head commit ignored", status, stdout)
		}
	})
}

func TestWaitReviewCancellationStopsWaiting(t *testing.T) {
	clock := newWaitFakeClock()
	ghFake := newWaitFakeGH(t)
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	gateDone := make(chan struct{})
	var calls atomic.Int32
	gate := func(
		gateCtx context.Context,
		_ GateOptions,
		_ Deps,
		_, _ io.Writer,
	) int {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-gateCtx.Done()
		close(gateDone)
		return 1
	}
	result := make(chan int, 1)
	go func() {
		var stdout, stderr bytes.Buffer
		result <- WaitReview(
			ctx,
			WaitOptions{PullRequest: 42, HeadSHA: waitTestHead, Timeout: time.Minute, Interval: time.Second},
			gate,
			Deps{GH: ghFake, Git: nil, Clock: clock, Sleeper: &waitFakeSleeper{
				clock: clock, mu: sync.Mutex{}, delays: nil, err: nil,
			}, Classifier: nil},
			&stdout,
			&stderr,
		)
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("gate never started")
	}
	cancel()
	select {
	case <-gateDone:
	case <-time.After(2 * time.Second):
		t.Fatal("gate context was not canceled")
	}
	select {
	case status := <-result:
		if status != waitOutcomeTimeout {
			t.Errorf("status = %d, want %d", status, waitOutcomeTimeout)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("WaitReview did not return after cancellation")
	}
}

func waitHarnessDeps(h *waitHarness) Deps {
	return Deps{GH: h.gh, Git: nil, Clock: h.clock, Sleeper: h.sleeper, Classifier: nil}
}

func TestWaitReviewEdgeCases(t *testing.T) {
	t.Run("nil context and nil gate defaults", func(t *testing.T) {
		h := newWaitHarness(t, waitFailReply("no-review"))
		var stdout, stderr bytes.Buffer
		status := WaitReview(
			nil, //nolint:staticcheck // nil context exercises the default-seam branch
			h.options,
			h.gate.evaluate,
			waitHarnessDeps(h),
			&stdout,
			&stderr,
		)
		if status != 1 {
			t.Fatalf("nil ctx status = %d, want 1", status)
		}
		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		stdout.Reset()
		stderr.Reset()
		status = WaitReview(canceledCtx, h.options, nil, waitHarnessDeps(h), &stdout, &stderr)
		if status != 1 {
			t.Fatalf("nil gate canceled status = %d, want 1", status)
		}
	})

	t.Run("nil gate defaults to the production gate", func(t *testing.T) {
		fixture := newGateFixture()
		var stdout, stderr bytes.Buffer
		status := WaitReview(
			context.Background(),
			WaitOptions{PullRequest: 42, HeadSHA: gateHeadSHA, Timeout: 0, Interval: time.Second},
			nil,
			fixture.deps(),
			&stdout,
			&stderr,
		)
		if status != 1 || !strings.Contains(stdout.String(), "fail (no-review)") {
			t.Fatalf(
				"status = %d stdout = %q stderr = %q, want production gate no-review",
				status,
				stdout.String(),
				stderr.String(),
			)
		}
	})

	t.Run("context cancellation after the gate returns timeout silently", func(t *testing.T) {
		h := newWaitHarness(t)
		ctx, cancel := context.WithCancel(context.Background())
		h.gate.handler = func(context.Context, GateOptions, int, io.Writer, io.Writer) int {
			cancel()
			return waitGateUsageExit
		}
		var stdout, stderr bytes.Buffer
		status := WaitReview(ctx, h.options, h.gate.evaluate, waitHarnessDeps(h), &stdout, &stderr)
		if status != waitOutcomeTimeout || strings.TrimSpace(stdout.String()) != "" {
			t.Fatalf(
				"status = %d stdout = %q, want silent timeout after cancellation",
				status,
				stdout.String(),
			)
		}
	})

	t.Run("context cancellation at loop top", func(t *testing.T) {
		h := newWaitHarness(t, waitFailReply("no-review"))
		h.options.Timeout = 10 * time.Second
		h.options.Interval = time.Second
		ctx, cancel := context.WithCancel(context.Background())
		deps := waitHarnessDeps(h)
		deps.Sleeper = poll.SleeperFunc(func(context.Context, time.Duration) error {
			cancel()
			return nil
		})
		var stdout, stderr bytes.Buffer
		status := WaitReview(ctx, h.options, h.gate.evaluate, deps, &stdout, &stderr)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if got := len(h.gate.calls); got != 1 {
			t.Errorf("gate calls = %d, want 1; a canceled context must stop before polling", got)
		}
	})

	t.Run("context cancellation after notice read", func(t *testing.T) {
		h := newWaitHarness(t, waitFailReply("no-review"))
		h.options.Timeout = 10 * time.Second
		h.options.Interval = time.Second
		h.gh.setCommentReplies(
			waitCommentsBody(t,
				waitHumanComment(waitRequestedAt, "@coderabbitai review"),
				waitCodeRabbitComment(waitNoticedAfterReq, waitRateLimitNotice),
			),
		)
		ctx, cancel := context.WithCancel(context.Background())
		deps := waitHarnessDeps(h)
		deps.GH = gh.RunnerFunc(func(callCtx context.Context, args ...string) (string, error) {
			reply, err := h.gh.Run(callCtx, args...)
			if strings.Contains(strings.Join(args, " "), "/issues/") &&
				strings.Contains(strings.Join(args, " "), "/comments") {
				cancel()
			}
			return reply, err
		})
		var stdout, stderr bytes.Buffer
		status := WaitReview(ctx, h.options, h.gate.evaluate, deps, &stdout, &stderr)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
	})

	t.Run("context cancellation during confirmation", func(t *testing.T) {
		h := newWaitHarness(t, waitFailReply("unresolved-threads"))
		h.options.Timeout = 10 * time.Second
		ctx, cancel := context.WithCancel(context.Background())
		deps := waitHarnessDeps(h)
		headCalls := 0
		deps.GH = gh.RunnerFunc(func(callCtx context.Context, args ...string) (string, error) {
			reply, err := h.gh.Run(callCtx, args...)
			if len(args) >= 2 && args[0] == "pr" && args[1] == "view" {
				headCalls++
				if headCalls == 2 {
					cancel()
				}
			}
			return reply, err
		})
		var stdout, stderr bytes.Buffer
		status := WaitReview(ctx, h.options, h.gate.evaluate, deps, &stdout, &stderr)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
	})

	t.Run("context cancellation in clamped sleep", func(t *testing.T) {
		h := newWaitHarness(t, waitFailReply("no-review"))
		h.options.Timeout = time.Second
		h.options.Interval = 2 * time.Second
		ctx, cancel := context.WithCancel(context.Background())
		deps := waitHarnessDeps(h)
		deps.Sleeper = poll.SleeperFunc(func(context.Context, time.Duration) error {
			cancel()
			return nil
		})
		var stdout, stderr bytes.Buffer
		status := WaitReview(ctx, h.options, h.gate.evaluate, deps, &stdout, &stderr)
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if strings.TrimSpace(stdout.String()) != "" {
			t.Errorf("stdout = %q, want empty on cancellation during the clamped sleep", stdout.String())
		}
	})

	t.Run("sleeper error ends the wait", func(t *testing.T) {
		h := newWaitHarness(t, waitFailReply("no-review"))
		h.options.Timeout = 10 * time.Second
		h.options.Interval = time.Second
		h.sleeper.err = errors.New("sleep failed")
		status, _, _ := h.run()
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
	})

	t.Run("commit-time JSON decode retries", func(t *testing.T) {
		h := newWaitHarness(t, waitFailReply("no-review"))
		h.options.Timeout = 10 * time.Second
		h.options.Interval = time.Second
		h.gh.setCommitReplies(waitBody("not json"), waitCommitBody(waitHeadCommitTime))
		status, _, _ := h.run()
		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if got := h.gh.count("commit"); got != 2 {
			t.Fatalf("commit reads = %d, want 2", got)
		}
	})

	t.Run("confirmHead returns on canceled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		run := &waitReviewRun{ctx: ctx}
		if confirmed, moved := run.confirmHead(); confirmed || moved != "" {
			t.Fatalf("confirmHead = %v %q, want false empty", confirmed, moved)
		}
	})

	t.Run("waitNoticeAnchor skips non-labeled events", func(t *testing.T) {
		var event gh.IssueEvent
		event.Event = "closed"
		if got := waitNoticeAnchor("", nil, []gh.IssueEvent{event}); got != "" {
			t.Fatalf("waitNoticeAnchor = %q, want empty", got)
		}
	})

	t.Run("reportNotice unknown kind is a timeout", func(t *testing.T) {
		run := &waitReviewRun{stdout: io.Discard}
		if got := run.reportNotice(notice{kind: "unknown", body: "body"}); got != waitOutcomeTimeout {
			t.Fatalf("reportNotice = %d, want timeout", got)
		}
	})
}

func (h *waitHarness) newRun(ctx context.Context, stdout, stderr io.Writer) *waitReviewRun {
	return &waitReviewRun{
		ctx:         ctx,
		options:     h.options,
		gate:        h.gate.evaluate,
		deps:        waitHarnessDeps(h),
		stdout:      stdout,
		stderr:      stderr,
		deadline:    poll.NewDeadline(h.clock, h.options.Timeout),
		lastVerdict: "",
		headTime:    "",
	}
}

func waitCanceledContext(t *testing.T, canceled <-chan error, what string) {
	t.Helper()
	select {
	case err := <-canceled:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("%s child context err = %v, want canceled", what, err)
		}
	case <-time.After(time.Second):
		t.Fatalf("%s child context was not canceled", what)
	}
}

func TestWaitReviewRunStateTransitions(t *testing.T) {
	t.Run("pollHeadMoved returns zero when the head matches or cannot be read", func(t *testing.T) {
		h := newWaitHarness(t)
		run := h.newRun(context.Background(), io.Discard, io.Discard)
		if exit, done := run.pollHeadMoved(); exit != 0 || done {
			t.Fatalf("pollHeadMoved matching = %d, %t; want 0, false", exit, done)
		}
		h.gh.setHeadReplies(waitError("HTTP 502\n"))
		if exit, done := run.pollHeadMoved(); exit != 0 || done {
			t.Fatalf("pollHeadMoved unreadable = %d, %t; want 0, false", exit, done)
		}
	})

	t.Run("handleGateStatus preserves its counters and continuation exit", func(t *testing.T) {
		h := newWaitHarness(t)
		run := h.newRun(context.Background(), io.Discard, io.Discard)
		run.lastVerdict = "review-gate: PR #42: fail (review-read-failed)"
		if count, exit, done := run.handleGateStatus(waitGateUsageExit, 2); count != 2 ||
			exit != waitOutcomeCannotFix || !done {
			t.Fatalf("usage handleGateStatus = %d, %d, %t; want 2, cannot-fix, true", count, exit, done)
		}
		if count, exit, done := run.handleGateStatus(1, 2); count != 3 ||
			exit != waitOutcomeCannotFix || !done {
			t.Fatalf("limit handleGateStatus = %d, %d, %t; want 3, cannot-fix, true", count, exit, done)
		}
		run.lastVerdict = "review-gate: PR #42: fail (no-review)"
		if count, exit, done := run.handleGateStatus(1, 1); count != 0 || exit != 0 || done {
			t.Fatalf("reset handleGateStatus = %d, %d, %t; want 0, 0, false", count, exit, done)
		}
		run.lastVerdict = "review-gate: PR #42: fail (review-read-failed)"
		if count, exit, done := run.handleGateStatus(1, 0); count != 1 || exit != 0 || done {
			t.Fatalf("continuing handleGateStatus = %d, %d, %t; want 1, 0, false", count, exit, done)
		}
	})
}

func TestWaitReviewReportedReviewOutcomes(t *testing.T) {
	t.Run("canceled context", func(t *testing.T) {
		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		h := newWaitHarness(t)
		run := h.newRun(canceledCtx, io.Discard, io.Discard)
		if count, exit, done := run.handleReportedReview(); count != 0 ||
			exit != waitOutcomeTimeout || !done {
			t.Fatalf("canceled = %d, %d, %t; want 0, timeout, true", count, exit, done)
		}
	})

	t.Run("moved head", func(t *testing.T) {
		h := newWaitHarness(t)
		h.gh.setHeadReplies(waitBody(`{"headRefOid":"` + waitTestMoved + `"}`))
		run := h.newRun(context.Background(), io.Discard, io.Discard)
		if count, exit, done := run.handleReportedReview(); count != 0 ||
			exit != waitOutcomeHeadMoved || !done {
			t.Fatalf("moved = %d, %d, %t; want 0, moved, true", count, exit, done)
		}
	})

	t.Run("confirmed review", func(t *testing.T) {
		h := newWaitHarness(t)
		var stdout, stderr bytes.Buffer
		run := h.newRun(context.Background(), &stdout, &stderr)
		run.lastVerdict = "verdict"
		if count, exit, done := run.handleReportedReview(); count != 0 ||
			exit != waitOutcomePass || !done || !strings.Contains(stdout.String(), "verdict") {
			t.Fatalf("confirmed = %d, %d, %t stdout=%q", count, exit, done, stdout.String())
		}
	})

	t.Run("unconfirmed review", func(t *testing.T) {
		h := newWaitHarness(t)
		h.gh.setHeadReplies(waitError("HTTP 502\n"))
		var stdout, stderr bytes.Buffer
		run := h.newRun(context.Background(), &stdout, &stderr)
		if count, exit, done := run.handleReportedReview(); count != 0 || exit != 0 || done ||
			!strings.Contains(stderr.String(), "could not be re-read") {
			t.Fatalf("unconfirmed = %d, %d, %t stderr=%q", count, exit, done, stderr.String())
		}
	})
}

func TestWaitReviewSleepAndConfirmation(t *testing.T) {
	t.Run("sleepUntilNextPoll reports its exact return values", func(t *testing.T) {
		h := newWaitHarness(t)
		h.options.Timeout = time.Second
		h.options.Interval = 2 * time.Second
		ctx, cancel := context.WithCancel(context.Background())
		run := h.newRun(ctx, io.Discard, io.Discard)
		run.deps.Sleeper = poll.SleeperFunc(func(context.Context, time.Duration) error {
			cancel()
			return nil
		})
		if exit, done := run.sleepUntilNextPoll(); exit != waitOutcomeTimeout || !done {
			t.Fatalf("clamped canceled sleep = %d, %t; want timeout, true", exit, done)
		}

		h = newWaitHarness(t)
		h.options.Timeout = 10 * time.Second
		h.options.Interval = time.Second
		run = h.newRun(context.Background(), io.Discard, io.Discard)
		if exit, done := run.sleepUntilNextPoll(); exit != 0 || done {
			t.Fatalf("normal sleep = %d, %t; want 0, false", exit, done)
		}
	})

	t.Run("confirmHead reports a moved head as unconfirmed", func(t *testing.T) {
		h := newWaitHarness(t)
		h.gh.setHeadReplies(waitBody(`{"headRefOid":"` + waitTestMoved + `"}`))
		run := h.newRun(context.Background(), io.Discard, io.Discard)
		confirmed, movedTo := run.confirmHead()
		if confirmed || movedTo != waitTestMoved {
			t.Fatalf("confirmHead = %t, %q; want false, %q", confirmed, movedTo, waitTestMoved)
		}
	})
}

func TestWaitReviewReadHeadTime(t *testing.T) {
	t.Run("canceled context skips reads", func(t *testing.T) {
		h := newWaitHarness(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		run := h.newRun(ctx, io.Discard, io.Discard)
		if got := run.readHeadTime(); got != "" || h.gh.count("commit") != 0 {
			t.Fatalf("canceled readHeadTime = %q commits=%d, want empty and no reads", got, h.gh.count("commit"))
		}
	})

	t.Run("child context is canceled after a read", func(t *testing.T) {
		h := newWaitHarness(t)
		h.options.Timeout = time.Hour
		canceled := make(chan error, 1)
		run := h.newRun(context.Background(), io.Discard, io.Discard)
		wrapped := h.gh
		run.deps.GH = gh.RunnerFunc(func(callCtx context.Context, args ...string) (string, error) {
			if len(args) >= 2 && args[0] == "api" && strings.Contains(args[1], "/commits/") {
				go func() {
					<-callCtx.Done()
					canceled <- callCtx.Err()
				}()
			}
			return wrapped.Run(callCtx, args...)
		})
		if got := run.readHeadTime(); got != waitHeadCommitTime {
			t.Fatalf("readHeadTime = %q, want %q", got, waitHeadCommitTime)
		}
		waitCanceledContext(t, canceled, "commit")
	})

	t.Run("error body is ignored", func(t *testing.T) {
		h := newWaitHarness(t)
		h.gh.setCommitReplies(
			waitReply{
				body: waitCommitBody("2026-06-02T00:00:00Z").body,
				err:  &proc.Error{Stderr: "HTTP 500\n", ExitCode: 1},
			},
			waitCommitBody(waitHeadCommitTime),
		)
		run := h.newRun(context.Background(), io.Discard, io.Discard)
		if got := run.readHeadTime(); got != waitHeadCommitTime || h.gh.count("commit") != 2 {
			t.Fatalf(
				"error-body readHeadTime = %q commits=%d, want %q after retry",
				got,
				h.gh.count("commit"),
				waitHeadCommitTime,
			)
		}
	})

	t.Run("malformed body is ignored", func(t *testing.T) {
		h := newWaitHarness(t)
		h.gh.setCommitReplies(
			waitBody(`{"commit":{"committer":{"date":"2026-06-02T00:00:00Z"}},"commit":123}`),
			waitCommitBody(waitHeadCommitTime),
		)
		run := h.newRun(context.Background(), io.Discard, io.Discard)
		if got := run.readHeadTime(); got != waitHeadCommitTime || h.gh.count("commit") != 2 {
			t.Fatalf(
				"malformed readHeadTime = %q commits=%d, want %q after retry",
				got,
				h.gh.count("commit"),
				waitHeadCommitTime,
			)
		}
	})
}

func TestWaitReviewChildContextsAreCanceled(t *testing.T) {
	t.Run("runGate cancels its child context after the gate returns", func(t *testing.T) {
		h := newWaitHarness(t)
		h.options.Timeout = time.Hour
		canceled := make(chan error, 1)
		run := h.newRun(context.Background(), io.Discard, io.Discard)
		run.gate = func(
			ctx context.Context,
			_ GateOptions,
			_ Deps,
			stdout, _ io.Writer,
		) int {
			go func() {
				<-ctx.Done()
				canceled <- ctx.Err()
			}()
			_, _ = io.WriteString(stdout, "verdict\n")
			return 1
		}
		status, childErr := run.runGate()
		if status != 1 || childErr != nil || run.lastVerdict != "verdict" {
			t.Fatalf("runGate = %d, %v verdict %q", status, childErr, run.lastVerdict)
		}
		waitCanceledContext(t, canceled, "gate")
	})

	t.Run("readNotice cancels its reads and fails closed", func(t *testing.T) {
		h := newWaitHarness(t)
		h.options.Timeout = time.Hour
		commentsCanceled := make(chan error, 1)
		timelineCanceled := make(chan error, 1)
		run := h.newRun(context.Background(), io.Discard, io.Discard)
		wrapped := h.gh
		run.deps.GH = gh.RunnerFunc(func(callCtx context.Context, args ...string) (string, error) {
			joined := strings.Join(args, " ")
			switch {
			case strings.Contains(joined, "/comments"):
				go func() {
					<-callCtx.Done()
					commentsCanceled <- callCtx.Err()
				}()
			case strings.Contains(joined, "/timeline"):
				go func() {
					<-callCtx.Done()
					timelineCanceled <- callCtx.Err()
				}()
			}
			return wrapped.Run(callCtx, args...)
		})
		if _, found := run.readNotice(); found {
			t.Fatal("readNotice found a notice with no request")
		}
		waitCanceledContext(t, commentsCanceled, "comments")
		waitCanceledContext(t, timelineCanceled, "timeline")

		h = newWaitHarness(t)
		h.gh.setTimelineReplies(waitError("HTTP 500\n"))
		run = h.newRun(context.Background(), io.Discard, io.Discard)
		if _, found := run.readNotice(); found {
			t.Fatal("readNotice reported a notice after a timeline failure")
		}

		h = newWaitHarness(t)
		h.gh.setCommentReplies(waitError("HTTP 502\n"))
		run = h.newRun(context.Background(), io.Discard, io.Discard)
		if _, found := run.readNotice(); found || h.gh.count("timeline") != 0 {
			t.Fatalf("comments failure read timeline %d times, found=%t; want neither", h.gh.count("timeline"), found)
		}
	})
}

func TestWaitReviewUsesDefaultDeps(t *testing.T) {
	binDir := t.TempDir()
	testutil.WriteExecutable(t, filepath.Join(binDir, "gh"), []byte(
		"#!/bin/sh\nprintf 'HTTP 500: fake gh\\n' >&2\nexit 1\n",
	))
	t.Setenv("PATH", binDir)
	var stdout, stderr bytes.Buffer
	status := WaitReview(
		context.Background(),
		WaitOptions{PullRequest: 42, HeadSHA: waitTestHead, Timeout: time.Second, Interval: time.Second},
		func(context.Context, GateOptions, Deps, io.Writer, io.Writer) int { return waitGateUsageExit },
		Deps{},
		&stdout,
		&stderr,
	)
	if status != waitOutcomeCannotFix {
		t.Fatalf(
			"status = %d, want %d; stdout=%s stderr=%s",
			status,
			waitOutcomeCannotFix,
			stdout.String(),
			stderr.String(),
		)
	}
}
