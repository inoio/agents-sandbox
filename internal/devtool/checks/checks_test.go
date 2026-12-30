package checks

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
	calls            []string
	headReplies      []ghReply
	allReplies       []ghReply
	requiredReplies  []ghReply
	headFallback     *ghReply
	allFallback      *ghReply
	requiredFallback *ghReply
	lastAll          ghReply
	hasLastAll       bool
	defaultHead      string
}

func (g *fakeGH) Run(_ context.Context, args ...string) (string, error) {
	call := strings.Join(args, " ")
	g.calls = append(g.calls, call)
	switch {
	case len(args) >= 2 && args[0] == "pr" && args[1] == "view":
		reply := g.nextHead()
		return reply.stdout, reply.err
	case len(args) >= 2 && args[0] == "pr" && args[1] == "checks":
		required := slices.Contains(args, "--required")
		if required {
			reply := g.nextRequired()
			return reply.stdout, reply.err
		}
		reply := g.nextAll()
		g.lastAll = reply
		g.hasLastAll = true
		return reply.stdout, reply.err
	default:
		return "", fmt.Errorf("unexpected gh call: %s", call)
	}
}

func (g *fakeGH) nextHead() ghReply {
	if len(g.headReplies) > 0 {
		reply := g.headReplies[0]
		g.headReplies = g.headReplies[1:]
		return reply
	}
	if g.headFallback != nil {
		return *g.headFallback
	}
	return ghReply{stdout: fmt.Sprintf(`{"headRefOid":%q}`, g.defaultHead)}
}

func (g *fakeGH) nextAll() ghReply {
	if len(g.allReplies) > 0 {
		reply := g.allReplies[0]
		g.allReplies = g.allReplies[1:]
		return reply
	}
	if g.allFallback != nil {
		return *g.allFallback
	}
	return ghReply{err: errors.New("unexpected all-checks call")}
}

func (g *fakeGH) nextRequired() ghReply {
	if len(g.requiredReplies) > 0 {
		reply := g.requiredReplies[0]
		g.requiredReplies = g.requiredReplies[1:]
		return reply
	}
	if g.requiredFallback != nil {
		return *g.requiredFallback
	}
	if g.hasLastAll {
		return g.lastAll
	}
	return ghReply{err: errors.New("unexpected required-checks call")}
}

func checksJSON(entries ...string) string {
	return "[" + strings.Join(entries, ",") + "]"
}

func checkEntry(name, bucket, startedAt string) string {
	if startedAt == "" {
		return fmt.Sprintf(`{"name":%q,"bucket":%q}`, name, bucket)
	}
	return fmt.Sprintf(`{"name":%q,"bucket":%q,"startedAt":%q}`, name, bucket, startedAt)
}

func newWaitHarness() (*fakeGH, *fakeClock, *recordingSleeper) {
	clock := &fakeClock{now: time.Unix(1000, 0)}
	sleeper := &recordingSleeper{clock: clock}
	fake := &fakeGH{defaultHead: testHead}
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

func TestWaitPass(t *testing.T) {
	passAll := ghReply{stdout: checksJSON(checkEntry("lint", "pass", ""))}

	t.Run("passes on the first poll", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.allReplies = []ghReply{passAll}

		status, stdout, stderr := runWait(t, Options{}, fake, clock, sleeper)

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr %q", status, stderr)
		}
		if stdout != "checks: all pass at "+testHead+"\n" {
			t.Errorf("stdout = %q", stdout)
		}
		if len(sleeper.sleeps) != 0 {
			t.Errorf("sleeps = %v, want none", sleeper.sleeps)
		}
		for _, want := range []string{
			"pr view 42 --json headRefOid",
			"pr checks 42 --json name,bucket,startedAt",
			"pr checks 42 --required --json name,bucket,startedAt",
		} {
			if !slices.Contains(fake.calls, want) {
				t.Errorf("calls = %v, want %q", fake.calls, want)
			}
		}
		if slices.Contains(fake.calls, "pr checks 42 --json name,bucket,startedAt --watch") ||
			strings.Contains(strings.Join(fake.calls, " "), "--watch") {
			t.Errorf("calls = %v, want no --watch", fake.calls)
		}
		if len(fake.calls) != 4 {
			t.Errorf("calls = %v, want head, checks, required, head re-read", fake.calls)
		}
	})

	t.Run("skipping counts as pass", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.allReplies = []ghReply{{stdout: checksJSON(
			checkEntry("lint", "pass", ""),
			checkEntry("docs", "skipping", ""),
		)}}

		status, stdout, _ := runWait(t, Options{}, fake, clock, sleeper)

		if status != 0 {
			t.Fatalf("status = %d, want 0", status)
		}
		if !strings.Contains(stdout, "checks: all pass at "+testHead) {
			t.Errorf("stdout = %q", stdout)
		}
	})
}

