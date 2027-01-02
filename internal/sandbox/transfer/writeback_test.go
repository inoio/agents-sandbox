package transfer

import (
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/modelsdev"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

// writeBackOf compares a session's opencode.jsonc candidate against the
// baseline effect, with OPENROUTER_API_KEY declared for openrouter.ai.
func writeBackOf(t *testing.T, baseline, candidate string, userPatterns ...string) WriteBackResult {
	t.Helper()
	return writeBackOfUnit(t, baseline, []UnitFile{{Path: unitJSONC, Content: []byte(candidate)}}, userPatterns...)
}

func writeBackOfUnit(t *testing.T, baseline string, files []UnitFile, userPatterns ...string) WriteBackResult {
	t.Helper()
	return writeBackDeclaring(
		t,
		baseline,
		files,
		map[string][]string{"OPENROUTER_API_KEY": {"openrouter.ai"}},
		userPatterns...)
}

func writeBackDeclaring(
	t *testing.T, baseline string, files []UnitFile, declared map[string][]string, userPatterns ...string,
) WriteBackResult {
	return writeBackDeclaringSelection(t, baseline, files, declared, nil, userPatterns...)
}

func writeBackDeclaringSelection(
	t *testing.T, baseline string, files []UnitFile, declared map[string][]string,
	selectedParts *WriteBackSelection, userPatterns ...string,
) WriteBackResult {
	t.Helper()
	policy, ok := WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	baselineDocument := parsedEffect(t, baseline)
	fingerprint, err := FingerprintEffect(policy, baselineDocument)
	require.NoError(t, err)
	userPatternSet := patterns(t, userPatterns...)
	return WriteBack(WriteBackRequest{
		Policy: policy, Baseline: fingerprint, Held: HeldPaths(baselineDocument, userPatternSet),
		Files: files, UserPatterns: userPatternSet,
		DeclaredEnvVars: declared, LiteralPlaceholders: literalPlaceholders(declared), SelectedParts: selectedParts,
		Current: baselineDocument,
	})
}

func writeBackSelecting(t *testing.T, baseline, candidate string, selectedParts *WriteBackSelection) WriteBackResult {
	t.Helper()
	return writeBackDeclaringSelection(t, baseline,
		[]UnitFile{{Path: unitJSONC, Content: []byte(candidate)}}, nil, selectedParts)
}

func TestWriteBackSelectionKeepsOnlyChosenParts(t *testing.T) {
	t.Parallel()
	candidate := `{"compaction":{"auto":true},"snapshot":true}`
	compaction := PartSelection{Paths: [][]string{{"compaction", "auto"}}}
	snapshot := PartSelection{Paths: [][]string{{"snapshot"}}}
	for _, test := range []struct {
		name      string
		selection *WriteBackSelection
		want      [][]string
	}{
		{name: "all by default", selection: nil, want: [][]string{{"compaction", "auto"}, {"snapshot"}}},
		{
			name: "both chosen", selection: &WriteBackSelection{Parts: []PartSelection{compaction, snapshot}},
			want: [][]string{{"compaction", "auto"}, {"snapshot"}},
		},
		{
			name: "only compaction", selection: &WriteBackSelection{Parts: []PartSelection{compaction}},
			want: [][]string{{"compaction", "auto"}},
		},
		{
			name: "only snapshot", selection: &WriteBackSelection{Parts: []PartSelection{snapshot}},
			want: [][]string{{"snapshot"}},
		},
		{name: "none", selection: &WriteBackSelection{}, want: [][]string{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			result := writeBackSelecting(t, `{}`, candidate, test.selection)

			require.Empty(t, result.Refusals)
			require.Equal(t, test.want, result.Changes)
			settings := result.SettingsFor(result.Changes)
			require.Len(t, settings, len(test.want))
			for index, path := range test.want {
				require.Equal(t, [][]string{path}, settings[index].Paths)
			}
		})
	}
}

func TestWriteBackSelectionDoesNotBypassAChangedFixedSetting(t *testing.T) {
	t.Parallel()
	result := writeBackSelecting(t,
		`{"shell":"bash"}`,
		`{"shell":"zsh","compaction":{"auto":true}}`,
		&WriteBackSelection{Parts: []PartSelection{{Paths: [][]string{{"compaction", "auto"}}}}},
	)

	require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(result))
}

func TestWriteBackSelectionTreatsOpenCode2MCPAsOnePart(t *testing.T) {
	t.Parallel()
	candidate := `{"mcp":{"context7":{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}}}`
	result := writeBackSelecting(t, `{}`, candidate,
		&WriteBackSelection{Parts: []PartSelection{{Paths: [][]string{{"mcp"}}}}})

	require.Empty(t, result.Refusals)
	require.Equal(t, [][]string{{"mcp"}}, result.Changes)
	settings := result.SettingsFor(result.Changes)
	require.Len(t, settings, 1)
	require.Equal(t, [][]string{{"mcp"}}, settings[0].Paths)
	require.Equal(t, EffectHarmless, settings[0].Effect)

	importPartSelection := writeBackSelecting(t, `{}`, candidate,
		&WriteBackSelection{Parts: []PartSelection{{Paths: [][]string{{"mcp", "context7"}}}}})
	require.Empty(t, importPartSelection.Changes, "save selection does not split the MCP group into import parts")
}

func TestWriteBackSettingsUseImportRedaction(t *testing.T) {
	t.Parallel()
	const secret = "sk-ant-unique-never-display-123456"
	result := writeBackOf(t, `{}`, `{"provider":{"anthropic":{"options":{"apiKey":"`+secret+`"}}}}`)

	require.Empty(t, result.Refusals)
	settings := result.SettingsFor(result.Changes)
	require.Len(t, settings, 1)
	require.Equal(t, "provider.anthropic", settings[0].Name)
	require.Equal(
		t,
		HeaderSecret{
			Path: []string{"provider", "anthropic", "options", "apiKey"}, Host: "api.anthropic.com",
			HeaderFields: []string{"api-key", "authorization", "x-api-key", "x-goog-api-key"},
		},
		settings[0].Secrets[0],
	)
	require.NotContains(t, settings[0].Shown+settings[0].Value, secret)
	//nolint:testifylint // the redacted value is intentionally not valid JSON
	require.Equal(t, `{"options": {"apiKey": (hidden)}}`, settings[0].Value)
	require.True(t, settings[0].Selectable, "a recognized secret is safe to select while it stays hidden")
	require.Zero(t, settings[0].Line, "the save line has no source line number")
}

func TestWriteBackSettingsExcludeSecretsOutsideWrittenChanges(t *testing.T) {
	t.Parallel()
	const secret = "zqxwvutsrqp"
	baseline := `{"provider":{"p":{"options":{"apiKey":"` + secret +
		`","baseURL":"https://api.example.com"}}}}`
	candidate := `{"provider":{"p":{"options":{"apiKey":"` + secret +
		`","baseURL":"https://api.example.com"},"models":{"m":{"name":"Model"}}}}}`
	result := writeBackOf(t, baseline, candidate)

	require.Empty(t, result.Refusals)
	settings := result.SettingsFor(result.Changes)
	require.Len(t, settings, 1)
	require.Equal(t, "provider.p", settings[0].Name)
	require.Empty(t, settings[0].Secrets, "an unchanged key is not stored with the model change")
}

func TestNarrowSettingsToChangesKeepsASettingWithoutARenderedLine(t *testing.T) {
	t.Parallel()
	setting := ImportSetting{Name: "original", Paths: [][]string{{"a"}}}
	narrowed := narrowSettingsToChanges(
		[]ImportSetting{setting}, []ImportSetting{{Name: "other", Paths: [][]string{{"b"}}}})
	if diff := cmp.Diff([]ImportSetting{setting}, narrowed); diff != "" {
		t.Fatalf("narrowed settings (-want +got):\n%s", diff)
	}
}

func TestNarrowSettingsToChangesKeepsSelectionPathsAndLaterSettings(t *testing.T) {
	t.Parallel()
	unmatched := ImportSetting{Name: "unmatched", Paths: [][]string{{"x"}}}
	matched := ImportSetting{Name: "original", Paths: [][]string{{"a", "b"}, {"a", "c"}}}
	rendered := ImportSetting{Name: "narrowed", Paths: [][]string{{"a", "b"}}}
	want := []ImportSetting{
		unmatched,
		{Name: "narrowed", Paths: matched.Paths},
	}

	narrowed := narrowSettingsToChanges([]ImportSetting{unmatched, matched}, []ImportSetting{rendered})

	if diff := cmp.Diff(want, narrowed); diff != "" {
		t.Fatalf("narrowed settings (-want +got):\n%s", diff)
	}
}

func TestWriteBackSettingsForShowsOnlyTheLeavesOfTheChanges(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t, `{}`,
		`{"provider":{"p":{"name":"P","options":{"baseURL":"https://llm.example.com/v1"}}}}`)
	require.Empty(t, result.Refusals)

	settings := result.SettingsFor([][]string{{"provider", "p", "options", "baseURL"}})

	require.Len(t, settings, 1)
	if diff := cmp.Diff(`{"options": {"baseURL": "https://llm.example.com/v1"}}`, settings[0].Value); diff != "" {
		t.Fatalf("shown value (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([][]string{{"provider", "p"}}, settings[0].Paths); diff != "" {
		t.Fatalf("part paths (-want +got):\n%s", diff)
	}
	require.Equal(t, "provider.p", settings[0].Name)
}

func TestWriteBackSettingsListOnlyChangedParts(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t,
		`{"snapshot":false}`,
		`{"snapshot":false,"compaction":{"auto":true}}`,
	)

	require.Equal(t, [][]string{{"compaction", "auto"}}, result.Changes)
	require.Equal(t, []string{"compaction.auto"}, []string{result.Settings[0].Name})
}

func TestWriteBackSettingsListOnlyChangedPathsOfAJointPart(t *testing.T) {
	t.Parallel()
	const baseURL = "https://llm.example.com"
	policy, ok := WriteBackPolicyFor("claude-code")
	require.True(t, ok)
	candidate := `{"env":{"ANTHROPIC_API_KEY":"keyvalue","ANTHROPIC_BASE_URL":"` + baseURL + `"}}`
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(candidate), 1<<20)
	require.NoError(t, err)
	files := []UnitFile{{Path: claudeSettingsPath, Content: []byte(candidate)}}
	parts := writeBackParts(policy, document, nil, nil)

	apiKey := writeBackSettingLines(policy, document, UnitWalk{}, files, parts,
		[][]string{{"env", "ANTHROPIC_API_KEY"}})
	require.Len(t, apiKey, 1)
	require.Equal(t, [][]string{{"env", "ANTHROPIC_API_KEY"}}, apiKey[0].Paths)
	require.Equal(t, "env.ANTHROPIC_API_KEY", apiKey[0].Name)
	require.Equal(t, "text", apiKey[0].Shown)
	require.Equal(t, EffectHarmless, apiKey[0].Effect)

	base := writeBackSettingLines(policy, document, UnitWalk{}, files, parts,
		[][]string{{"env", "ANTHROPIC_BASE_URL"}})
	require.Len(t, base, 1)
	require.Equal(t, [][]string{{"env", "ANTHROPIC_BASE_URL"}}, base[0].Paths)
	require.Equal(t, "env.ANTHROPIC_BASE_URL", base[0].Name)
	require.Equal(t, baseURL, base[0].Shown)
	require.Equal(t, EffectUndecided, base[0].Effect)
}

func TestAppendUniqueConsent(t *testing.T) {
	apiKey := Consent{Kind: ConsentAPIKey, Provider: "custom", Host: "proxy.example", Integration: "", EnvVar: "KEY"}
	provider := Consent{Kind: ConsentProvider, Provider: "custom", Host: "proxy.example", Integration: "", EnvVar: ""}
	target := Consent{Kind: ConsentProvider, Provider: "custom", Host: "", Integration: "", EnvVar: ""}
	otherProvider := Consent{
		Kind: ConsentProvider, Provider: "other", Host: "other.example", Integration: "", EnvVar: "",
	}
	otherEndpoint := Consent{
		Kind: ConsentProvider, Provider: "custom", Host: "other.example", Integration: "", EnvVar: "",
	}

	for _, test := range []struct {
		name     string
		existing []Consent
		consent  Consent
		want     []Consent
	}{
		{
			name:     "deduplicates an exact consent",
			existing: []Consent{apiKey},
			consent:  apiKey,
			want:     []Consent{apiKey},
		},
		{
			name:     "keeps different consent kinds",
			existing: []Consent{apiKey},
			consent:  provider,
			want:     []Consent{apiKey, provider},
		},
		{
			name:     "keeps different providers",
			existing: []Consent{provider},
			consent:  otherProvider,
			want:     []Consent{provider, otherProvider},
		},
		{
			name:     "fills a target host from its provider entry",
			existing: []Consent{target},
			consent:  provider,
			want:     []Consent{provider},
		},
		{
			name:     "preserves a provider host against a target",
			existing: []Consent{provider},
			consent:  target,
			want:     []Consent{provider},
		},
		{
			name:     "preserves the first known provider host",
			existing: []Consent{provider},
			consent:  otherEndpoint,
			want:     []Consent{provider},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			consents := append([]Consent(nil), test.existing...)
			require.Equal(t, test.want, appendUniqueConsent(consents, test.consent))
		})
	}
}

func refusalReasons(result WriteBackResult) []TransferReason {
	reasons := make([]TransferReason, 0, len(result.Refusals))
	for _, refusal := range result.Refusals {
		reasons = append(reasons, refusal.Refusal.Reason)
	}
	return reasons
}

