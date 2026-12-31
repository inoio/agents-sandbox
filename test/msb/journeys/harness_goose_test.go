package journeys

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestGooseDiagnosticsReadsTheNewestLogFile(t *testing.T) {
	t.Parallel()
	// goose writes logs under a date subdirectory (logs/<component>/<date>/
	// <timestamp>.log), so a bare glob would name the directory and tail would
	// fail; the command must find a file recursively.
	diagnostics := Harnesses[gooseAgentName].Drive.Diagnostics
	for _, want := range []string{"-type f", "-name '*.log'", "-printf"} {
		if !strings.Contains(diagnostics, want) {
			t.Errorf("goose diagnostics %q lacks %q", diagnostics, want)
		}
	}
}

func TestGooseCoreSessionReachesTheStubAndResumesTheNewestSession(t *testing.T) {
	t.Parallel()
	harness, ok := Harnesses[gooseAgentName]
	if !ok || !slices.Contains(coreSessionJourney.Harnesses, gooseAgentName) {
		t.Fatal("goose has no adapter or core-session coverage")
	}
	const addr = "http://stub.test:1234"
	env := harness.Stub.Env(addr)
	for name, want := range map[string]string{
		"GOOSE_PROVIDER":               "openai",
		"GOOSE_MODEL":                  stubProviderID,
		"GOOSE_MODE":                   "auto",
		"GOOSE_TELEMETRY_ENABLED":      "false",
		"GOOSE_DISABLE_SESSION_NAMING": "true",
		"OPENAI_API_KEY":               stubProviderAPIKey,
		"OPENAI_HOST":                  addr,
	} {
		if env[name] != want {
			t.Errorf("goose env %s = %q, want %q", name, env[name], want)
		}
	}
	if harness.Stub.Snippets != nil {
		t.Error("goose must configure the provider through the environment, which outranks the smoke's Ollama snippet")
	}
	if harness.Drive.ResumeHolder != 2 {
		t.Errorf("goose ResumeHolder = %d, want 2: its resume picks the most recently created session",
			harness.Drive.ResumeHolder)
	}
	if diff := cmp.Diff([]string{"session", "--resume", "--history"}, harness.Drive.ResumeArgs); diff != "" {
		t.Fatalf(
			"goose ResumeArgs (-want +got):\n%s (want session --resume --history so the restored message shows)", diff,
		)
	}
}

func TestGooseWriteToolSchema(t *testing.T) {
	t.Parallel()
	harness, ok := Harnesses[gooseAgentName]
	if !ok {
		t.Fatal("goose has no adapter")
	}
	call := harness.Drive.WriteFileCall("/workspace/a.txt", "hi")
	var arguments map[string]string
	if err := json.Unmarshal([]byte(call.Arguments), &arguments); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"path": "/workspace/a.txt", "content": "hi"}
	if call.Name != "write" || !maps.Equal(arguments, want) {
		t.Errorf("call = %s(%v), want write(%v)", call.Name, arguments, want)
	}
}
