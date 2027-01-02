package transfer

import (
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

func TestCodexWriteBackNewProviderKeepsItsConsentAndSecretOnRenamedPaths(t *testing.T) {
	t.Parallel()
	const baseline = `model = "gpt-5"`
	const candidate = `model = "gpt-5.6"
model_provider = "corp"

[model_providers.corp]
name = "Corp"
base_url = "https://llm.corp.example/v1"
experimental_bearer_token = "opaque-gateway-value-without-a-shape"
`
	result := codexWriteBack(t, baseline, candidate)
	require.Empty(t, result.Refusals)

	wantConsents := []Consent{
		{
			Kind: ConsentProvider, Provider: "corp", Host: "llm.corp.example", EnvVar: "", Integration: "",
		},
		{
			Kind: ConsentAPIKey, Provider: "corp", Host: "llm.corp.example", EnvVar: "CORP_API_KEY", Integration: "",
		},
	}
	if diff := cmp.Diff(wantConsents, result.ConsentsFor(result.Changes)); diff != "" {
		t.Fatalf("consents of the renamed changes (-want +got):\n%s", diff)
	}
	settings := result.SettingsFor(result.Changes)
	require.Len(t, settings, 1)
	wantSecrets := []HeaderSecret{{
		Path:         []string{"model_providers", "corp", "experimental_bearer_token"},
		Host:         "llm.corp.example",
		HeaderFields: []string{"authorization"},
	}}
	if diff := cmp.Diff(wantSecrets, settings[0].Secrets); diff != "" {
		t.Fatalf("secrets of the renamed changes (-want +got):\n%s", diff)
	}
}

func TestCodexWriteBackSavesAnUnrelatedChangeBesideAnImportedUnknownStore(t *testing.T) {
	t.Parallel()
	const store = "cli_auth_credentials_store = \"somewhere\"\n"
	baseline := "model = \"gpt-5\"\n" + store
	candidate := "model = \"gpt-5.6\"\n" + store

	result := codexWriteBack(t, baseline, candidate)

	require.Empty(t, result.Refusals)
	require.Equal(t, [][]string{{"model"}}, result.Changes)
}

// TestCodexWriteBackWithholdsAProviderChangeBesideAnUnreviewedSettingNamingIt
// pins that the provider a codex change names is resolved from the document
// alone, whether or not a consent can be asked: a model change or a built-in
// switch beside an unreviewed setting that names the provider is withheld, as
// the withholding rule for unreviewed settings requires, and the saved check
// refuses the change the same way.
func TestCodexWriteBackWithholdsAProviderChangeBesideAnUnreviewedSettingNamingIt(t *testing.T) {
	t.Parallel()
	const openaiRouting = "[routing.openai]\nbase_url = \"https://routing.example/v1\"\n"
	const ollamaRouting = "[routing.ollama]\nbase_url = \"https://routing.example/v1\"\n"
	for name, test := range map[string]struct {
		baseline, candidate string
		change              []string
	}{
		"model change": {
			baseline:  "model = \"gpt-5\"\n" + openaiRouting,
			candidate: "model = \"gpt-5.6\"\n" + openaiRouting,
			change:    []string{"model"},
		},
		"built-in switch": {
			baseline:  codexProviderSwitchBaseline + ollamaRouting,
			candidate: codexProviderSwitchCandidate("ollama") + ollamaRouting,
			change:    []string{"model_provider"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := codexWriteBack(t, test.baseline, test.candidate)

			require.Empty(t, result.Refusals)
			require.Empty(t, result.Changes)
			if diff := cmp.Diff([]string{test.change[0]}, result.Dependent); diff != "" {
				t.Fatalf("dependent (-want +got):\n%s", diff)
			}
			require.NotEmpty(t, result.CheckSaved([]byte(test.candidate), [][]string{test.change}))
		})
	}
}

func TestCodexWriteBackRefusesANewLiteralTokenForAnUninterceptedPort(t *testing.T) {
	t.Parallel()
	const baseline = `model = "gpt-5"`
	const candidate = `model = "gpt-5.6"
model_provider = "corp"

[model_providers.corp]
base_url = "https://llm.corp.example:8443/v1"
experimental_bearer_token = "opaque-gateway-value"
`

	result := codexWriteBack(t, baseline, candidate)

	require.Equal(t, []TransferReason{ReasonCredentialEndpointPort}, refusalReasons(result))
	require.Empty(t, result.Changes)
}

func TestCodexWriteBackUndeclaredEnvKeyForAnUninterceptedPortIsMissing(t *testing.T) {
	t.Parallel()
	const candidate = `model = "gpt-5.6"
model_provider = "corp"

[model_providers.corp]
base_url = "https://llm.corp.example:8443/v1"
env_key = "CORP_KEY"
`

	result := codexWriteBack(t, `model = "gpt-5"`, candidate)

	require.Equal(t, []TransferReason{ReasonDependencyMissing}, refusalReasons(result))
	require.Empty(t, result.Changes)
}

func TestCodexWriteBackExemptsAnUnchangedLiteralTokenForAnUninterceptedPort(t *testing.T) {
	t.Parallel()
	const baseline = `model = "gpt-5"

[model_providers.corp]
base_url = "https://llm.corp.example:8443/v1"
experimental_bearer_token = "opaque-gateway-value"
`
	const candidate = `model = "gpt-5.6"

[model_providers.corp]
base_url = "https://llm.corp.example:8443/v1"
experimental_bearer_token = "opaque-gateway-value"
`

	result := codexWriteBack(t, baseline, candidate)

	require.Empty(t, result.Refusals)
	require.Equal(t, [][]string{{"model"}}, result.Changes)
}

func TestCodexWriteBackAsksForANewProviderWithItsKeyAndModelAsOnePart(t *testing.T) {
	t.Parallel()
	const token = "opaque-gateway-value-without-a-shape"
	const baseline = `model = "gpt-5"`
	const candidate = `model = "gpt-5.6"
model_provider = "corp"

[model_providers.corp]
name = "Corp"
base_url = "https://llm.corp.example/v1"
experimental_bearer_token = "` + token + `"
`
	result := codexWriteBack(t, baseline, candidate)

	require.Empty(t, result.Refusals)
	require.ElementsMatch(t, []Consent{
		{
			Kind: ConsentProvider, Provider: "corp", Host: "llm.corp.example", EnvVar: "", Integration: "",
		},
		{
			Kind: ConsentAPIKey, Provider: "corp", Host: "llm.corp.example", EnvVar: "CORP_API_KEY",
			Integration: "",
		},
	}, result.Consents)
	require.ElementsMatch(t, [][]string{
		{"model"},
		{"model_provider"},
		{"model_providers", "corp", "name"},
		{"model_providers", "corp", "base_url"},
		{"model_providers", "corp", "env_key"},
	}, result.Changes)
	require.NotContains(t, result.Changes, []string{"model_providers", "corp", "experimental_bearer_token"})
	settings := result.SettingsFor(result.Changes)
	require.Len(t, settings, 1)
	require.ElementsMatch(t, [][]string{
		{"model_providers", "corp"}, {"model_provider"}, {"model"},
	}, settings[0].Paths)
	require.Contains(t, settings[0].Name, "model_providers.corp")
	require.Contains(t, settings[0].Name, "model_provider")
	require.Contains(t, settings[0].Name, "model")
	saved := codexResultSettings(t, result)
	require.Equal(t, "gpt-5.6", saved["model"])
	require.Equal(t, "corp", saved["model_provider"])
	providers := saved["model_providers"].(map[string]any)["corp"].(map[string]any)
	require.Equal(t, "CORP_API_KEY", providers["env_key"])
	require.NotContains(t, providers, "experimental_bearer_token")
	require.Len(t, result.Credentials, 1)
	require.Equal(t, "CORP_API_KEY", result.Credentials[0].EnvVar)
	require.Equal(t, []string{"llm.corp.example"}, result.Credentials[0].Hosts)
	require.Equal(t, []string{"authorization"}, result.Credentials[0].HeaderFields)

	all := codexWriteBackSelecting(t, baseline, candidate,
		&WriteBackSelection{Parts: []PartSelection{{Paths: settings[0].Paths}}})
	require.Empty(t, all.Refusals)
	require.ElementsMatch(t, result.Changes, all.Changes)
	none := codexWriteBackSelecting(t, baseline, candidate,
		&WriteBackSelection{Parts: []PartSelection{{Paths: [][]string{{"model"}}}}})
	require.Empty(t, none.Refusals)
	require.Empty(t, none.Changes, "the model is saved only with the new provider")
}

// An admitted query_params is part of the provider entry the write-back holds
// fixed: an unchanged one keeps the save clean, one the session changed or
// added refuses at the entry, and a member that is not api-version refuses
// like it does on import.
func TestCodexWriteBackHoldsAProviderQueryParamsAtItsBaseline(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		baseline  string
		candidate string
		reason    TransferReason // empty keeps the entry
		location  []string
	}{
		"kept": {
			baseline:  corpProvider(`query_params = { api-version = "2025-04-01-preview" }`),
			candidate: corpProvider(`query_params = { api-version = "2025-04-01-preview" }`),
		},
		"changed version": {
			baseline:  corpProvider(`query_params = { api-version = "2025-04-01-preview" }`),
			candidate: corpProvider(`query_params = { api-version = "2025-05-01-preview" }`),
			reason:    ReasonWriteBackChanged, location: []string{"model_providers", "corp"},
		},
		"another member": {
			baseline:  corpProvider(`query_params = { api-version = "2025-04-01-preview" }`),
			candidate: corpProvider(`query_params = { api-version = "2025-04-01-preview", format = "json" }`),
			reason:    ReasonValueOutsideDomain, location: []string{"model_providers", "corp", "query_params", "format"},
		},
		"added table": {
			baseline:  corpProvider(),
			candidate: corpProvider(`query_params = { api-version = "2025-04-01-preview" }`),
			reason:    ReasonWriteBackChanged, location: []string{"model_providers", "corp"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := codexWriteBack(t, test.baseline, test.candidate)

			if test.reason != "" {
				require.Equal(t, []TransferReason{test.reason}, refusalReasons(result), name)
				require.Equal(t, test.location, result.Refusals[0].Refusal.Location, name)
				require.Empty(t, result.Changes, name)
				require.Nil(t, result.Effect, name)
				return
			}
			require.Empty(t, result.Refusals, name)
			require.Empty(t, result.Changes, name)
			entry := codexResultSettings(t, result)["model_providers"].(map[string]any)["corp"].(map[string]any)
			require.Equal(t, map[string]any{"api-version": "2025-04-01-preview"}, entry["query_params"], name)
		})
	}
}

