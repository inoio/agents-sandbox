package transfer

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

type unpartitionedWriteBackPolicy struct{ WriteBackPolicy }

type renamedWriteBackPolicy struct{ opencode2Policy }

func (renamedWriteBackPolicy) Name() string { return "other" }

// settingParts are the parts the policy's table divides content into.
func settingParts(t *testing.T, policy, content string) []settingPart {
	t.Helper()
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), 1<<20)
	require.NoError(t, err)
	parts := policyTables()[policy].parts(document)
	for _, part := range parts {
		require.Len(t, part.nodes, len(part.paths), "a part holds the value of each of its paths")
		require.Len(t, part.effects, len(part.paths), "a part holds the effect of each of its paths")
	}
	return parts
}

// partNames spells each part as its dotted paths, joined by "+".
func partNames(parts []settingPart) []string {
	names := []string{}
	for _, part := range parts {
		var paths []string
		for _, path := range part.paths {
			paths = append(paths, strings.Join(path, "."))
		}
		names = append(names, strings.Join(paths, "+"))
	}
	return names
}

func TestPartsAreTheSmallestSettingsThatAreValidAlone(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		policy  string
		content string
		parts   []string
	}{
		"an empty file": {claudeCodePolicyName, `{}`, []string{}},
		"claude rule lists and mode": {
			claudeCodePolicyName,
			`{"model":"opus","permissions":{"deny":["a","b"],"allow":["c"],"defaultMode":"plan","foo":{"bar":1}}}`,
			[]string{"model", "permissions.deny", "permissions.allow", "permissions.defaultMode", "permissions.foo"},
		},
		"claude key with its base URL": {
			claudeCodePolicyName,
			`{"env":{"ANTHROPIC_API_KEY":"x","FOO":"1","ANTHROPIC_BASE_URL":"https://llm.example.com",` +
				`"ANTHROPIC_AUTH_TOKEN":"y"}}`,
			[]string{"env.ANTHROPIC_API_KEY+env.ANTHROPIC_BASE_URL+env.ANTHROPIC_AUTH_TOKEN", "env.FOO"},
		},
		"claude MCP servers": {
			claudeCodePolicyName, `{"mcpServers":{"docs":{"command":"x","args":["y"]},"jira":{"url":"z"}}}`,
			[]string{"mcpServers.docs", "mcpServers.jira"},
		},
		"claude hooks and an unknown table": {
			claudeCodePolicyName, `{"hooks":{"Stop":[]},"fooPolicy":{"a":{"b":1}}}`, []string{"hooks", "fooPolicy"},
		},
		"empty groups": {
			claudeCodePolicyName, `{"permissions":{},"mcpServers":{},"env":{}}`,
			[]string{"permissions", "mcpServers", "env"},
		},
		"a table where a value belongs": {
			codexPolicyName, `{"approval_policy":{"granular":{"rules":true}},"model":{"a":1}}`,
			[]string{"approval_policy", "model"},
		},
		"codex provider, servers and features": {
			codexPolicyName,
			`{"model_provider":"acme","model_providers":{"acme":{"base_url":"u","foo":{"a":1}},"b":{}},` +
				`"mcp_servers":{"jira":{"command":"x","env":{"A":"b"}}},` +
				`"features":{"goals":true,"hooks":true},"tui":{"theme":"x","foo":1}}`,
			[]string{
				"model_provider", "model_providers.acme", "model_providers.b", "mcp_servers.jira",
				"features.goals", "features.hooks", "tui.theme", "tui.foo",
			},
		},
		"opencode2 provider and model": {
			opencode2PolicyName,
			`{"model":"acme/m","provider":{"acme":{"npm":"x","options":{"baseURL":"u","apiKey":"k"},"models":{"m":{}}}}}`,
			[]string{"model", "provider.acme"},
		},
		"opencode2 permission table": {
			opencode2PolicyName, `{"permission":{"bash":{"git *":"allow"},"edit":"deny"}}`, []string{"permission"},
		},
		"opencode2 permission list": {
			opencode2PolicyName, `{"permissions":[{"action":"shell","resource":"*","effect":"deny"}]}`,
			[]string{"permissions"},
		},
		"opencode2 agents": {
			opencode2PolicyName, `{"agent":{"build":{"permission":{"bash":"deny"},"model":"a/b"}}}`, []string{"agent"},
		},
		"opencode2 MCP servers in both spellings": {
			opencode2PolicyName,
			`{"mcp":{"jira":{"type":"local"},"context7":{"type":"remote"},"servers":{"docs":{"url":"x"},"github":{"url":"y"}}}}`,
			[]string{"mcp.jira", "mcp.context7", "mcp.servers.docs", "mcp.servers.github"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			require.Equal(t, test.parts, partNames(settingParts(t, test.policy, test.content)))
		})
	}
}

