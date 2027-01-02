package transfer

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/modelsdev"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
)

const (
	unreviewedAgents = `"agents":{"review":{"prompt":"{file:./review.md}","options":{"api_token":"abc"}}}`
	plainAgents      = `"agents":{"review":{"prompt":"{file:./review.md}"}}`
	addedServer      = `"mcp":{"servers":{"jira":{"command":["npx","jira"]}}}`
	unreviewedServer = `"mcp":{"servers":{"jira":{"command":["npx","jira"],"environment":{"TOKEN":"tok-AAAAAAAA"}}}}`
)

func TestWriteBackSavesAReviewedChangeBesideUnchangedUnreviewedSettings(t *testing.T) {
	t.Parallel()
	for name, unreviewed := range map[string]string{
		"a subtree with a reference and a secret-like name": unreviewedAgents,
		"a server of a compared group":                      unreviewedServer,
		"a plugin list":                                     `"plugin":["other@1.2.3"]`,
		"a name that reads as a secret":                     `"apiToken":"abc"`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := writeBackOf(t, `{`+unreviewed+`}`, `{`+unreviewed+`,"model":"openai/gpt-4o"}`)

			require.Empty(t, result.Refusals)
			require.Equal(t, [][]string{{"model"}}, result.Changes)
			require.Empty(t, result.LeftOut)
			require.Empty(t, result.Dependent)
			require.Len(t, result.Unreviewed, 1)
			require.NotContains(t, writtenEffect(t, result), "jira")
			require.NotContains(t, writtenEffect(t, result), "prompt")
			require.NotContains(t, writtenEffect(t, result), "abc")
			require.NotContains(t, writtenEffect(t, result), "other@")
		})
	}
}

func TestWriteBackNamesAChangedUnreviewedSettingAndSavesTheRest(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		baseline, candidate, named string
		offered                    bool
	}{
		"added":              {`{}`, `{` + plainAgents + `,"model":"openai/gpt-4o"}`, "agents", true},
		"an added server":    {`{}`, `{` + addedServer + `,"model":"openai/gpt-4o"}`, "mcp.servers.jira", false},
		"changed":            {`{"agents":{}}`, `{` + plainAgents + `,"model":"openai/gpt-4o"}`, "agents", true},
		"a secret-like name": {`{}`, `{"ghp_16C7e42F292c6912E7710c838347Ae178B4a":1,"model":"openai/gpt-4o"}`, "<key 1>", false},
		"control characters": {`{}`, `{"a\u202eb\n":1,"model":"openai/gpt-4o"}`, "<key 1>", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := writeBackOf(t, tc.baseline, tc.candidate)

			require.Empty(t, result.Refusals)
			require.Equal(t, [][]string{{"model"}}, result.Changes)
			if tc.offered {
				setting := settingByPath(result.Settings, tc.named)
				require.NotNil(t, setting)
				require.True(t, setting.Asked)
				require.True(t, setting.Selectable)
				require.Empty(t, result.LeftOut)
				return
			}
			require.Equal(t, []string{tc.named}, result.LeftOut)
		})
	}
}

// A literal under a secret-shaped name keeps its setting from being chosen,
// however short it is.
func TestWriteBackDoesNotOfferAnUnreviewedSettingHoldingAShortCredential(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t, `{}`, `{`+unreviewedAgents+`,"model":"openai/gpt-4o"}`)

	require.Empty(t, result.Refusals)
	setting := settingByPath(result.Settings, "agents")
	require.NotNil(t, setting)
	require.False(t, setting.Selectable)
}

