package journeys

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

func TestCurlLessCustomBaseJourneysReuseTheFlowsOnTheCurlLessFixture(t *testing.T) {
	t.Parallel()
	byName := map[string]Journey{}
	for _, journey := range []Journey{curlLessWorktreeJourney, curlLessNotifyJourney} {
		byName[journey.Name] = journey
	}

	worktree, ok := byName[curlLessWorktreeJourneyName]
	if !ok {
		t.Fatalf("missing %s", curlLessWorktreeJourneyName)
	}
	if !bytes.Equal(worktree.ProjectDockerfile, driver.CurlLessProjectDockerfile) {
		t.Error("curl-less worktree journey does not use the curl-less fixture")
	}
	if diff := cmp.Diff(worktreeSessionJourney.Harnesses, worktree.Harnesses); diff != "" {
		t.Errorf(
			"worktree harnesses = %v, want %v (-want +got):\n%s",
			worktree.Harnesses,
			worktreeSessionJourney.Harnesses,
			diff,
		)
	}
	requireCurlLessJourneySteps(t, worktree, worktreeSessionJourney)

	notify, ok := byName[curlLessNotifyJourneyName]
	if !ok {
		t.Fatalf("missing %s", curlLessNotifyJourneyName)
	}
	if !bytes.Equal(notify.ProjectDockerfile, driver.CurlLessProjectDockerfile) {
		t.Error("curl-less notify journey does not use the curl-less fixture")
	}
	want := []string{opencode2AgentName, claudeCodeAgentName, grokAgentName, kimiAgentName, qwenAgentName}
	if diff := cmp.Diff(want, notify.Harnesses); diff != "" {
		t.Errorf("notify harnesses = %v, want %v (-want +got):\n%s", notify.Harnesses, want, diff)
	}
	requireCurlLessJourneySteps(t, notify, notifyJourney)
	if notify.Steps[1].Name != StepPrebuildOwnProjectImage().Name {
		t.Errorf("curl-less notify step 1 = %q, want the own-project image prebuild", notify.Steps[1].Name)
	}
	if len(notify.Steps) != len(notifyJourney.Steps)+2 {
		t.Errorf("curl-less notify steps = %d, want %d", len(notify.Steps), len(notifyJourney.Steps)+2)
	}
	if len(worktree.Steps) != len(worktreeSessionJourney.Steps)+1 {
		t.Errorf("curl-less worktree steps = %d, want %d", len(worktree.Steps), len(worktreeSessionJourney.Steps)+1)
	}
}

func requireCurlLessJourneySteps(t *testing.T, got, original Journey) {
	t.Helper()
	if got.Steps[0].Name == original.Steps[0].Name {
		t.Errorf("curl-less journey kept the shared project step %q", got.Steps[0].Name)
	}
	if !strings.Contains(got.Steps[0].Name, "curl-less") {
		t.Errorf("first step = %q, want its own curl-less project", got.Steps[0].Name)
	}
	last := got.Steps[len(got.Steps)-1]
	if last.Name != StepAssertOutputOmitsMissingCurl().Name {
		t.Errorf("last step = %q, want the missing-curl output check", last.Name)
	}
	for index, step := range got.Steps {
		if strings.TrimSpace(step.Name) == "" || step.Keyword == "" || step.Run == nil {
			t.Errorf("step %d of %q is not named/runnable", index, got.Name)
		}
	}
}

func TestCurlLessCustomBaseJourneysAreInTheTable(t *testing.T) {
	t.Parallel()
	for _, want := range []string{curlLessWorktreeJourneyName, curlLessNotifyJourneyName} {
		if !slices.ContainsFunc(Journeys, func(journey Journey) bool { return journey.Name == want }) {
			t.Errorf("Journeys lacks %q", want)
		}
	}
}

func TestFirstOutputWithMissingCurl(t *testing.T) {
	t.Parallel()
	diagnostics := []struct {
		name   string
		output string
	}{
		{name: "bash", output: "sh: 1: curl: command not found\n"},
		{name: "dash", output: "/bin/sh: 1: curl: not found\n"},
	}
	for _, tc := range diagnostics {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			outputs := []string{"all good", tc.output}
			if got := firstOutputWithMissingCurl(outputs); got != 2 {
				t.Errorf("missing-curl output index = %d, want 2", got)
			}
		})
	}
	if got := firstOutputWithMissingCurl([]string{"all good", "clean"}); got != 0 {
		t.Errorf("clean outputs index = %d, want 0", got)
	}
}
