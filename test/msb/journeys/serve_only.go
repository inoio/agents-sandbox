package journeys

// serveOnlyJourney drives the launcher's serve-only mode (#791's serve-only
// area): `run --serve-only` boots the project VM, starts the agent's serve
// daemon, publishes its port on the host loopback, and prints the URL and the
// credential a client connects with. The journey asserts the
// launcher-observable effect — the URL answers from the host, refuses a client
// without the printed credential and accepts it — and that each documented stop
// (Ctrl-D, Ctrl-C, SIGTERM) leaves the launcher with exit 0. It runs on
// opencode2, whose profile owns a serve daemon with mandatory basic auth; the
// mode itself is launcher-level, so the other harnesses carry an exemption.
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
		And(StepAssertServeURLRequiresAuth()),
		When(StepStopServeOnly(serveStopCtrlD)),
		When(StepLaunch("run", "--serve-only")),
		Then(StepWaitServeURL()),
		When(StepStopServeOnly(serveStopSIGTERM)),
		When(StepLaunch("run", "--serve-only")),
		Then(StepWaitServeURL()),
		When(StepStopServeOnly(serveStopCtrlC)),
	},
}