func TestWriteBackPartsGroupOpenCode2MCPAsOnePart(t *testing.T) {
	t.Parallel()
	content := `{"model":"openai/gpt-4o","mcp":{"context7":{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false},` +
		`"unknown":{"type":"remote","url":"https://unknown.example"}},` +
		`"snapshot":true}`
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), 1<<20)
	require.NoError(t, err)
	opencodePolicy, ok := WriteBackPolicyFor(opencode2PolicyName)
	require.True(t, ok)

	require.Equal(
		t,
		[]string{"model", "mcp", "snapshot"},
		partNames(writeBackParts(opencodePolicy, document, nil, nil)),
	)
}

func TestWriteBackPartsGroupCodexSecuritySettingsAsOnePart(t *testing.T) {
	t.Parallel()
	content := `{"model":"gpt-5","sandbox_mode":"read-only","approval_policy":"on-request",` +
		`"web_search":"cached","file_opener":"cursor"}`
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), 1<<20)
	require.NoError(t, err)
	codexPolicy, ok := WriteBackPolicyFor(codexPolicyName)
	require.True(t, ok)

	require.Equal(t, []string{"model", "sandbox_mode+approval_policy+web_search", "file_opener"},
		partNames(writeBackParts(codexPolicy, document, nil, nil)))
	require.Equal(t, []string{"model", "sandbox_mode", "approval_policy", "web_search", "file_opener"},
		partNames(settingParts(t, codexPolicyName, content)), "import still reviews them separately")
}

func TestGroupCodexSecurityPartsSkipsAPartThatIsNotOneTopLevelSetting(t *testing.T) {
	t.Parallel()
	grouped := groupCodexSecurityParts([]settingPart{
		{paths: [][]string{{"sandbox_mode"}, {"other"}}},
		{paths: [][]string{{"web_search", "nested"}}},
		{paths: nil},
		{paths: [][]string{{"approval_policy"}}},
	})

	require.Equal(t, []string{"sandbox_mode+other", "web_search.nested", "", "approval_policy"}, partNames(grouped))
}

// codexModelSwitchPart finds the part whose paths hold model_provider in
// parts; nil without one.
func codexModelSwitchPart(parts []settingPart) *settingPart {
	index := slices.IndexFunc(parts, func(part settingPart) bool {
		return slices.ContainsFunc(part.paths, func(path []string) bool {
			return slices.Equal(path, []string{"model_provider"})
		})
	})
	if index < 0 {
		return nil
	}
	return &parts[index]
}

// TestWriteBackPartsGroupCodexModelSwitchWithTheChangedModels pins that a
// switched model_provider is one save part with the models that changed in the
// same session, saved together, and that a model change without a switch keeps
// its part alone.
func TestWriteBackPartsGroupCodexModelSwitchWithTheChangedModels(t *testing.T) {
	t.Parallel()
	policy, ok := WriteBackPolicyFor(codexPolicyName)
	require.True(t, ok)
	const baseline = `{"model":"gpt-5","model_provider":"corp",` +
		`"model_providers":{"corp":{"base_url":"https://llm.corp.example/v1"}}}`
	baselineFingerprint, err := FingerprintEffect(policy, parsedEffect(t, baseline))
	require.NoError(t, err)

	switchCandidate := parsedEffect(
		t,
		strings.Replace(baseline, `"model_provider":"corp"`, `"model_provider":"ollama"`, 1),
	)
	switched := codexModelSwitchPart(writeBackParts(policy, switchCandidate, baselineFingerprint, nil))
	require.NotNil(t, switched)
	require.True(t, switched.savedTogether)
	require.Equal(t, []string{"model_provider"}, partNames([]settingPart{*switched}))

	joinedCandidate := parsedEffect(t, strings.Replace(
		strings.Replace(baseline, `"model_provider":"corp"`, `"model_provider":"ollama"`, 1),
		`"model":"gpt-5"`, `"model":"gpt-5.6"`, 1))
	joinedParts := writeBackParts(policy, joinedCandidate, baselineFingerprint, nil)
	joined := codexModelSwitchPart(joinedParts)
	require.NotNil(t, joined)
	require.True(t, joined.savedTogether)
	require.Equal(t, []string{"model_provider+model", "model_providers.corp"}, partNames(joinedParts))

	modelOnly := writeBackParts(policy, parsedEffect(
		t, strings.Replace(baseline, `"model":"gpt-5"`, `"model":"gpt-5.6"`, 1),
	), baselineFingerprint, nil)
	require.Equal(t, []string{"model", "model_provider", "model_providers.corp"}, partNames(modelOnly))

	unchanged := writeBackParts(policy, parsedEffect(t, baseline), baselineFingerprint, nil)
	switched = codexModelSwitchPart(unchanged)
	require.NotNil(t, switched)
	require.False(t, switched.savedTogether, "no model changed, so nothing joins the part")
}

