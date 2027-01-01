package enqueue

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestRunWaitsForUnreportedRulesetRequiredContexts(t *testing.T) {
	rules := newRoute(
		containsArgs("/rules/branches/"),
		okResult(`[{"type":"required_status_checks","parameters":{"required_status_checks":[
			{"context":"changelog"},{"context":"lint"}
		]}}]`),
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
	fake := newSingle(base)
	sleeper := &fakeSleeper{}

	result := runEnqueue(context.Background(), testOptions(42), fake, nil, sleeper)

	assertStatus(t, result, 0)
	assertContains(t, "stdout", result.stdout, "its base moved to release/1.0; waiting on the new base")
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
