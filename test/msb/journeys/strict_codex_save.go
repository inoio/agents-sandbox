package journeys

import (
	"fmt"
	"maps"
	"path"
	"slices"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

const (
	codexSaveModelVerbosity = "high"
	codexSavePrompt         = "journeys codex save plain setting"
	codexSaveGuestSettings  = guestHome + "/.codex/config.toml"
)

// strictCodexSaveJourney drives a plain Codex setting through strict
// write-back, then checks it in a new home volume.
var strictCodexSaveJourney = Journey{
	Name:      "strict-codex-save",
	Harnesses: []string{codexAgentName},
	LearnMode: true,
	Network:   hostNetwork,
	Steps: []Step{
		Given(StepOwnProject("strictcodexsave")),
		And(StepFreshHome()),
		And(StepSeedStub()),
		And(StepEnableLearnMode()),
		And(StepEnableStrictConfigTransfer()),
		And(StepConfigureLauncherEnv()),
		When(StepLaunch("run", "--learn")),
		And(StepExitHarnessSetup()),
		Then(StepWaitReady()),
		When(StepScriptShellCommand("sed -i " +
			shellQuote("1i "+codexModelVerbositySetting+` = "`+codexSaveModelVerbosity+`"`) +
			" ~/.codex/config.toml")),
		And(StepSendPrompt(codexSavePrompt)),
		Then(StepAssertReplyShown()),
		And(StepAssertStubServed()),
		When(StepQuit()),
		And(StepChooseExit(exitSaveAllKey)),
		Then(StepAssertCodexSettingsSaved()),
		And(StepPlantOldHomeSentinel()),
		When(StepStopVM()),
		And(StepResetHomeVolume()),
		And(StepLaunch("run")),
		Then(StepWaitReady()),
		And(StepAssertCodexSettingsInNewHome()),
		When(StepQuitToExit()),
	},
}

// StepAssertCodexSettingsSaved asserts the per-slug config holds the plain
// setting the session added.
func StepAssertCodexSettingsSaved() Step {
	return AsCheck(Step{
		Name: "the per-slug config holds Codex's saved plain setting",
		Run: func(c *Context) error {
			dir, err := journeyScopeDir(c)
			if err != nil {
				return err
			}
			files, err := managedConfigFiles(dir, codexAgentName)
			if err != nil {
				return err
			}
			return codexSavedPlainSettingsProblem(files)
		},
	})
}

// codexSavedPlainSettingsProblem reports a missing or invalid saved Codex
// model_verbosity in the managed config.toml.
func codexSavedPlainSettingsProblem(files map[string]string) error {
	var content string
	for _, file := range slices.Sorted(maps.Keys(files)) {
		if path.Base(file) == "config.toml" {
			content = files[file]
			break
		}
	}
	if content == "" {
		return fmt.Errorf("the managed config.toml is missing")
	}
	settings, err := configdecode.Decode(configdecode.FormatTOML, []byte(content))
	if err != nil {
		return fmt.Errorf("parse the managed config: %w", err)
	}
	if settings[codexModelVerbositySetting] != codexSaveModelVerbosity {
		return fmt.Errorf(
			"the managed config does not hold %s = %s",
			codexModelVerbositySetting,
			codexSaveModelVerbosity,
		)
	}
	return nil
}

// StepAssertCodexSettingsInNewHome checks the saved setting survived a home reset.
func StepAssertCodexSettingsInNewHome() Step {
	return stepAssertCodexSettingsInNewHomeWithRunner(runInShellAside)
}

func stepAssertCodexSettingsInNewHomeWithRunner(runShell worktreeShellRunner) Step {
	pattern := `^[[:space:]]*model_verbosity[[:space:]]*=[[:space:]]*["']` + codexSaveModelVerbosity + `["'][[:space:]]*$`
	command := "test ! -e " + shellQuote(oldHomeSentinelPath) +
		" && test -f " + shellQuote(codexSaveGuestSettings) +
		// Only the lines before the first table header are root settings.
		" && sed " + shellQuote(`/^[[:space:]]*\[/,$d`) + " " + shellQuote(codexSaveGuestSettings) +
		" | grep -Eq " + shellQuote(pattern)
	return AsCheck(Step{
		Name: "the VM's new home has no old-home sentinel and holds Codex's saved plain setting",
		Run: func(c *Context) error {
			return requireShellSuccess(c, runShell, command,
				"checking the new home for no old-home sentinel and the saved plain setting")
		},
	})
}
