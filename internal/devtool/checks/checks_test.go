package checks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/poll"
)

const (
	testHead  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testMoved = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

type fakeClock struct {
	now time.Time
}

func (c *fakeClock) Now() time.Time { return c.now }

type recordingSleeper struct {
	clock  *fakeClock
	sleeps []time.Duration
	err    error
}

func (s *recordingSleeper) Sleep(ctx context.Context, delay time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.sleeps = append(s.sleeps, delay)
	if s.err != nil {
		return s.err
	}
	s.clock.now = s.clock.now.Add(delay)
	return nil
}

type ghReply struct {
	stdout string
	err    error
}

type fakeGH struct {
	refReplies        []ghReply
	rulesReplies      []ghReply
	checksReplies     []ghReply
	refFallback       *ghReply
	rulesFallback     *ghReply
	checksFallback    *ghReply
	pullStackFallback *ghReply
	stackBaseFallback *ghReply
	calls             []string
}

func (g *fakeGH) Run(_ context.Context, args ...string) (string, error) {
	call := strings.Join(args, " ")
	g.calls = append(g.calls, call)
	switch {
	case len(args) >= 2 && args[0] == "pr" && args[1] == "view":
		return g.next(&g.refReplies, g.refFallback, call)
	case len(args) >= 2 && args[0] == "api" && strings.Contains(args[1], "/rules/branches/"):
		return g.next(&g.rulesReplies, g.rulesFallback, call)
	case len(args) >= 2 && args[0] == "api" && strings.Contains(args[1], "/pulls/"):
		if g.pullStackFallback != nil {
			return g.pullStackFallback.stdout, g.pullStackFallback.err
		}
		return `{"stack":null}`, nil
	case len(args) >= 2 && args[0] == "api" && strings.Contains(args[1], "/stacks/"):
		if g.stackBaseFallback != nil {
			return g.stackBaseFallback.stdout, g.stackBaseFallback.err
		}
		return "", errors.New("unexpected gh call: " + call)
	case len(args) >= 2 && args[0] == "pr" && args[1] == "checks":
		return g.next(&g.checksReplies, g.checksFallback, call)
	default:
		return "", errors.New("unexpected gh call: " + call)
	}
}

func (g *fakeGH) next(replies *[]ghReply, fallback *ghReply, call string) (string, error) {
	if len(*replies) > 0 {
		reply := (*replies)[0]
		*replies = (*replies)[1:]
		return reply.stdout, reply.err
	}
	if fallback != nil {
		return fallback.stdout, fallback.err
	}
	return "", errors.New("unexpected gh call: " + call)
}

func checksJSON(entries ...string) string {
	return "[" + strings.Join(entries, ",") + "]"
}

func checkEntry(name, bucket, startedAt string) string {
	if startedAt == "" {
		return `{"name":` + quote(name) + `,"bucket":` + quote(bucket) + `}`
	}
	return `{"name":` + quote(name) + `,"bucket":` + quote(bucket) + `,"startedAt":` + quote(startedAt) + `}`
}

func quote(value string) string {
	data, _ := json.Marshal(value)
	return string(data)
}

func refReply(head, base string) ghReply {
	return refReplyWithState(head, base, "OPEN")
}

func refReplyWithState(head, base, state string) ghReply {
	return ghReply{stdout: `{"headRefOid":` + quote(head) + `,"baseRefName":` + quote(base) +
		`,"state":` + quote(state) + `}`}
}

func rulesReplyFor(contexts ...string) ghReply {
	entries := make([]string, len(contexts))
	for index, check := range contexts {
		entries[index] = `{"context":` + quote(check) + `}`
	}
	return ghReply{stdout: `[[{"type":"required_status_checks","parameters":{"required_status_checks":[` +
		strings.Join(entries, ",") + `]}}]]`}
}

func newWaitHarness() (*fakeGH, *fakeClock, *recordingSleeper) {
	ref := refReply(testHead, "main")
	rules := rulesReplyFor("lint")
	fake := &fakeGH{refFallback: &ref, rulesFallback: &rules}
	clock := &fakeClock{now: time.Unix(1000, 0)}
	sleeper := &recordingSleeper{clock: clock}
	return fake, clock, sleeper
}

func runWait(
	t *testing.T,
	options Options,
	fake *fakeGH,
	clock *fakeClock,
	sleeper *recordingSleeper,
) (int, string, string) {
	t.Helper()
	if options.PullRequest == 0 {
		options.PullRequest = 42
	}
	if options.HeadSHA == "" {
		options.HeadSHA = testHead
	}
	if options.Timeout == 0 {
		options.Timeout = 3600 * time.Second
	}
	if options.Interval == 0 {
		options.Interval = 30 * time.Second
	}
	if options.MaxBackoff == 0 {
		options.MaxBackoff = 120 * time.Second
	}
	if clock == nil {
		clock = &fakeClock{now: time.Unix(1000, 0)}
	}
	if sleeper == nil {
		sleeper = &recordingSleeper{clock: clock}
	}
	var stdout, stderr bytes.Buffer
	status := Wait(
		context.Background(),
		options,
		Deps{GH: fake, Clock: clock, Sleeper: sleeper},
		&stdout,
		&stderr,
	)
	return status, stdout.String(), stderr.String()
}

func allPass() ghReply {
	return ghReply{stdout: checksJSON(checkEntry("lint", "pass", ""))}
}

func TestWaitPass(t *testing.T) {
	t.Run("passes on first poll and reads ref rules and all checks", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.checksReplies = []ghReply{allPass()}

		status, stdout, stderr := runWait(t, Options{}, fake, clock, sleeper)

		if status != 0 || stderr != "" {
			t.Fatalf("status/stderr = %d/%q, want 0/empty", status, stderr)
		}
		if stdout != "checks: all pass at "+testHead+"\n" {
			t.Fatalf("stdout = %q", stdout)
		}
		wantCalls := []string{
			"pr view 42 --json headRefOid,baseRefName,state",
			"api repos/{owner}/{repo}/pulls/42",
			"api repos/{owner}/{repo}/rules/branches/main --paginate --slurp",
			"pr checks 42 --json name,bucket,startedAt",
			"pr view 42 --json headRefOid,baseRefName,state",
			"api repos/{owner}/{repo}/pulls/42",
		}
		if diff := cmp.Diff(wantCalls, fake.calls); diff != "" {
			t.Fatalf("calls (-want +got):\n%s", diff)
		}
		for _, call := range fake.calls {
			if strings.Contains(call, "--required") {
				t.Errorf("calls = %v, want no --required", fake.calls)
			}
		}
	})

	t.Run("stacked PR reads rules for the trunk base not the parent branch", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		parentRef := refReply(testHead, "feat-parent")
		stackLookup := ghReply{stdout: `{"stack":{"number":900}}`}
		stackBase := ghReply{stdout: `{"base":{"ref":"main"}}`}
		fake.refFallback = &parentRef
		fake.pullStackFallback = &stackLookup
		fake.stackBaseFallback = &stackBase
		fake.checksReplies = []ghReply{allPass()}

		status, stdout, stderr := runWait(t, Options{}, fake, clock, sleeper)

		if status != 0 || stderr != "" {
			t.Fatalf("status/stderr = %d/%q, want 0/empty", status, stderr)
		}
		if stdout != "checks: all pass at "+testHead+"\n" {
			t.Fatalf("stdout = %q", stdout)
		}
		ruleCalls := 0
		for _, call := range fake.calls {
			if strings.Contains(call, "/rules/branches/") {
				ruleCalls++
				if call != "api repos/{owner}/{repo}/rules/branches/main --paginate --slurp" {
					t.Errorf("rules call = %q, want the trunk base main", call)
				}
			}
		}
		if ruleCalls != 1 {
			t.Errorf("rules calls = %d, want 1", ruleCalls)
		}
	})

	t.Run("waits for pending required check and caches rules context", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.checksReplies = []ghReply{
			{stdout: checksJSON(checkEntry("lint", "pending", ""))},
			allPass(),
		}

		status, stdout, stderr := runWait(t, Options{Interval: time.Second}, fake, clock, sleeper)

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr %q", status, stderr)
		}
		if !strings.Contains(stderr, "checks pending; retrying in 1s") {
			t.Errorf("stderr = %q", stderr)
		}
		if stdout != "checks: all pass at "+testHead+"\n" {
			t.Errorf("stdout = %q", stdout)
		}
		if diff := cmp.Diff([]time.Duration{time.Second}, sleeper.sleeps, cmpopts.EquateEmpty()); diff != "" {
			t.Errorf("sleeps (-want +got):\n%s", diff)
		}
		ruleCalls := 0
		for _, call := range fake.calls {
			if strings.Contains(call, "/rules/branches/") {
				ruleCalls++
			}
		}
		if ruleCalls != 1 {
			t.Errorf("rules calls = %d, want 1 cached", ruleCalls)
		}
	})
}

