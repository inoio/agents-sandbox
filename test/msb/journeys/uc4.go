package journeys

import (
	"maps"

	"github.com/inoio/agents-sandbox/internal/firstrun"
)

// uc4Prompt is the one message UC4 sends. Like UC1, a completed model turn is
// not required: the journey asserts what the host seed wrote to the per-slug
// scope before the session, so the prompt only has to make the agent issue a
// request at the stub provider's baseURL.
const uc4Prompt = "hello"

// uc4HostConfig builds UC4's host agent config from the journey context: the
// harness's own seedable host config (Harness.Learn.HostConfig). Where that
// config holds the provider (opencode2), it is the provider the stub serves,
// with the stub's advertised origin as its baseURL host, so the static apiKey
// the seed migrates is scoped to exactly the host uc4Scope asserts. Where it
// holds only settings (pi and oh-my-pi), the seed imports those and the
// credential comes from the session's read-back, as in UC1. The harness's login store beside it
// (Harness.Learn.HostLoginStore) is a value store the seed must never copy.
func uc4HostConfig(c *Context) (map[string]string, error) {
	learn, err := learnFacts(c)
	if err != nil {
		return nil, err
	}
	files := learn.HostConfig(c.Stub.Addr())
	maps.Copy(files, learn.HostLoginStore)
	return files, nil
}

// uc4Scope is what UC4 asserts in the per-slug user scope: the managed config
// the host seed wrote (the adapter's keys), the ${STUB_API_KEY} placeholder in
// it where the harness's managed config can hold the credential, and the
// credential scoped to the stub host in env.secret.yaml. Unlike UC1, the seed
// writes the managed config before CaptureBaseline, so UC4 can assert it.
var uc4Scope = ScopeWant{ManagedConfig: true, Placeholder: true, HeaderFields: nil}

// uc4Journey is UC4: a fresh install with the agent's host config present, whose
// first-run menu offers "Learn from my host setup" and whose choice seeds the
// per-slug scope from the host before the session, then learns like UC1.
//
// The launcher is a plain `run`, not `run --learn`: firstRunMenu returns early
// when --learn is already set, so the menu (and its host-seed choice) would
// never be offered. The stub is started before the host config so the host
// config's provider baseURL can carry the stub's runtime address.
//
// codex takes the default copy: its strict import leaves out a provider that
// holds a key for a local host, which the stub is. pi's strict import is its
// settings-only unit, whose summary it accepts without an endpoint question.
var uc4Journey = Journey{
	Name:      "uc4-learn-from-host",
	Harnesses: []string{opencode2AgentName, piAgentName, ohMyPiAgentName, codexAgentName},
	LearnMode: true,
	Steps: []Step{
		Given(StepOwnProjectForProviderConfig("uc4")),
		And(StepFreshHome()),
		And(StepSeedStub()),
		And(StepEnableLearnMode()),
		And(ExceptOn(codexAgentName, StepEnableStrictConfigTransfer())),
		And(StepSeedHostConfig(uc4HostConfig)),
		When(StepLaunch("run")),
		Then(StepAssertFirstRunOffered(firstrun.ChoiceLearnFromHost)),
		When(StepChooseFirstRun(firstrun.ChoiceLearnFromHost)),
		When(StepAcceptHostCopyGate()),
		And(ExceptOn(codexAgentName, StepAnswerStrictImport())),
		And(StepAnswerHomeVolumeOffer()),
		And(StepExitHarnessSetup()),
		Then(StepWaitReady()),
		When(StepSendPrompt(uc4Prompt)),
		And(StepQuit()),
		And(StepChooseExitAnsweringSecretHostQuestion(exitSaveAllKey)),
		Then(OnlyOn(piAgentName, StepAssertSecretHostQuestionShown())),
		And(OnlyOn(ohMyPiAgentName, StepAssertSecretHostQuestionShown())),
		And(StepAssertScopeWritten(uc4Scope)),
		And(StepAssertScopeExcludesHostLoginStore()),
	},
}

// ExceptOn skips step in the named harness's cell.
func ExceptOn(agentName string, step Step) Step {
	run := step.Run
	step.Name += ", except on " + agentName
	step.Run = func(c *Context) error {
		if c.Agent == agentName {
			return nil
		}
		return run(c)
	}
	return step
}

// OnlyOn runs step only in the named harness's cell.
func OnlyOn(agentName string, step Step) Step {
	run := step.Run
	step.Name += ", only on " + agentName
	step.Run = func(c *Context) error {
		if c.Agent != agentName {
			return nil
		}
		return run(c)
	}
	return step
}
