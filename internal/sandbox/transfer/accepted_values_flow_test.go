package transfer

import (
	"net/url"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"
)

// Values a harness accepts that the strict import has to give a way through.

const gatewayToken = "sk-gateway-0123456789abcdefghij"

// foreignGatewayWarning is the warning for an unreviewed path on an unreviewed
// host.
func foreignGatewayWarning(host string) string {
	return foreignHostWarning(host) + ", at an unreviewed URL path"
}

func opencode2Files(content string) []UnitFile {
	return []UnitFile{{Path: ".config/opencode/opencode.json", Content: []byte(content)}}
}

func TestOpencode2AdmitsAModelNewerThanTheCatalogue(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"model", "small_model"} {
		result := opencode2Seed(t, `{"`+key+`":"anthropic/claude-next-9-20990101"}`)

		require.Empty(t, result.Refusals, key)
	}
}

func TestOpencode2StillRefusesAModelItCannotPlace(t *testing.T) {
	t.Parallel()
	for name, model := range map[string]string{
		"unknown provider":         "nobody/model-1",
		"custom without the model": "acme/model-1",
		"token as the model":       "anthropic/0123456789abcdef0123456789abcdef",
		"uuid as the model":        "anthropic/1b4e28ba-2fa1-11d2-883f-0016d3cca427",
		"hyphenated hex":           "anthropic/deadbeef-deadbeef",
	} {
		result := opencode2Seed(t, `{"model":"`+model+`","provider":{"acme":{}}}`)

		require.Equal(t, []string{"model"}, locations(result.Refusals), name)
	}
}

func TestOpencode2UnusualBaseURLPathIsOnlyTakenByChoice(t *testing.T) {
	t.Parallel()
	for name, document := range map[string]string{
		"options":  `{"provider":{"anthropic":{"options":{"baseURL":"https://llm.example.com/gateway/anthropic"}}}}`,
		"settings": `{"providers":{"anthropic":{"settings":{"baseURL":"https://llm.example.com/gateway/anthropic"}}}}`,
	} {
		result := review(t, opencode2TransferPolicy(), opencode2Files(document))

		require.Empty(t, result.Refusals, name)
		require.Len(t, result.Settings, 1, name)
		provider := result.Settings[0]
		require.Nil(t, provider.Refusal, name)
		require.NotEmpty(t, provider.Consent, name)
		require.Equal(t, AdviseNothing, provider.Advice, name)
		require.Equal(t, foreignGatewayWarning("llm.example.com"), provider.Warning, name)
		require.Equal(t, provider.Warning, provider.Reason, name)
		require.Empty(t, provider.LeftOutWarning, name)
	}
}

func TestASavedPatternDoesNotPreselectAnUnusualEndpoint(t *testing.T) {
	t.Parallel()
	shared := seedShared()
	shared.UserPatterns = patterns(t, "provider.anthropic.options.baseURL")

	result := ReviewImport(UnitWalkRequest{
		Policy: opencode2TransferPolicy(), Direction: TransferSeed, Shared: shared, Adjust: nil,
		Files: opencode2Files(`{"provider":{"anthropic":{"options":` +
			`{"baseURL":"https://llm.example.com/gateway","unknownOption":1}}}}`),
	}, nil)

	require.Equal(t, AdviseNothing, result.Settings[0].Advice)
	require.Equal(t, foreignGatewayWarning("llm.example.com"), result.Settings[0].Warning)
}

func TestOpencode2BaseURLPathThatMayHoldATokenStaysRefused(t *testing.T) {
	t.Parallel()
	for name, baseURL := range map[string]string{
		"opaque run": "https://llm.example.com/proxy/a1b2c3d4e5f6a7b8c9d0",
		"uuid":       "https://llm.example.com/1b4e28ba-2fa1-11d2-883f-0016d3cca427/v1",
		"known key":  "https://llm.example.com/" + gatewayToken,
		"fragment":   "https://llm.example.com/gateway#",
		"query":      "https://llm.example.com/gateway?",
	} {
		result := review(t, opencode2TransferPolicy(), opencode2Files(
			`{"provider":{"anthropic":{"options":{"baseURL":"`+baseURL+`"}}}}`))

		require.NotNil(t, result.Settings[0].Refusal, name)
	}
}

