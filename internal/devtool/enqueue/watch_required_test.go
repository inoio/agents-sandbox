package enqueue

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/checks"
)

func TestRunWaitsForUnreportedRulesetRequiredContexts(t *testing.T) {
	rules := newRoute(
		containsArgs("/rules/branches/"),
		okResult(`[[{"type":"required_status_checks","parameters":{"required_status_checks":[
			{"context":"changelog"},{"context":"lint"}
		]}}]]`),
	)
	checks := newRoute(
		exactArgs("pr", "checks", "42", "--json", "name,bucket,startedAt"),
		okResult(`[{"name":"changelog","bucket":"pass"}]`),
		okResult(`[{"name":"changelog","bucket":"pass"},{"name":"lint","bucket":"pass"}]`),
	)
	fake := newSingle(rules, checks)
	sleeper := &fakeSleeper{}

	result := runEnqueue(context.Background(), testOptions(42), fake, nil, sleeper)

	assertStatus(t, result, 0)
	checksCalls := 0
	for _, call := range fake.joinedCalls() {
		if strings.Contains(call, "--required") || strings.Contains(call, "--watch") {
			t.Errorf("checks call = %q, want ruleset polling without --required/--watch", call)
		}
		if call == "pr checks 42 --json name,bucket,startedAt" {
			checksCalls++
		}
	}
	if checksCalls != 2 {
		t.Errorf("checks reads = %d, want 2", checksCalls)
	}
	if len(sleeper.delays) == 0 || sleeper.delays[0] != 2*time.Second {
		t.Errorf("sleeps = %v, want first RetryDelay 2s", sleeper.delays)
	}
	if !fake.hasCall("merge-async") {
		t.Errorf("merge-async was not called: %v", fake.joinedCalls())
	}
}

func TestRunRestartsWaitWhenBaseMoves(t *testing.T) {
	base := newRoute(
		containsArgs("pr view 42 --json baseRefName"),
		okResult(`{"baseRefName":"main"}`),
		okResult(`{"baseRefName":"release/1.0"}`),
	)
	mainRules := newRoute(
		containsArgs("/rules/branches/main"),
		okResult(`[[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"lint"}]}}]]`),
	)
	releaseRules := newRoute(
		containsArgs("/rules/branches/release%2F1.0"),
		okResult(`[[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"test"}]}}]]`),
	)
	checks := checksReadRoute(
		42,
		okResult(`[{"name":"lint","bucket":"pass"}]`),
		okResult(`[{"name":"test","bucket":"pass"}]`),
	)
	fake := newSingle(base, mainRules, releaseRules, checks)
	sleeper := &fakeSleeper{}

	result := runEnqueue(context.Background(), testOptions(42), fake, nil, sleeper)

	assertStatus(t, result, 0)
	assertContains(t, "stdout", result.stdout, "its base moved to release/1.0; waiting on the new base")
	if !fake.hasCall("/rules/branches/release%2F1.0") {
		t.Errorf("new base rules were not read: %v", fake.joinedCalls())
	}
	if len(sleeper.delays) != 0 {
		t.Errorf("sleeps = %v, want none for a base move", sleeper.delays)
	}
	if !fake.hasCall("merge-async") {
		t.Errorf("merge-async was not called: %v", fake.joinedCalls())
	}
}

func TestRunRulesFailureRefusesRequiredChecks(t *testing.T) {
	rules := newRoute(
		containsArgs("/rules/branches/"),
		failResult(1, "gh: rules down\n"),
	)
	fake := newSingle(rules)
	sleeper := &fakeSleeper{}

	result := runEnqueue(context.Background(), testOptions(42), fake, nil, sleeper)

	assertStatus(t, result, 1)
	assertContains(t, "stderr", result.stderr, "gh: rules down")
	assertContains(t, "stderr", result.stderr, "could not read its required checks")
	if len(sleeper.delays) != 0 {
		t.Errorf("sleeps = %v, want none after a rules failure", sleeper.delays)
	}
	if fake.hasCall("merge-async") {
		t.Errorf("merge-async called after a rules failure: %v", fake.joinedCalls())
	}
}