func TestWaitAdvisory(t *testing.T) {
	passAll := ghReply{stdout: checksJSON(checkEntry("lint", "pass", ""))}

	t.Run("advisory failure names the advisory check", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.allReplies = []ghReply{{stdout: checksJSON(
			checkEntry("aaa-pass", "pass", ""),
			checkEntry("lint", "pass", ""),
			checkEntry("codecov/patch", "fail", ""),
		)}}
		fake.requiredReplies = []ghReply{passAll}

		status, stdout, stderr := runWait(t, Options{}, fake, clock, sleeper)

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr %q", status, stderr)
		}
		want := "checks: required checks pass at " + testHead + "; advisory: codecov/patch=fail\n"
		if stdout != want {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
		if strings.Contains(stderr, "a check failed") {
			t.Errorf("stderr = %q, want no failure", stderr)
		}
	})

	t.Run("canceled advisory is named and ignored", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.allReplies = []ghReply{{stdout: checksJSON(
			checkEntry("lint", "pass", ""),
			checkEntry("publish", "cancel", ""),
		)}}
		fake.requiredReplies = []ghReply{passAll}

		status, stdout, _ := runWait(t, Options{}, fake, clock, sleeper)

		if status != 0 {
			t.Fatalf("status = %d, want 0", status)
		}
		if !strings.Contains(stdout, "advisory: publish=cancel") {
			t.Errorf("stdout = %q, want canceled advisory named", stdout)
		}
	})

	t.Run("canceled required check fails", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.allReplies = []ghReply{{stdout: checksJSON(checkEntry("lint", "cancel", ""))}}
		fake.requiredReplies = []ghReply{{stdout: checksJSON(checkEntry("lint", "cancel", ""))}}

		status, stdout, stderr := runWait(t, Options{}, fake, clock, sleeper)

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want empty", stdout)
		}
		if !strings.Contains(stderr, "a check failed at "+testHead+": lint") {
			t.Errorf("stderr = %q, want failed check line", stderr)
		}
		if len(sleeper.sleeps) != 0 {
			t.Errorf("sleeps = %v, want no retry after a final failure", sleeper.sleeps)
		}
	})

	t.Run("fail wins over pending", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.allReplies = []ghReply{{stdout: checksJSON(
			checkEntry("slow", "pending", ""),
			checkEntry("test", "fail", ""),
		)}}

		status, _, stderr := runWait(t, Options{}, fake, clock, sleeper)

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(stderr, "a check failed at "+testHead+": test") {
			t.Errorf("stderr = %q", stderr)
		}
	})
}