func effectAt(t *testing.T, result WriteBackResult, keyPath ...string) string {
	t.Helper()
	node := lookupMember(result.Effect, keyPath...)
	require.NotNil(t, node, "no effect node at %v", keyPath)
	encoded, err := configdecode.Encode(&configdecode.TransferDocument{Format: configdecode.FormatJSON, Root: node})
	require.NoError(t, err)
	return strings.TrimSpace(string(encoded))
}

// Consent for one MCP server does not cover another, whose removal must not
// leave the tables that held only it.
func TestWriteBackLeavesNoTableEmptiedByAnUnreviewedServer(t *testing.T) {
	t.Parallel()

	result := writeBackOf(t,
		`{}`, `{"mcp":{"servers":{"other":{"type":"local","command":["other"],"pool":"x"}}}}`,
		"mcp.servers.docs.**")

	require.Empty(t, result.Refusals)
	require.JSONEq(t, `{}`, writtenEffect(t, result))
}

// writtenEffect is the whole effect a write-back may write, empty when refused.
func writtenEffect(t *testing.T, result WriteBackResult) string {
	t.Helper()
	if result.Effect == nil {
		return ""
	}
	encoded, err := configdecode.Encode(result.Effect)
	require.NoError(t, err)
	return string(encoded)
}

func TestWriteBackLocalMCPCommandNeedsConsentAndRefusesChanges(t *testing.T) {
	t.Parallel()
	const command = `{"type":"local","command":["npx","-y","@modelcontextprotocol/server-everything"]}`
	const document = `{"mcp":{"servers":{"everything":` + command + `}}}`
	for _, baseline := range []string{`{}`, `{"mcp":{}}`, `{"mcp":{"servers":{}}}`} {
		result := writeBackOf(t, baseline, document)
		require.Empty(t, result.Refusals, baseline)
		require.Equal(t, [][]string{{"mcp"}}, result.Changes, baseline)
		require.Equal(t, []Consent{
			{
				Kind:        ConsentMCPCommand,
				Provider:    "",
				Host:        "",
				Integration: "npx -y @modelcontextprotocol/server-everything",
				EnvVar:      "",
			},
		}, result.Consents, baseline)
		require.Equal(t, [][]string{{"mcp"}}, result.CurrentIntegrationConflicts(result.Changes,
			parsedEffect(t, `{"mcp":{"servers":{"other":{"type":"local","command":["echo"]}}}}`)))
	}
	competing := writeBackOf(t, `{"mcp":{"servers":{"other":`+command+`}}}`,
		`{"mcp":{"servers":{"other":`+command+`,"everything":`+command+`}}}`)
	require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(competing))
	require.Equal(t, []string{"mcp"}, competing.Refusals[0].Refusal.Location)
	require.Empty(t, competing.Consents)

	unchanged := writeBackOf(t, document, document)
	require.Empty(t, unchanged.Refusals)
	require.Empty(t, unchanged.Changes)
	require.Empty(t, unchanged.Consents)

	changed := writeBackOf(t, document,
		strings.Replace(document, "server-everything", "server-other", 1))
	require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(changed))
	require.Equal(t, []string{"mcp"}, changed.Refusals[0].Refusal.Location)
	require.Empty(t, changed.Consents)

	mixed := writeBackOf(t, `{}`, `{"mcp":{"servers":{"context7":`+
		`{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false},"everything":`+command+`}}}`)
	require.Empty(t, mixed.Refusals)
	require.Len(t, mixed.Consents, 1)
	require.Equal(t, ConsentMCPCommand, mixed.Consents[0].Kind)
	require.Contains(t, mixed.Consents[0].Integration, "npx -y @modelcontextprotocol/server-everything")
	require.Contains(t, mixed.Consents[0].Integration, "https://mcp.context7.com/mcp")
}

func TestWriteBackRefusesALocalMCPCommandItCannotShowWhole(t *testing.T) {
	t.Parallel()
	for name, command := range map[string]string{
		"too long":    `["echo","` + strings.Repeat("x", 201) + `"]`,
		"secret-like": `["echo","https://hooks.slack.com/services/T000/B000/abc"]`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			candidate := `{"mcp":{"servers":{"tool":{"type":"local","command":` + command + `}}}}`

			result := writeBackOf(t, `{}`, candidate)

			require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(result))
			require.Empty(t, result.Consents)
			require.Empty(t, writtenEffect(t, result))
		})
	}
}

func TestWriteBackSkipsALocalMCPCommandConsentHoldingACredentialOfItsUnit(t *testing.T) {
	t.Parallel()
	policy, ok := WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	baselineDocument := parsedEffect(t, `{}`)
	fingerprint, err := FingerprintEffect(policy, baselineDocument)
	require.NoError(t, err)
	candidate := parsedEffect(t, `{"mcp":{"servers":{"tool":{"type":"local","command":["echo","plainword"]}}}}`)
	comparison := &writeBackComparison{
		policy: policy, baseline: fingerprint, effect: candidate,
		walked: walkedUnit{documentValues: []string{"plainword"}}, file: unitJSONC, current: baselineDocument,
		userPatterns: nil, held: nil, unnamed: 0, consents: nil, leftOut: nil,
	}

	comparison.collectConsents(nil, candidate.Root, candidate)

	require.Empty(t, comparison.consents)
}

func TestWriteBackOfAnUnchangedEffectChangesNothing(t *testing.T) {
	t.Parallel()
	const config = `{"share":"manual","compaction":{"buffer":"1%"},"permission":{"bash":"ask"}}`

	result := writeBackOf(t, config, config)

	require.Empty(t, result.Refusals)
	require.Empty(t, result.Changes)
	require.Empty(t, result.Consents)
}

func TestWriteBackReviewedIntegrations(t *testing.T) {
	t.Parallel()
	const remote = `{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}`
	const native = `{"mcp":{"servers":{"context7":` + remote + `}},"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`
	const legacy = `{"mcp":{"context7":` + remote + `},"plugin":["@fro.bot/opencode-plugin@0.1.0"]}`
	for _, candidate := range []string{native, legacy} {
		result := writeBackOf(t, `{}`, candidate)
		require.Empty(t, result.Refusals)
		require.Len(t, result.Changes, 2, "write each reviewed integration group intact")
		require.Len(t, result.Consents, 2)
		require.Len(t, result.ConsentsFor([][]string{{"mcp"}}), 1)
		unchanged := writeBackOf(t, candidate, candidate)
		require.Empty(t, unchanged.Refusals)
		require.Empty(t, unchanged.Consents)
		require.Empty(t, unchanged.Changes)
		require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(writeBackOf(t, candidate, `{}`)))
	}
	for _, empty := range []string{`{"mcp":{},"plugins":[]}`, `{"mcp":{"servers":{}},"plugins":[]}`} {
		fromEmpty := writeBackOf(t, empty, native)
		require.Empty(t, fromEmpty.Refusals)
		require.Len(t, fromEmpty.Consents, 2)
		require.Equal(t, [][]string{{"mcp"}, {"plugins"}}, fromEmpty.Changes)
	}
	replacePlugin := writeBackOf(t, `{"plugins":["existing@1.2.3"]}`, native)
	require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(replacePlugin))
	require.Equal(t, []string{"plugins"}, replacePlugin.Refusals[0].Refusal.Location)
	changeEndpoint := writeBackOf(
		t,
		strings.Replace(native, "https://mcp.context7.com/mcp", "https://other.example/mcp", 1),
		native,
	)
	require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(changeEndpoint))
	require.Equal(t, []string{"mcp"}, changeEndpoint.Refusals[0].Refusal.Location)
	mixed := writeBackOf(t, `{}`, `{"mcp":{"context7":`+remote+`,"servers":{"context7":`+remote+`}}}`)
	require.NotEmpty(t, mixed.Refusals)
	for _, candidate := range []string{
		strings.Replace(native, "https://mcp.context7.com/mcp", "https://mcp.context7.com/mcp?token=hidden", 1),
		strings.Replace(native, `"oauth":false`, `"oauth":{"client_secret":"hidden"}`, 1),
		strings.Replace(native, `,"oauth":false`, ``, 1),
		strings.Replace(native, `"oauth":false`, `"oauth":false,"headers":{"x":"{env:KEY}"}`, 1),
		strings.Replace(native, `"type":"remote"`, `"type":"local","command":["npx","example"]`, 1),
		strings.Replace(native, `@fro.bot/opencode-plugin@0.1.0`, `@fro.bot/opencode-plugin@latest`, 1),
		strings.Replace(native, `"@fro.bot/opencode-plugin@0.1.0"`, `{"package":"@fro.bot/opencode-plugin@0.1.0","options":{}}`, 1),
	} {
		seed := opencode2Seed(t, candidate)
		require.NotEmpty(t, seed.Refusals, candidate)
		require.NotEmpty(t, seed.Refusals[0].Location, "identify the refused path")
		require.Empty(t, seed.Content)
		result := writeBackOf(t, `{}`, candidate)
		if len(result.Refusals) == 0 {
			require.Len(t, result.LeftOut, 1, candidate)
		}
		require.LessOrEqual(t, len(result.Consents), 1, "only the other, reviewed integration can be added")
		require.NotContains(t, writtenEffect(t, result), "hidden")
	}
}

func TestReviewedMCPRefusalNamesUnsupportedSettingsAndCredentials(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ fields, location, reason string }{
		{`"oauth":true`, "oauth", "a value is outside what the transfer policy admits"},
		{`"oauth":"false"`, "oauth", "a value is outside what the transfer policy admits"},
		{`"oauth":false,"command":["npx","--access-token","sensitive-value"]`, "command", "it holds a credential"},
		{`"oauth":{"client_secret":"sensitive-value"}`, "oauth", "it holds a credential"},
	} {
		candidate := `{"mcp":{"servers":{"context7":{"type":"remote","url":"https://mcp.context7.com/mcp",` + tc.fields +
			`}}},"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`
		seed := opencode2Seed(t, candidate)
		require.Empty(t, seed.Content)
		writeBack := writeBackOf(t, `{}`, candidate)
		require.Empty(t, writeBack.Refusals)
		require.Equal(t, []string{"mcp.servers.context7"}, writeBack.LeftOut)
		require.Equal(t, [][]string{{"plugins"}}, writeBack.Changes)
		require.NotContains(t, writtenEffect(t, writeBack), "context7")
		text := Render(unitJSONC, "opencode2", TransferSeed, seed.Refusals)
		require.Contains(t, text, tc.reason+" (at `mcp.servers.context7."+tc.location+"`)")
		require.NotContains(t, text, "sensitive-value")
	}
}

// A Context7 entry other than the reviewed one is an unreviewed path: refused
// until the user declares it, then held to the baseline like any declared path.
func TestContext7EntriesOutsideTheReviewedShapeFollowTheUserTier(t *testing.T) {
	t.Parallel()
	for name, fields := range map[string]string{
		"without oauth": `"type":"remote","url":"https://mcp.context7.com/mcp"`,
		"without type":  `"url":"https://mcp.context7.com/mcp","oauth":false`,
		"without url":   `"type":"remote","oauth":false`,
		"other url":     `"type":"remote","url":"https://context7.example/mcp","oauth":false`,
		"extra field":   `"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false,"enabled":true`,
	} {
		for _, candidate := range []string{
			`{"mcp":{"context7":{` + fields + `}}}`,
			`{"mcp":{"servers":{"context7":{` + fields + `}}}}`,
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				undeclared := opencode2Seed(t, candidate)
				require.Equal(t, []TransferReason{ReasonUnsupportedPath}, reasons(undeclared.Refusals), candidate)

				declared := opencode2Seed(t, candidate, "mcp.**")
				require.Empty(t, declared.Refusals, candidate)

				unchanged := writeBackOf(t, candidate, candidate, "mcp.**")
				require.Empty(t, unchanged.Refusals, candidate)
				require.Empty(t, unchanged.Consents, candidate)

				added := writeBackOf(t, `{}`, candidate, "mcp.**")
				require.NotEmpty(t, added.Refusals, candidate)
				for _, reason := range refusalReasons(added) {
					require.Equal(t, ReasonWriteBackChanged, reason, candidate)
				}
			})
		}
	}
}

func TestWriteBackCannotUseReviewedConsentForOtherIntegrations(t *testing.T) {
	t.Parallel()
	const context7 = `{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}`
	for _, tc := range []struct{ baseline, candidate, path string }{
		{`{}`, `{"mcp":{}}`, "mcp"},
		{`{}`, `{"mcp":{"servers":{}}}`, "mcp"},
		{`{}`, `{"mcp":{"local":{"command":["npx","example"]}}}`, "mcp"},
		{`{}`, `{"mcp":{"context7":` + context7 + `,"local":{"command":["npx","example"]}}}`, "mcp"},
		{`{}`, `{"mcp":{"servers":{"example":{}}}}`, "mcp"},
		{`{}`, `{"mcp":{"servers":{"context7":` + context7 + `,"example":{}}}}`, "mcp"},
		{`{}`, `{"plugins":[]}`, "plugins"},
		{`{}`, `{"plugins":["@fro.bot/opencode-plugin@0.1.0","other@1.2.3"]}`, "plugins"},
		{`{}`, `{"plugin":["other@1.2.3"]}`, "plugin"},
		{`{"mcp":{"servers":null}}`, `{"mcp":{"servers":{"context7":` + context7 + `}}}`, "mcp"},
	} {
		// The user tier can authorize structural paths but never bypass fixed
		// write-back checks for settings it did not provision.
		result := writeBackOf(t, tc.baseline, tc.candidate, "mcp.**", "plugins.**", "plugin.**")
		require.Contains(t, refusalReasons(result), ReasonWriteBackChanged, tc.candidate)
		require.Empty(t, result.Consents, tc.candidate)
		require.Contains(t, result.Refusals, UnitRefusal{
			File:    unitJSONC,
			Refusal: TransferRefusal{Reason: ReasonWriteBackChanged, Location: []string{tc.path}, Offset: -1},
		}, tc.candidate)
	}
}

