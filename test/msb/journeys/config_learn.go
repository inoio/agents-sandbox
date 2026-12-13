package journeys

// configLearnScope is what the `config learn` replay asserts it wrote to the
// per-slug user scope: the stub provider's inline apiKey is a static credential,
// saved to env.secret.yaml scoped to the stub host, and the managed agent config
// carries the provider entry with the ${STUB_API_KEY} placeholder.
//
// The placeholder holds here even though UC1 cannot assert one. UC1's live path
// captures its baseline after the launcher provisions the stub config, so the
// read-back never reports that file as changed and the write-back emits nothing.
// The replay's baseline is what StepSeedLearnSession recorded: a verified empty
// baseline (state.LearnBaselineEmpty), which is the first-write-back case. The
// empty baseline makes every read-back path "changed", so the provisioned stub
// config reaches ManagedConfigFindings. Because the baseline holds no provider,
// the provider entry and its key need D8's individual consent before the write;
// the journey grants it and the write installs the provider snippet and its
// placeholder.
var configLearnScope = ScopeWant{ManagedConfig: true, Provider: true, Placeholder: true, HeaderFields: nil}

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
	Harnesses: []string{opencode2AgentName},
	LearnMode: true,
	Steps: []Step{
		Given(StepFreshHome()),
		And(StepSeedStub()),
		And(StepEnableLearnMode()),
		And(StepLaunch("run", "--learn")),
		And(StepExitHarnessSetup()),
		And(StepWaitReady()),
		And(StepQuit()),
		And(StepChooseExit(exitNotNowKey)),
		And(StepSeedLearnSession()),
		When(StepLaunchCommand("config", "learn")),
		And(StepAnswerApplyPrompts()),
		Then(StepAssertConsentOffered()),
		Then(StepAssertScopeWritten(configLearnScope)),
		And(StepAssertLearnArtefactGone()),
		And(StepAssertSessionCleared()),
	},
}

// configLearnDeclinedJourney is the replay's refused-consent case: the same
// first write-back on a verified empty baseline, but every prompt is declined.
// The scope then holds neither the secret nor a managed agent config, while the
// replay still consumes its record and artefact. Declining every finding is not
// the per-finding gate on a dependent config — the analyser's
// TestApplyPromptsADeclinedProviderConsentUnderSaveAll proves that — it proves
// only that a refused first write-back installs nothing.
var configLearnDeclinedJourney = Journey{
	Name:      "config-learn-replay-declined",
	Harnesses: []string{opencode2AgentName},
	LearnMode: true,
	Steps: []Step{
		Given(StepFreshHome()),
		And(StepSeedStub()),
		And(StepEnableLearnMode()),
		And(StepLaunch("run", "--learn")),
		And(StepExitHarnessSetup()),
		And(StepWaitReady()),
		And(StepQuit()),
		And(StepChooseExit(exitNotNowKey)),
		And(StepSeedLearnSession()),
		When(StepLaunchCommand("config", "learn")),
		And(StepDeclineApplyPrompts()),
		Then(StepAssertScopeNotWritten()),
		And(StepAssertLearnArtefactGone()),
		And(StepAssertSessionCleared()),
	},
}