func TestWaitLatestSelection(t *testing.T) {
	passAll := ghReply{stdout: checksJSON(checkEntry("lint", "pass", ""))}

	t.Run("latest per name wins", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.allReplies = []ghReply{{stdout: checksJSON(
			checkEntry("lint", "cancel", "2026-12-17T18:00:00Z"),
			checkEntry("lint", "pass", "2026-12-17T19:00:00Z"),
		)}}

		status, stdout, stderr := runWait(t, Options{}, fake, clock, sleeper)

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr %q", status, stderr)
		}
		if stdout != "checks: all pass at "+testHead+"\n" {
			t.Errorf("stdout = %q", stdout)
		}
	})

	t.Run("equal non-empty startedAt keeps the later entry", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.allReplies = []ghReply{{stdout: checksJSON(
			checkEntry("lint", "cancel", "2026-12-17T19:00:00Z"),
			checkEntry("lint", "pass", "2026-12-17T19:00:00Z"),
		)}}

		status, stdout, stderr := runWait(t, Options{}, fake, clock, sleeper)

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr %q", status, stderr)
		}
		if stdout != "checks: all pass at "+testHead+"\n" {
			t.Errorf("stdout = %q", stdout)
		}
	})

	t.Run("empty startedAt is newest", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.allReplies = []ghReply{
			{stdout: checksJSON(
				checkEntry("lint", "cancel", "2026-12-17T18:00:00Z"),
				checkEntry("lint", "pending", ""),
			)},
			passAll,
		}

		status, stdout, stderr := runWait(t, Options{}, fake, clock, sleeper)

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr %q", status, stderr)
		}
		if stdout != "checks: all pass at "+testHead+"\n" {
			t.Errorf("stdout = %q", stdout)
		}
		if diff := cmp.Diff([]time.Duration{30 * time.Second}, sleeper.sleeps, cmpopts.EquateEmpty()); diff != "" {
			t.Errorf("sleeps = %v, want one 30s poll (-want +got):\n%s", sleeper.sleeps, diff)
		}
	})

	t.Run("advisory pending waits before passing", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.allReplies = []ghReply{
			{stdout: checksJSON(
				checkEntry("lint", "pass", ""),
				checkEntry("mutation (changed lines)", "pending", ""),
			)},
			{stdout: checksJSON(
				checkEntry("lint", "pass", ""),
				checkEntry("mutation (changed lines)", "pass", ""),
			)},
		}
		fake.requiredReplies = []ghReply{passAll, passAll}

		status, stdout, stderr := runWait(t, Options{}, fake, clock, sleeper)

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr %q", status, stderr)
		}
		if !strings.Contains(stderr, "checks pending; retrying in 30s") {
			t.Errorf("stderr = %q, want pending diagnostic", stderr)
		}
		if stdout != "checks: all pass at "+testHead+"\n" {
			t.Errorf("stdout = %q", stdout)
		}
	})

	t.Run("required check pending during the read retries", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.allReplies = []ghReply{passAll, passAll}
		fake.requiredReplies = []ghReply{
			{stdout: checksJSON(checkEntry("lint", "pending", ""))},
			passAll,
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
			t.Errorf("sleeps = %v, want [1s] (-want +got):\n%s", sleeper.sleeps, diff)
		}
	})
}

func TestWaitRequiredOnly(t *testing.T) {
	t.Run("reads only required checks and skips advisory waits", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.requiredReplies = []ghReply{{stdout: checksJSON(checkEntry("lint", "pass", ""))}}
		fake.allReplies = []ghReply{{stdout: checksJSON(
			checkEntry("lint", "pass", ""),
			checkEntry("mutation (changed lines)", "pending", ""),
		)}}

		status, stdout, stderr := runWait(t, Options{RequiredOnly: true}, fake, clock, sleeper)

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr %q", status, stderr)
		}
		if stdout != "checks: required checks pass at "+testHead+"\n" {
			t.Errorf("stdout = %q", stdout)
		}
		if strings.Contains(stdout, "advisory:") {
			t.Errorf("stdout = %q, want no advisory", stdout)
		}
		if !slices.Contains(fake.calls, "pr checks 42 --required --json name,bucket,startedAt") {
			t.Errorf("calls = %v, want required checks read", fake.calls)
		}
		if slices.Contains(fake.calls, "pr checks 42 --json name,bucket,startedAt") {
			t.Errorf("calls = %v, want no plain checks read", fake.calls)
		}
	})

	t.Run("pending required check retries", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.requiredReplies = []ghReply{
			{stdout: checksJSON(checkEntry("lint", "pending", ""))},
			{stdout: checksJSON(checkEntry("lint", "pass", ""))},
		}

		status, stdout, stderr := runWait(
			t,
			Options{RequiredOnly: true, Interval: time.Second},
			fake,
			clock,
			sleeper,
		)

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr %q", status, stderr)
		}
		if !strings.Contains(stderr, "checks pending; retrying in 1s") {
			t.Errorf("stderr = %q, want pending diagnostic", stderr)
		}
		if stdout != "checks: required checks pass at "+testHead+"\n" {
			t.Errorf("stdout = %q", stdout)
		}
		if diff := cmp.Diff([]time.Duration{time.Second}, sleeper.sleeps, cmpopts.EquateEmpty()); diff != "" {
			t.Errorf("sleeps = %v, want [1s] (-want +got):\n%s", sleeper.sleeps, diff)
		}
		if slices.Contains(fake.calls, "pr checks 42 --json name,bucket,startedAt") {
			t.Errorf("calls = %v, want no plain checks read", fake.calls)
		}
	})
}

