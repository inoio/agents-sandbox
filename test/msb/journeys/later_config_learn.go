package journeys

// laterConfigLearnJourney is J3: with opencode2, the user chooses "Later" at
// the learn exit prompt, then reviews and applies the real recorded session
// with `config learn`. The first run shows that "Discard" leaves nothing to
// review: it records a real session and capture, Discard clears both and leaves
// the per-slug scope unchanged, and `config learn` reports no session. The
// second run keeps the real session with Later and the replay applies its
// findings.
var laterConfigLearnJourney = Journey{
	Name:      "later-config-learn",
	Harnesses: []string{opencode2AgentName},
	LearnMode: true,
	Steps: []Step{
		Given(StepOwnProjectForProviderConfig("later")),
		And(StepFreshHome()),
		And(StepSeedStub()),
		And(StepEnableLearnMode()),
		And(StepEnableStrictConfigTransfer()),
		And(StepSeedProviderInVM()),
		When(StepLaunch("run", "--learn")),
		And(StepAcceptHostCopyGate()),
		And(StepAnswerHomeVolumeOffer()),
		And(StepCaptureScopeBaseline()),
		And(StepExitHarnessSetup()),
		Then(StepWaitReady()),
		When(StepQuit()),
		Then(StepAssertLearnSessionPending()),
		When(StepChooseExit(exitDiscardKey)),
		Then(StepAssertSessionCleared()),
		And(StepAssertLearnArtefactGone()),
		And(StepAssertNoLearnedCredential(stubProviderAPIKey)),
		And(StepAssertNoStrictManagedConfig()),
		And(StepAssertScopeUnchanged()),
		When(StepLaunchCommand("config", "learn")),
		Then(StepAssertNoLearningSessionToReview()),
		When(StepLaunch("run", "--learn")),
		And(StepExitHarnessSetup()),
		Then(StepWaitReady()),
		When(StepQuit()),
		And(StepChooseExit(exitLaterKey)),
		Then(StepAssertLearnSessionPending()),
		When(StepLaunchCommand("config", "learn")),
		And(StepAnswerApplyPrompts()),
		Then(StepAssertScopeWritten(configLearnScope)),
		And(StepAssertNoStrictManagedConfig()),
		And(StepAssertLearnArtefactGone()),
		And(StepAssertSessionCleared()),
	},
}
