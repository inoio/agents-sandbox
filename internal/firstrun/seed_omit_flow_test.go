package firstrun

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

const (
	configWithAnUnsupportedServer = `{"share":"manual","mcp":{"servers":{` +
		`"jira":{"type":"remote","url":"https://jira.example.com/m","headers":{"Cookie":"session=x"}},` +
		`"docs":{"type":"remote","url":"https://docs.example.com/m"}}}}`
	userAuthorizedMCP = "mcp.**"
)

func omitTestPatterns(t *testing.T, raw ...string) []keypattern.Pattern {
	t.Helper()
	var compiled []keypattern.Pattern
	for _, text := range raw {
		pattern, err := keypattern.Compile(text)
		require.NoError(t, err)
		compiled = append(compiled, pattern)
	}
	return compiled
}

func acceptOmissions(offers *[]OmitOffer) func(OmitOffer) bool {
	return func(offer OmitOffer) bool {
		*offers = append(*offers, offer)
		return true
	}
}

func TestSeedOffersToLeaveOutAServerWhoseTokenIsForAnotherPort(t *testing.T) {
	for _, credential := range []string{"tok-AAAAAAAAAAAA", "{env:JIRA_TOKEN}"} {
		var offers []OmitOffer

		slugDir, result, err := opencode2Seed(t, map[string]string{
			"opencode.jsonc": `{"share":"manual","mcp":{"servers":{"jira":{"type":"remote",` +
				`"url":"https://jira.example.com:8443/m","headers":{"Authorization":"Bearer ` + credential + `"}}}}}`,
		}, SeedOptions{Patterns: omitTestPatterns(t, userAuthorizedMCP), OmitEntries: acceptOmissions(&offers)})

		require.NoError(t, err)
		require.Len(t, offers, 1)
		require.Len(t, offers[0].Entries, 1)
		require.Contains(t, offers[0].Entries[0].Reason, "a port other than 443")
		require.Equal(t, [][]string{{"mcp", "servers", "jira"}}, result.OmittedEntries)
		managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
		require.True(t, ok)
		require.Contains(t, managed, `"share": "manual"`)
		require.NotContains(t, managed, "jira")
		require.NoFileExists(t, filepath.Join(slugDir, "env.secret.yaml"))
	}
}

func TestSeedOffersToLeaveOutAnUnsupportedServerAndImportsTheRest(t *testing.T) {
	var offers []OmitOffer

	slugDir, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": configWithAnUnsupportedServer},
		SeedOptions{Patterns: omitTestPatterns(t, userAuthorizedMCP), OmitEntries: acceptOmissions(&offers)})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Len(t, offers[0].Entries, 1)
	require.Equal(t, "mcp.servers.jira", strings.Join(offers[0].Entries[0].Location, "."))
	require.NotEmpty(t, offers[0].Entries[0].Reason)
	require.Equal(t, [][]string{{"mcp", "servers", "jira"}}, result.OmittedEntries)
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.Contains(t, managed, `"docs"`)
	require.Contains(t, managed, `"share": "manual"`)
	require.NotContains(t, managed, "jira")
	require.NotContains(t, managed, "session=x")
}

func TestSeedKeepsRefusingWhenTheOmissionIsDeclined(t *testing.T) {
	slugDir, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": configWithAnUnsupportedServer},
		SeedOptions{
			Patterns:    omitTestPatterns(t, userAuthorizedMCP),
			OmitEntries: func(OmitOffer) bool { return false },
		})

	require.Error(t, err)
	require.Empty(t, result.OmittedEntries)
	_, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.False(t, ok)
}

func TestSeedWithoutAnOmissionOfferRefusesAsBefore(t *testing.T) {
	slugDir, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": configWithAnUnsupportedServer},
		SeedOptions{Patterns: omitTestPatterns(t, userAuthorizedMCP)})

	require.Error(t, err)
	_, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.False(t, ok)
}

