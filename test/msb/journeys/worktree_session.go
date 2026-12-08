package journeys

// The worktree-session journey's worktree, prompt, and the file its turn writes.
const (
	worktreePrompt          = "journeys worktree turn"
	worktreeFile            = "journeys-worktree.txt"
	worktreeFileContent     = "written in the agent's worktree"
	worktreeRelaunchPrompt  = "journeys worktree relaunch turn"
	worktreeRelaunchFile    = "journeys-worktree-relaunch.txt"
	worktreeRelaunchContent = "written in the reused worktree"
)

// worktreeSessionJourney drives `run --worktree` (#791's worktree area): the
// launcher has the agent daemon create a worktree of the project inside the VM
// and attaches the harness there. The journey asserts the launcher-observable
// effects: the launcher names the created worktree, the host checkout's git dir
// gains its registration (the documented side effect), the agent's tool write
// to a relative path lands in the worktree rather than in the host project, a
// relaunch with the same name reuses the worktree and works in it again, and
// removing the worktree in the guest, as the docs direct, drops the host
// registration too. A worktree the user then adds on the host, nested in the
// checkout, is driven from a subdirectory: /workspace stays the checkout, the
// agent starts in that subdirectory, and git resolves the worktree in the
// guest (specs/worktrees/worktree-layout.md). It runs on opencode2;
// `--worktree` needs a daemon-based agent, so the other harnesses carry an
// exemption.
var worktreeSessionJourney = Journey{
	Name:      "worktree-session",
	Harnesses: []string{opencode2AgentName},
	Network:   hostNetwork,
	Steps: []Step{
		Given(StepSelectOwnProject("worktree")),
		And(StepFreshHome()),
		And(StepSeedStub()),
		And(StepConfigureLauncherEnv()),
		And(StepProjectIsGitCheckout()),
		And(StepPrebuildOwnProjectImage()),
		And(StepScriptWriteRelativeFile(worktreeFile, worktreeFileContent)),
		When(StepLaunchWorktree()),
		Then(StepWaitWorktree(worktreeCreated)),
		And(StepAssertWorktreeRegisteredOnHost()),
		Then(StepWaitReady()),
		When(StepSendPrompt(worktreePrompt)),
		Then(StepAssertStubServed()),
		And(StepAssertReplyShown()),
		And(StepAssertWorktreeFile(worktreeFile, worktreeFileContent)),
		When(StepQuitToExit()),
		And(StepScriptWriteRelativeFile(worktreeRelaunchFile, worktreeRelaunchContent)),
		And(StepLaunchWorktree()),
		Then(StepWaitWorktree(worktreeReused)),
		Then(StepWaitReady()),
		When(StepSendPrompt(worktreeRelaunchPrompt)),
		Then(StepAssertReplyShown()),
		And(StepAssertWorktreeFile(worktreeRelaunchFile, worktreeRelaunchContent)),
		When(StepQuitToExit()),
		And(StepRemoveWorktreeInGuest()),
		Then(StepAssertWorktreeUnregisteredOnHost()),
		Given(StepAddHostWorktree()),
		And(StepScriptWriteRelativeFile(hostWorktreeFile, hostWorktreeFileContent)),
		When(StepLaunchFromHostWorktree()),
		Then(StepWaitReady()),
		When(StepSendPrompt(hostWorktreePrompt)),
		Then(StepAssertReplyShown()),
		And(StepAssertHostWorktreeFile(hostWorktreeFile, hostWorktreeFileContent)),
		And(StepAssertHostWorktreeSession()),
		When(StepQuitToExit()),
	},
}