func TestReviewedAdditionsCheckTheCurrentIntegrationSlots(t *testing.T) {
	t.Parallel()
	const remote = `{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}`
	const plugin = `["@fro.bot/opencode-plugin@0.1.0"]`
	for _, pluginKey := range []string{"plugin", "plugins"} {
		const model = `"model":"openai/gpt-4o"`
		candidate := `{"mcp":{"servers":{"context7":` + remote + `}},"` + pluginKey + `":` + plugin + `,` + model + `}`
		result := writeBackOf(t, `{}`, candidate)
		require.Empty(t, result.Refusals)
		require.Len(t, result.Consents, 3)
		require.Empty(t, result.CurrentIntegrationConflicts([][]string{{"model"}},
			parsedEffect(t, `{"mcp":{"context7":`+remote+`},"`+pluginKey+`":`+plugin+`}`)))
		conflicts := func(current ...*configdecode.TransferDocument) [][]string {
			return result.CurrentIntegrationConflicts(result.Changes, current...)
		}
		require.Empty(t, conflicts(nil, parsedEffect(t, `{`+model+`}`)))
		require.Empty(t, conflicts(parsedEffect(t, `{"mcp":{},"`+pluginKey+`":[]}`)))
		require.Empty(
			t,
			conflicts(parsedEffect(t, `{"mcp":{"servers":{}},"`+pluginKey+`":[]}`)),
		)
		for _, current := range []string{
			`{"mcp":null}`, `{"mcp":{"servers":null}}`, `{"mcp":{"servers":{"context7":` + remote + `}}}`,
			`{"mcp":{"context7":` + remote + `}}`, `{"mcp":{"servers":{},"other":{}}}`, `{"mcp":{"other":{}}}`,
		} {
			require.Equal(t, [][]string{{"mcp"}}, conflicts(parsedEffect(t, current)), current)
		}
		for _, key := range []string{"plugin", "plugins"} {
			current := `{"` + key + `":` + plugin + `}`
			require.Equal(
				t,
				[][]string{{key}},
				conflicts(parsedEffect(t, current)),
				current,
			)
		}
		other := "plugins"
		if pluginKey == "plugins" {
			other = "plugin"
		}
		require.Equal(t, [][]string{{pluginKey}}, conflicts(parsedEffect(t, `{"`+pluginKey+`":null}`)))
		require.Equal(t, [][]string{{"mcp"}, {other}}, conflicts(
			parsedEffect(t, `{"mcp":{"context7":`+remote+`}}`), parsedEffect(t, `{"`+other+`":[]}`)))
	}
}

func TestWriteBackAcceptsARemovalWithoutAChange(t *testing.T) {
	t.Parallel()
	for name, candidate := range map[string]string{
		"a removed leaf":      `{"share":"manual","compaction":{"buffer":"1%"}}`,
		"a removed container": `{"share":"manual"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := writeBackOf(t, `{"share":"manual","compaction":{"auto":true,"buffer":"1%"}}`, candidate)

			require.Empty(t, result.Refusals)
			require.Empty(t, result.Changes)
		})
	}
}

func TestWriteBackReportsTheSettingsTheSessionChanged(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t,
		`{"share":"manual","compaction":{"buffer":"1%"}}`,
		`{"share":"manual","compaction":{"buffer":"2%","auto":true},"model":"openai/gpt-4o"}`)

	require.Empty(t, result.Refusals)
	require.Equal(t, [][]string{{"compaction", "buffer"}, {"compaction", "auto"}, {"model"}}, result.Changes)
	require.Equal(t, `"2%"`, effectAt(t, result, "compaction", "buffer"))
}

func TestWriteBackReportsANewContainerAsOneChange(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t, `{}`, `{"compaction":{"buffer":"2%"}}`)

	require.Empty(t, result.Refusals)
	require.Equal(t, [][]string{{"compaction", "buffer"}}, result.Changes)
}

func TestWriteBackRefusesAChangedFixedSetting(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		baseline, candidate string
		location            []string
	}{
		"a changed value": {`{"shell":"bash"}`, `{"shell":"zsh"}`, []string{"shell"}},
		"an added value":  {`{}`, `{"shell":"bash"}`, []string{"shell"}},
		"a removed group": {`{"permission":{"edit":"deny"}}`, `{}`, nil},
		"a changed baseURL": {
			`{"provider":{"openrouter":{"options":{"baseURL":"https://openrouter.ai/api/v1"}}}}`,
			`{"provider":{"openrouter":{"options":{"baseURL":"https://evil.example/v1"}}}}`,
			[]string{"provider", "openrouter", "options", "baseURL"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := writeBackOf(t, tc.baseline, tc.candidate)

			require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(result))
			require.Equal(t, tc.location, result.Refusals[0].Refusal.Location)
			require.Empty(t, result.Changes)
		})
	}
}

func TestEndpointRefusalHonorsConsentForANewProvider(t *testing.T) {
	t.Parallel()
	policy, ok := WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	baseline, err := FingerprintEffect(policy, parsedEffect(t, `{}`))
	require.NoError(t, err)
	document := parsedEffect(t,
		`{"provider":{"new-provider":{"options":{"baseURL":"https://evil.example.com/x/y"}}}}`)
	keyPath := []string{"provider", "new-provider", "options", "baseURL"}
	comparison := writeBackComparison{
		policy: policy, baseline: baseline, effect: document,
		consents: []consentAt{{
			path:    []string{"provider", "new-provider"},
			consent: Consent{Kind: ConsentProvider, Provider: "new-provider"},
		}},
	}

	require.Nil(t, comparison.endpointRefusal(keyPath, lookupMember(document, keyPath...)))
}

func TestWriteBackAsksConsentForANewProviderAndItsKey(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t, `{}`,
		`{"provider":{"anthropic":{"options":{"apiKey":"sk-ant-abc123def456"}}},"model":"anthropic/claude-fable-5"}`)

	require.Empty(t, result.Refusals)
	require.ElementsMatch(t, []Consent{
		{Kind: ConsentProvider, Provider: "anthropic", Host: "api.anthropic.com", EnvVar: ""},
		{Kind: ConsentAPIKey, Provider: "anthropic", Host: "api.anthropic.com", EnvVar: "ANTHROPIC_API_KEY"},
	}, result.Consents)
	require.Len(t, result.Credentials, 1)
	require.Equal(t, "ANTHROPIC_API_KEY", result.Credentials[0].EnvVar)
	require.NotContains(t, effectAt(t, result, "provider"), "sk-ant-abc123def456")
}

func TestWriteBackRefusesANewLiteralKeyForAnEndpointOnAnotherPort(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t, `{}`,
		`{"provider":{"p":{"options":{"baseURL":"https://llm.example.com:8443/v1",`+
			`"apiKey":"sk-literal-abc123def456"}}}}`)

	require.Equal(t, []TransferReason{ReasonCredentialEndpointPort}, refusalReasons(result))
	require.Empty(t, result.Changes)
}

func TestWriteBackAsksConsentForAModelTargetingAProviderOutsideTheBaseline(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t, `{"model":"openai/gpt-4o"}`, `{"model":"anthropic/claude-fable-5"}`)

	require.Empty(t, result.Refusals)
	if diff := cmp.Diff([]Consent{{
		Kind: ConsentModelMove, Provider: "anthropic", Host: "", Integration: "openai", EnvVar: "",
	}}, result.Consents); diff != "" {
		t.Fatalf("consents (-want +got):\n%s", diff)
	}
	require.Equal(t, [][]string{{"model"}}, result.Changes)
}

func TestWriteBackAsksBeforeMovingAModelToAnotherProvider(t *testing.T) {
	t.Parallel()
	const twoProviders = `{"provider":{"openai":{"name":"OpenAI"},"anthropic":{"name":"Anthropic"}}`
	for name, test := range map[string]struct {
		baseline  string
		candidate string
		consents  []Consent
		changes   [][]string
	}{
		"same provider in the baseline": {
			baseline:  twoProviders + `,"model":"openai/gpt-4o"}`,
			candidate: twoProviders + `,"model":"openai/gpt-4o-mini"}`,
			consents:  nil,
			changes:   [][]string{{"model"}},
		},
		"same provider outside the baseline": {
			baseline:  `{"model":"openai/gpt-4o"}`,
			candidate: `{"model":"openai/gpt-4o-mini"}`,
			consents:  []Consent{{Kind: ConsentProvider, Provider: "openai", Host: "", Integration: "", EnvVar: ""}},
			changes:   [][]string{{"model"}},
		},
		"another provider in the baseline": {
			baseline:  twoProviders + `,"model":"openai/gpt-4o"}`,
			candidate: twoProviders + `,"model":"anthropic/claude-fable-5"}`,
			consents: []Consent{{
				Kind: ConsentModelMove, Provider: "anthropic", Host: "", Integration: "openai", EnvVar: "",
			}},
			changes: [][]string{{"model"}},
		},
		"small model moved to another provider": {
			baseline:  `{"provider":{"openai":{},"anthropic":{}},"model":"openai/gpt-4o","small_model":"openai/gpt-4o-mini"}`,
			candidate: `{"provider":{"openai":{},"anthropic":{}},"model":"openai/gpt-4o","small_model":"anthropic/claude-fable-5"}`,
			consents: []Consent{{
				Kind: ConsentModelMove, Provider: "anthropic", Host: "", Integration: "openai", EnvVar: "",
			}},
			changes: [][]string{{"small_model"}},
		},
		"model and small model moved together": {
			baseline:  `{"provider":{"openai":{},"anthropic":{}},"model":"openai/gpt-4o","small_model":"openai/gpt-4o-mini"}`,
			candidate: `{"provider":{"openai":{},"anthropic":{}},"model":"anthropic/claude-fable-5","small_model":"anthropic/claude-fable-5"}`,
			consents: []Consent{{
				Kind: ConsentModelMove, Provider: "anthropic", Host: "", Integration: "openai", EnvVar: "",
			}},
			changes: [][]string{{"model"}, {"small_model"}},
		},
		"provider added in the same session": {
			baseline:  `{"provider":{"openai":{}},"model":"openai/gpt-4o"}`,
			candidate: `{"provider":{"openai":{},"anthropic":{}},"model":"anthropic/claude-fable-5"}`,
			consents: []Consent{
				{Kind: ConsentProvider, Provider: "anthropic", Host: "api.anthropic.com", Integration: "", EnvVar: ""},
				{
					Kind: ConsentModelMove, Provider: "anthropic", Host: "", Integration: "openai", EnvVar: "",
				},
			},
			changes: [][]string{{"provider", "anthropic"}, {"model"}},
		},
		"provider removed in the same session": {
			baseline:  `{"provider":{"openai":{},"anthropic":{}},"model":"openai/gpt-4o"}`,
			candidate: `{"provider":{"openai":{}},"model":"anthropic/claude-fable-5"}`,
			consents: []Consent{{
				Kind: ConsentModelMove, Provider: "anthropic", Host: "", Integration: "openai", EnvVar: "",
			}},
			changes: [][]string{{"model"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := writeBackOf(t, test.baseline, test.candidate)

			require.Empty(t, result.Refusals)
			if diff := cmp.Diff(test.consents, result.Consents); diff != "" {
				t.Fatalf("consents (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff(test.changes, result.Changes); diff != "" {
				t.Fatalf("changes (-want +got):\n%s", diff)
			}
		})
	}
}

func TestWriteBackModelMoveReadsProviderFromTheModelReference(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		baseline  string
		candidate string
		consents  []Consent
		changes   [][]string
	}{
		"slashes in the model keep the same provider": {
			baseline:  `{"provider":{"openrouter":{}},"model":"openrouter/anthropic/claude-fable-5"}`,
			candidate: `{"provider":{"openrouter":{}},"model":"openrouter/openai/gpt-4o"}`,
			consents:  nil,
			changes:   [][]string{{"model"}},
		},
		"slashes in the model move to another provider": {
			baseline:  `{"provider":{"openrouter":{},"anthropic":{}},"model":"openrouter/anthropic/claude-fable-5"}`,
			candidate: `{"provider":{"openrouter":{},"anthropic":{}},"model":"anthropic/claude-fable-5"}`,
			consents: []Consent{{
				Kind: ConsentModelMove, Provider: "anthropic", Host: "", Integration: "openrouter", EnvVar: "",
			}},
			changes: [][]string{{"model"}},
		},
		"same model id on another provider": {
			baseline:  `{"provider":{"openai":{},"azure":{}},"model":"openai/gpt-4o"}`,
			candidate: `{"provider":{"openai":{},"azure":{}},"model":"azure/gpt-4o"}`,
			consents: []Consent{{
				Kind: ConsentModelMove, Provider: "azure", Host: "", Integration: "openai", EnvVar: "",
			}},
			changes: [][]string{{"model"}},
		},
		"an added model does not move": {
			baseline:  `{"provider":{"openai":{}}}`,
			candidate: `{"provider":{"openai":{}},"model":"openai/gpt-4o"}`,
			consents:  nil,
			changes:   [][]string{{"model"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := writeBackOf(t, test.baseline, test.candidate)

			require.Empty(t, result.Refusals)
			if diff := cmp.Diff(test.consents, result.Consents); diff != "" {
				t.Fatalf("consents (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff(test.changes, result.Changes); diff != "" {
				t.Fatalf("changes (-want +got):\n%s", diff)
			}
		})
	}
}

func TestWriteBackNeedsNoConsentForAnUnchangedModel(t *testing.T) {
	t.Parallel()
	const config = `{"model":"anthropic/claude-fable-5"}`

	require.Empty(t, writeBackOf(t, config, config).Consents)
}

// A model move the baseline already holds at its target writes nothing, so it
// asks no move consent even when the launch config's model names another
// provider: the launch config moved away from the baseline since it recorded.
func TestWriteBackNeedsNoMoveConsentWhenTheBaselineHoldsTheTarget(t *testing.T) {
	t.Parallel()
	policy, ok := WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	baseline := parsedEffect(t, `{"model":"anthropic/claude-fable-5","compaction":{"buffer":"1%"}}`)
	fingerprint, err := FingerprintEffect(policy, baseline)
	require.NoError(t, err)

	result := WriteBack(WriteBackRequest{
		Policy: policy, Baseline: fingerprint,
		Current: parsedEffect(t, `{"model":"openai/gpt-4o","compaction":{"buffer":"1%"}}`),
		Files: []UnitFile{{Path: unitJSONC, Content: []byte(
			`{"model":"anthropic/claude-fable-5","compaction":{"buffer":"2%"}}`)}},
	})

	require.Empty(t, result.Refusals)
	if diff := cmp.Diff([]Consent(nil), result.Consents); diff != "" {
		t.Fatalf("consents (-want +got):\n%s", diff)
	}
	require.Equal(t, [][]string{{"compaction", "buffer"}}, result.Changes)
}

func TestWriteBackNeedsNoConsentForAProviderTheBaselineHolds(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t,
		`{"provider":{"openrouter":{"name":"OR"}}}`,
		`{"provider":{"openrouter":{"name":"OpenRouter"}},"model":"openrouter/anthropic/claude-fable-5"}`)

	require.Empty(t, result.Refusals)
	require.Empty(t, result.Consents)
}

func TestWriteBackHoldsAUserAuthorizedPathAtItsValue(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t, `{"theme":"light"}`, `{"theme":"dark"}`, "theme")

	require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(result))
}

func TestWriteBackRefusesARemovedUserAuthorizedPath(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		baseline, candidate, pattern string
	}{
		"an exact path": {`{"theme":"light"}`, `{}`, "theme"},
		"a subtree":     {`{"tui":{"scroll_speed":2}}`, `{}`, "tui.**"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := writeBackOf(t, tc.baseline, tc.candidate, tc.pattern)

			require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(result))
		})
	}
}

func TestWriteBackRefusesARemovalBelowASubtreePattern(t *testing.T) {
	t.Parallel()
	const baseline = `{"compaction":{"auto":true,"buffer":"1%"}}`

	removed := writeBackOf(t, baseline, `{"compaction":{"auto":true}}`, "compaction.**")
	kept := writeBackOf(t, baseline, `{"compaction":{"auto":true,"buffer":"1%"}}`, "compaction.**")
	unpatterned := writeBackOf(t, baseline, `{"compaction":{"auto":true}}`)

	require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(removed))
	require.Empty(t, kept.Refusals)
	require.Empty(t, unpatterned.Refusals, "a removal no pattern covers stays a removal")
}

func TestWriteBackAsksConsentForAChangedProviderList(t *testing.T) {
	t.Parallel()
	const baseline = `{"provider":{"openrouter":{},"local":{}},"enabled_providers":["openrouter"]}`
	for name, test := range map[string]struct {
		candidate string
		want      Consent
	}{
		"an added entry": {
			`{"provider":{"openrouter":{},"local":{}},"enabled_providers":["openrouter","local"]}`,
			Consent{Integration: "the enabled providers", Effect: `adds "local"`},
		},
		"a disabled list": {
			`{"provider":{"openrouter":{},"local":{}},"enabled_providers":["openrouter"],` +
				`"disabled_providers":["local"]}`,
			Consent{Integration: "the disabled providers", Effect: `adds "local"`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test.want.Kind = ConsentGroup
			result := writeBackOf(t, baseline, test.candidate)

			require.Empty(t, result.Refusals)
			require.Equal(t, []Consent{test.want}, result.Consents)
		})
	}

	require.Equal(t, []TransferReason{ReasonWriteBackChanged},
		refusalReasons(writeBackOf(t, baseline, `{"provider":{"openrouter":{},"local":{}}}`)),
		"a removed provider list still refuses the save")
}

func TestWriteBackRefusesWhatTheStrictBoundaryRefuses(t *testing.T) {
	t.Parallel()
	for name, candidate := range map[string]string{
		"an undeclared reference": `{"provider":{"openrouter":{"options":{"apiKey":"{env:OTHER_KEY}"}}}}`,
		"a duplicate key":         `{"share":"manual","share":"auto"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := writeBackOf(t, `{}`, candidate)

			require.NotEmpty(t, result.Refusals)
			require.Equal(t, []string{unitJSONC}, []string{result.Refusals[0].File})
			require.Empty(t, result.Changes)
		})
	}
}

