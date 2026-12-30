package journeys

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// The strict write-back journey's fixtures. The launcher snippet turns
// opencode2's compaction on; the session turns it off in the managed config the
// agent reads, which is the one change the write-back may save.
const (
	strictWriteBackSnippet       = "opencode-strict-writeback.json"
	strictWriteBackSnippetBody   = `{"compaction":{"auto":true}}`
	strictWriteBackAskedProvider = "anthropic"
	strictWriteBackGuestConfig   = guestHome + "/.config/opencode/opencode.jsonc"
	strictWriteBackManagedFile   = "opencode2/opencode.jsonc"
	compactionOffPattern         = `("auto"[[:space:]]*:[[:space:]]*)false`
)

// strictWriteBackWant is the per-slug managed config the write-back must
// write: the changed setting alone. The stub provider, which the launcher
// writes beside the managed config through its home: manifest, and the
// snippet's unchanged settings stay out.
var strictWriteBackWant = map[string]any{"compaction": map[string]any{"auto": false}}

// strictWriteBackJourney drives selection on Save all: the session changes a
// preselected setting and adds an asked provider entry, which remains out when
// the user accepts the default selection. It has its own project because the VM
// boots under this journey's snippet.
var strictWriteBackJourney = Journey{
	Name:      "strict-config-write-back",
	Harnesses: []string{opencode2AgentName},
	LearnMode: true,
	Steps: []Step{
		Given(StepOwnProject("strictwriteback")),
		And(StepFreshHome()),
		And(StepSeedStub()),
		And(StepEnableLearnMode()),
		And(StepEnableStrictConfigTransfer()),
		And(StepSeedAgentSnippets(map[string]string{strictWriteBackSnippet: strictWriteBackSnippetBody})),
		When(StepLaunch("run", "--learn")),
		When(StepAcceptHostCopyGate()),
		And(StepAnswerHomeVolumeOffer()),
		And(StepExitHarnessSetup()),
		Then(StepWaitReady()),
		When(StepTurnOffCompactionAndAddAskedProviderInGuest()),
		And(StepQuit()),
		And(StepChooseExitWithSaveSelection(
			exitSaveAllKey, "", "Leave out:", "websearch.provider", "compaction.auto",
		)),
		Then(StepAssertStrictWriteBack()),
		And(StepPlantOldHomeSentinel()),
		When(StepStopVM()),
		And(StepResetHomeVolume()),
		And(StepLaunch("run")),
		Then(StepWaitReady()),
		And(StepAssertStrictWriteBackInNewHome()),
		When(StepQuitToExit()),
	},
}

// StepEnableStrictConfigTransfer turns experimental.strict-config-transfer on
// in the journey's isolated launcher config. Like StepEnableLearnMode, it must
// follow StepSeedStub, which writes the launcher config it merges into.
func StepEnableStrictConfigTransfer() Step {
	return Step{Name: "the strict config transfer is on", Run: func(c *Context) error {
		return driver.EnableStrictConfigTransfer(c.Home)
	}}
}

// StepTurnOffCompactionAndAddAskedProviderInGuest changes the snippet's
// compaction setting and picks a web-search provider whose entry the baseline
// lacks, which needs consent, in the managed config inside the VM. It fails
// when the file does not hold the provisioned value, so a reused home cannot
// pass for this session's change.
func StepTurnOffCompactionAndAddAskedProviderInGuest() Step {
	return stepTurnOffCompactionAndAddAskedProviderWithRunner(runInShellAside)
}

func stepTurnOffCompactionAndAddAskedProviderWithRunner(runShell worktreeShellRunner) Step {
	return Step{Name: "the user turns compaction off and adds an asked provider", Run: func(c *Context) error {
		return changeGuestConfig(c, runShell, turnOffCompactionAndAddAskedProviderCommand)
	}}
}

const compactionOnPattern = `("auto"[[:space:]]*:[[:space:]]*)true`

const turnOffCompactionCommand = "grep -Eq '" + compactionOnPattern + "' " + strictWriteBackGuestConfig +
	" && sed -i -E 's/" + compactionOnPattern + "/\\1false/' " + strictWriteBackGuestConfig

const addAskedProviderCommand = "sed -i '1s#{#{\"websearch\":{\"provider\":\"" +
	strictWriteBackAskedProvider + "\"},#' " + strictWriteBackGuestConfig

const turnOffCompactionAndAddAskedProviderCommand = addAskedProviderCommand + " && " + turnOffCompactionCommand

// changeGuestConfig runs command, which changes the managed config inside the
// VM, from a shell beside the running agent.
func changeGuestConfig(c *Context, runShell worktreeShellRunner, command string) error {
	return requireShellSuccess(c, runShell, command, "changing "+strictWriteBackGuestConfig+" in the VM")
}

// StepAssertStrictWriteBack asserts the per-slug managed config holds exactly
// the session's change.
func StepAssertStrictWriteBack() Step {
	return AsCheck(
		Step{Name: "the per-slug managed config holds only the changed setting", Run: func(c *Context) error {
			dir, err := journeyScopeDir(c)
			if err != nil {
				return err
			}
			path := filepath.Join(dir, strictWriteBackManagedFile)
			data, err := os.ReadFile(path)
			if err != nil {
				return fmt.Errorf("read the managed config: %w", err)
			}
			var got map[string]any
			if err := json.Unmarshal(data, &got); err != nil {
				return fmt.Errorf("parse %s: %w", path, err)
			}
			if !reflect.DeepEqual(got, strictWriteBackWant) {
				return fmt.Errorf("%s holds %v, want %v", path, got, strictWriteBackWant)
			}
			return nil
		}},
	)
}

// StepAssertStrictWriteBackInNewHome checks the restarted VM has no old-home
// sentinel and holds the saved setting.
func StepAssertStrictWriteBackInNewHome() Step {
	return stepAssertStrictWriteBackInNewHomeWithRunner(runInShellAside)
}

func stepAssertStrictWriteBackInNewHomeWithRunner(runShell worktreeShellRunner) Step {
	return AsCheck(Step{
		Name: "the VM's new home has no old-home sentinel and holds the saved compaction setting",
		Run: func(c *Context) error {
			configPath := shellQuote(strictWriteBackGuestConfig)
			command := "test ! -e " + shellQuote(oldHomeSentinelPath) +
				" && test -f " + configPath + " && grep -Eq " + shellQuote(compactionOffPattern) + " " + configPath +
				" && ! grep -Fq " + shellQuote("websearch") + " " + configPath
			return requireShellSuccess(c, runShell, command,
				"checking the new home for no old-home sentinel, the saved compaction setting, and no asked provider")
		},
	})
}
