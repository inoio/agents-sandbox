package journeys

// proxyObservationJourney proves that a learning session's turn to the host-side
// stub completes through the learn observation proxy, and that the saved
// observation names the stub's host. Like every journey whose turn must pass that
// proxy, it has its own project: the fresh home knows no earlier run, so on a shared
// project it would attach to a VM still pointing at that run's stopped proxy.
var proxyObservationJourney = Journey{
	Name:      "proxy-observes-the-stub",
	Harnesses: []string{opencode2AgentName},
	Network:   hostNetwork,
	Steps: []Step{
		Given(StepOwnProject("proxy")),
		And(StepFreshHome()),
		And(StepSeedProxiedStub()),
		And(StepEnableLearnMode()),
		When(StepLaunch("run", "--learn")),
		When(StepAcceptHostCopyGate()),
		And(StepAnswerHomeVolumeOffer()),
		Then(StepWaitReady()),
		When(StepSendPrompt(observedPrompt)),
		Then(StepAssertStubServed()),
		And(StepAssertReplyShown()),
		When(StepQuit()),
		Then(StepAssertStubObserved()),
		When(StepChooseExit(exitSaveAllKey)),
	},
}

// observedPrompt is the one message a journey through the observation proxy sends.
const observedPrompt = "hello"
