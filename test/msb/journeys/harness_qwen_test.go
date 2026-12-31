package journeys

import (
	"encoding/json"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestQwenDiagnosticsIsValidShell(t *testing.T) {
	t.Parallel()
	command := exec.Command("sh", "-n", "-c", qwenDiagnostics)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("qwenDiagnostics is not valid shell: %v\n%s", err, output)
	}
}

func TestQwenDiagnosticsListsSessionMetadataWithoutConversationContent(t *testing.T) {
	t.Parallel()
	for _, want := range []string{
		"qwen --version",
		"shell TERM=%s size=",
		"QWEN_JOURNEYS_STUB_KEY",
		"qwen sessions list --json --limit 10",
		`select(.cwd == $cwd) | {sessionId,startTime,mtime,cwd,gitBranch}`,
		"sessionId,startTime,mtime,cwd,gitBranch",
		`while IFS= read -r session`,
		`.sessionId // empty`,
		`.filePath // empty`,
		`Qwen session $session_id events (content omitted)`,
		"timestamp,type,subtype,model",
		"toolCallResult.status",
		"systemPayload.state",
		"systemPayload.stopReason",
		"systemPayload.error.code",
		`select(.type != "system" or .subtype == "turn_result" or .subtype == "agent_retry")`,
	} {
		if !strings.Contains(qwenDiagnostics, want) {
			t.Errorf("qwenDiagnostics %q lacks %q", qwenDiagnostics, want)
		}
	}
	if strings.Contains(qwenDiagnostics, "head -1") {
		t.Error("qwenDiagnostics inspects only one session transcript")
	}
	for _, exposed := range []string{
		".prompt", ".message.text", ".message.parts[].text",
		".systemPayload.promptText", ".systemPayload.resultText", ".systemPayload.error.message",
	} {
		if strings.Contains(qwenDiagnostics, exposed) {
			t.Errorf("qwenDiagnostics exposes conversation content through %q", exposed)
		}
	}
}

func TestQwenCoreSessionPointsTheSelectedProviderAtTheStub(t *testing.T) {
	t.Parallel()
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
	if cmp.Diff([]string{"--approval-mode", "yolo"}, harness.Drive.LaunchArgs) != "" ||
		cmp.Diff([]string{continueFlag}, harness.Drive.ResumeArgs) != "" {
		t.Fatal("the adapter does not approve the write tool or continue the last session")
	}
	if harness.Drive.Diagnostics != qwenDiagnostics || harness.Drive.ReplyDiagnostics != qwenDiagnostics {
		t.Fatal("the adapter does not collect Qwen turn and reply diagnostics")
	}
}

func TestQwenStubSettingsTurnOffBackgroundRequests(t *testing.T) {
	t.Parallel()
	var settings struct {
		UI struct {
			FollowupSuggestions *bool `json:"enableFollowupSuggestions"`
		} `json:"ui"`
		Memory struct {
			AutoMemory *bool `json:"enableManagedAutoMemory"`
			AutoDream  *bool `json:"enableManagedAutoDream"`
		} `json:"memory"`
	}
	if err := json.Unmarshal([]byte(qwenStubSettings("http://stub.test:1234")), &settings); err != nil {
		t.Fatal(err)
	}
	for name, enabled := range map[string]*bool{
		"ui.enableFollowupSuggestions":   settings.UI.FollowupSuggestions,
		"memory.enableManagedAutoMemory": settings.Memory.AutoMemory,
		"memory.enableManagedAutoDream":  settings.Memory.AutoDream,
	} {
		if enabled == nil || *enabled {
			t.Errorf("%s is not turned off, so qwen sends background requests the stub counts as turns", name)
		}
	}
}

func TestQwenWriteToolSchema(t *testing.T) {
	t.Parallel()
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
