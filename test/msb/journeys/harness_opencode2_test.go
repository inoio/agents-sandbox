package journeys

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

func TestOpencode2AdapterSeedsTheSameProviderAsHostConfig(t *testing.T) {
	t.Parallel()
	const addr = "http://stub.test:1234"
	provisioned := opencode2Harness.Stub.HomeFiles(addr)[opencodeStubConfigTarget]
	host := opencode2Harness.Learn.HostConfig(addr)[opencodeHostConfigRelPath]
	if provisioned == "" || provisioned != host {
		t.Errorf("provisioned = %q, host = %q; want the same provider document in both", provisioned, host)
	}
	if got, want := providerBaseURL(t, provisioned), addr+"/v1"; got != want {
		t.Errorf("baseURL = %q, want %q", got, want)
	}
}

func TestOpencode2BrowserLoginSelectsTheOAuthMethod(t *testing.T) {
	t.Parallel()
	want := opencode2OnLoadedServer("opencode2 auth login openai --method chatgpt-browser")
	if opencode2Harness.Login == nil {
		t.Fatal("opencode2 has no browser-login facts")
	}
	if got := opencode2Harness.Login.BrowserCommand; got != want {
		t.Errorf("browser login args = %v, want %v", got, want)
	}
}

// TestOpencode2OnLoadedServerWaitsForTheConfig pins that the command runs only
// once the server lists plugins for the working directory, and on that server.
func TestOpencode2OnLoadedServerWaitsForTheConfig(t *testing.T) {
	t.Parallel()
	calls, dir := runOpencode2OnLoadedServer(t, `
if [ "$(grep -c '^curl' "$LOG")" -lt 3 ]; then echo '{"data":[]}'; else echo '{"data":[{"id":"a"}]}'; fi`)
	ask := "curl -sS -m 5 -u opencode:secret -G --data-urlencode location[directory]=" + dir +
		" http://127.0.0.1:4096/api/plugin\n"
	want := strings.Repeat(ask, 3) + "opencode2 mcp auth x --server http://127.0.0.1:4096\n"
	if calls != want {
		t.Errorf("calls = %q; want %q", calls, want)
	}
}

// TestOpencode2OnLoadedServerBoundsTheWaitOnAStalledServer pins that the wait
// ends 30 s in, however long the server holds each request, and that the
// command runs then.
func TestOpencode2OnLoadedServerBoundsTheWaitOnAStalledServer(t *testing.T) {
	t.Parallel()
	calls, _ := runOpencode2OnLoadedServer(t, `echo $(($(cat "$CLOCK") + $3)) > "$CLOCK"; exit 28`)
	var limits []string
	lines := strings.Split(strings.TrimSpace(calls), "\n")
	for _, line := range lines[:len(lines)-1] {
		limits = append(limits, strings.Fields(line)[3])
	}
	// Each request spends its limit and each pause 2 s, so the last one gets
	// what is left: 5+2+5+2+5+2+5+2+2 = 30.
	if diff := cmp.Diff([]string{"5", "5", "5", "5", "2"}, limits); diff != "" {
		t.Errorf("request limits = %v, want %v (-want +got):\n%s", limits, []string{"5", "5", "5", "5", "2"}, diff)
	}
	if want := "opencode2 mcp auth x --server http://127.0.0.1:4096"; lines[len(lines)-1] != want {
		t.Errorf("last call = %q, want %q", lines[len(lines)-1], want)
	}
}