// Only a whole server may be left out: a refusal elsewhere is not helped by it.
func TestSeedOffersNoOmissionWhenOtherSettingsStillRefuse(t *testing.T) {
	offered := false
	document := `{"mcp":{"servers":{"jira":{"type":"remote","url":"http://plain.example.com/m"}}},` +
		`"provider":{"p":{"options":{"apiKey":"${UNDECLARED}"}}}}`

	_, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		Patterns:    omitTestPatterns(t, userAuthorizedMCP),
		OmitEntries: func(OmitOffer) bool { offered = true; return true },
	})

	require.Error(t, err)
	require.False(t, offered)
}

// A remaining setting that refers to the dropped server keeps the import refused.
func TestSeedOffersNoOmissionWhenASettingRefersToTheServer(t *testing.T) {
	offered := false
	document := `{"permission":{"jira_*":"deny"},"mcp":{"servers":{` +
		`"jira":{"type":"remote","url":"https://jira.example.com/m","headers":{"Cookie":"x"}}}}}`

	_, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		Patterns:    omitTestPatterns(t, userAuthorizedMCP, "permission.**"),
		OmitEntries: func(OmitOffer) bool { offered = true; return true },
	})

	require.Error(t, err)
	require.False(t, offered)
}

func TestSeedNamesAServerIdOutsideTheGrammarOnlyByPosition(t *testing.T) {
	var offers []OmitOffer
	document := `{"mcp":{"servers":{"Jira Prod":{"type":"remote","url":"https://jira.example.com/m","headers":{"Cookie":"x"}}}}}`

	_, _, _ = opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		Patterns: omitTestPatterns(t, userAuthorizedMCP), OmitEntries: acceptOmissions(&offers),
	})

	require.NotEmpty(t, offers)
	for _, offer := range offers {
		for _, entry := range offer.Entries {
			require.NotContains(t, strings.Join(entry.Location, "."), "Jira")
		}
	}
}

// An omission never touches the secret store or a setting of another server.
func TestSeedOmissionWritesNoSecretFile(t *testing.T) {
	var offers []OmitOffer

	slugDir, _, err := opencode2SeedAfter(t, map[string]string{"opencode.jsonc": configWithAnUnsupportedServer},
		SeedOptions{Patterns: omitTestPatterns(t, userAuthorizedMCP), OmitEntries: acceptOmissions(&offers)},
		func(configpaths.ConfigPaths, string) {})

	require.NoError(t, err)
	_, statErr := os.Stat(filepath.Join(slugDir, "env.secret.yaml"))
	require.ErrorIs(t, statErr, os.ErrNotExist)
}

// A reference in another member of the unit keeps the import refused.
func TestSeedOffersNoOmissionWhenAnotherMemberRefersToTheServer(t *testing.T) {
	offered := false

	_, _, err := opencode2SeedInOrder(t, [][2]string{
		{"opencode.json", `{"command":{"run":{"template":"ask jira_search"}}}`},
		{"opencode.jsonc", configWithAnUnsupportedServer},
	}, SeedOptions{
		Patterns:    omitTestPatterns(t, userAuthorizedMCP, "command.**"),
		OmitEntries: func(OmitOffer) bool { offered = true; return true },
	})

	require.Error(t, err)
	require.False(t, offered)
}

// The omission names one file's entry: a same-named server in another file is
// not dropped without being named, the import stays refused.
func TestSeedNeverDropsASameNamedServerOfAnotherMember(t *testing.T) {
	_, _, err := opencode2SeedInOrder(t, [][2]string{
		{"opencode.json", `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://other.example.com/m"}}}}`},
		{"opencode.jsonc", configWithAnUnsupportedServer},
	}, SeedOptions{
		Patterns:    omitTestPatterns(t, userAuthorizedMCP),
		OmitEntries: func(OmitOffer) bool { return true },
	})

	require.Error(t, err)
}