// A compared group is still held as a whole: only its unreviewed settings are
// left out of the comparison.
func TestWriteBackStillRefusesAReviewedChangeInAGroupHoldingAnUnreviewedSetting(t *testing.T) {
	t.Parallel()
	const jira = `"jira":{"command":["npx","jira"]}`
	const context7 = `"context7":{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}`
	for name, tc := range map[string]struct{ baseline, candidate string }{
		"a reviewed server added":   {`{"mcp":{"servers":{` + jira + `}}}`, `{"mcp":{"servers":{` + jira + `,` + context7 + `}}}`},
		"a reviewed server removed": {`{"mcp":{"servers":{` + jira + `,` + context7 + `}}}`, `{"mcp":{"servers":{` + jira + `}}}`},
		"another fixed setting":     {`{}`, `{"mcp":{"servers":{` + jira + `}},"shell":"zsh"}`},
		"the unreviewed one gone":   {`{"mcp":{"servers":{` + jira + `}}}`, `{"mcp":{"servers":{}}}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := writeBackOf(t, tc.baseline, tc.candidate)

			require.Contains(t, refusalReasons(result), ReasonWriteBackChanged)
			require.Nil(t, result.Effect)
		})
	}
}

// listPolicy admits a setting named list as a whole and reviews nothing else.
type listPolicy struct{ tierOnlyPolicy }

func (listPolicy) Decides(path []string, node *configdecode.TransferValue, _ *PolicyContext) Decision {
	if slices.Equal(path, []string{"list"}) &&
		(node.Kind == configdecode.TransferObject || node.Kind == configdecode.TransferArray) {
		return allow()
	}
	return unreviewed()
}

// A setting inside a list has no path of its own, so leaving it out would
// change the list.
func TestTransferSetsAsideNoUnreviewedSettingInsideAList(t *testing.T) {
	t.Parallel()
	transfer := func(content string) TransferResult {
		return Transfer(TransferRequest{
			Path: unitJSONC, Content: []byte(content), Policy: listPolicy{}, Direction: TransferWriteBack,
			SetAsideUnreviewed: true,
		})
	}

	inside := transfer(`{"list":[{"color":"red"}]}`)
	beside := transfer(`{"list":[],"color":"red"}`)

	require.Equal(t, []TransferReason{ReasonUnsupportedPath}, reasons(inside.Refusals))
	require.Empty(t, inside.SetAside)
	require.Empty(t, beside.Refusals)
	require.Equal(t, [][]string{{"color"}}, beside.SetAside)
	require.JSONEq(t, `{"list":[]}`, string(beside.Content))
}

func TestWriteBackWithholdsAChangeThatDependsOnAnUnreviewedSetting(t *testing.T) {
	t.Parallel()
	const redirect = `"api":"https://other.example"`
	for name, tc := range map[string]struct {
		baseline, candidate string
		changes             [][]string
		dependent           []string
	}{
		"a key beside an unchanged redirect": {
			baseline: `{"provider":{"openai":{` + redirect + `}}}`,
			candidate: `{"provider":{"openai":{` + redirect + `,"options":{"apiKey":"sk-abc123def456"}}},` +
				`"compaction":{"auto":true}}`,
			changes:   [][]string{{"compaction", "auto"}},
			dependent: []string{"provider.openai.options.apiKey"},
		},
		"a model of a provider that is not saved whole": {
			baseline: `{}`,
			candidate: `{"provider":{"acme":{` + redirect + `,"models":{"m":{}}}},"model":"acme/m",` +
				`"small_model":"openai/gpt-4o"}`,
			changes:   [][]string{{"small_model"}},
			dependent: []string{"provider.acme.models.m", "model"},
		},
		"a model of a provider with an added redirect": {
			baseline:  `{"provider":{"acme":{"models":{"m":{}}}}}`,
			candidate: `{"provider":{"acme":{"models":{"m":{}},` + redirect + `}},"model":"acme/m"}`,
			dependent: []string{"model"},
		},
		"a model of a provider whose unreviewed setting is unchanged": {
			baseline:  `{"provider":{"acme":{"models":{"m":{}},` + redirect + `}}}`,
			candidate: `{"provider":{"acme":{"models":{"m":{}},` + redirect + `}},"model":"acme/m"}`,
			changes:   [][]string{{"model"}},
		},
		"a key and a model of a provider the native table redirects": {
			baseline: `{"providers":{"openai":{"canonical":"other"}}}`,
			candidate: `{"providers":{"openai":{"canonical":"other",` +
				`"settings":{"apiKey":"sk-abc123def456"}}},"model":"openai/gpt-4o",` +
				`"small_model":"anthropic/claude-fable-5"}`,
			changes:   [][]string{{"small_model"}},
			dependent: []string{"model"},
		},
		"a display name of a provider a nested table redirects": {
			baseline:  `{}`,
			candidate: `{"config":{"providers":{"openai":{}}},"provider":{"openai":{"name":"X"}}}`,
			dependent: []string{"provider.openai.name"},
		},
		"a setting without a provider beside an empty name": {
			baseline: `{}`, candidate: `{"config":{"":1},"compaction":{"auto":true}}`,
			changes: [][]string{{"compaction", "auto"}},
		},
		"a name that mentions a reviewed server that is saved": {
			baseline: `{}`,
			candidate: `{` + unreviewedAgents + `,"mcp":{"servers":{"context7":{"type":"remote",` +
				`"url":"https://mcp.context7.com/mcp","oauth":false}}},"provider":{"acme":{"name":"context7 proxy"}}}`,
			changes: [][]string{{"mcp"}, {"provider", "acme", "name"}},
		},
		"a model a list of an unreviewed setting configures": {
			baseline:  `{}`,
			candidate: `{"overrides":[{"openai":{}}],"model":"openai/gpt-4o"}`,
			dependent: []string{"model"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := writeBackOf(t, tc.baseline, tc.candidate)

			require.Empty(t, result.Refusals)
			require.Equal(t, tc.changes, result.Changes)
			require.Equal(t, tc.dependent, result.Dependent)
		})
	}
}

func TestClaudeWriteBackWithholdsARuleForAServerThatIsLeftOut(t *testing.T) {
	t.Parallel()
	const jira = `"mcpServers":{"jira":{"command":"npx"}}`
	const rules = `"permissions":{"allow":["mcp__jira__search"]}`

	added := claudeWriteBack(t, `{}`, `{`+jira+`,`+rules+`,"theme":"dark"}`)
	held := claudeWriteBack(t, `{`+jira+`}`, `{`+jira+`,`+rules+`,"theme":"dark"}`)
	besideAnother := claudeWriteBack(t, `{`+jira+`}`,
		`{"mcpServers":{"jira":{"command":"npx"},"other":{"command":"x"}},`+rules+`}`)

	hook := claudeWriteBack(t, `{}`, `{"hooks":{"Stop":[]},"permissions":{"allow":["Edit(hooks/x)"]}}`)

	require.Equal(t, [][]string{{"permissions", "allow"}}, hook.Changes, "a top-level setting is no entry a rule names")
	require.Equal(t, [][]string{{"theme"}}, added.Changes)
	require.Equal(t, []string{"permissions.allow"}, added.Dependent)
	require.Equal(t, []string{"mcpServers"}, added.LeftOut)
	require.Equal(t, [][]string{{"permissions", "allow"}, {"theme"}}, held.Changes)
	require.Empty(t, held.Dependent)
	require.Equal(t, [][]string{{"permissions", "allow"}}, besideAnother.Changes, "the server it names is unchanged")
}

func TestCheckSavedRefusesAResultThePolicyRefuses(t *testing.T) {
	t.Parallel()
	key := writeBackOf(t, `{}`, `{"provider":{"openai":{"options":{"apiKey":"sk-abc123def456"}}}}`)
	keyPath := [][]string{{"provider", "openai", "options", "apiKey"}}
	model := writeBackOf(t, `{"provider":{"acme":{"models":{"m":{}}}}}`,
		`{"provider":{"acme":{"models":{"m":{}}}},"model":"acme/m"}`)
	const placeholder = `"options":{"apiKey":"${OPENAI_API_KEY}"}`
	for name, tc := range map[string]struct {
		result  WriteBackResult
		managed string
		changes [][]string
		reason  TransferReason
	}{
		"holds beside an unreviewed setting": {
			result: key, managed: `{"provider":{"openai":{` + placeholder + `}},` + unreviewedAgents + `}`, changes: keyPath,
		},
		"a key beside a redirect the host added": {
			result: key, managed: `{"provider":{"openai":{` + placeholder + `,"api":"https://other.example"}}}`,
			changes: keyPath, reason: ReasonUnsupportedPath,
		},
		"a model whose provider the host redirects": {
			result: model, managed: `{"providers":{"openai":{}},"model":"openai/gpt-4o"}`,
			changes: [][]string{{"model"}}, reason: ReasonUnsupportedPath,
		},
		"a change the result does not hold": {result: model, managed: `{}`, changes: [][]string{{"model"}}},
		"a saved value that is unreviewed where it lands": {
			result: key, managed: `{"agents":{"x":1}}`, changes: [][]string{{"agents", "x"}}, reason: ReasonUnsupportedPath,
		},
		"a placeholder of a secret no change proposes": {
			result: key, managed: `{"provider":{"openai":{` + placeholder + `}}}`, changes: [][]string{{"share"}},
			reason: ReasonDependencyMissing,
		},
		"a model whose provider the host removed": {
			result: model, managed: `{"model":"acme/m"}`, changes: [][]string{{"model"}}, reason: ReasonValueOutsideDomain,
		},
		"a saved group that holds an unreviewed setting": {
			result: key, managed: `{` + unreviewedServer + `}`, changes: [][]string{{"mcp"}}, reason: ReasonUnsupportedPath,
		},
		"both spellings of a setting": {
			result: model, managed: `{"snapshot":true,"snapshots":true}`, changes: nil, reason: ReasonAmbiguousDocument,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// A policy caches what it walked, so parallel cases cannot share one.
			result := tc.result
			policy, ok := WriteBackPolicyFor("opencode2")
			require.True(t, ok)
			result.request.Policy = policy
			refusals := result.CheckSaved([]byte(tc.managed), tc.changes)

			if tc.reason == "" {
				require.Empty(t, refusals)
				return
			}
			require.NotEmpty(t, refusals)
			require.Equal(t, tc.reason, refusals[0].Refusal.Reason)
			if tc.reason == ReasonUnsupportedPath {
				require.Equal(t, besideUnreviewedMeaning, refusals[0].Refusal.Explanation())
			}
		})
	}
}

func TestCheckSavedReadsTheOtherMembersOfTheUnit(t *testing.T) {
	t.Parallel()
	result := writeBackOfUnit(t, `{}`, []UnitFile{
		{Path: unitJSON, Content: []byte(`{"compaction":{"auto":true},"provider":{"acme":{"name":"plainvalue42"}}}`)},
		{Path: unitJSONC, Content: []byte(`{"share":"manual"}`)},
	}, "share")
	require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(result), "share is held")
	result = writeBackOfUnit(t, `{}`, []UnitFile{
		{Path: unitJSON, Content: []byte(`{"compaction":{"auto":true},"provider":{"acme":{"name":"plainvalue42"}}}`)},
		{Path: unitJSONC, Content: []byte(`{"snapshot":true}`)},
	})
	changes := [][]string{{"snapshot"}}

	require.Empty(t, result.CheckSaved([]byte(`{"snapshot":true}`), changes))
	require.Equal(t, []UnitRefusal{
		{
			File: unitJSONC,
			Refusal: TransferRefusal{
				Reason:   ReasonAmbiguousDocument,
				Location: []string{"compaction"},
				Offset:   -1,
			},
			ConflictingFile: unitJSON,
		},
	},
		result.CheckSaved([]byte(`{"snapshot":true,"compaction":{"auto":false}}`), changes))
	want := []UnitRefusal{{
		File: unitJSON,
		Refusal: TransferRefusal{
			Reason:   ReasonExcludedPath,
			Location: []string{"provider", "acme", "name"},
			Offset:   -1,
			Collision: &Collision{
				Member: false, SourceFile: unitJSONC,
				SourcePath: []string{"provider", "openai", "options", "apiKey"},
			},
		},
	}}
	got := result.CheckSaved(
		[]byte(`{"snapshot":true,"provider":{"openai":{"options":{"apiKey":"plainvalue42"}}}}`),
		changes,
	)
	if diff := cmp.Diff(want, got, cmp.AllowUnexported(TransferRefusal{})); diff != "" {
		t.Errorf("saved refusals(-want +got):\n%s", diff)
	}
}

func TestCheckSavedCountsAProposedSecretAsDeclaredForItsHeaders(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		id      string
		baseURL string
		envVar  string
		limited bool
	}{
		"a key limited to headers": {
			id: "openai", baseURL: "https://api.openai.com/v1", envVar: "OPENAI_API_KEY", limited: true,
		},
		"a gateway under a listed id": {
			id: "openai", baseURL: "https://llm.acme.dev/v1", envVar: "OPENAI_API_KEY", limited: false,
		},
		"an unlimited key": {id: "vercel", baseURL: "https://llm.acme.dev", envVar: "VERCEL_API_KEY", limited: false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			provider := `{"provider":{"` + tc.id + `":{"options":{"baseURL":"` + tc.baseURL +
				`","apiKey":"KEY"}}}}`
			result := writeBackOf(t, `{}`, strings.Replace(provider, "KEY", "sk-abc123def456", 1))
			require.Empty(t, result.Refusals)
			require.Equal(t, tc.limited, len(result.Credentials[0].HeaderFields) > 0)

			require.Empty(t, result.CheckSaved(
				[]byte(strings.Replace(provider, "KEY", "${"+tc.envVar+"}", 1)), [][]string{{"provider", tc.id}}))
		})
	}
}

func TestCheckSavedReadsTheDeclarationsBesideTheProposedSecrets(t *testing.T) {
	t.Parallel()
	const (
		reference = `"openrouter":{"options":{"apiKey":"${OPENROUTER_API_KEY}"}}`
		unlimited = `"vercel":{"options":{"baseURL":"https://llm.vercel.dev","apiKey":"VERCEL"}}`
		limited   = `"acme":{"options":{"baseURL":"https://llm.acme.dev","apiKey":"ACME"}}`
		second    = `"beta":{"options":{"baseURL":"https://llm.beta.dev","apiKey":"BETA"}}`
	)
	literals := strings.NewReplacer("VERCEL", "sk-abc123def456", "ACME", "sk-def456abc123", "BETA", "sk-789abc123def")
	placeholders := strings.NewReplacer(
		"VERCEL",
		"${VERCEL_API_KEY}",
		"ACME",
		"${ACME_API_KEY}",
		"BETA",
		"${BETA_API_KEY}",
	)
	content := `{"provider":{` + strings.Join([]string{reference, unlimited, limited, second}, ",") + `}}`
	saved := [][]string{{"provider", "acme"}, {"provider", "beta"}, {"provider", "vercel"}}
	for name, request := range map[string]WriteBackRequest{
		"an unlimited declaration": {DeclaredEnvVars: map[string][]string{"OPENROUTER_API_KEY": {"openrouter.ai"}}},
		"one limited to headers": {HeaderScopes: map[string]envsecret.HeaderScope{
			"OPENROUTER_API_KEY": {Hosts: []string{"openrouter.ai"}, Fields: modelsdev.KeyHeaders()},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			policy, ok := WriteBackPolicyFor("opencode2")
			require.True(t, ok)
			request.Policy = policy
			request.Files = []UnitFile{{Path: unitJSONC, Content: []byte(literals.Replace(content))}}
			request.LiteralPlaceholders = map[string]bool{"OPENROUTER_API_KEY": true}
			result := WriteBack(request)
			require.Empty(t, result.Refusals)
			require.Len(t, result.Credentials, 3)

			require.Empty(t, result.CheckSaved([]byte(placeholders.Replace(content)), saved))
			require.NotEmpty(t, result.CheckSaved([]byte(placeholders.Replace(content)), saved[1:]),
				"the secret of a change that is not saved is not declared")
			withoutFirst := `{"provider":{` + placeholders.Replace(second+","+limited) + `}}`
			require.Empty(t, result.CheckSaved([]byte(withoutFirst), saved[:2]))
		})
	}
}

func TestWriteBackNamesNoSettingAfterACredential(t *testing.T) {
	t.Parallel()
	const key = `{"provider":{"openai":{"options":{"apiKey":"plainvalue42"}}}`
	for name, files := range map[string][]UnitFile{
		"in one file": {{Path: unitJSONC, Content: []byte(key + `,"plainvalue42":true,"x-plainvalue42":{"a":1}}`)}},
		"in another file": {
			{Path: unitJSON, Content: []byte(`{"plainvalue42":true,"x-plainvalue42":{"a":1}}`)},
			{Path: unitJSONC, Content: []byte(key + `}`)},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := writeBackOfUnit(t, `{}`, files)

			require.Empty(t, result.Refusals)
			require.Equal(t, []string{"<key 1>", "<key 2>"}, result.LeftOut)
		})
	}

	refused := writeBackOf(t, `{}`, key+`,"permission":{"plainvalue42":"${X}"}}`)

	require.NotEmpty(t, refused.Refusals)
	require.Equal(t, []string{"permission", "<key 1>"}, refused.Refusals[0].Refusal.Location)
}

func TestWriteBackWithholdsAChangeToAProviderAnUncopiedFileNames(t *testing.T) {
	t.Parallel()
	files := func(uncopied string) []UnitFile {
		return []UnitFile{
			{Path: unitConfig, Content: []byte(uncopied)},
			{Path: unitJSONC, Content: []byte(`{"model":"openai/gpt-4o","compaction":{"auto":true}}`)},
		}
	}

	redirected := writeBackOfUnit(t, `{}`,
		files(`{"providers":{"openai":{"body":{}}}}`))
	other := writeBackOfUnit(t, `{}`, files(`{"providers":{"acme":{},"":{}}}`))

	require.Equal(t, [][]string{{"compaction", "auto"}}, redirected.Changes)
	require.Equal(t, []string{"model"}, redirected.Dependent)
	require.Equal(t, [][]string{{"model"}, {"compaction", "auto"}}, other.Changes)
	require.NotEmpty(t, redirected.CheckSaved([]byte(`{"model":"openai/gpt-4o"}`), [][]string{{"model"}}))
	require.Empty(t, other.CheckSaved([]byte(`{"model":"openai/gpt-4o"}`), [][]string{{"model"}}))
}

func TestClaudeWriteBackSavesASettingThatOnlySharesAServersName(t *testing.T) {
	t.Parallel()
	result := claudeWriteBack(t, `{}`, `{"mcpServers":{"dark":{"command":"helper"}},"theme":"dark"}`)

	require.Equal(t, [][]string{{"theme"}}, result.Changes)
	require.Empty(t, result.Dependent)
}

func TestSetsOrTargetsProvider(t *testing.T) {
	t.Parallel()
	result := writeBackOf(
		t,
		`{}`,
		`{"model":"openai/gpt-4o","compaction":{"auto":true},"provider":{"openai":{"name":"X"}}}`,
	)

	require.True(t, result.SetsOrTargetsProvider([]string{"model"}))
	require.True(t, result.SetsOrTargetsProvider([]string{"provider", "openai", "name"}))
	require.False(t, result.SetsOrTargetsProvider([]string{"compaction", "auto"}))
}

func TestLeftOutEntryNamesAreThoseOfTheLeftOutEntries(t *testing.T) {
	t.Parallel()
	const content = `{"mcp":{"servers":{"kept":{"type":"local"},"odd":{"type":"local"}}}}`
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), len(content))
	require.NoError(t, err)
	policy, ok := WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	comparison := &writeBackComparison{
		policy: policy, effect: document, leftOut: [][]string{{"mcp", "servers", "odd"}},
	}

	require.Equal(t, []string{"odd"}, comparison.leftOutEntryNames())
}

