package journeys

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configmerge"
)

func TestPiMCPRequiresATrustedHTTPSAuthorizationServer(t *testing.T) {
	t.Parallel()
	if !Harnesses[piAgentName].MCP.TLS {
		t.Fatal("Pi's OAuth token endpoint must use HTTPS on the host gateway")
	}
}

func TestOhMyPiCallbackMarkerMatchesTheProviderPage(t *testing.T) {
	t.Parallel()
	if got := Harnesses[ohMyPiAgentName].Login.CallbackMarker; got != "Authentication successful" {
		t.Fatalf("callback marker = %q, want the provider template's exact spelling", got)
	}
}

func TestPiModelsDocumentDeclaresTheStubProvider(t *testing.T) {
	t.Parallel()
	var document struct {
		Providers map[string]struct {
			BaseURL string              `json:"baseUrl"`
			API     string              `json:"api"`
			APIKey  string              `json:"apiKey"`
			Models  []map[string]string `json:"models"`
		} `json:"providers"`
	}
	if err := json.Unmarshal([]byte(piModelsDocument("http://stub.test:1234")), &document); err != nil {
		t.Fatal(err)
	}
	provider := document.Providers[stubProviderID]
	if provider.BaseURL != "http://stub.test:1234/v1" || provider.API != "openai-completions" || provider.APIKey == "" {
		t.Errorf("provider = %+v, want an OpenAI-compatible provider at the stub", provider)
	}
	var ids []string
	for _, model := range provider.Models {
		ids = append(ids, model["id"])
	}
	if diff := cmp.Diff([]string{stubProviderModel, stubTitleModel}, ids); diff != "" {
		t.Errorf("models = the main and the small model (-want +got):\n%s", diff)
	}
}

// TestPiJourneyDisablesTheRadiusIntro pins the setting that keeps pi's
// one-time full-screen Pi → Radius intro out of every journey: on a fresh home
// the intro owns the keyboard until it ends, so the prompt never reaches the
// stub and quit keys never leave the TUI.
func TestPiJourneyDisablesTheRadiusIntro(t *testing.T) {
	t.Parallel()
	snippets := Harnesses[piAgentName].Stub.Snippets("http://stub.test:1")
	var settings struct {
		RadiusIntroShown bool `json:"radiusIntroShown"`
	}
	if err := json.Unmarshal([]byte(snippets[piSettingsSnippet]), &settings); err != nil {
		t.Fatalf("pi settings snippet = %q: %v", snippets[piSettingsSnippet], err)
	}
	if !settings.RadiusIntroShown {
		t.Error("pi settings must mark the Radius intro shown; the intro otherwise blocks the TUI")
	}
	if _, ok := Harnesses[ohMyPiAgentName].Stub.Snippets("http://stub.test:1")[piSettingsSnippet]; ok {
		t.Error("oh-my-pi must not receive pi's settings snippet")
	}
}

// pi's host setup is its settings file, whose preferences the strict import
// takes over and whose intro heading it drops; its provider stays in
// models.json, which the seed never imports, so the managed config cannot
// hold the credential.
func TestPiLearnFactsSeedSettingsAndALoginStoreWithoutValues(t *testing.T) {
	t.Parallel()
	learn := Harnesses[piAgentName].Learn
	if learn == nil {
		t.Fatal("pi declares no learn facts")
	}
	config := learn.HostConfig("http://stub.test:1")
	if config[piConfigPath] != piHostSettingsDocument || len(config) != 1 {
		t.Errorf("HostConfig = %v, want only the settings file", config)
	}
	for _, key := range learn.ManagedConfigKeys {
		if !strings.Contains(piHostSettingsDocument, key) {
			t.Errorf("ManagedConfigKeys holds %q, which the host settings lack", key)
		}
	}
	if got := learn.HostLoginStore[piLoginStorePath]; got != piLoginStoreDocument {
		t.Errorf("HostLoginStore = %v, want %s", learn.HostLoginStore, piLoginStorePath)
	}
	var logins map[string]map[string]string
	if err := json.Unmarshal([]byte(piLoginStoreDocument), &logins); err != nil {
		t.Fatal(err)
	}
	for provider, login := range logins {
		if len(login) != 1 || login["type"] == "" {
			t.Errorf("login %s = %v, want a type and no value", provider, login)
		}
	}
	if learn.CredentialEnvVar != stubCredentialEnvVar || learn.ManagedConfigHoldsCredential {
		t.Errorf("learn facts = %+v, want %s outside the managed config", learn, stubCredentialEnvVar)
	}
}

