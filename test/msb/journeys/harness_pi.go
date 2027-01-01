package journeys

import "github.com/inoio/agents-sandbox/test/msb/driver"

// The pi family's agent names: pi and its fork oh-my-pi.
const (
	piAgentName     = "pi"
	ohMyPiAgentName = "oh-my-pi"
)

// Where the pi family reads its custom providers, home-relative: pi a JSON
// models.json, oh-my-pi a YAML models.yml of the same shape. JSON is YAML, so
// both get the same document.
const (
	piModelsPath        = ".pi/agent/models.json"
	ohMyPiModelsPath    = ".omp/agent/models.yml"
	piMCPConfigPath     = ".pi/agent/mcp.json"
	ohMyPiMCPConfigPath = ".omp/agent/mcp.json"
)

// piSettingsSnippet names the launcher snippet that disables pi's one-time
// Pi → Radius intro; the name matches pi's settings*.json* pattern, so the
// launcher merges it into the reserved settings file. pi 1.9.1 plays the intro
// full-screen on a fresh home and keeps the keyboard until it ends, so an
// unmarked journey home never reaches the stub's reply.
const piSettingsSnippet = "settings-journeys.json"

// piSettingsDocument marks the intro as already shown.
const piSettingsDocument = `{"radiusIntroShown": true}`

// piHostSettingsDocument is the host settings slice a journey seeds: pi's
// reviewed preferences beside the intro heading pi records its own use in,
// which the strict import drops and names (DropState). The keys it then holds
// in the managed config are the LearnFacts.ManagedConfigKeys.
const piHostSettingsDocument = `{"radiusIntroShown": true, "quietStartup": true, "theme": "dark", "tuiMode": "fullscreen"}`

// pi's settings file and its login store, home-relative. The host seed never
// selects the login store, so the exclusion check guards that choice against
// regression; the journey's store names a login type without a value, so the
// check can match its content.
const (
	piConfigPath         = ".pi/agent/settings.json"
	piLoginStorePath     = ".pi/agent/auth.json"
	piLoginStoreDocument = `{"openai":{"type":"api_key"}}`
)

// piHarness is the pi adapter plus the startup setting a journey needs and its
// learn facts. The intro is pi's own; oh-my-pi does not receive this snippet.
func piHarness() Harness {
	harness := piFamilyHarness(piModelsPath)
	harness.Stub.Snippets = func(string) map[string]string {
		return map[string]string{piSettingsSnippet: piSettingsDocument}
	}
	harness.Learn = &LearnFacts{
		// The seedable host config is the settings file. The provider and its
		// key stay in models.json, which the strict seed imports only when its
		// reviewed rows land (and the write-back never), so the managed config
		// never holds the credential; the read-back reads it from the stub's
		// provisioned file.
		HostConfig: func(string) map[string]string {
			return map[string]string{piConfigPath: piHostSettingsDocument}
		},
		HostLoginStore: map[string]string{piLoginStorePath: piLoginStoreDocument},
		// The read-back derives <PROVIDERID>_API_KEY from the stub provider's
		// literal apiKey in models.json.
		CredentialEnvVar:  stubCredentialEnvVar,
		ManagedConfigKeys: []string{"quietStartup", "theme"},
	}
	return harness
}

// ohMyPiSetupSnippet is the launcher snippet oh-my-pi's journey settings go in;
// the launcher merges config*.yml snippets into its config.yml.
const ohMyPiSetupSnippet = "config-journeys.yml"

// ohMyPiSetupOverlayPath is the journey-owned omp overlay, VM-home-relative, and
// the guest-absolute path a run loads it from with a repeated --config. It turns
// omp's automatic first-run setup off, so --model selects the stub provider
// without meeting the setup wizard. It is a plain `home:` file, not a launcher
// snippet: a snippet is a managed layer that suppresses the launcher's first-run
// menu, which a learn journey needs.
const (
	ohMyPiSetupOverlayPath      = ".omp/agent/journey-overlay.yml"
	ohMyPiSetupOverlayGuestPath = "/home/dev/" + ohMyPiSetupOverlayPath
)

