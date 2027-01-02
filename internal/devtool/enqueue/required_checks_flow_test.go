package enqueue

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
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

func TestRunPendingChecksStopsWhenPRCloses(t *testing.T) {
	fake := newSingle(
		stateRoute(42, "OPEN", "OPEN", "CLOSED"),
		checksReadRoute(42, checksPending()),
	)
	sleeper := &fakeSleeper{}

	result := runEnqueue(context.Background(), testOptions(42), fake, nil, sleeper)

	assertStatus(t, result, 1)
	assertContains(t, "stderr", result.stderr, "PR #42 was closed while waiting for its checks")
	if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 2 {
		t.Errorf("checks reads = %d, want 2 before the closed probe", count)
	}
	if !slices.Equal(sleeper.delays, []time.Duration{2 * time.Second}) {
		t.Errorf("sleeps = %v, want one retry delay", sleeper.delays)
	}
	if fake.hasCall("merge-async") {
		t.Errorf("merge-async called for a closed PR: %v", fake.joinedCalls())
	}
}

func TestRunPendingChecksStopsWhenPRLeavesOpen(t *testing.T) {
	t.Run("merged while waiting", func(t *testing.T) {
		fake := newSingle(
			stateRoute(42, "OPEN", "MERGED"),
			checksReadRoute(42, checksPending()),
		)
		sleeper := &fakeSleeper{}

		result := runEnqueue(context.Background(), testOptions(42), fake, nil, sleeper)

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.stderr, "PR #42 was merged while waiting for its checks")
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 1 {
			t.Errorf("checks reads = %d, want 1 before the merged probe", count)
		}
		if len(sleeper.delays) != 0 {
			t.Errorf("sleeps = %v, want none for a merged PR", sleeper.delays)
		}
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called for a merged PR: %v", fake.joinedCalls())
		}
	})

	t.Run("unexpected state while waiting", func(t *testing.T) {
		fake := newSingle(
			stateRoute(42, "OPEN", "LOCKED"),
			checksReadRoute(42, checksPending()),
		)
		sleeper := &fakeSleeper{}

		result := runEnqueue(context.Background(), testOptions(42), fake, nil, sleeper)

		assertStatus(t, result, 1)
		assertContains(
			t,
			"stderr",
			result.stderr,
			"PR #42 was in an unexpected state while waiting for its checks: LOCKED",
		)
		if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 1 {
			t.Errorf("checks reads = %d, want 1 before the state probe", count)
		}
		if len(sleeper.delays) != 0 {
			t.Errorf("sleeps = %v, want none for a terminal PR", sleeper.delays)
		}
		if fake.hasCall("merge-async") {
			t.Errorf("merge-async called for a terminal PR: %v", fake.joinedCalls())
		}
	})
}

func TestRunNoChecksRetryObservesHeadMove(t *testing.T) {
	noReport := failResult(1, "no checks reported\n")
	fake := newSingle(
		headRoute(42, "old-head", "old-head", "new-head"),
		checksReadRoute(42, noReport, noReport, checksPass()),
	)
	sleeper := &fakeSleeper{}

	result := runEnqueue(context.Background(), testOptions(42), fake, nil, sleeper)

	assertStatus(t, result, 0)
	assertContains(t, "stdout", result.stdout, "its head moved to new-head; watching the new commit")
	if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 3 {
		t.Errorf("checks reads = %d, want 3 across the no-checks retries and head move", count)
	}
	if !slices.Equal(sleeper.delays, []time.Duration{2 * time.Second, 2 * time.Second}) {
		t.Errorf("sleeps = %v, want two no-checks retry delays before the head move", sleeper.delays)
	}
	if !fake.hasCall("sha=new-head") {
		t.Errorf("enqueue did not pin the new head: %v", fake.joinedCalls())
	}
}

