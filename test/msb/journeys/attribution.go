package journeys

// attributionHostConfig builds the journey's host agent config from the context
// (Harness.Learn.HostConfig). Where it holds the provider (opencode2), it is the
// OpenAI-compatible provider the stub serves, so the credential has a
// config-entry source; elsewhere the credential's source is the stub's
// provisioned provider file.
//
// The builder reads the stub's runtime address, so the stub must be seeded before
// this step.
func attributionHostConfig(c *Context) (map[string]string, error) {
	learn, err := learnFacts(c)
	if err != nil {
		return nil, err
	}
	return learn.HostConfig(c.Stub.Addr()), nil
}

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
// It runs under hostNetwork, which admits the stub, so the stub is a used
// destination and the analyser locks egress to it. It has its own project for the
// reason proxyObservationJourney names. Before the exit prompt is answered it
// removes the configured secret's host declaration: the after-run decides a
// learned binding against the host state at apply time and would reuse an
// identical one, so the learned secret is written only once the declaration is
// gone.
//
// `--learn` skips the first-run menu (firstRunMenu returns early when --learn is
// set), so firstrun.SeedFromHost does not run; the seeded host config reaches the
// VM only because the seed step's launcher config sets provision-host-config: true.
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
		And(StepSeedHostConfig(attributionHostConfig)),
		And(StepSeedStubSecret()),
		When(StepLaunch("run", "--learn")),
		And(StepExitHarnessSetup()),
		Then(StepWaitReady()),
		When(StepSendPrompt(observedPrompt)),
		Then(StepAssertStubServed()),
		And(StepAssertReplyShown()),
		When(StepQuit()),
		Then(StepAssertCredentialAttributed()),
		When(StepRemoveStubSecret()),
		When(StepChooseExitAnsweringSecretHostQuestion(exitSaveAllKey)),
		Then(OnlyOn(opencode2AgentName, StepAssertSecretHostQuestionShown())),
		And(StepAssertScopeWritten(attributionScope)),
		And(StepAssertNetworkNotWidened(runNetworkPolicy)),
		And(StepAssertNetworkLockedToStub()),
	},
}
