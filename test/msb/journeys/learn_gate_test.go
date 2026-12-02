package journeys

import (
	"slices"
	"strings"
	"testing"
)

// TestLearnJourneysEnableTheExperimentalGate pins that a journey driving a
// learn surface — the first-run menu, a `run --learn`, or a `config learn`
// replay — turns the experimental.learn-mode gate on, so the suite exercises the
// feature instead of the default-off refusal. The ordering check is only needed
// because EnableLearnMode reads the launcher config StepSeedStub writes; a seed
// *after* the gate is enabled no longer drops it, since SeedLauncherConfig merges
// — that preservation is pinned by the driver's
// TestSeedLauncherConfigPreservesTheLearnGate.
func TestLearnJourneysEnableTheExperimentalGate(t *testing.T) {
	for _, journey := range Journeys {
		if !journeyNeedsTheLearnGate(journey) {
			continue
		}
		seed := max(stepIndex(journey, stepSeedStubName), stepIndex(journey, stepSeedProxiedStubName))
		enable := stepIndex(journey, stepEnableLearnModeName)
		if enable < 0 {
			t.Errorf("learn journey %q does not enable the experimental gate", journey.Name)
			continue
		}
		if seed >= 0 && enable < seed {
			t.Errorf(
				"journey %q enables the gate before StepSeedStub writes the launcher config it must merge into",
				journey.Name,
			)
		}
	}
}

// journeyNeedsTheLearnGate reports whether the journey drives a learn surface:
// it is marked a learn-mode journey, or a step launches `run --learn` /
// `config learn`, the surfaces gated off by default.
func journeyNeedsTheLearnGate(journey Journey) bool {
	if journey.LearnMode {
		return true
	}
	for _, step := range journey.Steps {
		if strings.Contains(step.Name, "run --learn") || strings.Contains(step.Name, "config learn") {
			return true
		}
	}
	return false
}

// stepIndex returns the position of the step named name, or -1.
func stepIndex(journey Journey, name string) int {
	return slices.IndexFunc(journey.Steps, func(s Step) bool { return s.Name == name })
}
