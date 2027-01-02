package transfer

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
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

func TestReviewImportReportsProviderNameValuesOfTakenSettings(t *testing.T) {
	t.Parallel()
	files := []UnitFile{{Path: unitJSONC, Content: []byte(
		`{"provider":{"lm-studio":{"options":{"baseURL":"http://localhost:1234/v1","apiKey":"lm-studio"}}}}`)}}
	result := review(t, opencode2TransferPolicy(), files)

	require.Empty(t, result.Refusals)
	require.Equal(t, []string{"lm-studio"}, result.PlainTextProviders)

	provider := settingNamed(t, result, "provider.lm-studio")
	left := review(t, opencode2TransferPolicy(), files, provider)
	require.Empty(t, left.Refusals)
	require.Empty(t, left.PlainTextProviders, "a left-out provider keeps no value in plain text")
}

// A left-out provider's key that equals its provider name still stays plain
// text in another setting, so it neither asks nor leaves residue.
func TestReviewImportKeepsAProviderNameValuePlainWhenTheProviderIsLeftOut(t *testing.T) {
	t.Parallel()
	files := []UnitFile{{Path: unitJSONC, Content: []byte(
		`{"provider":{"lm-studio":{"options":{"baseURL":"http://localhost:1234/v1","apiKey":"lm-studio"}}},` +
			`"note":"lm-studio"}`)}}
	complete := review(t, opencode2TransferPolicy(), files)
	provider := settingNamed(t, complete, "provider.lm-studio")

	left := review(t, opencode2TransferPolicy(), files, provider)

	require.Empty(t, left.Refusals)
	require.Empty(t, left.PlainTextCollisions)
}

func TestReviewImportGroupsCollisionsByValueAndHonoursApprovals(t *testing.T) {
	t.Parallel()
	files := []UnitFile{{Path: unitJSONC, Content: []byte(
		`{"provider":{"lm-studio":{"name":"plainvalue42","options":{"baseURL":"http://localhost:1234/v1",` +
			`"apiKey":"plainvalue42"}}},"plainvalue42":"x"}`)}}
	request := UnitWalkRequest{
		Policy: opencode2TransferPolicy(), Direction: TransferSeed, Files: files, Shared: seedShared(),
	}

	result := ReviewImport(request, nil)

	require.Empty(t, result.Refusals)
	require.Empty(t, result.PlainTextProviders)
	require.Len(t, result.PlainTextCollisions, 1)
	collision := result.PlainTextCollisions[0]
	require.Equal(t, "plainvalue42", collision.Value)
	require.Len(t, collision.Occurrences, 2)
	require.Equal(t, []string{"provider", "lm-studio", "name"}, collision.Occurrences[0].QuestionLocation)
	require.Equal(t, []string{"plainvalue42"}, collision.Occurrences[1].QuestionLocation)
	require.True(t, collision.Occurrences[1].Occurrence.Member)
	require.Equal(t, []int{
		settingNamed(t, result, "provider.lm-studio"), settingNamed(t, result, "plainvalue42"),
	}, collision.Settings)

	request.PlainTextApprovals = []PlainTextOccurrence{
		{File: unitJSONC, Path: []string{"provider", "lm-studio", "name"}, Member: false, Value: "plainvalue42"},
		{File: unitJSONC, Path: []string{"plainvalue42"}, Member: true, Value: "plainvalue42"},
	}
	approved := ReviewImport(request, nil)
	require.Empty(t, approved.PlainTextCollisions)
}

func TestReviewImportReportsAShortLeftOutCredentialWholeOnly(t *testing.T) {
	t.Parallel()
	for name, wantCollision := range map[string]bool{"abc": true, "xabcx": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := []UnitFile{{Path: unitJSON, Content: []byte(
				`{"provider":{"acme":{"options":{"baseURL":"https://llm.example.com/v1","apiKey":"abc"}}},` +
					`"note":"` + name + `"}`)}}
			request := UnitWalkRequest{
				Policy: opencode2TransferPolicy(), Direction: TransferSeed, Files: files, Shared: seedShared(),
			}
			provider := settingNamed(t, ReviewImport(request, nil), "provider.acme")

			result := ReviewImport(request, []int{provider})

			require.Empty(t, result.Refusals)
			require.Equal(t, wantCollision, len(result.PlainTextCollisions) > 0)
			if wantCollision {
				require.Equal(t, "abc", result.PlainTextCollisions[0].Value)
				require.Equal(t, []int{settingNamed(t, result, "note")}, result.PlainTextCollisions[0].Settings)
			}
		})
	}
}

