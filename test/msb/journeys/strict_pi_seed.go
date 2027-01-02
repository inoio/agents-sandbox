package journeys

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/firstrun"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// The pi strict-seed journey's host: settings.json with reviewed settings, the
// state keys pi records its own use in, and the settings the import leaves out.
// The transfer's shape rules refuse a bare word under a key their Session
// marker names, so the journey's host carries no sessionShareDestination (see
// pi_policy_test.go); the summary stays asked as listed.
const (
	piSeedSettingsRelPath = ".pi/agent/settings.json"
	piSeedModelsRelPath   = piModelsPath
	piSeedMCPRelPath      = piMCPConfigPath
	piSeedMCPURL          = "https://mcp.journeys.example/mcp"
	piSeedPackage         = "npm:@example/pi-tools@1.0.0"
	piSeedProxy           = "http://proxy.example:8080"
	piSeedPrompt          = "journeys pi strict-seed turn"
	piSeedLevel           = "high"
	// piSeedAcmeHost is the remote host of the provider whose key the import
	// interpolates, and the one the secret offer names.
	piSeedAcmeHost        = "acme-gateway.example.net"
	piSeedAccessKeyEnvVar = "JOURNEYS_ACME_API_KEY"
	piSeedAccessValue     = "sk-acme-journeysSyntheticKeyNeverReal-0123"
	// piGatewayEndpointWarning starts the question's warning about a provider
	// endpoint on the host gateway: the import asks about one at every import
	// and names the network profile that allows the host. The warning is the
	// ask's own wording, so no summary line matches it first.
	piGatewayEndpointWarning = "Warning: it sends requests through the host gateway"
)