func TestWaitHeadBinding(t *testing.T) {
	passAll := ghReply{stdout: checksJSON(checkEntry("test", "pass", ""))}

	t.Run("refuses a different head before reading checks", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.headReplies = []ghReply{{stdout: fmt.Sprintf(`{"headRefOid":%q}`, testMoved)}}
		fake.allReplies = []ghReply{passAll}

		status, stdout, stderr := runWait(t, Options{}, fake, clock, sleeper)

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want empty", stdout)
		}
		if !strings.Contains(stderr, "PR #42 head is "+testMoved+", not "+testHead) {
			t.Errorf("stderr = %q, want head mismatch", stderr)
		}
		for _, call := range fake.calls {
			if strings.Contains(call, "pr checks") {
				t.Errorf("calls = %v, want no checks read for a different head", fake.calls)
			}
		}
	})

	t.Run("stops when the head moves during the wait", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.headReplies = []ghReply{
			{stdout: fmt.Sprintf(`{"headRefOid":%q}`, testHead)},
			{stdout: fmt.Sprintf(`{"headRefOid":%q}`, testMoved)},
		}
		fake.allReplies = []ghReply{passAll}

		status, stdout, stderr := runWait(t, Options{}, fake, clock, sleeper)

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want empty", stdout)
		}
		if !strings.Contains(stderr, "head moved from "+testHead+" to "+testMoved) {
			t.Errorf("stderr = %q, want head moved", stderr)
		}
		if len(sleeper.sleeps) != 0 {
			t.Errorf("sleeps = %v, want no retry after the head moved", sleeper.sleeps)
		}
	})

	t.Run("head re-read failure retries", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.headReplies = []ghReply{
			{stdout: fmt.Sprintf(`{"headRefOid":%q}`, testHead)},
			{err: errors.New("HTTP 502: Bad Gateway")},
		}
		fake.allReplies = []ghReply{passAll, passAll}

		status, stdout, stderr := runWait(t, Options{Interval: time.Second}, fake, clock, sleeper)

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr %q", status, stderr)
		}
		if !strings.Contains(stderr, "could not read the head of PR #42 after reading checks; retrying in 1s") {
			t.Errorf("stderr = %q", stderr)
		}
		if diff := cmp.Diff([]time.Duration{time.Second}, sleeper.sleeps, cmpopts.EquateEmpty()); diff != "" {
			t.Errorf("sleeps = %v, want [1s] (-want +got):\n%s", sleeper.sleeps, diff)
		}
		if stdout != "checks: all pass at "+testHead+"\n" {
			t.Errorf("stdout = %q", stdout)
		}
	})

	t.Run("transient head read failure retries", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.headReplies = []ghReply{{err: errors.New("HTTP 502: Bad Gateway")}}
		fake.allReplies = []ghReply{passAll}

		status, stdout, stderr := runWait(t, Options{Interval: time.Second}, fake, clock, sleeper)

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr %q", status, stderr)
		}
		if !strings.Contains(stderr, "could not read the head of PR #42; retrying in 1s") {
			t.Errorf("stderr = %q", stderr)
		}
		if stdout != "checks: all pass at "+testHead+"\n" {
			t.Errorf("stdout = %q", stdout)
		}
	})

	t.Run("empty head is a read failure", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.headReplies = []ghReply{{stdout: `{"headRefOid":""}`}}
		fake.allReplies = []ghReply{passAll}

		status, _, stderr := runWait(t, Options{Interval: time.Second}, fake, clock, sleeper)

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr %q", status, stderr)
		}
		if !strings.Contains(stderr, "could not read the head of PR #42; retrying") {
			t.Errorf("stderr = %q", stderr)
		}
	})

	t.Run("persistent head read failure times out", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.headFallback = &ghReply{err: errors.New("HTTP 502: Bad Gateway")}

		status, _, stderr := runWait(t, Options{Timeout: time.Second, Interval: time.Second}, fake, clock, sleeper)

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(stderr, "timed out after 1s") {
			t.Errorf("stderr = %q, want timeout", stderr)
		}
		if diff := cmp.Diff([]time.Duration{time.Second}, sleeper.sleeps, cmpopts.EquateEmpty()); diff != "" {
			t.Errorf("sleeps = %v, want [1s] (-want +got):\n%s", sleeper.sleeps, diff)
		}
		for _, call := range fake.calls {
			if strings.Contains(call, "pr checks") {
				t.Errorf("calls = %v, want no checks read after the head read timed out", fake.calls)
			}
		}
	})

	t.Run("head re-read sleep failure returns timeout status", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.headReplies = []ghReply{
			{stdout: fmt.Sprintf(`{"headRefOid":%q}`, testHead)},
			{err: errors.New("HTTP 502: Bad Gateway")},
		}
		fake.allReplies = []ghReply{passAll}
		sleeper.err = errors.New("sleep interrupted")

		status, stdout, stderr := runWait(t, Options{Interval: time.Second}, fake, clock, sleeper)

		if status != 1 {
			t.Fatalf("status = %d, want 1; stdout %q stderr %q", status, stdout, stderr)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want empty", stdout)
		}
		if !strings.Contains(stderr, "after reading checks; retrying in 1s") {
			t.Errorf("stderr = %q, want the head re-read retry line", stderr)
		}
	})
}

