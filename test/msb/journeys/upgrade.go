package journeys

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	"github.com/inoio/agents-sandbox/internal/firstrun"
)

// upgradeHostConfig is opencode2's UC4 host config with the setting the later
// session changes.
func upgradeHostConfig(c *Context) (map[string]string, error) {
	files, err := uc4HostConfig(c)
	if err != nil {
		return nil, err
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(files[opencodeHostConfigRelPath]), &document); err != nil {
		return nil, fmt.Errorf("parse the host config: %w", err)
	}
	document["compaction"] = map[string]any{"auto": true}
	files[opencodeHostConfigRelPath] = mustJSON(document)
	return files, nil
}

// upgradeUnreviewedSetting is a setting the strict policy does not review, so
// only the default copy would save it.
const upgradeUnreviewedSetting = "username"

// StepChangeReviewedAndUnreviewedSettingsInGuest turns compaction off and adds
// upgradeUnreviewedSetting in the managed config inside the VM. It is one shell
// command because a connecting shell provisions the home again, which would
// undo a change made from an earlier one.
func StepChangeReviewedAndUnreviewedSettingsInGuest() Step {
	return stepChangeReviewedAndUnreviewedWithRunner(runInShellAside)
}

func stepChangeReviewedAndUnreviewedWithRunner(runShell worktreeShellRunner) Step {
	const name = "the user turns compaction off and adds an unreviewed setting in the agent's config"
	return Step{Name: name, Run: func(c *Context) error {
		const key = `"` + upgradeUnreviewedSetting + `"`
		command := turnOffCompactionCommand +
			" && sed -i '0,/{/s/{/{" + key + `:"journeys",/' ` + strictWriteBackGuestConfig +
			" && grep -q '" + key + "' " + strictWriteBackGuestConfig
		return changeGuestConfig(c, runShell, command)
	}}
}

// StepProvideNoProviderFile drops the stub's `home:` provider file, so the
// provider comes from the host's config alone. The strict transfer refuses a
// config unit in which two files set the same provider.
func StepProvideNoProviderFile() Step {
	return Step{Name: "the provider comes only from the host's config", Run: StepKeepTheHarnessStateInTheVM().Run}
}

// upgradeJourney is a user who turns the strict config transfer on after the
// default copy wrote their per-slug config (#1455): the next run takes a turn on
// that config, and its strict write-back adds the session's change and keeps
// what the copy wrote. It runs under hostNetwork, which admits the stub.
var upgradeJourney = Journey{
	Name:      "strict-upgrade-from-default-copy",
	Harnesses: []string{opencode2AgentName},
	LearnMode: true,
	Network:   hostNetwork,
	Steps: []Step{
		Given(StepOwnProject("upgrade")),
		And(StepFreshHome()),
		And(StepSeedStub()),
		And(StepEnableLearnMode()),
		And(StepSeedHostConfig(upgradeHostConfig)),
		And(StepProvideNoProviderFile()),
		When(StepLaunch("run")),
		Then(StepAssertFirstRunOffered(firstrun.ChoiceLearnFromHost)),
		When(StepChooseFirstRun(firstrun.ChoiceLearnFromHost)),
		When(StepAcceptHostCopyGate()),
		And(StepAnswerHomeVolumeOffer()),
		And(StepExitHarnessSetup()),
		Then(StepWaitReady()),
		// The learned network policy keeps only the hosts the session reached.
		When(StepSendPrompt(uc4Prompt)),
		Then(StepAssertStubServed()),
		When(StepQuit()),
		And(StepChooseExit(exitSaveAllKey)),
		Then(StepAssertScopeWritten(uc4Scope)),
		When(StepEnableStrictConfigTransfer()),
		And(StepLaunch("run", "--learn")),
		And(StepExitHarnessSetup()),
		Then(StepWaitReady()),
		When(StepSendPrompt("journeys upgrade turn")),
		Then(StepAssertStubServed()),
		And(StepAssertReplyShown()),
		When(StepChangeReviewedAndUnreviewedSettingsInGuest()),
		And(StepQuit()),
		// Save all opens the selection for an unreviewed setting; accepting keeps it left out.
		And(StepChooseExitWithSaveSelection(exitSaveAllKey, "", "Leave out:", upgradeUnreviewedSetting)),
		Then(StepAssertScopeWritten(uc4Scope)),
		And(StepAssertCompactionSavedOff()),
		And(StepAssertUnreviewedSettingLeftOut()),
	},
}

// StepAssertCompactionSavedOff asserts the write-back added the session's change
// to the per-slug managed config.
func StepAssertCompactionSavedOff() Step {
	return AsCheck(Step{Name: "the per-slug managed config holds the changed setting", Run: func(c *Context) error {
		path, got, err := readManagedOpencodeConfig(c)
		if err != nil {
			return err
		}
		if want := strictWriteBackWant["compaction"]; !reflect.DeepEqual(got["compaction"], want) {
			return fmt.Errorf("%s holds compaction %v, want %v", path, got["compaction"], want)
		}
		return nil
	}})
}

// StepAssertUnreviewedSettingLeftOut asserts the write-back was the strict one:
// the per-slug managed config does not hold upgradeUnreviewedSetting.
func StepAssertUnreviewedSettingLeftOut() Step {
	return AsCheck(
		Step{Name: "the per-slug managed config leaves out the unreviewed setting", Run: func(c *Context) error {
			path, got, err := readManagedOpencodeConfig(c)
			if err != nil {
				return err
			}
			if value, saved := got[upgradeUnreviewedSetting]; saved {
				return fmt.Errorf("%s holds the unreviewed %s %v", path, upgradeUnreviewedSetting, value)
			}
			return nil
		}},
	)
}

// readManagedOpencodeConfig reads opencode2's per-slug managed config.
func readManagedOpencodeConfig(c *Context) (string, map[string]any, error) {
	dir, err := journeyScopeDir(c)
	if err != nil {
		return "", nil, err
	}
	path := filepath.Join(dir, strictWriteBackManagedFile)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", nil, fmt.Errorf("read the managed config: %w", err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		return "", nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return path, document, nil
}