// The omission runs before the declare offer, which then sees the reduced file.
func TestSeedAcceptsTheOmissionAndTheDeclareOfferTogether(t *testing.T) {
	var declared []string
	document := `{"command":{"run":{"template":"ask"}},"mcp":{"servers":{"jira":{"type":"remote",` +
		`"url":"https://jira.example.com/m","headers":{"Cookie":"x"}}}}}`

	slugDir, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		Patterns:    omitTestPatterns(t, userAuthorizedMCP),
		OmitEntries: func(OmitOffer) bool { return true },
		Declare: func(offer DeclareOffer) ([]string, bool) {
			pattern, _ := offer.Pattern(0)
			declared = append(declared, pattern)
			return declared, true
		},
	})

	require.NoError(t, err)
	require.Equal(t, [][]string{{"mcp", "servers", "jira"}}, result.OmittedEntries)
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.Contains(t, managed, `"command"`)
	require.NotContains(t, managed, "jira")
}

const (
	cookieServer = `"type":"remote","url":"https://%s.example.com/m","headers":{"Cookie":"x"}`
	cleanMember  = `{"share":"manual"}`
)

func cookieServerConfig(ids ...string) string {
	servers := make([]string, 0, len(ids))
	for _, id := range ids {
		servers = append(servers, `"`+id+`":{`+strings.ReplaceAll(cookieServer, "%s", id)+`}`)
	}
	return `{"mcp":{"servers":{` + strings.Join(servers, ",") + `}}}`
}

func offeredHostFiles(offers []OmitOffer) []string {
	files := make([]string, 0, len(offers))
	for _, offer := range offers {
		files = append(files, filepath.Base(offer.HostPath))
	}
	return files
}

// The offer walks every member: one that needs nothing, cannot be fixed, or was
// declined does not stop the members after it.
func TestSeedOffersOmissionPerMemberPastCleanUnfixableAndDeclinedOnes(t *testing.T) {
	cases := map[string]struct {
		files    [][2]string
		accept   func(OmitOffer) bool
		wantOffs []string
	}{
		"a clean member first": {
			files:    [][2]string{{"opencode.json", cleanMember}, {"opencode.jsonc", cookieServerConfig("jira")}},
			accept:   func(OmitOffer) bool { return true },
			wantOffs: []string{"opencode.jsonc"},
		},
		"an unfixable member first": {
			files: [][2]string{
				{"opencode.json", `{"mcp":{"servers":{"wiki":{"type":"remote","url":"https://wiki.example.com/m",` +
					`"headers":{"Cookie":"x"}}}},"provider":{"p":{"options":{"apiKey":"${UNDECLARED}"}}}}`},
				{"opencode.jsonc", cookieServerConfig("jira")},
			},
			accept:   func(OmitOffer) bool { return true },
			wantOffs: []string{"opencode.jsonc"},
		},
		"a declined member first": {
			files: [][2]string{
				{"opencode.json", cookieServerConfig("wiki")}, {"opencode.jsonc", cookieServerConfig("jira")},
			},
			accept:   func(OmitOffer) bool { return false },
			wantOffs: []string{"opencode.json", "opencode.jsonc"},
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			var offers []OmitOffer

			_, _, _ = opencode2SeedInOrder(t, testCase.files, SeedOptions{
				Patterns: omitTestPatterns(t, userAuthorizedMCP),
				OmitEntries: func(offer OmitOffer) bool {
					offers = append(offers, offer)
					return testCase.accept(offer)
				},
			})

			require.Equal(t, testCase.wantOffs, offeredHostFiles(offers))
		})
	}
}