func TestNativeStackUsesTrunkRequiredContexts(t *testing.T) {
	mainRules := newRoute(
		containsArgs("/rules/branches/main"),
		okResult(`[[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"lint"}]}}]]`),
	)
	featureRules := newRoute(
		containsArgs("/rules/branches/feat-"),
		okResult(`[[]]`),
	)
	fake := newMulti([]int{41, 42},
		pullStackRoute(42),
		stackRoute(
			stackMember(41, "open", ""),
			stackMember(42, "open", ""),
		),
		baseRoute(41, "feat-a"),
		baseRoute(42, "feat-b"),
		mainRules,
		featureRules,
		queueRoute(41, unqueuedOpen, mergedQueue),
		queueRoute(42, unqueuedOpen, mergedQueue),
	)
	gate := &gateStub{calls: nil, results: nil}

	result := runEnqueue(context.Background(), nativeOptions(42), fake, gate, nil)

	assertStatus(t, result, 0)
	if fake.hasCall("/rules/branches/feat-") {
		t.Errorf("native stack resolved rules from a member base: %v", fake.joinedCalls())
	}
	if !fake.hasCall("/rules/branches/main") {
		t.Errorf("native stack did not read trunk rules: %v", fake.joinedCalls())
	}
	if !fake.hasCall("sha=head-42") {
		t.Errorf("native stack did not land the top member: %v", fake.joinedCalls())
	}
}

func TestRunSettleRestartsOnHeadMove(t *testing.T) {
	fake := newSingle(
		headRoute(42, "old-head", "old-head", "new-head"),
		checksReadRoute(42, checksFail(), checksPass()),
	)
	sleeper := &fakeSleeper{}

	result := runEnqueue(context.Background(), testOptions(42), fake, nil, sleeper)

	assertStatus(t, result, 0)
	assertContains(t, "stdout", result.stdout, "its head moved to new-head; watching the new commit")
	if !slices.Equal(sleeper.delays, []time.Duration{4 * time.Second}) {
		t.Errorf("sleeps = %v, want one settle delay", sleeper.delays)
	}
	if !fake.hasCall("sha=new-head") {
		t.Errorf("enqueue did not pin the new head: %v", fake.joinedCalls())
	}
}

func TestRunSettleRestartsOnBaseMove(t *testing.T) {
	base := newRoute(
		containsArgs("pr view 42 --json baseRefName"),
		okResult(`{"baseRefName":"main"}`),
		okResult(`{"baseRefName":"main"}`),
		okResult(`{"baseRefName":"release/1.0"}`),
	)
	fake := newSingle(
		base,
		checksReadRoute(42, checksFail(), checksPass()),
	)
	sleeper := &fakeSleeper{}

	result := runEnqueue(context.Background(), testOptions(42), fake, nil, sleeper)

	assertStatus(t, result, 0)
	assertContains(t, "stdout", result.stdout, "its base moved to release/1.0; waiting on the new base")
	if !slices.Equal(sleeper.delays, []time.Duration{4 * time.Second}) {
		t.Errorf("sleeps = %v, want one settle delay", sleeper.delays)
	}
	if !fake.hasCall("merge-async") {
		t.Errorf("merge-async was not called: %v", fake.joinedCalls())
	}
}

func TestRunBaseReadFailuresRefuse(t *testing.T) {
	t.Run("initial base read failure", func(t *testing.T) {
		base := newRoute(
			containsArgs("pr view 42 --json baseRefName"),
			failResult(1, "gh: base down\n"),
		)
		fake := newSingle(base)

		result := runSingle(t, fake, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "could not read its base branch")
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called without a base branch: %v", fake.joinedCalls())
		}
	})

	t.Run("base read failure during ref verification", func(t *testing.T) {
		base := newRoute(
			containsArgs("pr view 42 --json baseRefName"),
			okResult(`{"baseRefName":"main"}`),
			failResult(1, "gh: base down\n"),
		)
		fake := newSingle(base)

		result := runSingle(t, fake, nil)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "could not read its base branch")
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called after a base read failure: %v", fake.joinedCalls())
		}
	})

	t.Run("base read failure during settle", func(t *testing.T) {
		base := newRoute(
			containsArgs("pr view 42 --json baseRefName"),
			okResult(`{"baseRefName":"main"}`),
			okResult(`{"baseRefName":"main"}`),
			failResult(1, "gh: base down\n"),
		)
		fake := newSingle(base, checksReadRoute(42, checksFail()))
		sleeper := &fakeSleeper{}

		result := runEnqueue(context.Background(), testOptions(42), fake, nil, sleeper)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "could not read its base branch")
		if !slices.Equal(sleeper.delays, []time.Duration{4 * time.Second}) {
			t.Errorf("sleeps = %v, want one settle delay", sleeper.delays)
		}
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called after a settle base read failure: %v", fake.joinedCalls())
		}
	})
}

