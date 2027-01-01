package journeys

import (
	"strings"
	"testing"
)

func TestHomeHookJourneyBootsItsOwnProjectAndAssertsTheHookEffect(t *testing.T) {
	t.Parallel()
	if homeHookJourney.Name != "home-hook" {
		t.Fatalf("journey name = %q", homeHookJourney.Name)
	}
	if len(homeHookJourney.Harnesses) != 1 || homeHookJourney.Harnesses[0] != opencode2AgentName {
		t.Fatalf("harnesses = %v, want opencode2 only", homeHookJourney.Harnesses)
	}
	var ownProject, seeded, asserted bool
	for _, step := range homeHookJourney.Steps {
		switch {
		case strings.Contains(step.Name, "project of its own"):
			ownProject = true
		case strings.Contains(step.Name, "startup hook"):
			seeded = true
		case strings.Contains(step.Name, homeHookOutputFile):
			asserted = true
		}
	}
	if !ownProject || !seeded || !asserted {
		t.Fatalf("journey steps: own project %v, seeds the hook %v, asserts the effect %v; want all three",
			ownProject, seeded, asserted)
	}
}

// The hook script writes nothing when the provisioned file is missing, so the
// marker proves both provisioning and the hook's own effect.
func TestHomeHookScriptDependsOnTheProvisionedFile(t *testing.T) {
	t.Parallel()
	if !strings.Contains(homeHookScript, homeHookProvisionedPath) {
		t.Fatal("the hook script does not read the provisioned home file")
	}
	if !strings.Contains(homeHookScript, homeHookMarker) || !strings.Contains(homeHookScript, homeHookOutputFile) {
		t.Fatal("the hook script does not report its run into the workspace")
	}
	if !strings.HasPrefix(homeHookScript, "#!") {
		t.Fatal("the hook script has no shebang, so the VM would guess its interpreter")
	}
}
