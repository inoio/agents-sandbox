package journeys

import "testing"

func TestMCPPersistenceWindowStartsAfterStopAndBeforeRelaunch(t *testing.T) {
	t.Parallel()
	indexOf := func(name string) int {
		for index, step := range mcpLoginJourney.Steps {
			if step.Name == name {
				return index
			}
		}
		t.Fatalf("MCP journey lacks step %q", name)
		return -1
	}
	stop := indexOf(StepStopVM().Name)
	reset := indexOf(StepResetMCPCalls().Name)
	launch := indexOf(StepLaunch(runCommand).Name)
	restarted := indexOf(StepAssertVMRestarted().Name)
	assertToken := indexOf(StepAssertMCPCalledWithToken().Name)
	claudeList := indexOf(OnlyOn(claudeCodeAgentName, StepAssertClaudeMCPListShowsServer()).Name)
	quit := indexOf(StepQuitToExit().Name)
	if stop >= reset || reset >= launch || launch >= restarted || restarted >= assertToken ||
		assertToken >= claudeList || claudeList >= quit {
		t.Fatalf(
			"step order: stop=%d reset=%d launch=%d restarted=%d token=%d claude-list=%d quit=%d",
			stop,
			reset,
			launch,
			restarted,
			assertToken,
			claudeList,
			quit,
		)
	}
}
