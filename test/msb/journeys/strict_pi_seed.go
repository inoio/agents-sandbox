package journeys

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/firstrun"
)

// The pi strict-seed journey's host: settings.json with reviewed settings, the
// state keys pi records its own use in, and the settings the import leaves out.
// The transfer's shape rules refuse a bare word under a key their Session
// marker names, so the journey's host carries no sessionShareDestination (see
// pi_policy_test.go); the summary stays asked as listed.
const (
	piSeedSettingsRelPath = ".pi/agent/settings.json"
	piSeedPackage         = "npm:@example/pi-tools@1.0.0"
	piSeedProxy           = "http://proxy.example:8080"
	piSeedPrompt          = "journeys pi strict-seed turn"
	piSeedModel           = "claude-opus-4-6"
	piSeedLevel           = "high"
)

// piSeedSettingsDocument is the host settings.json of the journey. The legacy
// keys pi migrates stay out: the import asks about each undecided one after the
// summary, and this journey pins the settings import and the left-out names.
var piSeedSettingsDocument = mustJSON(map[string]any{
	"$schema":                    "https://pi.dev/schemas/settings.schema.json",
	"lastChangelogVersion":       "1.12.0",
	"radiusIntroShown":           true,
	"extensionChangelogVersions": map[string]any{"codemode": "1.12.0"},
	"deviceId":                   "0d9c1d33-9d68-4758-927c-5c047874b8a4",
	"defaultProjectTrust":        "ask",
	"defaultThinkingLevel":       piSeedLevel,
	"defaultModel":               piSeedModel,
	"images":                     map[string]any{"autoResize": true, "blockImages": true},
	"compaction":                 map[string]any{"enabled": true, "reserveTokens": 16384},
	"codemode":                   map[string]any{"mode": "on", "inlineBudget": 0},
	"theme":                      "dark",
	"quietStartup":               true,
	"transport":                  "auto",
	"cacheWarming":               "idle",
	"defaultTools":               []string{"read", "bash", "-powershell"},
	"warnings":                   map[string]any{"anthropicExtraUsage": false},
	"notices":                    map[string]any{"cacheMisses": true},
	"thinkingBudgets":            map[string]any{"low": 1024},
	"packages":                   []string{piSeedPackage},
	"httpProxy":                  piSeedProxy,
})

// piSeedHostConfig is the settings the journey's host holds; the stub serves
// pi's models file beside it until that file's rows land.
func piSeedHostConfig(*Context) (map[string]string, error) {
	return map[string]string{piSeedSettingsRelPath: piSeedSettingsDocument}, nil
}

// strictPiSeedJourney drives pi's settings-only strict seed in a real VM: with
// experimental.strict-config-transfer on, "Learn from my host setup" imports
// the reviewed settings of the host settings.json into the per-slug scope,
// drops what pi recorded about its own use, and names what it leaves out.
// The copy answers no question about the left-out settings, and pi reaches the
// stub through a turn.
var strictPiSeedJourney = Journey{
	Name:      "strict-pi-seed",
	Harnesses: []string{piAgentName},
	Network:   hostNetwork,
	Steps: []Step{
		Given(StepOwnProject("strictpiseed")),
		And(StepFreshHome()),
		And(StepSeedStub()),
		And(StepEnableLearnMode()),
		And(StepEnableStrictConfigTransfer()),
		And(StepSeedHostConfig(piSeedHostConfig)),
		When(StepLaunch("run")),
		Then(StepAssertFirstRunOffered(firstrun.ChoiceLearnFromHost)),
		When(StepChooseFirstRun(firstrun.ChoiceLearnFromHost)),
		When(StepAcceptHostCopyGate()),
		// Neither packages nor httpProxy is offered to take over: the import
		// refuses what runs on the host or redirects its keys, and the summary
		// names the reasons.
		When(StepAcceptImportSummary(
			"Leave out:",
			"packages",
			"httpProxy",
			"runs pi packages; install them in the sandbox",
			"sends model requests and keys through a proxy",
		)),
		And(StepAnswerHomeVolumeOffer()),
		Then(StepWaitReady()),
		And(StepAssertPiSeedScope()),
		When(StepSendPrompt(piSeedPrompt)),
		Then(StepAssertReplyShown()),
		// The seed proposes no save: pi's write-back does not exist until the
		// reviewed save lands, so the user answers the exit prompt with
		// Discard, which writes nothing.
		When(StepQuit()),
		And(StepChooseExit(exitDiscardKey)),
	},
}

// StepAssertPiSeedScope asserts what the scope holds of the host's pi setup:
// the reviewed settings, without pi's own state, the schema link, or anything
// the import left out.
func StepAssertPiSeedScope() Step {
	return AsCheck(Step{
		Name: "the per-slug scope holds the imported settings without pi's state or the left-out settings",
		Run: func(c *Context) error {
			dir, err := journeyScopeDir(c)
			if err != nil {
				return err
			}
			scope := configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: dir}
			managed, err := os.ReadFile(filepath.Join(scope.AgentConfigDir(piAgentName), "settings.json"))
			if err != nil {
				return fmt.Errorf("read the managed settings: %w", err)
			}
			return piSeedScopeProblem(string(managed))
		},
	})
}

func piSeedScopeProblem(managed string) error {
	settings, err := decodeJSONSettings(managed)
	if err != nil {
		return err
	}
	if settings["theme"] != "dark" || settings["quietStartup"] != true {
		return fmt.Errorf("want the managed settings with the imported preferences:\n%s", managed)
	}
	tools, _ := settings["defaultTools"].([]any)
	if len(tools) != 3 || tools[0] != "read" || tools[1] != "bash" || tools[2] != "-powershell" {
		return fmt.Errorf("want the managed settings with pi's narrowed tools:\n%s", managed)
	}
	for _, absent := range []string{
		"$schema", "lastChangelogVersion", "radiusIntroShown", "deviceId", "packages", "httpProxy",
	} {
		if _, found := settings[absent]; found {
			return fmt.Errorf("the managed settings hold %q:\n%s", absent, managed)
		}
	}
	return nil
}

// decodeJSONSettings decodes the managed settings as pi's own loader would:
// strict plain JSON after the launcher wrote it.
func decodeJSONSettings(content string) (map[string]any, error) {
	settings, err := configdecode.Decode(configdecode.FormatJSON, []byte(content))
	if err != nil {
		return nil, fmt.Errorf("decode the managed settings: %w", err)
	}
	return settings, nil
}
