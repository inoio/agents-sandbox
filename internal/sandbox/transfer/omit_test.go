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

func TestOmitEntriesWalksNestedPathsAndStopsAtAMissingSegment(t *testing.T) {
	t.Parallel()
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON,
		[]byte(`{"a":{"b":{"c":{},"d":{}}}}`), readback.MaxHashedBytes)
	require.NoError(t, err)

	removed, changed := omitEntries(document, []OmitEntry{
		{Path: []string{"a", "x", "y", "z"}},
		{Path: []string{"x", "y", "z"}},
		{Path: []string{"a", "b", "missing"}},
		{Path: []string{"a", "b", "c"}},
	})

	require.False(t, changed)
	require.Equal(t, [][]string{{"a", "b", "c"}}, removed)
	remaining := lookupChildValue(lookupChildValue(document.Root, "a"), "b")
	require.Len(t, remaining.Members, 1)
	require.Equal(t, "d", remaining.Members[0].Key)
}

func TestOmitEntriesRemovesAnEntryOnlyWhileItsFingerprintMatches(t *testing.T) {
	t.Parallel()
	parse := func(content string) *configdecode.TransferDocument {
		document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), readback.MaxHashedBytes)
		require.NoError(t, err)
		return document
	}
	asked := EntryFingerprint(parse(`{"s":{"a":{"u":"x","k":[1,"2"]}}}`), []string{"s", "a"})
	require.NotEmpty(t, asked)

	for content, wantRemoved := range map[string]bool{
		`{"s":{"a":{"u":"x","k":[1,"2"]}}}`:       true,
		`{"s":{"a":{"u":"y","k":[1,"2"]}}}`:       false,
		`{"s":{"a":{"u":"x","k":[1,"3"]}}}`:       false,
		`{"s":{"a":{"u":"x","k":[1,"2"],"n":1}}}`: false,
		`{"s":{"a":"x"}}`:                         false,
	} {
		document := parse(content)

		removed, changed := omitEntries(document, []OmitEntry{{Path: []string{"s", "a"}, Fingerprint: asked}})

		require.Equal(t, wantRemoved, len(removed) == 1, content)
		require.Equal(t, !wantRemoved, changed, content)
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

func TestTransferRefusesAnOmittedEntryThatChangedSinceTheOffer(t *testing.T) {
	t.Parallel()
	original, err := configdecode.ParseTransfer(
		configdecode.FormatJSON,
		[]byte(
			`{"mcp":{"servers":{"jira":{"type":"remote","url":"https://a.example.com/m"}}}}`,
		),
		readback.MaxHashedBytes,
	)
	require.NoError(t, err)
	asked := EntryFingerprint(original, []string{"mcp", "servers", "jira"})
	request := func(content, fingerprint string) TransferResult {
		return Transfer(TransferRequest{
			Path: opencode2ConfigPath, Content: []byte(content), Policy: opencode2TransferPolicy(),
			Direction: TransferSeed, UserPatterns: patterns(t, "mcp.**"), DeclaredEnvVars: map[string][]string{},
			Omit: []OmitEntry{{Path: []string{"mcp", "servers", "jira"}, Fingerprint: fingerprint}},
		})
	}

	same := request(`{"mcp":{"servers":{"jira":{"type":"remote","url":"https://a.example.com/m"}}}}`, asked)
	changed := request(`{"mcp":{"servers":{"jira":{"type":"remote","url":"https://b.example.com/m"}}}}`, asked)

	require.Empty(t, same.Refusals)
	require.Equal(t, [][]string{{"mcp", "servers", "jira"}}, same.Omitted)
	require.Equal(t, []TransferReason{ReasonOmittedEntryChanged}, reasons(changed.Refusals))
	require.Empty(t, changed.Omitted)
}

func TestOmitEntriesKeepsGoingPastAChangedEntry(t *testing.T) {
	t.Parallel()
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON,
		[]byte(`{"a":{"x":1},"b":{"y":2}}`), readback.MaxHashedBytes)
	require.NoError(t, err)
	matching := EntryFingerprint(document, []string{"b"})

	removed, changed := omitEntries(document, []OmitEntry{
		{Path: []string{"a"}, Fingerprint: "stale"}, {Path: []string{"b"}, Fingerprint: matching},
	})

	require.True(t, changed)
	require.Equal(t, [][]string{{"b"}}, removed)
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
	require.Empty(t, OmittableEntries(nil, parse(`{"mcp":{"a":{}}}`)), "a nil policy omits nothing")
	require.Empty(t, OmittableEntries(policy, nil))
}