func TestWaitAdvisory(t *testing.T) {
	t.Run("advisory failure is reported on the success line", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.checksReplies = []ghReply{{stdout: checksJSON(
			checkEntry("lint", "pass", ""),
			checkEntry("codecov/patch", "fail", ""),
		)}}

		status, stdout, stderr := runWait(t, Options{}, fake, clock, sleeper)

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr %q", status, stderr)
		}
		want := "checks: required checks pass at " + testHead + "; advisory: codecov/patch=fail\n"
		if stdout != want {
			t.Fatalf("stdout = %q, want %q", stdout, want)
		}
	})

	t.Run("advisory cancel is reported as advisory", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.checksReplies = []ghReply{{stdout: checksJSON(
			checkEntry("lint", "pass", ""),
			checkEntry("codecov/patch", "cancel", ""),
		)}}

		status, stdout, _ := runWait(t, Options{}, fake, clock, sleeper)

		if status != 0 || stdout != "checks: required checks pass at "+testHead+"; advisory: codecov/patch=cancel\n" {
			t.Fatalf("status/stdout = %d/%q", status, stdout)
		}
	})

	t.Run("advisory pending waits in default mode", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.checksReplies = []ghReply{
			{stdout: checksJSON(
				checkEntry("lint", "pass", ""),
				checkEntry("mutation (changed lines)", "pending", ""),
			)},
			{stdout: checksJSON(
				checkEntry("lint", "pass", ""),
				checkEntry("mutation (changed lines)", "pass", ""),
			)},
		}

		status, stdout, stderr := runWait(t, Options{}, fake, clock, sleeper)

		if status != 0 || stdout != "checks: all pass at "+testHead+"\n" {
			t.Fatalf("status/stdout = %d/%q; stderr %q", status, stdout, stderr)
		}
		if !strings.Contains(stderr, "checks pending; retrying in 30s") {
			t.Errorf("stderr = %q, want pending diagnostic", stderr)
		}
	})

	t.Run("required-only ignores advisory pending and failures", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.checksReplies = []ghReply{{stdout: checksJSON(
			checkEntry("lint", "pass", ""),
			checkEntry("mutation (changed lines)", "pending", ""),
			checkEntry("codecov/patch", "fail", ""),
		)}}

		status, stdout, stderr := runWait(
			t,
			Options{RequiredOnly: true},
			fake,
			clock,
			sleeper,
		)

		if status != 0 || stderr != "" {
			t.Fatalf("status/stderr = %d/%q", status, stderr)
		}
		if stdout != "checks: required checks pass at "+testHead+"\n" {
			t.Fatalf("stdout = %q", stdout)
		}
		if strings.Contains(stdout, "advisory:") {
			t.Errorf("stdout = %q, want no advisory", stdout)
		}
	})
}

