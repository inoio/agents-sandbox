package transfer

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

func TestSafeEntryNameShowsOnlyPlainNamesThatDoNotReadAsSecrets(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"jira", "a", "my-server_2", "0day", "Jira", "apiKeyHelper", "ANTHROPIC_CUSTOM_HEADERS"} {
		require.True(t, SafeEntryName(name), name)
	}
	for _, name := range []string{
		"", "my server", "wJalrXUtnFEMIK7MDENGbPxRfiCYEXAMPLEKEY", "AbCdEfGhIjKlMnOpQrStUvWxYz0123456789abcd", "_x", "-x", "my.server", "sk-ant-api03-aaaaaaaaaaaaaaaaaaaaaaaa",
		"ghp_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "a" + string(make([]byte, 64)),
	} {
		require.False(t, SafeEntryName(name), name)
	}
}

func TestReasonMeaningIsTheRenderedMeaningOfAReason(t *testing.T) {
	t.Parallel()
	require.Equal(t, reasonMeanings[ReasonMCPHeaderUnsupported], ReasonMeaning(ReasonMCPHeaderUnsupported))
	require.NotEmpty(t, ReasonMeaning(ReasonMCPHeaderUnsupported))
}

func TestHoldsWordNeedsAWholeWordInToolSpelling(t *testing.T) {
	t.Parallel()
	words := wordVariants([]string{"my.server", ""})
	for _, text := range []string{"my_server", "x my.server y", "MY-SERVER_search", "(my server)", "my_server my_server"} {
		require.True(t, holdsWord(text, words), text)
	}
	for _, text := range []string{"", "my_servers", "xmy_server", "my_serve", "digital"} {
		require.False(t, holdsWord(text, words), text)
	}
	require.Len(t, words, 1, "an empty name makes no word")
}

func TestReferencesAnyFindsTheNameInKeysScalarsAndArrays(t *testing.T) {
	t.Parallel()
	parse := func(content string) *configdecode.TransferValue {
		document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), readback.MaxHashedBytes)
		require.NoError(t, err)
		return document.Root
	}
	for _, content := range []string{
		`{"jira_x":1}`, `{"a":"use jira"}`, `{"a":["b",["jira"]]}`, `{"a":{"b":[{"c":"jira.x"}]}}`,
	} {
		require.True(t, referencesAny(parse(content), []string{"", "jira"}), content)
	}
	require.True(t, referencesAny(parse(`{"true":1}`), []string{"true"}), "a key counts")
	for _, content := range []string{`{"a":["b","c"]}`, `{"jirax":"xjira","b":[1,2]}`, `{}`, `[]`, `{"a":true,"b":5,"c":null}`} {
		names := []string{"jira", "true", "5", "null"}
		if content != `{"a":true,"b":5,"c":null}` {
			names = []string{"jira"}
		}
		require.False(t, referencesAny(parse(content), names), content)
	}
	require.False(t, referencesAny(nil, []string{"jira"}))
	require.False(t, referencesAny(parse(`{"a":"jira"}`), nil))
}

func TestToolSpellingKeepsOnlyLowercaseLettersDigitsAndUnderscore(t *testing.T) {
	t.Parallel()
	require.Equal(t, "az09_", toolSpelling("az09_"))
	require.Equal(t, "az", toolSpelling("AZ"))
	require.Equal(t, "_____", toolSpelling("`{/:@"))
	require.Equal(t, "a_b_c", toolSpelling("a-b.c"))
	require.Equal(t, "_", toolSpelling("\u00e9"))
}

func TestRemoveMemberWalksNestedPathsAndStopsAtAMissingSegment(t *testing.T) {
	t.Parallel()
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON,
		[]byte(`{"a":{"b":{"c":{},"d":{}}}}`), readback.MaxHashedBytes)
	require.NoError(t, err)

	for _, path := range [][]string{{"a", "x", "y", "z"}, {"x", "y", "z"}, {"a", "b", "missing"}} {
		require.False(t, removeMember(document, path), path)
	}
	require.True(t, removeMember(document, []string{"a", "b", "c"}))

	remaining := lookupChildValue(lookupChildValue(document.Root, "a"), "b")
	require.Len(t, remaining.Members, 1)
	require.Equal(t, "d", remaining.Members[0].Key)
}

