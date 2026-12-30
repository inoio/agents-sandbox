package journeys

import "fmt"

// hermesToolOwnershipJourney checks, in a real Hermes VM, the ownership
// contract `ImageSpec.OwnedToolPaths` sets up (#1395): the checkout and tool
// store stay writable by dev, while the root-owned tool bin refuses a dev
// write and a launcher replacement.
var hermesToolOwnershipJourney = Journey{
	Name:      "hermes-tool-ownership",
	Harnesses: []string{hermesAgentName},
	Steps: []Step{
		Given(StepOwnProject("hermes-tool-ownership")),
		And(StepFreshHome()),
		And(StepSeedStub()),
		And(StepConfigureLauncherEnv()),
		When(StepLaunch("run")),
		Then(StepWaitReady()),
		And(StepAssertHermesToolOwnership()),
		When(StepQuitToExit()),
	},
}

// hermesToolOwnershipCommand probes the ownership contract from a dev shell.
// Every check records a failure line instead of stopping, so one run names
// every broken clause.
const hermesToolOwnershipCommand = `fail=
check() {
  if ! eval "$*"; then fail="$fail [$*];"; fi
}
check '[ "$(stat -c %U:%G /opt/agents-sandbox/hermes)" = dev:dev ]'
check '[ "$(stat -c %U:%G /opt/agents-sandbox/hermes-home)" = dev:dev ]'
check 'touch /opt/agents-sandbox/hermes/.__write_probe && rm -f /opt/agents-sandbox/hermes/.__write_probe'
check 'touch /opt/agents-sandbox/hermes-home/.__write_probe && rm -f /opt/agents-sandbox/hermes-home/.__write_probe'
check '[ "$(stat -c %U:%G /opt/agents-sandbox)" = root:root ]'
check '! touch /opt/agents-sandbox/.__write_probe 2>/dev/null'
check '[ "$(stat -c %U:%G /opt/agents-sandbox/bin)" = root:root ]'
check '[ "$(stat -c %U:%G /opt/agents-sandbox/bin/hermes)" = root:root ]'
check '! touch /opt/agents-sandbox/bin/.__write_probe 2>/dev/null'
check '! printf x >> /opt/agents-sandbox/bin/hermes 2>/dev/null'
check '! rm -f /opt/agents-sandbox/bin/hermes 2>/dev/null'
if [ -n "$fail" ]; then printf 'FAILED:%s\n' "$fail"; exit 1; fi`

// StepAssertHermesToolOwnership checks the ownership contract in the VM from a
// dev shell.
func StepAssertHermesToolOwnership() Step {
	return AsCheck(Step{
		Name: "the checkout and tool store are dev-writable while the tool bin and launchers refuse a dev write",
		Run: func(c *Context) error {
			code, ses, err := runInShellAside(c, hermesToolOwnershipCommand)
			if err != nil {
				return err
			}
			if code != 0 {
				return fmt.Errorf("the hermes tool ownership check failed (exit %d): %s", code, ses.OutputTail())
			}
			return nil
		},
	})
}