// TestWriteBackWithholdsAChangedV1PermissionRuleNamingALeftOutEntry pins the
// v1 spelling of the permission rows: both spellings name a reviewed setting, so
// a change under `permission` whose value holds the name an entry the walk left
// out is withheld beside it.
func TestWriteBackWithholdsAChangedV1PermissionRuleNamingALeftOutEntry(t *testing.T) {
	t.Parallel()
	policy, ok := WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	effect := parsedEffect(t, `{"mcp":{"servers":{"kept":{"type":"local"},"odd":{"type":"local"}}},`+
		`"permission":{"edit":{"odd":"deny"}}}`)
	//exhaustruct:ignore // the flow reads the policy, effect, walk, and left-out paths
	comparison := &writeBackComparison{
		policy: policy, baseline: nil, effect: effect, walked: walkedUnit{}, file: "", current: nil,
		userPatterns: nil, held: nil, unnamed: 0, consents: nil,
		leftOut: [][]string{{"mcp", "servers", "odd"}},
	}

	kept, dependent := comparison.withoutDependent([][]string{{"permission", "edit"}})

	require.Empty(t, kept, "a changed v1 permission rule naming a left-out entry is withheld")
	if diff := cmp.Diff([][]string{{"permission", "edit"}}, dependent); diff != "" {
		t.Errorf("dependent changes mismatch (-want +got):\n%s", diff)
	}
}