func TestReviewImportListsEverySettingWithItsAdvice(t *testing.T) {
	t.Parallel()
	result := review(t, claudeCodeTransferPolicy(), claudeSettings(
		`{"model":"opus","permissions":{"deny":["a"],"defaultMode":"bypassPermissions"},"fooPolicy":true}`))

	require.Empty(t, result.Refusals)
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
	// never needs the user's authorization, so it is theirs to decide.
	require.Equal(t, AdviseNothing, namedSetting(t, complete, "approval_policy").Advice)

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
func TestReviewImportReturnsACredentialThatStandsInAnotherSettingAsCollision(t *testing.T) {
	t.Parallel()
	result := review(t, claudeCodeTransferPolicy(), claudeSettings(
		`{"apiKeyHelper":"x","env":{"ANTHROPIC_API_KEY":"opaque-value-1"},"model":"opaque-value-1"}`))

	require.Empty(t, result.Refusals)
	require.Len(t, result.PlainTextCollisions, 1)
	collision := result.PlainTextCollisions[0]
	require.Equal(t, "opaque-value-1", collision.Value)
	require.Equal(t, []int{settingNamed(t, result, "model")}, collision.Settings)
	require.Len(t, collision.Occurrences, 1)
	require.Equal(t, []string{".claude/settings.json"}, []string{collision.Occurrences[0].Occurrence.File})
	require.Equal(t, []string{"model"}, collision.Occurrences[0].QuestionLocation)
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

// A setting that is left out may hold its credential where the walk refuses it,
// so no copy of that value may stay anywhere else.
func TestARemovedCredentialDoesNotStayInAnotherSetting(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		policy  TransferPolicy
		path    string
		content string
		leftOut []string
	}{
		"a key for an endpoint the walk cannot scope": {
			claudeCodeTransferPolicy(), ".claude/settings.json",
			`{"env":{"ANTHROPIC_BASE_URL":"http://localhost:8080","ANTHROPIC_API_KEY":"opaque-value-1"},` +
				`"model":"opaque-value-1"}`,
			[]string{"env"},
		},
		"a header token of a left-out MCP server": {
			claudeCodeTransferPolicy(), ".claude/settings.json",
			`{"mcpServers":{"jira":{"type":"http","url":"https://jira.example.com",` +
				`"headers":{"Authorization":"Bearer opaque-value-1"}}},"model":"opaque-value-1"}`,
			[]string{"mcpServers", "jira"},
		},
		"a header that names no secret": {
			claudeCodeTransferPolicy(), ".claude/settings.json",
			`{"mcpServers":{"jira":{"url":"u","headers":{"X-Tenant":"opaque-value-1"}}},` +
				`"model":"opaque-value-1"}`,
			[]string{"mcpServers", "jira"},
		},
		"an environment variable that names no secret": {
			claudeCodeTransferPolicy(), ".claude/settings.json",
			`{"mcpServers":{"jira":{"command":"x","env":{"JIRA_PAT":"opaque-value-1"}}},` +
				`"model":"opaque-value-1"}`,
			[]string{"mcpServers", "jira"},
		},
		"the value of a command flag": {
			claudeCodeTransferPolicy(), ".claude/settings.json",
			`{"mcpServers":{"jira":{"command":"x","args":["--token","opaque-value-1"]}},` +
				`"model":"opaque-value-1"}`,
			[]string{"mcpServers", "jira"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			walk := WalkUnit(UnitWalkRequest{
				Policy: test.policy, Direction: TransferSeed,
				Files:  []UnitFile{{Path: test.path, Content: []byte(test.content)}},
				Shared: seedShared(), LeftOut: map[string][][]string{test.path: {test.leftOut}},
			})
			require.True(t, walk.Members[0].Copied)
			require.Empty(t, walk.Members[0].Result.Refusals)

			require.NotNil(t, walk.Residue())
		})
	}
}

// What a removed setting holds besides credentials may well stand elsewhere.
func TestARemovedSettingsOtherValuesMayStay(t *testing.T) {
	t.Parallel()
	walk := WalkUnit(UnitWalkRequest{
		Policy: claudeCodeTransferPolicy(), Direction: TransferSeed, Shared: seedShared(), Adjust: nil,
		Files: []UnitFile{{Path: ".claude/settings.json", Content: []byte(
			`{"mcpServers":{"jira":{"type":"streamable-http","args":["--verbose","claude-opus"],` +
				`"env":{"CLAUDE_MODE":"claude-opus"},"headers":{"Cookie":"claude"}}},"model":"claude-opus"}`)}},
		LeftOut: map[string][][]string{".claude/settings.json": {{"mcpServers", "jira"}}},
	})

	require.True(t, walk.Members[0].Copied)
	require.Empty(t, walk.Members[0].Result.Refusals)
	require.Nil(t, walk.Residue())
}

func TestReviewImportChecksTheSelectionAcrossFiles(t *testing.T) {
	t.Parallel()
	files := []UnitFile{
		{Path: unitJSON, Content: []byte(
			`{"provider":{"acme":{"options":{"apiKey":"opaque-value-1","baseURL":"https://llm.example.com"}}}}`)},
		{Path: unitJSONC, Content: []byte(`{"note":"opaque-value-1"}`)},
	}
	complete := review(t, opencode2TransferPolicy(), files)

	result := review(t, opencode2TransferPolicy(), files, settingNamed(t, complete, "provider.acme"))

	require.Empty(t, result.Refusals)
	require.Len(t, result.PlainTextCollisions, 1)
	require.Equal(t, []int{settingNamed(t, result, "note")}, result.PlainTextCollisions[0].Settings)
	require.Equal(t, []string{unitJSONC}, []string{result.PlainTextCollisions[0].Occurrences[0].Occurrence.File})
}

func TestReviewImportLeavesWhatNeedsConsentUndecided(t *testing.T) {
	t.Parallel()
	result := review(t, codexTransferPolicy(), codexConfigFile(
		"[model_providers.acme]\nname = \"OpenAI\"\nbase_url = \"https://llm.example.com\"\n"))

	require.Equal(t, AdviseNothing, namedSetting(t, result, "model_providers.acme").Advice)
}

func TestReviewImportDoesNotRefuseForASecretTheImportCanOffer(t *testing.T) {
	t.Parallel()
	result := review(t, opencode2TransferPolicy(), []UnitFile{{Path: unitJSON, Content: []byte(
		`{"provider":{"p":{"options":{"apiKey":"{env:P_API_KEY}","baseURL":"https://api.example.com/v1"}}}}`)}})

	require.Empty(t, result.Refusals)
	provider := namedSetting(t, result, "provider.p")
	require.Nil(t, provider.Refusal)
	require.Nil(t, provider.Invalid)
	require.Len(t, provider.Missing, 1)
	require.Equal(t, "P_API_KEY", provider.Missing[0].EnvVar)
	require.Empty(t, result.LeftOutPaths)
}

func TestReviewImportJudgesProviderNamesAcrossTheUnit(t *testing.T) {
	t.Parallel()
	files := []UnitFile{
		{Path: unitJSON, Content: []byte(`{"provider":{"local":{}}}`)},
		{Path: unitJSONC, Content: []byte(`{"enabled_providers":["local"],"websearch":{"provider":"local"}}`)},
	}
	complete := review(t, opencode2TransferPolicy(), files)
	require.Empty(t, complete.Refusals)
	for _, name := range []string{"enabled_providers", "websearch.provider"} {
		setting := namedSetting(t, complete, name)
		require.Nil(t, setting.Refusal, name)
		require.Nil(t, setting.Invalid, name)
		require.Empty(t, setting.Warning, name)
		require.Equal(t, AdviseTakeOver, setting.Advice, name)
	}

	provider := settingNamed(t, complete, "provider.local")
	without := review(t, opencode2TransferPolicy(), files, provider)
	for _, name := range []string{"enabled_providers", "websearch.provider"} {
		setting := namedSetting(t, without, name)
		require.NotEmpty(t, setting.Warning, name)
		require.Equal(t, AdviseNothing, setting.Advice, name)
	}
}

func TestReviewImportOffersUnknownProviderListEntriesWhenTheirProvidersAreLeftOut(t *testing.T) {
	t.Parallel()
	files := []UnitFile{{Path: unitJSON, Content: []byte(
		`{"provider":{"acme":{},"beta":{}},"enabled_providers":["acme","beta"]}`)}}
	complete := review(t, opencode2TransferPolicy(), files)
	acme := settingNamed(t, complete, "provider.acme")
	beta := settingNamed(t, complete, "provider.beta")

	result := review(t, opencode2TransferPolicy(), files, acme, beta)

	setting := namedSetting(t, result, "enabled_providers")
	require.Nil(t, setting.Invalid)
	require.Empty(t, setting.Needs)
	require.Equal(t, AdviseNothing, setting.Advice)
	require.NotEmpty(t, setting.Warning)
}

func TestReviewImportNamesOnlyMentionsThatStay(t *testing.T) {
	t.Parallel()
	files := claudeSettings(`{"mcpServers":{"jira":{"url":"u"}},"permissions":{"allow":["mcp__jira__get"]}}`)
	complete := review(t, claudeCodeTransferPolicy(), files)

	result := review(t, claudeCodeTransferPolicy(), files,
		settingNamed(t, complete, "mcpServers.jira"), settingNamed(t, complete, "permissions.allow"))

	require.Empty(t, namedSetting(t, result, "mcpServers.jira").MentionedBy)
}

func TestLeavingOutThePluginListKeepsItsFingerprint(t *testing.T) {
	t.Parallel()
	content := []byte(`{"plugins":["@fro.bot/opencode-plugin@0.1.0"],"share":"manual"}`)
	document, refusal := parseUnitDocument(UnitFile{Path: unitJSON, Content: content})
	require.Nil(t, refusal)

	result := Transfer(TransferRequest{
		Path: unitJSON, Policy: opencode2TransferPolicy(), DeclaredEnvVars: map[string][]string{}, Content: content,
		LeftOut:      [][]string{{"plugins"}},
		PrunePlugins: PluginSelection{Fingerprint: pluginFingerprint(document), Left: nil},
	})

	require.Empty(t, result.Refusals)
	require.JSONEq(t, `{"share":"manual"}`, string(result.Content))
}

func TestOnlyRemovedValuesThatReadAsCredentialsCount(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		removed, copied string
		path            []string
		counts          bool
	}{
		"eight characters":    {`{"apiKey":"abcdefgh"}`, "abcdefgh", []string{"foo"}, true},
		"seven characters":    {`{"apiKey":"abcdefg"}`, "abcdefg", []string{"foo"}, false},
		"a number":            {`{"apiPin":123456789}`, "123456789", []string{"foo"}, true},
		"a table in a list":   {`{"list":[{"apiKey":"abcdefgh"}]}`, "abcdefgh", []string{"foo"}, true},
		"an entry of a table": {`{"env":{"JIRA_PAT":"abcdefgh"}}`, "abcdefgh", []string{"foo", "env", "JIRA_PAT"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			document, refusal := parseUnitDocument(UnitFile{
				Path: unitJSON, Content: []byte(`{"foo":` + test.removed + `}`),
			})
			require.Nil(t, refusal)

			found := credentialsAt(document, [][]string{test.path})

			require.Equal(t, test.counts, slices.Contains(found, test.copied), "%q", found)
		})
	}
}

