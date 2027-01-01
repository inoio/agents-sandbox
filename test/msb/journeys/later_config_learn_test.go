package journeys

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestLaterConfigLearnJourneyRunsDiscardThenLaterReview(t *testing.T) {
	t.Parallel()
	journey := laterConfigLearnJourney
	if journey.Name != "later-config-learn" {
		t.Fatalf("journey name = %q, want later-config-learn", journey.Name)
	}
	if diff := cmp.Diff([]string{opencode2AgentName}, journey.Harnesses); diff != "" {
		t.Fatalf("harnesses (-want +got):\n%s", diff)
	}
	if !journey.LearnMode {
		t.Fatal("the later-config-learn journey is not marked as a learn-mode journey")
	}
	if _, exempted := Exemptions[journey.Name][opencode2AgentName]; exempted {
		t.Error("later-config-learn still exempts opencode2")
	}

	steps := journey.Steps
	baseline := stepIndex(journey, StepCaptureScopeBaseline().Name)
	discard := stepIndex(journey, StepChooseExit(exitDiscardKey).Name)
	scopeUnchanged := stepIndex(journey, StepAssertScopeUnchanged().Name)
	later := stepIndex(journey, StepChooseExit(exitLaterKey).Name)
	noReview := stepIndex(journey, StepAssertNoLearningSessionToReview().Name)
	apply := stepIndex(journey, StepAnswerApplyPrompts().Name)
	scopeWritten := stepIndex(journey, StepAssertScopeWritten(configLearnScope).Name)
	var pendingIndices []int
	for index, step := range steps {
		if step.Name == StepAssertLearnSessionPending().Name {
			pendingIndices = append(pendingIndices, index)
		}
	}
	for name, index := range map[string]int{
		"baseline": baseline, "discard": discard, "scope unchanged": scopeUnchanged,
		"later": later, "no-review": noReview, "apply": apply, "scope written": scopeWritten,
	} {
		if index < 0 {
			t.Fatalf("journey is missing the %s step: %v", name, steps)
		}
	}
	// The first pending check guards the Discard run, and a second one guards
	// the kept session after Later, so neither assertion passes on absent state.
	if len(pendingIndices) != 2 {
		t.Fatalf("pending-session assertion steps = %v, want 2", pendingIndices)
	}
	firstPending, secondPending := pendingIndices[0], pendingIndices[1]
	if baseline >= firstPending || firstPending >= discard || discard >= scopeUnchanged ||
		scopeUnchanged >= noReview || noReview >= later ||
		later >= secondPending || secondPending >= apply || apply >= scopeWritten {
		t.Fatalf(
			"step order baseline=%d pending=%v discard=%d unchanged=%d no-review=%d later=%d apply=%d scope=%d is not the expected sequence",
			baseline,
			pendingIndices,
			discard,
			scopeUnchanged,
			noReview,
			later,
			apply,
			scopeWritten,
		)
	}
}

func TestConfigLearnReplayNoLongerDrivesOpencode2(t *testing.T) {
	t.Parallel()
	if slices.Contains(configLearnJourney.Harnesses, opencode2AgentName) {
		t.Error("config-learn-replay still drives opencode2, which later-config-learn now covers")
	}
	if reason := strings.TrimSpace(Exemptions[configLearnJourney.Name][opencode2AgentName]); reason == "" {
		t.Error("config-learn-replay exempts opencode2 with no reason")
	}
}