func TestCodexWriteBackRefusesChangesToAnExistingProvider(t *testing.T) {
	t.Parallel()
	const baseline = `model = "gpt-5"
model_provider = "corp"

[model_providers.corp]
base_url = "https://llm.corp.example/v1"
`
	for name, candidate := range map[string]string{
		"changed key": `model = "gpt-5"
model_provider = "corp"

[model_providers.corp]
base_url = "https://llm.corp.example/v1"
experimental_bearer_token = "opaque-gateway-value"
`,
		"changed endpoint": `model = "gpt-5"
model_provider = "corp"

[model_providers.corp]
base_url = "https://other.example/v1"
`,
		"added key": `model = "gpt-5"
model_provider = "corp"

[model_providers.corp]
base_url = "https://llm.corp.example/v1"
env_key = "CORP_KEY"
`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := codexWriteBack(t, baseline, candidate)
			if name == "added key" {
				declared := map[string][]string{"CORP_KEY": {"llm.corp.example"}}
				policy, ok := WriteBackPolicyFor("codex")
				require.True(t, ok)
				document, err := configdecode.ParseTransfer(
					configdecode.FormatTOML, []byte(baseline), readback.MaxHashedBytes,
				)
				require.NoError(t, err)
				base, err := FingerprintEffect(policy, document)
				require.NoError(t, err)
				result = WriteBack(WriteBackRequest{
					Policy: policy, Baseline: base, DeclaredEnvVars: declared,
					LiteralPlaceholders: literalPlaceholders(declared),
					Files:               []UnitFile{{Path: codexConfigPath, Content: []byte(candidate)}},
				})
			}
			require.NotEmpty(t, result.Refusals)
			require.Empty(t, result.Changes)
			require.Nil(t, result.Effect)
		})
	}
}

