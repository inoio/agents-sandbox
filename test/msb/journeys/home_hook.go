package journeys

// The home-hook journey provisions two VM-home files: a plain one, and a
// startup hook that runs once when the VM boots. The hook copies the
// provisioned file into the workspace and appends a marker, so the host can see
// both that provisioning reached the home and that the hook ran before the
// agent session.
const (
	homeHookMarker            = "journeys-home-hook-ran"
	homeHookProvisionedPath   = ".journeys/provisioned.txt"
	homeHookProvisionedText   = "provisioned-by-the-launcher"
	homeHookScriptPath        = ".journeys/hook.sh"
	homeHookOutputFile        = "journeys-home-hook.txt"
	homeHookExpectedWorkspace = homeHookProvisionedText + "\n" + homeHookMarker
)

// homeHookScript reads the provisioned home file and reports the hook ran. A
// missing provisioned file, or a HOME the hook cannot read, fails the script,
// so the marker is written only when both provisioning and the hook worked.
const homeHookScript = `#!/bin/sh
set -eu
cat "$HOME/` + homeHookProvisionedPath + `" > "/workspace/` + homeHookOutputFile + `"
printf '\n%s\n' ` + homeHookMarker + ` >> "/workspace/` + homeHookOutputFile + `"
printf '%s\n' ` + homeHookMarker + `
`

// homeHookJourney drives a VM boot whose home carries a provisioned file and a
// startup hook, and asserts the launcher-observable effect: the hook, running
// before the agent, read the provisioned file and wrote both into the workspace
// the host sees. It runs on opencode2 as the suite's harness driver; the hook
// contract is harness-independent. It needs its own project (`StepOwnProject`):
// a startup hook runs only when the VM boots, never on an attach to a running
// one, so a reused VM would silently skip it.
var homeHookJourney = Journey{
	Name:      "home-hook",
	Harnesses: []string{opencode2AgentName},
	Steps: []Step{
		Given(StepOwnProject("hook")),
		And(StepFreshHome()),
		And(StepSeedHomeManifest(map[string]string{
			homeHookProvisionedPath: homeHookProvisionedText,
			homeHookScriptPath:      homeHookScript,
		}, homeHookScriptPath)),
		And(StepConfigureLauncher()),
		And(StepClearProjectFixture(homeHookOutputFile)),
		When(StepLaunch("run")),
		Then(StepWaitReady()),
		And(StepAssertHookOutput(homeHookMarker)),
		And(StepAssertProjectFile(homeHookOutputFile, homeHookExpectedWorkspace)),
		When(StepQuitToExit()),
	},
}