// TestWriteBackPartsGroupCodexModelSwitchWithTheSwitchPartFirst pins that the
// grouping merges the changed models even when the switch part is the first
// part the merge loop skips, and that a changed setting no model uses stays
// its own part.
func TestWriteBackPartsGroupCodexModelSwitchWithTheSwitchPartFirst(t *testing.T) {
	t.Parallel()
	policy, ok := WriteBackPolicyFor(codexPolicyName)
	require.True(t, ok)
	const baseline = `{"model":"gpt-5","model_provider":"corp",` +
		`"model_providers":{"corp":{"base_url":"https://llm.corp.example/v1"}}}`
	baselineFingerprint, err := FingerprintEffect(policy, parsedEffect(t, baseline))
	require.NoError(t, err)

	candidate := parsedEffect(t, `{"model_provider":"ollama","model":"gpt-5.6",`+
		`"model_reasoning_effort":"high",`+
		`"model_providers":{"corp":{"base_url":"https://llm.corp.example/v1"}}}`)

	grouped := writeBackParts(policy, candidate, baselineFingerprint, nil)

	require.Equal(t,
		[]string{"model_provider+model", "model_reasoning_effort", "model_providers.corp"},
		partNames(grouped))
	switched := codexModelSwitchPart(grouped)
	require.NotNil(t, switched)
	require.True(t, switched.savedTogether)
}

// TestGroupCodexModelSwitchPartsSkipsAMultiPathPart pins that a part already
// holding more than one path is not a switch part, so the grouping leaves it
// alone.
func TestGroupCodexModelSwitchPartsSkipsAMultiPathPart(t *testing.T) {
	t.Parallel()
	document := parsedEffect(t, `{"model_provider":"ollama","model":"gpt-5"}`)
	parts := []settingPart{
		{
			paths: [][]string{{"model_provider"}, {"model"}},
			nodes: []*configdecode.TransferValue{
				lookupMember(document, "model_provider"), lookupMember(document, "model"),
			},
		},
	}

	grouped := groupCodexModelSwitchParts(parts, EffectFingerprint{})

	require.Equal(t, []string{"model_provider+model"}, partNames(grouped))
	require.False(t, grouped[0].savedTogether, "a part that already holds two paths is not a switch part")
}

func TestOfferedPartPathsAndSelectionMatchAJointPartByChangedOrFullPaths(t *testing.T) {
	t.Parallel()
	part := settingPart{paths: [][]string{{"a"}, {"b"}}}
	changes := [][]string{{"a"}}

	require.Equal(t, [][]string{{"a"}}, offeredPartPaths(part, changes))
	require.True(t, WriteBackSelection{Parts: []PartSelection{{Paths: [][]string{{"a"}}}}}.selects(part, changes))
	require.True(
		t,
		WriteBackSelection{Parts: []PartSelection{{Paths: [][]string{{"b"}, {"a"}}}}}.selects(part, changes),
	)
	require.False(t, WriteBackSelection{Parts: []PartSelection{{Paths: [][]string{{"b"}}}}}.selects(part, changes))
	require.False(t, WriteBackSelection{Parts: []PartSelection{{Paths: [][]string{{"a"}, {"b"}}}}}.selects(part, nil))
}

func TestSamePathSetIgnoresOrderAndComparesEveryPath(t *testing.T) {
	t.Parallel()
	require.True(t, samePathSet([][]string{{"b"}, {"a"}}, [][]string{{"a"}, {"b"}}))
	require.True(t, samePathSet([][]string{{"a"}, {"b"}}, [][]string{{"b"}, {"a"}}))
	require.False(t, samePathSet([][]string{{"a"}}, [][]string{{"a"}, {"b"}}))
	require.False(t, samePathSet([][]string{{"a"}, {"a"}}, [][]string{{"a"}, {"b"}}))
}

func TestWriteBackPartsKeepClaudeMCPServersSeparate(t *testing.T) {
	t.Parallel()
	document, err := configdecode.ParseTransfer(
		configdecode.FormatJSON,
		[]byte(`{"mcpServers":{"docs":{"url":"https://docs.example"},"jira":{"url":"https://jira.example"}}}`),
		1<<20,
	)
	require.NoError(t, err)
	claudePolicy, ok := WriteBackPolicyFor("claude-code")
	require.True(t, ok)

	require.Equal(
		t,
		[]string{"mcpServers.docs", "mcpServers.jira"},
		partNames(writeBackParts(claudePolicy, document, nil, nil)),
	)
}

func TestWriteBackPartsDoesNotGroupAnotherPolicyNamedMCP(t *testing.T) {
	t.Parallel()
	policy, ok := opencode2TransferPolicy().(opencode2Policy)
	require.True(t, ok)
	content := `{"mcp":{"one":{"type":"remote","url":"https://one.example"},` +
		`"two":{"type":"remote","url":"https://two.example"}}}`
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), 1<<20)
	require.NoError(t, err)

	require.Equal(t, []string{"mcp.one", "mcp.two"},
		partNames(writeBackParts(renamedWriteBackPolicy{opencode2Policy: policy}, document, nil, nil)))
}

