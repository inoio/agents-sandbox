package checks

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
)

type requiredWaitFake struct {
	refs   []ghReply
	checks []ghReply
	rules  []ghReply
	calls  []string
}

func (f *requiredWaitFake) Run(_ context.Context, args ...string) (string, error) {
	call := strings.Join(args, " ")
	f.calls = append(f.calls, call)
	switch {
	case len(args) >= 2 && args[0] == "pr" && args[1] == "view":
		if len(f.refs) == 0 {
			return "", errUnexpected(call)
		}
		reply := f.refs[0]
		if len(f.refs) > 1 {
			f.refs = f.refs[1:]
		}
		return reply.stdout, reply.err
	case len(args) >= 2 && args[0] == "api" && strings.Contains(args[1], "/pulls/"):
		return `{"stack":null}`, nil
	case len(args) >= 2 && args[0] == "api":
		if len(f.rules) == 0 {
			return "", errUnexpected(call)
		}
		reply := f.rules[0]
		if len(f.rules) > 1 {
			f.rules = f.rules[1:]
		}
		return reply.stdout, reply.err
	case len(args) >= 2 && args[0] == "pr" && args[1] == "checks":
		if len(f.checks) == 0 {
			return "", errUnexpected(call)
		}
		reply := f.checks[0]
		if len(f.checks) > 1 {
			f.checks = f.checks[1:]
		}
		return reply.stdout, reply.err
	default:
		return "", errUnexpected(call)
	}
}

func errUnexpected(call string) error {
	return &unexpectedCallError{call: call}
}

type unexpectedCallError struct{ call string }

func (e *unexpectedCallError) Error() string { return "unexpected gh call: " + e.call }

func TestWaitRequiresEveryRulesetContext(t *testing.T) {
	fake := &requiredWaitFake{
		refs: []ghReply{
			refReply(testHead, "main"),
			refReply(testHead, "main"),
			refReply(testHead, "main"),
			refReply(testHead, "main"),
		},
		rules: []ghReply{rulesReplyFor("changelog", "lint")},
		checks: []ghReply{
			{stdout: checksJSON(checkEntry("changelog", "pass", ""))},
			{stdout: checksJSON(
				checkEntry("changelog", "pass", ""),
				checkEntry("lint", "pass", ""),
			)},
		},
	}
	clock := &fakeClock{now: time.Unix(1000, 0)}
	sleeper := &recordingSleeper{clock: clock}

	status, stdout, stderr := runWaitWithRunner(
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
		t.Errorf("sleeps = %v (-want +got):\n%s", sleeper.sleeps, diff)
	}
	for _, call := range fake.calls {
		if strings.Contains(call, "--required") {
			t.Errorf("calls = %v, want no --required checks read", fake.calls)
		}
	}
}

func TestWaitRefusesBaseMovement(t *testing.T) {
	fake := &requiredWaitFake{
		refs: []ghReply{
			refReply(testHead, "main"),
			refReply(testHead, "release/1.0"),
		},
		rules: []ghReply{rulesReplyFor("lint")},
		checks: []ghReply{{stdout: checksJSON(
			checkEntry("lint", "pass", ""),
		)}},
	}
	clock := &fakeClock{now: time.Unix(1000, 0)}
	sleeper := &recordingSleeper{clock: clock}

	status, stdout, stderr := runWaitWithRunner(t, Options{}, fake, clock, sleeper)

	if status != 1 {
		t.Fatalf("status = %d, want 1; stdout %q", status, stdout)
	}
	if !strings.Contains(stderr, "base moved from main to release/1.0") {
		t.Errorf("stderr = %q, want base movement diagnostic", stderr)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
}

func TestWaitRefusesBaseMovementBetweenPolls(t *testing.T) {
	fake := &requiredWaitFake{
		refs: []ghReply{
			refReply(testHead, "main"),
			refReply(testHead, "release/1.0"),
		},
		rules: []ghReply{rulesReplyFor("lint")},
		checks: []ghReply{
			{stdout: checksJSON(checkEntry("lint", "pending", ""))},
			allPass(),
		},
	}
	clock := &fakeClock{now: time.Unix(1000, 0)}
	sleeper := &recordingSleeper{clock: clock}

	status, stdout, stderr := runWaitWithRunner(t, Options{Interval: time.Second}, fake, clock, sleeper)

	if status != 1 {
		t.Fatalf("status = %d, want 1; stdout %q", status, stdout)
	}
	if !strings.Contains(stderr, "base moved from main to release/1.0") {
		t.Errorf("stderr = %q, want base movement diagnostic", stderr)
	}
	if count := strings.Count(stderr, "base moved from main to release/1.0"); count != 1 {
		t.Errorf("base movement diagnostics = %d, want 1; stderr = %q", count, stderr)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	checksReads := 0
	for _, call := range fake.calls {
		if strings.HasPrefix(call, "pr checks ") {
			checksReads++
		}
	}
	if checksReads != 1 {
		t.Errorf("checks reads = %d, want 1 before the base change refuses waitForHead", checksReads)
	}
}

func runWaitWithRunner(
	t *testing.T,
	options Options,
	runner *requiredWaitFake,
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
	var stdout, stderr bytes.Buffer
	status := Wait(
		context.Background(),
		options,
		Deps{GH: runner, Clock: clock, Sleeper: sleeper},
		&stdout,
		&stderr,
	)
	return status, stdout.String(), stderr.String()
}