// runOpencode2OnLoadedServer runs the shell line against a fake clock and a
// fake curl that runs the answer script; it returns the curl and opencode2
// calls and the working directory. A pause advances the clock by 2 s.
func runOpencode2OnLoadedServer(t *testing.T, answer string) (string, string) {
	t.Helper()
	bin, dir := t.TempDir(), t.TempDir()
	log, clock := filepath.Join(bin, "log"), filepath.Join(bin, "clock")
	if err := os.WriteFile(clock, []byte("1000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, script := range map[string]string{
		"curl":      `echo "curl $*" >> "$LOG"` + "\n" + answer,
		"date":      `cat "$CLOCK"`,
		"sleep":     `echo $(($(cat "$CLOCK") + 2)) > "$CLOCK"`,
		"opencode2": `echo "opencode2 $*" >> "$LOG"`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	//testenv:allow runs the shell line against fakes on PATH
	command := exec.CommandContext(ctx, "/bin/sh", "-c", opencode2OnLoadedServer("opencode2 mcp auth 'x'"))
	command.WaitDelay = time.Second
	command.Dir = dir
	command.Env = []string{
		"PATH=" + bin + ":/usr/bin:/bin",
		"OPENCODE_SERVER_PASSWORD=secret",
		"PWD=" + dir,
		"LOG=" + log,
		"CLOCK=" + clock,
	}
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("run: %v\n%s", err, output)
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return string(calls), dir
}

// TestOpencodeProviderDocumentCarriesAnInlineCredential pins the credential a
// learn-mode journey observes: the provider document's options carry a literal
// apiKey, which the read-back classifies as a static credential scoped by the
// derived env-var name <PROVIDERID>_API_KEY (stubCredentialEnvVar) and the
// entry's baseURL host. Without it the UC1 secret assertion has nothing to find.
func TestOpencodeProviderDocumentCarriesAnInlineCredential(t *testing.T) {
	t.Parallel()
	provider, err := StartStubProvider(t)
	if err != nil {
		t.Fatalf("StartStubProvider: %v", err)
	}
	t.Cleanup(provider.Stop)

	content := opencode2Harness.Stub.HomeFiles(provider.Addr())[opencodeStubConfigTarget]
	var document struct {
		Provider map[string]struct {
			Options struct {
				APIKey string `json:"apiKey"`
			} `json:"options"`
		} `json:"provider"`
	}
	if err := json.Unmarshal([]byte(content), &document); err != nil {
		t.Fatalf("decode provider config %q: %v", content, err)
	}
	if document.Provider[stubProviderID].Options.APIKey == "" {
		t.Fatalf("provider %q carries no inline apiKey: %q", stubProviderID, content)
	}
}

// TestOpencodeProviderDocumentClassifiesAsTheAssertedCredential pins the journey's
// premise without a VM: the read-back classifies the stub provider document's
// inline apiKey as a static credential named exactly what UC1 asserts
// (LearnFacts.CredentialEnvVar), scoped to the advertised host. It ties the stub's document to the
// assertion, so a change to the provider id or the options shape fails here
// rather than only on a host accept.
func TestOpencodeProviderDocumentClassifiesAsTheAssertedCredential(t *testing.T) {
	t.Parallel()
	provider, err := StartStubProvider(t)
	if err != nil {
		t.Fatalf("StartStubProvider: %v", err)
	}
	t.Cleanup(provider.Stop)

	content := opencode2Harness.Stub.HomeFiles(provider.Addr())[opencodeStubConfigTarget]
	credentials := readback.InlineCredentialsIn(opencodeStubConfigTarget, []byte(content))
	var found bool
	for _, credential := range credentials {
		if credential.Kind != readback.CredentialStatic ||
			credential.EnvVar != opencode2Harness.Learn.CredentialEnvVar {
			continue
		}
		found = true
		if diff := cmp.Diff([]string{stubHost}, credential.Hosts); diff != "" {
			t.Errorf("credential hosts = %v, want %v (-want +got):\n%s", credential.Hosts, []string{stubHost}, diff)
		}
	}
	if !found {
		t.Fatalf(
			"InlineCredentialsIn found no static credential %q in %q",
			opencode2Harness.Learn.CredentialEnvVar,
			content,
		)
	}
}

// opencode2's write tool requires `path`; any other key is a tool error the
// turn survives silently.
func TestOpencode2WriteFileCallMatchesTheWriteToolSchema(t *testing.T) {
	t.Parallel()
	call := opencode2Harness.Drive.WriteFileCall("/workspace/a.txt", "hi")
	var arguments map[string]string
	if err := json.Unmarshal([]byte(call.Arguments), &arguments); err != nil {
		t.Fatalf("arguments %q: %v", call.Arguments, err)
	}
	want := map[string]string{"path": "/workspace/a.txt", "content": "hi"}
	if call.Name != "write" || !maps.Equal(arguments, want) {
		t.Errorf("call = %s(%v), want write(%v)", call.Name, arguments, want)
	}
}

// The stub is the only enabled provider, so opencode2 cannot fall back to its
// built-in default model, whose provider the VM cannot reach (#881).
func TestOpencodeProviderDocumentEnablesOnlyTheStub(t *testing.T) {
	t.Parallel()
	var document struct {
		EnabledProviders []string `json:"enabled_providers"`
	}
	if err := json.Unmarshal([]byte(opencodeProviderDocument("http://stub.test:1")), &document); err != nil {
		t.Fatal(err)
	}
	if len(document.EnabledProviders) != 1 || document.EnabledProviders[0] != stubProviderID {
		t.Errorf("enabled_providers = %v, want only %q", document.EnabledProviders, stubProviderID)
	}
}
