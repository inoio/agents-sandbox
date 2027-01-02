package journeys

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// codex writes through exec_command with a shell command line; the line must
// write exactly the content, apostrophes included.
func TestCodexWriteFileCallWritesTheContentThroughTheShell(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	const name = "it's.txt"
	path := filepath.Join(project, name)
	call := codexHarness.Drive.WriteFileCall(path, "the stub's tool call")
	var arguments map[string]string
	if err := json.Unmarshal([]byte(call.Arguments), &arguments); err != nil {
		t.Fatalf("arguments %q: %v", call.Arguments, err)
	}
	if call.Name != "exec_command" || len(arguments) != 1 || arguments["cmd"] == "" {
		t.Fatalf("call = %s(%v), want exec_command with only cmd", call.Name, arguments)
	}

	//testenv:allow running the command line the stub hands codex
	if out, err := exec.CommandContext(t.Context(), "sh", "-c", arguments["cmd"]).CombinedOutput(); err != nil {
		t.Fatalf("sh -c %q: %v\n%s", arguments["cmd"], err, out)
	}
	if problem := projectFileProblem(project, project, name, "the stub's tool call"); problem != nil {
		t.Error(problem)
	}
}

func TestCodexStubConfigSelectsAResponsesProviderAtTheStub(t *testing.T) {
	t.Parallel()
	snippets := codexHarness.Stub.Snippets("http://stub.test:1234")
	content := snippets[codexStubSnippet]
	profile, _ := agent.Lookup(codexAgentName)
	merger, ok := profile.(agent.ConfigMerger)
	if !ok {
		t.Fatal("codex does not merge config snippets")
	}
	pattern := merger.SnippetPattern()
	if matched, err := filepath.Match(pattern, codexStubSnippet); err != nil || !matched {
		t.Errorf("snippet name %q does not match codex's snippet pattern %q", codexStubSnippet, pattern)
	}
	for _, want := range []string{`model = "stub"`, `model_provider = "stub"`, `base_url = "http://stub.test:1234/v1"`, `wire_api = "responses"`} {
		if !strings.Contains(content, want) {
			t.Errorf("snippet = %q, want %s", content, want)
		}
	}
}

// Codex shows a provisional composer while its startup runs; an Enter there
// only records a submission intent, so journey prompts wait for the live status
// line that replaces it. The startup smoke spec keeps its own readiness.
func TestCodexJourneysWaitForTheLiveStatusLineBeforeTyping(t *testing.T) {
	t.Parallel()
	const want = "· /workspace"
	if got := codexHarness.Drive.ReadyMarker; got != want {
		t.Errorf("codex Drive.ReadyMarker = %q, want %q", got, want)
	}
	loading := "  >_ OpenAI Codex (v0.180.0)\n     /workspace\n\n› Ask Codex to do anything\n\n  ? for shortcuts\n"
	if strings.Contains(driver.MarkerText(loading), driver.MarkerText(want)) {
		t.Errorf("codex's startup loading frame matches the status-line marker %q", want)
	}
	live := "  stub default · /workspace\n"
	if !strings.Contains(driver.MarkerText(live), driver.MarkerText(want)) {
		t.Errorf("codex's live status line does not match the readiness marker %q", want)
	}
	if got := driver.Specs[codexAgentName].ReadyMarker; got != "" {
		t.Errorf("the codex startup smoke spec gained ReadyMarker %q; smoke tests stay on the alternate screen", got)
	}
}

// The learn journeys' config names the provider codex reads back: a literal
// bearer token at the stub, under the provider id the env-var name derives from.
func TestCodexLearnConfigHoldsTheStubProviderWithItsKey(t *testing.T) {
	t.Parallel()
	const addr = "http://stub.test:1234"
	content := codexHarness.Learn.HostConfig(addr)[codexConfigPath]
	got := readback.InlineCredentialsIn(codexConfigPath, []byte(content))
	if len(got) != 1 || got[0].Provider != stubProviderID || got[0].EnvVar != stubCredentialEnvVar ||
		cmp.Diff([]string{"stub.test"}, got[0].Hosts) != "" || got[0].Value != stubProviderAPIKey {
		t.Errorf("credentials in %q = %+v, want the stub provider's key for its host", content, got)
	}
	for _, key := range codexHarness.Learn.ManagedConfigKeys {
		if !strings.Contains(content, key) {
			t.Errorf("config = %q, want the key %q the scope assertion expects", content, key)
		}
	}
}
