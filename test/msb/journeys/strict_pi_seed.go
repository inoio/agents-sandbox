package journeys

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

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
	piSeedModelsRelPath   = piModelsPath
	piSeedPackage         = "npm:@example/pi-tools@1.0.0"
	piSeedProxy           = "http://proxy.example:8080"
	piSeedPrompt          = "journeys pi strict-seed turn"
	piSeedModel           = "claude-opus-4-6"
	piSeedLevel           = "high"
	// piSeedAccessKeyEnvVar names the host variable the journey's provider
	// reference interpolates, and piSeedAccessValue is its synthetic value, so
	// a leak check can search for it.
	piSeedAccessKeyEnvVar = "JOURNEYS_ACME_API_KEY"
	piSeedAccessValue     = "sk-acme-journeysSyntheticKeyNeverReal-0123"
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
	"defaultProvider":            "acme",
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

// piSeedModelsDocument is the host models.json of the journey. The provider it
// imports names acme's endpoint, whose key is a reference the seed offers to
// create from the host variable; the reviewed dummy key of the host-gateway
// provider travels as written; the fields pi composes or routes around stay
// out, and so does one provider whose only model entry is an image model.
const piSeedModelsDocument = `{
  "$schema": "https://pi.dev/schemas/models.schema.json",
  "providers": {
    "acme": {
      "name": "Acme",
      "baseUrl": "https://acme-gateway.example.net/v1",
      "api": "openai-completions",
      "apiKey": "${` + piSeedAccessKeyEnvVar + `}",
      "headers": {"X-Title": "journeys"},
      "authHeader": true,
      "models": [
        {"id": "acme-chat", "type": "chat", "api": "openai-completions",
         "cost": {"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0},
         "contextWindow": 128000, "maxTokens": 16384}
      ]
    },
    "ollama-host": {
      "name": "Ollama on the host",
      "baseUrl": "http://host.microsandbox.internal:11434/v1",
      "api": "openai-completions",
      "apiKey": "ollama",
      "models": [{"id": "qwen3:8b"}]
    },
    "ollama-local": {
      "baseUrl": "http://localhost:11434/v1",
      "api": "openai-completions",
      "apiKey": "sk-ollama-local-host",
      "models": [{"id": "qwen3-coder:30b", "type": "image"}]
    }
  }
}`

// piSeedHostConfig is the settings and providers the journey's host holds.
func piSeedHostConfig(*Context) (map[string]string, error) {
	return map[string]string{
		piSeedSettingsRelPath: piSeedSettingsDocument,
		piSeedModelsRelPath:   piSeedModelsDocument,
	}, nil
}

// strictPiSeedJourney drives pi's strict seed in a real VM: with
// experimental.strict-config-transfer on, "Learn from my host setup" imports
// the reviewed settings of the host settings.json and the provider entries of
// its models.json into the per-slug scope, drops what pi records about its own
// use, and names what it leaves out. The provider whose reference lacks its
// secret brings the host's secret offer; the reviewed dummy key of the
// host-gateway provider travels as written; pi reaches the stub through a turn.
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
		And(StepSetHostEnv(piSeedAccessKeyEnvVar, piSeedAccessValue)),
		When(StepLaunch("run")),
		Then(StepAssertFirstRunOffered(firstrun.ChoiceLearnFromHost)),
		When(StepChooseFirstRun(firstrun.ChoiceLearnFromHost)),
		When(StepAcceptHostCopyGate()),
		// The provider reference the import takes over lacks its secret, so the
		// offer names the variable, the host, and never the value.
		Then(stepAssertSecretOffer(piSeedAccessKeyEnvVar, "acme-gateway.example.net", piSeedAccessValue)),
		When(StepAcceptSecretOffer()),
		// Neither packages nor httpProxy is offered to take over: the import
		// refuses what runs on the host or redirects its keys, and the summary
		// names the reasons. The provider fields pi composes or routes around
		// stay out beside them, and each provider's endpoint names its host.
		When(StepAcceptImportSummary(
			"providers.acme.baseUrl",
			"providers.acme.apiKey",
			"providers.ollama-host.baseUrl",
			"providers.ollama-host.apiKey",
			"providers.acme.models",
			"Leave out:",
			"providers.acme.headers",
			"providers.acme.compat",
			"providers.acme.oauth",
			"providers.ollama-local.baseUrl",
			"providers.ollama-local.apiKey",
			"providers.ollama-local.models",
			"packages",
			"httpProxy",
			"runs pi packages; install them in the sandbox",
			"sends model requests and keys through a proxy",
		)),
		And(StepAnswerHomeVolumeOffer()),
		Then(StepWaitReady()),
		And(StepAssertPiSeedScope()),
		And(StepAssertVMHoldsOnlyAPlaceholderFor(piSeedAccessKeyEnvVar, piSeedAccessValue)),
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
// the reviewed settings without pi's own state, the schema link, or anything
// the import left out; the providers it imports with the key carried as the
// placeholder of the secret that holds it; and no raw value.
func StepAssertPiSeedScope() Step {
	return AsCheck(Step{
		Name: "the per-slug scope holds the imported settings and providers without pi's state or the left-out settings",
		Run: func(c *Context) error {
			dir, err := journeyScopeDir(c)
			if err != nil {
				return err
			}
			scope := configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: dir}
			managed, settingsErr := os.ReadFile(filepath.Join(scope.AgentConfigDir(piAgentName), "settings.json"))
			if settingsErr != nil {
				return fmt.Errorf("read the managed settings: %w", settingsErr)
			}
			if problem := piSeedScopeProblem(string(managed)); problem != nil {
				return problem
			}
			models, modelsErr := os.ReadFile(filepath.Join(scope.AgentConfigDir(piAgentName), "models.json"))
			if modelsErr != nil {
				return fmt.Errorf("read the managed models: %w", modelsErr)
			}
			return piSeedModelsProblem(string(models))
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
	provider, _ := settings["defaultProvider"].(string)
	if provider != "acme" {
		return fmt.Errorf("want the selector naming the imported provider, got %q:\n%s", provider, managed)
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

// piSeedModelsProblem names what the managed models file holds: the imported
// providers with the reference and the dummy key as written, and none of the
// host's key values, loopback endpoints, or left-out fields.
func piSeedModelsProblem(managed string) error {
	models, err := decodeJSONSettings(managed)
	if err != nil {
		return err
	}
	providers, _ := models["providers"].(map[string]any)
	if providers == nil {
		return fmt.Errorf("want the imported providers:\n%s", managed)
	}
	if _, found := providers["ollama-local"]; found {
		return fmt.Errorf("the managed models hold the loopback provider ollama-local:\n%s", managed)
	}
	acme, _ := providers["acme"].(map[string]any)
	key, _ := acme["apiKey"].(string)
	if key != "${"+piSeedAccessKeyEnvVar+"}" {
		return fmt.Errorf("want acme's key as the reference it is, got %q:\n%s", key, managed)
	}
	ollama, _ := providers["ollama-host"].(map[string]any)
	dummy, _ := ollama["apiKey"].(string)
	if dummy != "ollama" {
		return fmt.Errorf("want the host gateway's dummy key as written, got %q:\n%s", dummy, managed)
	}
	for _, token := range []string{
		"$schema", piSeedAccessValue, "sk-ollama-local-host", "X-Title", "compat", "oauth",
		"localhost", "qwen3-coder",
	} {
		if strings.Contains(managed, token) {
			return fmt.Errorf("the managed models hold %q:\n%s", token, managed)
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
