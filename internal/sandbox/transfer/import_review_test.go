package transfer

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/keypattern"
)

// review is the import review of a unit of files for the policy, with the
// settings at leftOut switched off.
func review(t *testing.T, policy TransferPolicy, files []UnitFile, leftOut ...int) ImportReview {
	t.Helper()
	return ReviewImport(UnitWalkRequest{
		Policy: policy, Direction: TransferSeed, Files: files, Shared: seedShared(), Adjust: nil,
	}, leftOut)
}

func claudeSettings(content string) []UnitFile {
	return []UnitFile{{Path: ".claude/settings.json", Content: []byte(content)}}
}

func codexConfigFile(content string) []UnitFile {
	return []UnitFile{{Path: ".codex/config.toml", Content: []byte(content)}}
}

// settingNamed returns the index of the setting whose paths spell name.
func settingNamed(t *testing.T, review ImportReview, name string) int {
	t.Helper()
	for index, setting := range review.Settings {
		var paths []string
		for _, path := range setting.Paths {
			paths = append(paths, strings.Join(path, "."))
		}
		if strings.Join(paths, "+") == name {
			return index
		}
	}
	require.Failf(t, "no such setting", "%s", name)
	return -1
}

func namedSetting(t *testing.T, result ImportReview, name string) ImportSetting {
	t.Helper()
	return result.Settings[settingNamed(t, result, name)]
}

func TestReviewImportListsEverySettingWithItsAdvice(t *testing.T) {
	t.Parallel()
	result := review(t, claudeCodeTransferPolicy(), claudeSettings(
		`{"model":"opus","permissions":{"deny":["a"],"defaultMode":"bypassPermissions"},"fooPolicy":true}`))

	require.Empty(t, result.Refusals)
	require.Len(t, result.Settings, 4)
	model := namedSetting(t, result, "model")
	require.Equal(t, ".claude/settings.json", model.File)
	require.Equal(t, AdviseTakeOver, model.Advice)
	require.Empty(t, model.LeftOutWarning)
	require.Nil(t, model.Refusal)
	deny := namedSetting(t, result, "permissions.deny")
	require.Equal(t, AdviseTakeOver, deny.Advice)
	require.Equal(t, restrictionMissing, deny.LeftOutWarning)
	require.NotEmpty(t, deny.Reason)
	require.Equal(t, AdviseNothing, namedSetting(t, result, "fooPolicy").Advice)
}

func TestReviewImportMarksWhatIsRefusedInAnyCase(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		policy  TransferPolicy
		files   []UnitFile
		refused string
		kept    string
	}{
		"a credential helper": {
			claudeCodeTransferPolicy(), claudeSettings(`{"apiKeyHelper":"x","model":"opus"}`),
			"apiKeyHelper", "model",
		},
		"custom headers below a divided table": {
			claudeCodeTransferPolicy(), claudeSettings(`{"env":{"ANTHROPIC_CUSTOM_HEADERS":"a: b","FOO":"1"}}`),
			"env.ANTHROPIC_CUSTOM_HEADERS", "env.FOO",
		},
		"a provider with headers": {
			codexTransferPolicy(), codexConfigFile(
				"model = \"m\"\n[model_providers.acme]\nbase_url = \"https://llm.example.com\"\n" +
					"[model_providers.acme.http_headers]\nx = \"y\"\n"),
			"model_providers.acme", "model",
		},
		"an unknown setting holding a secret": {
			claudeCodeTransferPolicy(), claudeSettings(`{"foo":{"apiKey":"abc123def456"},"model":"opus"}`),
			"foo", "model",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := review(t, test.policy, test.files)

			require.Empty(t, result.Refusals)
			require.NotNil(t, namedSetting(t, result, test.refused).Refusal)
			require.Nil(t, namedSetting(t, result, test.kept).Refusal)
			require.Nil(t, namedSetting(t, result, test.kept).Invalid)
		})
	}
}

func TestReviewImportRefusesAUnitAsAWhole(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		files  []UnitFile
		reason TransferReason
	}{
		"a file that does not parse": {
			[]UnitFile{{Path: unitJSON, Content: []byte(`{`)}}, ReasonInvalidSyntax,
		},
		"both spellings of a pair": {
			[]UnitFile{
				{Path: unitJSON, Content: []byte(`{"plugin":[]}`)},
				{Path: unitJSONC, Content: []byte(`{"plugins":[]}`)},
			},
			ReasonAmbiguousDocument,
		},
		"a file the transfer never copies that does not parse": {
			[]UnitFile{{Path: unitConfig, Content: []byte(`{`)}}, ReasonInvalidSyntax,
		},
		"an MCP server split between two files": {
			[]UnitFile{
				{Path: unitJSON, Content: []byte(`{"mcp":{"jira":{"url":"u"}}}`)},
				{Path: unitJSONC, Content: []byte(`{"mcp":{"jira":{"url":"v"}}}`)},
			},
			ReasonSplitMCPServer,
		},
		"one setting in two files": {
			[]UnitFile{
				{Path: unitJSON, Content: []byte(`{"share":"manual"}`)},
				{Path: unitJSONC, Content: []byte(`{"share":"manual"}`)},
			},
			ReasonAmbiguousDocument,
		},
		"a root that is no table": {
			[]UnitFile{{Path: unitJSON, Content: []byte(`[]`)}}, ReasonValueOutsideDomain,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := review(t, opencode2TransferPolicy(), test.files)

			require.NotEmpty(t, result.Refusals)
			require.Equal(t, test.reason, result.Refusals[0].Refusal.Reason)
		})
	}
}