// piSeedSettingsDocument is the host settings.json of the journey. The legacy
// keys pi migrates stay out: the import asks about each undecided one after the
// summary, and this journey pins the settings import and the left-out names.
// The selected provider is the stub provider the models import takes over, so
// the pair pi starts from resolves beside the stub home: file.
var piSeedSettingsDocument = mustJSON(map[string]any{
	"$schema":                    "https://pi.dev/schemas/settings.schema.json",
	"lastChangelogVersion":       "1.12.0",
	"radiusIntroShown":           true,
	"extensionChangelogVersions": map[string]any{"codemode": "1.12.0"},
	"deviceId":                   "0d9c1d33-9d68-4758-927c-5c047874b8a4",
	"defaultProjectTrust":        "ask",
	"defaultThinkingLevel":       piSeedLevel,
	"defaultModel":               stubProviderModel,
	"defaultProvider":            stubProviderID,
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

// piSeedModelsDocument renders the host models.json of the journey. The acme
// provider imports with its key as the reference the seed offers to create from
// the host variable; the reviewed dummy key of each host-gateway provider
// travels as written; the fields pi composes or routes around stay out, and so
// does one provider whose only model entry is an image model. The stub provider
// the settings and --model select declares both of the stub's models, so pi
// resolves its pair beside whatever the home: stub file holds.
func piSeedModelsDocument(addr string) string {
	return `{
  "$schema": "https://pi.dev/schemas/models.schema.json",
  "providers": {
    "acme": {
      "name": "Acme",
      "baseUrl": "https://` + piSeedAcmeHost + `/v1",
      "api": "openai-completions",
      "apiKey": "${` + piSeedAccessKeyEnvVar + `}",
      "headers": {"X-Title": "journeys", "Cookie": "session=cookie-secret"},
      "compat": {"imageInput": "images"},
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
    "` + stubProviderID + `": {
      "name": "The journey stub",
      "baseUrl": "` + addr + `/v1",
      "api": "openai-completions",
      "apiKey": "ollama",
      "models": [{"id": "` + stubProviderModel + `"}, {"id": "` + stubTitleModel + `"}]
    },
    "ollama-local": {
      "baseUrl": "http://localhost:11434/v1",
      "api": "openai-completions",
      "apiKey": "sk-ollama-local-host",
      "models": [{"id": "qwen3-coder:30b", "type": "image"}]
    }
  }
}`
}

// piSeedMCPDocument is the host mcp.json of the journey: one remote HTTP
// server the import takes over and one stdio server whose program stays out.
var piSeedMCPDocument = mustJSON(map[string]any{
	"$schema": "https://pi.dev/schemas/mcp.schema.json",
	"mcpServers": map[string]any{
		"docs": map[string]any{
			"type":    "http",
			"url":     piSeedMCPURL,
			"enabled": false,
		},
		"local": map[string]any{
			"command": "npx",
			"args":    []string{"-y", "@example/journeys-mcp"},
		},
	},
})

// piSeedHostConfig is the settings, providers and MCP servers the journey's
// host holds.
func piSeedHostConfig(c *Context) (map[string]string, error) {
	if c.Stub == nil {
		return nil, errors.New("no stub provider on the context; seed it first")
	}
	return map[string]string{
		piSeedSettingsRelPath: piSeedSettingsDocument,
		piSeedModelsRelPath:   piSeedModelsDocument(c.Stub.Addr()),
		piSeedMCPRelPath:      piSeedMCPDocument,
	}, nil
}

// strictPiSeedJourney drives pi's strict seed in a real VM: with
// experimental.strict-config-transfer on, "Learn from my host setup" imports
// the reviewed settings of the host settings.json and the provider entries of
// its models.json into the per-slug scope, drops what pi records about its own
// use, and names what it leaves out. The provider whose reference lacks its
// secret brings the host's secret offer; the endpoints the import asks about at
// every import are each taken over; the reviewed dummy key of the host-gateway
// provider travels as written; pi reaches the stub through a turn.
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
		// offer names the variable and its host, and never the value. pi sends
		// a resolved key on any header of its API, so the created secret has no
		// header limit and the offer line names none.
		Then(stepAssertSecretOffer(piSeedAccessKeyEnvVar+" -> "+piSeedAcmeHost, piSeedAccessValue)),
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
			"providers.acme.headers.Cookie",
			"providers.acme.compat",
			"providers.ollama-local.baseUrl",
			"providers.ollama-local.apiKey",
			"providers.ollama-local.models",
			"mcpServers.docs",
			"mcpServers.local",
			"packages",
			"httpProxy",
			"runs a program",
			"runs pi packages; install them in the sandbox",
			"sends model requests and keys through a proxy",
		)),
		// The reviewed provider choice is its own to take over: the summary
		// stays undecided on pi's selector and asks, and after it the endpoints
		// the import asks about at every import are each taken over, the
		// review's order through the file: the unreviewed storage host first,
		// then the host-gateway baseUrl rows in the order the file declares
		// them.
		When(stepTakeOverUndecidedSetting("defaultProvider")),
		When(StepTakeOverEndpoint(fixedHost(piSeedAcmeHost))),
		When(stepTakeOverGatewayEndpoints("ollama-host", stubProviderID)),
		And(StepAnswerHomeVolumeOffer()),
		Then(StepWaitReady()),
		And(StepAssertPiSeedScope()),
		And(StepAssertVMHoldsOnlyAPlaceholderFor(piSeedAccessKeyEnvVar, piSeedAccessValue)),
		When(StepSendPrompt(piSeedPrompt)),
		Then(StepAssertReplyShown()),
		// The seed proposes no save: the session's settings change is pi's own
		// state, which the baseline and candidate hold state-free, so the user
		// answers the exit prompt with Discard, which writes nothing.
		When(StepQuit()),
		And(StepChooseExit(exitDiscardKey)),
	},
}

// fixedHost names the one context-independent host the question warns about.
func fixedHost(host string) func(*Context) (string, error) {
	return func(*Context) (string, error) { return host, nil }
}

// stepTakeOverUndecidedSetting answers the import's question about one setting
// with "take over". The ask names the setting and its file where the summary
// line names the setting alone, so the wait needs the ask's layout.
func stepTakeOverUndecidedSetting(name string) Step {
	return Step{Name: "the user takes over " + name, Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		marker := "`" + name + "` ("
		if err := ses.WaitForMarker(marker, c.scaled(secretOfferTimeout)); err != nil {
			return fmt.Errorf("the question about %s was not asked: %w", name, err)
		}
		return writeLine(c, "t")
	}}
}

