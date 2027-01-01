package journeys

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/pelletier/go-toml/v2"
)

func TestVibeCoreSessionSelectsTheStubModel(t *testing.T) {
	t.Parallel()
	harness, ok := Harnesses["mistral-vibe"]
	if !ok || !slices.Contains(coreSessionJourney.Harnesses, "mistral-vibe") {
		t.Fatal("mistral-vibe has no adapter or core-session coverage")
	}
	const addr = "http://stub.test:1234"
	files := harness.Stub.Snippets(addr)
	if len(files) != 1 {
		t.Fatalf("the adapter must provide one config snippet, got %v", files)
	}
	var config struct {
		ActiveModel           string `toml:"active_model"`
		DefaultApprovalPolicy string `toml:"default_approval_policy"`
		Providers             []struct {
			Name         string `toml:"name"`
			APIBase      string `toml:"api_base"`
			APIKeyEnvVar string `toml:"api_key_env_var"`
			APIStyle     string `toml:"api_style"`
		} `toml:"providers"`
		Models map[string]struct {
			Name     string `toml:"name"`
			Provider string `toml:"provider"`
			Alias    string `toml:"alias"`
		} `toml:"models"`
	}
	for _, content := range files {
		if err := toml.Unmarshal([]byte(content), &config); err != nil {
			t.Fatal(err)
		}
	}
	if len(config.Providers) != 1 {
		t.Fatalf("providers = %v, want one", config.Providers)
	}
	provider := config.Providers[0]
	if provider.Name != stubProviderID || provider.APIBase != addr+"/v1" ||
		provider.APIStyle != "openai" || config.ActiveModel != stubProviderID ||
		config.DefaultApprovalPolicy != "auto-approve" {
		t.Fatalf("vibe provider config = %+v, want the stub selected with unattended approval", config)
	}
	model := config.Models[stubProviderID]
	if model.Provider != stubProviderID || model.Name != stubProviderID {
		t.Fatalf("vibe model %q = %+v, want the stub provider", stubProviderID, model)
	}
	if got := harness.Stub.Env(addr)[provider.APIKeyEnvVar]; got != stubProviderAPIKey {
		t.Errorf("env %s = %q, want the stub key", provider.APIKeyEnvVar, got)
	}
	if diff := cmp.Diff([]string{continueFlag}, harness.Drive.ResumeArgs); diff != "" {
		t.Errorf("vibe ResumeArgs (-want +got):\n%s", diff)
	}
}

func TestVibeWriteToolSchema(t *testing.T) {
	t.Parallel()
	harness, ok := Harnesses["mistral-vibe"]
	if !ok {
		t.Fatal("mistral-vibe has no adapter")
	}
	call := harness.Drive.WriteFileCall("/workspace/a.txt", "hi")
	var arguments map[string]string
	if err := json.Unmarshal([]byte(call.Arguments), &arguments); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"path": "/workspace/a.txt", "content": "hi"}
	if call.Name != "write_file" || !maps.Equal(arguments, want) {
		t.Errorf("call = %s(%v), want write_file(%v)", call.Name, arguments, want)
	}
}