func TestEntryFingerprintChangesWithTheValue(t *testing.T) {
	t.Parallel()
	parse := func(content string) *configdecode.TransferDocument {
		document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), readback.MaxHashedBytes)
		require.NoError(t, err)
		return document
	}
	asked := EntryFingerprint(parse(`{"s":{"a":{"u":"x","k":[1,"2"]}}}`), []string{"s", "a"})
	require.NotEmpty(t, asked)

	for content, same := range map[string]bool{
		`{"s":{"a":{"u":"x","k":[1,"2"]}}}`:       true,
		`{"s":{"a":{"u":"y","k":[1,"2"]}}}`:       false,
		`{"s":{"a":{"u":"x","k":[1,"3"]}}}`:       false,
		`{"s":{"a":{"u":"x","k":[1,"2"],"n":1}}}`: false,
		`{"s":{"a":"x"}}`:                         false,
	} {
		require.Equal(t, same, EntryFingerprint(parse(content), []string{"s", "a"}) == asked, content)
	}
	require.Empty(t, EntryFingerprint(parse(`{"s":{}}`), []string{"s", "a"}))
	require.Empty(t, EntryFingerprint(nil, []string{"s"}))
	require.NotEqual(
		t,
		EntryFingerprint(parse(`{"a":"1"}`), []string{"a"}),
		EntryFingerprint(parse(`{"a":1}`), []string{"a"}),
	)
}

func TestReferencesOmittedEntryReadsAParsedDocument(t *testing.T) {
	t.Parallel()
	parse := func(content string) *configdecode.TransferDocument {
		document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), readback.MaxHashedBytes)
		require.NoError(t, err)
		return document
	}

	require.True(t, ReferencesOmittedEntry(nil, parse(`{"a":"ask jira_search"}`), [][]string{{"mcp", "jira"}}))
	require.False(t, ReferencesOmittedEntry(nil, parse(`{"a":"ask search"}`), [][]string{{"mcp", "jira"}}))
	require.False(
		t,
		ReferencesOmittedEntry(nil, nil, [][]string{{"mcp", "jira"}}),
		"an unparsed member refers to nothing",
	)
}

func TestEntryFingerprintTellsNestedStructuresApart(t *testing.T) {
	t.Parallel()
	fingerprint := func(content string) string {
		document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), readback.MaxHashedBytes)
		require.NoError(t, err)
		return EntryFingerprint(document, []string{"v"})
	}

	require.NotEqual(t, fingerprint(`{"v":[[1],2]}`), fingerprint(`{"v":[[1,2]]}`))
	require.NotEqual(t, fingerprint(`{"v":{"a":{"b":1}}}`), fingerprint(`{"v":{"a":{},"b":1}}`))
	require.Equal(t, fingerprint(`{"v":{"a":[1,{"b":null}]}}`), fingerprint(`{ "v" : {"a": [1, {"b": null}]} }`))
}

func TestEntryFingerprintOfADeeplyNestedValueStaysSmallAndFast(t *testing.T) {
	t.Parallel()
	content := strings.Repeat(`{"a":`, 60) + `"x"` + strings.Repeat(`}`, 60)
	document, err := configdecode.ParseTransfer(
		configdecode.FormatJSON,
		[]byte(`{"v":`+content+`}`),
		readback.MaxHashedBytes,
	)
	require.NoError(t, err)

	require.Len(t, EntryFingerprint(document, []string{"v"}), 64)
}

