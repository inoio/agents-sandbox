package journeys

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"time"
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
// selection with what claude-code writes itself: the session picks a model and
// an effort level with its own commands, and Accept saves both preselected lines.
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
		When(StepAcceptHostCopyGate()),
		And(StepAnswerHomeVolumeOffer()),
		And(StepExitHarnessSetup()),
		Then(StepWaitReady()),
		When(StepRunClaudeCommand("/model "+claudeSaveModel, `"model": "`+claudeSaveModel+`"`)),
		And(StepRunClaudeCommand("/effort "+claudeSaveEffort, `"effortLevel": "`+claudeSaveEffort+`"`)),
		And(StepQuit()),
		And(StepChooseExitWithSaveSelection(exitReviewKey, "", "model", "effortLevel")),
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

const clearInputLineKey = "\x15" // Ctrl-U

const (
	slashCommandAttempts = 5
	// slashCommandSubmitPause lets the TUI take the typed command before Enter.
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="A one-millisecond tuning delta is not a stable behavioral contract; the test covers ordering and a positive wait."
	slashCommandSubmitPause = 500 * time.Millisecond
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="A one-second budget adjustment is host-dependent; unit tests cover polling with short synthetic budgets."
	slashCommandEffectWait = 12 * time.Second
)

// StepRunClaudeCommand types a slash command and waits until claude-code's
// settings in the VM hold saved, which also shows that the command ran.
func StepRunClaudeCommand(command, saved string) Step {
	return stepRunClaudeCommandWithRunner(command, saved, runInShellAside, slashCommandTiming{
		attempts:    slashCommandAttempts,
		submitPause: slashCommandSubmitPause,
		effectWait:  slashCommandEffectWait,
	})
}

func stepRunClaudeCommandWithRunner(
	command, saved string, runShell worktreeShellRunner, timing slashCommandTiming,
) Step {
	return Step{Name: "the user runs " + command, Run: func(c *Context) error {
		runTiming := timing
		runTiming.submitPause = c.scaled(runTiming.submitPause)
		runTiming.effectWait = c.scaled(runTiming.effectWait)
		ses, err := session(c)
		if err != nil {
			return err
		}
		check := "grep -qF " + shellQuote(saved) + " " + claudeGuestSettings
		done, err := submitUntilEffective(ses, command, runTiming, func() (bool, error) {
			code, _, checkErr := runShell(c, check)
			return code == 0, checkErr
		})
		if err != nil {
			return err
		}
		if !done {
			return fmt.Errorf("%s did not save %s: %s", command, saved, ses.OutputTail())
		}
		return nil
	}}
}

type slashCommandTiming struct {
	attempts                int
	submitPause, effectWait time.Duration
}

// submitUntilEffective clears the input line, types command and submits it,
// again until effective reports true. It does not wait for an echo: a TUI that
// redraws only changes prints nothing for a line retyped unchanged. The command
// must be one that may run twice.
func submitUntilEffective(
	terminal echoTerminal, command string, timing slashCommandTiming, effective func() (bool, error),
) (bool, error) {
	for range timing.attempts {
		if terminal.HasExited() {
			return false, errors.New("the harness exited before the command took effect")
		}
		if err := terminal.Write([]byte(clearInputLineKey + command)); err != nil {
			return false, fmt.Errorf("type the command: %w", err)
		}
		<-time.After(timing.submitPause)
		if err := terminal.Write([]byte("\r")); err != nil {
			return false, fmt.Errorf("submit the command: %w", err)
		}
		var checkErr error
		done := false
		_ = pollUntil(timing.effectWait, stubPollInterval, func() (bool, error) {
			done, checkErr = effective()
			return done || checkErr != nil, nil
		}, func() error { return nil })
		if done || checkErr != nil {
			return done, checkErr
		}
	}
	return false, nil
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