const codexWithProvider = "model_provider = \"acme\"\n[model_providers.acme]\nbase_url = \"https://llm.example.com\"\n"

func TestReviewImportNamesWhatASettingCannotStayWithout(t *testing.T) {
	t.Parallel()
	complete := review(t, codexTransferPolicy(), codexConfigFile(codexWithProvider))
	require.Nil(t, namedSetting(t, complete, "model_provider").Invalid)
	provider := settingNamed(t, complete, "model_providers.acme")

	result := review(t, codexTransferPolicy(), codexConfigFile(codexWithProvider), provider)

	dependent := namedSetting(t, result, "model_provider")
	require.NotNil(t, dependent.Invalid)
	require.Equal(t, []int{provider}, dependent.Needs)
	require.Nil(t, result.Settings[provider].Invalid, "a left-out setting is not judged")
}

func TestReviewImportNeedsOnlyWhatClearsTheRefusal(t *testing.T) {
	t.Parallel()
	files := codexConfigFile("model = \"m\"\nsandbox_mode = \"read-only\"\n" + codexWithProvider)
	complete := review(t, codexTransferPolicy(), files)
	provider := settingNamed(t, complete, "model_providers.acme")

	result := review(t, codexTransferPolicy(), files, settingNamed(t, complete, "model"), provider)

	require.Equal(t, []int{provider}, namedSetting(t, result, "model_provider").Needs)
	require.Nil(t, namedSetting(t, result, "sandbox_mode").Needs)
	require.Nil(t, namedSetting(t, result, "sandbox_mode").Invalid)
}

func TestReviewImportAttributesARefusalToItsOwnFile(t *testing.T) {
	t.Parallel()
	result := review(t, opencode2TransferPolicy(), []UnitFile{
		{Path: unitConfig, Content: []byte(`{}`)},
		{Path: unitJSON, Content: []byte(`{"foo":{"a":1}}`)},
		{Path: unitJSONC, Content: []byte(`{"foo":{"apiKey":"abc123def456"}}`)},
	})

	require.Empty(t, result.Refusals)
	require.Len(t, result.Settings, 2)
	require.Nil(t, result.Settings[0].Refusal)
	require.NotNil(t, result.Settings[1].Refusal)
}

func TestReviewImportNeedsASettingThatIsRefusedInAnyCase(t *testing.T) {
	t.Parallel()
	result := review(t, codexTransferPolicy(), codexConfigFile(
		codexWithProvider+"[model_providers.acme.http_headers]\nx = \"y\"\n"))

	provider := settingNamed(t, result, "model_providers.acme")
	require.Equal(t, []int{provider}, namedSetting(t, result, "model_provider").Needs)
}

// The effect of a setting is judged against what would be written.
func TestReviewImportJudgesEffectsWithoutWhatIsLeftOut(t *testing.T) {
	t.Parallel()
	files := codexConfigFile("sandbox_mode = \"read-only\"\napproval_policy = \"never\"\n")
	complete := review(t, codexTransferPolicy(), files)
	require.Equal(t, AdviseTakeOver, namedSetting(t, complete, "approval_policy").Advice)

	result := review(t, codexTransferPolicy(), files, settingNamed(t, complete, "sandbox_mode"))

	require.Equal(t, AdviseLeaveOut, namedSetting(t, result, "approval_policy").Advice)
	require.Equal(t, AdviseTakeOver, namedSetting(t, result, "sandbox_mode").Advice,
		"a left-out setting keeps the advice it has when taken")
}

func TestReviewImportNamesTheSettingsThatMentionAServer(t *testing.T) {
	t.Parallel()
	result := review(t, claudeCodeTransferPolicy(), claudeSettings(
		`{"mcpServers":{"jira":{"url":"u"}},"permissions":{"allow":["mcp__jira__get"]}}`))

	require.Equal(t, []int{settingNamed(t, result, "permissions.allow")},
		namedSetting(t, result, "mcpServers.jira").MentionedBy)
}