// A reference in a member after the omitting one blocks the offer; a member
// that refuses on its own anyway does not.
func TestSeedChecksTheMembersAfterTheOmittingOneForReferences(t *testing.T) {
	reference := `{"command":{"run":{"template":"ask jira_search"}}}`
	cases := map[string]struct {
		other      string
		wantOffers []string
	}{
		"a clean referencing member": {other: reference, wantOffers: []string{}},
		"a member refusing for its own": {
			other: `{"mcp":{"servers":{"wiki":{"type":"remote","url":"https://wiki.example.com/m",` +
				`"headers":{"Cookie":"x"}}}},"command":{"run":{"template":"ask jira_search"}}}`,
			wantOffers: []string{"opencode.jsonc"},
		},
		"a member without any reference": {other: cleanMember, wantOffers: []string{"opencode.json"}},
		"a member refusing and unrelated": {
			other: `{"provider":{"p":{"options":{"apiKey":"${UNDECLARED}"}}}}`, wantOffers: []string{"opencode.json"},
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			var offers []OmitOffer

			_, _, _ = opencode2SeedInOrder(t, [][2]string{
				{"opencode.json", cookieServerConfig("jira")}, {"opencode.jsonc", testCase.other},
			}, SeedOptions{
				Patterns: omitTestPatterns(t, userAuthorizedMCP, "command.**"),
				OmitEntries: func(offer OmitOffer) bool {
					offers = append(offers, offer)
					return false
				},
			})

			require.Equal(t, testCase.wantOffers, offeredHostFiles(offers))
		})
	}
}

// Entries whose ids cannot be shown are numbered from one, in order.
func TestSeedNumbersUnshowableServerIdsFromOne(t *testing.T) {
	var offers []OmitOffer
	document := `{"mcp":{"servers":{` +
		`"Jira A":{"type":"remote","url":"https://a.example.com/m","headers":{"Cookie":"x"}},` +
		`"Jira B":{"type":"remote","url":"https://b.example.com/m","headers":{"Cookie":"x"}}}}}`

	_, _, _ = opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		Patterns: omitTestPatterns(t, userAuthorizedMCP), OmitEntries: acceptOmissions(&offers),
	})

	require.Len(t, offers, 1)
	require.Equal(t, [][]string{{"mcp", "servers", "<key 1>"}, {"mcp", "servers", "<key 2>"}},
		[][]string{offers[0].Entries[0].Location, offers[0].Entries[1].Location})
}

// Without a declare offer an omission offer still works, and a member with an
// unreviewed path is not offered for declaring.
func TestSeedOffersOmissionWithoutADeclareOffer(t *testing.T) {
	var offers []OmitOffer

	_, _, err := opencode2SeedInOrder(t, [][2]string{
		{"opencode.json", `{"theme":"x"}`}, {"opencode.jsonc", cookieServerConfig("jira")},
	}, SeedOptions{Patterns: omitTestPatterns(t, userAuthorizedMCP), OmitEntries: acceptOmissions(&offers)})

	require.Error(t, err, "the unreviewed path still refuses without a declare offer")
	require.Equal(t, []string{"opencode.jsonc"}, offeredHostFiles(offers))
}

// A valid server before the refusing one is not offered, and does not hide it.
func TestSeedOffersOnlyTheRefusingServerAfterAValidOne(t *testing.T) {
	var offers []OmitOffer
	document := `{"mcp":{"servers":{"ok":{"type":"remote","url":"https://ok.example.com/m"},` +
		`"jira":{"type":"remote","url":"https://jira.example.com/m","headers":{"Cookie":"x"}}}}}`

	_, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		Patterns: omitTestPatterns(t, userAuthorizedMCP), OmitEntries: acceptOmissions(&offers),
	})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Len(t, offers[0].Entries, 1)
	require.Equal(t, []string{"mcp", "servers", "jira"}, offers[0].Entries[0].Location)
}