func TestReviewImportNamesAMissingSecretOnItsOwnSettingOnly(t *testing.T) {
	t.Parallel()
	result := review(t, opencode2TransferPolicy(), []UnitFile{{Path: unitJSON, Content: []byte(
		`{"provider":{"p":{"options":{"apiKey":"{env:P_API_KEY}","baseURL":"https://api.example.com/v1"}},` +
			`"q":{"name":"Q"},"r":{"options":{"headers":{"x":"y"}}}}}`)}})

	require.Empty(t, result.Refusals)
	require.Len(t, result.Settings, 3)
	require.Len(t, result.Settings[0].Missing, 1)
	require.Empty(t, result.Settings[1].Missing)
	require.NotNil(t, result.Settings[2].Refusal, "a refusal no secret clears stays")
	require.Empty(t, result.Settings[2].Missing)
}

func TestANameValueRecordIsACredential(t *testing.T) {
	t.Parallel()
	for name, value := range map[string]string{"a string": `"plainvalue42"`, "a list": `["plainvalue42"]`} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := review(t, opencode2TransferPolicy(), []UnitFile{
				{Path: unitConfig, Content: []byte(`{"entries":[{"name":"API_KEY","value":` + value + `}]}`)},
				{Path: unitJSON, Content: []byte(`{"provider":{"acme":{"name":"plainvalue42"}}}`)},
			})

			provider := namedSetting(t, result, "provider.acme")
			require.NotContains(t, provider.Name+provider.Shown+provider.Value, "plainvalue42")
			require.Empty(t, result.Refusals)
			require.Len(t, result.PlainTextCollisions, 1)
			require.Equal(t, "plainvalue42", result.PlainTextCollisions[0].Value)
			require.Contains(t, result.PlainTextCollisions[0].Settings, settingNamed(t, result, "provider.acme"))
		})
	}
}

func TestOnlyTheValueOfASecretNamedRecordCounts(t *testing.T) {
	t.Parallel()
	document, refusal := parseUnitDocument(UnitFile{Path: unitJSON, Content: []byte(`{"records":[` +
		`{"name":"LOG_LEVEL","value":"verbose-output"},` +
		`{"name":"API_KEY","note":"unrelated-note","value":{"a":"first-value","b":"second-value",` +
		`"c":["third-value","fourth-value"]}}]}`)})
	require.Nil(t, refusal)

	found := credentialsAt(document, [][]string{{"records"}})

	require.Subset(t, found, []string{"first-value", "second-value", "third-value", "fourth-value"})
	require.NotContains(t, found, "verbose-output")
	require.NotContains(t, found, "unrelated-note")
}