func TestReferencesOmittedEntryMatchesTheHarnessSpellingOfANonBasicPlaneName(t *testing.T) {
	t.Parallel()
	document := func(content string) *configdecode.TransferDocument {
		parsed, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), readback.MaxHashedBytes)
		require.NoError(t, err)
		return parsed
	}
	name := "my\U0001F600server"

	require.True(t, ReferencesOmittedEntry(nil, document(`{"c":"ask my__server_search"}`), [][]string{{"mcp", name}}))
	require.True(t, ReferencesOmittedEntry(nil, document(`{"c":"ask my_server_search"}`), [][]string{{"mcp", name}}))
	require.False(t, ReferencesOmittedEntry(nil, document(`{"c":"ask my___server_search"}`), [][]string{{"mcp", name}}))
}

func TestEntryFingerprintCoversKeysAndMemberCounts(t *testing.T) {
	t.Parallel()
	fingerprint := func(content string) string {
		document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), readback.MaxHashedBytes)
		require.NoError(t, err)
		return EntryFingerprint(document, []string{"v"})
	}

	require.NotEqual(t, fingerprint(`{"v":{"a":1}}`), fingerprint(`{"v":{"b":1}}`))
	require.NotEqual(t, fingerprint(`{"v":{"a":1,"b":1}}`), fingerprint(`{"v":{"a":1}}`))
	require.NotEqual(t, fingerprint(`{"v":{"ab":{}}}`), fingerprint(`{"v":{"a":{"b":{}}}}`))
	require.NotEqual(t, fingerprint(`{"v":{}}`), fingerprint(`{"v":{"0":{}}}`))
	require.NotEqual(t, fingerprint(`{"v":{"1:0":"1:0"}}`), fingerprint(`{"v":{"1:0":"1:0","2:0":"1:0"}}`))
	require.NotEqual(t, fingerprint(`{"v":[{"a":1},{"b":2}]}`), fingerprint(`{"v":[{"a":1,"b":2}]}`))
}

func TestUTF16SpellingCountsCodeUnitsPerCharacter(t *testing.T) {
	t.Parallel()
	require.Equal(t, "a_b", utf16Spelling("a\uFFFFb"))
	require.Equal(t, "a__b", utf16Spelling("a\U00010000b"))
	require.Equal(t, "a_b", utf16Spelling("a\uFFFEb"))
	require.Equal(t, "ab_", utf16Spelling("Ab "))
}

func TestOpencode2OmittableEntriesAreTheWholeMCPServers(t *testing.T) {
	t.Parallel()
	parse := func(content string) *configdecode.TransferDocument {
		document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), readback.MaxHashedBytes)
		require.NoError(t, err)
		return document
	}
	policy := opencode2TransferPolicy()

	require.Equal(t, [][]string{{"mcp", "servers", "a"}, {"mcp", "servers", "b"}},
		OmittableEntries(policy, parse(`{"mcp":{"servers":{"a":{},"b":{}}}}`)))
	require.Equal(t, [][]string{{"mcp", "a"}, {"mcp", "b"}}, OmittableEntries(policy, parse(`{"mcp":{"a":{},"b":{}}}`)))
	require.Equal(t, [][]string{{"mcp", "a"}}, OmittableEntries(policy, parse(`{"mcp":{"a":{},"servers":"x","c":1}}`)))
	require.Empty(t, OmittableEntries(policy, parse(`{"share":"manual"}`)))
	require.Empty(t, OmittableEntries(policy, parse(`{"mcp":[]}`)))
	require.Empty(
		t,
		OmittableEntries(policy, parse(`{"mcp":{"":{},"servers":{"":{},"s":1}}}`)),
		"empty ids and non-objects",
	)
	require.Equal(t, [][]string{{"identities"}},
		OmittableEntries(policy, parse(`{"identities":{"acme":{"type":"command","name":"A","command":["x"]}}}`)))
	require.Empty(t, OmittableEntries(nil, parse(`{"mcp":{"a":{}}}`)), "a nil policy omits nothing")
	require.Empty(t, OmittableEntries(policy, nil))
}

func opencode2SeedLeavingOut(t *testing.T, document string, leftOut [][]string, userPatterns ...string) TransferResult {
	t.Helper()
	return Transfer(TransferRequest{
		Path: opencode2ConfigPath, Content: []byte(document), Policy: opencode2TransferPolicy(),
		Direction: TransferSeed, UserPatterns: patterns(t, userPatterns...),
		DeclaredEnvVars: map[string][]string{}, LeftOut: leftOut,
	})
}

