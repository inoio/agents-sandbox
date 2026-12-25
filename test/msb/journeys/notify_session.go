package journeys

import "slices"

// The notify journey's prompts, the question its input turn asks, and the
// labels of its two clients' notifiers.
const (
	notifyDonePrompt  = "journeys notify done turn"
	notifyInputPrompt = "journeys notify input turn"
	notifyQuestion    = "Journeys notify question?"
	notifyErrorPrompt = "journeys notify error turn"
	notifyQuietPrompt = "journeys notify quiet client turn"
	notifyingClient   = "notifying client"
	quietClient       = "quiet client"
)

// notifyJourney drives `run --notify` (#791's notifications area): the
// launcher hears of the agent's turns, from the daemon's event stream or from
// hooks in the sandbox, and shows a host desktop notification when a turn is
// done, when the agent asks the user a question, and when a turn fails. A fake
// host notifier first on each launcher's PATH records what it is asked to show.
// A second client without --notify then takes over: the first client quits, so
// the clients' shared done dedup cannot hide a notification the second one
// shows, and the second client's turn shows nothing.
var notifyJourney = Journey{
	Name: "notify",
	Harnesses: []string{
		opencode2AgentName, claudeCodeAgentName, grokAgentName, kimiAgentName, mistralVibeAgentName, qwenAgentName,
	},
	Network: hostNetwork,
	Steps: notifySteps("notify",
		When(StepScriptTurnFailure()),
		And(StepSendPrompt(notifyErrorPrompt)),
		Then(StepAssertNotified(notifyingClient, notifyErrorTitle)),
		And(StepEndTurnFailures()),
	),
}

// notifyWithoutErrorJourney is the notify journey for an agent that has no
// signal for a failed turn.
var notifyWithoutErrorJourney = Journey{
	Name:      "notify-without-error",
	Harnesses: []string{codexAgentName},
	Network:   hostNetwork,
	Steps:     notifySteps("notify-without-error"),
}

// notifySteps is the notify scenario in its own project, with failedTurn
// between the question and the second client.
func notifySteps(project string, failedTurn ...Step) []Step {
	before := []Step{
		Given(StepOwnProject(project)),
		And(StepFreshHome()),
		And(StepSeedStub()),
		And(StepConfigureLauncherEnv()),
		And(StepFakeDesktopNotifier(notifyingClient)),
		When(StepLaunch("run", "--notify", "desktop")),
		Then(StepWaitReady()),
		When(StepSendPrompt(notifyDonePrompt)),
		Then(StepAssertReplyShown()),
		And(StepAssertNotified(notifyingClient, notifyDoneTitle)),
		When(StepScriptQuestion(notifyQuestion)),
		And(StepSendPrompt(notifyInputPrompt)),
		Then(StepAssertNotified(notifyingClient, notifyInputTitle)),
		When(StepAnswerQuestion(notifyQuestion)),
		Then(StepAssertReplyShown()),
		And(StepAssertNotified(notifyingClient, notifyDoneTitle)),
	}
	after := []Step{
		Given(StepFakeDesktopNotifier(quietClient)),
		When(StepAttachClient()),
		Then(StepWaitReady()),
		When(StepUseClient(1)),
		And(StepQuitToExit()),
		And(StepUseClient(2)),
		And(StepSendPrompt(notifyQuietPrompt)),
		Then(StepAssertReplyShown()),
		And(StepAssertNoNotification(quietClient)),
		When(StepQuitToExit()),
	}
	return slices.Concat(before, failedTurn, after)
}