// A part such as env.JIRA_PAT is removed on its own, without its table.
func TestARemovedEntryIsReadByItsTable(t *testing.T) {
	t.Parallel()
	document, refusal := parseUnitDocument(UnitFile{
		Path: unitJSON, Content: []byte(`{"env":{"JIRA_PAT":"abcdefgh"}}`),
	})
	require.Nil(t, refusal)

	require.Equal(t, []string{"abcdefgh"}, credentialsAt(document, [][]string{{"env", "JIRA_PAT"}}))
}

// A header may wrap its token in pairs, so each pair's value is searched for.
func TestARemovedPairValueDoesNotStayInAnotherSetting(t *testing.T) {
	t.Parallel()
	for name, header := range map[string]string{
		"a cookie":           "session=opaque-value-1",
		"among other pairs":  "a=1; session=opaque-value-1; b=2",
		"a quoted value":     `session=\"opaque-value-1\"`,
		"comma-separated":    "Digest user=x,response=opaque-value-1,qop=auth",
		"query-like entries": "a=1&session=opaque-value-1&b=2",
		"space-separated":    "Digest user=x response=opaque-value-1 qop=auth",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			document, refusal := parseUnitDocument(UnitFile{
				Path: unitJSON, Content: []byte(`{"headers":{"Cookie":"` + header + `"}}`),
			})
			require.Nil(t, refusal)

			require.Contains(t, credentialsAt(document, [][]string{{"headers"}}), "opaque-value-1")
		})
	}
}

// A credential helper names the program that yields the credential, and a
// restriction may name that program too.
func TestACredentialHelpersProgramPathIsNoCredential(t *testing.T) {
	t.Parallel()
	for _, key := range claudeOmittableTopLevel {
		for name, command := range map[string]string{
			"a program":                 "/opt/tools/print-key",
			"below the home directory":  "~/.claude/print-key.sh",
			"run by an interpreter":     "bash /opt/tools/print-key",
			"a program with a variable": "/opt/tools/print-key ${PROFILE}",
		} {
			t.Run(key+", "+name, func(t *testing.T) {
				t.Parallel()
				result := review(t, claudeCodeTransferPolicy(), claudeSettings(
					`{"`+key+`":"`+command+`","permissions":{"deny":["Bash(/opt/tools/print-key)",`+
						`"Read(~/.claude/print-key.sh)"]}}`))

				require.Empty(t, result.Refusals)
			})
		}
	}
}

// What a helper's command holds besides paths is still a credential.
func TestACredentialHelpersLiteralStillCounts(t *testing.T) {
	t.Parallel()
	for name, command := range map[string]string{
		"a bare literal":      "opaque-value-1",
		"an argument":         "echo opaque-value-1",
		"a flag's value":      "/opt/tools/print-key --token=opaque-value-1",
		"a base64-like value": "/opaque-value-1",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			document, refusal := parseUnitDocument(UnitFile{
				Path: unitJSON, Content: []byte(`{"apiKeyHelper":"` + command + `"}`),
			})
			require.Nil(t, refusal)

			found := credentialsAt(document, [][]string{{"apiKeyHelper"}})

			require.True(t, slices.ContainsFunc(found, func(value string) bool {
				return strings.HasSuffix(value, "opaque-value-1")
			}), "%q", found)
		})
	}
}

// Only a helper's value is read as a command, and a token in a path stays one.
func TestAPathThatMayBeACredentialStillCounts(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ key, value string }{
		"under another secret's name": {"apiKey", "/opt/tools/print-key"},
		"holding a token":             {"apiKeyHelper", "/opt/tools/ghp_abcdefghij0123456789"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			document, refusal := parseUnitDocument(UnitFile{
				Path: unitJSON, Content: []byte(`{"` + test.key + `":"` + test.value + `"}`),
			})
			require.Nil(t, refusal)

			require.Contains(t, credentialsAt(document, [][]string{{test.key}}), test.value)
		})
	}
}

func TestRefusedWithoutReportsAUnitRefusalFromAFileThatNoLongerParses(t *testing.T) {
	t.Parallel()
	//exhaustruct:ignore // only the request matters
	unit := importUnit{request: UnitWalkRequest{
		Policy: claudeCodeTransferPolicy(), Direction: TransferSeed,
		Files:  []UnitFile{{Path: claudeSettingsPath, Content: []byte("{")}},
		Shared: seedShared(),
	}}

	_, refusals, _, _ := unit.refusedWithout(map[int]bool{})

	require.Len(t, refusals, 1)
	require.Equal(t, ReasonInvalidSyntax, refusals[0].Refusal.Reason)
}