// ohMyPiSetupOverlay turns omp's automatic interactive setup off. It is the same
// setting the launcher snippet (ohMyPiSetupConfig) carries for a configured
// journey; without it omp meets its setup wizard (Drive.Setup) and a fresh home
// ends up with no model, so the first prompt opens its provider selector.
//
// The overlay reaches the VM through StubSetup.HomeFiles, which StepSeedStub
// provisions, and omp treats a missing --config overlay as a hard error: a
// journey that starts omp must seed the stub first (every oh-my-pi journey that
// runs the agent does).
const ohMyPiSetupOverlay = `startup:
  setupWizard: false
`

// ohMyPiSetupConfig turns off oh-my-pi's first-run setup wizard, names sessions
// through the title model role instead of a fork of the session's turn, and
// turns off its next-message predictions, so no side request runs as a turn on
// the main model.
const ohMyPiSetupConfig = `startup:
  setupWizard: false
title:
  generator: tiny
composer:
  predictions: false
`

// ohMyPiHarness is the pi-family adapter plus oh-my-pi's own start: its journey
// settings (ohMyPiSetupConfig), its "smol" role on the stub's small model, and,
// since a configured model removes the startup smoke's "no default model"
// marker, its status line as the readiness marker.
func ohMyPiHarness() Harness {
	harness := piFamilyHarness(ohMyPiModelsPath)
	harness.Login = &LoginFacts{
		BrowserCommand: "omp login openai-codex",
		CallbackMarker: "Authentication successful",
		StopKeys:       []byte{driver.CtrlC},
	}
	harness.MCP = &MCPFacts{
		PinsCallbackPort: true,
		HomeFiles: func(name, url string, callbackPort int) map[string]string {
			return map[string]string{ohMyPiMCPConfigPath: ohMyPiMCPConfig(name, url, callbackPort)}
		},
		LoginCommand: func(name string) string {
			return "omp -p " + shellQuote("/mcp reauth "+name)
		},
		// Print mode dispatches only /mcp reauth; /mcp test must run in the TUI.
		CallPrompt: func(name string) string { return "/mcp test " + name },
	}
	harness.Stub.Snippets = func(string) map[string]string {
		return map[string]string{ohMyPiSetupSnippet: ohMyPiSetupConfig}
	}
	// The launcher's merged config (config.yml) is reserved, so the journey
	// turns omp's automatic setup off through an overlay it provisions as a
	// plain home: file and loads with a repeated --config; the models file is
	// kept.
	models := harness.Stub.HomeFiles
	harness.Stub.HomeFiles = func(addr string) map[string]string {
		files := models(addr)
		files[ohMyPiSetupOverlayPath] = ohMyPiSetupOverlay
		return files
	}
	harness.Drive.ReadyMarker = ohMyPiStatusLineMarker
	harness.Drive.Setup = &SetupScreen{Marker: ohMyPiSetupExitHint, ExitKeys: []byte{driver.CtrlC}}
	harness.Drive.LaunchArgs = append(harness.Drive.LaunchArgs,
		"--smol", stubProviderID+"/"+stubTitleModel,
		"--config", ohMyPiSetupOverlayGuestPath,
	)
	harness.Learn = &LearnFacts{
		// The seedable host config is the settings file. The provider and its
		// key stay in models.yml, which neither the seed nor the write-back
		// copies (so the managed config never holds the credential); the
		// read-back reads it from the stub's provisioned file.
		HostConfig: func(string) map[string]string {
			return map[string]string{ohMyPiConfigPath: ohMyPiSetupConfig}
		},
		HostLoginStore: map[string]string{ohMyPiDotenvPath: ohMyPiDotenvContent},
		// The read-back derives <PROVIDERID>_API_KEY from the stub provider's
		// literal apiKey in models.yml.
		CredentialEnvVar:  stubCredentialEnvVar,
		ManagedConfigKeys: []string{"setupWizard", "predictions"},
	}
	return harness
}