func TestRunNoChecksRetryObservesBaseMove(t *testing.T) {
	noReport := failResult(1, "no checks reported\n")
	base := newRoute(
		containsArgs("pr view 42 --json baseRefName"),
		okResult(`{"baseRefName":"main"}`),
		okResult(`{"baseRefName":"main"}`),
		okResult(`{"baseRefName":"release/1.0"}`),
	)
	fake := newSingle(base, checksReadRoute(42, noReport, noReport, checksPass()))
	sleeper := &fakeSleeper{}

	result := runEnqueue(context.Background(), testOptions(42), fake, nil, sleeper)

	assertStatus(t, result, 0)
	assertContains(t, "stdout", result.stdout, "its base moved to release/1.0; waiting on the new base")
	if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 3 {
		t.Errorf("checks reads = %d, want 3 across the no-checks retries and base move", count)
	}
	if !slices.Equal(sleeper.delays, []time.Duration{2 * time.Second, 2 * time.Second}) {
		t.Errorf("sleeps = %v, want two no-checks retry delays before the base move", sleeper.delays)
	}
	if !fake.hasCall("sha=head-42") {
		t.Errorf("enqueue did not pin the watched head: %v", fake.joinedCalls())
	}
	if !fake.hasCall("merge-async") {
		t.Errorf("PR was not enqueued after the base move cleared")
	}
}

func TestNativeStackNoChecksRetryObservesTrunkBaseMove(t *testing.T) {
	noReport := failResult(1, "no checks reported\n")
	fake := newMulti([]int{41},
		pullStackRoute(41),
		stackRouteBases(
			[]string{"main", "main", "release/1.0"},
			stackMember(41, "open", ""),
		),
		checksReadRoute(41, noReport, noReport),
	)
	sleeper := &fakeSleeper{}

	result := runEnqueue(context.Background(), nativeOptions(41), fake, nil, sleeper)

	assertStatus(t, result, 1)
	assertContains(
		t,
		"stdout",
		result.stdout,
		"stack 900: its trunk base moved from main to release/1.0; run the landing again",
	)
	if count := fake.countExact("pr", "checks", "41", "--json", "name,bucket,startedAt"); count != 2 {
		t.Errorf("checks reads = %d, want 2 across the no-checks retries and trunk move", count)
	}
	if !slices.Equal(sleeper.delays, []time.Duration{2 * time.Second, 2 * time.Second}) {
		t.Errorf("sleeps = %v, want two no-checks retry delays before the trunk move", sleeper.delays)
	}
	if fake.hasCall("merge-async") {
		t.Errorf("stack landed after its trunk base moved: %v", fake.joinedCalls())
	}
}

func TestRunNoChecksRetryStopsWhenPRLeavesOpen(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		state   string
		message string
	}{
		{name: "closed", state: "CLOSED", message: "PR #42 was closed while waiting for its checks"},
		{name: "merged", state: "MERGED", message: "PR #42 was merged while waiting for its checks"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			noReport := failResult(1, "no checks reported\n")
			fake := newSingle(
				stateRoute(42, "OPEN", testCase.state),
				checksReadRoute(42, noReport),
			)
			sleeper := &fakeSleeper{}

			result := runEnqueue(context.Background(), testOptions(42), fake, nil, sleeper)

			assertStatus(t, result, 1)
			assertContains(t, "stderr", result.stderr, testCase.message)
			if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 1 {
				t.Errorf("checks reads = %d, want 1 before the terminal probe", count)
			}
			if len(sleeper.delays) != 0 {
				t.Errorf("sleeps = %v, want no retry delays after a terminal probe", sleeper.delays)
			}
			if fake.hasCall("merge-async") {
				t.Errorf("merge-async called for a terminal PR: %v", fake.joinedCalls())
			}
		})
	}
}

func TestRunPendingChecksObservesHeadMove(t *testing.T) {
	fake := newSingle(
		headRoute(42, "old-head", "old-head", "new-head"),
		checksReadRoute(42, checksPending(), checksPending(), checksPass()),
	)
	sleeper := &fakeSleeper{}

	result := runEnqueue(context.Background(), testOptions(42), fake, nil, sleeper)

	assertStatus(t, result, 0)
	assertContains(t, "stdout", result.stdout, "its head moved to new-head; watching the new commit")
	if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 3 {
		t.Errorf("checks reads = %d, want 3 across the pending wait and head move", count)
	}
	if !slices.Equal(sleeper.delays, []time.Duration{2 * time.Second}) {
		t.Errorf("sleeps = %v, want one pending retry delay before the head move", sleeper.delays)
	}
	if !fake.hasCall("sha=new-head") {
		t.Errorf("enqueue did not pin the new head: %v", fake.joinedCalls())
	}
}