func TestLeftOutSettingsLeaveEveryFileOfAUnit(t *testing.T) {
	t.Parallel()
	files := []UnitFile{
		{
			Path:    unitJSON,
			Content: []byte(`{"mcp":{"jira":{"url":"u"}},"provider":{"acme":{"name":"A"}},"share":"manual"}`),
		},
		{Path: unitJSONC, Content: []byte(`{"tools":{"jira_search":false}}`)},
		{Path: unitConfig, Content: []byte(`{}`)},
	}
	complete := review(t, opencode2TransferPolicy(), files)
	server := settingNamed(t, complete, "mcp.jira")
	leftOut := review(t, opencode2TransferPolicy(), files, server).LeftOutPaths

	require.Equal(t, map[string][][]string{unitJSON: {{"mcp", "jira"}}}, leftOut)

	shared := seedShared()
	consent, err := keypattern.Compile("tools.**")
	require.NoError(t, err)
	shared.UserPatterns = []keypattern.Pattern{consent}
	walk := WalkUnit(UnitWalkRequest{
		Policy: opencode2TransferPolicy(), Direction: TransferSeed, Files: files, Shared: shared,
		Adjust: nil, LeftOut: leftOut,
	})
	for _, member := range walk.Copied() {
		require.Empty(t, member.Result.Refusals, "a mention of a left-out server stays")
	}
	require.NotContains(t, string(walk.Copied()[0].Result.Content), "mcp", "an emptied table is left out too")
	require.Contains(t, string(walk.Copied()[1].Result.Content), "jira_search")
}

func TestASettingIsNotAcceptedAgainstAProviderLeftOutOfAnotherFile(t *testing.T) {
	t.Parallel()
	files := []UnitFile{
		{Path: unitJSON, Content: []byte(`{"provider":{"acme":{"name":"A","models":{"m":{}}}}}`)},
		{Path: unitJSONC, Content: []byte(`{"model":"acme/m"}`)},
	}
	complete := review(t, opencode2TransferPolicy(), files)
	require.Nil(t, namedSetting(t, complete, "model").Invalid)
	provider := settingNamed(t, complete, "provider.acme")

	result := review(t, opencode2TransferPolicy(), files, provider)

	require.NotNil(t, namedSetting(t, result, "model").Invalid)
	require.Equal(t, []int{provider}, namedSetting(t, result, "model").Needs)
}

func TestReviewImportDoesNotListTheHarnessesOwnState(t *testing.T) {
	t.Parallel()
	result := review(
		t,
		codexTransferPolicy(),
		codexConfigFile("model = \"m\"\n[projects.\"/a\"]\ntrust_level = \"trusted\"\n"),
	)

	require.Len(t, result.Settings, 1)
}

func TestReviewImportNeedsAReviewedPolicy(t *testing.T) {
	t.Parallel()
	result := review(t, tierOnlyPolicy{}, claudeSettings(`{}`))

	require.Empty(t, result.Settings)
	require.Equal(t, ReasonHarnessUnsupported, result.Refusals[0].Refusal.Reason)
}

// A credential of a setting that is left out is replaced nowhere, so no other
// setting may carry it into the sandbox.
func TestALeftOutCredentialDoesNotStayInAnotherSetting(t *testing.T) {
	t.Parallel()
	consent, err := keypattern.Compile("note")
	require.NoError(t, err)
	shared := seedShared()
	shared.UserPatterns = []keypattern.Pattern{consent}
	for name, files := range map[string][]UnitFile{
		"the same file": {{Path: unitJSON, Content: []byte(
			`{"provider":{"acme":{"options":{"apiKey":"opaque-value-1","baseURL":"https://llm.example.com"}}},` +
				`"note":"opaque-value-1"}`)}},
		"another file": {
			{Path: unitJSON, Content: []byte(
				`{"provider":{"acme":{"options":{"apiKey":"opaque-value-1","baseURL":"https://llm.example.com"}}}}`)},
			{Path: unitJSONC, Content: []byte(`{"note":"opaque-value-1"}`)},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			walk := WalkUnit(UnitWalkRequest{
				Policy: opencode2TransferPolicy(), Direction: TransferSeed, Files: files, Shared: shared,
				Adjust: nil, LeftOut: map[string][][]string{unitJSON: {{"provider", "acme"}}},
			})
			for _, member := range walk.Copied() {
				require.Empty(t, member.Result.Refusals)
			}

			require.NotNil(t, walk.Residue())
		})
	}
}

// The credential check needs a walk that passes, which it does only once what
// is refused in any case is out.
func TestReviewImportRefusesACredentialThatStandsInAnotherSetting(t *testing.T) {
	t.Parallel()
	result := review(t, claudeCodeTransferPolicy(), claudeSettings(
		`{"apiKeyHelper":"x","env":{"ANTHROPIC_API_KEY":"opaque-value-1"},"model":"opaque-value-1"}`))

	require.Len(t, result.Refusals, 1)
	require.Equal(t, ".claude/settings.json", result.Refusals[0].File)
}

func TestLeavingOutKeepsTheRestOfATable(t *testing.T) {
	t.Parallel()
	result := Transfer(TransferRequest{
		Path: unitJSON, Policy: opencode2TransferPolicy(), DeclaredEnvVars: map[string][]string{},
		Content: []byte(`{"compaction":{"auto":true,"prune":true},"share":"manual"}`),
		LeftOut: [][]string{{"compaction", "auto"}, {"absent", "setting"}},
	})

	require.Empty(t, result.Refusals)
	require.JSONEq(t, `{"compaction":{"prune":true},"share":"manual"}`, string(result.Content))
}
