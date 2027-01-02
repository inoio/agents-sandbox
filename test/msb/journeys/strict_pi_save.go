package journeys

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/firstrun"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// The pi strict save journey's guest edits: the reviewed theme the save covers,
// an unreviewed key, the display name of the imported provider, and the enabled
// flag of the imported MCP server. pi's own runtime writes are unverified, so
// the changes go through the guest files the way a user writes them.
const (
	piSavePrompt = "journeys pi save settings"
	// piSaveTheme is the reviewed setting the save covers, and
	// piSaveUnreviewedValue the value of one key agents-sandbox does not review,
	// so its own line starts under Leave out.
	piSaveTheme           = "light"
	piSaveUnreviewedValue = `["share-prompt"]`
	// piSaveProviderName is the display name the guest edits pi's provider to;
	// the save leaves it out per file, with the per-file warning it prints.
	piSaveProviderName = "Acme2"

	piSaveGuestSettings = guestHome + "/.pi/agent/settings.json"
	piSaveGuestModels   = guestHome + "/" + piModelsPath
	piSaveGuestMCP      = guestHome + "/" + piMCPConfigPath

	piSaveModelsNotice = "Did not save 1 changed setting(s) in `.pi/agent/models.json`: only settings in " +
		"`settings.json` are saved. Set them there, or in your agents-sandbox config when it provides that file."
	piSaveMCPNotice = "Did not save 1 changed setting(s) in `.pi/agent/mcp.json`: only settings in " +
		"`settings.json` are saved. Set them there, or in your agents-sandbox config when it provides that file."
)

// piSaveSettingsDocument is the guest settings.json the journey writes: the
// seed's imported settings with the reviewed theme and the unreviewed key
// beside them, plus the valuable state keys pi's own summary screen needs. It
// is a whole rewrite, so the file the session attends is one the launcher and
// pi both read, whatever keys the launcher merged in before.
func piSaveSettingsDocument() string {
	return `{"radiusIntroShown":true,"defaultProjectTrust":"ask",` +
		`"defaultThinkingLevel":"` + piSeedLevel + `",` +
		`"defaultProvider":"` + stubProviderID + `","defaultModel":"` + stubProviderModel + `",` +
		`"images":{"autoResize":true,"blockImages":true},` +
		`"compaction":{"enabled":true,"reserveTokens":16384},` +
		`"codemode":{"mode":"on"},"theme":"` + piSaveTheme + `",` +
		`"quietStartup":true,"transport":"auto","cacheWarming":"idle",` +
		`"defaultTools":["read","bash","-powershell"],` +
		`"warnings":{"anthropicExtraUsage":false},"notices":{"cacheMisses":true},` +
		`"thinkingBudgets":{"low":1024},"experimentalFlags":` + piSaveUnreviewedValue + `}`
}

// piSaveGuestEdits is the shell command path edits the journey's guest edits:
// the settings rewrite, the display name of the imported provider, and the
// enabled flag of the imported MCP server, in the order the save names them.
func piSaveGuestEdits() string {
	settings := fmt.Sprintf("printf '%%s\\n' %s > %s", shellQuote(piSaveSettingsDocument()), piSaveGuestSettings)
	provider := fmt.Sprintf("sed -i %s %s", shellQuote(piSaveProviderNameEdit), piSaveGuestModels)
	mcp := fmt.Sprintf("sed -i %s %s", shellQuote(piSaveMCPEnabledEdit), piSaveGuestMCP)
	return settings + " && " + provider + " && " + mcp
}

// piSaveProviderNameEdit and piSaveMCPEnabledEdit are the sed scripts the guest
// edit applies to the pretty-printed files the launcher writes into the VM.
var (
	piSaveProviderNameEdit = `s/"name": "Acme"/"name": "` + piSaveProviderName + `"/`
	piSaveMCPEnabledEdit   = `s/"enabled": false/"enabled": true/`
)

// keepingManagedModels runs step with the stub's home files dropped, so the VM
// holds the models file the seed imported, which declares the stub provider
// itself. A stub file at that path replaces it, and its literal key refuses the
// whole write-back unit.
func keepingManagedModels(step Step) Step {
	run := step.Run
	step.Run = func(c *Context) error {
		c.Harness.Stub.HomeFiles = nil
		return run(c)
	}
	return step
}

// StepEditPiSaveFiles applies the journey's guest edits beside the session
// shell, the way a user rewriting pi's files by hand would, and verifies the
// commands returned cleanly.
func StepEditPiSaveFiles() Step {
	return Step{Name: "the guest edits the managed files", Run: func(c *Context) error {
		// gomutants:disable-next-line BRANCH_IF reason="a failing shell aside re-raises the edits' exit below, which the step reports the same way"
		if err := requireShellSuccess(c, runInShellAside, piSaveGuestEdits(), "apply the guest pi edits"); err != nil {
			return err
		}
		return nil
	}}
}