// Each offered entry shows the reason of its own refusal, and a healthy server
// whose name a setting mentions is never offered, nor dropped with the others.
func TestSeedAttributesRefusalsToTheEntryThatCausesThem(t *testing.T) {
	var offers []OmitOffer
	document := `{"mcp":{"servers":{` +
		`"ok":{"type":"remote","url":"https://ok.example.com/m"},` +
		`"jira":{"type":"remote","url":"https://jira.example.com/m","headers":{"Cookie":"x"}},` +
		`"wiki":{"type":"remote","url":"https://wiki.example.com/m","headers":{"Cookie":"y"}}}},` +
		`"command":{"run":{"template":"ask ok_search"}}}`

	slugDir, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		Patterns: omitTestPatterns(t, userAuthorizedMCP, "command.**"), OmitEntries: acceptOmissions(&offers),
	})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Equal(t, [][]string{{"mcp", "servers", "jira"}, {"mcp", "servers", "wiki"}}, result.OmittedEntries)
	managed, _ := managedOpencode2(slugDir, "opencode.jsonc")
	require.Contains(t, managed, `"ok"`)
}

// An omission is reported only when the import installed something.
func TestSeedReportsNoOmissionWhenTheWholeUnitRefuses(t *testing.T) {
	_, result, err := opencode2SeedInOrder(t, [][2]string{
		{"opencode.json", `{"provider":{"p":{"options":{"apiKey":"${UNDECLARED}"}}}}`},
		{"opencode.jsonc", cookieServerConfig("jira")},
	}, SeedOptions{Patterns: omitTestPatterns(t, userAuthorizedMCP), OmitEntries: func(OmitOffer) bool { return true }})

	require.Error(t, err)
	require.Empty(t, result.OmittedEntries)
}

// Each offered entry carries the reason of its own refusal.
func TestSeedShowsEachEntryItsOwnReason(t *testing.T) {
	var offers []OmitOffer
	document := `{"mcp":{"servers":{` +
		`"jira":{"type":"remote","url":"https://jira.example.com/m","headers":{"Cookie":"x"}},` +
		`"wiki":{"type":"local","command":["x"],"environment":{"API_KEY":"sk-ant-api03-aaaaaaaaaaaaaaaaaaaaaaaa"}}}}}`

	_, _, _ = opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		Patterns: omitTestPatterns(t, userAuthorizedMCP), OmitEntries: acceptOmissions(&offers),
	})

	require.Len(t, offers, 1)
	require.Equal(t, []OmittedEntry{
		{
			Location: []string{"mcp", "servers", "jira"},
			Reason:   transfer.ReasonMeaning(transfer.ReasonMCPHeaderUnsupported),
		},
		{Location: []string{"mcp", "servers", "wiki"}, Reason: transfer.ReasonMeaning(transfer.ReasonExcludedPath)},
	}, offers[0].Entries)
}

// A server that only needs declaring is offered for omission too: the user may
// leave it out instead of authorizing it.
func TestSeedOffersToLeaveOutAServerThatOnlyNeedsDeclaring(t *testing.T) {
	var offers []OmitOffer
	document := `{"mcp":{"servers":{` +
		`"jira":{"type":"remote","url":"https://jira.example.com/m","headers":{"Cookie":"x"}},` +
		`"other":{"type":"remote","url":"https://other.example.com/m"}}}}`

	_, _, _ = opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		Patterns: omitTestPatterns(t, "mcp.servers.jira.**"), OmitEntries: acceptOmissions(&offers),
	})

	require.Len(t, offers, 1)
	require.Equal(t, []OmittedEntry{
		{
			Location: []string{"mcp", "servers", "jira"},
			Reason:   transfer.ReasonMeaning(transfer.ReasonMCPHeaderUnsupported),
		},
		{
			Location: []string{"mcp", "servers", "other"},
			Reason:   transfer.ReasonMeaning(transfer.ReasonUnsupportedPath),
		},
	}, offers[0].Entries)
}

// A setting in a member the transfer never copies still keeps the import refused.
func TestSeedOffersNoOmissionWhenAnUncopiedMemberRefersToTheServer(t *testing.T) {
	offered := false

	_, _, err := opencode2SeedInOrder(t, [][2]string{
		{"config.json", `{"command":{"run":{"template":"ask jira_search"}}}`},
		{"opencode.jsonc", cookieServerConfig("jira")},
	}, SeedOptions{
		Patterns:    omitTestPatterns(t, userAuthorizedMCP),
		OmitEntries: func(OmitOffer) bool { offered = true; return true },
	})

	require.Error(t, err)
	require.False(t, offered)
}