func TestWaitFailure(t *testing.T) {
	t.Run("failed required check ends without sleeping", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.rulesFallback = nil
		fake.rulesReplies = []ghReply{rulesReplyFor("lint", "test")}
		fake.checksReplies = []ghReply{{stdout: checksJSON(
			checkEntry("lint", "fail", ""),
			checkEntry("test", "cancel", ""),
		)}}

		status, stdout, stderr := runWait(t, Options{}, fake, clock, sleeper)

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want empty", stdout)
		}
		if !strings.Contains(stderr, "a check failed at "+testHead+": lint,test") {
			t.Errorf("stderr = %q", stderr)
		}
		if len(sleeper.sleeps) != 0 {
			t.Errorf("sleeps = %v, want none", sleeper.sleeps)
		}
	})

	t.Run("required failure wins over pending required check", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.rulesFallback = nil
		fake.rulesReplies = []ghReply{rulesReplyFor("lint", "test")}
		fake.checksReplies = []ghReply{{stdout: checksJSON(
			checkEntry("lint", "fail", ""),
			checkEntry("test", "pending", ""),
		)}}

		status, _, stderr := runWait(t, Options{}, fake, clock, sleeper)

		if status != 1 || !strings.Contains(stderr, "a check failed at "+testHead+": lint") {
			t.Fatalf("status/stderr = %d/%q", status, stderr)
		}
	})
}

func TestWaitRequiredOnlyPending(t *testing.T) {
	t.Run("pending required check retries", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.checksReplies = []ghReply{
			{stdout: checksJSON(checkEntry("lint", "pending", ""))},
			allPass(),
		}

		status, stdout, stderr := runWait(
			t,
			Options{RequiredOnly: true, Interval: time.Second},
			fake,
			clock,
			sleeper,
		)

		if status != 0 || stdout != "checks: required checks pass at "+testHead+"\n" {
			t.Fatalf("status/stdout = %d/%q; stderr %q", status, stdout, stderr)
		}
		if !strings.Contains(stderr, "checks pending; retrying in 1s") {
			t.Errorf("stderr = %q", stderr)
		}
		if diff := cmp.Diff([]time.Duration{time.Second}, sleeper.sleeps, cmpopts.EquateEmpty()); diff != "" {
			t.Errorf("sleeps (-want +got):\n%s", diff)
		}
	})
}

func TestWaitLatestSelection(t *testing.T) {
	t.Run("superseded canceled run is ignored in favor of newer pass", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.checksReplies = []ghReply{{stdout: checksJSON(
			checkEntry("lint", "cancel", "2026-12-17T18:00:00Z"),
			checkEntry("lint", "pass", "2026-12-17T19:00:00Z"),
		)}}

		status, stdout, stderr := runWait(t, Options{}, fake, clock, sleeper)

		if status != 0 || stdout != "checks: all pass at "+testHead+"\n" {
			t.Fatalf("status/stdout = %d/%q; stderr %q", status, stdout, stderr)
		}
	})

	t.Run("empty startedAt is newest", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.checksReplies = []ghReply{{stdout: checksJSON(
			checkEntry("lint", "pass", "2026-12-17T19:00:00Z"),
			checkEntry("lint", "pending", ""),
		)}}

		status, _, stderr := runWait(t, Options{Interval: time.Second, Timeout: time.Second}, fake, clock, sleeper)

		if status != 1 || !strings.Contains(stderr, "checks pending") {
			t.Fatalf("status/stderr = %d/%q, want pending", status, stderr)
		}
	})

	t.Run("equal startedAt keeps later entry", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.checksReplies = []ghReply{{stdout: checksJSON(
			checkEntry("lint", "fail", "2026-12-17T19:00:00Z"),
			checkEntry("lint", "pass", "2026-12-17T19:00:00Z"),
		)}}

		status, stdout, _ := runWait(t, Options{}, fake, clock, sleeper)

		if status != 0 || stdout != "checks: all pass at "+testHead+"\n" {
			t.Fatalf("status/stdout = %d/%q", status, stdout)
		}
	})
}