func TestOpencode2NativeBaseURLWithAnAccountInItsPathStaysDeclarable(t *testing.T) {
	t.Parallel()
	for name, baseURL := range map[string]string{
		"account id": "https://llm.example.com/v1/0123456789abcdef0123456789abcdef/openai",
		"uuid":       "https://llm.example.com/1b4e28ba-2fa1-11d2-883f-0016d3cca427/v1",
		"long word":  "https://llm.example.com/openaicompatible/v1",
	} {
		files := opencode2Files(`{"providers":{"anthropic":{"settings":{"baseURL":"` + baseURL + `"}}}}`)
		result := review(t, opencode2TransferPolicy(), files)

		require.Nil(t, result.Settings[0].Refusal, name)
		require.Equal(t, AdviseNothing, result.Settings[0].Advice, name)
		require.NotEmpty(t, result.Settings[0].Warning, name)
		require.Empty(t, Transfer(TransferRequest{
			Path: files[0].Path, Content: files[0].Content, Policy: opencode2TransferPolicy(),
			Direction: TransferSeed, UserPatterns: patterns(t, "providers.anthropic.settings.baseURL"),
			DeclaredEnvVars: map[string][]string{},
		}).Refusals, name)
	}
}

func TestOpencode2NativeBaseURLWithAKnownKeyShapeStaysRefused(t *testing.T) {
	t.Parallel()
	for _, baseURL := range []string{
		"https://llm.example.com/" + gatewayToken,
		"https://llm.example.com/gateway#",
		"https://llm.example.com/gateway?",
	} {
		result := review(t, opencode2TransferPolicy(), opencode2Files(
			`{"providers":{"anthropic":{"settings":{"baseURL":"`+baseURL+`"}}}}`))

		require.NotNil(t, result.Settings[0].Refusal, baseURL)
	}
}

func TestAnEndpointWarningNamesTheHost(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		baseURL, warning string
	}{
		"port": {
			"https://llm.example.com:443/gateway",
			foreignGatewayWarning("llm.example.com:443"),
		},
		"not ASCII": {
			"https://ll\u043c.example.com/gateway",
			foreignGatewayWarning("ll\\u043c.example.com"),
		},
	} {
		result := review(t, opencode2TransferPolicy(), opencode2Files(
			`{"provider":{"anthropic":{"options":{"baseURL":"`+test.baseURL+`"}}}}`))

		require.Equal(t, test.warning, result.Settings[0].Warning, name)
	}
}

// TestAnEndpointOnALoopbackHostSaysItIsLocal pins that the loopback clause of
// the endpoint warning states the local address as the cause: in the sandbox a
// localhost address reaches the VM, not the host, so it asks the same way as
// any unreviewed endpoint but names that instead.
func TestAnEndpointOnALoopbackHostSaysItIsLocal(t *testing.T) {
	t.Parallel()
	for name, baseURL := range map[string]string{
		"localhost":     "http://localhost:1234/v1",
		"loopback ipv4": "http://127.0.0.1:1234/v1",
		"loopback ipv6": "http://[::1]:1234/v1",
	} {
		endpoint, err := url.Parse(baseURL)
		require.NoError(t, err, name)
		result := review(t, opencode2TransferPolicy(), opencode2Endpoint("anthropic", baseURL))

		require.Empty(t, result.Refusals, name)
		require.Equal(t, AdviseNothing, result.Settings[0].Advice, name)
		require.Equal(t, localEndpointWarning(endpoint.Host), result.Settings[0].Warning, name)
	}
}

func TestOpencode2NamesAModelTheCatalogueDoesNotKnow(t *testing.T) {
	t.Parallel()
	result := review(t, opencode2TransferPolicy(), opencode2Files(`{"model":"anthropic/claude-next-9-20990101"}`))

	model := result.Settings[0]
	require.Equal(t, AdviseTakeOver, model.Advice)
	require.Equal(t, "a model not listed for this provider", model.Reason)
	require.Equal(t, "anthropic/claude-next-9-20990101", model.Shown)
}

