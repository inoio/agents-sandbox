package journeys

import (
	"fmt"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

const (
	curlLessWorktreeJourneyName = "curl-less-worktree-session"
	curlLessNotifyJourneyName   = "curl-less-notify"
)

var missingCurlOutputMarkers = []string{
	"curl: command not found",
	"curl: not found",
}

// curlLessWorktreeJourney reruns the worktree-session flow on the curl-less
// custom base: it selects its own project, prebuilds the curl-less runner
// image, and asserts no launcher output reports curl as a missing command.
var curlLessWorktreeJourney = newCurlLessWorktreeJourney()

func newCurlLessWorktreeJourney() Journey {
	journey := worktreeSessionJourney
	journey.Name = curlLessWorktreeJourneyName
	journey.ProjectDockerfile = driver.CurlLessProjectDockerfile
	journey.Steps = slices.Clone(worktreeSessionJourney.Steps)
	journey.Steps[0] = Given(StepSelectOwnProject("curl-less-worktree"))
	journey.Steps = append(journey.Steps, Then(StepAssertOutputOmitsMissingCurl()))
	return journey
}

// curlLessNotifyJourney reruns the notify flow on the curl-less custom base:
// opencode2's notification stream and session seed run through the guest
// helper, so no in-VM curl is needed. mistral-vibe is left out: it exits on a
// base without CA certificates.
var curlLessNotifyJourney = newCurlLessNotifyJourney()

func newCurlLessNotifyJourney() Journey {
	journey := notifyJourney
	journey.Name = curlLessNotifyJourneyName
	journey.Harnesses = slices.DeleteFunc(slices.Clone(notifyJourney.Harnesses), func(name string) bool {
		return name == mistralVibeAgentName
	})
	journey.ProjectDockerfile = driver.CurlLessProjectDockerfile
	journey.Steps = slices.Clone(notifyJourney.Steps)
	journey.Steps[0] = Given(StepSelectOwnProject("curl-less-notify"))
	journey.Steps = append([]Step{journey.Steps[0], And(StepPrebuildOwnProjectImage())}, journey.Steps[1:]...)
	journey.Steps = append(journey.Steps, Then(StepAssertOutputOmitsMissingCurl()))
	return journey
}

// StepAssertOutputOmitsMissingCurl checks every launcher session's output for
// the shell's missing-curl diagnostics, which a curl-less base would print if a
// guest path still invoked curl.
func StepAssertOutputOmitsMissingCurl() Step {
	return AsCheck(Step{
		Name: "the launcher output never reports a missing curl command",
		Run: func(c *Context) error {
			outputs := make([]string, 0, len(c.Clients))
			for _, session := range c.Clients {
				outputs = append(outputs, string(session.Output()))
			}
			if index := firstOutputWithMissingCurl(outputs); index != 0 {
				return fmt.Errorf("launcher session %d output reports a missing curl command", index)
			}
			return nil
		},
	})
}

// firstOutputWithMissingCurl returns the 1-based index of the first output
// carrying the missing-curl diagnostic, or zero when none does.
func firstOutputWithMissingCurl(outputs []string) int {
	for index, output := range outputs {
		if containsMissingCurlMarker(output) {
			return index + 1
		}
	}
	return 0
}

func containsMissingCurlMarker(output string) bool {
	for _, marker := range missingCurlOutputMarkers {
		if strings.Contains(output, marker) {
			return true
		}
	}
	return false
}