func TestWaitHeadBinding(t *testing.T) {
	t.Run("stops when the PR head moves during the wait", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.checksReplies = []ghReply{allPass()}
		fake.refReplies = []ghReply{refReply(testHead, "main"), refReply(testMoved, "main")}

		status, stdout, stderr := runWait(t, Options{}, fake, clock, sleeper)

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(stderr, "head moved from "+testHead+" to "+testMoved) {
			t.Errorf("stderr = %q", stderr)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want empty", stdout)
		}
		if len(sleeper.sleeps) != 0 {
			t.Errorf("sleeps = %v, want none after head movement", sleeper.sleeps)
		}
	})

	t.Run("refuses a head that does not match the requested commit", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.refReplies = []ghReply{refReply(testMoved, "main")}

		status, stdout, stderr := runWait(t, Options{}, fake, clock, sleeper)

		if status != 1 || !strings.Contains(stderr, "head is "+testMoved+", not "+testHead) {
			t.Fatalf("status/stderr = %d/%q", status, stderr)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want empty", stdout)
		}
		wantCalls := []string{
			"pr view 42 --json headRefOid,baseRefName,state",
			"api repos/{owner}/{repo}/pulls/42",
		}
		if diff := cmp.Diff(wantCalls, fake.calls); diff != "" {
			t.Errorf("calls (-want +got):\n%s", diff)
		}
	})

	t.Run("transient ref read failure retries with backoff", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.checksReplies = []ghReply{allPass()}
		fake.refReplies = []ghReply{
			{err: errors.New("HTTP 502: Bad Gateway")},
			refReply(testHead, "main"),
			refReply(testHead, "main"),
		}

		status, stdout, stderr := runWait(t, Options{Interval: time.Second}, fake, clock, sleeper)

		if status != 0 || stdout != "checks: all pass at "+testHead+"\n" {
			t.Fatalf("status/stdout = %d/%q; stderr %q", status, stdout, stderr)
		}
		if !strings.Contains(stderr, "could not read the head or base of PR #42; retrying in 1s") {
			t.Errorf("stderr = %q", stderr)
		}
		if diff := cmp.Diff([]time.Duration{time.Second}, sleeper.sleeps, cmpopts.EquateEmpty()); diff != "" {
			t.Errorf("sleeps (-want +got):\n%s", diff)
		}
	})

	t.Run("stack lookup failure retries then times out", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		lookupFailure := ghReply{err: errors.New("HTTP 502: Bad Gateway")}
		fake.pullStackFallback = &lookupFailure

		status, _, stderr := runWait(t, Options{Timeout: time.Second, Interval: time.Second}, fake, clock, sleeper)

		if status != 1 ||
			!strings.Contains(stderr, "could not read the head or base of PR #42; retrying in 1s") ||
			!strings.Contains(stderr, "timed out after 1s") {
			t.Fatalf("status/stderr = %d/%q", status, stderr)
		}
	})

	t.Run("empty head is a read failure", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		emptyHead := ghReply{stdout: `{"headRefOid":"","baseRefName":"main","state":"OPEN"}`}
		fake.refFallback = &emptyHead

		status, _, stderr := runWait(t, Options{Timeout: time.Second, Interval: time.Second}, fake, clock, sleeper)

		if status != 1 || !strings.Contains(stderr, "timed out after 1s") {
			t.Fatalf("status/stderr = %d/%q", status, stderr)
		}
	})

	t.Run("empty base branch is a read failure", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		emptyBase := ghReply{stdout: `{"headRefOid":"` + testHead + `","baseRefName":"","state":"OPEN"}`}
		fake.refFallback = &emptyBase

		status, _, stderr := runWait(t, Options{Timeout: time.Second, Interval: time.Second}, fake, clock, sleeper)

		if status != 1 || !strings.Contains(stderr, "timed out after 1s") {
			t.Fatalf("status/stderr = %d/%q", status, stderr)
		}
	})

	t.Run("ref read error after checks retries", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.checksReplies = []ghReply{allPass(), allPass()}
		fake.refReplies = []ghReply{
			refReply(testHead, "main"),
			{err: errors.New("HTTP 503: Unavailable")},
			refReply(testHead, "main"),
			refReply(testHead, "main"),
		}

		status, stdout, stderr := runWait(t, Options{Interval: time.Second}, fake, clock, sleeper)

		if status != 0 || stdout != "checks: all pass at "+testHead+"\n" {
			t.Fatalf("status/stdout = %d/%q; stderr %q", status, stdout, stderr)
		}
		if !strings.Contains(stderr, "could not read the head or base of PR #42 after reading checks; retrying in 1s") {
			t.Errorf("stderr = %q", stderr)
		}
		if diff := cmp.Diff([]time.Duration{time.Second}, sleeper.sleeps, cmpopts.EquateEmpty()); diff != "" {
			t.Errorf("sleeps (-want +got):\n%s", diff)
		}
	})
}

func TestWaitBackoffAndTimeout(t *testing.T) {
	t.Run("checks read failures back off exponentially", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		failure := ghReply{err: errors.New("HTTP 500: Internal Server Error")}
		fake.checksReplies = []ghReply{failure, failure, failure, failure, allPass()}

		status, stdout, stderr := runWait(
			t,
			Options{Interval: time.Second, MaxBackoff: 3 * time.Second},
			fake,
			clock,
			sleeper,
		)

		if status != 0 || stdout != "checks: all pass at "+testHead+"\n" {
			t.Fatalf("status/stdout = %d/%q; stderr %q", status, stdout, stderr)
		}
		want := []time.Duration{time.Second, 2 * time.Second, 3 * time.Second, 3 * time.Second}
		if diff := cmp.Diff(want, sleeper.sleeps); diff != "" {
			t.Errorf("sleeps (-want +got):\n%s", diff)
		}
		for _, wantMessage := range []string{
			"checks read failed (checks error); retrying in 1s",
			"retrying in 2s",
			"retrying in 3s",
		} {
			if !strings.Contains(stderr, wantMessage) {
				t.Errorf("stderr = %q, want %q", stderr, wantMessage)
			}
		}
	})

	t.Run("pending resets backoff before an error", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.checksReplies = []ghReply{
			{err: errors.New("transient")},
			{stdout: checksJSON(checkEntry("lint", "pending", ""))},
			{err: errors.New("transient again")},
			allPass(),
		}

		status, _, stderr := runWait(
			t,
			Options{Interval: time.Second, MaxBackoff: 10 * time.Second},
			fake,
			clock,
			sleeper,
		)

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr %q", status, stderr)
		}
		want := []time.Duration{time.Second, time.Second, time.Second}
		if diff := cmp.Diff(want, sleeper.sleeps); diff != "" {
			t.Errorf("sleeps (-want +got):\n%s", diff)
		}
	})

	t.Run("pending checks time out at the deadline", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		checks := ghReply{stdout: checksJSON(checkEntry("lint", "pending", ""))}
		fake.checksFallback = &checks

		status, _, stderr := runWait(
			t,
			Options{Timeout: 5 * time.Second, Interval: 30 * time.Second},
			fake,
			clock,
			sleeper,
		)

		if status != 1 || !strings.Contains(stderr, "timed out after 5s") {
			t.Fatalf("status/stderr = %d/%q", status, stderr)
		}
		want := []time.Duration{5 * time.Second}
		if diff := cmp.Diff(want, sleeper.sleeps); diff != "" {
			t.Errorf("sleeps (-want +got):\n%s", diff)
		}
	})

	t.Run("timeout expires while sleeping", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		failure := ghReply{err: errors.New("HTTP 500")}
		fake.checksFallback = &failure

		status, _, stderr := runWait(
			t,
			Options{Timeout: time.Second, Interval: 5 * time.Second},
			fake,
			clock,
			sleeper,
		)

		if status != 1 || !strings.Contains(stderr, "timed out after 1s") {
			t.Fatalf("status/stderr = %d/%q", status, stderr)
		}
		want := []time.Duration{time.Second}
		if diff := cmp.Diff(want, sleeper.sleeps); diff != "" {
			t.Errorf("sleeps (-want +got):\n%s", diff)
		}
	})
}