// strictPiSaveJourney drives pi's strict write-back in a real VM: after the
// host seed imported the reviewed settings, providers and MCP servers, the
// session's guest edits name one reviewed setting, one unreviewed key, and an
// uncompared change in each other unit member. A decline saves nothing; the
// save writes the reviewed setting into the per-slug config, leaves the
// unreviewed line and the provider and MCP changes out, prints the per-file
// warning, and the saved setting survives a home reset.
var strictPiSaveJourney = Journey{
	Name:      "strict-pi-save",
	Harnesses: []string{piAgentName},
	LearnMode: true,
	Network:   hostNetwork,
	Steps: []Step{
		Given(StepOwnProject("strictpisave")),
		And(StepFreshHome()),
		And(keepingManagedModels(StepSeedStub())),
		And(StepEnableLearnMode()),
		And(StepEnableStrictConfigTransfer()),
		And(StepSeedHostConfig(piSeedHostConfig)),
		And(StepSetHostEnv(piSeedAccessKeyEnvVar, piSeedAccessValue)),
		When(StepLaunch("run")),
		Then(StepAssertFirstRunOffered(firstrun.ChoiceLearnFromHost)),
		When(StepChooseFirstRun(firstrun.ChoiceLearnFromHost)),
		When(StepAcceptHostCopyGate()),
		// The seed flow the strict-pi-seed journey pins too: the provider whose
		// key the import interpolates brings the secret offer, the summary
		// names the imported settings and the left-outs, and the endpoints the
		// import asks about at every import are each taken over.
		Then(stepAssertSecretOffer(piSeedAccessKeyEnvVar+" -> "+piSeedAcmeHost, piSeedAccessValue)),
		When(StepAcceptSecretOffer()),
		When(StepAcceptImportSummary(
			"providers.acme.baseUrl",
			"providers.acme.apiKey",
			"providers.ollama-host.baseUrl",
			"providers.ollama-host.apiKey",
			"providers.acme.models",
			"mcpServers.docs",
			"mcpServers.local",
			"Leave out:",
			"packages",
			"httpProxy",
		)),
		When(stepTakeOverUndecidedSetting("defaultProvider")),
		When(StepTakeOverEndpoint(fixedHost(piSeedAcmeHost))),
		When(stepTakeOverGatewayEndpoints("ollama-host", stubProviderID)),
		And(StepAnswerHomeVolumeOffer()),
		Then(StepWaitReady()),
		And(StepAssertPiSeedScope()),
		// The session edits the managed files the way pi's own provider and
		// MCP writes would, and the exit prompt answers with Discard: a decline
		// writes nothing.
		When(StepEditPiSaveFiles()),
		And(StepSendPrompt(piSavePrompt)),
		Then(StepAssertReplyShown()),
		When(StepQuit()),
		And(StepChooseExit(exitDiscardKey)),
		Then(StepAssertPiSaveDecline()),
		When(StepStopVM()),
		// The launcher restored its own keys in the guest's files, so the guest
		// edits again: this time the exit prompt reaches Review and save, whose
		// selection holds the reviewed theme and the unreviewed key.
		When(StepLaunch("run", "--learn")),
		And(StepAnswerHomeVolumeOffer()),
		When(StepEditPiSaveFiles()),
		And(StepSendPrompt(piSavePrompt)),
		Then(StepAssertReplyShown()),
		When(StepQuit()),
		And(StepChooseExitWithSaveSelection(exitReviewKey, "", "theme", "experimentalFlags")),
		Then(StepAssertPiSaveScope()),
		And(StepAssertPiSaveNotices()),
		And(StepPlantOldHomeSentinel()),
		When(StepStopVM()),
		And(StepResetHomeVolume()),
		And(StepLaunch("run")),
		Then(StepWaitReady()),
		And(StepAssertPiSavedSettingsSurvive()),
		When(StepQuitToExit()),
	},
}

// StepAssertPiSaveDecline asserts that the launcher wrote nothing of the
// declined session's guest edits: the per-slug settings still hold the seed's
// own dark theme.
func StepAssertPiSaveDecline() Step {
	return AsCheck(Step{
		Name: "the per-slug settings hold the seed's theme after the decline",
		Run: func(c *Context) error {
			settings, err := readPiScopeFile(c, "settings.json")
			if err != nil {
				return err
			}
			saved, err := decodeJSONSettings(settings)
			if err != nil {
				return err
			}
			if saved["theme"] != "dark" {
				return fmt.Errorf("the decline changed the managed theme to %v:\n%s", saved["theme"], settings)
			}
			return nil
		},
	})
}