func opencode2SeedOmitting(t *testing.T, document string, omit [][]string, userPatterns ...string) TransferResult {
	t.Helper()
	return Transfer(TransferRequest{
		Path: opencode2ConfigPath, Content: []byte(document), Policy: opencode2TransferPolicy(),
		Direction: TransferSeed, UserPatterns: patterns(t, userPatterns...),
		DeclaredEnvVars: map[string][]string{}, Omit: omitEntriesOf(omit),
	})
}

const documentWithAnUnsupportedServer = `{"share":"manual","mcp":{"servers":{` +
	`"bad":{"type":"remote","url":"http://plain.example.com/m","headers":{"Cookie":"x"}},` +
	`"ok":{"type":"remote","url":"https://mcp.example.com/m"}}}}`

func TestOpencode2OmittingAnUnsupportedServerLetsTheRestImport(t *testing.T) {
	t.Parallel()

	refused := opencode2Seed(t, documentWithAnUnsupportedServer, "mcp.**")
	omitted := opencode2SeedOmitting(t, documentWithAnUnsupportedServer,
		[][]string{{"mcp", "servers", "bad"}}, "mcp.**")

	require.NotEmpty(t, refused.Refusals)
	require.Empty(t, omitted.Refusals)
	require.Contains(t, string(omitted.Content), `"share": "manual"`)
	require.Contains(t, string(omitted.Content), `"ok"`)
	require.NotContains(t, string(omitted.Content), `"bad"`)
	require.NotContains(t, string(omitted.Content), "plain.example.com")
}

func TestOpencode2OmittingAServerRefusesWhileASettingStillRefersToIt(t *testing.T) {
	t.Parallel()
	for _, reference := range []string{
		`"permission":{"bad_*":"deny"}`, `"permission":{"bash":{"bad":"allow"}}`, `"default_agent":"bad"`,
		`"command":{"run":{"template":"use the bad server"}}`,
	} {
		document := `{"mcp":{"servers":{"bad":{"type":"remote","url":"http://plain.example.com/m"}}},` + reference + `}`

		result := opencode2SeedOmitting(t, document, [][]string{{"mcp", "servers", "bad"}}, "mcp.**", "command.**")

		require.Equal(t, []TransferReason{ReasonOmittedEntryReferenced}, reasons(result.Refusals), reference)
		require.Empty(t, result.Content, reference)
	}
}

func TestOpencode2OmittingAServerIgnoresNamesThatMerelyContainIt(t *testing.T) {
	t.Parallel()
	document := `{"share":"manual","mcp":{"servers":{"git":{"type":"remote","url":"http://plain.example.com/m"}}},` +
		`"command":{"run":{"template":"digital tools, forgit and git2"}}}`

	result := opencode2SeedOmitting(t, document, [][]string{{"mcp", "servers", "git"}}, "mcp.**", "command.**")

	require.Empty(t, result.Refusals, "digital, forgit and git2 hold git only inside a word")
}

func TestOmitEntriesRemovesOnlyTheNamedMembers(t *testing.T) {
	t.Parallel()
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON,
		[]byte(`{"a":{"b":{},"c":{}},"d":1}`), readback.MaxHashedBytes)
	require.NoError(t, err)

	removed, changed := omitEntries(
		document,
		omitEntriesOf([][]string{{"a", "b"}, {"a", "missing"}, {"x", "y"}, {"d"}}),
	)

	require.False(t, changed)
	require.Equal(t, [][]string{{"a", "b"}, {"d"}}, removed)
	require.Len(t, document.Root.Members, 1)
	require.Len(t, document.Root.Members[0].Value.Members, 1)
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
		removed := opencode2SeedOmitting(t, document, [][]string{{"mcp", "servers", ""}}, "mcp.**")

		require.NotEmpty(t, kept.Refusals, "the empty-id server refuses without the omission")
		require.Empty(t, removed.Refusals)
		require.NotContains(t, string(removed.Content), "x.example.com")
	})
}

