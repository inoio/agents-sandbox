package journeys

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// The host file the switch-off journey has the launcher copy, and the file it
// makes in the sandbox; a new home volume has neither.
const (
	switchOffCopiedPath = ".local/share/opencode/auth.json"
	switchOffMadePath   = "made-in-sandbox"
)

// newHomeVolumeQuestion is what the launcher asks before it replaces a home
// volume.
const newHomeVolumeQuestion = "Start with a new home volume?"

// hostCopySwitchOffJourney switches the host copy off for a volume that had it:
// with the project VM stopped, the launcher asks, and the run continues on a new
// volume in a new VM with the old volume kept. It runs on opencode2 as the suite's harness
// driver; the question is harness-independent. It needs its own project, since
// it replaces the home volume.
var hostCopySwitchOffJourney = Journey{
	Name:      "host-copy-switch-off",
	Harnesses: []string{opencode2AgentName},
	Steps: []Step{
		Given(StepOwnProject("switch-off")),
		And(StepFreshHome()),
		And(StepSeedHostConfig(func(*Context) (map[string]string, error) {
			return map[string]string{switchOffCopiedPath: "{}"}, nil
		})),
		And(stepCopyHostConfig()),
		And(StepConfigureLauncher()),
		When(stepWorkOnCopiedHome()),
		And(StepStopVM()),
		And(stepSwitchHostCopyOff()),
		Then(stepReplaceHomeVolume()),
	},
}

func stepCopyHostConfig() Step {
	return Step{Name: "the launcher copies the host config into the sandbox", Run: func(c *Context) error {
		return driver.SeedLauncherConfig(c.Home, nil)
	}}
}

func stepWorkOnCopiedHome() Step {
	return Step{Name: "the user works in a sandbox that holds the copy", Run: func(c *Context) error {
		code, ses, err := runInShell(c, `test -f "$HOME/`+switchOffCopiedPath+`" && touch "$HOME/`+
			switchOffMadePath+`"`)
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("the sandbox does not hold the copy (exit %d):\n%s", code, ses.OutputTail())
		}
		return nil
	}}
}

func stepSwitchHostCopyOff() Step {
	return Step{Name: "the user sets `provision-host-config: false`", Run: func(c *Context) error {
		return switchHostCopyOff(c.Home)
	}}
}

// switchHostCopyOff sets provision-host-config to false in the isolated
// launcher config.
func switchHostCopyOff(home string) error {
	path := filepath.Join(home, isolatedConfigDir, launcherConfigDirName, "config.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read the launcher config %s: %w", path, err)
	}
	config := map[string]any{}
	if err = json.Unmarshal(data, &config); err != nil {
		return fmt.Errorf("decode the launcher config %s: %w", path, err)
	}
	config["provision-host-config"] = false
	updated, err := json.Marshal(config)
	if err != nil {
		return fmt.Errorf("encode the launcher config: %w", err)
	}
	if err := os.WriteFile(path, updated, 0o600); err != nil {
		return fmt.Errorf("write the launcher config %s: %w", path, err)
	}
	return nil
}

func stepReplaceHomeVolume() Step {
	return Step{
		Name: "the user confirms a new home volume, and the old one is kept",
		Run: func(c *Context) error {
			launchClient(c, []string{"shell"}, nil)
			if err := c.Session.WaitForMarker(newHomeVolumeQuestion, c.scaled(shellPromptTimeout)); err != nil {
				return fmt.Errorf("the launcher did not ask %q: %w", newHomeVolumeQuestion, err)
			}
			if err := writeLine(c, "y"); err != nil {
				return fmt.Errorf("answer %q: %w", newHomeVolumeQuestion, err)
			}
			if err := waitForShellPrompt(c.Session); err != nil {
				return err
			}
			code, err := runShellCommand(c.Session, `test ! -e "$HOME/`+switchOffCopiedPath+`" && test ! -e "$HOME/`+
				switchOffMadePath+`"`)
			if err != nil {
				return err
			}
			if code != 0 {
				return fmt.Errorf(
					"the new home volume holds the old files (exit %d):\n%s",
					code,
					c.Session.OutputTail(),
				)
			}
			if !strings.Contains(driver.StripANSI(c.Session.Output()), "Keeping the old volume") {
				return fmt.Errorf("the launcher did not say the old volume is kept:\n%s", c.Session.OutputTail())
			}
			return nil
		},
	}
}