func TestWriteBackPartsReturnNoneForAPolicyWithoutPartRows(t *testing.T) {
	t.Parallel()
	policy, ok := WriteBackPolicyFor(opencode2PolicyName)
	require.True(t, ok)
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(`{"model":"openai/gpt-4o"}`), 1<<20)
	require.NoError(t, err)

	require.Nil(t, writeBackParts(unpartitionedWriteBackPolicy{WriteBackPolicy: policy}, document, nil, nil))
}

func TestAPathNoRowMatchesIsOnePartAlsoAboveADeeperRow(t *testing.T) {
	t.Parallel()
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(`{"a":{"b":1,"c":2}}`), 1<<20)
	require.NoError(t, err)
	table := rowTable{rows: []policyRow{row(nil, named("a"), named("b"))}}

	require.True(t, table.decidingRow([]string{"a"}).deeper)
	require.Equal(t, []string{"a"}, partNames(table.parts(document)))
}

func TestAPartStatesOneEffectForAllItHolds(t *testing.T) {
	t.Parallel()
	const context7 = `{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}`
	const github = `{"type":"remote","url":"https://api.githubcopilot.com/mcp/","oauth":false,` +
		`"headers":{"Authorization":"Bearer x"}}`
	for name, test := range map[string]struct {
		policy    string
		content   string
		effect    EffectKind
		recommend ImportAdvice
	}{
		"reviewed provider": {
			opencode2PolicyName, `{"provider":{"anthropic":{"options":{"baseURL":"https://api.anthropic.com","apiKey":"k"}}}}`,
			EffectHarmless, AdviseTakeOver,
		},
		"provider with an unreviewed option": {
			opencode2PolicyName, `{"provider":{"anthropic":{"options":{"foo":1,"baseURL":"https://api.anthropic.com"}}}}`,
			EffectUndecided, AdviseNothing,
		},
		"codex provider": {
			codexPolicyName, `{"model_providers":{"openrouter":{"base_url":"https://openrouter.ai/api/v1"}}}`, EffectHarmless, AdviseTakeOver,
		},
		"codex provider with an unreviewed option": {
			codexPolicyName, `{"model_providers":{"acme":{"foo":1}}}`, EffectUndecided, AdviseNothing,
		},
		"permission block that only restricts": {
			opencode2PolicyName, `{"permission":{"*":"deny","bash":{"git *":"ask"}}}`, EffectRestricts, AdviseTakeOver,
		},
		"permission block with an allow rule": {
			opencode2PolicyName, `{"permission":{"bash":{"*":"deny","git *":"allow"},"edit":"deny"}}`,
			EffectLoosens, AdviseTakeOver,
		},
		"permission list that only restricts": {
			opencode2PolicyName, `{"permissions":[{"action":"shell","resource":"*","effect":"deny"},` +
				`{"action":"shell","resource":"ls","effect":"ask"}]}`,
			EffectRestricts, AdviseTakeOver,
		},
		"permission list with an allow rule": {
			opencode2PolicyName, `{"permissions":[{"action":"shell","resource":"*","effect":"allow"},` +
				`{"action":"shell","resource":"rm *","effect":"deny"}]}`,
			EffectLoosens, AdviseTakeOver,
		},
		"permission list with an unknown effect": {
			opencode2PolicyName, `{"permissions":[{"action":"shell","resource":"*","effect":"someday"},` +
				`{"action":"shell","resource":"*","effect":"allow"}]}`,
			EffectUndecided, AdviseNothing,
		},
		"empty permission block": {opencode2PolicyName, `{"permission":{}}`, EffectHarmless, AdviseTakeOver},
		"claude key and base URL": {
			claudeCodePolicyName, `{"env":{"ANTHROPIC_API_KEY":"x","ANTHROPIC_BASE_URL":"https://api.anthropic.com"}}`,
			EffectHarmless, AdviseTakeOver,
		},

		"claude local server": {
			claudeCodePolicyName, `{"mcpServers":{"a":{"command":"npx","args":["x"]}}}`, EffectRunsProgram, AdviseLeaveOut,
		},
		"claude remote server": {
			claudeCodePolicyName, `{"mcpServers":{"a":{"type":"http","url":"u"}}}`, EffectUndecided, AdviseNothing,
		},
		"claude remote server with a header command": {
			claudeCodePolicyName, `{"mcpServers":{"a":{"type":"http","url":"u","headersHelper":"x"}}}`,
			EffectRunsProgram, AdviseLeaveOut,
		},
		"codex local server": {
			codexPolicyName, `{"mcp_servers":{"a":{"command":"npx"}}}`, EffectRunsProgram, AdviseLeaveOut,
		},
		"codex remote server": {
			codexPolicyName, `{"mcp_servers":{"a":{"url":"u","tools":{"command":{"approval_mode":"auto"}}}}}`,
			EffectUndecided, AdviseNothing,
		},
		"codex remote server with a header command": {
			codexPolicyName, `{"mcp_servers":{"a":{"url":"u","http_headers_helper":"x"}}}`,
			EffectRunsProgram, AdviseLeaveOut,
		},
		"opencode2 local server": {
			opencode2PolicyName, `{"mcp":{"a":{"type":"local","command":["npx"]}}}`, EffectRunsProgram, AdviseLeaveOut,
		},
		"opencode2 local server, native spelling": {
			opencode2PolicyName, `{"mcp":{"servers":{"a":{"type":"local","command":["npx"]}}}}`,
			EffectRunsProgram, AdviseLeaveOut,
		},
		"opencode2 remote server": {
			opencode2PolicyName, `{"mcp":{"a":{"type":"remote","url":"u"}}}`, EffectUndecided, AdviseNothing,
		},
		"opencode2 local server under a reviewed name": {
			opencode2PolicyName, `{"mcp":{"context7":{"type":"local","command":["npx"]}}}`,
			EffectRunsProgram, AdviseLeaveOut,
		},
		"opencode2 reviewed server": {
			opencode2PolicyName, `{"mcp":{"context7":` + context7 + `}}`, EffectHarmless, AdviseTakeOver,
		},
		"opencode2 reviewed server with a token": {
			opencode2PolicyName, `{"mcp":{"servers":{"github":` + github + `}}}`, EffectHarmless, AdviseTakeOver,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			parts := settingParts(t, test.policy, test.content)

			require.Len(t, parts, 1)
			require.Equal(t, test.effect, parts[0].effect.kind)
			require.Equal(t, test.recommend, parts[0].effect.recommendation())
			explained := test.effect != EffectHarmless &&
				(test.effect != EffectUndecided || parts[0].effect.askAlways)
			require.Equal(t, explained, parts[0].effect.reason != "")
		})
	}
}

