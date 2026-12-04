package journeys

// The core-session journey's prompts and the file its first turn writes. Each
// prompt is distinctive, so its echo and its restored message cannot be matched
// by a repaint or by another prompt.
const (
	coreFirstPrompt  = "journeys core first turn"
	coreSecondPrompt = "journeys core second client"
	coreThirdPrompt  = "journeys core first client again"
	coreFile         = "journeys-core.txt"
	coreFileContent  = "written by the stub's tool call"
)

// coreSessionJourney chains the #783 promotion bar's first run (A), real turn
// (C), second client (E), and persistence (D) over one project and two boots:
// the harness starts on a fresh home whose launcher is already configured (the
// first-run menu is the learn-mode journeys' concern), a turn writes a file the
// host sees, a second client works next to the first, and after both quit and
// the VM is stopped, the harness resumes the session from what the home volume
// kept. It runs on a project of its own, because it restarts and attaches
// twice, and under the host profile the stub route needs. The client the
// adapter's ResumeHolder names (the first by default) sends the last prompt and
// quits last, so the harness's resume picks the session holding it: opencode2
// the last active one, claude-code the last saved one, goose the most recently
// created one.
var coreSessionJourney = Journey{
	Name: "core-session",
	Harnesses: []string{
		opencode2AgentName, claudeCodeAgentName, codexAgentName, piAgentName, ohMyPiAgentName, hermesAgentName,
		opencodeAgentName,
		kimiAgentName,
		qwenAgentName,
		gooseAgentName,
		mistralVibeAgentName,
		grokAgentName,
	},
	Network: hostNetwork,
	Steps: []Step{
		Given(StepOwnProject("core")),
		And(StepFreshHome()),
		And(StepSeedStub()),
		And(StepConfigureLauncherEnv()),
		And(StepScriptWriteFile(coreFile, coreFileContent)),
		When(StepLaunch("run")),
		Then(StepWaitReady()),
		And(StepAssertExperimentalNotice()),
		And(StepAssertNoProjectScaffolding()),
		When(StepSendPrompt(coreFirstPrompt)),
		Then(StepAssertStubServed()),
		And(StepAssertProjectFile(coreFile, coreFileContent)),
		And(StepAssertReplyShown()),
		When(StepAttachClient()),
		Then(StepWaitReady()),
		And(StepAssertNoReconfigPrompt()),
		When(StepSendPrompt(coreSecondPrompt)),
		Then(StepAssertReplyShown()),
		When(StepUseResumeHolder()),
		And(StepSendPrompt(coreThirdPrompt)),
		Then(StepAssertReplyShown()),
		When(StepQuitOtherClients()),
		And(StepUseResumeHolder()),
		And(StepQuitToExit()),
		And(StepStopVM()),
		When(StepRelaunchWithResume()),
		Then(StepWaitReady()),
		And(StepAssertVMRestarted()),
		And(StepAssertSessionRestored(coreThirdPrompt)),
		When(StepQuitToExit()),
	},
}