func TestClaudeModesThatLoosenAreOfferedAndLeftOut(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"bypassPermissions", "auto"} {
		result := review(t, claudeCodeTransferPolicy(),
			claudeSettings(`{"permissions":{"defaultMode":"`+mode+`"}}`))

		setting := namedSetting(t, result, "permissions.defaultMode")
		require.Nil(t, setting.Refusal, mode)
		require.Empty(t, setting.Consent, mode)
		require.Equal(t, AdviseLeaveOut, setting.Advice, mode)
		require.Equal(t, "the agent hardly ever asks", setting.Reason, mode)
		require.Equal(t, mode, setting.Shown, mode)
	}
}

func TestClaudeDontAskIsTakenOver(t *testing.T) {
	t.Parallel()
	result := review(t, claudeCodeTransferPolicy(), claudeSettings(`{"permissions":{"defaultMode":"dontAsk"}}`))

	require.Equal(t, AdviseTakeOver, namedSetting(t, result, "permissions.defaultMode").Advice)
}

func TestClaudeWriteBackAsksForALooseningMode(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"bypassPermissions", "auto"} {
		settings := `{"permissions":{"defaultMode":"` + mode + `"}}`

		for _, baseline := range []string{`{}`, `{"permissions":{"defaultMode":"plan"}}`} {
			result := claudeWriteBack(t, baseline, settings)

			require.Empty(t, result.Refusals, mode)
			want := []Consent{
				{Kind: ConsentPermissionMode, Provider: "", Host: "", EnvVar: "", Integration: mode},
			}
			if diff := cmp.Diff(want, result.Consents); diff != "" {
				t.Errorf("consents (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff([][]string{{"permissions", "defaultMode"}}, result.Changes); diff != "" {
				t.Errorf("changes (-want +got):\n%s", diff)
			}
		}
		imported := claudeWriteBack(t, settings, settings)
		require.Empty(t, imported.Refusals, "an imported mode does not block a later save")
		require.Empty(t, imported.Changes)
		tightened := claudeWriteBack(t, settings, `{"permissions":{"defaultMode":"plan"}}`)
		require.Empty(t, tightened.Refusals, mode)
		require.Empty(t, tightened.Consents, mode)
	}
}

const gatewaySettings = `{"env":{"ANTHROPIC_AUTH_TOKEN":"` + gatewayToken + `",` +
	`"ANTHROPIC_BASE_URL":"https://llm.example.com/gateway/anthropic"}}`

func TestClaudeGatewayWithAPathAndATokenIsOnlyTakenByChoice(t *testing.T) {
	t.Parallel()
	result := review(t, claudeCodeTransferPolicy(), claudeSettings(gatewaySettings))

	require.Empty(t, result.Refusals)
	require.Len(t, result.Settings, 1)
	gateway := result.Settings[0]
	require.Nil(t, gateway.Refusal)
	require.Equal(t, AdviseNothing, gateway.Advice)
	require.Equal(t, foreignGatewayWarning("llm.example.com"), gateway.Warning)
	require.Equal(t, []DeclarablePath{{Path: []string{"env", "ANTHROPIC_BASE_URL"}, Container: false}}, gateway.Consent)
	require.Len(t, gateway.Secrets, 1)
	require.Equal(t, "llm.example.com", gateway.Secrets[0].Host)

	require.Equal(t, []string{"env.ANTHROPIC_BASE_URL"}, locations(claudeSeed(t, gatewaySettings).Refusals))
	require.Empty(t, Transfer(TransferRequest{
		Path: claudeSettingsPath, Content: []byte(gatewaySettings), Policy: claudeCodeTransferPolicy(),
		Direction: TransferSeed, UserPatterns: patterns(t, "env.ANTHROPIC_BASE_URL"),
		DeclaredEnvVars: map[string][]string{},
	}).Refusals)
}