// A member that refuses on its own and still refers to the server keeps the
// import refused, so no omission is offered for it.
func TestSeedOffersNoOmissionWhenARefusingMemberStillRefersToTheServer(t *testing.T) {
	offered := false

	_, _, err := opencode2SeedInOrder(t, [][2]string{
		{"opencode.json", cookieServerConfig("jira")},
		{"opencode.jsonc", `{"command":{"run":{"template":"ask jira_search"}}}`},
	}, SeedOptions{
		Patterns:    omitTestPatterns(t, userAuthorizedMCP),
		OmitEntries: func(OmitOffer) bool { offered = true; return true },
	})

	require.Error(t, err)
	require.False(t, offered, "the second member's command is declarable, and refers to jira after the omission")
}

// An entry that changes between the offer and the lock is not left out, and the
// unit is refused: the user agreed to leave out a different server.
func TestSeedRefusesWhenAnAcceptedEntryChangedBeforeTheLock(t *testing.T) {
	var hostDir string
	replaced := `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://other.example.com/m"}}}}`
	accept := func(OmitOffer) bool {
		require.NoError(t, os.WriteFile(filepath.Join(hostDir, "opencode.jsonc"), []byte(replaced), 0o600))
		return true
	}

	slugDir, result, err := opencode2SeedAfter(t, map[string]string{"opencode.jsonc": cookieServerConfig("jira")},
		SeedOptions{Patterns: omitTestPatterns(t, userAuthorizedMCP), OmitEntries: accept},
		func(_ configpaths.ConfigPaths, dir string) { hostDir = dir })

	require.Error(t, err)
	require.Empty(t, result.OmittedEntries)
	_, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.False(t, ok)
}

// An accepted entry that vanished before the lock is not reported as left out.
func TestSeedReportsOnlyTheEntriesTheLockedWalkLeftOut(t *testing.T) {
	var hostDir string
	vanished := `{"share":"manual"}`
	accept := func(OmitOffer) bool {
		require.NoError(t, os.WriteFile(filepath.Join(hostDir, "opencode.jsonc"), []byte(vanished), 0o600))
		return true
	}

	_, result, err := opencode2SeedAfter(t, map[string]string{"opencode.jsonc": cookieServerConfig("jira")},
		SeedOptions{Patterns: omitTestPatterns(t, userAuthorizedMCP), OmitEntries: accept},
		func(_ configpaths.ConfigPaths, dir string) { hostDir = dir })

	require.NoError(t, err)
	require.Empty(t, result.OmittedEntries)
}

// A reference that appears in an uncopied member after the offer refuses under the lock.
func TestSeedRefusesWhenAnUncopiedMemberStartsReferringToTheServerAfterTheOffer(t *testing.T) {
	var hostDir string
	accept := func(OmitOffer) bool {
		require.NoError(t, os.WriteFile(filepath.Join(hostDir, "config.json"),
			[]byte(`{"command":{"run":{"template":"ask jira_search"}}}`), 0o600))
		return true
	}

	slugDir, result, err := opencode2SeedAfter(t, map[string]string{
		"config.json": cleanMember, "opencode.jsonc": cookieServerConfig("jira"),
	}, SeedOptions{Patterns: omitTestPatterns(t, userAuthorizedMCP), OmitEntries: accept},
		func(_ configpaths.ConfigPaths, dir string) { hostDir = dir })

	require.Error(t, err)
	require.Empty(t, result.OmittedEntries)
	_, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.False(t, ok)
}