func TestOpencode2OmittedNameReferencesAreFoundInAnyShapeAndCase(t *testing.T) {
	t.Parallel()
	server := `{"mcp":{"servers":{"my.server":{"type":"remote","url":"https://x.example.com/m",` +
		`"headers":{"Cookie":"x"}}}},`
	for _, reference := range []string{
		`"command":{"run":{"template":"call MY_SERVER_search now"}}}`,
		`"command":{"run":{"template":"use My.Server"}}}`,
		`"command":{"run":{"template":["a",["my_server"]]}}}`,
		`"command":{"my-server_x":{"template":"t"}}}`,
	} {
		result := opencode2SeedOmitting(t, server+reference, [][]string{{"mcp", "servers", "my.server"}},
			"mcp.**", "command.**")

		require.Equal(t, []TransferReason{ReasonOmittedEntryReferenced}, reasons(result.Refusals), reference)
	}
}

func TestOpencode2OmittedNameIsFoundWhenRepeatedOrOverlapping(t *testing.T) {
	t.Parallel()
	document := `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://x.example.com/m","headers":{"Cookie":"x"}}}},` +
		`"command":{"run":{"template":"jirajira and jira_x"}}}`

	result := opencode2SeedOmitting(t, document, [][]string{{"mcp", "servers", "jira"}}, "mcp.**", "command.**")

	require.Equal(t, []TransferReason{ReasonOmittedEntryReferenced}, reasons(result.Refusals),
		"jira_x is a reference even after the non-matching jirajira")
}

func TestTransferRefusesAReferenceToAnEntryTheUnitLeavesOutInAnotherFile(t *testing.T) {
	t.Parallel()
	result := Transfer(TransferRequest{
		Path: opencode2ConfigPath, Content: []byte(`{"command":{"run":{"template":"ask jira_search"}}}`),
		Policy: opencode2TransferPolicy(), Direction: TransferSeed, UserPatterns: patterns(t, "command.**"),
		DeclaredEnvVars: map[string][]string{}, OmitPaths: [][]string{{"mcp", "jira"}},
	})

	require.Equal(t, []TransferReason{ReasonOmittedEntryReferenced}, reasons(result.Refusals))
}

func omitEntriesOf(paths [][]string) []OmitEntry {
	entries := make([]OmitEntry, 0, len(paths))
	for _, path := range paths {
		entries = append(entries, OmitEntry{Path: path})
	}
	return entries
}

func TestOpencode2RecordsTheEntriesTheWalkLeftOut(t *testing.T) {
	t.Parallel()
	result := opencode2SeedOmitting(t, documentWithAnUnsupportedServer,
		[][]string{{"mcp", "servers", "bad"}, {"mcp", "servers", "missing"}}, "mcp.**")

	require.Equal(t, [][]string{{"mcp", "servers", "bad"}}, result.Omitted)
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

func TestOmittedEntryReasonsRankWithOtherValueRefusals(t *testing.T) {
	t.Parallel()
	require.Equal(t, refusalRank[ReasonValueOutsideDomain], refusalRank[ReasonOmittedEntryReferenced])
	require.Equal(t, refusalRank[ReasonValueOutsideDomain], refusalRank[ReasonOmittedEntryChanged])
	for _, reason := range []TransferReason{ReasonOmittedEntryReferenced, ReasonOmittedEntryChanged} {
		require.NotEmpty(t, ReasonMeaning(reason), reason)
		text := Render("opencode.jsonc", "opencode2", TransferSeed, []TransferRefusal{FileRefusal(reason)})
		require.NotEmpty(t, text, reason)
	}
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

// A top-level setting is a config key, not a name another setting refers to, so
// only the same key in another member counts as a reference to the one left out.
func TestReferencesOmittedEntryCountsOnlyTheSameKeyForATopLevelSetting(t *testing.T) {
	t.Parallel()
	for content, want := range map[string]bool{
		`{"plugins":["opencode-formatter"]}`:                        false,
		`{"command":{"formatter":{"template":"run formatter"}}}`:    false,
		`{"formatter":true}`:                                        true,
		`{"formatter":{"mine":{"command":["x"]}},"share":"manual"}`: true,
		`{"permissions":{"deny":["Edit(.claude/hooks/**)"]}}`:       false,
		`{"hooks":{}}`: true,
	} {
		document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), readback.MaxHashedBytes)
		require.NoError(t, err)
		require.Equal(t, want, ReferencesOmittedEntry(nil, document, [][]string{{"formatter"}, {"hooks"}}), content)
	}
	document, err := configdecode.ParseTransfer(
		configdecode.FormatJSON, []byte(`{"command":{"x":{"template":"formatter_run"}}}`), readback.MaxHashedBytes)
	require.NoError(t, err)
	require.True(t, ReferencesOmittedEntry(nil, document, [][]string{{"formatter"}, {"mcp", "servers", "formatter"}}),
		"a server of that name is still a name")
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
