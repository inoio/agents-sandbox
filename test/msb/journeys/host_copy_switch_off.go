package journeys

import (
	"fmt"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// hostCopySecret is the synthetic credential in the copied host config.
const hostCopySecret = "journeys-host-copy-secret"

// hostCopyFiles is pi's host setup: its main config, a second config file, an
// instruction file, and a skill.
var hostCopyFiles = map[string]string{
	".pi/agent/settings.json":          `{"theme":"dark","journeyKey":"` + hostCopySecret + `"}`,
	".pi/agent/keybindings.json":       `{"journey.copied":"` + hostCopySecret + `"}`,
	".pi/agent/AGENTS.md":              "Copied from the host.\n",
	".pi/agent/skills/copied/SKILL.md": "---\nname: copied\ndescription: copied\n---\n",
}

// The guest side of the journey. The secret is matched by a pattern that does
// not match itself, so the shell's history cannot satisfy or fail a check.
const (
	hostCopySecretPattern = "journeys-host-copy-[s]ecret"

	// changeCopiedFilesCommand checks that the copy arrived and then writes the
	// agent's own content into it: a key in each config file, and a line in the
	// instruction file.
	changeCopiedFilesCommand = `cd ~/.pi/agent && grep -q ` + hostCopySecretPattern + ` settings.json` +
		` && grep -q ` + hostCopySecretPattern + ` keybindings.json && test -f skills/copied/SKILL.md` +
		` && sed -i 's/^{/{"journey.agent":"kept",/' settings.json keybindings.json` +
		` && echo 'Written in the sandbox.' >> AGENTS.md`

	// assertCopyTakenBackCommand checks that the home holds the agent's content
	// and neither the secret nor the unchanged skill, and that the record, which
	// encodes copied config, is empty.
	assertCopyTakenBackCommand = `cd ~/.pi/agent && grep -q kept settings.json && grep -q kept keybindings.json` +
		` && grep -q 'Written in the sandbox' AGENTS.md && test ! -e skills/copied/SKILL.md` +
		` && ! grep -rq ` + hostCopySecretPattern + ` ~` +
		` && grep -qxF '{"config":{},"content":{}}' ~/.local/state/agents-sandbox/host-copy.json`
)

// hostCopySwitchOffJourney copies the host's config into the VM, changes it
// there, and switches the copy off: the next start takes back what the copy
// wrote and keeps what was written in the sandbox. It uses shell clients only,
// since the launcher provisions the home for them as for a run.
var hostCopySwitchOffJourney = Journey{
	Name:      "host-copy-switch-off",
	Harnesses: []string{piAgentName},
	Steps: []Step{
		Given(StepOwnProject("hostcopy")),
		And(StepFreshHome()),
		And(StepSeedHostConfig(func(*Context) (map[string]string, error) { return hostCopyFiles, nil })),
		And(StepCopyHostConfig()),
		And(StepConfigureLauncher()),
		When(stepRunInGuest("the agent changes the copied files in the VM", changeCopiedFilesCommand, runInShell)),
		And(StepSwitchHostCopyOff()),
		Then(AsCheck(stepRunInGuest("the VM holds only what the agent wrote", assertCopyTakenBackCommand, runInShell))),
	},
}

// StepCopyHostConfig turns the raw copy of the host's agent config on.
func StepCopyHostConfig() Step {
	return Step{Name: "the launcher copies the host's config into the VM", Run: func(c *Context) error {
		return driver.SeedLauncherConfig(c.Home, nil)
	}}
}

// StepSwitchHostCopyOff turns the raw copy of the host's agent config off.
func StepSwitchHostCopyOff() Step {
	return Step{Name: "the user switches the host copy off", Run: func(c *Context) error {
		return driver.SwitchHostConfigOff(c.Home)
	}}
}

// stepRunInGuest runs command in a shell in the VM and fails when it does.
func stepRunInGuest(name, command string, runShell worktreeShellRunner) Step {
	return Step{Name: name, Run: func(c *Context) error {
		code, ses, err := runShell(c, command)
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("%q in the VM exited %d; output: %s", command, code, ses.OutputTail())
		}
		return nil
	}}
}