func TestLeavingAPartOutWarnsWhatIsThenMissing(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		policy  string
		content string
		warning string
	}{
		"harmless setting": {claudeCodePolicyName, `{"model":"opus"}`, ""},
		"allow rules":      {claudeCodePolicyName, `{"permissions":{"allow":["Bash(ls)"]}}`, ""},
		"deny rules":       {claudeCodePolicyName, `{"permissions":{"deny":["Bash(ls)"]}}`, restrictionMissing},
		"mode that restricts": {
			claudeCodePolicyName, `{"permissions":{"defaultMode":"plan"}}`, restrictionMissing,
		},
		"program":         {claudeCodePolicyName, `{"statusLine":{"command":"x"}}`, ""},
		"unknown setting": {claudeCodePolicyName, `{"fooPolicy":true}`, restrictionMaybeMissing},
		"remote MCP server": {
			claudeCodePolicyName, `{"mcpServers":{"a":{"url":"u"}}}`, restrictionMaybeMissing,
		},
		"local MCP server": {claudeCodePolicyName, `{"mcpServers":{"a":{"command":"x"}}}`, ""},
		"reviewed provider": {
			codexPolicyName, `{"model_providers":{"openrouter":{"base_url":"https://openrouter.ai/api/v1"}}}`, "",
		},
		"provider with an unreviewed option": {
			codexPolicyName, `{"model_providers":{"acme":{"foo":1}}}`, restrictionMaybeMissing,
		},
		"block with allow and deny": {
			opencode2PolicyName, `{"permission":{"edit":"deny","bash":"allow"}}`, restrictionMissing,
		},
		"block with allow rules only": {opencode2PolicyName, `{"permission":{"bash":"allow"}}`, ""},
		"agents":                      {opencode2PolicyName, `{"agent":{"a":{}}}`, restrictionMaybeMissing},
		"formatters off":              {opencode2PolicyName, `{"formatter":false}`, restrictionMissing},
		"formatters on":               {opencode2PolicyName, `{"formatter":true}`, ""},
		"automations off":             {opencode2PolicyName, `{"automations":false}`, restrictionMissing},
		"automations on":              {opencode2PolicyName, `{"automations":true}`, ""},
		"formatter table that switches one off": {
			opencode2PolicyName, `{"formatter":{"prettier":{"disabled":true}}}`, formatterMayRun,
		},
		"formatter table that only adds": {
			opencode2PolicyName, `{"formatter":{"prettier":{"command":["x"]}}}`, restrictionMaybeMissing,
		},
		"plugin list": {opencode2PolicyName, `{"plugin":["x"]}`, ""},
		"plugin list that switches one off": {
			opencode2PolicyName, `{"plugins":["x","-y"]}`, pluginMayRun,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			parts := settingParts(t, test.policy, test.content)

			require.Len(t, parts, 1)
			require.Equal(t, test.warning, parts[0].leftOut)
		})
	}
}

