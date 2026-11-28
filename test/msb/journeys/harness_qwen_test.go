package journeys

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"
)

func TestQwenCoreSessionPointsTheSelectedProviderAtTheStub(t *testing.T) {
	harness, ok := Harnesses["qwen-code"]
	if !ok || !slices.Contains(coreSessionJourney.Harnesses, "qwen-code") {
		t.Fatal("qwen-code has no adapter or core-session coverage")
	}
	const addr = "http://stub.test:1234"
	files := harness.Stub.Snippets(addr)
	if len(files) != 1 {
		t.Fatalf("the adapter must provide one settings snippet, got %v", files)
	}
	var settings struct {
		ModelProviders map[string][]struct {
			ID      string `json:"id"`
			BaseURL string `json:"baseUrl"`
			EnvKey  string `json:"envKey"`
		} `json:"modelProviders"`
		Security struct {
			Auth struct {
				SelectedType string `json:"selectedType"`
			} `json:"auth"`
		} `json:"security"`
		Model struct {
			Name string `json:"name"`
		} `json:"model"`
	}
	for _, content := range files {
		if err := json.Unmarshal([]byte(content), &settings); err != nil {
			t.Fatal(err)
		}
	}
	providers := settings.ModelProviders["openai"]
	if len(providers) != 1 {
		t.Fatalf("openai providers = %v, want one", providers)
	}
	provider := providers[0]
	if provider.BaseURL != addr+"/v1" || provider.EnvKey == "" ||
		settings.Security.Auth.SelectedType != "openai" || settings.Model.Name != provider.ID {
		t.Fatalf("qwen does not reach the stub through the selected provider: %+v", settings)
	}
	if got := harness.Stub.Env(addr)[provider.EnvKey]; got != stubProviderAPIKey {
		t.Errorf("env key %q = %q, want the stub key", provider.EnvKey, got)
	}
	if !slices.Equal(harness.Drive.LaunchArgs, []string{"--approval-mode", "yolo"}) ||
		!slices.Equal(harness.Drive.ResumeArgs, []string{continueFlag}) {
		t.Fatal("the adapter does not approve the write tool or continue the last session")
	}
}

func TestQwenWriteToolSchema(t *testing.T) {
	harness, ok := Harnesses["qwen-code"]
	if !ok {
		t.Fatal("qwen-code has no adapter")
	}
	call := harness.Drive.WriteFileCall("/workspace/a.txt", "hi")
	var arguments map[string]string
	if err := json.Unmarshal([]byte(call.Arguments), &arguments); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"file_path": "/workspace/a.txt", "content": "hi"}
	if call.Name != "write_file" || !maps.Equal(arguments, want) {
		t.Errorf("call = %s(%v), want write_file(%v)", call.Name, arguments, want)
	}
}