func TestRunConflictProbeContinuesWhileRequiredPending(t *testing.T) {
	fake := newSingle(
		checksReadRoute(42, checksPending()),
		newRoute(
			containsArgs("pr view 42 --json mergeable,mergeStateStatus"),
			okResult(`{"mergeable":"MERGEABLE","mergeStateStatus":"CLEAN"}`),
			okResult(`{"mergeable":"CONFLICTING","mergeStateStatus":"DIRTY"}`),
		),
	)
	sleeper := &fakeSleeper{}

	result := runEnqueue(context.Background(), testOptions(42), fake, nil, sleeper)

	assertStatus(t, result, 1)
	assertContains(t, "stderr", result.stderr, "has merge conflicts")
	if !slices.Equal(sleeper.delays, []time.Duration{2 * time.Second}) {
		t.Errorf("sleeps = %v, want one retry delay before the conflict probe", sleeper.delays)
	}
	if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 1 {
		t.Errorf("checks reads = %d, want 1 before the conflict refusal", count)
	}
	if fake.hasCall("merge-async") {
		t.Errorf("merge-async called for a conflicted PR: %v", fake.joinedCalls())
	}
}

func TestRunEmptyRulesetRefusesRequiredChecks(t *testing.T) {
	rules := newRoute(
		containsArgs("/rules/branches/"),
		okResult(`[[]]`),
	)
	fake := newSingle(rules)

	result := runSingle(t, fake, nil)

	assertStatus(t, result, 1)
	assertContains(t, "stderr", result.stderr, "could not read its required checks")
	if fake.hasCall("merge-async") {
		t.Errorf("merge-async called after an empty ruleset: %v", fake.joinedCalls())
	}
}

func TestRunPendingRequiredCheckSleepCancellationStopsWatch(t *testing.T) {
	fake := newSingle(checksReadRoute(42, checksPending()))
	sleeper := &fakeSleeper{err: context.Canceled}

	result := runEnqueue(context.Background(), testOptions(42), fake, nil, sleeper)

	assertStatus(t, result, 1)
	if !slices.Equal(sleeper.delays, []time.Duration{2 * time.Second}) {
		t.Errorf("sleeps = %v, want the single cancelled retry delay", sleeper.delays)
	}
	if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 1 {
		t.Errorf("checks reads = %d, want 1 after a cancelled pending wait", count)
	}
	if fake.hasCall("merge-async") {
		t.Errorf("merge-async called after a cancelled pending wait: %v", fake.joinedCalls())
	}
}

func TestRunBaseReadCancellationStopsWatch(t *testing.T) {
	t.Run("initial base read cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fake := newSingle()
		fake.onCall = cancelOnNthBaseRead(cancel, 1)

		result := runEnqueue(ctx, testOptions(42), fake, nil, nil)

		assertStatus(t, result, 1)
		assertNotContains(t, "stderr", result.stderr, "could not read its base branch")
		if calls := countBaseReads(fake); calls != 1 {
			t.Errorf("base reads = %d, want 1 after initial base read cancellation", calls)
		}
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called after base read cancellation: %v", fake.joinedCalls())
		}
	})

	t.Run("ref verification base read cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fake := newSingle()
		fake.onCall = cancelOnNthBaseRead(cancel, 2)

		result := runEnqueue(ctx, testOptions(42), fake, nil, nil)

		assertStatus(t, result, 1)
		assertNotContains(t, "stderr", result.stderr, "could not read its base branch")
		if calls := countBaseReads(fake); calls != 2 {
			t.Errorf("base reads = %d, want 2 after ref verification base read cancellation", calls)
		}
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called after base read cancellation: %v", fake.joinedCalls())
		}
	})

	t.Run("settle base read cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fake := newSingle(checksReadRoute(42, checksFail()))
		fake.onCall = cancelOnNthBaseRead(cancel, 3)
		sleeper := &fakeSleeper{}

		result := runEnqueue(ctx, testOptions(42), fake, nil, sleeper)

		assertStatus(t, result, 1)
		assertNotContains(t, "stderr", result.stderr, "could not read its base branch")
		if calls := countBaseReads(fake); calls != 3 {
			t.Errorf("base reads = %d, want 3 after settle base read cancellation", calls)
		}
		if !slices.Equal(sleeper.delays, []time.Duration{4 * time.Second}) {
			t.Errorf("sleeps = %v, want one settle delay", sleeper.delays)
		}
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 1 {
			t.Errorf("checks reads = %d, want 1 after settle base read cancellation", count)
		}
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called after settle base read cancellation: %v", fake.joinedCalls())
		}
	})
}

