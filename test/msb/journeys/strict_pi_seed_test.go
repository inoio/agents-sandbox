package journeys

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// TestPiSeedSettingsDocumentHoldsTheAssertedValues pins the host settings the
// strict-pi-seed journey's scope assertions read back, so a shifted fixture
// cannot sail through the journey's own checks with a value pi records
// differently.
func TestPiSeedSettingsDocumentHoldsTheAssertedValues(t *testing.T) {
	t.Parallel()
	settings, err := decodeJSONSettings(piSeedSettingsDocument)
	if err != nil {
		t.Fatal(err)
	}
	compaction, _ := settings["compaction"].(map[string]any)
	if compaction["enabled"] != true || compaction["reserveTokens"] != int64(16384) {
		t.Errorf("compaction = %v, want enabled with 16384 reserveTokens:\n%s", compaction, piSeedSettingsDocument)
	}
	codemode, _ := settings["codemode"].(map[string]any)
	if codemode["inlineBudget"] != int64(0) {
		t.Errorf("codemode = %v, want inlineBudget 0:\n%s", codemode, piSeedSettingsDocument)
	}
	budgets, _ := settings["thinkingBudgets"].(map[string]any)
	if budgets["low"] != int64(1024) {
		t.Errorf("thinkingBudgets = %v, want low 1024:\n%s", budgets, piSeedSettingsDocument)
	}
}

// TestPiSeedScopeProblemPinsTheManagedSettings walks piSeedScopeProblem over
// the managed settings the journey cares about: the imported preferences and
// tools, and every state key, left-out setting, and stray value it must
// refuse.
func TestPiSeedScopeProblemPinsTheManagedSettings(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		managed string
		fails   bool
	}{
		"the imported settings": {managed: mustJSON(map[string]any{
			"theme": "dark", "quietStartup": true, "defaultProvider": stubProviderID,
			"defaultTools": []any{"read", "bash", "-powershell"},
		})},
		"another theme": {fails: true, managed: mustJSON(map[string]any{
			"theme": "light", "quietStartup": true, "defaultProvider": stubProviderID,
			"defaultTools": []any{"read", "bash", "-powershell"},
		})},
		"the selector not naming the imported provider": {fails: true, managed: mustJSON(map[string]any{
			"theme": "dark", "quietStartup": true, "defaultProvider": "acme",
			"defaultTools": []any{"read", "bash", "-powershell"},
		})},
		"the quiet startup flag unset": {fails: true, managed: mustJSON(map[string]any{
			"theme": "dark", "defaultProvider": stubProviderID,
			"defaultTools": []any{"read", "bash", "-powershell"},
		})},
		"the startup tools pi keeps": {fails: true, managed: mustJSON(map[string]any{
			"theme": "dark", "quietStartup": true, "defaultProvider": stubProviderID,
			"defaultTools": []any{"bash", "edit"},
		})},
		"the startup tools pi restores": {fails: true, managed: mustJSON(map[string]any{
			"theme": "dark", "quietStartup": true, "defaultProvider": stubProviderID,
			"defaultTools": []any{"read", "bash"},
		})},
		"the tool pi starts with replaced": {fails: true, managed: mustJSON(map[string]any{
			"theme": "dark", "quietStartup": true, "defaultProvider": stubProviderID,
			"defaultTools": []any{"x", "bash", "-powershell"},
		})},
		"a second tool of pi's set replaced": {fails: true, managed: mustJSON(map[string]any{
			"theme": "dark", "quietStartup": true, "defaultProvider": stubProviderID,
			"defaultTools": []any{"read", "y", "-powershell"},
		})},
		"the excluded tool unmarked": {fails: true, managed: mustJSON(map[string]any{
			"theme": "dark", "quietStartup": true, "defaultProvider": stubProviderID,
			"defaultTools": []any{"read", "bash", "-z"},
		})},
		"the schema link": {fails: true, managed: mustJSON(map[string]any{
			"theme": "dark", "quietStartup": true, "defaultProvider": stubProviderID,
			"defaultTools": []any{"read", "bash", "-powershell"},
			"$schema":      "https://pi.dev/schemas/settings.schema.json",
		})},
		"the state pi recorded": {fails: true, managed: mustJSON(map[string]any{
			"theme": "dark", "quietStartup": true, "defaultProvider": stubProviderID,
			"defaultTools":         []any{"read", "bash", "-powershell"},
			"lastChangelogVersion": "1.12.0",
		})},
		"the package left out": {fails: true, managed: mustJSON(map[string]any{
			"theme": "dark", "quietStartup": true, "defaultProvider": stubProviderID,
			"defaultTools": []any{"read", "bash", "-powershell"},
			"packages":     []any{piSeedPackage},
		})},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := piSeedScopeProblem(test.managed)
			if (err != nil) != test.fails {
				t.Errorf("problem = %v, want one: %v", err, test.fails)
			}
		})
	}
}