const documentWithAnUnsupportedServer = `{"share":"manual","mcp":{"servers":{` +
	`"bad":{"type":"remote","url":"http://plain.example.com/m","headers":{"Cookie":"x"}},` +
	`"ok":{"type":"remote","url":"https://mcp.example.com/m"}}}}`

func TestOpencode2OmittingAnUnsupportedServerLetsTheRestImport(t *testing.T) {
	t.Parallel()

	refused := opencode2Seed(t, documentWithAnUnsupportedServer, "mcp.**")
	omitted := opencode2SeedLeavingOut(t, documentWithAnUnsupportedServer,
		[][]string{{"mcp", "servers", "bad"}}, "mcp.**")

	require.NotEmpty(t, refused.Refusals)
	require.Empty(t, omitted.Refusals)
	require.Contains(t, string(omitted.Content), `"share": "manual"`)
	require.Contains(t, string(omitted.Content), `"ok"`)
	require.NotContains(t, string(omitted.Content), `"bad"`)
	require.NotContains(t, string(omitted.Content), "plain.example.com")
}

func TestOpencode2ASettingStillRefersToALeftOutServer(t *testing.T) {
	t.Parallel()
	for _, reference := range []string{
		`"permission":{"bad_*":"deny"}`, `"permission":{"bash":{"bad":"allow"}}`, `"default_agent":"bad"`,
		`"command":{"run":{"template":"use the bad server"}}`,
	} {
		require.True(t, opencode2RefersToServer(t, `{`+reference+`}`, "bad"), reference)
	}
}

func opencode2RefersToServer(t *testing.T, content, name string) bool {
	t.Helper()
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), readback.MaxHashedBytes)
	require.NoError(t, err)
	return ReferencesOmittedEntry(opencode2TransferPolicy(), document, [][]string{{"mcp", "servers", name}})
}

func TestOpencode2APermissionRuleNamesALeftOutLocalServer(t *testing.T) {
	t.Parallel()
	require.True(t, opencode2RefersToServer(t,
		`{"permissions":[{"action":"execute","resource":"everything_*","effect":"allow"}]}`, "everything"))
	require.False(t, opencode2RefersToServer(t,
		`{"permissions":[{"action":"execute","resource":"other_*","effect":"allow"}]}`, "everything"))
}

func TestOpencode2NamesThatMerelyContainAServerDoNotReferToIt(t *testing.T) {
	t.Parallel()
	require.False(t,
		opencode2RefersToServer(t, `{"command":{"run":{"template":"digital tools, forgit and git2"}}}`, "git"),
		"digital, forgit and git2 hold git only inside a word")
}

func TestOpencode2OmittingNeverPanicsOnAnEmptyServerId(t *testing.T) {
	t.Parallel()
	document := `{"share":"manual","mcp":{"servers":{"":{"type":"remote",` +
		`"url":"https://x.example.com/m","headers":{"Cookie":"x"}}}}}`
	parsed, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(document), readback.MaxHashedBytes)
	require.NoError(t, err)

	require.Empty(t, OmittableEntries(opencode2TransferPolicy(), parsed), "an empty id is never omittable")
	require.NotPanics(t, func() {
		kept := opencode2Seed(t, document, "mcp.**")
		removed := opencode2SeedLeavingOut(t, document, [][]string{{"mcp", "servers", ""}}, "mcp.**")

		require.NotEmpty(t, kept.Refusals, "the empty-id server refuses without the omission")
		require.Empty(t, removed.Refusals)
		require.NotContains(t, string(removed.Content), "x.example.com")
	})
}

func TestOpencode2LeftOutNameReferencesAreFoundInAnyShapeAndCase(t *testing.T) {
	t.Parallel()
	for _, reference := range []string{
		`{"command":{"run":{"template":"call MY_SERVER_search now"}}}`,
		`{"command":{"run":{"template":"use My.Server"}}}`,
		`{"command":{"run":{"template":["a",["my_server"]]}}}`,
		`{"command":{"my-server_x":{"template":"t"}}}`,
	} {
		require.True(t, opencode2RefersToServer(t, reference, "my.server"), reference)
	}
}