func TestWaitBackoffAndTimeout(t *testing.T) {
	passAll := ghReply{stdout: checksJSON(checkEntry("test", "pass", ""))}
	failure := ghReply{err: errors.New("HTTP 500: Internal Server Error")}

	t.Run("transient read failure backs off exponentially", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.allReplies = []ghReply{failure, failure, failure, failure, failure, failure, passAll}

		status, stdout, stderr := runWait(t, Options{Interval: time.Second}, fake, clock, sleeper)

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr %q", status, stderr)
		}
		if !strings.Contains(stderr, "checks read failed (checks error); retrying in 1s") {
			t.Errorf("stderr = %q", stderr)
		}
		if stdout != "checks: all pass at "+testHead+"\n" {
			t.Errorf("stdout = %q", stdout)
		}
		want := []time.Duration{
			time.Second, 2 * time.Second, 4 * time.Second,
			8 * time.Second, 16 * time.Second, 32 * time.Second,
		}
		if diff := cmp.Diff(want, sleeper.sleeps); diff != "" {
			t.Errorf("sleeps = %v, want %v (-want +got):\n%s", sleeper.sleeps, want, diff)
		}
	})

	t.Run("backoff stops at max", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.allReplies = []ghReply{failure, failure, failure, failure, passAll}

		status, _, stderr := runWait(
			t,
			Options{Interval: time.Second, MaxBackoff: 3 * time.Second},
			fake,
			clock,
			sleeper,
		)

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr %q", status, stderr)
		}
		want := []time.Duration{time.Second, 2 * time.Second, 3 * time.Second, 3 * time.Second}
		if diff := cmp.Diff(want, sleeper.sleeps); diff != "" {
			t.Errorf("sleeps = %v, want %v (-want +got):\n%s", sleeper.sleeps, want, diff)
		}
	})

	t.Run("cap is raised to interval", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.allReplies = []ghReply{
			{stdout: checksJSON(checkEntry("test", "pending", ""))},
			passAll,
		}

		status, _, stderr := runWait(
			t,
			Options{Interval: 7 * time.Second, MaxBackoff: 3 * time.Second},
			fake,
			clock,
			sleeper,
		)

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr %q", status, stderr)
		}
		if diff := cmp.Diff([]time.Duration{7 * time.Second}, sleeper.sleeps, cmpopts.EquateEmpty()); diff != "" {
			t.Errorf("sleeps = %v, want [7s] (-want +got):\n%s", sleeper.sleeps, diff)
		}
	})

	t.Run("pending resets backoff", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.allReplies = []ghReply{
			failure,
			{stdout: checksJSON(checkEntry("test", "pending", ""))},
			failure,
			passAll,
		}

		status, _, stderr := runWait(t, Options{Interval: time.Second}, fake, clock, sleeper)

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr %q", status, stderr)
		}
		want := []time.Duration{time.Second, time.Second, time.Second}
		if diff := cmp.Diff(want, sleeper.sleeps); diff != "" {
			t.Errorf("sleeps = %v, want %v (-want +got):\n%s", sleeper.sleeps, want, diff)
		}
	})

	t.Run("times out while pending", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.allFallback = &ghReply{stdout: checksJSON(checkEntry("test", "pending", ""))}

		status, stdout, stderr := runWait(
			t,
			Options{Timeout: 3 * time.Second, Interval: time.Second},
			fake,
			clock,
			sleeper,
		)

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want empty", stdout)
		}
		if !strings.Contains(stderr, "timed out after 3s before every check settled") {
			t.Errorf("stderr = %q, want timeout", stderr)
		}
		want := []time.Duration{time.Second, time.Second, time.Second}
		if diff := cmp.Diff(want, sleeper.sleeps); diff != "" {
			t.Errorf("sleeps = %v, want %v (-want +got):\n%s", sleeper.sleeps, want, diff)
		}
	})

	t.Run("final sleep is clamped to remaining time", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.allFallback = &ghReply{stdout: checksJSON(checkEntry("test", "pending", ""))}

		status, _, stderr := runWait(
			t,
			Options{Timeout: 3 * time.Second, Interval: 2 * time.Second},
			fake,
			clock,
			sleeper,
		)

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(stderr, "timed out after 3s") {
			t.Errorf("stderr = %q, want timeout", stderr)
		}
		want := []time.Duration{2 * time.Second, time.Second}
		if diff := cmp.Diff(want, sleeper.sleeps); diff != "" {
			t.Errorf("sleeps = %v, want %v (-want +got):\n%s", sleeper.sleeps, want, diff)
		}
	})

	t.Run("sleeps a nanosecond remaining budget", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.allFallback = &ghReply{stdout: checksJSON(checkEntry("test", "pending", ""))}

		status, _, _ := runWait(
			t,
			Options{Timeout: time.Second, Interval: time.Second - time.Nanosecond},
			fake,
			clock,
			sleeper,
		)

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		want := []time.Duration{time.Second - time.Nanosecond, time.Nanosecond}
		if diff := cmp.Diff(want, sleeper.sleeps); diff != "" {
			t.Errorf("sleeps = %v, want %v (-want +got):\n%s", sleeper.sleeps, want, diff)
		}
	})
}

