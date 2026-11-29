package journeys

// serveOnlyJourney drives the launcher's serve-only mode (#791's serve-only
// area): `run --serve-only` boots the project VM, starts the agent's serve
// daemon, publishes its port on the host loopback, and prints the URL a client
// connects to. The journey asserts the launcher-observable effect — the URL is
// printed and answers from the host — and that the documented stop key leaves
// the launcher with exit 0. It runs on opencode2, whose profile owns a serve
// daemon; the mode itself is launcher-level, so the other harnesses carry an
// exemption.
var serveOnlyJourney = Journey{
	Name:      "serve-only",
	Harnesses: []string{opencode2AgentName},
	Steps: []Step{
		Given(StepOwnProject("serve")),
		And(StepFreshHome()),
		And(StepConfigureLauncher()),
		When(StepLaunch("run", "--serve-only")),
		Then(StepWaitServeURL()),
		And(StepAssertServeURLReachable()),
		When(StepStopServeOnly()),
	},
}