// TestPiSeedScopeProblemNamesTheDecodedCause pins the failure a managed
// settings document that is not decodeable reports, so a swallowed decode
// error cannot wear an unrelated refusal and its cause keeps its wrap.
func TestPiSeedScopeProblemNamesTheDecodedCause(t *testing.T) {
	t.Parallel()
	err := piSeedScopeProblem("not-json")
	if err == nil || !strings.HasPrefix(err.Error(), "decode the managed settings") {
		t.Errorf("decode error = %v, want the decode failure the managed settings carry", err)
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("decode error = %v, want the decoded cause underneath", err)
	}
}

// TestPiSeedModelsProblemPinsTheManagedProviders walks piSeedModelsProblem
// over the managed providers the journey cares about: the imported reference
// and the host gateway's dummy as written, and every stray value pi's host
// holds no copy of.
func TestPiSeedModelsProblemPinsTheManagedProviders(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		managed string
		fails   bool
	}{
		"the imported providers": {managed: mustJSON(map[string]any{
			"providers": map[string]any{
				"acme":         map[string]any{"apiKey": "${" + piSeedAccessKeyEnvVar + "}", "baseUrl": "https://" + piSeedAcmeHost + "/v1"},
				"ollama-host":  map[string]any{"apiKey": "ollama"},
				stubProviderID: map[string]any{"apiKey": "ollama", "baseUrl": "http://host.microsandbox.internal:8081/v1"},
				"ollama-local": map[string]any{"api": "openai-completions"},
			},
		})},
		"the key values pi holds no copy of": {fails: true, managed: mustJSON(map[string]any{
			"providers": map[string]any{
				"acme":         map[string]any{"apiKey": piSeedAccessValue},
				"ollama-host":  map[string]any{"apiKey": "ollama"},
				stubProviderID: map[string]any{"apiKey": "ollama"},
			},
		})},
		// pi registers a provider only beside its baseUrl, so the members the
		// import leaves out are what the remnant must not carry.
		"the loopback provider pi's import leaves out": {fails: true, managed: mustJSON(map[string]any{
			"providers": map[string]any{
				"ollama-local": map[string]any{"baseUrl": "http://localhost:11434/v1"},
				"ollama-host":  map[string]any{"apiKey": "ollama"},
				stubProviderID: map[string]any{"apiKey": "ollama"},
			},
		})},
		"the loopback provider's key left in": {fails: true, managed: mustJSON(map[string]any{
			"providers": map[string]any{
				"ollama-local": map[string]any{"apiKey": "ollama"},
				"acme":         map[string]any{"apiKey": "${" + piSeedAccessKeyEnvVar + "}"},
				"ollama-host":  map[string]any{"apiKey": "ollama"},
				stubProviderID: map[string]any{"apiKey": "ollama"},
			},
		})},
		"the host gateway's dummy spelled otherwise": {fails: true, managed: mustJSON(map[string]any{
			"providers": map[string]any{
				"ollama-host":  map[string]any{"apiKey": "ollama2"},
				"acme":         map[string]any{"apiKey": "${" + piSeedAccessKeyEnvVar + "}"},
				stubProviderID: map[string]any{"apiKey": "ollama"},
			},
		})},
		"the acme reference spelled otherwise": {fails: true, managed: mustJSON(map[string]any{
			"providers": map[string]any{
				"acme":         map[string]any{"apiKey": "wrong-key"},
				"ollama-host":  map[string]any{"apiKey": "ollama"},
				stubProviderID: map[string]any{"apiKey": "ollama"},
			},
		})},
		"the stub provider's key spelled otherwise": {fails: true, managed: mustJSON(map[string]any{
			"providers": map[string]any{
				"acme":         map[string]any{"apiKey": "${" + piSeedAccessKeyEnvVar + "}"},
				"ollama-host":  map[string]any{"apiKey": "ollama"},
				stubProviderID: map[string]any{"apiKey": "wrong-key"},
			},
		})},
		"the schema link": {fails: true, managed: mustJSON(map[string]any{
			"$schema": "https://pi.dev/schemas/models.schema.json",
			"providers": map[string]any{
				"acme":         map[string]any{"apiKey": "${" + piSeedAccessKeyEnvVar + "}"},
				"ollama-host":  map[string]any{"apiKey": "ollama"},
				stubProviderID: map[string]any{"apiKey": "ollama"},
			},
		})},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := piSeedModelsProblem(test.managed)
			if (err != nil) != test.fails {
				t.Errorf("problem = %v, want one: %v", err, test.fails)
			}
		})
	}
}