func TestWaitReadFailures(t *testing.T) {
	t.Run("malformed checks payload retries then passes", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.checksReplies = []ghReply{{stdout: "not json"}, allPass()}

		status, stdout, stderr := runWait(t, Options{Interval: time.Second}, fake, clock, sleeper)

		if status != 0 || stdout != "checks: all pass at "+testHead+"\n" {
			t.Fatalf("status/stdout = %d/%q; stderr %q", status, stdout, stderr)
		}
		if !strings.Contains(stderr, "checks read failed (checks error); retrying in 1s") {
			t.Errorf("stderr = %q", stderr)
		}
	})

	t.Run("rules API failure retries then passes", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.rulesReplies = []ghReply{{err: errors.New("rules failed")}, rulesReplyFor("lint")}
		fake.checksReplies = []ghReply{allPass()}

		status, stdout, stderr := runWait(t, Options{Interval: time.Second}, fake, clock, sleeper)

		if status != 0 || stdout != "checks: all pass at "+testHead+"\n" {
			t.Fatalf("status/stdout = %d/%q; stderr %q", status, stdout, stderr)
		}
		if !strings.Contains(stderr, "checks read failed") {
			t.Errorf("stderr = %q", stderr)
		}
	})

	t.Run("empty required contexts is an error not a pass", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		empty := ghReply{stdout: `[]`}
		fake.rulesFallback = &empty

		status, stdout, stderr := runWait(
			t,
			Options{Timeout: time.Second, Interval: time.Second},
			fake,
			clock,
			sleeper,
		)

		if status != 1 || stdout != "" || !strings.Contains(stderr, "timed out after 1s") {
			t.Fatalf("status/stdout/stderr = %d/%q/%q", status, stdout, stderr)
		}
	})

	t.Run("read failure then timeout", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		failure := ghReply{err: errors.New("HTTP 500: Internal Server Error")}
		fake.checksFallback = &failure

		status, _, stderr := runWait(
			t,
			Options{Timeout: time.Second, Interval: time.Second},
			fake,
			clock,
			sleeper,
		)

		if status != 1 || !strings.Contains(stderr, "timed out after 1s") {
			t.Fatalf("status/stderr = %d/%q", status, stderr)
		}
	})

	t.Run("sleeper failure ends the wait", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.checksReplies = []ghReply{{stdout: checksJSON(checkEntry("lint", "pending", ""))}}
		sleeper.err = errors.New("sleep canceled")

		status, _, _ := runWait(t, Options{Interval: time.Second}, fake, clock, sleeper)

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
	})
}

func TestWaitDefaults(t *testing.T) {
	dir := t.TempDir()
	write := filepath.Join(dir, "gh")
	if err := os.WriteFile(write, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	t.Setenv("PATH", dir)
	var stdout, stderr bytes.Buffer
	status := Wait(
		nil, //nolint:staticcheck // nil context exercises the default-seam branch
		Options{PullRequest: 42, HeadSHA: testHead, Timeout: 0},
		Deps{},
		&stdout,
		&stderr,
	)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
}

func TestWaitNilSleeperUsesRealSleeper(t *testing.T) {
	fake, _, _ := newWaitHarness()
	checks := ghReply{stdout: checksJSON(checkEntry("lint", "pending", ""))}
	fake.checksFallback = &checks
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	var stdout, stderr bytes.Buffer
	status := Wait(
		ctx,
		Options{
			PullRequest: 42,
			HeadSHA:     testHead,
			Timeout:     time.Hour,
			Interval:    time.Hour,
			MaxBackoff:  time.Hour,
		},
		Deps{GH: fake},
		&stdout,
		&stderr,
	)
	if status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if !strings.Contains(stderr.String(), "checks pending") {
		t.Errorf("stderr = %q, want the pending retry line", stderr.String())
	}
}

func TestDefaultDeps(t *testing.T) {
	deps := DefaultDeps()
	if deps.GH == nil || deps.Clock == nil || deps.Sleeper == nil {
		t.Fatalf("DefaultDeps() = %+v, want non-nil production seams", deps)
	}
	filled := (Deps{}).withDefaults()
	if filled.GH == nil || filled.Clock == nil || filled.Sleeper == nil {
		t.Fatalf("withDefaults(Deps{}) = %+v, want non-nil production seams", filled)
	}
}

func TestReadRefErrorPropagation(t *testing.T) {
	sentinel := errors.New("head read failed")
	fake := &fakeGH{refFallback: &ghReply{err: sentinel}}
	deadline := poll.NewDeadline(nil, time.Minute)
	if _, err := readRef(context.Background(), fake, deadline, 42); !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want the head read error", err)
	}
}