// piStartupBusyMarker is pi's notice for a prompt submitted while its startup
// (managed tools, extensions, the session) still runs; pi keeps the prompt.
const piStartupBusyMarker = "Startup is still in progress"

// piFamilyHarness points a pi-family harness at the stub: its models file
// declares an OpenAI-compatible provider at the stub (provisioned at
// modelsPath; neither file is a reserved home target), and --model selects it.
func piFamilyHarness(modelsPath string) Harness {
	return Harness{
		Stub: StubSetup{
			HomeFiles: func(addr string) map[string]string {
				return map[string]string{modelsPath: piModelsDocument(addr)}
			},
		},
		Login: &LoginFacts{
			BrowserCommand:     "pi auth login openai",
			CallbackParameters: map[string]string{"client_id": "journeys-client"},
			CallbackMarker:     "Authentication successful",
			StopKeys:           []byte{driver.CtrlC},
		},
		MCP: &MCPFacts{
			TLS: true,
			HomeFiles: func(name, url string, _ int) map[string]string {
				return map[string]string{piMCPConfigPath: piMCPConfig(name, url)}
			},
			LoginCommand: func(name string) string { return "pi mcp login " + shellQuote(name) },
		},
		Drive: Driving{
			LaunchArgs: []string{"--model", stubProviderID + "/" + stubProviderModel},
			WriteFileCall: func(guestPath, content string) ToolCall {
				return ToolCall{Name: "write", Arguments: writeToolArguments("path", guestPath, content)}
			},
			ResumeArgs:        []string{continueFlag},
			StartupBusyMarker: piStartupBusyMarker,
		},
	}
}

func piMCPConfig(name, url string) string {
	return mustJSON(map[string]any{
		"mcpServers": map[string]any{
			name: map[string]string{"type": "http", "url": url},
		},
	})
}

// ohMyPiMCPConfig declares the MCP server for oh-my-pi, pinning its per-server
// OAuth callback listener to callbackPort when nonzero.
func ohMyPiMCPConfig(name, url string, callbackPort int) string {
	server := map[string]any{"type": "http", "url": url}
	if callbackPort != 0 {
		server["oauth"] = map[string]any{"callbackPort": callbackPort}
	}
	return mustJSON(map[string]any{
		"mcpServers": map[string]any{name: server},
	})
}

// piModelsDocument renders the models file that declares the stub provider at
// addr with its main and small models.
func piModelsDocument(addr string) string {
	return mustJSON(map[string]any{
		"providers": map[string]any{
			stubProviderID: map[string]any{
				"baseUrl": addr + "/v1",
				"api":     "openai-completions",
				"apiKey":  stubProviderAPIKey,
				"models":  []map[string]string{{"id": stubProviderModel}, {"id": stubTitleModel}},
			},
		},
	})
}

// oh-my-pi's settings file and its dotenv, home-relative. The host seed never
// selects the dotenv (its provision rules name only the settings file), so the
// exclusion check guards that choice against regression; the journey's dotenv
// holds no value, so the check can match its content.
const (
	ohMyPiConfigPath    = ".omp/agent/config.yml"
	ohMyPiDotenvPath    = ".omp/agent/.env"
	ohMyPiDotenvContent = "# oh-my-pi journeys dotenv\n"
)

// ohMyPiSetupExitHint is the key hint oh-my-pi's setup wizard shows on every
// scene; Ctrl+C leaves the whole wizard.
const ohMyPiSetupExitHint = "Ctrl+C exit setup"

// ohMyPiStatusLineMarker is the workspace segment of oh-my-pi's status line, which it
// draws once its editor is up; the hint beside it rotates, so it is no marker.
const ohMyPiStatusLineMarker = "📁 /workspace"
