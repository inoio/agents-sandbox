package journeys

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
// launcher watches the agent daemon's event stream and shows a host desktop
// notification when a turn is done, when the agent asks the user a question,
// and when a turn fails. A fake host notifier first on each launcher's PATH
// records what it is asked to show. A second client without --notify then
// takes over: the first client quits, so the clients' shared done dedup
// cannot hide a notification the second one shows, and the second client's
// turn shows nothing. It runs on opencode2; opencode (v1) has an event stream
// too, and the other profiles have none.
var notifyJourney = Journey{
	Name:      "notify",
	Harnesses: []string{opencode2AgentName, claudeCodeAgentName},
	Network:   hostNetwork,
	Steps: []Step{
		Given(StepOwnProject("notify")),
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
		When(StepScriptTurnFailure()),
		And(StepSendPrompt(notifyErrorPrompt)),
		Then(StepAssertNotified(notifyingClient, notifyErrorTitle)),
		And(StepEndTurnFailures()),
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
	},
}