func cancelOnNthBaseRead(cancel context.CancelFunc, target int) func([]string) {
	calls := 0
	return func(args []string) {
		if strings.Join(args, " ") != "pr view 42 --json baseRefName" {
			return
		}
		calls++
		if calls == target {
			cancel()
		}
	}
}

func countBaseReads(fake *fakeGH) int {
	calls := 0
	for _, call := range fake.joinedCalls() {
		if call == "pr view 42 --json baseRefName" {
			calls++
		}
	}
	return calls
}

func TestRunMovedHeadConflictDuringRefVerificationRefuses(t *testing.T) {
	const clean = `{"mergeable":"MERGEABLE","mergeStateStatus":"CLEAN"}`
	const conflicting = `{"mergeable":"CONFLICTING","mergeStateStatus":"DIRTY"}`
	fake := newSingle(
		headRoute(42, "old-head", "new-head"),
		newRoute(
			containsArgs("pr view 42 --json mergeable,mergeStateStatus"),
			okResult(clean),
			okResult(conflicting),
		),
		checksReadRoute(42, checksPass()),
	)

	result := runSingle(t, fake, nil)

	assertStatus(t, result, 1)
	assertContains(t, "stdout", result.stdout, "its head moved to new-head")
	assertContains(t, "stderr", result.stderr, "has merge conflicts")
	if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 1 {
		t.Errorf("checks reads = %d, want 1 before the moved-head conflict refusal", count)
	}
	if fake.hasCall("merge-async") {
		t.Errorf("merge-async called after a moved-head conflict refusal: %v", fake.joinedCalls())
	}
}

func TestNativeStackWatchGivesUpWhenMemberHeadKeepsMoving(t *testing.T) {
	fake := newMulti([]int{41},
		pullStackRoute(41),
		stackRoute(stackMember(41, "open", "")),
		headRoute(41, "h0", "h1", "h1", "h2", "h2", "h3"),
		conflictRoute(41, "MERGEABLE", "CLEAN"),
		checksReadRoute(41, checksPass()),
	)

	result := runEnqueue(context.Background(), nativeOptions(41), fake, nil, nil)

	assertStatus(t, result, 1)
	assertContains(t, "stderr", result.stderr, "gave up after 3 watches")
	assertContains(t, "stdout", result.stdout, "its head moved to h1")
	if count := fake.countExact("pr", "checks", "41", "--json", "name,bucket,startedAt"); count != 3 {
		t.Errorf("checks reads = %d, want 3 attempts before giving up", count)
	}
	if fake.hasCall("merge-async") {
		t.Errorf("merge-async called after giving up on the member watch: %v", fake.joinedCalls())
	}
}

func newWatchRunner(
	ctx context.Context,
	fake *fakeGH,
	sleeper *fakeSleeper,
) (*runner, *bytes.Buffer, *bytes.Buffer) {
	if sleeper == nil {
		sleeper = &fakeSleeper{}
	}
	var stdout, stderr bytes.Buffer
	current := &runner{
		ctx:      ctx,
		options:  testOptions(42),
		ghRunner: fake,
		monitor:  checks.NewMonitor(fake),
		sleeper:  sleeper,
		stdout:   &stdout,
		stderr:   &stderr,
	}
	return current, &stdout, &stderr
}