// mentions names the parts that mention the server parts[0] configures.
func mentions(policy string, parts []settingPart) []string {
	found, _ := PolicyFor(policy)
	var mentioning []settingPart
	for _, index := range parts[0].mentionedBy(found, parts) {
		mentioning = append(mentioning, parts[index])
	}
	return partNames(mentioning)
}

func TestPartsThatMentionAnMCPServerAreNamed(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		policy  string
		content string
		// parts[0] is the part to leave out
		mentions []string
	}{
		"permission pattern": {
			opencode2PolicyName,
			`{"mcp":{"jira":{"url":"u"}},"permission":{"jira_*":"deny"},"tools":{"jira_search":false},"agent":{}}`,
			[]string{"permission", "tools"},
		},
		"native spelling": {
			opencode2PolicyName, `{"mcp":{"servers":{"jira":{"url":"u"}}},"permission":{"jira_*":"deny"}}`,
			[]string{"permission"},
		},
		"reviewed server": {
			opencode2PolicyName, `{"mcp":{"github":{"url":"u"}},"permission":{"github_*":"ask"}}`,
			[]string{"permission"},
		},
		"claude rule": {
			claudeCodePolicyName, `{"mcpServers":{"jira":{"url":"u"}},"permissions":{"allow":["mcp__jira__get"]}}`,
			[]string{"permissions.allow"},
		},
		"codex unreviewed setting": {
			codexPolicyName, `{"mcp_servers":{"jira":{"url":"u"}},"foo":["jira"]}`, []string{"foo"},
		},
		"a key below a divided table": {
			codexPolicyName, `{"mcp_servers":{"jira":{"url":"u"}},"features":{"jira_search":false}}`,
			[]string{"features.jira_search"},
		},
		"another codex server whose name holds it": {
			codexPolicyName, `{"mcp_servers":{"jira":{"url":"u"},"jira-cloud":{"url":"u"}}}`, []string{},
		},
		"another server whose name holds it": {
			claudeCodePolicyName, `{"mcpServers":{"jira":{"url":"u"},"jira-cloud":{"url":"u"}}}`,
			[]string{"mcpServers.jira-cloud"},
		},
		"a reviewed codex provider id in an undecided part": {
			codexPolicyName, `{"mcp_servers":{"jira":{"url":"u"}},"model_providers":{"jira-cloud":{"foo":1}}}`,
			[]string{},
		},
		"a harmless setting the omission check reads": {
			claudeCodePolicyName, `{"mcpServers":{"jira":{"url":"u"}},"model":"jira"}`, []string{"model"},
		},
		"its own entry and a reviewed codex setting": {
			codexPolicyName, `{"mcp_servers":{"jira":{"command":"jira"}},"model":"jira"}`, []string{},
		},
		"a part that is no server but below a table": {
			claudeCodePolicyName, `{"permissions":{"deny":["a"]},"mcpServers":{"deny-x":{"url":"u"}}}`, []string{},
		},
		"a part that is no server": {
			codexPolicyName, `{"model_providers":{"jira":{}},"foo":"jira"}`, []string{},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			parts := settingParts(t, test.policy, test.content)

			require.Equal(t, test.mentions, mentions(test.policy, parts))
		})
	}
}

// A unit's files are divided one by one, so a server may be mentioned in
// another file and have an entry there too.
func TestMentionsAreFoundAcrossTheFilesOfAUnit(t *testing.T) {
	t.Parallel()
	first := settingParts(t, opencode2PolicyName, `{"mcp":{"jira":{"command":["jira"]}}}`)
	second := settingParts(t, opencode2PolicyName, `{"mcp":{"jira":{"cwd":"/jira"}},"permission":{"jira_*":"ask"}}`)

	require.Equal(t, []string{"permission"}, mentions(opencode2PolicyName, append(first, second...)))
}