func TestPlainTextCollisionsShownInTheQuestionKeepOtherCredentialsHidden(t *testing.T) {
	t.Parallel()
	//exhaustruct:ignore // only the request policy matters
	u := &importUnit{request: UnitWalkRequest{Policy: nil}}
	raw := []PlainTextCollision{{
		Occurrence: PlainTextOccurrence{
			File: "settings.json", Path: []string{"plainvalue42", "othervalue99"}, Member: false, Value: "plainvalue42",
		},
		SourceFile: "settings.json", SourcePath: []string{"provider", "x", "options", "apiKey"},
		Value: "plainvalue42",
	}}

	groups := u.plainTextCollisions(raw, []string{"plainvalue42", "othervalue99"}, nil)

	require.Len(t, groups, 1)
	occurrence := groups[0].Occurrences[0]
	if diff := cmp.Diff([]string{"<key 1>", "<key 2>"}, occurrence.Location); diff != "" {
		t.Errorf("location (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string{"plainvalue42", "<key 1>"}, occurrence.QuestionLocation); diff != "" {
		t.Errorf("question location (-want +got):\n%s", diff)
	}
}

func TestPlainTextCollisionsKeepDistinctValuesInSeparateGroups(t *testing.T) {
	t.Parallel()
	//exhaustruct:ignore // only the request policy matters
	u := &importUnit{request: UnitWalkRequest{Policy: nil}}
	raw := []PlainTextCollision{
		{
			Occurrence: PlainTextOccurrence{File: "settings.json", Path: []string{"a"}, Value: "plainvalue42"},
			SourceFile: "settings.json", SourcePath: []string{"s"}, Value: "plainvalue42",
		},
		{
			Occurrence: PlainTextOccurrence{File: "settings.json", Path: []string{"b"}, Value: "othervalue99"},
			SourceFile: "settings.json", SourcePath: []string{"s"}, Value: "othervalue99",
		},
	}

	groups := u.plainTextCollisions(raw, nil, nil)

	require.Len(t, groups, 2)
	if diff := cmp.Diff(
		[]string{"plainvalue42", "othervalue99"}, []string{groups[0].Value, groups[1].Value},
	); diff != "" {
		t.Errorf("group values (-want +got):\n%s", diff)
	}
}

func TestPlainTextCollisionsRecordOnlySettingsThatStayInTheSameFile(t *testing.T) {
	t.Parallel()
	raw := []PlainTextCollision{
		{
			Occurrence: PlainTextOccurrence{
				File:  "settings.json",
				Path:  []string{"collidingvalue"},
				Value: "collidingvalue",
			},
			SourceFile: "settings.json",
			SourcePath: []string{"provider", "x", "options", "apiKey"},
			Value:      "collidingvalue",
		},
	}
	settingIn := func(file, path string) unitSetting {
		//exhaustruct:ignore // only the file and path decide whether it overlaps
		return unitSetting{file: file, part: settingPart{paths: [][]string{{path}}}}
	}
	tests := []struct {
		name     string
		settings []unitSetting
		gone     map[int]bool
		want     []int
	}{
		{
			name:     "the matching setting",
			settings: []unitSetting{settingIn("settings.json", "collidingvalue")},
			want:     []int{0},
		},
		{
			name:     "a left-out setting",
			settings: []unitSetting{settingIn("settings.json", "collidingvalue")},
			gone:     map[int]bool{0: true},
			want:     nil,
		},
		{
			name: "a setting in another file",
			settings: []unitSetting{
				settingIn("settings.json", "collidingvalue"), settingIn("other.json", "collidingvalue"),
			},
			want: []int{0},
		},
		{
			name: "a setting on another path",
			settings: []unitSetting{
				settingIn("settings.json", "collidingvalue"), settingIn("settings.json", "other"),
			},
			want: []int{0},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			//exhaustruct:ignore // only the settings matter
			u := &importUnit{request: UnitWalkRequest{Policy: nil}, settings: test.settings}

			groups := u.plainTextCollisions(raw, nil, test.gone)

			require.Len(t, groups, 1)
			if diff := cmp.Diff(test.want, groups[0].Settings); diff != "" {
				t.Errorf("settings (-want +got):\n%s", diff)
			}
		})
	}
}

func TestReviewImportSaysWhatASettingDoesAndWhatAppliesWithoutIt(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		policy  TransferPolicy
		files   []UnitFile
		setting string
		effect  EffectKind
		without string
	}{
		"claude-code's mode": {
			claudeCodeTransferPolicy(), claudeSettings(`{"permissions":{"defaultMode":"plan"}}`),
			"permissions.defaultMode", EffectRestricts, "auto mode, or asking where auto mode is not available",
		},
		"codex's sandbox": {
			codexTransferPolicy(), codexConfigFile("sandbox_mode = \"read-only\"\n"),
			"sandbox_mode", EffectRestricts, codexSandboxDefault,
		},
		"codex's approval policy": {
			codexTransferPolicy(), codexConfigFile("approval_policy = \"never\"\n"),
			"approval_policy", EffectLoosens, "`on-request`",
		},
		"codex's search under the launcher's sandbox": {
			codexTransferPolicy(), codexConfigFile("web_search = \"disabled\"\n"),
			"web_search", EffectRestricts, "live web search",
		},
		"codex's search beside its own sandbox": {
			codexTransferPolicy(), codexConfigFile("web_search = \"live\"\nsandbox_mode = \"read-only\"\n"),
			"web_search", EffectLoosens, "cached search results",
		},
		"codex's live search beside its refused workspace-write sandbox": {
			codexTransferPolicy(), codexConfigFile("web_search = \"live\"\nsandbox_mode = \"workspace-write\"\n"),
			"web_search", EffectHarmless, "",
		},
		"codex's indexed search beside its refused workspace-write sandbox": {
			codexTransferPolicy(), codexConfigFile("web_search = \"indexed\"\nsandbox_mode = \"workspace-write\"\n"),
			"web_search", EffectRestricts, "live web search",
		},
		"codex's disabled search beside its refused workspace-write sandbox": {
			codexTransferPolicy(), codexConfigFile("web_search = \"disabled\"\nsandbox_mode = \"workspace-write\"\n"),
			"web_search", EffectRestricts, "live web search",
		},
		"codex's approval beside its refused workspace-write sandbox": {
			codexTransferPolicy(), codexConfigFile("approval_policy = \"never\"\nsandbox_mode = \"workspace-write\"\n"),
			"approval_policy", EffectLoosens, "`on-request`",
		},
		"codex's shell tool": {
			codexTransferPolicy(), codexConfigFile("[features]\nshell_tool = false\n"),
			"features.shell_tool", EffectRestricts, "the agent runs commands",
		},
		"an opencode2 permission": {
			opencode2TransferPolicy(),
			[]UnitFile{{Path: unitJSON, Content: []byte(`{"permission":{"bash":"deny"}}`)}},
			"permission", EffectRestricts, opencode2RuleDefault,
		},
		"an opencode2 rule the blanket default never granted": {
			opencode2TransferPolicy(),
			[]UnitFile{{Path: unitJSON, Content: []byte(
				`{"permissions":[{"action":"artifact_publish","resource":"*","effect":"allow"}]}`)}},
			"permissions", EffectLoosens, "opencode2 grants it only when an allow rule names it",
		},
		"an opencode2 rule list of two explicit actions": {
			opencode2TransferPolicy(),
			[]UnitFile{{Path: unitJSON, Content: []byte(`{"permissions":[{"action":"artifact_publish","resource":"*","eff` +
				`ect":"allow"},{"action":"handoff","resource":"*","effect":"deny"}]}`)}},
			"permissions", EffectLoosens, "opencode2 grants it only when an allow rule names it",
		},
		"an opencode2 rule list the blanket default grants except its explicit actions": {
			opencode2TransferPolicy(),
			[]UnitFile{{Path: unitJSON, Content: []byte(`{"permissions":[{"action":"read","resource":"*","effect":"allow"},` +
				`{"action":"handoff","resource":"*","effect":"allow"}]}`)}},
			"permissions", EffectLoosens,
			"opencode2 allows it, and asks before it reads a .env file; it grants `handoff` only when an allow rule names it",
		},
		"an opencode2 rule list covering the blanket default and both explicit actions": {
			opencode2TransferPolicy(),
			[]UnitFile{{Path: unitJSON, Content: []byte(`{"permissions":[{"action":"read","resource":"*","effect":"deny"},` +
				`{"action":"artifact_publish","resource":"*","effect":"allow"},` +
				`{"action":"handoff","resource":"*","effect":"allow"}]}`)}},
			"permissions", EffectLoosens,
			"opencode2 allows it, and asks before it reads a .env file; it grants `artifact_publish` and `handoff` only " +
				"when an allow rule names them",
		},
		"an opencode2 wildcard rule": {
			opencode2TransferPolicy(),
			[]UnitFile{{Path: unitJSON, Content: []byte(`{"permissions":[{"action":"*","resource":"*","effect":"allow"}]}`)}},
			"permissions", EffectLoosens,
			"opencode2 allows it, and asks before it reads a .env file; it grants `artifact_publish` and `handoff` only " +
				"when an allow rule names them",
		},
		"an opencode2 wildcard rule beside a rule naming handoff": {
			opencode2TransferPolicy(),
			[]UnitFile{{Path: unitJSON, Content: []byte(`{"permissions":[{"action":"*","resource":"*","effect":"allow"},` +
				`{"action":"handoff","resource":"*","effect":"allow"}]}`)}},
			"permissions", EffectLoosens,
			"opencode2 allows it, and asks before it reads a .env file; it grants `artifact_publish` and `handoff` only " +
				"when an allow rule names them",
		},
		"an opencode2 v1 rule the blanket default never granted": {
			opencode2TransferPolicy(),
			[]UnitFile{{Path: unitJSON, Content: []byte(`{"permission":{"artifact_publish":"allow"}}`)}},
			"permission", EffectLoosens, "opencode2 grants it only when an allow rule names it",
		},
		"an opencode2 v1 per-resource rule the blanket default never granted": {
			opencode2TransferPolicy(),
			[]UnitFile{{Path: unitJSON, Content: []byte(`{"permission":{"artifact_publish":{"*":"ask"}}}`)}},
			"permission", EffectRestricts, "opencode2 grants it only when an allow rule names it",
		},
		"an opencode2 v1 wildcard rule": {
			opencode2TransferPolicy(),
			[]UnitFile{{Path: unitJSON, Content: []byte(`{"permission":{"*":"allow"}}`)}},
			"permission", EffectLoosens,
			"opencode2 allows it, and asks before it reads a .env file; it grants `artifact_publish` and `handoff` only " +
				"when an allow rule names them",
		},
		"a harmless setting": {
			claudeCodeTransferPolicy(), claudeSettings(`{"model":"opus"}`), "model", EffectHarmless, "",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			setting := namedSetting(t, review(t, test.policy, test.files), test.setting)

			require.Equal(t, test.effect, setting.Effect)
			require.Equal(t, test.without, setting.Default)
		})
	}
}