func TestReadWatchBaseResults(t *testing.T) {
	t.Run("returns base on success", func(t *testing.T) {
		fake := newFakeGH(baseRoute(42, "main"))
		current, _, stderr := newWatchRunner(context.Background(), fake, nil)

		base, ok := current.readWatchBase(42)

		if base != "main" || !ok || stderr.Len() != 0 {
			t.Fatalf("readWatchBase = (%q, %t), stderr %q", base, ok, stderr.String())
		}
	})

	t.Run("rejects empty base", func(t *testing.T) {
		fake := newFakeGH(newRoute(
			containsArgs("pr view 42 --json baseRefName"),
			okResult(`{"baseRefName":""}`),
		))
		current, _, stderr := newWatchRunner(context.Background(), fake, nil)

		base, ok := current.readWatchBase(42)

		if base != "" || ok {
			t.Fatalf("readWatchBase = (%q, %t), want empty and false", base, ok)
		}
		assertContains(t, "stderr", stderr.String(), "could not read its base branch")
	})

	t.Run("reports command stderr on read error", func(t *testing.T) {
		fake := newFakeGH(newRoute(
			containsArgs("pr view 42 --json baseRefName"),
			failResult(1, "gh: base down\n"),
		))
		current, _, stderr := newWatchRunner(context.Background(), fake, nil)

		base, ok := current.readWatchBase(42)

		if base != "" || ok {
			t.Fatalf("readWatchBase = (%q, %t), want empty and false", base, ok)
		}
		assertContains(t, "stderr", stderr.String(), "gh: base down")
		assertContains(t, "stderr", stderr.String(), "could not read its base branch")
	})

	t.Run("canceled context returns false without diagnostic", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		fake := newFakeGH()
		current, _, stderr := newWatchRunner(ctx, fake, nil)

		base, ok := current.readWatchBase(42)

		if base != "" || ok || stderr.Len() != 0 {
			t.Fatalf("readWatchBase = (%q, %t), stderr %q", base, ok, stderr.String())
		}
	})
}

func TestWatchAttemptBaseFailureReturnsFinished(t *testing.T) {
	fake := newSingle(newRoute(
		containsArgs("pr view 42 --json baseRefName"),
		failResult(1, "gh: base down\n"),
		okResult(`{"baseRefName":"main"}`),
	))
	current, _, _ := newWatchRunner(context.Background(), fake, nil)

	head, finished, ok := current.watchAttempt(42)

	if head != "" || !finished || ok {
		t.Fatalf("watchAttempt = (%q, %t, %t), want empty, true, false", head, finished, ok)
	}
}

func TestWatchAttemptOnBaseActions(t *testing.T) {
	t.Run("ref verification failure is fatal", func(t *testing.T) {
		fake := newSingle(newRoute(
			containsArgs("pr view 42 --json baseRefName"),
			failResult(1, "gh: base down\n"),
		))
		current, _, _ := newWatchRunner(context.Background(), fake, nil)

		head, finished, ok := current.watchAttemptOnBase(42, "main", true)

		if head != "" || !finished || ok {
			t.Fatalf("watchAttemptOnBase = (%q, %t, %t), want empty, true, false", head, finished, ok)
		}
	})

	t.Run("canceled pending sleep is fatal", func(t *testing.T) {
		fake := newSingle(checksReadRoute(42, checksPending()))
		current, _, _ := newWatchRunner(context.Background(), fake, &fakeSleeper{err: context.Canceled})

		head, finished, ok := current.watchAttemptOnBase(42, "main", true)

		if head != "" || !finished || ok {
			t.Fatalf("watchAttemptOnBase = (%q, %t, %t), want empty, true, false", head, finished, ok)
		}
	})
}

func TestAcquireSnapshotActions(t *testing.T) {
	t.Run("cancelled context fails", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		fake := newSingle()
		current, _, _ := newWatchRunner(ctx, fake, nil)
		attempts := 0

		snapshot, action := current.acquireSnapshot(42, "main", &attempts)

		if action != snapshotFail || snapshot.Required != checks.RequiredPending ||
			len(snapshot.MissingRequired) != 0 || len(snapshot.FailedRequired) != 0 {
			t.Fatalf("acquireSnapshot = (%+v, %v), want zero snapshot and snapshotFail", snapshot, action)
		}
	})

	t.Run("success resets no checks attempts", func(t *testing.T) {
		fake := newSingle()
		current, _, _ := newWatchRunner(context.Background(), fake, nil)
		attempts := 5

		snapshot, action := current.acquireSnapshot(42, "main", &attempts)

		if action != snapshotReady || attempts != 0 || snapshot.Required != checks.RequiredPass {
			t.Fatalf(
				"acquireSnapshot = (%+v, %v), attempts %d; want ready pass and reset attempts",
				snapshot,
				action,
				attempts,
			)
		}
	})
}