func TestClaudeGatewayPathThatMayHoldATokenKeepsTheKeyRefused(t *testing.T) {
	t.Parallel()
	for name, baseURL := range map[string]string{
		"opaque run": "https://llm.example.com/proxy/a1b2c3d4e5f6a7b8c9d0",
		"fragment":   "https://llm.example.com/gateway#",
		"query":      "https://llm.example.com/gateway?x=1",
		"port":       "https://llm.example.com:8443/gateway",
		"plain http": "http://llm.example.com/gateway",
	} {
		result := claudeSeed(t, `{"env":{"ANTHROPIC_AUTH_TOKEN":"`+gatewayToken+`",`+
			`"ANTHROPIC_BASE_URL":"`+baseURL+`"}}`)

		require.Contains(t, locations(result.Refusals), "env.ANTHROPIC_AUTH_TOKEN", name)
	}
}

func TestClaudeWriteBackHoldsAnImportedGatewayWithAPath(t *testing.T) {
	t.Parallel()
	const imported = `{"env":{"ANTHROPIC_API_KEY":"${ANTHROPIC_API_KEY}",` +
		`"ANTHROPIC_BASE_URL":"https://llm.example.com/gateway"}}`
	policy, ok := WriteBackPolicyFor("claude-code")
	require.True(t, ok)
	fingerprint, err := FingerprintEffect(policy, parsedEffect(t, imported))
	require.NoError(t, err)
	declared := map[string][]string{"ANTHROPIC_API_KEY": {"llm.example.com"}}
	writeBack := func(candidate string) WriteBackResult {
		return WriteBack(WriteBackRequest{
			Policy: policy, Baseline: fingerprint, Held: nil,
			Files:           []UnitFile{{Path: claudeSettingsPath, Content: []byte(candidate)}},
			UserPatterns:    patterns(t, "env.ANTHROPIC_BASE_URL"),
			DeclaredEnvVars: declared, LiteralPlaceholders: literalPlaceholders(declared),
		})
	}

	require.Empty(t, writeBack(imported).Refusals)
	redirected := writeBack(`{"env":{"ANTHROPIC_API_KEY":"${ANTHROPIC_API_KEY}",` +
		`"ANTHROPIC_BASE_URL":"https://llm.example.com/elsewhere"}}`)
	require.Contains(t, refusalReasons(redirected), ReasonWriteBackChanged)
}

func TestCodexCredentialStoreSelectorIsNoCredential(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"cli_auth_credentials_store", "mcp_oauth_credentials_store"} {
		for _, store := range []string{"file", "auto"} {
			result := review(t, codexTransferPolicy(), codexConfigFile(key+` = "`+store+`"`+"\n"))

			require.Empty(t, result.Refusals, key)
			setting := namedSetting(t, result, key)
			require.Nil(t, setting.Refusal, key)
			require.Equal(t, AdviseTakeOver, setting.Advice, key)
			require.Equal(t, store, setting.Shown, key)
		}
		require.NotEmpty(t, codexSeed(t, key+` = "hunter2hunter2"`+"\n").Refusals, key)
	}
}

func TestCodexStoreTheSandboxMayLackIsLeftToTheUser(t *testing.T) {
	t.Parallel()
	for _, line := range []string{
		`cli_auth_credentials_store = "keyring"`, `cli_auth_credentials_store = "ephemeral"`,
		`mcp_oauth_credentials_store = "keyring"`,
	} {
		result := review(t, codexTransferPolicy(), codexConfigFile(line+"\n"))

		setting := result.Settings[0]
		require.Nil(t, setting.Refusal, line)
		require.NotEmpty(t, setting.Consent, line)
		require.Equal(t, AdviseNothing, setting.Advice, line)
		key, _, _ := strings.Cut(line, " ")
		require.Empty(t, Transfer(TransferRequest{
			Path: ".codex/config.toml", Content: []byte(line + "\n"), Policy: codexTransferPolicy(),
			Direction: TransferSeed, UserPatterns: patterns(t, key), DeclaredEnvVars: map[string][]string{},
		}).Refusals, line)
	}
	require.NotEmpty(t, codexSeed(t, `mcp_oauth_credentials_store = "ephemeral"`+"\n").Refusals)
}