func TestReviewImportKeepsProgramsLeftOutThatSavedPatternsAuthorize(t *testing.T) {
	t.Parallel()
	saved, err := keypattern.Compile("statusLine.**")
	require.NoError(t, err)
	shared := seedShared()
	shared.UserPatterns = []keypattern.Pattern{saved}

	result := ReviewImport(UnitWalkRequest{
		Policy: claudeCodeTransferPolicy(), Direction: TransferSeed, Shared: shared, Adjust: nil,
		Files: claudeSettings(`{"statusLine":{"type":"command","command":"jq"},"fooPolicy":true}`),
	}, nil)

	require.Equal(t, AdviseLeaveOut, namedSetting(t, result, "statusLine").Advice)
	require.Empty(t, namedSetting(t, result, "statusLine").Consent)
	require.Equal(t, AdviseNothing, namedSetting(t, result, "fooPolicy").Advice)
}

// The seed leaves codex's workspace-write sandbox out: the VM is the boundary,
// so codex's own sandbox is redundant there, with the rest of the file
// importing and the reason named on the summary line (#1846).
func TestReviewImportLeavesCodexWorkspaceWriteSandboxOutOfTheSeed(t *testing.T) {
	t.Parallel()
	result := review(t, codexTransferPolicy(), codexConfigFile(
		"model = \"gpt-5\"\nweb_search = \"cached\"\nsandbox_mode = \"workspace-write\"\n"))

	require.Empty(t, result.Refusals)
	sandbox := namedSetting(t, result, "sandbox_mode")
	require.NotNil(t, sandbox.Refusal, "the summary does not offer the workspace-write sandbox")
	if diff := cmp.Diff(ReasonValueOutsideDomain, sandbox.Refusal.Reason); diff != "" {
		t.Errorf("refusal reason (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(codexSandboxLeftOutMeaning, sandbox.Refusal.Meaning); diff != "" {
		t.Errorf("refusal meaning (-want +got):\n%s", diff)
	}
	require.Equal(t, [][]string{{keyCodexSandboxMode}}, result.LeftOutPaths[codexConfigPath])
	for name, want := range map[string]ImportAdvice{
		"model": AdviseTakeOver, "web_search": AdviseTakeOver,
	} {
		require.Equal(t, want, namedSetting(t, result, name).Advice, name)
	}
}

func TestReviewImportKeepsALooseningThatASavedPatternCoversLeftOut(t *testing.T) {
	t.Parallel()
	saved, err := keypattern.Compile("approval_policy")
	require.NoError(t, err)
	shared := seedShared()
	shared.UserPatterns = []keypattern.Pattern{saved}
	request := UnitWalkRequest{
		Policy: codexTransferPolicy(), Direction: TransferSeed, Shared: shared, Adjust: nil,
		Files: codexConfigFile("sandbox_mode = \"read-only\"\napproval_policy = \"never\"\n"),
	}
	restricting := ReviewImport(request, nil)
	require.Equal(t, AdviseTakeOver, namedSetting(t, restricting, "approval_policy").Advice)

	loosening := ReviewImport(request, []int{settingNamed(t, restricting, "sandbox_mode")})

	require.Equal(t, AdviseLeaveOut, namedSetting(t, loosening, "approval_policy").Advice)
}

func TestReviewImportRecommendsOnlyTheUndecidedSettingASavedPatternCovers(t *testing.T) {
	t.Parallel()
	saved, err := keypattern.Compile("foo")
	require.NoError(t, err)
	shared := seedShared()
	shared.UserPatterns = []keypattern.Pattern{saved}

	result := ReviewImport(UnitWalkRequest{
		Policy: codexTransferPolicy(), Direction: TransferSeed, Shared: shared, Adjust: nil,
		Files: codexConfigFile("foo = true\n[otel]\nlog_user_prompt = false\n"),
	}, nil)

	require.Equal(t, AdviseTakeOver, namedSetting(t, result, "foo").Advice)
	require.Equal(t, AdviseNothing, namedSetting(t, result, "otel").Advice)
}

func TestReviewImportHidesAndReportsACredentialOfACheckedOnlyFile(t *testing.T) {
	t.Parallel()
	result := review(t, opencode2TransferPolicy(), []UnitFile{
		{Path: unitConfig, Content: []byte(`{"apiKey":"rosebudpass"}`)},
		{Path: unitJSON, Content: []byte(`{"note":"rosebudpass"}`)},
	})

	note := namedSetting(t, result, "note")
	require.NotContains(t, note.Name+note.Shown+note.Value, "rosebudpass")
	require.Empty(t, result.Refusals)
	require.Len(t, result.PlainTextCollisions, 1)
	require.Equal(t, "rosebudpass", result.PlainTextCollisions[0].Value)
	require.Equal(t, []int{settingNamed(t, result, "note")}, result.PlainTextCollisions[0].Settings)
}

func TestConsentForAMemberDoesNotAdmitItsEmptyTable(t *testing.T) {
	t.Parallel()
	saved, err := keypattern.Compile("mcpServers.docs.**")
	require.NoError(t, err)
	request := TransferRequest{
		Policy: claudeCodeTransferPolicy(), Direction: TransferSeed, Path: ".claude/settings.json",
		Content: []byte(`{"mcpServers":{}}`), UserPatterns: []keypattern.Pattern{saved},
	}

	seed := Transfer(request)
	request.Direction, request.SetAsideUnreviewed = TransferWriteBack, true
	writeBack := Transfer(request)

	require.Len(t, seed.Refusals, 1)
	require.Equal(t, ReasonValueOutsideDomain, seed.Refusals[0].Reason)
	require.Equal(t, claudeMCPServersNotReadMeaning, seed.Refusals[0].Explanation())
	require.Empty(t, seed.Declarable, "the table is refused whatever the pattern says")
	require.Empty(t, writeBack.Refusals)
	require.Nil(t, lookupMember(writeBack.Installed, "mcpServers"))
}

func TestConsentForTheOnlyMemberKeepsItsTable(t *testing.T) {
	t.Parallel()
	saved, err := keypattern.Compile("mcpServers.docs.**")
	require.NoError(t, err)

	result := Transfer(TransferRequest{
		Policy: claudeCodeTransferPolicy(), Direction: TransferWriteBack, Path: ".claude/settings.json",
		Content: []byte(`{"mcpServers":{"docs":{"command":"npx"}}}`), UserPatterns: []keypattern.Pattern{saved},
	})

	require.Empty(t, result.Refusals)
	require.NotNil(t, lookupMember(result.Installed, "mcpServers", "docs"))
}

func TestWalkKeepsATableWithConsentForOneOfItsMembers(t *testing.T) {
	t.Parallel()
	saved, err := keypattern.Compile("mcpServers.docs.**")
	require.NoError(t, err)
	result := Transfer(TransferRequest{
		Policy: claudeCodeTransferPolicy(), Direction: TransferWriteBack, Path: ".claude/settings.json",
		Content:      []byte(`{"mcpServers":{"docs":{"command":"npx"},"jira":{"command":"npx"}}}`),
		UserPatterns: []keypattern.Pattern{saved}, SetAsideUnreviewed: true,
	})

	require.Empty(t, result.Refusals)
	require.NotNil(t, lookupMember(result.Installed, "mcpServers", "docs"))
	require.Nil(t, lookupMember(result.Installed, "mcpServers", "jira"))
}

func TestNeededNamesOnlyTheSettingsOwnPaths(t *testing.T) {
	t.Parallel()
	const content = `{"table":{"object":{},"list":[1],"scalar":1},"other":1}`
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), len(content))
	require.NoError(t, err)
	own := [][]string{{"table", "object"}, {"table", "list"}, {"table", "scalar"}, {"other"}}
	setting := unitSetting{file: "f", document: document, part: settingPart{paths: own}}

	needed := setting.needed([]DeclarablePath{
		{Path: []string{"table"}, Container: true},
		{Path: []string{"other"}, Container: true},
	})

	require.Equal(t, []DeclarablePath{
		{Path: []string{"table", "object"}, Container: true},
		{Path: []string{"table", "list"}, Container: true},
		{Path: []string{"table", "scalar"}, Container: false},
		{Path: []string{"other"}, Container: true},
	}, needed)
}

