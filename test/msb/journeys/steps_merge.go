package journeys

import (
	"fmt"
	"strings"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// guestHome is the VM home the agent and the shell run in.
const guestHome = "/home/dev"

// StepSeedAgentSnippets writes launcher agent-config snippets for the journey's
// agent, which the launcher merges into the agent's main config file.
func StepSeedAgentSnippets(snippets map[string]string) Step {
	return Step{Name: "the launcher merges the agent's config snippets", Run: func(c *Context) error {
		profile, ok := agent.Lookup(c.Agent)
		if !ok {
			return fmt.Errorf("unknown agent %q", c.Agent)
		}
		return driver.SeedAgentSnippets(c.Home, profile.ConfigDirName(), snippets)
	}}
}

// StepAssertGuestFileContents opens a shell in the journey's VM and asserts the
// file at path (a VM-absolute path) holds every `contains` value and no `lacks`
// value. The file is read inside the VM, so the check sees what the agent sees,
// not a host-side fixture.
func StepAssertGuestFileContents(path string, contains, lacks []string) Step {
	return AsCheck(Step{Name: "the VM file " + path + " holds the expected values", Run: func(c *Context) error {
		return assertGuestFile(c, path, contains, lacks)
	}})
}

// StepAssertGuestAgentConfig is StepAssertGuestFileContents for the agent's
// merged config path in the VM.
func StepAssertGuestAgentConfig(contains, lacks []string) Step {
	return AsCheck(
		Step{Name: "the agent's merged config in the VM holds the snippet's values", Run: func(c *Context) error {
			profile, ok := agent.Lookup(c.Agent)
			if !ok {
				return fmt.Errorf("unknown agent %q", c.Agent)
			}
			merger, ok := agent.AsConfigMerger(profile)
			if !ok {
				return fmt.Errorf("the %s profile has no merged config path", c.Agent)
			}
			return assertGuestFile(c, merger.VMConfigPath(guestHome), contains, lacks)
		}},
	)
}

// assertGuestFile reads path through a shell client and checks its content.
func assertGuestFile(c *Context, path string, contains, lacks []string) error {
	code, ses, err := runInShell(c, "cat "+shellQuote(path))
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("reading %s in the VM exited %d; output: %s", path, code, ses.OutputTail())
	}
	output := driver.MarkerText(string(ses.Output()))
	for _, want := range contains {
		if !strings.Contains(output, want) {
			return fmt.Errorf("%s in the VM does not hold %q; output: %s", path, want, ses.OutputTail())
		}
	}
	for _, unwanted := range lacks {
		if strings.Contains(output, unwanted) {
			return fmt.Errorf("%s in the VM still holds %q; output: %s", path, unwanted, ses.OutputTail())
		}
	}
	return nil
}