func TestRunPendingChecksObservesBaseMove(t *testing.T) {
	base := newRoute(
		containsArgs("pr view 42 --json baseRefName"),
		okResult(`{"baseRefName":"main"}`),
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
		checksPending(),
		checksPending(),
		okResult(`[{"name":"test","bucket":"pass"}]`),
	)
	fake := newSingle(base, mainRules, releaseRules, checks)
	sleeper := &fakeSleeper{}

	result := runEnqueue(context.Background(), testOptions(42), fake, nil, sleeper)

	assertStatus(t, result, 0)
	assertContains(t, "stdout", result.stdout, "its base moved to release/1.0; waiting on the new base")
	if count := fake.countExact("pr", "checks", "42", "--json", "name,bucket,startedAt"); count != 3 {
		t.Errorf("checks reads = %d, want 3 across the pending wait and base move", count)
	}
	if !slices.Equal(sleeper.delays, []time.Duration{2 * time.Second}) {
		t.Errorf("sleeps = %v, want one pending retry delay before the base move", sleeper.delays)
	}
	if !fake.hasCall("/rules/branches/release%2F1.0") {
		t.Errorf("new base rules were not read: %v", fake.joinedCalls())
	}
	if !fake.hasCall("merge-async") {
		t.Errorf("merge-async was not called: %v", fake.joinedCalls())
	}
}

func TestNativeStackPendingChecksObserveTrunkBaseMove(t *testing.T) {
	fake := newMulti([]int{41},
		pullStackRoute(41),
		stackRouteBases(
			[]string{"main", "main", "release/1.0"},
			stackMember(41, "open", ""),
		),
		checksReadRoute(41, checksPending(), checksPending()),
	)
	sleeper := &fakeSleeper{}

	result := runEnqueue(context.Background(), nativeOptions(41), fake, nil, sleeper)

	assertStatus(t, result, 1)
	assertContains(
		t,
		"stdout",
		result.stdout,
		"its trunk base moved from main to release/1.0; run the landing again",
	)
	if count := fake.countExact("pr", "checks", "41", "--json", "name,bucket,startedAt"); count != 2 {
		t.Errorf("checks reads = %d, want 2 across the pending wait and trunk move", count)
	}
	if !slices.Equal(sleeper.delays, []time.Duration{2 * time.Second}) {
		t.Errorf("sleeps = %v, want one pending retry delay before the trunk move", sleeper.delays)
	}
	if fake.hasCall("merge-async") {
		t.Errorf("stack landed after its trunk base moved: %v", fake.joinedCalls())
	}
}

func TestRunNativeStackRefusesTrunkBaseMovement(t *testing.T) {
	t.Run("during a member watch", func(t *testing.T) {
		fake := newMulti([]int{41},
			pullStackRoute(41),
			stackRouteBases([]string{"main", "release/1.0"}, stackMember(41, "open", "")),
			checksReadRoute(41, checksPass()),
		)

		result := runEnqueue(context.Background(), nativeOptions(41), fake, nil, nil)

		assertStatus(t, result, 1)
		assertContains(
			t,
			"stdout",
			result.stdout,
			"its trunk base moved from main to release/1.0; run the landing again",
		)
		assertNotContains(t, "stdout", result.stdout, "its head moved")
		if fake.hasCall("merge-async") {
			t.Errorf("stack landed after its trunk base moved: %v", fake.joinedCalls())
		}
	})

	t.Run("before submitting the landing request", func(t *testing.T) {
		options := nativeOptions(41)
		options.Force = true
		fake := newMulti([]int{41},
			pullStackRoute(41),
			stackRouteBases([]string{"main", "release/1.0"}, stackMember(41, "open", "")),
		)

		result := runEnqueue(context.Background(), options, fake, nil, nil)

		assertStatus(t, result, 1)
		assertContains(
			t,
			"stdout",
			result.stdout,
			"its trunk base moved from main to release/1.0; run the landing again",
		)
		assertNotContains(t, "stdout", result.stdout, "its head moved")
		if fake.hasCall("merge-async") {
			t.Errorf("stack landed after its trunk base moved: %v", fake.joinedCalls())
		}
	})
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