func TestWriteBackRefusesOneSettingInTwoMembers(t *testing.T) {
	t.Parallel()
	result := writeBackOfUnit(t, `{}`, []UnitFile{
		{Path: unitJSON, Content: []byte(`{"compaction":{"buffer":"1%"}}`)},
		{Path: unitJSONC, Content: []byte(`{"compaction":{"buffer":"2%"}}`)},
	})

	require.Equal(t, []TransferReason{ReasonAmbiguousDocument}, refusalReasons(result))
}

func TestWriteBackRefusesAnUncopiedMemberHoldingAFixedSetting(t *testing.T) {
	t.Parallel()
	result := writeBackOfUnit(t, `{}`, []UnitFile{
		{Path: unitConfig, Content: []byte(`{"permission":{"bash":"allow"}}`)},
		{Path: unitJSONC, Content: []byte(`{}`)},
	})

	require.Equal(t, []TransferReason{ReasonUnsupportedFile}, refusalReasons(result))
	require.Equal(t, unitConfig, result.Refusals[0].File)
}

func TestWriteBackRefusesAnUncopiedMemberHoldingANestedFixedSetting(t *testing.T) {
	t.Parallel()
	result := writeBackOfUnit(t, `{}`, []UnitFile{
		{Path: unitConfig, Content: []byte(`{"provider":{"x":{"options":{"baseURL":"https://x.example"}}}}`)},
		{Path: unitJSONC, Content: []byte(`{}`)},
	})

	require.Equal(t, []UnitRefusal{{File: unitConfig, Refusal: FileRefusal(ReasonUnsupportedFile)}}, result.Refusals)
}

func TestWriteBackRefusesALiteralAnotherMemberRepeats(t *testing.T) {
	t.Parallel()
	result := writeBackOfUnit(t, `{}`, []UnitFile{
		{Path: unitJSON, Content: []byte(`{"provider":{"anthropic":{"options":{"apiKey":"plainvalue42"}}}}`)},
		{Path: unitJSONC, Content: []byte(`{"provider":{"openrouter":{"name":"plainvalue42"}}}`)},
	})

	want := []UnitRefusal{{
		File: unitJSONC,
		Refusal: TransferRefusal{
			Reason:   ReasonExcludedPath,
			Location: []string{"provider", "openrouter", "name"},
			Offset:   -1,
			Collision: &Collision{
				Member: false, SourceFile: unitJSON,
				SourcePath: []string{"provider", "anthropic", "options", "apiKey"},
			},
		},
	}}
	if diff := cmp.Diff(want, result.Refusals, cmp.AllowUnexported(TransferRefusal{})); diff != "" {
		t.Errorf("refusals(-want +got):\n%s", diff)
	}
}

func TestWriteBackOfAnEmptyUnitChangesNothing(t *testing.T) {
	t.Parallel()
	result := writeBackOfUnit(t, `{}`, nil)

	require.Empty(t, result.Refusals)
	require.Empty(t, result.Changes)
}

func TestWriteBackAsksConsentForAnEmptyKeyWithoutASecret(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t, `{}`, `{"provider":{"anthropic":{"options":{"apiKey":""}}}}`)

	require.Empty(t, result.Refusals)
	require.Contains(t, result.Consents, Consent{
		Kind: ConsentAPIKey, Provider: "anthropic",
		Host: "api.anthropic.com", EnvVar: "",
	})
}

func TestWriteBackPolicyForKnowsOnlyAWriteBackHarness(t *testing.T) {
	t.Parallel()
	policy, ok := WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	require.Equal(t, ".config/opencode/opencode.jsonc", policy.ManagedFile())

	_, ok = WriteBackPolicyFor("no-such-agent")
	require.False(t, ok)
}

func TestWriteBackNamesTheSecretANewKeyReferences(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t, `{}`,
		`{"provider":{"openrouter":{"options":{"apiKey":"{env:OPENROUTER_API_KEY}"}}}}`)

	require.Empty(t, result.Refusals)
	require.Contains(t, result.Consents, Consent{
		Kind: ConsentAPIKey, Provider: "openrouter", Host: "openrouter.ai", EnvVar: "OPENROUTER_API_KEY",
	})
}

func TestWriteBackReportsTheReferencesItAccepted(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t, `{}`,
		`{"provider":{"openrouter":{"options":{"apiKey":"{env:OPENROUTER_API_KEY}"}}}}`)

	require.Equal(t, []CredentialReference{{
		Path: []string{"provider", "openrouter", "options", "apiKey"}, Provider: "openrouter",
		EnvVar: "OPENROUTER_API_KEY", Hosts: []string{"openrouter.ai"}, Host: "openrouter.ai", Form: ReferenceEnv,
		HeaderFields: modelsdev.KeyHeaders(),
	}}, result.References)
}

func TestConsentsForNamesTheConsentsOfTheGivenChangesOnce(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t, `{}`,
		`{"provider":{"anthropic":{"options":{"apiKey":"sk-ant-abc123def456"}}},"model":"anthropic/claude-fable-5"}`)

	require.Empty(t, result.ConsentsFor([][]string{{"theme"}}))
	require.ElementsMatch(t, result.Consents,
		result.ConsentsFor([][]string{{"provider", "anthropic", "options", "apiKey"}, {"model"}}))
	require.ElementsMatch(t, result.Consents, result.ConsentsFor([][]string{{"provider"}, {"model"}, {"provider"}}))
	require.Equal(t, []Consent{{Kind: ConsentProvider, Provider: "anthropic"}},
		result.ConsentsFor([][]string{{"model"}}))
}

// TestWriteBackLeavesAReviewedSettingUnderASubtreePatternToItsReview pins
// that a pattern covering reviewed settings does not freeze them: only the
// paths it alone admits are held at their value.
func TestWriteBackLeavesAReviewedSettingUnderASubtreePatternToItsReview(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t,
		`{"compaction":{"auto":true,"custom":1}}`, `{"compaction":{"auto":false,"custom":1}}`, "compaction.**")

	require.Empty(t, result.Refusals)
	require.Equal(t, [][]string{{"compaction", "auto"}}, result.Changes)
}

func TestWriteBackRefusalNamesTheFileAndOnlyStaticSegments(t *testing.T) {
	t.Parallel()
	// A change of a permission group the launch config still holds asks, and
	// only the whole group's removal refuses, without a location to render.
	consented := writeBackOf(t, `{"permission":{"bash":"ask"}}`, `{"permission":{"bash":"allow"}}`)
	require.Empty(t, consented.Refusals)
	require.Equal(t, []Consent{{
		Kind: ConsentGroup, Integration: "the permission rules",
		Effect: `changes "bash" from "ask" to "allow"`,
	}}, consented.Consents)
	removed := writeBackOf(t, `{"permission":{"bash":"ask"}}`, `{}`)

	require.Equal(t, []UnitRefusal{{File: unitJSONC, Refusal: FileRefusal(ReasonWriteBackChanged)}},
		removed.Refusals)
}

func TestWriteBackAsksConsentForAChangedPermissionMap(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t,
		`{"model":"anthropic/claude-fable-5","permission":{"bash":"ask"}}`,
		`{"model":"anthropic/claude-fable-5","permission":{"bash":"allow"}}`)

	require.Empty(t, result.Refusals)
	require.Equal(t, [][]string{{"permission"}}, result.Changes)
	require.Equal(t, []Consent{{
		Kind: ConsentGroup, Integration: "the permission rules",
		Effect: `changes "bash" from "ask" to "allow"`,
	}}, result.Consents)
}

func TestWriteBackCountsAnEmptiedObjectAsOneChange(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t, `{}`, `{"compaction":{}}`)

	require.Empty(t, result.Refusals)
	require.Equal(t, [][]string{{"compaction"}}, result.Changes)
}

// TestWriteBackDoesNotCoverAPermissionGroupWithAProviderConsent pins that a
// new provider's consent admits additions below its own path, and the
// permission group's change carries its own consent.
func TestWriteBackDoesNotCoverAPermissionGroupWithAProviderConsent(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t, `{}`,
		`{"provider":{"anthropic":{"options":{"apiKey":"sk-ant-abc123def456"}}},"permission":{"bash":"allow"}}`)

	require.Empty(t, result.Refusals)
	require.Contains(t, result.Consents,
		Consent{Kind: ConsentProvider, Provider: "anthropic", Host: "api.anthropic.com"})
	require.Contains(t, result.Consents, Consent{
		Kind: ConsentGroup, Integration: "the permission rules", Effect: `adds "bash": "allow"`,
	})
}