func TestGroupClaudeNewProviderPartsKeepsTheProviderAndModelTogether(t *testing.T) {
	t.Parallel()
	empty := EffectFingerprint{}
	for name, test := range map[string]struct {
		content string
		parts   []string
		saved   bool
	}{
		"model first": {
			content: `{"model":"opus","env":{"ANTHROPIC_API_KEY":"x"}}`,
			parts:   []string{"env.ANTHROPIC_API_KEY+model"},
			saved:   true,
		},
		"env first": {
			content: `{"env":{"ANTHROPIC_API_KEY":"x"},"model":"opus"}`,
			parts:   []string{"env.ANTHROPIC_API_KEY+model"},
			saved:   true,
		},
		"key without model": {
			content: `{"theme":"dark","env":{"ANTHROPIC_API_KEY":"x"}}`,
			parts:   []string{"theme", "env.ANTHROPIC_API_KEY"},
			saved:   true,
		},
		"base url alone": {
			content: `{"env":{"ANTHROPIC_BASE_URL":"https://llm.example.com"}}`,
			parts:   []string{"env.ANTHROPIC_BASE_URL"},
			saved:   false,
		},
		"model alone": {
			content: `{"model":"opus"}`,
			parts:   []string{"model"},
			saved:   false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			document, err := configdecode.ParseTransfer(
				configdecode.FormatJSON, []byte(test.content), 1<<20,
			)
			require.NoError(t, err)
			parts := claudeCodeTable.parts(document)
			grouped := groupClaudeNewProviderParts(parts, document, empty, nil)
			require.Equal(t, test.parts, partNames(grouped))
			if test.saved {
				require.True(t, grouped[len(grouped)-1].savedTogether)
			} else {
				for _, part := range grouped {
					require.False(t, part.savedTogether)
				}
			}
		})
	}
	document, err := configdecode.ParseTransfer(
		configdecode.FormatJSON, []byte(`{"model":"opus","env":{"ANTHROPIC_API_KEY":"x"}}`), 1<<20,
	)
	require.NoError(t, err)
	baseline, err := FingerprintEffect(claudeCodePolicy{}, parsedEffect(t, `{"env":{"ANTHROPIC_API_KEY":"old"}}`))
	require.NoError(t, err)
	require.Equal(t, []string{"model", "env.ANTHROPIC_API_KEY"},
		partNames(groupClaudeNewProviderParts(
			claudeCodeTable.parts(document), document, baseline, nil,
		)))
	current := parsedEffect(t, `{"env":{"ANTHROPIC_API_KEY":"old"}}`)
	require.Equal(t, []string{"model", "env.ANTHROPIC_API_KEY"},
		partNames(groupClaudeNewProviderParts(
			claudeCodeTable.parts(document), document, empty, current,
		)))
	modelOnly := groupClaudeNewProviderParts(
		[]settingPart{{paths: [][]string{{"model"}}}}, document, empty, nil,
	)
	require.Equal(t, []string{"model"}, partNames(modelOnly))
	require.False(t, modelOnly[0].savedTogether)
	multiPathModel := []settingPart{
		{paths: [][]string{{"env", keyAnthropicAPIKey}}},
		{paths: [][]string{{"model"}, {"extra"}}},
	}
	grouped := groupClaudeNewProviderParts(multiPathModel, document, empty, nil)
	require.Equal(t, []string{"env.ANTHROPIC_API_KEY", "model+extra"},
		partNames(grouped), "a multi-path part whose first path is model is not the model part")
}

func TestClaudeProviderPartMatchesOnlyProviderSettings(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		paths [][]string
		want  bool
	}{
		"api key":      {[][]string{{"env", keyAnthropicAPIKey}}, true},
		"auth token":   {[][]string{{"env", keyAnthropicAuthToken}}, true},
		"base url":     {[][]string{{"env", keyAnthropicBaseURL}}, true},
		"other env":    {[][]string{{"env", "OTHER"}}, false},
		"wrong prefix": {[][]string{{"other", keyAnthropicAPIKey}}, false},
		"wrong depth":  {[][]string{{"env"}}, false},
		"deeper":       {[][]string{{"env", keyAnthropicAPIKey, "x"}}, false},
		"empty":        {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, test.want, claudeProviderPart(settingPart{paths: test.paths}))
		})
	}
}

func TestGroupCodexNewProviderPartsMergesTheProviderItsModelSelectorAndModels(t *testing.T) {
	t.Parallel()
	const content = `{"model":"m","review_model":"r","model_provider":"corp","file_opener":"vscode",` +
		`"model_providers":{"corp":{"base_url":"https://llm.corp.example/v1"}}}`
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), 1<<20)
	require.NoError(t, err)
	grouped := groupCodexNewProviderParts(codexTable.parts(document), document, EffectFingerprint{}, nil)

	require.Equal(t, []string{
		"file_opener",
		"model_providers.corp+model+review_model+model_provider",
	}, partNames(grouped))
	require.True(t, grouped[1].savedTogether)

	baseline, err := FingerprintEffect(codexPolicy{}, document)
	require.NoError(t, err)
	require.Equal(t, []string{"model", "review_model", "model_provider", "file_opener", "model_providers.corp"},
		partNames(groupCodexNewProviderParts(codexTable.parts(document), document, baseline, nil)))

	current := parsedEffect(t, `{"model_providers":{"corp":{}}}`)
	require.Equal(t, []string{"model", "review_model", "model_provider", "file_opener", "model_providers.corp"},
		partNames(groupCodexNewProviderParts(codexTable.parts(document), document, EffectFingerprint{}, current)))
}