func TestCodexWriteBackRefusesANewProviderWhoseKeySecretIsLimitedToAnotherHeader(t *testing.T) {
	t.Parallel()
	policy, ok := WriteBackPolicyFor("codex")
	require.True(t, ok)
	baseDocument, err := configdecode.ParseTransfer(
		configdecode.FormatTOML, []byte(`model = "gpt-5"`), readback.MaxHashedBytes,
	)
	require.NoError(t, err)
	baseline, err := FingerprintEffect(policy, baseDocument)
	require.NoError(t, err)
	const candidate = `model = "gpt-5.6"
model_provider = "corp"

[model_providers.corp]
base_url = "https://llm.corp.example/v1"
env_key = "CORP_KEY"
`

	result := WriteBack(WriteBackRequest{
		Policy: policy, Baseline: baseline,
		Files: []UnitFile{{Path: codexConfigPath, Content: []byte(candidate)}},
		HeaderScopes: map[string]envsecret.HeaderScope{
			"CORP_KEY": {Hosts: []string{"llm.corp.example"}, Fields: []string{"x-api-key"}},
		},
	})

	require.Equal(t, []TransferReason{ReasonCredentialConflict}, refusalReasons(result))
	require.Contains(t, result.Refusals[0].Refusal.Meaning, "authorization")
}