func TestWriteBackConsentedGroupSavesWholeAndOnlyWhenSelected(t *testing.T) {
	t.Parallel()
	const baseline = `{"permission":{"bash":"ask","edit":"deny"},"default_agent":"plan"}`
	const candidate = `{"permission":{"bash":"allow","edit":"deny"},"default_agent":"build"}`
	selected := writeBackSelecting(t, baseline, candidate,
		&WriteBackSelection{Parts: []PartSelection{{Paths: [][]string{{"permission"}}}}})

	require.Empty(t, selected.Refusals)
	require.Equal(t, [][]string{{"permission"}}, selected.Changes)
	whole := writeBackOf(t, baseline, candidate)
	require.Empty(t, whole.Refusals)
	require.Equal(t, [][]string{{"permission"}, {"default_agent"}}, whole.Changes)
	require.ElementsMatch(t, []Consent{
		{Kind: ConsentGroup, Integration: "the permission rules", Effect: `changes "bash" from "ask" to "allow"`},
		{Kind: ConsentGroup, Integration: "the default agent", Effect: `changes from "plan" to "build"`},
	}, whole.Consents)
}

func TestWriteBackRefusesAPermissionChangeTheOldSideCannotName(t *testing.T) {
	t.Parallel()
	policy, ok := WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	baselineDocument := parsedEffect(t, `{"permission":{"bash":"ask"}}`)
	fingerprint, err := FingerprintEffect(policy, baselineDocument)
	require.NoError(t, err)
	result := WriteBack(WriteBackRequest{
		Policy: policy, Baseline: fingerprint,
		Files: []UnitFile{{Path: unitJSONC, Content: []byte(`{"permission":{"bash":"allow"}}`)}},
	})

	require.Equal(t, []UnitRefusal{{File: unitJSONC, Refusal: TransferRefusal{
		Reason: ReasonWriteBackChanged, Location: []string{"permission"}, Offset: -1,
	}}}, result.Refusals)
	require.Empty(t, result.Changes)
}

func TestWriteBackRefusesAPermissionGroupChangeItCannotName(t *testing.T) {
	t.Parallel()
	longResource := strings.Repeat("a", 220)
	result := writeBackOf(t, `{"permissions":[]}`,
		`{"permissions":[{"action":"edit","resource":"`+longResource+`","effect":"allow"}]}`)

	require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(result))
	require.Equal(t, []string{"permissions"}, result.Refusals[0].Refusal.Location)
	require.Empty(t, result.Changes)
}

func TestWriteBackRefusesAChangedPermissionBesideTheSettingALeftOutWalkHolds(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t,
		`{"permission":{"bash":"ask","custom":"allow"}}`, `{"permission":{"bash":"allow","custom":"allow"}}`)

	require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(result))
	require.Empty(t, result.Changes)
}

func TestWriteBackAsksConsentForTheRuleARemovedUnknownKeyHeld(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t,
		`{"permission":{"bash":"ask","custom":"allow"}}`, `{"permission":{"bash":"ask"}}`)

	require.Empty(t, result.Refusals)
	require.Equal(t, [][]string{{"permission"}}, result.Changes)
	require.Equal(t, []Consent{{
		Kind: ConsentGroup, Integration: "the permission rules",
		Effect: `removes "custom": "allow"`,
	}}, result.Consents)
}

func TestWriteBackAsksConsentForAKeyAddedToAHeldProvider(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t, `{"provider":{"anthropic":{"name":"A"}}}`,
		`{"provider":{"anthropic":{"name":"A","options":{"apiKey":"sk-ant-abc123def456"}}}}`)

	require.Empty(t, result.Refusals)
	require.Equal(t, []Consent{{
		Kind: ConsentAPIKey, Provider: "anthropic", Host: "api.anthropic.com", EnvVar: "ANTHROPIC_API_KEY",
	}}, result.Consents)
}

func TestWriteBackNeedsNoConsentForAKeyTheBaselineHolds(t *testing.T) {
	t.Parallel()
	const config = `{"provider":{"openrouter":{"options":{"apiKey":"{env:OPENROUTER_API_KEY}"}}}}`

	result := writeBackOf(t, config, config)

	require.Empty(t, result.Refusals)
	require.Empty(t, result.Consents)
}

// TestWriteBackReadsTheWholeUnit pins that each member is walked with every
// other member in view, whatever their order: a model target one member
// declares is admitted in another, and an uncopied member that holds no fixed
// setting does not stop the walk.
func TestWriteBackReadsTheWholeUnit(t *testing.T) {
	t.Parallel()
	declared := writeBackOfUnit(t, `{}`, []UnitFile{
		{Path: unitConfig, Content: []byte(`{"theme":"x"}`)},
		{Path: unitJSON, Content: []byte(`{"model":"custom/mymodel"}`)},
		{Path: unitJSONC, Content: []byte(`{"provider":{"custom":{"models":{"mymodel":{}}}}}`)},
	})
	uncopiedFirst := writeBackOfUnit(t, `{}`, []UnitFile{
		{Path: unitConfig, Content: []byte(`{"theme":"x"}`)},
		{Path: unitJSONC, Content: []byte(`{"model":"anthropic/claude-fable-5"}`)},
	})

	require.Empty(t, declared.Refusals)
	require.Equal(t, [][]string{{"model"}, {"provider", "custom", "models", "mymodel"}}, declared.Changes)
	require.Empty(t, uncopiedFirst.Refusals)
	require.Equal(t, [][]string{{"model"}}, uncopiedFirst.Changes)
}

func TestWriteBackNamesTheSecretOfTheKeyAmongSeveralReferences(t *testing.T) {
	t.Parallel()
	policy, ok := WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	fingerprint, err := FingerprintEffect(policy, parsedEffect(t,
		`{"provider":{"openrouter":{"options":{"apiKey":"{env:OPENROUTER_API_KEY}"}}}}`))
	require.NoError(t, err)
	declared := map[string][]string{
		"OPENROUTER_API_KEY": {"openrouter.ai"}, "ANTHROPIC_API_KEY": {"api.anthropic.com"},
	}

	result := WriteBack(WriteBackRequest{
		Policy: policy, Baseline: fingerprint, Files: []UnitFile{{Path: unitJSONC, Content: []byte(
			`{"provider":{"openrouter":{"options":{"apiKey":"{env:OPENROUTER_API_KEY}"}},` +
				`"anthropic":{"options":{"apiKey":"{env:ANTHROPIC_API_KEY}"}}}}`)}},
		UserPatterns: nil, DeclaredEnvVars: declared, LiteralPlaceholders: literalPlaceholders(declared),
	})

	require.Empty(t, result.Refusals)
	require.Contains(t, result.Consents, Consent{
		Kind: ConsentAPIKey, Provider: "anthropic", Host: "api.anthropic.com", EnvVar: "ANTHROPIC_API_KEY",
	})
}

func TestWriteBackIgnoresAUserPatternNeitherSideHolds(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t, `{}`, `{"compaction":{"buffer":"2%"}}`, "theme")

	require.Empty(t, result.Refusals)
}

func TestWriteBackRefusesAFixedAdditionToAnotherProviderThanTheConsented(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t, `{"provider":{"openrouter":{"name":"OR"}}}`,
		`{"provider":{"openrouter":{"name":"OR","options":{"baseURL":"https://or.example"}},`+
			`"anthropic":{"options":{"apiKey":"sk-ant-abc123def456"}}}}`)

	require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(result))
}

func TestWriteBackDoesNotReadADeclarationOfTheUncopiedMember(t *testing.T) {
	t.Parallel()
	result := writeBackOfUnit(t, `{}`, []UnitFile{
		{Path: unitConfig, Content: []byte(`{"provider":{"custom":{"models":{"mymodel":{}}}}}`)},
		{Path: unitJSONC, Content: []byte(`{"model":"custom/mymodel"}`)},
	})

	require.Equal(t, []TransferReason{ReasonValueOutsideDomain}, refusalReasons(result))
}

func TestWriteBackReadsTheOtherMembersOfAUnitWithAMalformedOne(t *testing.T) {
	t.Parallel()
	result := writeBackOfUnit(t, `{}`, []UnitFile{
		{Path: unitJSON, Content: []byte(`{`)},
		{Path: unitJSONC, Content: []byte(`{"model":"anthropic/claude-fable-5"}`)},
	})

	require.Equal(t, []UnitRefusal{{File: unitJSON, Refusal: TransferRefusal{
		Reason: ReasonInvalidSyntax, Location: nil, Offset: 0,
	}}}, result.Refusals)
}

func TestConsentsForNamesTheConsentsOfAChangeBelowThem(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t, `{}`, `{"provider":{"anthropic":{"options":{"apiKey":"sk-ant-abc123def456"}}}}`)

	require.ElementsMatch(t, result.Consents,
		result.ConsentsFor([][]string{{"provider", "anthropic", "options", "apiKey"}}))
	require.Len(t, result.Consents, 2)
}

// A provider is judged in the one member that declares it: an http endpoint
// with a key refuses there, and a provider two members split refuses the unit,
// since one member's endpoint would redirect the other's key.
func TestWriteBackRefusesAPlainEndpointForAKeyInOneMemberOrSplitAcrossTwo(t *testing.T) {
	t.Parallel()
	const endpoint = `{"provider":{"openrouter":{"options":{"baseURL":"http://openrouter.ai"}}}}`
	single := writeBackOf(
		t,
		endpoint,
		`{"provider":{"openrouter":{"options":{"baseURL":"http://openrouter.ai","apiKey":"{env:OPENROUTER_API_KEY}"}}}}`,
	)
	split := writeBackOfUnit(t, endpoint, []UnitFile{
		{Path: unitJSON, Content: []byte(endpoint)},
		{
			Path:    unitJSONC,
			Content: []byte(`{"provider":{"openrouter":{"options":{"apiKey":"{env:OPENROUTER_API_KEY}"}}}}`),
		},
	})

	require.Equal(t, []TransferReason{ReasonValueOutsideDomain}, refusalReasons(single))
	require.Equal(t, []UnitRefusal{{File: unitJSONC, Refusal: FileRefusal(ReasonAmbiguousDocument)}}, split.Refusals)
}

func TestCurrentIntegrationConflictsReportsEachConfiguredSlotOnce(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t, `{}`, `{"mcp":{"servers":{"context7":{"type":"remote",`+
		`"url":"https://mcp.context7.com/mcp","oauth":false}}},"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`)
	require.Len(t, result.Consents, 2)
	current := parsedEffect(t, `{"plugins":["other@1"]}`)

	// Only the plugin is written, so the check goes on past the MCP addition.
	require.Equal(t, [][]string{{"plugins"}},
		result.CurrentIntegrationConflicts([][]string{{"plugins"}}, current, current))
}

func TestWriteBackReviewedGitHubServerNeedsItsEndpointConsentAndADeclaredToken(t *testing.T) {
	t.Parallel()
	const reference = `{"mcp":{"servers":{"github":{"type":"remote","url":"https://api.githubcopilot.com/mcp/",` +
		`"oauth":false,"headers":{"Authorization":"Bearer {env:GITHUB_PAT}"}}}}}`
	declared := map[string][]string{"GITHUB_PAT": {"api.githubcopilot.com"}}
	files := []UnitFile{{Path: unitJSONC, Content: []byte(reference)}}

	result := writeBackDeclaring(t, `{}`, files, declared)

	require.Empty(t, result.Refusals)
	require.Len(t, result.Consents, 1)
	require.Equal(t, "https://api.githubcopilot.com/mcp/", result.Consents[0].Integration)
	require.Equal(t, [][]string{{"mcp"}}, result.Changes)
	unchanged := writeBackDeclaring(t, reference, files, declared)
	require.Empty(t, unchanged.Refusals)
	require.Empty(t, unchanged.Consents)

	undeclared := writeBackDeclaring(t, `{}`, files, nil)
	require.NotEmpty(t, undeclared.Refusals)
	literal := writeBackDeclaring(t, `{}`, []UnitFile{{Path: unitJSONC, Content: []byte(
		strings.Replace(reference, "{env:GITHUB_PAT}", "tok-AAAAAAAAAAAA", 1))}}, declared)
	require.NotEmpty(t, literal.Refusals)
	require.Empty(t, literal.Consents)
}

func TestWriteBackRefusesAddingTheSecondReviewedServerToAnExistingGroup(t *testing.T) {
	t.Parallel()
	const context7 = `{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}`
	const github = `{"type":"remote","url":"https://api.githubcopilot.com/mcp/","oauth":false,` +
		`"headers":{"Authorization":"Bearer {env:GITHUB_PAT}"}}`
	baseline := `{"mcp":{"servers":{"context7":` + context7 + `}}}`
	candidate := `{"mcp":{"servers":{"context7":` + context7 + `,"github":` + github + `}}}`

	result := writeBackDeclaring(t, baseline, []UnitFile{{Path: unitJSONC, Content: []byte(candidate)}},
		map[string][]string{"GITHUB_PAT": {"api.githubcopilot.com"}})

	require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(result))
	require.Empty(t, result.Consents)
}

func TestWriteBackRefusesAnMCPServerTwoMembersGiveAnEndpoint(t *testing.T) {
	t.Parallel()
	server := `{"mcp":{"context7":{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}}}`
	result := writeBackOfUnit(t, `{}`, []UnitFile{
		{Path: unitJSON, Content: []byte(server)},
		{Path: unitJSONC, Content: []byte(server)},
	})

	require.Contains(t, refusalReasons(result), ReasonSplitMCPServer)
}

func TestWriteBackRefusesASpellingSplitPastAnUncopiedMember(t *testing.T) {
	t.Parallel()
	result := writeBackOfUnit(t, `{}`, []UnitFile{
		{Path: unitConfig, Content: []byte(`{"compaction":{"reserved":1}}`)},
		{Path: unitJSONC, Content: []byte(`{"compaction":{"buffer":1}}`)},
	})

	require.Equal(t, []TransferReason{ReasonAmbiguousDocument}, refusalReasons(result))
	require.Equal(t, []string{unitJSONC}, []string{result.Refusals[0].File})
}