func TestGroupCodexNewProviderPartsHandlesAnUnselectedOrMalformedProvider(t *testing.T) {
	t.Parallel()
	document, err := configdecode.ParseTransfer(
		configdecode.FormatJSON,
		[]byte(`{"model":"m","model_provider":"other","model_providers":{"corp":{"base_url":"u"}}}`),
		1<<20,
	)
	require.NoError(t, err)
	parts := codexTable.parts(document)
	grouped := groupCodexNewProviderParts(parts, document, EffectFingerprint{}, nil)
	require.Equal(t, []string{"model", "model_provider", "model_providers.corp"}, partNames(grouped))
	require.True(t, grouped[2].savedTogether, "the new provider's entry is still saved whole")

	malformed, err := configdecode.ParseTransfer(
		configdecode.FormatJSON,
		[]byte(`{"model_provider":1,"model_providers":{"1":{"base_url":"u"}}}`),
		1<<20,
	)
	require.NoError(t, err)
	require.Equal(t, []string{"model_provider", "model_providers.1"},
		partNames(groupCodexNewProviderParts(codexTable.parts(malformed), malformed, EffectFingerprint{}, nil)))
}

func TestCodexNewProviderPrimarySkipsOtherParts(t *testing.T) {
	t.Parallel()
	document := parsedEffect(t, `{
		"model_provider":"corp",
		"model_providers":{"corp":{"base_url":"u"}}
	}`)
	parts := []settingPart{
		{paths: [][]string{{"model"}}},
		{paths: [][]string{{"other", "corp"}}},
		{paths: [][]string{{"model_providers", "corp", "x"}}},
		{paths: [][]string{{"model_providers", "corp"}}},
	}
	primary := codexNewProviderPrimary(parts, document, EffectFingerprint{}, nil)
	require.Equal(t, 3, primary)
	require.True(t, parts[3].savedTogether)
	for index := range 3 {
		require.False(t, parts[index].savedTogether)
	}
	existing := EffectFingerprint{}
	existing[pathDigest([]string{"model_providers", "corp"})] = FingerprintEntry{Value: "x"}
	require.Equal(t, -1, codexNewProviderPrimary(parts, document, existing, nil))
	require.Equal(t, -1, codexNewProviderPrimary(
		parts, document, EffectFingerprint{}, parsedEffect(t, `{"model_providers":{"corp":{}}}`),
	))
}

func TestCodexMergedProviderPartMergesOnlyModelParts(t *testing.T) {
	t.Parallel()
	provider := settingPart{paths: [][]string{{"model_providers", "corp"}}}
	parts := []settingPart{
		provider,
		{paths: [][]string{{"model"}}},
		{paths: [][]string{{"review_model"}}},
		{paths: [][]string{{"model_provider"}}},
		{paths: [][]string{{"file_opener"}}},
	}
	merged, consumed := codexMergedProviderPart(parts, 0)
	require.Equal(
		t,
		[]string{"model_providers.corp+model+review_model+model_provider"},
		partNames([]settingPart{merged}),
	)
	require.Equal(t, map[int]bool{1: true, 2: true, 3: true}, consumed)
}

func TestCodexModelUsingProviderMatchesOnlySingleModelParts(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		paths [][]string
		want  bool
	}{
		"model provider": {[][]string{{"model_provider"}}, true},
		"model":          {[][]string{{"model"}}, true},
		"review model":   {[][]string{{"review_model"}}, true},
		"other":          {[][]string{{"file_opener"}}, false},
		"nested":         {[][]string{{"model", "name"}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, test.want, codexModelUsingProvider(settingPart{paths: test.paths}))
		})
	}
}

func TestGroupCodexNewProviderPartsHandlesAprimaryAtTheFirstIndex(t *testing.T) {
	t.Parallel()
	document := parsedEffect(t, `{"model":"m","model_provider":"corp","model_providers":{"corp":{}}}`)
	parts := []settingPart{
		{paths: [][]string{{"model_providers", "corp"}}},
		{paths: [][]string{{"model_provider"}}},
		{paths: [][]string{{"model"}}},
	}
	grouped := groupCodexNewProviderParts(parts, document, EffectFingerprint{}, nil)
	require.Equal(t, []string{"model_providers.corp+model_provider+model"}, partNames(grouped))
	require.True(t, grouped[0].savedTogether)
}

func TestCodexNewProviderPrimarySkipsAMultiPathPart(t *testing.T) {
	t.Parallel()
	document := parsedEffect(t, `{"model_provider":"corp","model_providers":{"corp":{}}}`)
	parts := []settingPart{
		{paths: [][]string{{"model_providers", "corp"}, {"extra"}}},
	}
	require.Equal(t, -1, codexNewProviderPrimary(parts, document, EffectFingerprint{}, nil))
	require.False(t, parts[0].savedTogether)
}

func TestMergeSettingPartCarriesUnreviewedFromEitherPart(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ target, addition, want bool }{
		"target only":   {true, false, true},
		"addition only": {false, true, true},
		"neither":       {false, false, false},
		"both":          {true, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			//exhaustruct:ignore // only the unreviewed flag matters
			target := settingPart{unreviewed: test.target}
			//exhaustruct:ignore // only the unreviewed flag matters
			addition := settingPart{unreviewed: test.addition}

			mergeSettingPart(&target, addition)

			require.Equal(t, test.want, target.unreviewed)
		})
	}
}