func TestVerifyWatchRefsActions(t *testing.T) {
	t.Run("moved head with conflict fails", func(t *testing.T) {
		fake := newSingle(
			headRoute(42, "new-head"),
			conflictRoute(42, "CONFLICTING", "DIRTY"),
		)
		current, _, stderr := newWatchRunner(context.Background(), fake, nil)

		head, action := current.verifyWatchRefs(42, "old-head", "main", true)

		if head != "" || action != watchRefsFail {
			t.Fatalf("verifyWatchRefs = (%q, %v), want empty and watchRefsFail", head, action)
		}
		assertContains(t, "stderr", stderr.String(), "has merge conflicts")
	})

	t.Run("moved head without conflict retries attempt", func(t *testing.T) {
		fake := newSingle(
			headRoute(42, "new-head"),
			conflictRoute(42, "MERGEABLE", "CLEAN"),
		)
		current, stdout, _ := newWatchRunner(context.Background(), fake, nil)

		head, action := current.verifyWatchRefs(42, "old-head", "main", true)

		if head != "" || action != watchRefsRetryAttempt {
			t.Fatalf("verifyWatchRefs = (%q, %v), want empty and watchRefsRetryAttempt", head, action)
		}
		assertContains(t, "stdout", stdout.String(), "its head moved to new-head")
	})

	t.Run("untracked base returns stable head", func(t *testing.T) {
		fake := newSingle(headRoute(42, "head"))
		current, _, _ := newWatchRunner(context.Background(), fake, nil)

		head, action := current.verifyWatchRefs(42, "head", "main", false)

		if head != "head" || action != watchRefsStable {
			t.Fatalf("verifyWatchRefs = (%q, %v), want head and watchRefsStable", head, action)
		}
	})

	t.Run("base read error fails with command stderr", func(t *testing.T) {
		fake := newSingle(
			headRoute(42, "head"),
			newRoute(
				containsArgs("pr view 42 --json baseRefName"),
				failResult(1, "gh: base down\n"),
			),
		)
		current, _, stderr := newWatchRunner(context.Background(), fake, nil)

		head, action := current.verifyWatchRefs(42, "head", "main", true)

		if head != "" || action != watchRefsFail {
			t.Fatalf("verifyWatchRefs = (%q, %v), want empty and watchRefsFail", head, action)
		}
		assertContains(t, "stderr", stderr.String(), "gh: base down")
		assertContains(t, "stderr", stderr.String(), "could not read its base branch")
	})

	t.Run("empty base fails", func(t *testing.T) {
		fake := newSingle(
			headRoute(42, "head"),
			newRoute(
				containsArgs("pr view 42 --json baseRefName"),
				okResult(`{"baseRefName":""}`),
			),
		)
		current, _, stderr := newWatchRunner(context.Background(), fake, nil)

		head, action := current.verifyWatchRefs(42, "head", "main", true)

		if head != "" || action != watchRefsFail {
			t.Fatalf("verifyWatchRefs = (%q, %v), want empty and watchRefsFail", head, action)
		}
		assertContains(t, "stderr", stderr.String(), "could not read its base branch")
	})

	t.Run("canceled base read fails", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fake := newSingle(headRoute(42, "head"))
		fake.onCall = cancelOnNthBaseRead(cancel, 1)
		current, _, stderr := newWatchRunner(ctx, fake, nil)

		head, action := current.verifyWatchRefs(42, "head", "main", true)

		if head != "" || action != watchRefsFail {
			t.Fatalf("verifyWatchRefs = (%q, %v), want empty and watchRefsFail", head, action)
		}
		assertNotContains(t, "stderr", stderr.String(), "could not read its base branch")
	})
}

