package journeys

import (
	"fmt"
	"strings"
)

// learningGateDeclinedJourney covers the #1525 copy-off gate's refusal: a
// `run --learn` whose resolved provision-host-config is still on asks once,
// the user declines, and learning does not start: the run attaches as an
// ordinary run, records no learning session and writes nothing to the per-slug
// scope. A no is not recorded, so a second `run --learn` asks the question
// again. The journey asserts nothing about what the raw copy delivered: the
// declined runs keep the copy on, and no host setup is seeded that only they
// delivered.
var learningGateDeclinedJourney = Journey{
	Name:      "learning-gate-keeps-the-copy-on",
	Harnesses: []string{opencode2AgentName},
	LearnMode: true,
	Steps: []Step{
		Given(StepOwnProject("gateno")),
		And(StepFreshHome()),
		And(StepSeedStub()),
		And(StepEnableLearnMode()),
		When(StepLaunch("run", "--learn")),
		When(StepDeclineHostCopyGate()),
		Then(StepWaitReady()),
		When(StepQuitToExit()),
		Then(stepAssertNoCopyOffWrite()),
		When(StepLaunchCommand("config", "learn")),
		Then(StepAssertNoLearningSessionToReview()),
		When(StepLaunch("run", "--learn")),
		When(StepDeclineHostCopyGate()),
		Then(StepWaitReady()),
		When(StepQuitToExit()),
		Then(stepAssertNoCopyOffWrite()),
	},
}

// stepAssertNoCopyOffWrite asserts the per-slug user scope records no
// provision-host-config value: a declined gate writes nothing, which leaves the
// copy resolved on for this checkout and the next `--learn` asks again. The
// launcher's global config.json — which holds the seed's opt-in — sits in the
// scope one level above the per-slug dir and is not part of the scope.
func stepAssertNoCopyOffWrite() Step {
	return AsCheck(Step{Name: "the declined question wrote nothing to the per-slug scope", Run: func(c *Context) error {
		dir, err := journeyScopeDir(c)
		if err != nil {
			return err
		}
		files := map[string]string{}
		if err := readConfigFiles(dir, files); err != nil {
			return err
		}
		for path, content := range files {
			if strings.Contains(content, "provision-host-config") {
				return fmt.Errorf("%s records provision-host-config after a declined question", path)
			}
		}
		return nil
	}})
}