func settingByPath(settings []ImportSetting, path ...string) *ImportSetting {
	for index := range settings {
		if slices.ContainsFunc(settings[index].Paths, func(candidate []string) bool {
			return slices.Equal(candidate, path)
		}) {
			return &settings[index]
		}
	}
	return nil
}

func TestWriteBackOffersChangedUnreviewedSettingsAsTypedLines(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		result   WriteBackResult
		path     []string
		shown    string
		key      string
		value    string
		selectAt WriteBackSelection
	}{
		"opencode2": {
			result: writeBackOf(t, `{}`, `{"fooPolicy":{"a":1},"model":"openai/gpt-4o"}`),
			path:   []string{"fooPolicy"}, shown: "a table with 1 entry", key: "fooPolicy",
			value:    `"a": 1`,
			selectAt: WriteBackSelection{Parts: []PartSelection{{Paths: [][]string{{"fooPolicy"}}}}},
		},
		"claude-code": {
			result: claudeWriteBack(t, `{}`, `{"fooPolicy":{"a":1},"model":"opus"}`),
			path:   []string{"fooPolicy"}, shown: "a table with 1 entry", key: "fooPolicy",
			value:    `"a": 1`,
			selectAt: WriteBackSelection{Parts: []PartSelection{{Paths: [][]string{{"fooPolicy"}}}}},
		},
		"codex": {
			result: codexWriteBack(t, `model = "gpt-5"`, "model = \"gpt-5.6\"\n[fooPolicy]\na = 1\n"),
			path:   []string{"fooPolicy"}, shown: "a table with 1 entry", key: "fooPolicy",
			value:    `"a": 1`,
			selectAt: WriteBackSelection{Parts: []PartSelection{{Paths: [][]string{{"fooPolicy"}}}}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Empty(t, test.result.Refusals)
			setting := settingByPath(test.result.Settings, test.path...)
			require.NotNil(t, setting)
			require.Equal(t, test.key, setting.Name)
			require.Equal(t, test.shown, setting.Shown)
			require.True(t, setting.Asked, "an unreviewed setting is never preselected or taken by Save all")
			require.True(t, setting.Selectable)
			require.Contains(t, setting.Value, test.value)
			require.NotContains(t, test.result.LeftOut, test.key)
		})
	}
}