// TestPiSeedMCPProblemPinsTheManagedServers walks piSeedMCPProblem over the
// managed MCP servers the journey cares about: the imported remote server as
// written, and every stray schema link, stdio server, or program it must
// refuse.
func TestPiSeedMCPProblemPinsTheManagedServers(t *testing.T) {
	t.Parallel()
	valid := map[string]any{
		"mcpServers": map[string]any{
			"docs": map[string]any{"type": "http", "url": piSeedMCPURL, "enabled": false},
		},
	}
	for name, test := range map[string]struct {
		managed string
		fails   bool
		message string
	}{
		"the imported remote server": {managed: mustJSON(valid)},
		"the remote server's URL spelled otherwise": {fails: true, managed: mustJSON(map[string]any{
			"mcpServers": map[string]any{
				"docs": map[string]any{"url": "https://other.example/mcp", "enabled": false},
			},
		})},
		"the remote server enabled": {fails: true, managed: mustJSON(map[string]any{
			"mcpServers": map[string]any{
				"docs": map[string]any{"url": piSeedMCPURL, "enabled": true},
			},
		})},
		"the remote server's enabled flag left out": {fails: true, managed: mustJSON(map[string]any{
			"mcpServers": map[string]any{
				"docs": map[string]any{"url": piSeedMCPURL},
			},
		})},
		"the stdio server left in": {
			fails: true, message: "the managed MCP servers keep the stdio server",
			managed: mustJSON(map[string]any{
				"mcpServers": map[string]any{
					"docs":  map[string]any{"url": piSeedMCPURL, "enabled": false},
					"local": map[string]any{"enabled": false},
				},
			}),
		},
		"the stdio program left in": {fails: true, managed: mustJSON(map[string]any{
			"mcpServers": map[string]any{
				"docs":  map[string]any{"url": piSeedMCPURL, "enabled": false},
				"docs2": map[string]any{"command": "npx"},
			},
		})},
		"the schema link": {fails: true, managed: mustJSON(map[string]any{
			"$schema": "https://pi.dev/schemas/mcp.schema.json",
			"mcpServers": map[string]any{
				"docs": map[string]any{"url": piSeedMCPURL, "enabled": false},
			},
		})},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := piSeedMCPProblem(test.managed)
			if (err != nil) != test.fails {
				t.Errorf("problem = %v, want one: %v", err, test.fails)
			}
			if test.message != "" && (err == nil || !strings.Contains(err.Error(), test.message)) {
				t.Errorf("problem = %v, want it to name %q", err, test.message)
			}
		})
	}
}