func TestOpencode2LeftOutNameIsFoundWhenRepeatedOrOverlapping(t *testing.T) {
	t.Parallel()
	require.True(t, opencode2RefersToServer(t, `{"command":{"run":{"template":"jirajira and jira_x"}}}`, "jira"),
		"jira_x is a reference even after the non-matching jirajira")
}

func TestOpencode2OmittableEntriesKeepLegacyServersAfterTheServersTable(t *testing.T) {
	t.Parallel()
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON,
		[]byte(`{"mcp":{"servers":{"a":{}},"b":{}}}`), readback.MaxHashedBytes)
	require.NoError(t, err)

	require.Equal(
		t,
		[][]string{{"mcp", "servers", "a"}, {"mcp", "b"}},
		OmittableEntries(opencode2TransferPolicy(), document),
	)
}

func TestAChangedEntryRanksWithOtherValueRefusals(t *testing.T) {
	t.Parallel()
	require.Equal(t, refusalRank[ReasonValueOutsideDomain], refusalRank[ReasonOmittedEntryChanged])
	require.NotEmpty(t, ReasonMeaning(ReasonOmittedEntryChanged))
	text := Render("opencode.jsonc", "opencode2", TransferSeed,
		[]TransferRefusal{FileRefusal(ReasonOmittedEntryChanged)})
	require.NotEmpty(t, text)
}

// Without a formatter table opencode2 runs no formatter, so leaving it out only
// takes programs away; a table that switches one off is kept, since another
// layer could turn that formatter on again.
func TestOpencode2OmittableEntriesOfferAFormatterTableThatDisablesNothing(t *testing.T) {
	t.Parallel()
	for content, want := range map[string][][]string{
		`{"formatter":{"x":{"command":["x","$FILE"],"extensions":[".x"]}}}`: {{"formatter"}},
		`{"formatter":{"prettier":{"disabled":false,"command":["p"]}}}`:     {{"formatter"}},
		`{"formatter":{}}`: {{"formatter"}},
		`{"formatter":{"x":{"command":["x"]},"prettier":{"disabled":true}}}`: nil,
		`{"formatter":{"prettier":{"disabled":"yes"}}}`:                      nil,
		`{"formatter":{"prettier":{"disabled":"false"}}}`:                    nil,
		`{"formatter":{"prettier":"off"}}`:                                   nil,
		`{"formatter":true}`:                                                 nil,
		`{"formatter":["x"]}`:                                                nil,
		`{"plugin":["a"],"plugins":["-b"]}`:                                  nil,
		`{"agent":{"formatter":{"command":1}}}`:                              nil,
	} {
		document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), readback.MaxHashedBytes)
		require.NoError(t, err)
		require.Equal(t, want, OmittableEntries(opencode2TransferPolicy(), document), content)
	}
}

func TestRemoveUntransferredLeavesAPolicyThatDropsNoStateAlone(t *testing.T) {
	t.Parallel()
	parse := func(format configdecode.Format, content string) *configdecode.TransferDocument {
		document, err := configdecode.ParseTransfer(format, []byte(content), len(content))
		require.NoError(t, err)
		return document
	}
	codex := parse(configdecode.FormatTOML,
		"model = \"x\"\nnotify = [\"a\"]\n[projects.\"/w\"]\n[mcp_servers.docs]\ncommand = \"x\"\n")

	RemoveUntransferred(codexTransferPolicy(), codex)

	require.Nil(t, lookupMember(codex, "notify"))
	require.Nil(t, lookupMember(codex, "projects"))
	require.NotNil(t, lookupMember(codex, "mcp_servers", "docs"), "a server is no top-level entry")

	claude := parse(configdecode.FormatJSON, `{"hooks":{}}`)
	RemoveUntransferred(tierOnlyPolicy{}, claude)
	require.NotNil(t, lookupMember(claude, "hooks"))
}