func TestWriteBackWritesAnUnreviewedSettingOnlyWhenSelected(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		write func(t *testing.T, selected *WriteBackSelection) WriteBackResult
		path  []string
		check func(t *testing.T, result WriteBackResult)
	}{
		"opencode2": {
			write: func(t *testing.T, selected *WriteBackSelection) WriteBackResult {
				return writeBackDeclaringSelection(t, `{}`, []UnitFile{{
					Path: unitJSONC, Content: []byte(`{"fooPolicy":{"a":1},"model":"openai/gpt-4o"}`),
				}}, map[string][]string{"OPENROUTER_API_KEY": {"openrouter.ai"}}, selected)
			},
			path: []string{"fooPolicy"}, check: func(t *testing.T, result WriteBackResult) {
				require.Empty(
					t,
					result.CheckSaved([]byte(`{"fooPolicy":{"a":1},"model":"openai/gpt-4o"}`), result.Changes),
				)
			},
		},
		"claude-code": {
			write: func(t *testing.T, selected *WriteBackSelection) WriteBackResult {
				policy, ok := WriteBackPolicyFor("claude-code")
				require.True(t, ok)
				fingerprint, err := FingerprintEffect(policy, parsedEffect(t, `{}`))
				require.NoError(t, err)
				return WriteBack(WriteBackRequest{
					Policy: policy, Baseline: fingerprint,
					Files: []UnitFile{{
						Path:    claudeSettingsPath,
						Content: []byte(`{"fooPolicy":{"a":1},"model":"opus"}`),
					}},
					SelectedParts: selected,
				})
			},
			path: []string{"fooPolicy"}, check: func(t *testing.T, result WriteBackResult) {
				require.Empty(t, result.CheckSaved([]byte(`{"fooPolicy":{"a":1},"model":"opus"}`), result.Changes))
			},
		},
		"codex": {
			write: func(t *testing.T, selected *WriteBackSelection) WriteBackResult {
				return codexWriteBackSelecting(
					t,
					`model = "gpt-5"`,
					"model = \"gpt-5\"\n[fooPolicy]\na = 1\n",
					selected,
				)
			},
			path: []string{"fooPolicy"}, check: func(t *testing.T, result WriteBackResult) {
				require.Empty(t, result.CheckSaved([]byte("model = \"gpt-5.6\"\n[fooPolicy]\na = 1\n"), result.Changes))
			},
		},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			unselected := test.write(t, &WriteBackSelection{Parts: []PartSelection{}})
			require.Empty(t, unselected.Refusals)
			require.Empty(t, unselected.Changes)

			selected := test.write(t, &WriteBackSelection{Parts: []PartSelection{{Paths: [][]string{test.path}}}})
			require.Empty(t, selected.Refusals)
			require.Contains(t, selected.Changes, test.path)
			require.NotNil(t, lookupMember(selected.Effect, test.path...))
			test.check(t, selected)
		})
	}
}