func TestCodexNewProviderPartLosesNothingWhenOneChangeIsFilteredOut(t *testing.T) {
	t.Parallel()
	const baseline = `model = "gpt-5"`
	const candidate = `model = "gpt-5.6"
model_provider = "corp"

[model_providers.corp]
base_url = "https://llm.corp.example/v1"
experimental_bearer_token = "opaque-gateway-value"
`
	result := codexWriteBack(t, baseline, candidate)
	require.Empty(t, result.Refusals)
	envKey := []string{"model_providers", "corp", "env_key"}
	withoutKey := slices.DeleteFunc(slices.Clone(result.Changes), func(change []string) bool {
		return slices.Equal(change, envKey)
	})

	split := result.WholeParts(withoutKey)

	require.Empty(t, split.Kept)
	require.Equal(t, [][]string{envKey}, split.Missing)
	require.NotEmpty(t, split.Held)
}

func TestCodexWriteBackAddsANewProviderBesideTheStubProvider(t *testing.T) {
	t.Parallel()
	const baseline = `model = "stub"
model_provider = "stub"

[model_providers.stub]
name = "stub"
base_url = "http://host.microsandbox.internal:41234/v1"
wire_api = "responses"

[features]
default_mode_request_user_input = true
`
	const candidate = `model = "claude-opus-5-5"
model_provider = "anthropic"

[model_providers.stub]
name = "stub"
base_url = "http://host.microsandbox.internal:41234/v1"
wire_api = "responses"

[features]
default_mode_request_user_input = true

[model_providers.anthropic]
base_url = "https://api.anthropic.com/v1"
experimental_bearer_token = "` + stubProviderTokenTest + `"
`
	result := codexWriteBack(t, baseline, candidate)

	require.Empty(t, result.Refusals)
	require.NotEmpty(t, result.Changes)
}

const stubProviderTokenTest = "sk-ant-journeysNewProviderNeverReal012345"