func TestSettleFailedAttemptOutcomes(t *testing.T) {
	t.Run("empty head confirms as moved", func(t *testing.T) {
		fake := newSingle(
			headRoute(42, ""),
			conflictRoute(42, "MERGEABLE", "CLEAN"),
		)
		current, stdout, _ := newWatchRunner(context.Background(), fake, &fakeSleeper{})

		head, finished, ok := current.settleFailedAttempt(42, "", "main", []string{"lint"}, false)

		if head != "" || finished || ok {
			t.Fatalf("settleFailedAttempt = (%q, %t, %t), want empty, false, false", head, finished, ok)
		}
		assertContains(t, "stdout", stdout.String(), "its head moved to ?; watching the new commit")
	})

	t.Run("moved head with conflict is fatal", func(t *testing.T) {
		fake := newSingle(
			headRoute(42, "new-head"),
			conflictRoute(42, "CONFLICTING", "DIRTY"),
		)
		current, stdout, stderr := newWatchRunner(context.Background(), fake, &fakeSleeper{})

		head, finished, ok := current.settleFailedAttempt(42, "old-head", "main", []string{"lint"}, false)

		if head != "" || !finished || ok {
			t.Fatalf("settleFailedAttempt = (%q, %t, %t), want empty, true, false", head, finished, ok)
		}
		assertContains(t, "stdout", stdout.String(), "its head moved to new-head")
		assertContains(t, "stderr", stderr.String(), "has merge conflicts")
	})

	t.Run("base move retries without confirmation read", func(t *testing.T) {
		fake := newSingle(
			headRoute(42, "head"),
			newRoute(
				containsArgs("pr view 42 --json baseRefName"),
				okResult(`{"baseRefName":"release/1.0"}`),
			),
			checksReadRoute(42, checksPass()),
		)
		current, stdout, _ := newWatchRunner(context.Background(), fake, &fakeSleeper{})

		head, finished, ok := current.settleFailedAttempt(42, "head", "main", []string{"lint"}, true)

		if head != "" || finished || ok {
			t.Fatalf("settleFailedAttempt = (%q, %t, %t), want empty, false, false", head, finished, ok)
		}
		assertContains(t, "stdout", stdout.String(), "its base moved to release/1.0")
		assertNotContains(t, "stdout", stdout.String(), "its checks changed after the watch")
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 0 {
			t.Errorf("checks reads = %d, want 0 after a base move", count)
		}
	})

	t.Run("changed confirmation with conflict is fatal", func(t *testing.T) {
		fake := newSingle(
			headRoute(42, "head"),
			conflictRoute(42, "CONFLICTING", "DIRTY"),
			checksReadRoute(42, checksPass()),
		)
		current, stdout, stderr := newWatchRunner(context.Background(), fake, &fakeSleeper{})

		head, finished, ok := current.settleFailedAttempt(42, "head", "main", []string{"lint"}, false)

		if head != "" || !finished || ok {
			t.Fatalf("settleFailedAttempt = (%q, %t, %t), want empty, true, false", head, finished, ok)
		}
		assertContains(t, "stdout", stdout.String(), "its checks changed after the watch; watching again")
		assertContains(t, "stderr", stderr.String(), "has merge conflicts")
	})
}

func TestVerifySettleBaseActions(t *testing.T) {
	t.Run("read error fails with command stderr", func(t *testing.T) {
		fake := newFakeGH(newRoute(
			containsArgs("pr view 42 --json baseRefName"),
			failResult(1, "gh: base down\n"),
		))
		current, _, stderr := newWatchRunner(context.Background(), fake, nil)

		action := current.verifySettleBase(42, "main")

		if action != watchRefsFail {
			t.Fatalf("verifySettleBase = %v, want watchRefsFail", action)
		}
		assertContains(t, "stderr", stderr.String(), "gh: base down")
		assertContains(t, "stderr", stderr.String(), "could not read its base branch")
	})

	t.Run("empty base fails", func(t *testing.T) {
		fake := newFakeGH(newRoute(
			containsArgs("pr view 42 --json baseRefName"),
			okResult(`{"baseRefName":""}`),
		))
		current, _, stderr := newWatchRunner(context.Background(), fake, nil)

		action := current.verifySettleBase(42, "main")

		if action != watchRefsFail {
			t.Fatalf("verifySettleBase = %v, want watchRefsFail", action)
		}
		assertContains(t, "stderr", stderr.String(), "could not read its base branch")
	})

	t.Run("moved base retries", func(t *testing.T) {
		fake := newFakeGH(newRoute(
			containsArgs("pr view 42 --json baseRefName"),
			okResult(`{"baseRefName":"release/1.0"}`),
		))
		current, stdout, _ := newWatchRunner(context.Background(), fake, nil)

		action := current.verifySettleBase(42, "main")

		if action != watchRefsRetryAttempt {
			t.Fatalf("verifySettleBase = %v, want watchRefsRetryAttempt", action)
		}
		assertContains(t, "stdout", stdout.String(), "its base moved to release/1.0")
	})

	t.Run("same base is stable", func(t *testing.T) {
		fake := newFakeGH(baseRoute(42, "main"))
		current, _, _ := newWatchRunner(context.Background(), fake, nil)

		action := current.verifySettleBase(42, "main")

		if action != watchRefsStable {
			t.Fatalf("verifySettleBase = %v, want watchRefsStable", action)
		}
	})
}