// TestWriteBackLeavesOutAnUnreviewedChangeThatWouldLoseATableEntry: saving the
// candidate would drop a table entry the current config holds, at any depth,
// so the change is not offered, left out without it, and never displayed.
func TestWriteBackLeavesOutAnUnreviewedChangeThatWouldLoseATableEntry(t *testing.T) {
	t.Parallel()
	const currentOnly = "value-only-the-config-holds"
	for name, test := range map[string]struct{ current, candidate string }{
		"an entry omitted at depth": {
			`{"fooPolicy":{"nested":{"kept":"` + currentOnly + `"}}}`,
			`{"fooPolicy":{"nested":{"changed":2}}}`,
		},
		"an emptied table": {
			`{"fooPolicy":{"kept":"` + currentOnly + `"}}`,
			`{"fooPolicy":{}}`,
		},
		"a table replaced by a scalar": {
			`{"fooPolicy":{"kept":"` + currentOnly + `"}}`,
			`{"fooPolicy":"plain"}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			policy, ok := WriteBackPolicyFor("opencode2")
			require.True(t, ok)
			current := parsedEffect(t, test.current)
			baseline, err := FingerprintEffect(policy, current)
			require.NoError(t, err)
			result := WriteBack(WriteBackRequest{
				Policy: policy, Baseline: baseline, Current: current,
				Files: []UnitFile{{Path: unitJSONC, Content: []byte(test.candidate)}},
			})

			require.Empty(t, result.Refusals)
			require.Empty(t, result.Changes)
			require.Equal(t, []string{"fooPolicy"}, result.LeftOut)
			require.Nil(t, lookupMember(result.Effect, "fooPolicy"))
			require.Nil(t, settingByPath(result.Settings, "fooPolicy"))
			// The displayed value is rendered from the session's document alone,
			// so no entry the current config holds can appear in it.
			for _, setting := range result.Settings {
				require.NotContains(t, setting.Value, currentOnly)
				require.NotContains(t, setting.Shown, currentOnly)
			}
		})
	}
}

// TestWriteBackStillOffersAnUnreviewedChangeThatLosesNoTableEntry: additions,
// changed values, and a shortened list lose no entry, so the line stays offered
// and choosing it saves the candidate whole.
func TestWriteBackStillOffersAnUnreviewedChangeThatLosesNoTableEntry(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ current, candidate, saved string }{
		"additions and changes only": {
			`{"fooPolicy":{"kept":1,"nested":{"kept":2}}}`,
			`{"fooPolicy":{"kept":1,"nested":{"kept":2,"changed":3},"added":4}}`,
			`{"kept":1,"nested":{"kept":2,"changed":3},"added":4}`,
		},
		"a list is saved as one value": {
			`{"fooPolicy":{"list":[1,2]}}`,
			`{"fooPolicy":{"list":[1]}}`,
			`{"list":[1]}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			policy, ok := WriteBackPolicyFor("opencode2")
			require.True(t, ok)
			current := parsedEffect(t, test.current)
			baseline, err := FingerprintEffect(policy, current)
			require.NoError(t, err)
			result := WriteBack(WriteBackRequest{
				Policy: policy, Baseline: baseline, Current: current,
				Files: []UnitFile{{Path: unitJSONC, Content: []byte(test.candidate)}},
				SelectedParts: &WriteBackSelection{Parts: []PartSelection{
					{Paths: [][]string{{"fooPolicy"}}},
				}},
			})

			require.Empty(t, result.Refusals)
			require.Empty(t, result.LeftOut)
			require.Equal(t, [][]string{{"fooPolicy"}}, result.Changes)
			encoded, err := configdecode.Encode(&configdecode.TransferDocument{
				Format: configdecode.FormatJSON,
				Root:   lookupMember(result.Effect, "fooPolicy"),
			})
			require.NoError(t, err)
			require.JSONEq(t, test.saved, string(encoded))
			setting := settingByPath(result.Settings, "fooPolicy")
			require.NotNil(t, setting)
			require.True(t, setting.Selectable)
		})
	}
}