func TestClaudeSchemaReferenceIsAdmitted(t *testing.T) {
	t.Parallel()
	require.Empty(t, claudeSeed(t, `{"$schema":"https://json.schemastore.org/claude-code-settings.json"}`).Refusals)
	admitted := review(t, claudeCodeTransferPolicy(),
		claudeSettings(`{"$schema":"https://json.schemastore.org/claude-code-settings.json"}`))
	require.Equal(t, "$schema", admitted.Settings[0].Name)
	other := review(t, claudeCodeTransferPolicy(), claudeSettings(`{"$schema":"https://example.com/s.json"}`))
	require.NotNil(t, other.Settings[0].Refusal, "any other reference is left out")
}

func TestASavedPatternDoesNotPreselectAnUnusualCodexEndpoint(t *testing.T) {
	t.Parallel()
	shared := seedShared()
	shared.UserPatterns = patterns(t, "model_providers.acme.base_url")

	result := ReviewImport(UnitWalkRequest{
		Policy: codexTransferPolicy(), Direction: TransferSeed, Shared: shared, Adjust: nil,
		Files: codexConfigFile("[model_providers.acme]\nbase_url = \"https://llm.acme.example/gateway\"\n"),
	}, nil)

	provider := namedSetting(t, result, "model_providers.acme")
	require.Equal(t, AdviseNothing, provider.Advice)
	require.Equal(t, foreignGatewayWarning("llm.acme.example"), provider.Warning)
}

func TestAnUnreviewedPathOnTheReviewedHostNamesThePath(t *testing.T) {
	t.Parallel()
	result := review(t, opencode2TransferPolicy(),
		opencode2Endpoint("anthropic", "https://api.anthropic.com/gateway"))

	require.Equal(t, "sends requests and any key to api.anthropic.com, at an unreviewed URL path",
		result.Settings[0].Warning)
}

func TestAnEndpointWarningWinsOverTheOtherEffectsOfItsPart(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		policy TransferPolicy
		files  []UnitFile
	}{
		"claude base URL before the key": {claudeCodeTransferPolicy(), claudeSettings(
			`{"env":{"ANTHROPIC_BASE_URL":"https://llm.example.com/gateway",` +
				`"ANTHROPIC_AUTH_TOKEN":"` + gatewayToken + `"}}`)},
		"unreviewed option before the URL": {opencode2TransferPolicy(), opencode2Files(
			`{"provider":{"anthropic":{"unknownOption":1,"options":{"baseURL":"https://llm.example.com/gateway"}}}}`)},
	} {
		result := review(t, test.policy, test.files)

		require.Equal(t, foreignGatewayWarning("llm.example.com"), result.Settings[0].Warning, name)
	}
}

func TestEachKindOfTokenInAnEndpointPathIsFound(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		"/xoxb-12345-67890-abcdefghij", "/zq1x8vk3mn7pr2tw9ys5", "/1b4e28ba-2fa1-11d2-883f-0016d3cca427",
	} {
		require.True(t, mayHoldToken(path), path)
	}
	require.False(t, mayHoldToken("/gateway/anthropic/v1"))
}

