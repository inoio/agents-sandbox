package journeys

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

func TestNoCoreutilsCustomBaseJourneyPinsTheMigrateBindTimeout(t *testing.T) {
	t.Parallel()
	if noCoreutilsMigrateBindTimeout != 5*time.Minute {
		t.Errorf("noCoreutilsMigrateBindTimeout = %s, want 5m", noCoreutilsMigrateBindTimeout)
	}
}

func TestNoCoreutilsCustomBaseJourneyUsesTheNoCoreutilsFixture(t *testing.T) {
	t.Parallel()
	if noCoreutilsJourney.Name != noCoreutilsJourneyName {
		t.Errorf("journey name = %q, want %q", noCoreutilsJourney.Name, noCoreutilsJourneyName)
	}
	if !bytes.Equal(noCoreutilsJourney.ProjectDockerfile, driver.NoCoreutilsProjectDockerfile) {
		t.Error("no-coreutils journey does not use the no-coreutils fixture")
	}
	if diff := cmp.Diff([]string{opencode2AgentName}, noCoreutilsJourney.Harnesses); diff != "" {
		t.Errorf("harnesses (-want +got):\n%s", diff)
	}
	for index, step := range noCoreutilsJourney.Steps {
		if strings.TrimSpace(step.Name) == "" || step.Keyword == "" || step.Run == nil {
			t.Errorf("step %d of %q is not named/runnable", index, noCoreutilsJourney.Name)
		}
	}
	if noCoreutilsJourney.Steps[0].Name != StepOwnDockerProject("no-coreutils").Name {
		t.Errorf("first step = %q, want the own Docker project build", noCoreutilsJourney.Steps[0].Name)
	}
	if noCoreutilsJourney.Steps[len(noCoreutilsJourney.Steps)-1].Name != StepAssertNoCoreutilsVolumeMigrated().Name {
		t.Errorf(
			"last step = %q, want the migrated-volume check",
			noCoreutilsJourney.Steps[len(noCoreutilsJourney.Steps)-1].Name,
		)
	}
}

func TestNoCoreutilsCustomBaseJourneyIsInTheTable(t *testing.T) {
	t.Parallel()
	if !slices.ContainsFunc(Journeys, func(journey Journey) bool {
		return journey.Name == noCoreutilsJourneyName
	}) {
		t.Errorf("Journeys lacks %q", noCoreutilsJourneyName)
	}
}
