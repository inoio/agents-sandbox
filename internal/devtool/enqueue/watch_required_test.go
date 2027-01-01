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
