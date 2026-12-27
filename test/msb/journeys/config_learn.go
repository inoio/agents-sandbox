package journeys

// configLearnScope is what the `config learn` replay asserts it wrote to the
// per-slug user scope: the stub provider's inline apiKey is a static credential,
// saved to env.secret.yaml scoped to the stub host. It asserts no managed
// config. The harnesses whose config holds the credential have a reviewed
// transfer policy, under which the replay writes none without the run's recorded
// baseline, and StepSeedLearnSession records none.
var configLearnScope = ScopeWant{ManagedConfig: false, Placeholder: false, HeaderFields: nil}

// configLearnJourney is the `config learn` journey: it replays a recorded
// learning session whose owning process is gone.
//
// There is no `volume create`, and `volume reset`/`migrate`/`edit` all replace an
// existing home volume, so the only way to obtain the real home volume the
// replay resolves (and the state record naming it) is a launcher run. The
// journey therefore begins with a preliminary `run --learn` that reaches the
// TUI, quits, and answers the exit prompt with "Not now": that run creates the
// VM and home volume, provisions the stub provider into the home (where it
// persists in the volume for the replay's read-back), writes nothing, and clears
// its own session record — leaving the home volume in state for
// StepSeedLearnSession to copy.
var configLearnJourney = Journey{
	Name:      "config-learn-replay",
	Harnesses: []string{opencode2AgentName, piAgentName, ohMyPiAgentName, codexAgentName},
	LearnMode: true,
	Steps: []Step{
		Given(StepOwnProjectForProviderConfig("replay")),
		And(StepFreshHome()),
		And(StepSeedStub()),
		And(StepEnableLearnMode()),
		And(StepEnableStrictConfigTransfer()),
		And(StepSeedProviderInVM()),
		And(StepLaunch("run", "--learn")),
		And(StepExitHarnessSetup()),
		And(StepWaitReady()),
		And(StepQuit()),
		And(StepChooseExit(exitNotNowKey)),
		And(StepSeedLearnSession()),
		When(StepLaunchCommand("config", "learn")),
		And(StepAnswerApplyPrompts()),
		Then(StepAssertScopeWritten(configLearnScope)),
		And(StepAssertLearnArtefactGone()),
		And(StepAssertSessionCleared()),
	},
}