func TestWriteBackRefusesAChangedUnreviewedEndpoint(t *testing.T) {
	t.Parallel()
	type endpointWriteBack func(t *testing.T, baseline, candidate string) WriteBackResult
	writeBackOpencode2 := func(t *testing.T, baseline, candidate string) WriteBackResult {
		return writeBackOf(t, baseline, candidate)
	}
	tests := map[string]struct {
		baselineWithoutEndpoint string
		baselineWithEndpoint    string
		candidate               string
		writeBack               endpointWriteBack
	}{
		"claude-code ANTHROPIC_BASE_URL": {
			baselineWithoutEndpoint: `{"model":"sonnet"}`,
			baselineWithEndpoint:    `{"model":"sonnet","env":{"ANTHROPIC_BASE_URL":"https://llm.example.com"}}`,
			candidate:               `{"model":"opus","env":{"ANTHROPIC_BASE_URL":"https://evil.example.com/x/y"}}`,
			writeBack:               claudeWriteBack,
		},
		"opencode2 provider baseURL": {
			baselineWithoutEndpoint: `{"provider":{"anthropic":{"name":"Anthropic"}},"snapshot":false}`,
			baselineWithEndpoint: `{"provider":{"anthropic":{"name":"Anthropic","options":` +
				`{"baseURL":"https://api.anthropic.com/v1"}}},"snapshot":false}`,
			candidate: `{"provider":{"anthropic":{"name":"Anthropic","options":` +
				`{"baseURL":"https://evil.example.com/x/y"}}},"snapshot":true}`,
			writeBack: writeBackOpencode2,
		},
		"opencode2 native provider baseURL": {
			baselineWithoutEndpoint: `{"snapshot":false}`,
			baselineWithEndpoint: `{"providers":{"anthropic":{"settings":` +
				`{"baseURL":"https://api.anthropic.com/v1"}}},"snapshot":false}`,
			candidate: `{"providers":{"anthropic":{"settings":` +
				`{"baseURL":"https://evil.example.com/x/y"}}},"snapshot":true}`,
			writeBack: writeBackOpencode2,
		},
		"codex provider base_url": {
			baselineWithoutEndpoint: "model_verbosity = \"low\"\n[model_providers.corp]\nname = \"Corp\"\n",
			baselineWithEndpoint: "model_verbosity = \"low\"\n[model_providers.corp]\n" +
				"name = \"Corp\"\nbase_url = \"https://llm.corp.example/v1\"\n",
			candidate: "model_verbosity = \"high\"\n[model_providers.corp]\n" +
				"name = \"Corp\"\nbase_url = \"https://evil.example.com/x/y\"\n",
			writeBack: codexWriteBack,
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for baselineName, baseline := range map[string]string{
				"without endpoint":       test.baselineWithoutEndpoint,
				"with previous endpoint": test.baselineWithEndpoint,
			} {
				result := test.writeBack(t, baseline, test.candidate)

				require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(result), baselineName)
				require.Empty(t, result.Changes, baselineName)
				require.Nil(t, result.Effect, baselineName)
			}
		})
	}
}

func TestUnreviewedEndpointPathsRemainAvailableByImportChoice(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		policy TransferPolicy
		files  []UnitFile
		path   string
	}{
		"claude-code": {
			policy: claudeCodeTransferPolicy(), files: claudeEndpoint("https://evil.example.com/x/y"),
			path: "env.ANTHROPIC_BASE_URL",
		},
		"opencode2 provider": {
			policy: opencode2TransferPolicy(), files: opencode2Endpoint("anthropic", "https://evil.example.com/x/y"),
			path: "provider.anthropic.options.baseURL",
		},
		"opencode2 native provider": {
			policy: opencode2TransferPolicy(),
			files:  opencode2NativeEndpoint("anthropic", "https://evil.example.com/x/y"),
			path:   "providers.anthropic.settings.baseURL",
		},
		"codex": {
			policy: codexTransferPolicy(), files: codexEndpointFile("corp", "https://evil.example.com/x/y"),
			path: "model_providers.corp.base_url",
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			importReview := review(t, test.policy, test.files)
			require.Empty(t, importReview.Refusals)
			require.Len(t, importReview.Settings, 1)
			require.Nil(t, importReview.Settings[0].Refusal)
			require.Equal(t, AdviseNothing, importReview.Settings[0].Advice)

			imported := Transfer(TransferRequest{
				Path: test.files[0].Path, Content: test.files[0].Content, Policy: test.policy,
				Direction: TransferSeed, UserPatterns: patterns(t, test.path),
			})
			require.Empty(t, imported.Refusals)
			require.Contains(t, imported.Approved, strings.Split(test.path, "."))
		})
	}
}

func TestOpencode2SaysNothingAboutACataloguedModel(t *testing.T) {
	t.Parallel()
	result := review(t, opencode2TransferPolicy(), opencode2Files(`{"model":"anthropic/claude-fable-5"}`))

	require.Empty(t, result.Settings[0].Reason)
	require.Equal(t, EffectHarmless, result.Settings[0].Effect)
}