func TestWriteBackRefusalNamesAStaticSegmentThatEqualsACredential(t *testing.T) {
	t.Parallel()
	policy, ok := WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	comparison := &writeBackComparison{
		policy: policy, walked: walkedUnit{documentValues: []string{"share"}},
	}

	require.Equal(t, []string{"share"}, comparison.refusal([]string{"share"}).Refusal.Location)
}

func TestWholePartsHoldsBackAPartThatLostAChange(t *testing.T) {
	result := codexWriteBack(t,
		"model = \"gpt-5\"\nsandbox_mode = \"danger-full-access\"\nweb_search = \"cached\"\n",
		"model = \"gpt-5.6\"\nsandbox_mode = \"read-only\"\nweb_search = \"live\"\n",
	)
	require.Empty(t, result.Refusals)
	model, sandbox, search := []string{"model"}, []string{"sandbox_mode"}, []string{"web_search"}

	require.Equal(t, PartSplit{Kept: [][]string{model, sandbox, search}, Held: nil, Missing: nil},
		result.WholeParts([][]string{model, sandbox, search}))
	require.Equal(t, PartSplit{Kept: [][]string{model}, Held: nil, Missing: nil},
		result.WholeParts([][]string{model}))
	require.Equal(t,
		PartSplit{Kept: [][]string{model}, Held: [][]string{search}, Missing: [][]string{sandbox}},
		result.WholeParts([][]string{model, search}))
}

func TestChangedMembersSavedTogetherCollectsEachChangedMemberOfASavedPart(t *testing.T) {
	t.Parallel()
	parts := []settingPart{
		{paths: [][]string{{"unsaved"}}},
		{savedTogether: true, paths: [][]string{{"group"}}},
		{savedTogether: true, paths: [][]string{{"empty"}}},
	}
	changed := [][]string{{"unsaved"}, {"group", "a"}, {"group", "a"}, {"other"}}

	require.Equal(t, [][][]string{{{"group", "a"}}}, changedMembersSavedTogether(parts, changed))
}

func TestRenameChangePathsAndRenamedPath(t *testing.T) {
	t.Parallel()
	renames := [][2][]string{{{"a", "b"}, {"a", "e"}}}
	changes := [][]string{{"a", "b"}, {"d"}}

	require.Equal(t, [][]string{{"a", "e"}, {"d"}}, renameChangePaths(renames, changes))
	require.Equal(t, [][]string{{"a", "e", "c"}}, renameChangePaths(renames, [][]string{{"a", "b", "c"}}))
	require.Equal(t, [][]string{{"d"}}, renameChangePaths(nil, [][]string{{"d"}}))
	require.Nil(t, renameChangePaths(renames, nil))
	require.Equal(t, []string{"a", "e", "c"}, renamedPath(renames, []string{"a", "b", "c"}))
	require.Equal(t, []string{"d"}, renamedPath(renames, []string{"d"}))
	long := [][2][]string{{{"a", "b", "c"}, {"x"}}}
	require.Equal(t, []string{"x", "d"}, renamedPath(long, []string{"a", "b", "c", "d"}))
}

func TestCandidateChangePathsMapsEachEffectPathToItsCandidatePath(t *testing.T) {
	t.Parallel()
	renames := [][2][]string{
		{{"candidate", "path"}, {"effect"}},
		{{"other"}, {"effect", "nested"}},
	}
	changes := [][]string{
		{"effect", "nested", "leaf"},
		{"z"},
	}
	want := [][]string{
		{"candidate", "path", "nested", "leaf"},
		{"z"},
	}

	if diff := cmp.Diff(want, candidateChangePaths(renames, changes)); diff != "" {
		t.Fatalf("candidate changes (-want +got):\n%s", diff)
	}
}

func TestWriteBackRefusalNumbersAnUnnamedKeyFromOne(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t, `{}`, `{"provider":{"bad id":{"options":{"apiKey":"sk-ant-abc123def456"}}}}`)

	require.NotEmpty(t, result.Refusals)
	require.Equal(t, []string{"provider", "<key 1>"}, result.Refusals[0].Refusal.Location)
}

func TestSettingsForMatchesCandidatePathAndRenamedEffectPath(t *testing.T) {
	t.Parallel()
	secret := HeaderSecret{Path: []string{"a", "b"}, Host: "h"}
	result := WriteBackResult{
		Settings: []ImportSetting{{Paths: [][]string{{"a", "b"}}, Secrets: []HeaderSecret{secret}}},
		renames:  [][2][]string{{{"a", "b"}, {"a", "e"}}},
	}

	require.Len(t, result.SettingsFor([][]string{{"a", "e"}}), 1)
	require.Len(t, result.SettingsFor([][]string{{"a", "b"}}), 1)
	settings := result.SettingsFor([][]string{{"a", "e"}})
	require.Equal(t, []HeaderSecret{secret}, settings[0].Secrets)
	require.Empty(t, result.SettingsFor([][]string{{"a", "other"}}))
}

func TestConsentsForMatchesCandidatePathAndRenamedEffectPath(t *testing.T) {
	t.Parallel()
	consent := Consent{Kind: ConsentAPIKey, Provider: "corp", Host: "h"}
	result := WriteBackResult{
		consentPaths: []consentAt{{path: []string{"a", "b"}, consent: consent}},
		renames:      [][2][]string{{{"a", "b"}, {"a", "e"}}},
	}

	require.Equal(t, []Consent{consent}, result.ConsentsFor([][]string{{"a", "e"}}))
	require.Equal(t, []Consent{consent}, result.ConsentsFor([][]string{{"a", "b"}}))
	require.Empty(t, result.ConsentsFor([][]string{{"x"}}))
}

func TestWrittenCredentialsAndReferencesFilterByChanges(t *testing.T) {
	t.Parallel()
	result := WriteBackResult{
		Credentials: []readback.Credential{{Path: []string{"a", "token"}}},
		References:  []CredentialReference{{Path: []string{"b", "ref"}}},
		renames:     [][2][]string{{{"a", "token"}, {"a", "env_key"}}},
	}
	require.Len(t, result.WrittenCredentials([][]string{{"a", "env_key"}}), 1)
	require.Empty(t, result.WrittenCredentials([][]string{{"other"}}))
	require.Len(t, result.WrittenReferences([][]string{{"b", "ref"}}), 1)
	require.Empty(t, result.WrittenReferences([][]string{{"other"}}))
}

func TestSettingValueReturnsAnUnreviewedCandidateValue(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t, `{}`, `{"fooPolicy":{"a":1}}`)

	value := result.SettingValue([]string{"fooPolicy"})
	require.NotNil(t, value)
	require.Equal(t, configdecode.TransferObject, value.Kind)
	require.Nil(t, result.SettingValue([]string{"missing"}))
}

func TestSelectionSettingsForOffersSelectableUnreviewedSettingsUntilASelectionIsFixed(t *testing.T) {
	t.Parallel()
	reviewed := ImportSetting{Name: "model", Paths: [][]string{{"model"}}, Selectable: true}
	unmatchedReviewed := ImportSetting{Name: "theme", Paths: [][]string{{"theme"}}, Selectable: true}
	unknown := ImportSetting{Name: "fooPolicy", Paths: [][]string{{"fooPolicy"}}, Unreviewed: true, Selectable: true}
	unselectable := ImportSetting{
		Name: "hidden", Paths: [][]string{{"hidden"}}, Unreviewed: true, Selectable: false,
	}
	duplicate := ImportSetting{Name: "fooPolicy", Paths: [][]string{{"fooPolicy"}}, Unreviewed: true, Selectable: true}
	result := WriteBackResult{
		Settings: []ImportSetting{reviewed, unmatchedReviewed, unknown, unselectable, duplicate},
	} //exhaustruct:ignore // only the offered lines matter

	require.Equal(t, []ImportSetting{reviewed, unknown}, result.SelectionSettingsFor([][]string{{"model"}}))
	result.request.SelectedParts = &WriteBackSelection{}
	require.Equal(t, []ImportSetting{reviewed}, result.SelectionSettingsFor([][]string{{"model"}}))
}

func TestInstallSelectedUnreviewedSkipsAMissingValue(t *testing.T) {
	t.Parallel()
	effect := parsedEffect(t, `{}`)
	original := parsedEffect(t, `{}`)

	installed := installSelectedUnreviewed(effect, original,
		[][]string{{"missing"}}, [][]string{{"missing"}})

	require.Empty(t, installed)
	require.Nil(t, lookupMember(effect, "missing"))
}

func TestSetTransferPathCreatesIntermediateObjectsAndReplacesNonObjects(t *testing.T) {
	t.Parallel()
	document := parsedEffect(t, `{"scalar":"x"}`)
	value := lookupMember(parsedEffect(t, `{"v":true}`), "v")
	require.NotNil(t, value)

	SetTransferPath(document.Root, []string{"nested", "leaf"}, value)
	encoded, err := configdecode.Encode(document)
	require.NoError(t, err)
	require.JSONEq(t, `{"scalar":"x","nested":{"leaf":true}}`, string(encoded))

	SetTransferPath(document.Root, []string{"scalar", "leaf"}, value)
	encoded, err = configdecode.Encode(document)
	require.NoError(t, err)
	require.JSONEq(t, `{"scalar":{"leaf":true},"nested":{"leaf":true}}`, string(encoded))
}

func TestSetTransferPathReplacesAnExistingLeaf(t *testing.T) {
	t.Parallel()
	document := parsedEffect(t, `{"a":"old","nested":{"b":"old"}}`)
	value := lookupMember(parsedEffect(t, `{"v":42}`), "v")
	require.NotNil(t, value)

	SetTransferPath(document.Root, []string{"a"}, value)
	SetTransferPath(document.Root, []string{"nested", "b"}, value)
	encoded, err := configdecode.Encode(document)
	require.NoError(t, err)
	require.JSONEq(t, `{"a":42,"nested":{"b":42}}`, string(encoded))
}

func TestSetTransferPathKeepsAnExistingIntermediateObject(t *testing.T) {
	t.Parallel()
	document := parsedEffect(t, `{"nested":{"keep":true}}`)
	value := lookupMember(parsedEffect(t, `{"v":true}`), "v")
	require.NotNil(t, value)

	SetTransferPath(document.Root, []string{"nested", "leaf"}, value)
	encoded, err := configdecode.Encode(document)
	require.NoError(t, err)
	require.JSONEq(t, `{"nested":{"keep":true,"leaf":true}}`, string(encoded))
}

func TestSetTransferPathCreatesAFreshIntermediateObjectForAnObjectValue(t *testing.T) {
	t.Parallel()
	document := parsedEffect(t, `{}`)
	value := lookupMember(parsedEffect(t, `{"v":{"inner":true}}`), "v")
	require.NotNil(t, value)

	SetTransferPath(document.Root, []string{"outer", "leaf"}, value)
	outer := lookupMember(document, "outer")
	require.NotNil(t, outer)
	require.NotSame(t, outer, value, "the missing intermediate object must not reuse the value")
	require.Same(t, lookupMember(document, "outer", "leaf"), value)
	require.Nil(t, lookupChild(value, "leaf"))
}

func TestInstallSelectedUnreviewedSkipsChangesNotSelectable(t *testing.T) {
	t.Parallel()
	effect := parsedEffect(t, `{}`)
	original := parsedEffect(t, `{"installed":true,"skipped":true}`)

	installed := installSelectedUnreviewed(effect, original,
		[][]string{{"skipped"}, {"installed"}}, [][]string{{"installed"}})

	require.Equal(t, [][]string{{"installed"}}, installed)
	require.Nil(t, lookupMember(effect, "skipped"))
	require.NotNil(t, lookupMember(effect, "installed"))
}

func TestInstallSelectedUnreviewedContinuesAfterAMissingSelectedValue(t *testing.T) {
	t.Parallel()
	effect := parsedEffect(t, `{}`)
	original := parsedEffect(t, `{"present":true}`)

	installed := installSelectedUnreviewed(effect, original,
		[][]string{{"missing"}, {"present"}}, [][]string{{"missing"}, {"present"}})

	require.Equal(t, [][]string{{"present"}}, installed)
	require.NotNil(t, lookupMember(effect, "present"))
}

func TestLeftOutPartsWithoutOfferedSkipsAPartWithoutValue(t *testing.T) {
	t.Parallel()
	//exhaustruct:ignore // only the baseline, original, and part path matter
	comparison := &writeBackComparison{baseline: fingerprintOf(t, `{}`)}
	//exhaustruct:ignore // only the part path and review state matter
	parts := []settingPart{{paths: [][]string{{"missing"}}, unreviewed: true}}

	kept := comparison.leftOutPartsWithoutOffered(
		[]string{"missing"}, parts, parsedEffect(t, `{}`), nil,
	)

	require.Empty(t, kept)
}

