package journeys

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configmerge"
)

func TestPiMCPRequiresATrustedHTTPSAuthorizationServer(t *testing.T) {
	if !Harnesses[piAgentName].MCP.TLS {
		t.Fatal("Pi's OAuth token endpoint must use HTTPS on the host gateway")
	}
}

func TestOhMyPiCallbackMarkerMatchesTheProviderPage(t *testing.T) {
	if got := Harnesses[ohMyPiAgentName].Login.CallbackMarker; got != "Authentication successful" {
		t.Fatalf("callback marker = %q, want the provider template's exact spelling", got)
	}
}

func TestPiModelsDocumentDeclaresTheStubProvider(t *testing.T) {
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
	if !slices.Equal(ids, []string{stubProviderModel, stubTitleModel}) {
		t.Errorf("models = %v, want the main and the small model", ids)
	}
}

// TestPiJourneyDisablesTheRadiusIntro pins the setting that keeps pi's
// one-time full-screen Pi → Radius intro out of every journey: on a fresh home
// the intro owns the keyboard until it ends, so the prompt never reaches the
// stub and quit keys never leave the TUI.
func TestPiJourneyDisablesTheRadiusIntro(t *testing.T) {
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

// pi and oh-my-pi share the adapter but read different models files;
// oh-my-pi also loads a setup overlay so a fresh home reaches the stub.
func TestPiFamilyAdaptersProvisionTheirOwnModelsFile(t *testing.T) {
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
	mcp := Harnesses[ohMyPiAgentName].MCP
	if mcp == nil || mcp.CallbackPortSnippets == nil {
		t.Fatal("oh-my-pi's MCP facts declare no callback-port snippet")
	}
	profile, ok := agent.Lookup(ohMyPiAgentName)
	if !ok {
		t.Fatal("oh-my-pi is not registered")
	}
	merger, ok := profile.(agent.ConfigMerger)
	if !ok {
		t.Fatal("oh-my-pi does not merge config snippets")
	}
	snippets := mcp.CallbackPortSnippets(45123)
	if len(snippets) != 1 {
		t.Fatalf("callback-port snippets = %v, want one snippet", snippets)
	}
	for name, content := range snippets {
		if !configmerge.SnippetNameMatches(merger.SnippetPattern(), name) {
			t.Errorf("callback-port snippet %q does not match oh-my-pi's pattern %q", name, merger.SnippetPattern())
		}
		var config struct {
			OAuth struct {
				CallbackPort int `yaml:"callbackPort"`
			} `yaml:"oauth"`
		}
		if err := yaml.Unmarshal([]byte(content), &config); err != nil {
			t.Fatalf("callback-port snippet is not YAML: %v\n%s", err, content)
		}
		if config.OAuth.CallbackPort != 45123 {
			t.Errorf("oauth.callbackPort = %d, want 45123; snippet:\n%s", config.OAuth.CallbackPort, content)
		}
	}
}

func TestOhMyPiSettingsSnippetMatchesItsPatternAndTurnsOffSideTurns(t *testing.T) {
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