func TestSeedReportsTheEntriesOfSeveralFilesThatWereLeftOut(t *testing.T) {
	_, result, err := opencode2SeedInOrder(t, [][2]string{
		{"opencode.json", cookieServerConfig("jira", "wiki")},
		{"opencode.jsonc", cookieServerConfig("docs")},
	}, SeedOptions{Patterns: omitTestPatterns(t, userAuthorizedMCP), OmitEntries: func(OmitOffer) bool { return true }})

	require.NoError(t, err)
	require.ElementsMatch(t, [][]string{
		{"mcp", "servers", "jira"}, {"mcp", "servers", "wiki"}, {"mcp", "servers", "docs"},
	}, result.OmittedEntries)
}

// Of two accepted entries, only the one still in the file at the lock is reported.
func TestSeedReportsOnlyTheAcceptedEntryThatIsStillThere(t *testing.T) {
	var hostDir string
	accept := func(OmitOffer) bool {
		require.NoError(
			t,
			os.WriteFile(filepath.Join(hostDir, "opencode.jsonc"), []byte(cookieServerConfig("wiki")), 0o600),
		)
		return true
	}

	_, result, err := opencode2SeedAfter(t, map[string]string{"opencode.jsonc": cookieServerConfig("jira", "wiki")},
		SeedOptions{Patterns: omitTestPatterns(t, userAuthorizedMCP), OmitEntries: accept},
		func(_ configpaths.ConfigPaths, dir string) { hostDir = dir })

	require.NoError(t, err)
	require.Equal(t, [][]string{{"mcp", "servers", "wiki"}}, result.OmittedEntries)
}

func TestSeedOffersToLeaveOutACustomFormatterAndImportsTheRest(t *testing.T) {
	var offers []OmitOffer
	document := `{"share":"manual","formatter":{"mine":{"command":["./fmt.sh","$FILE"],"extensions":[".go"]}}}`

	slugDir, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document},
		SeedOptions{OmitEntries: acceptOmissions(&offers)})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Equal(t, []string{"formatter"}, offers[0].Entries[0].Location)
	require.Equal(t, [][]string{{"formatter"}}, result.OmittedEntries)
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.Contains(t, managed, `"share": "manual"`)
	require.NotContains(t, managed, "formatter")
	require.NotContains(t, managed, "fmt.sh")
}

// Another file of the unit that switches formatters on would run the built-ins
// in place of the dropped table.
func TestSeedOffersNoFormatterOmissionWhenAnotherFileSetsFormatter(t *testing.T) {
	offered := false

	_, _, err := opencode2Seed(t, map[string]string{
		"opencode.json":  `{"formatter":true}`,
		"opencode.jsonc": `{"formatter":{"mine":{"command":["x"]}}}`,
	}, SeedOptions{OmitEntries: func(OmitOffer) bool { offered = true; return true }})

	require.Error(t, err)
	require.False(t, offered)
}

// Text that holds the word "formatter" does not refer to the table.
func TestSeedOffersTheFormatterOmissionBesideTextMentioningAFormatter(t *testing.T) {
	var offers []OmitOffer
	document := `{"command":{"tidy":{"template":"run the formatter"}},"formatter":{"mine":{"command":["x"]}}}`

	_, result, err := opencode2Seed(t, map[string]string{
		"opencode.json":  `{"command":{"other":{"template":"no formatter here"}}}`,
		"opencode.jsonc": document,
	}, SeedOptions{Patterns: omitTestPatterns(t, "command.**"), OmitEntries: acceptOmissions(&offers)})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Equal(t, [][]string{{"formatter"}}, result.OmittedEntries)
}

// An omitted server's header value is no secret anywhere, so a setting that
// holds it too may not be copied.
func TestSeedRefusesWhenAnOmittedEntrysCredentialStaysInASetting(t *testing.T) {
	var offers []OmitOffer
	document := `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://jira.example.com/m",` +
		`"headers":{"Cookie":"opaque-value-1"}}}},"command":{"run":{"template":"opaque-value-1"}}}`

	_, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		Patterns: omitTestPatterns(t, userAuthorizedMCP, "command.**"), OmitEntries: acceptOmissions(&offers),
	})

	require.ErrorContains(t, err, "it holds a credential")
	require.Len(t, offers, 1)
}