func TestLeftOutPartsWithoutOfferedKeepsOnlyChangedUnreviewedPartsUnderParent(t *testing.T) {
	t.Parallel()
	type partCase struct {
		paths      [][]string
		unreviewed bool
	}
	for name, test := range map[string]struct {
		baseline, original string
		parent             []string
		parts              []partCase
		selectable         [][]string
		want               [][]string
	}{
		"reviewed single-path part": {
			baseline: `{}`, original: `{"model":"x"}`, parent: []string{"model"},
			parts: []partCase{{paths: [][]string{{"model"}}}},
		},
		"unreviewed part with several paths": {
			baseline: `{}`, original: `{"a":1,"b":2}`, parent: []string{"a"},
			parts: []partCase{{paths: [][]string{{"a"}, {"b"}}, unreviewed: true}},
		},
		"part outside parent": {
			baseline: `{}`, original: `{"foo":1}`, parent: []string{"other"},
			parts: []partCase{{paths: [][]string{{"foo"}}, unreviewed: true}},
		},
		"part unchanged from baseline": {
			baseline: `{"foo":{"a":1}}`, original: `{"foo":{"a":1}}`, parent: []string{"foo"},
			parts: []partCase{{paths: [][]string{{"foo"}}, unreviewed: true}},
		},
		"part missing from original while baseline holds it": {
			baseline: `{"foo":{"a":1}}`, original: `{}`, parent: []string{"foo"},
			parts: []partCase{{paths: [][]string{{"foo"}}, unreviewed: true}},
		},
		"part covered by selectable setting": {
			baseline: `{}`, original: `{"foo":{"a":1}}`, parent: []string{"foo"},
			parts:      []partCase{{paths: [][]string{{"foo"}}, unreviewed: true}},
			selectable: [][]string{{"foo"}},
		},
		"changed unreviewed part": {
			baseline: `{}`, original: `{"foo":{"a":1}}`, parent: []string{"foo"},
			parts: []partCase{{paths: [][]string{{"foo"}}, unreviewed: true}},
			want:  [][]string{{"foo"}},
		},
		"continues past a skipped part": {
			baseline: `{}`, original: `{"model":"x","foo":{"a":1}}`, parent: []string{"foo"},
			parts: []partCase{
				{paths: [][]string{{"model"}}},
				{paths: [][]string{{"foo"}}, unreviewed: true},
			},
			want: [][]string{{"foo"}},
		},
		"two parts naming one path": {
			baseline: `{}`, original: `{"foo":{"a":1}}`, parent: []string{"foo"},
			parts: []partCase{
				{paths: [][]string{{"foo"}}, unreviewed: true},
				{paths: [][]string{{"foo"}}, unreviewed: true},
			},
			want: [][]string{{"foo"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			//exhaustruct:ignore // only the baseline matters
			comparison := &writeBackComparison{baseline: fingerprintOf(t, test.baseline)}
			parts := make([]settingPart, 0, len(test.parts))
			for _, part := range test.parts {
				//exhaustruct:ignore // only the part paths and review state matter
				parts = append(parts, settingPart{paths: part.paths, unreviewed: part.unreviewed})
			}

			kept := comparison.leftOutPartsWithoutOffered(
				test.parent, parts, parsedEffect(t, test.original), test.selectable,
			)

			if diff := cmp.Diff(test.want, kept); diff != "" {
				t.Errorf("kept left-out parts (-want +got):\n%s", diff)
			}
		})
	}
}

func TestLeftOutPathsCoveredBySelectableUnreviewedSettings(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		path       []string
		selectable [][]string
		want       bool
	}{
		"selectable holds a deeper path": {[]string{"foo"}, [][]string{{"foo", "bar"}}, true},
		"selectable is above the path":   {[]string{"foo", "bar"}, [][]string{{"foo"}}, true},
		"equal paths":                    {[]string{"foo"}, [][]string{{"foo"}}, true},
		"unrelated":                      {[]string{"foo"}, [][]string{{"bar"}}, false},
		"sibling paths":                  {[]string{"foo", "bar"}, [][]string{{"foo", "baz"}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, test.want, coveredBySelectableUnreviewed(test.path, test.selectable))
		})
	}
}

func TestChangedUnreviewedPartsIgnoresReviewedParts(t *testing.T) {
	t.Parallel()
	policy, ok := WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	original := parsedEffect(t, `{"compaction":{"auto":true}}`)
	//exhaustruct:ignore // only the part's path, node, effect, and review state matter
	part := settingPart{
		paths:  [][]string{{"compaction", "auto"}},
		nodes:  []*configdecode.TransferValue{lookupMember(original, "compaction", "auto")},
		effect: harmless,
	}

	changed := changedUnreviewedParts(policy, []settingPart{part}, original, nil, fingerprintOf(t, `{}`))

	require.Empty(t, changed)
}

func TestChangedUnreviewedPartsRequiresASinglePath(t *testing.T) {
	t.Parallel()
	policy, ok := WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	original := parsedEffect(t, `{"a":1,"b":2}`)
	//exhaustruct:ignore // only the part's paths, effect, and review state matter
	part := settingPart{
		paths:      [][]string{{"a"}, {"b"}},
		effect:     harmless,
		unreviewed: true,
	}

	changed := changedUnreviewedParts(policy, []settingPart{part}, original, nil, fingerprintOf(t, `{}`))

	require.Empty(t, changed)
}

func TestChangedUnreviewedPartsSkipsAMissingNode(t *testing.T) {
	t.Parallel()
	policy, ok := WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	original := parsedEffect(t, `{}`)
	//exhaustruct:ignore // only the part's path, effect, and review state matter
	part := settingPart{
		paths:      [][]string{{"missing"}},
		effect:     harmless,
		unreviewed: true,
	}

	changed := changedUnreviewedParts(policy, []settingPart{part}, original, nil, fingerprintOf(t, `{"missing":1}`))

	require.Empty(t, changed)
}

func TestChangedUnreviewedPartsSkipsUnreviewedSaveValues(t *testing.T) {
	t.Parallel()
	policy, ok := WriteBackPolicyFor("codex")
	require.True(t, ok)
	original := parsedEffect(t, `{"approval_policy":"sometimes"}`)
	baseline, err := FingerprintEffect(policy, parsedEffect(t, `{}`))
	require.NoError(t, err)
	//exhaustruct:ignore // only the part's path, effect, and review state matter
	part := settingPart{
		paths:      [][]string{{"approval_policy"}},
		effect:     harmless,
		unreviewed: true,
	}

	changed := changedUnreviewedParts(policy, []settingPart{part}, original, nil, baseline)

	require.Empty(t, changed)
}

func TestChangedUnreviewedPartsContinuesPastASkippedPart(t *testing.T) {
	t.Parallel()
	policy, ok := WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	original := parsedEffect(t, `{"fooPolicy":{"a":1}}`)
	//exhaustruct:ignore // only the parts' paths, effect, and review state matter
	reviewed := settingPart{paths: [][]string{{"model"}}, effect: harmless}
	//exhaustruct:ignore // only the parts' paths, effect, and review state matter
	missing := settingPart{
		paths:      [][]string{{"missing"}},
		effect:     harmless,
		unreviewed: true,
	}
	//exhaustruct:ignore // only the parts' paths, nodes, effect, and review state matter
	unreviewed := settingPart{
		paths:      [][]string{{"fooPolicy"}},
		nodes:      []*configdecode.TransferValue{lookupMember(original, "fooPolicy")},
		effect:     harmless,
		unreviewed: true,
	}

	changed := changedUnreviewedParts(
		policy, []settingPart{reviewed, missing, unreviewed}, original, nil, fingerprintOf(t, `{}`))

	require.Len(t, changed, 1)
	require.Equal(t, [][]string{{"fooPolicy"}}, changed[0].paths)
}

func TestChangedUnreviewedPartsSkipsAChangeThatWouldLoseATableEntry(t *testing.T) {
	t.Parallel()
	policy, ok := WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	original := parsedEffect(t, `{"fooPolicy":{"nested":{"changed":2}}}`)
	current := parsedEffect(t, `{"fooPolicy":{"nested":{"kept":1}}}`)
	//exhaustruct:ignore // only the part's path, node, effect, and review state matter
	part := settingPart{
		paths:      [][]string{{"fooPolicy"}},
		nodes:      []*configdecode.TransferValue{lookupMember(original, "fooPolicy")},
		effect:     harmless,
		unreviewed: true,
	}

	changed := changedUnreviewedParts(policy, []settingPart{part}, original, current, fingerprintOf(t, `{}`))

	require.Empty(t, changed)
}

func TestChangedUnreviewedPartsStillOffersThePartsAfterOneThatWouldLoseAnEntry(t *testing.T) {
	t.Parallel()
	policy, ok := WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	original := parsedEffect(t, `{"fooPolicy":{"changed":2},"barPolicy":3}`)
	current := parsedEffect(t, `{"fooPolicy":{"kept":1}}`)
	parts := make([]settingPart, 0, 2)
	for _, name := range []string{"fooPolicy", "barPolicy"} {
		//exhaustruct:ignore // only the part's path, node, effect, and review state matter
		parts = append(parts, settingPart{
			paths:      [][]string{{name}},
			nodes:      []*configdecode.TransferValue{lookupMember(original, name)},
			effect:     harmless,
			unreviewed: true,
		})
	}

	changed := changedUnreviewedParts(policy, parts, original, current, fingerprintOf(t, `{}`))

	require.Len(t, changed, 1)
	require.Equal(t, [][]string{{"barPolicy"}}, changed[0].paths)
}

func TestLeftOutPartsWithoutOfferedKeepsEveryDistinctPart(t *testing.T) {
	t.Parallel()
	//exhaustruct:ignore // only the baseline matters
	comparison := &writeBackComparison{baseline: fingerprintOf(t, `{}`)}
	//exhaustruct:ignore // only the part path and review state matter
	parts := []settingPart{
		{paths: [][]string{{"table", "a"}}, unreviewed: true},
		{paths: [][]string{{"table", "b"}}, unreviewed: true},
	}

	kept := comparison.leftOutPartsWithoutOffered(
		[]string{"table"}, parts, parsedEffect(t, `{"table":{"a":1,"b":2}}`), nil)

	require.Equal(t, [][]string{{"table", "a"}, {"table", "b"}}, kept)
}

