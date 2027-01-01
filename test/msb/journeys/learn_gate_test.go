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
	t.Parallel()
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

// TestLearnLaunchesAnswerTheCopyGate pins that a journey that launches
// `run --learn` carries a copy-off answer step of either kind: the first
// learning launch on a fresh home resolves provision-host-config on, so the
// launcher asks the #1525 question and a launch without an answer hangs at the
// ready wait. A tour of later launches a per-slug write already turned the copy
// off for, so one answer step covers the journey's launches.
func TestLearnLaunchesAnswerTheCopyGate(t *testing.T) {
	t.Parallel()
	for _, journey := range Journeys {
		launchesLearn := slices.ContainsFunc(journey.Steps, func(step Step) bool {
			return strings.Contains(step.Name, "run --learn")
		})
		answers := slices.ContainsFunc(journey.Steps, func(step Step) bool {
			return step.Name == StepAcceptHostCopyGate().Name ||
				step.Name == StepDeclineHostCopyGate().Name
		})
		if launchesLearn && !answers {
			t.Errorf("journey %q launches run --learn but answers no copy-off question", journey.Name)
		}
	}
}

// TestCopyGateAnswersMeetTheHomeVolumeOffer pins that a journey whose launch
// answers the #1525 copy-off question also answers the launcher's
// new-home-volume offer: the gate leaves the run's own fresh home settled, but
// a shared-project launch whose earlier journey cell left its volume behind
// recovers a state that no longer names the volume's provenance, so the
// launcher offers and a launch without the answering step hangs at the ready
// wait.
func TestCopyGateAnswersMeetTheHomeVolumeOffer(t *testing.T) {
	t.Parallel()
	for _, journey := range Journeys {
		gate := stepIndex(journey, StepAcceptHostCopyGate().Name)
		if gate < 0 {
			continue
		}
		offer := stepIndexAfter(journey, gate, StepAnswerHomeVolumeOffer().Name)
		if offer < 0 {
			t.Errorf(
				"journey %q answers the copy-off question at step %d but answers no home-volume offer after it",
				journey.Name,
				gate,
			)
		}
	}
}

// stepIndexAfter returns the position of the step named name strictly after
// from, or -1.
func stepIndexAfter(journey Journey, from int, name string) int {
	for index := from + 1; index < len(journey.Steps); index++ {
		if journey.Steps[index].Name == name {
			return index
		}
	}
	return -1
}

// TestDeclinedCopyGateJourneyCoversTheRefusal pins that the refusal journey
// stays in the table: a declined question records nothing, so the second
// `run --learn` must show the launcher asking again through the decline step's
// own wait.
func TestDeclinedCopyGateJourneyCoversTheRefusal(t *testing.T) {
	t.Parallel()
	var declines []int
	for index, step := range learningGateDeclinedJourney.Steps {
		if step.Name == StepDeclineHostCopyGate().Name {
			declines = append(declines, index)
		}
	}
	launches := make([]int, 0, 2)
	for index, step := range learningGateDeclinedJourney.Steps {
		if strings.Contains(step.Name, "run --learn") {
			launches = append(launches, index)
		}
	}
	if len(declines) != 2 || len(launches) != 2 {
		t.Fatalf(
			"decline steps = %v, learn launches = %v; want a decline per launch",
			declines,
			launches,
		)
	}
	for index, launch := range launches {
		if launch >= declines[index] {
			t.Errorf("decline %d does not answer launch %d", declines[index], launch)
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
