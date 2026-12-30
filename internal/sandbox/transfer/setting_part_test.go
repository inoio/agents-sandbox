package transfer

import (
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

	require.Equal(t, []string{"model", "mcp", "snapshot"}, partNames(writeBackParts(opencodePolicy, document)))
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
		partNames(writeBackParts(codexPolicy, document)))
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

	require.Equal(t, []string{"mcpServers.docs", "mcpServers.jira"}, partNames(writeBackParts(claudePolicy, document)))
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
		partNames(writeBackParts(renamedWriteBackPolicy{opencode2Policy: policy}, document)))
}

func TestWriteBackPartsReturnNoneForAPolicyWithoutPartRows(t *testing.T) {
	t.Parallel()
	policy, ok := WriteBackPolicyFor(opencode2PolicyName)
	require.True(t, ok)
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(`{"model":"openai/gpt-4o"}`), 1<<20)
	require.NoError(t, err)

	require.Nil(t, writeBackParts(unpartitionedWriteBackPolicy{WriteBackPolicy: policy}, document))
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
			explained := test.effect != EffectHarmless && test.effect != EffectUndecided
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