func TestImportReviewNamesTheCommandsOfTheSettingsThatRunAProgram(t *testing.T) {
	result := review(t, claudeCodePolicy{}, claudeSettings(`{
  "statusLine": {"type": "command", "command": "jq -r .model.display_name"},
  "mcpServers": {"tool": {"command": "npx", "args": ["-y", "a server"]}},
  "model": "claude-sonnet-4-5"
}`))

	status := namedSetting(t, result, "statusLine")
	require.Equal(t, []string{"jq -r .model.display_name"}, status.Commands)
	require.True(t, status.CopiesScript)
	server := namedSetting(t, result, "mcpServers.tool")
	require.NotNil(t, server.Refusal)
	require.Empty(t, server.Commands, "a refused setting names no command, so nothing asks about node")
	require.False(t, server.CopiesScript)
	require.Empty(t, namedSetting(t, result, "model").Commands)
}

func TestImportReviewNamesALocalMCPCommandWhole(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ pattern, setting string }{
		"native": {
			`{"mcp":{"servers":{"everything":{"type":"local",` +
				`"command":["npx","-y","@modelcontextprotocol/server-everything"]}}}}`,
			"mcp.servers.everything",
		},
		"legacy": {
			`{"mcp":{"everything":{"type":"local",` +
				`"command":["npx","-y","@modelcontextprotocol/server-everything"]}}}`,
			"mcp.everything",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := review(t, opencode2TransferPolicy(),
				[]UnitFile{{Path: unitJSONC, Content: []byte(test.pattern)}})

			require.Empty(t, result.Refusals)
			setting := namedSetting(t, result, test.setting)
			require.Equal(t, []string{"npx -y @modelcontextprotocol/server-everything"}, setting.Commands)
			require.Equal(t, "npx -y @modelcontextprotocol/server-everything", setting.Shown)
			require.Equal(t, EffectRunsProgram, setting.Effect)
		})
	}
}