// TestPiSeedMCPProblemNamesItsDecodeAndServerFailures pins the two failures
// the managed-MCP check reports itself: a document it cannot decode, with the
// cause wrapped, and a document without a servers table.
func TestPiSeedMCPProblemNamesItsDecodeAndServerFailures(t *testing.T) {
	t.Parallel()
	err := piSeedMCPProblem("not-json")
	if err == nil || !strings.HasPrefix(err.Error(), "decode the managed settings") {
		t.Errorf("decode error = %v, want the decode failure the managed MCP carries", err)
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("decode error = %v, want the decoded cause underneath", err)
	}
	err = piSeedMCPProblem(`{}`)
	if err == nil || !strings.Contains(err.Error(), "want the imported MCP servers") {
		t.Errorf("servers error = %v, want the missing servers named", err)
	}
}

// TestPiSeedModelsProblemNamesItsDecodeAndProviderFailures pins the two
// failures the managed-providers check reports itself: a document it cannot
// decode, with the cause wrapped, and a document without a providers table.
func TestPiSeedModelsProblemNamesItsDecodeAndProviderFailures(t *testing.T) {
	t.Parallel()
	err := piSeedModelsProblem("not-json")
	if err == nil || !strings.HasPrefix(err.Error(), "decode the managed settings") {
		t.Errorf("decode error = %v, want the decode failure the managed models carry", err)
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("decode error = %v, want the decoded cause underneath", err)
	}
	err = piSeedModelsProblem(`{}`)
	if err == nil || !strings.Contains(err.Error(), "want the imported providers") {
		t.Errorf("providers error = %v, want the missing providers named", err)
	}
}

// TestFixedHostReturnsItsHost pins the context-independent host the endpoint
// question answers with.
func TestFixedHostReturnsItsHost(t *testing.T) {
	t.Parallel()
	host, err := fixedHost("llm.example.net")(nil)
	if err != nil {
		t.Fatalf("fixedHost error = %v", err)
	}
	if host != "llm.example.net" {
		t.Errorf("fixedHost host = %q, want llm.example.net", host)
	}
}

// TestStepTakeOverGatewayEndpointsAnswersAQuestionAlreadyShown pins the step
// against the race with the preceding step's answer: the first question can be
// on screen before this step takes its output offset, and the step must still
// answer it and then wait for the next question.
func TestStepTakeOverGatewayEndpointsAnswersAQuestionAlreadyShown(t *testing.T) {
	t.Parallel()
	answersPath := filepath.Join(t.TempDir(), "answers")
	script := "printf '%s\\n' " + shellQuote(piGatewayEndpointWarning) +
		"; IFS= read -r first || exit 4; printf '%s\\n' \"$first\" >> " + shellQuote(answersPath) +
		"; printf '%s\\n' " + shellQuote(piGatewayEndpointWarning) +
		"; IFS= read -r second || exit 5; printf '%s\\n' \"$second\" >> " + shellQuote(answersPath) +
		"; exit 0"
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	if err := ses.WaitForMarker(piGatewayEndpointWarning, 5*time.Second); err != nil {
		t.Fatalf("the fake session did not show the first question: %v", err)
	}
	step := stepTakeOverGatewayEndpoints("ollama-host", stubProviderID)
	if err := step.Run(&Context{TB: t, Session: ses, TimeoutFactor: 0.01}); err != nil {
		t.Fatalf("%s: %v", step.Name, err)
	}
	code, err := ses.WaitExit(3 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("the fake session exited %d (%v), want 0", code, err)
	}
	answers, err := os.ReadFile(answersPath)
	if err != nil {
		t.Fatalf("read the answers: %v", err)
	}
	if diff := cmp.Diff([]string{"t", "t"}, strings.Fields(string(answers))); diff != "" {
		t.Errorf("answers (-want +got):\n%s", diff)
	}
}
