package journeys

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/pelletier/go-toml/v2"
)

func TestGrokCoreSessionSelectsTheStubModel(t *testing.T) {
	t.Parallel()
	harness, ok := Harnesses["grok-build"]
	if !ok || !slices.Contains(coreSessionJourney.Harnesses, "grok-build") {
		t.Fatal("grok-build has no adapter or core-session coverage")
	}
	const addr = "http://stub.test:1234"
	files := harness.Stub.Snippets(addr)
	if len(files) != 1 {
		t.Fatalf("the adapter must provide one config snippet, got %v", files)
	}
	var config struct {
		Models struct {
			Default        string `toml:"default"`
			SessionSummary string `toml:"session_summary"`
		} `toml:"models"`
		Model map[string]struct {
			Model         string `toml:"model"`
			BaseURL       string `toml:"base_url"`
			APIKey        string `toml:"api_key"`
			ContextWindow int    `toml:"context_window"`
		} `toml:"model"`
		UI struct {
			PermissionMode string `toml:"permission_mode"`
		} `toml:"ui"`
	}
	for _, content := range files {
		if err := toml.Unmarshal([]byte(content), &config); err != nil {
			t.Fatal(err)
		}
	}
	if config.Models.Default != stubProviderID {
		t.Fatalf("default model = %q, want %q", config.Models.Default, stubProviderID)
	}
	if config.Models.SessionSummary != stubTitleModel {
		t.Fatalf(
			"session_summary = %q, want %q so the title request is a side request",
			config.Models.SessionSummary,
			stubTitleModel,
		)
	}
	model, ok := config.Model[stubProviderID]
	if !ok {
		t.Fatalf("model %q missing from %v", stubProviderID, config.Model)
	}
	if model.Model != stubProviderModel || model.BaseURL != addr+"/v1" || model.APIKey != stubProviderAPIKey {
		t.Fatalf("grok model = %+v, want the stub model at the stub endpoint", model)
	}
	titleModel, ok := config.Model[stubTitleModel]
	if !ok || titleModel.Model != stubTitleModel || titleModel.BaseURL != addr+"/v1" {
		t.Fatalf("grok title model = %+v, want %q at the stub endpoint", titleModel, stubTitleModel)
	}
	if config.UI.PermissionMode != "always-approve" {
		t.Fatalf(
			"permission_mode = %q, want always-approve so the journey can answer no prompt",
			config.UI.PermissionMode,
		)
	}
	if diff := cmp.Diff([]string{continueFlag}, harness.Drive.ResumeArgs); diff != "" {
		t.Errorf("grok ResumeArgs (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string{"--model", stubProviderID}, harness.Drive.LaunchArgs); diff != "" {
		t.Errorf("grok LaunchArgs (-want +got):\n%s", diff)
	}
}

func TestGrokWriteToolSchema(t *testing.T) {
	t.Parallel()
	harness, ok := Harnesses["grok-build"]
	if !ok {
		t.Fatal("grok-build has no adapter")
	}
	call := harness.Drive.WriteFileCall("/workspace/a.txt", "hi")
	var arguments map[string]string
	if err := json.Unmarshal([]byte(call.Arguments), &arguments); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"file_path": "/workspace/a.txt", "content": "hi"}
	if call.Name != "write" || !maps.Equal(arguments, want) {
		t.Errorf("call = %s(%v), want write(%v)", call.Name, arguments, want)
	}
}