func TestImportReviewGivesNoLocalMCPCommandThatCannotBeShownWhole(t *testing.T) {
	t.Parallel()
	result := review(t, opencode2TransferPolicy(), []UnitFile{{Path: unitJSONC, Content: []byte(
		`{"mcp":{"servers":{"bad":{"type":"local","command":["echo","a\nb"]}}}}`)}})

	setting := namedSetting(t, result, "mcp.servers.bad")
	require.Empty(t, setting.Commands)
	require.True(t, setting.CommandHidden)
}

func TestImportReviewGivesNoCommandThatCannotBeShownWhole(t *testing.T) {
	result := review(t, claudeCodePolicy{}, claudeSettings(
		`{"statusLine": {"type": "command", "command": "printf '\u0007'"}}`))

	require.Empty(t, namedSetting(t, result, "statusLine").Commands)
}

func TestReviewImportShowsOnlyTheCommandOfAShellCommandSetting(t *testing.T) {
	result := review(t, claudeCodePolicy{}, claudeSettings(`{
  "statusLine": {"type": "command", "command": "jq .", "args": ["-r"], "headersHelper": "other"},
  "subagentStatusLine": {"type": "command", "command": "jq .id", "args": ["-r"]},
  "fileSuggestion": {"type": "command", "command": "~/.claude/suggest.sh"}
}`))

	for name, command := range map[string]string{
		"statusLine": "jq .", "subagentStatusLine": "jq .id", "fileSuggestion": "~/.claude/suggest.sh",
	} {
		setting := namedSetting(t, result, name)
		require.Equal(t, []string{command}, setting.Commands, name)
		require.Equal(t, command, setting.Shown, name)
		require.Equal(t, name == "statusLine", setting.CopiesScript, name)
		require.False(t, setting.CommandHidden, name)
	}
}

func TestReviewImportNeverPreselectsACommandThatASavedPatternCovers(t *testing.T) {
	for _, name := range []string{"subagentStatusLine", "fileSuggestion"} {
		t.Run(name, func(t *testing.T) {
			saved, err := keypattern.Compile(name + ".**")
			require.NoError(t, err)
			shared := seedShared()
			shared.UserPatterns = []keypattern.Pattern{saved}

			result := ReviewImport(UnitWalkRequest{
				Policy: claudeCodeTransferPolicy(), Direction: TransferSeed, Shared: shared, Adjust: nil,
				Files: claudeSettings(`{"` + name + `":{"type":"command","command":"jq"}}`),
			}, nil)

			require.Equal(t, AdviseLeaveOut, namedSetting(t, result, name).Advice)
			require.Equal(t, EffectRunsProgram, namedSetting(t, result, name).Effect)
		})
	}
}

func TestReviewImportMarksACommandItCannotShow(t *testing.T) {
	result := review(t, claudeCodePolicy{}, claudeSettings(`{
  "statusLine": {"type": "command", "command": "a\nb"},
  "hooks": {"Stop": []},
  "subagentStatusLine": {"type": "command", "command": 5},
  "fileSuggestion": {"type": "command", "command": "`+strings.Repeat("a", 201)+`"},
  "model": "claude-sonnet-4-5"
}`))

	require.True(t, namedSetting(t, result, "statusLine").CommandHidden)
	require.True(t, namedSetting(t, result, "fileSuggestion").CommandHidden)
	require.False(t, namedSetting(t, result, "subagentStatusLine").CommandHidden)
	require.False(t, namedSetting(t, result, "hooks").CommandHidden)
	require.False(t, namedSetting(t, result, "model").CommandHidden)
}

func TestReviewImportAsksForAnOffListWordAtEveryImport(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		policy  TransferPolicy
		files   []UnitFile
		setting string
		pattern string
	}{
		"opencode2 share": {
			opencode2TransferPolicy(),
			opencode2Files(`{"share":"hunter2"}`),
			"share", "share",
		},
		"opencode2 permission": {
			opencode2TransferPolicy(),
			opencode2Files(`{"permissions":[{"action":"hunter2","resource":"*","effect":"deny"}]}`),
			"permissions", "permissions.**",
		},
		"claude-code default mode": {
			claudeCodeTransferPolicy(),
			claudeSettings(`{"permissions":{"defaultMode":"hunter2"}}`),
			"permissions.defaultMode", "permissions.defaultMode",
		},
		"codex sandbox mode": {
			codexTransferPolicy(),
			codexConfigFile("sandbox_mode = \"hunter2\"\n"),
			"sandbox_mode", "sandbox_mode",
		},
		"codex reasoning summary": {
			codexTransferPolicy(),
			codexConfigFile("model_reasoning_summary = \"hunter2\"\n"),
			"model_reasoning_summary", "model_reasoning_summary",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			first := review(t, test.policy, test.files)
			setting := namedSetting(t, first, test.setting)
			require.Nil(t, setting.Refusal)
			require.Equal(t, AdviseNothing, setting.Advice)
			require.NotEmpty(t, setting.Warning)
			require.Empty(t, setting.Shown, "an unknown word may be a secret")

			saved, err := keypattern.Compile(test.pattern)
			require.NoError(t, err)
			shared := seedShared()
			shared.UserPatterns = []keypattern.Pattern{saved}
			again := ReviewImport(UnitWalkRequest{
				Policy: test.policy, Direction: TransferSeed, Files: test.files, Shared: shared, Adjust: nil,
			}, nil)
			remembered := namedSetting(t, again, test.setting)

			require.Equal(t, AdviseNothing, remembered.Advice, "a saved pattern never preselects an off-list word")
			require.NotEmpty(t, remembered.Warning)
			require.Empty(t, remembered.Shown, "an unknown word may be a secret")
		})
	}
}