// StepAssertPiSaveScope asserts what the save wrote: the per-slug settings
// carry the session's reviewed theme without the unreviewed key pi's own
// runtime state or the settings the import leaves out, and the provider and
// MCP files hold the seed's imported values alone.
func StepAssertPiSaveScope() Step {
	return AsCheck(Step{
		Name: "the per-slug scope holds the saved theme and the seed's provider and MCP values",
		Run: func(c *Context) error {
			settings, err := readPiScopeFile(c, "settings.json")
			if err != nil {
				return err
			}
			if problem := piSaveSettingsProblem(settings); problem != nil {
				return problem
			}
			if problem := piSaveProviderScopeProblem(c); problem != nil {
				return problem
			}
			return piSaveMCPScopeProblem(c)
		},
	})
}

// piSaveProviderScopeProblem names what the per-slug models file holds that the
// save must not have written.
func piSaveProviderScopeProblem(c *Context) error {
	models, err := readPiScopeFile(c, "models.json")
	if err != nil {
		return err
	}
	saved, err := decodeJSONSettings(models)
	if err != nil {
		return err
	}
	providers, _ := saved["providers"].(map[string]any)
	if providers == nil {
		return fmt.Errorf("want the imported providers:\n%s", models)
	}
	if name, _ := providers["acme"].(map[string]any)["name"].(string); name != "Acme" {
		return fmt.Errorf("the save changed the provider's name to %q:\n%s", name, models)
	}
	if strings.Contains(models, piSaveProviderName) {
		return fmt.Errorf("the save wrote the session's provider name:\n%s", models)
	}
	return nil
}

// piSaveMCPScopeProblem names what the per-slug mcp file holds that the save
// must not have written.
func piSaveMCPScopeProblem(c *Context) error {
	mcp, err := readPiScopeFile(c, "mcp.json")
	if err != nil {
		return err
	}
	saved, err := decodeJSONSettings(mcp)
	if err != nil {
		return err
	}
	servers, _ := saved["mcpServers"].(map[string]any)
	docs, _ := servers["docs"].(map[string]any)
	if flag, found := docs["enabled"]; found && flag == true {
		return fmt.Errorf("the save wrote the session's enabled flag:\n%s", mcp)
	}
	return nil
}

func piSaveSettingsProblem(managed string) error {
	settings, err := decodeJSONSettings(managed)
	if err != nil {
		return err
	}
	if settings["theme"] != piSaveTheme {
		return fmt.Errorf("the managed settings hold theme %v, want %q:\n%s", settings["theme"], piSaveTheme, managed)
	}
	for _, absent := range []string{
		"experimentalFlags", "deviceId", "trackingId", "packages", "httpProxy",
	} {
		if _, found := settings[absent]; found {
			return fmt.Errorf("the managed settings hold %q:\n%s", absent, managed)
		}
	}
	return nil
}

// StepAssertPiSaveNotices asserts the per-file warnings the save prints for the
// changed provider and MCP members, never their values.
func StepAssertPiSaveNotices() Step {
	return AsCheck(Step{
		Name: "the save names the provider and MCP changes per file",
		Run: func(c *Context) error {
			ses, err := session(c)
			if err != nil {
				return err
			}
			output := driver.StripANSI(ses.Output())
			for _, notice := range []string{piSaveModelsNotice, piSaveMCPNotice} {
				if !strings.Contains(output, notice) {
					return fmt.Errorf("the save did not report %q; output: %s", notice, ses.OutputTail())
				}
			}
			return nil
		},
	})
}

// StepAssertPiSavedSettingsSurvive asserts the per-slug settings still hold the
// session's saved theme after a home reset, and the VM holds no old-home
// sentinel.
func StepAssertPiSavedSettingsSurvive() Step {
	return AsCheck(Step{
		Name: "the reset home holds no old-home sentinel and the saved theme",
		Run: func(c *Context) error {
			command := "test ! -e " + shellQuote(oldHomeSentinelPath)
			if code, ses, err := runInShellAside(c, command); err != nil || code != 0 {
				return fmt.Errorf(
					"the reset home holds the old-home sentinel (exit %d): %w\n%s",
					code,
					err,
					ses.OutputTail(),
				)
			}
			settings, err := readPiScopeFile(c, "settings.json")
			if err != nil {
				return err
			}
			return piSaveSettingsProblem(settings)
		},
	})
}

// readPiScopeFile reads a pi file of the journey's per-slug scope.
func readPiScopeFile(c *Context, name string) (string, error) {
	dir, err := journeyScopeDir(c)
	if err != nil {
		return "", err
	}
	scope := configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: dir}
	content, err := os.ReadFile(filepath.Join(scope.AgentConfigDir(piAgentName), name))
	if err != nil {
		return "", fmt.Errorf("read the managed %s: %w", name, err)
	}
	return string(content), nil
}
