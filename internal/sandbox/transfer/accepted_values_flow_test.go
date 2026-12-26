package transfer

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Values a harness accepts that the strict import has to give a way through.

const gatewayToken = "sk-gateway-0123456789abcdefghij"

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
		require.Equal(t, unreviewedEndpoint("llm.example.com").reason, provider.Warning, name)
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
	require.Equal(t, unreviewedEndpoint("llm.example.com").reason, result.Settings[0].Warning)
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
			"sends requests and any key to llm.example.com:443, at an unreviewed URL path",
		},
		"not ASCII": {
			"https://ll\u043c.example.com/gateway",
			"sends requests and any key to ll\\u043c.example.com, at an unreviewed URL path",
		},
	} {
		result := review(t, opencode2TransferPolicy(), opencode2Files(
			`{"provider":{"anthropic":{"options":{"baseURL":"`+test.baseURL+`"}}}}`))

		require.Equal(t, test.warning, result.Settings[0].Warning, name)
	}
}

func TestOpencode2NamesAModelTheCatalogueDoesNotKnow(t *testing.T) {
	t.Parallel()
	result := review(t, opencode2TransferPolicy(), opencode2Files(`{"model":"anthropic/claude-next-9-20990101"}`))

	model := result.Settings[0]
	require.Equal(t, AdviseTakeOver, model.Advice)
	require.Equal(t, "a model the built-in catalogue does not list", model.Reason)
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

func TestClaudeWriteBackNeverBringsInALooseningMode(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"bypassPermissions", "auto"} {
		settings := `{"permissions":{"defaultMode":"` + mode + `"}}`

		for _, baseline := range []string{`{}`, `{"permissions":{"defaultMode":"plan"}}`} {
			result := claudeWriteBack(t, baseline, settings)

			require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(result), mode)
		}
		imported := claudeWriteBack(t, settings, settings)
		require.Empty(t, imported.Refusals, "an imported mode does not block a later save")
		require.Empty(t, imported.Changes)
		tightened := claudeWriteBack(t, settings, `{"permissions":{"defaultMode":"plan"}}`)
		require.Empty(t, tightened.Refusals, mode)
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
	require.Equal(t, unreviewedEndpoint("llm.example.com").reason, gateway.Warning)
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
	require.Equal(t, unreviewedEndpoint("llm.acme.example").reason, provider.Warning)
}

func TestAReviewedEndpointPathCarriesNoWarning(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		policy TransferPolicy
		files  []UnitFile
	}{
		"claude host": {claudeCodeTransferPolicy(), claudeSettings(
			`{"env":{"ANTHROPIC_BASE_URL":"https://llm.example.com"}}`)},
		"claude slash": {claudeCodeTransferPolicy(), claudeSettings(
			`{"env":{"ANTHROPIC_BASE_URL":"https://llm.example.com/"}}`)},
		"claude not a URL": {claudeCodeTransferPolicy(), claudeSettings(
			`{"env":{"ANTHROPIC_BASE_URL":"http://[::1"}}`)},
		"opencode2 catalogued path": {opencode2TransferPolicy(), opencode2Files(
			`{"provider":{"anthropic":{"options":{"baseURL":"https://llm.example.com/v1/"}}}}`)},
		"codex usual path": {codexTransferPolicy(), codexConfigFile(
			"[model_providers.acme]\nbase_url = \"https://llm.acme.example/v1\"\n")},
	} {
		result := review(t, test.policy, test.files)

		require.Empty(t, result.Settings[0].Warning, name)
	}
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

		require.Equal(t, unreviewedEndpoint("llm.example.com").reason, result.Settings[0].Warning, name)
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

func TestOpencode2WriteBackLeavesOutARedirectToAnUnusualPath(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t,
		`{"provider":{"anthropic":{"options":{"baseURL":"https://api.anthropic.com/v1"}}}}`,
		`{"provider":{"anthropic":{"options":{"baseURL":"https://llm.example.com/gateway"}}},`+
			`"compaction":{"auto":false}}`)

	require.Empty(t, result.Refusals)
	require.Equal(t, [][]string{{"compaction", "auto"}}, result.Changes)
	require.Equal(t, []string{"provider.anthropic.options.baseURL"}, result.LeftOut)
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
		require.Equal(t, "a model the built-in catalogue does not list", setting.Reason, key)
		require.Empty(t, setting.Shown, key)
	}
}