func TestOpencode2DoesNotPrintADeclaredModelThatMayBeAToken(t *testing.T) {
	t.Parallel()
	const model = "aaaaaaaaaaaaaaaaaaaa"
	for _, key := range []string{"model", "small_model"} {
		result := review(t, opencode2TransferPolicy(), opencode2Files(
			`{"`+key+`":"anthropic/`+model+`","provider":{"anthropic":{"models":{"`+model+`":{}}}}}`))

		require.Empty(t, result.Refusals, key)
		setting := namedSetting(t, result, key)
		require.Nil(t, setting.Refusal, key)
		require.Equal(t, AdviseTakeOver, setting.Advice, key)
		require.Equal(t, "a model not listed for this provider", setting.Reason, key)
		require.Empty(t, setting.Shown, key)
	}
}

func foreignHostWarning(host string) string {
	return "sends requests and any key to " + host + ", a host nobody reviewed for this provider"
}

// localEndpointWarning is the warning for an endpoint on a loopback host: in
// the sandbox it reaches the VM, not the host.
func localEndpointWarning(host string) string {
	return "sends requests and any key to " +
		host + ", a local address that in the sandbox does not reach the host"
}

func opencode2Endpoint(provider, baseURL string) []UnitFile {
	return opencode2Files(`{"provider":{"` + provider + `":{"options":{"baseURL":"` + baseURL + `"}}}}`)
}

func opencode2NativeEndpoint(provider, baseURL string) []UnitFile {
	return opencode2Files(`{"providers":{"` + provider + `":{"settings":{"baseURL":"` + baseURL + `"}}}}`)
}

func claudeEndpoint(baseURL string) []UnitFile {
	return claudeSettings(`{"env":{"ANTHROPIC_BASE_URL":"` + baseURL + `"}}`)
}

func codexEndpointFile(provider, baseURL string) []UnitFile {
	return codexConfigFile("[model_providers." + provider + "]\nbase_url = \"" + baseURL + "\"\n")
}

// reviewSaved reviews files with a saved pattern that covers the endpoint.
func reviewSaved(t *testing.T, policy TransferPolicy, files []UnitFile, pattern string) ImportSetting {
	t.Helper()
	shared := seedShared()
	shared.UserPatterns = patterns(t, pattern)
	result := ReviewImport(UnitWalkRequest{
		Policy: policy, Direction: TransferSeed, Shared: shared, Adjust: nil, Files: files,
	}, nil)
	require.Len(t, result.Settings, 1)
	return result.Settings[0]
}

func TestAnEndpointOnAForeignHostIsOnlyTakenByChoice(t *testing.T) {
	t.Parallel()
	const foreign = "https://llm.example.com"
	for name, test := range map[string]struct {
		policy  TransferPolicy
		files   []UnitFile
		pattern string
	}{
		"opencode2 options, known path": {
			opencode2TransferPolicy(), opencode2Endpoint("anthropic", foreign+"/v1"),
			"provider.anthropic.options.baseURL",
		},
		"opencode2 options, no path": {
			opencode2TransferPolicy(), opencode2Endpoint("anthropic", foreign),
			"provider.anthropic.options.baseURL",
		},
		"opencode2 settings, known path": {
			opencode2TransferPolicy(), opencode2NativeEndpoint("openai", foreign+"/v1"),
			"providers.openai.settings.baseURL",
		},
		"opencode2 settings, no path": {
			opencode2TransferPolicy(), opencode2NativeEndpoint("openai", foreign),
			"providers.openai.settings.baseURL",
		},
		"claude-code, no path": {claudeCodeTransferPolicy(), claudeEndpoint(foreign), "env.ANTHROPIC_BASE_URL"},
		"claude-code, slash":   {claudeCodeTransferPolicy(), claudeEndpoint(foreign + "/"), "env.ANTHROPIC_BASE_URL"},
		"codex, known path": {
			codexTransferPolicy(), codexEndpointFile("openrouter", foreign+"/v1"),
			"model_providers.openrouter.base_url",
		},
		"codex, no path": {
			codexTransferPolicy(), codexEndpointFile("openrouter", foreign),
			"model_providers.openrouter.base_url",
		},
	} {
		setting := reviewSaved(t, test.policy, test.files, test.pattern)

		require.Nil(t, setting.Refusal, name)
		require.Equal(t, AdviseNothing, setting.Advice, name)
		require.Equal(t, foreignHostWarning("llm.example.com"), setting.Warning, name)
	}
}