func TestWriteBackNeverOffersAnUnreviewedSettingWithALiteralCredential(t *testing.T) {
	t.Parallel()
	const secret = "sk-ant-api03-unknown-table-secret-123456"
	for name, result := range map[string]WriteBackResult{
		"opencode2":   writeBackOf(t, `{}`, `{"fooPolicy":{"apiKey":"`+secret+`"},"model":"openai/gpt-4o"}`),
		"claude-code": claudeWriteBack(t, `{}`, `{"fooPolicy":{"apiKey":"`+secret+`"},"model":"opus"}`),
		"codex": codexWriteBack(t, `model = "gpt-5"`,
			"model = \"gpt-5.6\"\n[fooPolicy]\napi_key = \""+secret+"\"\n"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Empty(t, result.Refusals)
			setting := settingByPath(result.Settings, "fooPolicy")
			require.NotNil(t, setting)
			require.False(t, setting.Selectable, "a literal credential is never saved")
			require.NotContains(t, setting.Value, secret)
			require.NotContains(t, setting.Shown+setting.Value, secret)
			require.NotContains(t, result.Changes, []string{"fooPolicy"})
			require.Nil(t, lookupMember(result.Effect, "fooPolicy"))
		})
	}
}

func TestWriteBackNeverOffersAnUnreviewedSettingWithANestedCredentialKey(t *testing.T) {
	t.Parallel()
	const password = "ordinarypassword"
	const passwordSetting = `{"password":{"value":"` + password + `"}}`
	for name, result := range map[string]WriteBackResult{
		"opencode2":   writeBackOf(t, `{}`, `{"fooPolicy":`+passwordSetting+`}`),
		"claude-code": claudeWriteBack(t, `{}`, `{"fooPolicy":`+passwordSetting+`}`),
		"codex": codexWriteBack(t, `model = "gpt-5"`,
			"model = \"gpt-5.6\"\n[fooPolicy.password]\nvalue = \""+password+"\"\n"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Empty(t, result.Refusals)
			setting := settingByPath(result.Settings, "fooPolicy")
			if setting != nil {
				require.False(t, setting.Selectable, "a nested credential key is never offered")
				require.NotContains(t, setting.Value, password)
				require.NotContains(t, setting.Shown+setting.Value, password)
			}
			require.NotContains(t, result.Changes, []string{"fooPolicy"})
			require.Nil(t, lookupMember(result.Effect, "fooPolicy"))
		})
	}
}

func TestWriteBackStillOffersAnUnreviewedSettingWhoseCredentialValueIsAReference(t *testing.T) {
	t.Parallel()
	for name, result := range map[string]WriteBackResult{
		"opencode2": writeBackOf(t, `{}`, `{"fooPolicy":{"password":{"value":"${PASSWORD}"}}}`),
		"claude-code": claudeWriteBack(t, `{}`,
			`{"fooPolicy":{"password":{"value":"{env:PASSWORD}"}}}`),
		"codex": codexWriteBack(t, `model = "gpt-5"`,
			"model = \"gpt-5.6\"\n[fooPolicy.password]\nvalue = \"${PASSWORD}\"\n"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Empty(t, result.Refusals)
			setting := settingByPath(result.Settings, "fooPolicy")
			require.NotNil(t, setting)
			require.True(t, setting.Selectable, "a reference is no literal credential")
			require.NotContains(t, result.LeftOut, "fooPolicy")
		})
	}
}

func TestWriteBackChecksANestedPluginsKeyWithoutAPolicyPanic(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		candidate string
		path      []string
	}{
		"under an unreviewed table": {`{"fooPolicy":{"plugins":[]}}`, []string{"fooPolicy"}},
		"under nested agents":       {`{"agents":{"review":{"plugins":[]}}}`, []string{"agents"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := writeBackOf(t, `{}`, test.candidate)
			require.Empty(t, result.Refusals)
			setting := settingByPath(result.Settings, test.path...)
			require.NotNil(t, setting)
			require.True(t, setting.Selectable)
		})
	}
}

