package journeys

import (
	"fmt"
	"maps"
	"slices"

	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// configLearnScope is what the `config learn` replay asserts it wrote to the
// per-slug user scope: the stub provider's inline apiKey is a static credential,
// saved to env.secret.yaml scoped to the stub host. It asserts no managed
// config; StepAssertNoStrictManagedConfig covers the harnesses with a reviewed
// transfer policy, under which the replay writes none without the run's recorded
// baseline, and StepSeedLearnSession records none.
var configLearnScope = ScopeWant{ManagedConfig: false, Placeholder: false, HeaderFields: nil}

// StepAssertNoStrictManagedConfig asserts the per-slug scope holds no managed
// agent config where the harness has a reviewed transfer policy. A harness
// without one has the default copy, which may write it.
func StepAssertNoStrictManagedConfig() Step {
	return AsCheck(Step{Name: "the per-slug scope holds no managed agent config", Run: func(c *Context) error {
		if _, reviewed := transfer.PolicyFor(c.Agent); !reviewed {
			return nil
		}
		dir, err := journeyScopeDir(c)
		if err != nil {
			return err
		}
		files, err := managedConfigFiles(dir, c.Agent)
		if err != nil {
			return err
		}
		if len(files) > 0 {
			return fmt.Errorf("the replay wrote a managed config: %v", slices.Sorted(maps.Keys(files)))
		}
		return nil
	}})
}

// configLearnJourney is the `config learn` journey: it replays a recorded
// learning session whose owning process is gone. opencode2's real Later session
// replay is covered by laterConfigLearnJourney instead.
//
// There is no `volume create`, and `volume reset`/`migrate`/`edit` all replace an
// existing home volume, so the only way to obtain the real home volume the
// replay resolves (and the state record naming it) is a launcher run. The
// journey therefore begins with a preliminary `run --learn` that reaches the
// TUI, quits, and answers the exit prompt with "Discard": that run creates the
// VM and home volume, provisions the stub provider into the home (where it
// persists in the volume for the replay's read-back), writes nothing, and clears
// its own session record — leaving the home volume in state for
// StepSeedLearnSession to copy.
var configLearnJourney = Journey{
	Name:      "config-learn-replay",
	Harnesses: []string{piAgentName, ohMyPiAgentName, codexAgentName},
	LearnMode: true,
	Steps: []Step{
		Given(StepOwnProjectForProviderConfig("replay")),
		And(StepFreshHome()),
		And(StepSeedStub()),
		And(StepEnableLearnMode()),
		And(StepEnableStrictConfigTransfer()),
		And(StepSeedProviderInVM()),
		And(StepLaunch("run", "--learn")),
		And(StepAcceptHostCopyGate()),
		And(StepAnswerHomeVolumeOffer()),
		And(StepExitHarnessSetup()),
		And(StepWaitReady()),
		And(StepQuit()),
		And(StepChooseExit(exitDiscardKey)),
		And(StepSeedLearnSession()),
		When(StepLaunchCommand("config", "learn")),
		And(StepAnswerApplyPrompts()),
		Then(StepAssertSecretHostQuestionShown()),
		And(StepAssertScopeWritten(configLearnScope)),
		And(StepAssertNoStrictManagedConfig()),
		And(StepAssertLearnArtefactGone()),
		And(StepAssertSessionCleared()),
	},
}