func TestReadRefNormalizesAndValidatesRef(t *testing.T) {
	deadline := poll.NewDeadline(nil, time.Minute)
	t.Run("strips line breaks and lowercases the head", func(t *testing.T) {
		fake := &fakeGH{refFallback: &ghReply{
			stdout: `{"headRefOid":"ABCDEF\r\n","baseRefName":"Release/1.0\r\n","state":"OPEN"}`,
		}}
		ref, err := readRef(context.Background(), fake, deadline, 42)
		if err != nil {
			t.Fatalf("readRef: %v", err)
		}
		if ref.State != "OPEN" || ref.HeadSHA != "abcdef" || ref.BaseRef != "Release/1.0" {
			t.Fatalf("ref = %+v, want state OPEN, head abcdef, and base Release/1.0", ref)
		}
	})

	t.Run("empty state is rejected", func(t *testing.T) {
		fake := &fakeGH{refFallback: &ghReply{
			stdout: `{"headRefOid":"` + testHead + `","baseRefName":"main","state":""}`,
		}}
		if _, err := readRef(
			context.Background(),
			fake,
			deadline,
			42,
		); err == nil ||
			err.Error() != "empty state" {
			t.Fatalf("err = %v, want empty state", err)
		}
	})

	t.Run("empty base branch is rejected", func(t *testing.T) {
		fake := &fakeGH{refFallback: &ghReply{
			stdout: `{"headRefOid":"` + testHead + `","baseRefName":"","state":"OPEN"}`,
		}}
		if _, err := readRef(
			context.Background(),
			fake,
			deadline,
			42,
		); err == nil ||
			err.Error() != "empty base branch" {
			t.Fatalf("err = %v, want empty base branch", err)
		}
	})
}

func TestWaitStopsWhenPRNotOpen(t *testing.T) {
	for _, state := range []string{"CLOSED", "MERGED", "UNEXPECTED"} {
		t.Run(state+" before checks", func(t *testing.T) {
			fake, clock, sleeper := newWaitHarness()
			ref := refReplyWithState(testHead, "main", state)
			fake.refFallback = &ref

			status, stdout, stderr := runWait(t, Options{}, fake, clock, sleeper)

			if status != 1 {
				t.Fatalf("status = %d, want 1; stderr %q", status, stderr)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want empty", stdout)
			}
			if !strings.Contains(stderr, "PR #42 is "+state+", not OPEN; stopping") {
				t.Errorf("stderr = %q, want non-OPEN diagnostic", stderr)
			}
			if len(sleeper.sleeps) != 0 {
				t.Errorf("sleeps = %v, want none for a non-OPEN PR", sleeper.sleeps)
			}
			for _, call := range fake.calls {
				if strings.HasPrefix(call, "pr checks ") {
					t.Errorf("checks read for a non-OPEN PR: %q", call)
				}
			}
		})
	}

	t.Run("closed after checks read does not report pass", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.checksReplies = []ghReply{allPass()}
		fake.refReplies = []ghReply{
			refReply(testHead, "main"),
			refReplyWithState(testHead, "main", "CLOSED"),
		}

		status, stdout, stderr := runWait(t, Options{}, fake, clock, sleeper)

		if status != 1 {
			t.Fatalf("status = %d, want 1; stderr %q", status, stderr)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want empty", stdout)
		}
		if !strings.Contains(stderr, "PR #42 is CLOSED, not OPEN; stopping") {
			t.Errorf("stderr = %q, want non-OPEN diagnostic", stderr)
		}
		if len(sleeper.sleeps) != 0 {
			t.Errorf("sleeps = %v, want none", sleeper.sleeps)
		}
	})

	t.Run("empty state is a read failure", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		emptyState := ghReply{stdout: `{"headRefOid":"` + testHead +
			`","baseRefName":"main","state":""}`}
		fake.refFallback = &emptyState

		status, stdout, stderr := runWait(
			t,
			Options{Timeout: time.Second, Interval: time.Second},
			fake,
			clock,
			sleeper,
		)

		if status != 1 || stdout != "" {
			t.Fatalf("status/stdout = %d/%q, want 1/empty", status, stdout)
		}
		if !strings.Contains(stderr, "could not read the head or base of PR #42; retrying in 1s") ||
			!strings.Contains(stderr, "timed out after 1s") {
			t.Errorf("stderr = %q, want read failure and timeout", stderr)
		}
		for _, call := range fake.calls {
			if strings.HasPrefix(call, "pr checks ") {
				t.Errorf("checks read with an empty PR state: %q", call)
			}
		}
	})
}

func TestWaitForHeadReturnsNoRefWhenRetryStops(t *testing.T) {
	fake := &fakeGH{refFallback: &ghReply{err: errors.New("head down")}}
	clock := &fakeClock{now: time.Unix(1000, 0)}
	var stdout, stderr bytes.Buffer
	w := &waiter{
		ctx: context.Background(),
		options: Options{
			PullRequest: 42,
			HeadSHA:     testHead,
			Timeout:     time.Second,
			Interval:    time.Second,
			MaxBackoff:  time.Second,
		},
		runner:   fake,
		monitor:  NewMonitor(fake),
		sleeper:  &recordingSleeper{clock: clock},
		stdout:   &stdout,
		stderr:   &stderr,
		headSHA:  testHead,
		baseRef:  "",
		deadline: poll.NewDeadline(clock, time.Second),
		backoff:  poll.NewBackoff(time.Second, time.Second),
	}

	ref, ok := w.waitForHead()

	if ok || ref != (gh.PullRequestRef{}) {
		t.Fatalf("waitForHead = (%+v, %t), want zero ref and false", ref, ok)
	}
}