// stepTakeOverGatewayEndpoints answers the host-gateway endpoint questions the
// import asks one by one, in the review's order. The warning appears only in
// the ask, so the first wait reads the whole session output: the answer that
// triggers the question went in the preceding step, and the question can be on
// screen before this step starts. Each following wait starts before its answer
// goes, so it sees only the next question's warning. The wait needs the
// warning and not the provider's line, because the summary already shows the
// line.
func stepTakeOverGatewayEndpoints(providers ...string) Step {
	return Step{
		Name: "the user takes over the host-gateway endpoints of " + strings.Join(providers, ", "),
		Run: func(c *Context) error {
			ses, err := session(c)
			if err != nil {
				return err
			}
			read := 0
			for _, provider := range providers {
				if err := waitFreshMarker(
					ses,
					piGatewayEndpointWarning,
					&read,
					c.scaled(secretOfferTimeout),
				); err != nil {
					return fmt.Errorf("the host-gateway endpoint of %s was not asked about: %w", provider, err)
				}
				read = len(ses.Output())
				if err := writeLine(c, "t"); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

// waitFreshMarker blocks until output after read shows marker, within budget,
// and fails when the session exits first.
func waitFreshMarker(ses *driver.Session, marker string, read *int, budget time.Duration) error {
	return pollUntil(budget, stubPollInterval, func() (bool, error) {
		if needleShown(ses, marker, *read) && !ses.HasExited() {
			return true, nil
		}
		if ses.HasExited() {
			return false, fmt.Errorf(
				"the stage exited before the question arrived (%s); output: %s",
				ses.ExitStatus(), ses.OutputTail(),
			)
		}
		return false, nil
	}, func() error {
		return fmt.Errorf("the question did not appear within %s; output: %s", budget, ses.OutputTail())
	})
}

// needleShown reports whether output after read shows marker the way any
// marker waits read it.
func needleShown(ses *driver.Session, marker string, read int) bool {
	return strings.Contains(driver.MarkerText(string(ses.Output()[read:])), driver.MarkerText(marker))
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
			if problem := piSeedModelsProblem(string(models)); problem != nil {
				return problem
			}
			mcp, mcpErr := os.ReadFile(filepath.Join(scope.AgentConfigDir(piAgentName), "mcp.json"))
			if mcpErr != nil {
				return fmt.Errorf("read the managed mcp: %w", mcpErr)
			}
			return piSeedMCPProblem(string(mcp))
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
	if provider != stubProviderID {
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
	// A provider whose members all leave out keeps its entry as a bare one: pi
	// registers it only beside its baseUrl, so the loopback provider's remnant
	// carries no endpoint and no key.
	if local, found := providers["ollama-local"]; found {
		entry, _ := local.(map[string]any)
		for _, member := range []string{"baseUrl", "apiKey", "models"} {
			if _, held := entry[member]; held {
				return fmt.Errorf("the managed models keep ollama-local's %s:\n%s", member, managed)
			}
		}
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
	stub, _ := providers[stubProviderID].(map[string]any)
	stubKey, _ := stub["apiKey"].(string)
	if stubKey != "ollama" {
		return fmt.Errorf("want the stub provider's key as written on the gateway, got %q:\n%s", stubKey, managed)
	}
	for _, token := range []string{
		"$schema", piSeedAccessValue, "sk-ollama-local-host", "Cookie", "compat", "localhost", "qwen3-coder",
	} {
		if strings.Contains(managed, token) {
			return fmt.Errorf("the managed models hold %q:\n%s", token, managed)
		}
	}
	return nil
}

// piSeedMCPProblem names what the managed MCP file holds: the imported remote
// server as written, and none of the host's schema link, stdio server or
// program.
func piSeedMCPProblem(managed string) error {
	mcp, err := decodeJSONSettings(managed)
	if err != nil {
		return err
	}
	servers, _ := mcp["mcpServers"].(map[string]any)
	if servers == nil {
		return fmt.Errorf("want the imported MCP servers:\n%s", managed)
	}
	docs, _ := servers["docs"].(map[string]any)
	url, _ := docs["url"].(string)
	if url != piSeedMCPURL {
		return fmt.Errorf("want the imported remote server's URL, got %q:\n%s", url, managed)
	}
	// The managed server keeps the host's disabled flag as written; a missing
	// flag reads nil, which compares unequal to the written false.
	if docs["enabled"] != false {
		return fmt.Errorf("want the imported remote server disabled as written:\n%s", managed)
	}
	if _, found := servers["local"]; found {
		return fmt.Errorf("the managed MCP servers keep the stdio server:\n%s", managed)
	}
	for _, token := range []string{"$schema", `"local"`, `"command"`, `"args"`, "npx"} {
		if strings.Contains(managed, token) {
			return fmt.Errorf("the managed MCP servers hold %q:\n%s", token, managed)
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