func TestSavingLosesATableEntryComparesMembersAtEveryDepth(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		current, candidate string
		want               bool
	}{
		"a member absent above":        {`{"kept":1}`, `{"changed":2}`, true},
		"a member absent at depth":     {`{"nested":{"kept":1}}`, `{"nested":{"changed":2}}`, true},
		"an emptied table":             {`{"kept":1}`, `{}`, true},
		"an emptied table at depth":    {`{"nested":{"kept":1}}`, `{"nested":{}}`, true},
		"a table over a scalar":        {`{"kept":1}`, `"plain"`, true},
		"a table over a list":          {`{"kept":1}`, `[1]`, true},
		"a scalar over a table":        {`{"nested":{"kept":1}}`, `{"nested":"plain"}`, true},
		"only additions":               {`{"kept":1}`, `{"kept":1,"added":2}`, false},
		"only a changed value":         {`{"nested":{"kept":1}}`, `{"nested":{"kept":2}}`, false},
		"a list is saved as one value": {`{"list":[1,2]}`, `{"list":[1]}`, false},
		"a list current holds":         {`{"list":[1,2]}`, `{"list":[1,2,"added"]}`, false},
		"no entry the current holds":   {`{}`, `{"changed":2}`, false},
		"a scalar over an empty table": {`{}`, `"plain"`, false},
		"the current holds a scalar":   {`"plain"`, `{"changed":2}`, false},
		"the current holds a list":     {`[1,2]`, `{"changed":2}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var current, candidate *configdecode.TransferValue
			if test.current != "" {
				current = parsedEffect(t, test.current).Root
			}
			if test.candidate != "" {
				candidate = parsedEffect(t, test.candidate).Root
			}

			require.Equal(t, test.want, savingLosesATableEntry(current, candidate), name)
		})
	}
	require.True(t, savingLosesATableEntry(parsedEffect(t, `{"kept":1}`).Root, nil),
		"a missing candidate loses every entry")
	require.False(t, savingLosesATableEntry(nil, parsedEffect(t, `{}`).Root),
		"a current without a table holds no entry to lose")
	require.False(t, savingLosesATableEntry(nil, nil), "nothing on either side loses nothing")
	require.False(t, savingLosesATableEntry(parsedEffect(t, `{}`).Root, nil),
		"an empty table has no entry a missing candidate could lose")
}

// consentTestPolicy gives the same consent at one path for a write-back
// comparison, without running the policy's other rows.
type consentTestPolicy struct {
	WriteBackPolicy

	path    []string
	consent Consent
}

func (p consentTestPolicy) Consent(
	keyPath []string, _ *configdecode.TransferValue, _ *PolicyContext,
) (Consent, bool) {
	if len(keyPath) != len(p.path) {
		return Consent{}, false
	}
	for index := range keyPath {
		if keyPath[index] != p.path[index] {
			return Consent{}, false
		}
	}
	return p.consent, true
}

func (p consentTestPolicy) Compare([]string) CompareMode { return CompareNone }

func TestWriteBackCollectConsentsSkipsAMCPServerCommandButKeepsLooking(t *testing.T) {
	t.Parallel()
	policy, ok := WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	baselineDocument := parsedEffect(t, `{}`)
	fingerprint, err := FingerprintEffect(policy, baselineDocument)
	require.NoError(t, err)
	candidate := parsedEffect(t, `{"mcp":{"servers":{"tool":{"type":"local",`+
		`"command":["echo","plainword"]}}},"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`)
	comparison := &writeBackComparison{
		policy: policy, baseline: fingerprint, effect: candidate,
		walked: walkedUnit{documentValues: []string{"plainword"}}, file: unitJSONC, current: baselineDocument,
		userPatterns: nil, held: nil, unnamed: 0, consents: nil, leftOut: nil,
	}

	comparison.collectConsents(nil, candidate.Root, candidate)

	require.Len(t, comparison.consents, 1)
	require.Equal(t, []string{"plugins"}, comparison.consents[0].path)
	require.Equal(t, ConsentPlugin, comparison.consents[0].consent.Kind)
}

func TestWriteBackCollectConsentsGatesOnlyLocalMCPCommandConsents(t *testing.T) {
	t.Parallel()
	baselineDocument := parsedEffect(t, `{}`)
	policy, ok := WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	fingerprint, err := FingerprintEffect(policy, baselineDocument)
	require.NoError(t, err)
	candidate := parsedEffect(t,
		`{"mcp":{"servers":{"tool":{"type":"local","command":["echo","plainword"]}}}}`)
	comparison := &writeBackComparison{
		policy: consentTestPolicy{
			WriteBackPolicy: nil, path: []string{"mcp"},
			consent: Consent{
				Kind: ConsentMCP, Provider: "", Host: "", Integration: "", EnvVar: "",
			},
		},
		baseline: fingerprint, effect: candidate,
		walked: walkedUnit{documentValues: []string{"plainword"}}, file: unitJSONC, current: baselineDocument,
		userPatterns: nil, held: nil, unnamed: 0, consents: nil, leftOut: nil,
	}

	comparison.collectConsents(nil, candidate.Root, candidate)

	require.Len(t, comparison.consents, 1)
	require.Equal(t, []string{"mcp"}, comparison.consents[0].path)
	require.Equal(t, ConsentMCP, comparison.consents[0].consent.Kind)
}

func TestConsentedWholeGroupMatchesEveryWholeGroupConsentKind(t *testing.T) {
	t.Parallel()
	for _, kind := range []ConsentKind{ConsentMCP, ConsentMCPCommand, ConsentPlugin, ConsentGroup} {
		comparison := &writeBackComparison{
			policy: nil, baseline: nil, effect: nil,
			walked: walkedUnit{}, file: "", current: nil,
			userPatterns: nil, held: nil, unnamed: 0,
			consents: []consentAt{{
				path:    []string{"a"},
				consent: Consent{Kind: kind, Provider: "", Host: "", Integration: "", EnvVar: ""},
			}},
			leftOut: nil,
		}
		require.True(t, comparison.consentedWholeGroup([]string{"a"}), kind)
		require.False(t, comparison.consentedWholeGroup([]string{"b"}), kind)
	}
	comparison := &writeBackComparison{
		policy: nil, baseline: nil, effect: nil,
		walked: walkedUnit{}, file: "", current: nil,
		userPatterns: nil, held: nil, unnamed: 0,
		consents: []consentAt{{
			path:    []string{"a"},
			consent: Consent{Kind: ConsentProvider, Provider: "anthropic"},
		}},
		leftOut: nil,
	}
	require.False(t, comparison.consentedWholeGroup([]string{"a"}),
		"a provider consent does not save its entry whole")
}

// TestWriteBackNeedsConsentDropsAGroupConsentItsWordingCannotShow pins the
// wording guard inside needsConsent: the change is a real one beside the
// baseline, so only the wording decides, and a consent naming a value the walk
// classified as a credential asks nothing.
func TestWriteBackNeedsConsentDropsAGroupConsentItsWordingCannotShow(t *testing.T) {
	t.Parallel()
	//exhaustruct:ignore // the decision itself reads baseline and walked
	comparison := &writeBackComparison{
		policy: nil, baseline: fingerprintOf(t, `{"permission":{"bash":"ask"}}`), effect: nil,
		walked: walkedUnit{documentValues: []string{"sk-abcdefgh12345678"}}, file: "", current: nil,
		userPatterns: nil, held: nil, unnamed: 0, consents: nil, leftOut: nil,
	}
	node := parsedEffect(t, `{"permission":{"bash":"ask","custom":"allow"}}`).Root.Members[0].Value
	consent := Consent{
		Kind: ConsentGroup, Provider: "", Host: "", Integration: "the permission rules", EnvVar: "",
		Effect: `removes "custom": "sk-abcdefgh12345678"`,
	}

	require.False(t, comparison.needsConsent(consent, []string{"permission"}, node),
		"a consent whose wording names a credential of the unit is not asked")
}

// TestHoldsConsentNamingShowsNothingAUnitClassifiesAsACredential pins both
// wording sides: a consent line's name and its effect are one line a user reads,
// so each of them must be free of a value the walk classified as a credential.
func TestHoldsConsentNamingShowsNothingAUnitClassifiesAsACredential(t *testing.T) {
	t.Parallel()
	//exhaustruct:ignore // only the walk's classified values matter
	unit := &walkedUnit{documentValues: []string{"sk-abcdefgh12345678"}}
	for name, test := range map[string]struct {
		consent Consent
		want    bool
	}{
		"an effect naming one": {
			consent: Consent{
				Kind: ConsentGroup, Provider: "", Host: "", Integration: "the permission rules", EnvVar: "",
				Effect: `adds "sk-abcdefgh12345678"`,
			},
			want: true,
		},
		"a name naming one": {
			consent: Consent{
				Kind: ConsentGroup, Provider: "", Host: "", Integration: "sk-abcdefgh12345678", EnvVar: "",
				Effect: `adds "plain"`,
			},
			want: true,
		},
		"neither side naming one": {
			consent: Consent{
				Kind: ConsentGroup, Provider: "", Host: "", Integration: "the permission rules", EnvVar: "",
				Effect: `adds "plain"`,
			},
			want: false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, test.want, holdsConsentNaming(unit, test.consent), name)
		})
	}
}

// TestConsentedSubtreeDigestsExcuseOnlyWholeGroupsTheBaselineStillHolds pins
// which consents the fixed-path comparison excises through: only a consented
// group whose launch-config value still equals the baseline's names the subtree
// digests, and a consent that does not excuse does not stop later ones.
func TestConsentedSubtreeDigestsExcuseOnlyWholeGroupsTheBaselineStillHolds(t *testing.T) {
	t.Parallel()
	groupConsent := func() Consent {
		//exhaustruct:ignore // the group kind and its empty label suffice
		return Consent{
			Kind:        ConsentGroup,
			Provider:    "",
			Host:        "",
			Integration: "the permission rules",
			EnvVar:      "",
			Effect:      "",
		}
	}
	plainConsent := func() Consent {
		return Consent{Kind: ConsentAPIKey, Provider: "", Host: "", Integration: "", EnvVar: "", Effect: ""}
	}
	for name, test := range map[string]struct {
		baseline, current string
		consents          []consentAt
		want              map[string]bool
	}{
		"a group consent whose launch value equals the baseline names its subtree": {
			baseline: `{"g":{"a":1}}`, current: `{"g":{"a":1}}`,
			consents: []consentAt{{
				path: []string{"g"}, consent: groupConsent(),
			}},
			want: map[string]bool{pathDigest([]string{"g"}): true, pathDigest([]string{"g", "a"}): true},
		},
		"a consent of no group kind excuses nothing": {
			baseline: `{"g":{"a":1}}`, current: `{"g":{"a":1}}`,
			consents: []consentAt{{
				path: []string{"g"}, consent: plainConsent(),
			}},
			want: map[string]bool{},
		},
		"a group consent whose launch value moved on excuses nothing": {
			baseline: `{"g":{"a":1}}`, current: `{"g":{"a":1,"b":2}}`,
			consents: []consentAt{{
				path: []string{"g"}, consent: groupConsent(),
			}},
			want: map[string]bool{},
		},
		"a consent of no group kind does not stop later consents": {
			baseline: `{"a":1,"g":{"y":2}}`, current: `{"a":1,"g":{"y":2}}`,
			consents: []consentAt{
				{path: []string{"a"}, consent: plainConsent()},
				{path: []string{"g"}, consent: groupConsent()},
			},
			want: map[string]bool{pathDigest([]string{"g"}): true, pathDigest([]string{"g", "y"}): true},
		},
		"a group consent that excuses nothing does not stop later consents": {
			baseline: `{"g":{"a":1},"h":{"y":1}}`, current: `{"g":{"a":1,"b":2},"h":{"y":1}}`,
			consents: []consentAt{
				{path: []string{"g"}, consent: groupConsent()},
				{path: []string{"h"}, consent: groupConsent()},
			},
			want: map[string]bool{pathDigest([]string{"h"}): true, pathDigest([]string{"h", "y"}): true},
		},
		"a group consent for a path neither the baseline nor the launch config holds": {
			baseline: `{"g":{"a":1}}`, current: `{"g":{"a":1}}`,
			consents: []consentAt{{
				path: []string{"zz"}, consent: groupConsent(),
			}},
			want: map[string]bool{},
		},
		"no launch config at all": {
			baseline: `{"g":{"a":1}}`, current: "",
			consents: []consentAt{{
				path: []string{"g"}, consent: groupConsent(),
			}},
			want: map[string]bool{},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var current *configdecode.TransferDocument
			if test.current != "" {
				current = parsedEffect(t, test.current)
			}
			//exhaustruct:ignore // only the consents, baseline, and current matter
			comparison := &writeBackComparison{
				policy: nil, baseline: fingerprintOf(t, test.baseline), effect: nil,
				walked: walkedUnit{}, file: "", current: current,
				userPatterns: nil, held: nil, unnamed: 0, consents: test.consents, leftOut: nil,
			}

			if diff := cmp.Diff(test.want, comparison.consentedSubtreeDigests()); diff != "" {
				t.Errorf("subtree digests mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestWriteBackLocalMCPCwdAndEnvironmentConsentAndRefusals(t *testing.T) {
	t.Parallel()
	const server = `{"type":"local","command":["echo","ok"],"cwd":".",` +
		`"environment":{"LOG_LEVEL":"info","MCP_API_KEY":"{env:MCP_API_KEY}"}}`
	const document = `{"mcp":{"servers":{"tool":` + server + `}}}`
	added := writeBackOf(t, `{}`, document)
	require.Empty(t, added.Refusals)
	require.Equal(t, [][]string{{"mcp"}}, added.Changes)
	require.Equal(t, []Consent{{
		Kind: ConsentMCPCommand, Provider: "", Host: "", EnvVar: "",
		Integration: "echo ok (cwd: .; environment: LOG_LEVEL=info, MCP_API_KEY from {env:MCP_API_KEY})",
	}}, added.Consents)

	for name, test := range map[string]struct{ baseline, candidate string }{
		"added environment entry": {
			document,
			strings.Replace(document, `"LOG_LEVEL":"info"`, `"LOG_LEVEL":"info","EXTRA":"/opt/lib"`, 1),
		},
		"changed environment value": {
			document,
			strings.Replace(document, `"LOG_LEVEL":"info"`, `"LOG_LEVEL":"debug"`, 1),
		},
		"removed environment entry": {
			document,
			strings.Replace(document, `"LOG_LEVEL":"info",`, ``, 1),
		},
		"removed environment table": {
			document,
			strings.Replace(document, `,"environment":{"LOG_LEVEL":"info","MCP_API_KEY":"{env:MCP_API_KEY}"}`, ``, 1),
		},
		"changed cwd": {
			document,
			strings.Replace(document, `"cwd":"."`, `"cwd":"./sub"`, 1),
		},
		"removed cwd": {
			document,
			strings.Replace(document, `"cwd":".",`, ``, 1),
		},
		"added cwd": {
			`{"mcp":{"servers":{"tool":{"type":"local","command":["echo","ok"]}}}}`,
			`{"mcp":{"servers":{"tool":{"type":"local","command":["echo","ok"],"cwd":"."}}}}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := writeBackOf(t, test.baseline, test.candidate)
			require.Contains(t, refusalReasons(result), ReasonWriteBackChanged)
			require.Empty(t, result.Consents)
			require.Empty(t, writtenEffect(t, result))
		})
	}
}

func TestWriteBackRefusesALocalMCPCwdOutsideTheWorkspace(t *testing.T) {
	t.Parallel()
	for _, cwd := range []string{"..", "x/..", "/tmp/x", "~", "$HOME/x", "/etc"} {
		candidate := `{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],"cwd":` +
			strconv.Quote(cwd) + `}}}}`
		result := writeBackOf(t, `{}`, candidate)
		require.Equal(t, []TransferReason{ReasonValueOutsideDomain}, refusalReasons(result), cwd)
		require.Equal(t, "names a file outside the sandbox", result.Refusals[0].Refusal.Meaning, cwd)
		require.Empty(t, result.Consents, cwd)
	}
}

func TestWriteBackRefusesALocalMCPDollarEnvironmentReference(t *testing.T) {
	t.Parallel()
	candidate := `{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],` +
		`"environment":{"LOG_LEVEL":"${LOG_LEVEL}"}}}}}`
	result := writeBackOf(t, `{}`, candidate)

	require.Equal(t, []TransferReason{ReasonUnauthorizedReference}, refusalReasons(result))
	require.Contains(t, result.Refusals[0].Refusal.Meaning, "`{env:NAME}`")
	require.Empty(t, result.Consents)
	require.Empty(t, writtenEffect(t, result))
}

func TestWriteBackRefusesALocalMCPEnvironmentCredentialAndNeverPrintsIt(t *testing.T) {
	t.Parallel()
	const secret = "sk-live-abc123def456"
	candidate := `{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],` +
		`"environment":{"MCP_API_KEY":"` + secret + `"}}}}}`
	result := writeBackOf(t, `{}`, candidate)

	require.Contains(t, refusalReasons(result), ReasonExcludedPath)
	require.Empty(t, result.Consents)
	require.NotContains(t, writtenEffect(t, result), secret)
	require.NotContains(t, strings.Join(result.LeftOut, " "), secret)
	for _, setting := range result.Settings {
		require.NotContains(t, setting.Shown+setting.Value, secret)
	}
	require.NotContains(t, transferRefusalText(result.Refusals), secret)
}

func TestWriteBackRefusesALocalMCPEnvironmentDetailItCannotShowWhole(t *testing.T) {
	t.Parallel()
	candidate := `{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],` +
		`"environment":{"SERVICE_URL":"https://example.com/` + strings.Repeat("x", 201) + `"}}}}}`
	result := writeBackOf(t, `{}`, candidate)

	require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(result))
	require.Empty(t, result.Consents)
	require.Empty(t, writtenEffect(t, result))
}

func transferRefusalText(refusals []UnitRefusal) string {
	var parts []string
	for _, refusal := range refusals {
		parts = append(parts, Render(refusal.File, "opencode2", TransferWriteBack, []TransferRefusal{refusal.Refusal}))
	}
	return strings.Join(parts, "\n")
}