func TestWaitReadFailures(t *testing.T) {
	passAll := ghReply{stdout: checksJSON(checkEntry("test", "pass", ""))}

	t.Run("malformed and empty payloads retry", func(t *testing.T) {
		cases := map[string]string{
			"empty array":            `[]`,
			"not json":               `not json`,
			"object instead of list": `{"name":"test","bucket":"pass"}`,
			"null":                   `null`,
			"missing name":           `[{"bucket":"pass"}]`,
			"null name":              `[{"name":null,"bucket":"pass"}]`,
			"non-string name":        `[{"name":1,"bucket":"pass"}]`,
			"unrecognized bucket":    `[{"name":"test","bucket":"weird"}]`,
			"missing bucket":         `[{"name":"test"}]`,
			"non-string startedAt":   `[{"name":"test","bucket":"pass","startedAt":5}]`,
		}
		for name, payload := range cases {
			t.Run(name, func(t *testing.T) {
				fake, clock, sleeper := newWaitHarness()
				fake.allReplies = []ghReply{{stdout: payload}, passAll}

				status, stdout, stderr := runWait(t, Options{Interval: time.Second}, fake, clock, sleeper)

				if status != 0 {
					t.Fatalf("status = %d, want 0; stderr %q", status, stderr)
				}
				if !strings.Contains(stderr, "checks read failed (checks error); retrying in 1s") {
					t.Errorf("stderr = %q, want retry diagnostic", stderr)
				}
				if stdout != "checks: all pass at "+testHead+"\n" {
					t.Errorf("stdout = %q", stdout)
				}
				if diff := cmp.Diff([]time.Duration{time.Second}, sleeper.sleeps, cmpopts.EquateEmpty()); diff != "" {
					t.Errorf("sleeps = %v, want [1s] (-want +got):\n%s", sleeper.sleeps, diff)
				}
			})
		}
	})

	t.Run("required read failure retries", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.allReplies = []ghReply{passAll, passAll}
		fake.requiredReplies = []ghReply{
			{err: errors.New("HTTP 500: Internal Server Error")},
			passAll,
		}

		status, stdout, stderr := runWait(t, Options{Interval: time.Second}, fake, clock, sleeper)

		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr %q", status, stderr)
		}
		if !strings.Contains(stderr, "checks read failed (checks error); retrying in 1s") {
			t.Errorf("stderr = %q", stderr)
		}
		if stdout != "checks: all pass at "+testHead+"\n" {
			t.Errorf("stdout = %q", stdout)
		}
	})

	t.Run("read failure then timeout", func(t *testing.T) {
		fake, clock, sleeper := newWaitHarness()
		fake.allFallback = &ghReply{err: errors.New("HTTP 500: Internal Server Error")}

		status, _, stderr := runWait(t, Options{Timeout: time.Second, Interval: time.Second}, fake, clock, sleeper)

		if status != 1 {
			t.Fatalf("status = %d, want 1", status)
		}
		if !strings.Contains(stderr, "timed out after 1s") {
			t.Errorf("stderr = %q, want timeout", stderr)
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

func TestWaitReadFailureBranches(t *testing.T) {
	fake, clock, sleeper := newWaitHarness()
	fake.requiredReplies = []ghReply{{err: errors.New("required failed")}}
	status, _, stderr := runWait(
		t,
		Options{RequiredOnly: true, Timeout: time.Second, Interval: time.Second},
		fake,
		clock,
		sleeper,
	)
	if status != 1 || !strings.Contains(stderr, "timed out") {
		t.Fatalf("required-only failure = %d, %q", status, stderr)
	}

	fake, clock, sleeper = newWaitHarness()
	fake.allReplies = []ghReply{
		{stdout: checksJSON(checkEntry("lint", "pass", ""))},
		{stdout: checksJSON(checkEntry("lint", "pass", ""))},
	}
	fake.requiredReplies = []ghReply{{stdout: "not json"}, {stdout: checksJSON(checkEntry("lint", "pass", ""))}}
	status, stdout, _ := runWait(t, Options{Interval: time.Second}, fake, clock, sleeper)
	if status != 0 || !strings.Contains(stdout, "checks: all pass") {
		t.Fatalf("required parse retry = %d, %q", status, stdout)
	}
}

func TestParseChecksEdgeCases(t *testing.T) {
	if _, err := decodeRequiredString(
		map[string]json.RawMessage{"name": json.RawMessage(`"unterminated`)},
		"name",
	); err == nil {
		t.Fatal("decodeRequiredString accepted invalid JSON")
	}
	if candidateSupersedes("2026-01-01T00:00:00Z", "") {
		t.Fatal("non-empty candidate replaced empty existing")
	}
	all := []check{{Name: "lint", Bucket: "fail", StartedAt: "2026-01-02T00:00:00Z"}}
	required := []check{{Name: "lint", Bucket: "pass", StartedAt: "2026-01-01T00:00:00Z"}}
	verdict := evaluateVerdict(all, required, false)
	if verdict.kind != verdictPass || len(verdict.advisory) != 0 {
		t.Fatalf("verdict = %+v, want pass with no advisory", verdict)
	}
}

func TestWaitNilSleeperUsesRealSleeper(t *testing.T) {
	fake, _, _ := newWaitHarness()
	fake.allFallback = &ghReply{stdout: checksJSON(checkEntry("test", "pending", ""))}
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

func TestReadHeadErrorPropagation(t *testing.T) {
	sentinel := errors.New("head read failed")
	fake := &fakeGH{headFallback: &ghReply{err: sentinel}}
	deadline := poll.NewDeadline(nil, time.Minute)
	if _, err := readHead(context.Background(), fake, deadline, 42); !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want the head read error", err)
	}
}

func TestChecksVerdictReadErrors(t *testing.T) {
	pass := checksJSON(checkEntry("test", "pass", ""))
	readFailure := errors.New("gh read failed")
	deadline := poll.NewDeadline(nil, time.Minute)

	t.Run("required-only read error wins over valid stdout", func(t *testing.T) {
		fake := &fakeGH{}
		fake.requiredReplies = []ghReply{{stdout: pass, err: readFailure}}
		got := checksVerdict(
			context.Background(),
			Options{PullRequest: 42, RequiredOnly: true},
			fake,
			deadline,
		)
		if got.kind != verdictError {
			t.Fatalf("kind = %v, want verdictError", got.kind)
		}
	})

	t.Run("all-checks read error wins over valid stdout", func(t *testing.T) {
		fake := &fakeGH{}
		fake.allReplies = []ghReply{{stdout: pass, err: readFailure}}
		fake.requiredReplies = []ghReply{{stdout: pass}}
		got := checksVerdict(context.Background(), Options{PullRequest: 42}, fake, deadline)
		if got.kind != verdictError {
			t.Fatalf("kind = %v, want verdictError", got.kind)
		}
	})

	t.Run("required-checks read error wins over valid stdout", func(t *testing.T) {
		fake := &fakeGH{}
		fake.allReplies = []ghReply{{stdout: pass}}
		fake.requiredReplies = []ghReply{{stdout: pass, err: readFailure}}
		got := checksVerdict(context.Background(), Options{PullRequest: 42}, fake, deadline)
		if got.kind != verdictError {
			t.Fatalf("kind = %v, want verdictError", got.kind)
		}
	})

	t.Run("malformed all-checks payload fails even with valid required checks", func(t *testing.T) {
		fake := &fakeGH{}
		fake.allReplies = []ghReply{{stdout: "not json"}}
		fake.requiredReplies = []ghReply{{stdout: pass}}
		got := checksVerdict(context.Background(), Options{PullRequest: 42}, fake, deadline)
		if got.kind != verdictError {
			t.Fatalf("kind = %v, want verdictError", got.kind)
		}
	})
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

func TestEvaluateVerdictRequiredOnlyIgnoresAdvisory(t *testing.T) {
	all := []check{{Name: "codecov/patch", Bucket: bucketFail}}
	required := []check{{Name: "lint", Bucket: bucketPass}}
	got := evaluateVerdict(all, required, true)
	if got.kind != verdictPass || len(got.advisory) != 0 {
		t.Fatalf("verdict = %+v, want pass with no advisory", got)
	}
}

func TestEvaluateVerdictSkipsRequiredNameInAllAndKeepsLaterAdvisory(t *testing.T) {
	all := []check{
		{Name: "aaa-lint", Bucket: bucketFail},
		{Name: "codecov/patch", Bucket: bucketFail},
	}
	required := []check{{Name: "aaa-lint", Bucket: bucketPass}}
	got := evaluateVerdict(all, required, false)
	if got.kind != verdictPass || cmp.Diff([]string{"codecov/patch=fail"}, got.advisory) != "" {
		t.Fatalf(
			"verdict = %+v, want pass with codecov/patch=fail advisory (-want +got):\n%s",
			got,
			cmp.Diff([]string{"codecov/patch=fail"}, got.advisory),
		)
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