func TestWaitForHeadRefusesBaseMovement(t *testing.T) {
	fake := &fakeGH{refReplies: []ghReply{refReply(testHead, "release/1.0")}}
	clock := &fakeClock{now: time.Unix(1000, 0)}
	var stdout, stderr bytes.Buffer
	w := &waiter{
		ctx: context.Background(),
		options: Options{
			PullRequest: 42,
			HeadSHA:     testHead,
			Timeout:     time.Second,
			Interval:    time.Second,
			MaxBackoff:  time.Second,
		},
		runner:   fake,
		monitor:  NewMonitor(fake),
		sleeper:  &recordingSleeper{clock: clock},
		stdout:   &stdout,
		stderr:   &stderr,
		headSHA:  testHead,
		baseRef:  "main",
		deadline: poll.NewDeadline(clock, time.Second),
		backoff:  poll.NewBackoff(time.Second, time.Second),
	}

	ref, ok := w.waitForHead()

	if ok || ref != (gh.PullRequestRef{}) {
		t.Fatalf("waitForHead = (%+v, %t), want zero ref and false", ref, ok)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	if !strings.Contains(stderr.String(), "base moved from main to release/1.0") {
		t.Errorf("stderr = %q, want base movement diagnostic", stderr.String())
	}
}

func TestSettleRefusesBaseMovement(t *testing.T) {
	fake := &fakeGH{refReplies: []ghReply{refReply(testHead, "release/1.0")}}
	clock := &fakeClock{now: time.Unix(1000, 0)}
	var stdout, stderr bytes.Buffer
	w := &waiter{
		ctx: context.Background(),
		options: Options{
			PullRequest: 42,
			HeadSHA:     testHead,
			Timeout:     time.Second,
			Interval:    time.Second,
			MaxBackoff:  time.Second,
		},
		runner:   fake,
		monitor:  NewMonitor(fake),
		sleeper:  &recordingSleeper{clock: clock},
		stdout:   &stdout,
		stderr:   &stderr,
		headSHA:  testHead,
		baseRef:  "main",
		deadline: poll.NewDeadline(clock, time.Second),
		backoff:  poll.NewBackoff(time.Second, time.Second),
	}

	retry, passed := w.settle(verdict{kind: verdictPass})

	if retry || passed {
		t.Fatalf("settle = (%t, %t), want false, false", retry, passed)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	if !strings.Contains(stderr.String(), "base moved from main to release/1.0") {
		t.Errorf("stderr = %q, want base movement diagnostic", stderr.String())
	}
}

func TestChecksVerdictRequiredOnlyOmitsAdvisory(t *testing.T) {
	fake := &fakeGH{
		rulesFallback: &ghReply{stdout: rulesReplyFor("lint").stdout},
		checksFallback: &ghReply{stdout: checksJSON(
			checkEntry("lint", "pass", ""),
			checkEntry("codecov/patch", "fail", ""),
		)},
	}
	got := checksVerdict(
		context.Background(),
		Options{PullRequest: 42, RequiredOnly: true},
		NewMonitor(fake),
		gh.PullRequestRef{HeadSHA: testHead, BaseRef: "main"},
		poll.NewDeadline(nil, time.Minute),
	)
	if got.kind != verdictPass || len(got.advisory) != 0 || len(got.failed) != 0 {
		t.Fatalf("verdict = %+v, want pass with no advisory or failed names", got)
	}
}

func TestChecksVerdictReadErrors(t *testing.T) {
	deadline := poll.NewDeadline(nil, time.Minute)
	monitor := NewMonitor(&fakeGH{
		checksFallback: &ghReply{err: errors.New("gh read failed")},
		rulesFallback:  &ghReply{stdout: rulesReplyFor("lint").stdout},
	})
	got := checksVerdict(
		context.Background(),
		Options{PullRequest: 42},
		monitor,
		gh.PullRequestRef{HeadSHA: testHead, BaseRef: "main"},
		deadline,
	)
	if got.kind != verdictError {
		t.Fatalf("kind = %v, want verdictError", got.kind)
	}
}

func TestParseChecks(t *testing.T) {
	t.Run("invalid json returns the syntax error", func(t *testing.T) {
		_, err := parseChecks("not json")
		if err == nil {
			t.Fatal("parseChecks accepted invalid JSON")
		}
		if _, ok := errors.AsType[*json.SyntaxError](err); !ok {
			t.Fatalf("err = %v, want a json syntax error", err)
		}
	})

	t.Run("null payload is unrecognized", func(t *testing.T) {
		_, err := parseChecks("null")
		if err == nil || err.Error() != "unrecognized checks payload" {
			t.Fatalf("err = %v, want unrecognized checks payload", err)
		}
	})

	t.Run("missing fields report the field name", func(t *testing.T) {
		if _, err := parseChecks(`[{"bucket":"pass"}]`); err == nil || err.Error() != "missing name" {
			t.Fatalf("missing name err = %v", err)
		}
		if _, err := parseChecks(`[{"name":"test"}]`); err == nil || err.Error() != "missing bucket" {
			t.Fatalf("missing bucket err = %v", err)
		}
	})

	t.Run("unrecognized bucket is rejected", func(t *testing.T) {
		_, err := parseChecks(`[{"name":"test","bucket":"weird"}]`)
		if err == nil || err.Error() != "unrecognized check bucket" {
			t.Fatalf("err = %v, want unrecognized check bucket", err)
		}
	})

	t.Run("non-string startedAt is rejected", func(t *testing.T) {
		if _, err := parseChecks(`[{"name":"test","bucket":"pass","startedAt":5}]`); err == nil {
			t.Fatal("parseChecks accepted a non-string startedAt")
		}
	})

	t.Run("preserves startedAt", func(t *testing.T) {
		parsed, err := parseChecks(`[{"name":"test","bucket":"pass","startedAt":"2026-12-17T19:00:00Z"}]`)
		if err != nil {
			t.Fatalf("parseChecks: %v", err)
		}
		if len(parsed) != 1 || parsed[0].StartedAt != "2026-12-17T19:00:00Z" {
			t.Fatalf("parsed = %+v, want the startedAt value", parsed)
		}
	})

	t.Run("null and missing startedAt become empty", func(t *testing.T) {
		parsed, err := parseChecks(checksJSON(
			checkEntry("null-start", "pass", ""),
			`{"name":"explicit-null","bucket":"pass","startedAt":null}`,
		))
		if err != nil {
			t.Fatalf("parseChecks: %v", err)
		}
		if len(parsed) != 2 || parsed[0].StartedAt != "" || parsed[1].StartedAt != "" {
			t.Fatalf("parsed = %+v, want empty startedAt", parsed)
		}
	})
}

func TestDecodeRequiredString(t *testing.T) {
	if _, err := decodeRequiredString(
		map[string]json.RawMessage{},
		"name",
	); err == nil ||
		err.Error() != "missing name" {
		t.Fatalf("missing key err = %v, want missing name", err)
	}
	for name, raw := range map[string]json.RawMessage{
		"empty":      json.RawMessage(""),
		"whitespace": json.RawMessage("   "),
		"number":     json.RawMessage("123"),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := decodeRequiredString(map[string]json.RawMessage{"name": raw}, "name")
			if err == nil || err.Error() != "name is not a string" {
				t.Fatalf("err = %v, want name is not a string", err)
			}
		})
	}
	if _, err := decodeRequiredString(map[string]json.RawMessage{"name": json.RawMessage(`"`)}, "name"); err == nil ||
		err.Error() == "name is not a string" {
		t.Fatalf("single quote err = %v, want the JSON parse error", err)
	}
	value, err := decodeRequiredString(map[string]json.RawMessage{"name": json.RawMessage(`"ok"`)}, "name")
	if err != nil || value != "ok" {
		t.Fatalf("valid = %q, %v, want ok", value, err)
	}
}