// pi and oh-my-pi share the adapter but read different models files;
// oh-my-pi also loads a setup overlay so a fresh home reaches the stub.
func TestPiFamilyAdaptersProvisionTheirOwnModelsFile(t *testing.T) {
	t.Parallel()
	for name, path := range map[string]string{piAgentName: piModelsPath, ohMyPiAgentName: ohMyPiModelsPath} {
		config := Harnesses[name].Stub.HomeFiles("http://stub.test:1")
		if _, ok := config[path]; !ok {
			t.Errorf("%s Stub.HomeFiles = %v, want %s", name, config, path)
		}
		args := Harnesses[name].Drive.LaunchArgs
		if model := slices.Index(args, "--model"); model < 0 || model+1 >= len(args) || args[model+1] != "stub/stub" {
			t.Errorf("%s LaunchArgs = %v, want --model stub/stub", name, args)
		}
	}
	ohMyPi := Harnesses[ohMyPiAgentName]
	config := ohMyPi.Stub.HomeFiles("http://stub.test:1")
	if !strings.Contains(config[ohMyPiSetupOverlayPath], "setupWizard: false") {
		t.Errorf("oh-my-pi overlay = %q, want startup.setupWizard false", config[ohMyPiSetupOverlayPath])
	}
	args := ohMyPi.Drive.LaunchArgs
	if at := slices.Index(args, "--config"); at < 0 || at+1 >= len(args) || args[at+1] != ohMyPiSetupOverlayGuestPath {
		t.Errorf("oh-my-pi LaunchArgs = %v, want --config %s", args, ohMyPiSetupOverlayGuestPath)
	}
}

func TestOhMyPiMCPLoginPinsAFreeCallbackPort(t *testing.T) {
	t.Parallel()
	mcp := Harnesses[ohMyPiAgentName].MCP
	if mcp == nil || !mcp.PinsCallbackPort {
		t.Fatal("oh-my-pi's MCP facts do not declare a pinned callback port")
	}
	if mcp.HomeFiles == nil {
		t.Fatal("oh-my-pi's MCP facts declare no home files")
	}
	files := mcp.HomeFiles(stubMCPServerName, "http://host.example/mcp", 45123)
	if len(files) != 1 {
		t.Fatalf("oh-my-pi MCP home files = %v, want one file", files)
	}
	content, ok := files[ohMyPiMCPConfigPath]
	if !ok {
		t.Fatalf("oh-my-pi MCP home files lack %s: %v", ohMyPiMCPConfigPath, files)
	}
	var config struct {
		MCPServers map[string]struct {
			Type  string `json:"type"`
			URL   string `json:"url"`
			OAuth struct {
				CallbackPort int `json:"callbackPort"`
			} `json:"oauth"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(content), &config); err != nil {
		t.Fatalf("oh-my-pi MCP config is not JSON: %v\n%s", err, content)
	}
	server, ok := config.MCPServers[stubMCPServerName]
	if !ok {
		t.Fatalf("oh-my-pi MCP config lacks %q:\n%s", stubMCPServerName, content)
	}
	if server.OAuth.CallbackPort != 45123 {
		t.Errorf("oauth.callbackPort = %d, want 45123; config:\n%s", server.OAuth.CallbackPort, content)
	}

	withoutPort := mcp.HomeFiles(stubMCPServerName, "http://host.example/mcp", 0)[ohMyPiMCPConfigPath]
	if strings.Contains(withoutPort, "callbackPort") {
		t.Errorf("oh-my-pi MCP config without a pinned port carries callbackPort:\n%s", withoutPort)
	}
}

func TestOhMyPiSettingsSnippetMatchesItsPatternAndTurnsOffSideTurns(t *testing.T) {
	t.Parallel()
	profile, ok := agent.Lookup(ohMyPiAgentName)
	if !ok {
		t.Fatal("oh-my-pi is not registered")
	}
	merger, ok := profile.(agent.ConfigMerger)
	if !ok {
		t.Fatal("oh-my-pi does not merge config snippets")
	}
	if !configmerge.SnippetNameMatches(merger.SnippetPattern(), ohMyPiSetupSnippet) {
		t.Errorf("snippet %q does not match oh-my-pi's pattern %q", ohMyPiSetupSnippet, merger.SnippetPattern())
	}
	if Harnesses[ohMyPiAgentName].Drive.ReadyMarker == "" {
		t.Error("the oh-my-pi adapter overrides no readiness marker; the smoke's needs an unconfigured model")
	}
	for _, want := range []string{"setupWizard: false", "generator: tiny", "predictions: false"} {
		if !strings.Contains(ohMyPiSetupConfig, want) {
			t.Errorf("config = %q, want %s", ohMyPiSetupConfig, want)
		}
	}
	if !slices.Contains(Harnesses[ohMyPiAgentName].Drive.LaunchArgs, "--smol") {
		t.Errorf("LaunchArgs = %v, want the smol role on the small model", Harnesses[ohMyPiAgentName].Drive.LaunchArgs)
	}
}
