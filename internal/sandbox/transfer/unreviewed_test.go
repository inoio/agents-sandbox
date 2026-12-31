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
	for name, tc := range map[string]struct{ baseline, candidate, named string }{
		"added":              {`{}`, `{` + unreviewedAgents + `,"model":"openai/gpt-4o"}`, "agents"},
		"an added server":    {`{}`, `{` + addedServer + `,"model":"openai/gpt-4o"}`, "mcp.servers.jira"},
		"changed":            {`{"agents":{}}`, `{` + unreviewedAgents + `,"model":"openai/gpt-4o"}`, "agents"},
		"a secret-like name": {`{}`, `{"ghp_16C7e42F292c6912E7710c838347Ae178B4a":1,"model":"openai/gpt-4o"}`, "<key 1>"},
		"control characters": {`{}`, `{"a\u202eb\n":1,"model":"openai/gpt-4o"}`, "<key 1>"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := writeBackOf(t, tc.baseline, tc.candidate)

			require.Empty(t, result.Refusals)
			require.Equal(t, [][]string{{"model"}}, result.Changes)
			require.Equal(t, []string{tc.named}, result.LeftOut)
		})
	}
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

	refused := writeBackOf(t, `{}`, key+`,"permission":{"plainvalue42":"allow"}}`)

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
