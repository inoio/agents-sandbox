package journeys

import (
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
)

// The claude-code strict save journey's fixtures: a model the session picks
// with /model and the effort level it sets for it with /effort.
const (
	claudeSaveModel       = "claude-opus-5-5"
	claudeSaveEffort      = "high"
	claudeSaveManagedFile = "settings.json"
	claudeGuestSettings   = guestHome + "/.claude/settings.json"
)

// strictClaudeSaveJourney drives the strict config transfer's claude-code
// write-back with what claude-code writes itself: the session picks a model and
// an effort level with its own commands, and Save all writes both into the
// per-slug managed settings.
var strictClaudeSaveJourney = Journey{
	Name:      "strict-claude-save",
	Harnesses: []string{claudeCodeAgentName},
	LearnMode: true,
	// The stub listens on the host.
	Network: hostNetwork,
	Steps: []Step{
		Given(StepOwnProject("strictclaudesave")),
		And(StepFreshHome()),
		And(StepSeedStub()),
		And(StepEnableLearnMode()),
		And(StepEnableStrictConfigTransfer()),
		And(StepConfigureLauncherEnv()),
		When(StepLaunch("run", "--learn")),
		And(StepExitHarnessSetup()),
		Then(StepWaitReady()),
		When(StepRunClaudeCommand("/model "+claudeSaveModel, `"model": "`+claudeSaveModel+`"`)),
		And(StepRunClaudeCommand("/effort "+claudeSaveEffort, `"effortLevel": "`+claudeSaveEffort+`"`)),
		And(StepQuit()),
		And(StepChooseExit(exitSaveAllKey)),
		Then(StepAssertClaudeSettingsSaved()),
		And(StepPlantOldHomeSentinel()),
		When(StepStopVM()),
		And(StepResetHomeVolume()),
		And(StepLaunch("run")),
		Then(StepWaitReady()),
		And(StepAssertClaudeSettingsInNewHome()),
		When(StepQuitToExit()),
	},
}

// clearedLineTerminal empties the input line before each write. A retyped slash
// command appended to its first, late-echoed copy is an unknown command.
type clearedLineTerminal struct{ echoTerminal }

func (terminal clearedLineTerminal) Write(input []byte) error {
	return terminal.echoTerminal.Write(append([]byte(clearInputLineKey), input...))
}

const clearInputLineKey = "\x15" // Ctrl-U

// StepRunClaudeCommand types a slash command and waits until claude-code's
// settings in the VM hold saved, which also shows that the command ran.
func StepRunClaudeCommand(command, saved string) Step {
	return Step{Name: "the user runs " + command, Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		if err := typeUntilEchoed(
			clearedLineTerminal{ses},
			command,
			promptTypeAttempts,
			scaled(promptEchoWait),
		); err != nil {
			return err
		}
		if err := ses.Write([]byte("\r")); err != nil {
			return err
		}
		check := "grep -qF " + shellQuote(saved) + " " + claudeGuestSettings
		return pollUntil(scaled(stubTurnTimeout), stubPollInterval, func() (bool, error) {
			code, _, err := runInShellAside(c, check)
			return code == 0, err
		}, func() error {
			return fmt.Errorf("%s did not save %s: %s", command, saved, ses.OutputTail())
		})
	}}
}

// StepAssertClaudeSettingsSaved asserts the per-slug managed settings hold the
// session's model and effort level.
func StepAssertClaudeSettingsSaved() Step {
	return AsCheck(Step{
		Name: "the per-slug managed settings hold the model and its effort level",
		Run: func(c *Context) error {
			dir, err := journeyScopeDir(c)
			if err != nil {
				return err
			}
			files, err := managedConfigFiles(dir, claudeCodeAgentName)
			if err != nil {
				return err
			}
			return claudeSavedSettingsProblem(files)
		},
	})
}

// StepAssertClaudeSettingsInNewHome checks the restarted VM has no old-home
// sentinel and holds the saved settings.
func StepAssertClaudeSettingsInNewHome() Step {
	return stepAssertClaudeSettingsInNewHomeWithRunner(runInShellAside)
}

func stepAssertClaudeSettingsInNewHomeWithRunner(runShell worktreeShellRunner) Step {
	return AsCheck(Step{
		Name: "the VM's new home has no old-home sentinel and holds the saved model and effort level",
		Run: func(c *Context) error {
			settingsPath := shellQuote(claudeGuestSettings)
			command := "test ! -e " + shellQuote(oldHomeSentinelPath) +
				" && test -f " + settingsPath +
				" && grep -qF " + shellQuote(`"model": "`+claudeSaveModel+`"`) + " " + settingsPath +
				" && grep -qF " + shellQuote(`"effortLevel": "`+claudeSaveEffort+`"`) + " " + settingsPath
			return requireShellSuccess(c, runShell, command,
				"checking the new home for no old-home sentinel and the saved model and effort level")
		},
	})
}

// claudeSavedSettingsProblem reports what the managed settings among files,
// keyed by path, lack of the session's model and effort level.
func claudeSavedSettingsProblem(files map[string]string) error {
	var content string
	for _, file := range slices.Sorted(maps.Keys(files)) {
		if path.Base(file) == claudeSaveManagedFile {
			content = files[file]
		}
	}
	var settings struct {
		Model         string `json:"model"`
		ModelSettings map[string]struct {
			EffortLevel string `json:"effortLevel"`
		} `json:"modelSettings"`
	}
	if err := json.Unmarshal([]byte(content), &settings); err != nil {
		return fmt.Errorf("parse the managed settings %q: %w", content, err)
	}
	if settings.Model != claudeSaveModel {
		return fmt.Errorf("the managed settings hold model %q, want %q", settings.Model, claudeSaveModel)
	}
	if effort := settings.ModelSettings[claudeSaveModel].EffortLevel; effort != claudeSaveEffort {
		return fmt.Errorf(
			"the managed settings hold effort %q for %s, want %q",
			effort,
			claudeSaveModel,
			claudeSaveEffort,
		)
	}
	return nil
}