func TestCandidateSupersedesOlderAndEqual(t *testing.T) {
	if candidateSupersedes("2026-01-01T00:00:00Z", "2026-01-02T00:00:00Z") {
		t.Fatal("older candidate superseded a newer existing check")
	}
	if !candidateSupersedes("2026-01-02T00:00:00Z", "2026-01-02T00:00:00Z") {
		t.Fatal("equal candidate did not supersede the existing check")
	}
}

func TestLatestBucket(t *testing.T) {
	t.Run("returns the latest entry for the named check", func(t *testing.T) {
		runner := gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
			if strings.Join(args, " ") != "pr checks 42 --json name,bucket,startedAt" {
				t.Fatalf("args = %v", args)
			}
			return checksJSON(
				checkEntry("codecov/patch", "fail", "2026-12-17T18:00:00Z"),
				checkEntry("codecov/patch", "pass", "2026-12-17T19:00:00Z"),
				checkEntry("lint", "fail", ""),
			), nil
		})

		bucket, found, err := LatestBucket(context.Background(), runner, 42, "codecov/patch")
		if err != nil {
			t.Fatalf("LatestBucket error = %v", err)
		}
		if !found || bucket != bucketPass {
			t.Fatalf("LatestBucket = (%q, %v), want (%q, true)", bucket, found, bucketPass)
		}
	})

	t.Run("reports a missing check as not found", func(t *testing.T) {
		runner := gh.RunnerFunc(func(context.Context, ...string) (string, error) {
			return checksJSON(checkEntry("lint", "pass", "")), nil
		})

		bucket, found, err := LatestBucket(context.Background(), runner, 42, "codecov/patch")
		if err != nil || found || bucket != "" {
			t.Fatalf("LatestBucket = (%q, %v, %v), want empty, not found, nil", bucket, found, err)
		}
	})

	t.Run("propagates a runner error", func(t *testing.T) {
		runner := gh.RunnerFunc(func(context.Context, ...string) (string, error) {
			return "", errors.New("gh failed")
		})

		bucket, found, err := LatestBucket(context.Background(), runner, 42, "codecov/patch")
		if err == nil || err.Error() != "gh failed" {
			t.Fatalf("LatestBucket error = %v, want gh failed", err)
		}
		if found || bucket != "" {
			t.Fatalf("LatestBucket = (%q, %v), want empty, not found", bucket, found)
		}
	})

	t.Run("propagates a malformed payload error", func(t *testing.T) {
		runner := gh.RunnerFunc(func(context.Context, ...string) (string, error) {
			return "not json", nil
		})

		bucket, found, err := LatestBucket(context.Background(), runner, 42, "codecov/patch")
		if err == nil {
			t.Fatal("LatestBucket error = nil, want parse error")
		}
		if found || bucket != "" {
			t.Fatalf("LatestBucket = (%q, %v), want empty, not found", bucket, found)
		}
	})
}
