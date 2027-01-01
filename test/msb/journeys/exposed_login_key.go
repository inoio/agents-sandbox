package journeys

import "github.com/inoio/agents-sandbox/test/msb/driver"

// exposedLoginKey is a harness's login store that can hold an API key in plain
// text in the VM home: a top-level field of a JSON file.
type exposedLoginKey struct {
	path  string
	field string
	// envVar and host are the env secret the key moves into.
	envVar, host string
	// provisioned reports whether the launcher provisions the store from the
	// host in the key's place (codex reads the key from its store; claude-code
	// from its environment, so it needs no file).
	provisioned bool
	// envRoute is set for a harness that reads the moved key from its
	// environment.
	envRoute *loginKeyEnvRoute
}

// loginKeyEnvRoute is how a harness that reads the moved key from its
// environment reaches the stub with that key as its only credential.
type loginKeyEnvRoute struct {
	// StubEndpoint is the launcher env that points the harness at the stub
	// and sets no credential of its own.
	StubEndpoint func(addr string) map[string]string
	// Header is the request header the harness sends the key in.
	Header string
	// Approval is the dialog in which the harness asks whether to use a key
	// it finds in its environment.
	Approval keyApproval
}

// keyApproval is a harness's dialog that asks whether to use a key from its
// environment, and the keys that accept it.
type keyApproval struct {
	// Marker shows that the dialog is up.
	Marker string
	// SelectKeys move the selection to the accepting option; ConfirmKeys
	// confirm it. They are sent apart, after the harness repainted. Whether the
	// harness took the key shows only in its requests: its start screen looks
	// the same either way.
	SelectKeys, ConfirmKeys []byte
}

// exposedLoginKeys names the stores the read-back inspects for a plain-text key.
var exposedLoginKeys = map[string]exposedLoginKey{
	codexAgentName: {
		path: codexAuthPath, field: "OPENAI_API_KEY",
		envVar: "OPENAI_API_KEY", host: "api.openai.com", provisioned: true,
	},
	claudeCodeAgentName: {
		path: driver.ClaudeCodeConfigPath, field: "primaryApiKey",
		envVar: "ANTHROPIC_API_KEY", host: "api.anthropic.com",
		envRoute: &loginKeyEnvRoute{
			StubEndpoint: claudeCodeStubEndpoint,
			Header:       "x-api-key",
			// claude-code used to ask once per key whether to use the one
			// it found in its environment ("Detected a custom API key in
			// your environment", "No" preselected) and remembered the answer
			// by the key's last 20 characters in customApiKeyResponses.
			// agents-sandbox pre-approves the ${ANTHROPIC_API_KEY} placeholder
			// — the only value that variable takes in the VM, and one no real
			// key can match — so only the question's marker stays, for the
			// check that notices the dialog coming back.
			Approval: keyApproval{
				Marker: "Detected a custom API key in your environment",
			},
		},
	},
}

// exposedLoginKeyValue is the dummy key a journey stores and asserts in the
// per-slug scope.
const exposedLoginKeyValue = "sk-journeys-plain-text-key"

// exposedLoginKeyJourney: a harness's own login left an API key in plain text
// in the VM home. Saving the learn proposal moves it into an env secret and,
// where the harness reads it from its store, provisions the store from the host
// with the secret's placeholder (#873, #892).
var exposedLoginKeyJourney = Journey{
	Name:      "learn-exposed-login-key",
	Harnesses: []string{codexAgentName, claudeCodeAgentName},
	Steps: []Step{
		Given(StepFreshHome()),
		And(StepSeedStub()),
		And(StepEnableLearnMode()),
		And(StepEnableStrictConfigTransfer()),
		And(StepSeedExposedLoginKey()),
		When(StepLaunch("run", "--learn")),
		When(StepAcceptHostCopyGate()),
		And(StepAnswerHomeVolumeOffer()),
		Then(StepWaitReady()),
		When(StepQuit()),
		And(StepChooseExit(exitSaveAllKey)),
		Then(StepAssertExposedLoginKeyMoved()),
		And(StepAssertProvisionedLoginStore()),
		And(StepAssertRenewingLoginPreserved()),
		When(StepResetProvisionedLoginHome()),
		Then(StepAssertProvisionedLoginStore()),
	},
}

// loginKeyEnvRoutePrompt is the turn the env-route journey sends.
const loginKeyEnvRoutePrompt = "journeys moved login key turn"

// loginKeyEnvRouteJourney: once learn mode moved a /login key into an env
// secret and the user dropped the stored key, as the follow-up asks, the
// harness takes the secret from its environment. It asks once whether to use
// the key; after the user accepts, its turn carries the secret's guest
// placeholder. It runs on its own project, under a profile that admits both
// the harness's API and the stub (#892).
var loginKeyEnvRouteJourney = Journey{
	Name:      "learn-login-key-env-route",
	Harnesses: []string{claudeCodeAgentName},
	Network:   driver.PublicNetwork + "," + hostNetwork,
	Steps: []Step{
		Given(StepOwnProject("envkey")),
		And(StepFreshHome()),
		And(StepSeedStub()),
		And(StepEnableLearnMode()),
		And(StepEnableStrictConfigTransfer()),
		And(StepSeedExposedLoginKey()),
		When(StepLaunch("run", "--learn")),
		When(StepAcceptHostCopyGate()),
		And(StepAnswerHomeVolumeOffer()),
		Then(StepWaitReady()),
		When(StepQuit()),
		And(StepChooseExit(exitSaveAllKey)),
		Then(StepAssertExposedLoginKeyMoved()),
		When(StepRemoveExposedLoginKey()),
		And(StepRouteLoginKeyToStub()),
		And(StepLaunch("run")),
		Then(StepAssertEnvKeyTakenWithoutAsking()),
		When(StepSendPrompt(loginKeyEnvRoutePrompt)),
		Then(StepAssertStubServed()),
		And(StepAssertReplyShown()),
		And(StepAssertTurnCarriesLoginKeySecret()),
		When(StepQuitToExit()),
	},
}