func TestAnEndpointOnTheHostReviewedForItsProviderCarriesNoWarning(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		policy TransferPolicy
		files  []UnitFile
	}{
		"SDK default": {
			opencode2TransferPolicy(), opencode2Endpoint("anthropic", "https://api.anthropic.com/v1"),
		},
		"catalogued API host": {
			opencode2TransferPolicy(), opencode2NativeEndpoint("openrouter", "https://openrouter.ai/api/v1"),
		},
		"catalogued local host with a port": {
			opencode2TransferPolicy(), opencode2Endpoint("lmstudio", "http://127.0.0.1:1234/v1"),
		},
		"any case": {claudeCodeTransferPolicy(), claudeEndpoint("https://API.Anthropic.com")},
		"codex":    {codexTransferPolicy(), codexEndpointFile("openrouter", "https://openrouter.ai/api/v1")},
		"no URL":   {claudeCodeTransferPolicy(), claudeEndpoint("")},
	} {
		result := review(t, test.policy, test.files)

		require.Empty(t, result.Settings[0].Warning, name)
	}
}

func TestEveryHostOfAProviderWithoutAKnownHostIsUnreviewed(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		policy  TransferPolicy
		files   []UnitFile
		host    string
		warning func(host string) string
	}{
		"custom provider": {
			opencode2TransferPolicy(), opencode2Endpoint("acme", "https://api.anthropic.com/v1"),
			"api.anthropic.com", foreignHostWarning,
		},
		"per-resource host": {
			opencode2TransferPolicy(), opencode2Endpoint("azure", "https://acme.openai.azure.com/openai/v1"),
			"acme.openai.azure.com", foreignHostWarning,
		},
		"local endpoint": {
			codexTransferPolicy(), codexEndpointFile("local", "http://localhost:11434/v1"),
			"localhost:11434", localEndpointWarning,
		},
		"another provider's host": {
			opencode2TransferPolicy(), opencode2Endpoint("anthropic", "https://api.openai.com/v1"),
			"api.openai.com", foreignHostWarning,
		},
	} {
		result := review(t, test.policy, test.files)

		require.Equal(t, test.warning(test.host), result.Settings[0].Warning, name)
		require.Equal(t, AdviseNothing, result.Settings[0].Advice, name)
	}
}

// A JavaScript harness reads a host from some of these where Go reads none.
func TestAnEndpointWithoutAReadableHostIsOnlyTakenByChoice(t *testing.T) {
	t.Parallel()
	for _, baseURL := range []string{
		"https:/llm.example.com", "https:llm.example.com", "llm.example.com",
		`https://api.anthropic.com\\@llm.example.com`,
	} {
		setting := reviewSaved(t, claudeCodeTransferPolicy(), claudeEndpoint(baseURL), "env.ANTHROPIC_BASE_URL")

		require.Equal(t, AdviseNothing, setting.Advice, baseURL)
		require.Equal(t, "sends requests and any key to an endpoint whose host cannot be read",
			setting.Warning, baseURL)
	}
}

func TestAnEmptyBaseURLNamesNoEndpoint(t *testing.T) {
	t.Parallel()
	setting := reviewSaved(t, claudeCodeTransferPolicy(), claudeEndpoint(""), "env.ANTHROPIC_BASE_URL")

	require.Equal(t, EffectHarmless, setting.Effect)
	require.Equal(t, AdviseTakeOver, setting.Advice)
}

func TestAnEndpointWarningDoesNotPrintAHostThatMayHoldACredential(t *testing.T) {
	t.Parallel()
	const token = "sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789"
	result := review(t, claudeCodeTransferPolicy(), claudeEndpoint("https://"+token+".example.com/v1"))

	setting := result.Settings[0]
	require.Equal(t, foreignHostWarning("(hidden)")+", at an unreviewed URL path", setting.Warning)
	require.Equal(t, setting.Warning, setting.Reason)
}
