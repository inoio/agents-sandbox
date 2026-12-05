package journeys

import (
	"strconv"
	"time"
)

// worktreeRunToken makes the journey's worktree name unique to this suite run:
// the guest worktree lives in the reused home volume, so a previous run's
// worktree of the same name would be reused rather than created.
var worktreeRunToken = strconv.FormatInt(time.Now().UnixNano(), 36)

// The worktree-session journey's worktree, prompt, and the file its turn writes.
const (
	worktreePrompt      = "journeys worktree turn"
	worktreeFile        = "journeys-worktree.txt"
	worktreeFileContent = "written in the agent's worktree"
)

// worktreeName is the journey's `--worktree` name, a slug as the flag requires.
var worktreeName = "journey-wt-" + worktreeRunToken

// worktreeSessionJourney drives `run --worktree` (#791's worktree area): the
// launcher has the agent daemon create a worktree of the project inside the VM
// and attaches the harness there. The journey asserts the launcher-observable
// effects: the launcher names the created worktree, the host checkout's git dir
// gains its registration (the documented side effect), the agent's tool write
// to a relative path lands in the worktree rather than in the host project, and
// a relaunch with the same name reuses the worktree. It runs on opencode2;
// `--worktree` needs a daemon-based agent, so the other harnesses carry an
// exemption.
var worktreeSessionJourney = Journey{
	Name:      "worktree-session",
	Harnesses: []string{opencode2AgentName},
	Network:   hostNetwork,
	Steps: []Step{
		Given(StepOwnProject("worktree")),
		And(StepFreshHome()),
		And(StepSeedStub()),
		And(StepConfigureLauncherEnv()),
		And(StepProjectIsGitCheckout()),
		And(StepScriptWriteRelativeFile(worktreeFile, worktreeFileContent)),
		When(StepLaunchWorktree()),
		Then(StepWaitWorktree(worktreeCreated)),
		And(StepAssertWorktreeRegisteredOnHost()),
		Then(StepWaitReady()),
		When(StepSendPrompt(worktreePrompt)),
		Then(StepAssertStubServed()),
		And(StepAssertReplyShown()),
		And(StepAssertWorktreeFile(worktreeFile, worktreeFileContent)),
		When(StepUseClient(1)),
		And(StepQuitToExit()),
		When(StepLaunchWorktree()),
		Then(StepWaitWorktree(worktreeReused)),
		Then(StepWaitReady()),
		When(StepQuitToExit()),
	},
}