func TestWriteBackNamesAnUnreviewedOpenCode2MCPServerInTheGroupedPart(t *testing.T) {
	t.Parallel()
	const candidate = `{"mcp":{"servers":{"docs":{"type":"remote","url":"https://docs.example.com/mcp","oauth":false}}}}`

	result := writeBackOf(t, `{}`, candidate)

	require.Empty(t, result.Refusals)
	require.Empty(t, result.Settings)
	require.Equal(t, []string{"mcp.servers.docs"}, result.LeftOut)
}

func TestClaudeWriteBackWarnsAboutAnExcludedSiblingOfAnOfferedServer(t *testing.T) {
	t.Parallel()
	const candidate = `{"mcpServers":{"remote":{"url":"https://remote.example.com"},` +
		`"cmd":{"command":"npx server"}}}`

	result := claudeWriteBack(t, `{}`, candidate)

	require.Empty(t, result.Refusals)
	setting := settingByPath(result.Settings, "mcpServers", "remote")
	require.NotNil(t, setting)
	require.True(t, setting.Selectable)
	require.Equal(t, []string{"mcpServers.cmd"}, result.LeftOut)
}

func TestWriteBackNeverOffersAnUnreviewedSettingHoldingACredentialHelper(t *testing.T) {
	t.Parallel()
	for name, result := range map[string]WriteBackResult{
		"claude helper key": claudeWriteBack(t, `{}`,
			`{"fooPolicy":{"apiKeyHelper":"/bin/x"}}`),
		"claude MCP header helper": claudeWriteBack(t, `{}`,
			`{"fooPolicy":{"mcpServers":{"docs":{"headersHelper":"/bin/token"}}}}`),
		"opencode2 command identity": writeBackOf(t, `{}`,
			`{"fooPolicy":{"identities":{"acme":{"type":"command","command":["x"]}}}}`),
		"codex MCP header helper": codexWriteBack(t, `model = "gpt-5"`,
			"model = \"gpt-5.6\"\n[fooPolicy.mcp_servers.docs]\nheaders_helper = \"/bin/token\"\n"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Empty(t, result.Refusals)
			setting := settingByPath(result.Settings, "fooPolicy")
			if setting != nil {
				require.False(t, setting.Selectable, "a credential helper cannot be chosen")
			}
			require.NotContains(t, result.Changes, []string{"fooPolicy"})
			require.Nil(t, lookupMember(result.Effect, "fooPolicy"))
		})
	}
}

func TestWriteBackNeverOffersAKnownProgramOrCredentialHelperAsAnUnreviewedSetting(t *testing.T) {
	t.Parallel()
	for name, result := range map[string]WriteBackResult{
		"claude program": claudeWriteBack(t, `{}`, `{"statusLine":{"type":"command","command":"jq -r .model"}}`),
		"codex program": codexWriteBack(t, `model = "gpt-5"`,
			"model = \"gpt-5.6\"\nnotify = [\"say\", \"done\"]\n"),
		"claude credential helper": claudeWriteBack(t, `{}`,
			`{"apiKeyHelper":"/opt/tools/print-key"}`),
		"opencode2 credential helper": writeBackOf(t, `{}`,
			`{"identities":{"acme":{"type":"command","name":"A","command":["x"]}}}`),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Empty(t, result.Refusals)
			for _, path := range [][]string{{"statusLine"}, {"notify"}, {"apiKeyHelper"}, {"identities"}} {
				setting := settingByPath(result.Settings, path...)
				if setting != nil {
					require.False(t, setting.Selectable, "a program or credential helper cannot be chosen")
				}
				require.NotContains(t, result.Changes, path, name)
			}
		})
	}
}

func TestDependsOnUnreviewedIgnoresAnAuthorizationOfAnotherPath(t *testing.T) {
	t.Parallel()
	policy, ok := WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	document := parsedEffect(t, `{"fooPolicy":{"a":1}}`)
	//exhaustruct:ignore // only the unreviewed settings matter
	walked := walkedUnit{unreviewed: [][]string{{"fooPolicy"}}}
	change := []string{"fooPolicy", "a"}

	require.True(t, dependsOnUnreviewed(policy, document, change, walked, [][]string{{"other"}}))
	require.False(t, dependsOnUnreviewed(policy, document, change, walked, [][]string{{"fooPolicy", "a"}}))
}

func TestWriteBackOffersOffListVocabularyValuesAsAskedLines(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		result WriteBackResult
		path   []string
	}{
		"opencode2": {
			result: writeBackOf(t, `{}`, `{"websearch":{"provider":"hunter2"}}`),
			path:   []string{"websearch", "provider"},
		},
		"claude-code": {
			result: claudeWriteBack(t, `{}`, `{"permissions":{"defaultMode":"hunter2"}}`),
			path:   []string{"permissions", "defaultMode"},
		},
		"codex": {
			result: codexWriteBack(t, `model = "gpt-5"`,
				"model = \"gpt-5\"\nmodel_reasoning_summary = \"hunter2\"\n"),
			path: []string{"model_reasoning_summary"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Empty(t, test.result.Refusals)
			require.NotContains(t, test.result.Changes, test.path)
			setting := settingByPath(test.result.Settings, test.path...)
			require.NotNil(t, setting)
			require.True(t, setting.Unreviewed)
			require.True(t, setting.Asked, "Save all never takes an off-list value")
			require.True(t, setting.Selectable)
			require.NotContains(t, setting.Shown, "hunter2")
		})
	}
}
