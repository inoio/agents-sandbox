package journeys

// attributionScope is what the attribution journey asserts the run wrote to the
// per-slug user scope. The host alone proves nothing: the config entry must name
// the stub's host for the agent to reach it, so the fallback yields the same one.
// The header does: the entry's inline key names none, so it can only come from the
// observation. There is no managed-config assertion: the provisioned provider file
// precedes CaptureBaseline, so --learn leaves it unchanged, exactly as UC1's live
// path does.
var attributionScope = ScopeWant{
	ManagedConfig: false,
	Placeholder:   false,
	HeaderFields:  []string{"authorization"},
}

// attributionJourney proves that what a learning session was observed sending
// scopes the learned secret: the turn reaches the stub through the observation
// proxy with the plain-text key of a configured secret, and the learned secret
// carries the header it was sent in. That observed hosts replace the entry's is
// the analyser's unit tests' to prove; here both name the stub.
//
// The provider config the harness reads is the stub's own: opencode2, pi and
// oh-my-pi take it from the stub's `home:` file, and codex's reserved config
// file is staged inside the VM by StepSeedProviderInVM, ahead of CaptureBaseline,
// as for the UC1-style journeys. The gate has switched the raw host-config copy
// off before the session, so the host's own config is not what the harness reads:
// the provider file the session read is the launcher's own provisioning, and
// #1550's secret host gate trusts an endpoint the launcher provisioned without
// asking, so opencode2's save names no host question.
//
// It runs under hostNetwork, which admits the stub, so the stub is a used
// destination and the analyser locks egress to it. It has its own project for the
// reason proxyObservationJourney names. Before the exit prompt is answered it
// removes the configured secret's host declaration: the after-run decides a
// learned binding against the host state at apply time and would reuse an
// identical one, so the learned secret is written only once the declaration is
// gone.
//
// `--learn` skips the first-run menu (firstRunMenu returns early when --learn is
// set), so firstrun.SeedFromHost does not run.
var attributionJourney = Journey{
	Name:      "attribution-observed-pair",
	Harnesses: []string{opencode2AgentName, piAgentName, ohMyPiAgentName, codexAgentName},
	LearnMode: true,
	Network:   hostNetwork,
	Steps: []Step{
		Given(StepOwnProject("attribution")),
		And(StepFreshHome()),
		And(StepSeedProxiedStub()),
		And(StepEnableLearnMode()),
		And(StepEnableStrictConfigTransfer()),
		And(StepSeedProviderInVM()),
		And(StepSeedStubSecret()),
		When(StepLaunch("run", "--learn")),
		When(StepAcceptHostCopyGate()),
		And(StepAnswerHomeVolumeOffer()),
		And(StepExitHarnessSetup()),
		Then(StepWaitReady()),
		When(StepSendPrompt(observedPrompt)),
		Then(StepAssertStubServed()),
		And(StepAssertReplyShown()),
		When(StepQuit()),
		Then(StepAssertCredentialAttributed()),
		When(StepRemoveStubSecret()),
		When(StepChooseExitAnsweringSecretHostQuestion(exitSaveAllKey)),
		Then(OnlyOn(opencode2AgentName, StepAssertNoSecretHostQuestionShown())),
		And(StepAssertScopeWritten(attributionScope)),
		And(StepAssertNetworkNotWidened(runNetworkPolicy)),
		And(StepAssertNetworkLockedToStub()),
	},
}
