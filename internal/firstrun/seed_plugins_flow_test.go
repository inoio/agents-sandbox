package firstrun

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/learnpatterns"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// decidePlugins answers each plugin question by the name shown; an unlisted
// name is left out.
func decidePlugins(asked *[]string, decisions map[string]PluginDecision) func(PluginOffer) PluginDecision {
	return func(offer PluginOffer) PluginDecision {
		*asked = append(*asked, offer.Plugin.Shown)
		if decision, ok := decisions[offer.Plugin.Shown]; ok {
			return decision
		}
		return PluginLeaveOut
	}
}

func savedOpencode2Patterns() []string {
	var saved []string
	for _, pattern := range learnpatterns.Load(configpaths.Get(), "widget-abc", "opencode2").Patterns {
		saved = append(saved, pattern.String())
	}
	return saved
}

func TestSeedAsksPerPluginAndImportsOnlyTheChosenOnes(t *testing.T) {
	var asked []string
	document := `{"share":"manual","plugins":["wanted@1.0.0","unwanted","./local.ts"]}`

	slugDir, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		SelectPlugin: decidePlugins(&asked, map[string]PluginDecision{"wanted@1.0.0": PluginImport}),
	})

	require.NoError(t, err)
	require.Equal(t, []string{"wanted@1.0.0", "unwanted", "./local.ts"}, asked)
	require.Equal(t, []string{"unwanted", "./local.ts"}, result.LeftOutPlugins)
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.Contains(t, managed, "wanted@1.0.0")
	require.NotContains(t, managed, "unwanted")
	require.NotContains(t, managed, "local.ts")
	require.Equal(t, []string{"plugins.**"}, savedOpencode2Patterns(), "the write-back holds the imported list fixed")
}

func TestSeedSavesNoPluginPatternWhenEveryPluginIsLeftOut(t *testing.T) {
	var asked []string

	slugDir, result, err := opencode2Seed(t,
		map[string]string{"opencode.jsonc": `{"share":"manual","plugin":["a"]}`},
		SeedOptions{SelectPlugin: decidePlugins(&asked, nil)})

	require.NoError(t, err)
	require.Equal(t, []string{"a"}, result.LeftOutPlugins)
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.NotContains(t, managed, "plugin")
	require.Empty(t, savedOpencode2Patterns())
}

// A saved pattern covers the whole list, so it must not answer for a plugin.
func TestSeedAsksAgainDespiteASavedPluginPattern(t *testing.T) {
	var asked []string

	slugDir, _, err := opencode2Seed(t,
		map[string]string{"opencode.jsonc": `{"share":"manual","plugins":["a","b"]}`},
		SeedOptions{
			Patterns:     omitTestPatterns(t, "plugins.**"),
			SelectPlugin: decidePlugins(&asked, map[string]PluginDecision{"a": PluginImport}),
		})

	require.NoError(t, err)
	require.Equal(t, []string{"a", "b"}, asked)
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.NotContains(t, managed, `"b"`)
}

func TestSeedStopsWhenTheUserKeepsAPluginThatCannotBeImported(t *testing.T) {
	var asked []string

	slugDir, result, err := opencode2Seed(t,
		map[string]string{"opencode.jsonc": `{"plugins":["./local.ts","a"]}`},
		SeedOptions{SelectPlugin: decidePlugins(&asked, map[string]PluginDecision{"./local.ts": PluginStop})})

	require.Error(t, err)
	require.Equal(t, []string{"./local.ts"}, asked)
	require.Empty(t, result.LeftOutPlugins)
	_, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.False(t, ok)
}

func TestSeedAsksNoPluginQuestionWhenTheFileCannotBeImported(t *testing.T) {
	var asked []string
	document := `{"plugins":["a"],"provider":{"p":{"options":{"apiKey":"${UNDECLARED}"}}}}`

	_, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document},
		SeedOptions{SelectPlugin: decidePlugins(&asked, nil)})

	require.Error(t, err)
	require.Empty(t, asked)
}

// The dry run covers every member, so a second file with plugins does not hide
// the first file's questions.
func TestSeedAsksForThePluginsOfEveryFile(t *testing.T) {
	var offers []PluginOffer

	_, result, err := opencode2Seed(t, map[string]string{
		"opencode.json":  `{"plugins":["a"]}`,
		"opencode.jsonc": `{"plugins":["./b.ts"]}`,
	}, SeedOptions{SelectPlugin: func(offer PluginOffer) PluginDecision {
		offers = append(offers, offer)
		return PluginLeaveOut
	}})

	require.NoError(t, err)
	require.Len(t, offers, 2)
	require.ElementsMatch(t, []string{"a", "./b.ts"}, result.LeftOutPlugins)
	kinds := map[string]transfer.PluginKind{}
	for _, offer := range offers {
		kinds[offer.Plugin.Shown] = offer.Plugin.Kind
		require.True(t, strings.HasSuffix(offer.ScopeDir, "opencode2"), offer.ScopeDir)
	}
	require.Equal(
		t,
		map[string]transfer.PluginKind{"a": transfer.PluginImportable, "./b.ts": transfer.PluginLocalPath},
		kinds,
	)
}

// The questions come although the file also needs a later offer.
func TestSeedAsksPerPluginBesideAnOmission(t *testing.T) {
	var asked []string
	var offers []OmitOffer

	_, result, err := opencode2Seed(t,
		map[string]string{"opencode.jsonc": `{"plugins":["./a.ts"],"formatter":{"x":{"command":["x"]}}}`},
		SeedOptions{SelectPlugin: decidePlugins(&asked, nil), OmitEntries: acceptOmissions(&offers)})

	require.NoError(t, err)
	require.Equal(t, []string{"./a.ts"}, asked)
	require.Len(t, offers, 1)
	require.Equal(t, [][]string{{"formatter"}}, result.OmittedEntries)
	require.Equal(t, []string{"./a.ts"}, result.LeftOutPlugins)
}

// The dry run that precedes the secret offer answers the plugins itself.
func TestSeedOffersASecretBesidePluginsWithoutAskingTwice(t *testing.T) {
	var asked []string
	var secrets []SecretOffer
	document := `{"plugins":["a"],"provider":{"openrouter":{"options":{"apiKey":"{env:OPENROUTER_API_KEY}"}}}}`

	_, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
		SelectPlugin:  decidePlugins(&asked, nil),
		CreateSecrets: acceptSecretOffers(&secrets),
		LookupEnv:     hostEnvironment(map[string]string{"OPENROUTER_API_KEY": hostSecretValue}),
	})

	require.NoError(t, err)
	require.Len(t, secrets, 1)
	require.Equal(t, []string{"a"}, asked)
}

// Stopping at a later file drops the answers given for the earlier ones, and no
// later offer imports the list by another name.
func TestSeedOffersNothingMoreOnceThePluginQuestionsStop(t *testing.T) {
	asked, later := 0, 0

	slugDir, result, err := opencode2SeedInOrder(t, [][2]string{
		{"opencode.json", `{"plugins":["a"]}`},
		{"opencode.jsonc", `{"plugins":["b"],"formatter":{"x":{"command":["x"]}}}`},
	}, SeedOptions{
		SelectPlugin: func(PluginOffer) PluginDecision {
			asked++
			if asked == 1 {
				return PluginLeaveOut
			}
			return PluginStop
		},
		OmitEntries: func(OmitOffer) bool { later++; return true },
		Declare:     func(DeclareOffer) ([]string, bool) { later++; return []string{"plugins.**"}, true },
	})

	require.ErrorContains(t, err, "The import stopped at the plugin `b`, which you neither imported nor left out.")
	require.Equal(t, 2, asked)
	require.Zero(t, later)
	require.Empty(t, result.LeftOutPlugins)
	_, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.False(t, ok)
}

// A plugin name too long to show has no import answer; declining to leave it
// out must not lead to an offer that installs it.
func TestSeedNeverDeclaresAPluginItCouldNotShow(t *testing.T) {
	later := 0

	slugDir, _, err := opencode2Seed(t,
		map[string]string{"opencode.jsonc": `{"plugins":["` + strings.Repeat("a", 101) + `"]}`},
		SeedOptions{
			SelectPlugin: func(PluginOffer) PluginDecision { return PluginStop },
			Declare:      func(DeclareOffer) ([]string, bool) { later++; return []string{"plugins.**"}, true },
		})

	require.ErrorContains(t, err, "stopped at the plugin `entry 1 of plugins`")
	require.Zero(t, later)
	_, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.False(t, ok)
}

// Another file keeps the unit from importing, so no plugin question comes, and
// the declare offer does not take its place; it still covers other settings.
func TestSeedDeclaresNoPluginListItCouldAskAbout(t *testing.T) {
	for name, testCase := range map[string]struct {
		document string
		declared int
	}{
		"a plugin list":                {document: `{"plugins":["a"]}`, declared: 0},
		"a plugin list beside another": {document: `{"command":{"x":{"template":"y"}},"plugins":["a"]}`, declared: 0},
		"a list with nothing to ask":   {document: `{"plugins":[]}`, declared: 1},
		"another setting":              {document: `{"command":{"x":{"template":"y"}}}`, declared: 1},
	} {
		t.Run(name, func(t *testing.T) {
			var asked []string
			declared := 0

			_, _, err := opencode2SeedInOrder(t, [][2]string{
				{"opencode.json", `{"provider":{"p":{"options":{"apiKey":"${UNDECLARED}"}}}}`},
				{"opencode.jsonc", testCase.document},
			}, SeedOptions{
				SelectPlugin: decidePlugins(&asked, nil),
				Declare:      func(DeclareOffer) ([]string, bool) { declared++; return nil, false },
			})

			require.Error(t, err)
			require.Empty(t, asked)
			require.Equal(t, testCase.declared, declared)
		})
	}
}

func TestSeedDeclaresTheOtherFilesBesideAPluginListItCouldAskAbout(t *testing.T) {
	var asked, declared []string

	_, _, err := opencode2SeedInOrder(t, [][2]string{
		{"config.json", `{"permission":"allow"}`},
		{"opencode.json", `{"plugins":["a"]}`},
		{"opencode.jsonc", `{"command":{"x":{"template":"y"}}}`},
	}, SeedOptions{
		SelectPlugin: decidePlugins(&asked, nil),
		Declare: func(offer DeclareOffer) ([]string, bool) {
			declared = append(declared, filepath.Base(offer.HostPath))
			return nil, false
		},
	})

	require.Error(t, err)
	require.Empty(t, asked)
	require.Equal(t, []string{"opencode.jsonc"}, declared)
}

// The install refuses over an existing managed copy whatever the answers are.
func TestSeedAsksNoPluginQuestionWhenAManagedCopyExists(t *testing.T) {
	var asked []string

	_, _, err := opencode2SeedAfter(t, map[string]string{"opencode.jsonc": `{"plugins":["a"]}`},
		SeedOptions{SelectPlugin: decidePlugins(&asked, nil)},
		func(paths configpaths.ConfigPaths, _ string) {
			dir := filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2")
			require.NoError(t, os.MkdirAll(dir, 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "opencode.jsonc"), []byte(`{}`), 0o600))
		})

	require.ErrorContains(t, err, "already exists")
	require.Empty(t, asked)
}

func TestSeedDeclaresAnotherSettingBesideAKeptPlugin(t *testing.T) {
	slugDir, _, err := opencode2Seed(t,
		map[string]string{"opencode.jsonc": `{"plugins":["a"],"command":{"x":{"template":"y"}}}`},
		SeedOptions{
			SelectPlugin: func(PluginOffer) PluginDecision { return PluginImport },
			Declare: func(offer DeclareOffer) ([]string, bool) {
				pattern, ok := offer.Pattern(0)
				return []string{pattern}, ok
			},
		})

	require.NoError(t, err)
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.Contains(t, managed, `"command"`)
	require.Contains(t, managed, `"plugins"`)
}

func TestSeedAsksNothingOfAConfigWithoutPlugins(t *testing.T) {
	var asked []string

	_, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": `{"share":"manual"}`},
		SeedOptions{SelectPlugin: decidePlugins(&asked, nil)})

	require.NoError(t, err)
	require.Empty(t, asked)
}

// Consent covers the plugins one import asked about, so a saved pattern, which
// covers whatever the list holds, never imports one.
func TestSeedNeverImportsAPluginOnASavedPatternAlone(t *testing.T) {
	stop := func(PluginOffer) PluginDecision { return PluginStop }
	for name, testCase := range map[string]struct {
		document string
		decide   func(PluginOffer) PluginDecision
	}{
		"the prompt ends without an answer": {document: `{"plugins":["unapproved"]}`, decide: stop},
		"a non-interactive run":             {document: `{"plugins":["unapproved"]}`, decide: nil},
		"a legacy list":                     {document: `{"plugin":["unapproved"]}`, decide: nil},
	} {
		t.Run(name, func(t *testing.T) {
			slugDir, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": testCase.document}, SeedOptions{
				Patterns: omitTestPatterns(t, "plugin.**", "plugins.**"), SelectPlugin: testCase.decide,
			})

			require.Error(t, err)
			_, ok := managedOpencode2(slugDir, "opencode.jsonc")
			require.False(t, ok)
		})
	}
}

// seedWithConfigChangedBeforeTheLock replaces the first file's content between
// the questions and the walk under the lock.
func seedWithConfigChangedBeforeTheLock(
	t *testing.T, files map[string]string, changed string, opts SeedOptions,
) (string, error) {
	t.Helper()
	var hostDir string
	acquire := acquireSeedLock
	t.Cleanup(func() { acquireSeedLock = acquire })
	acquireSeedLock = func(slug, name string, onWait func()) (func(), error) {
		require.NoError(t, os.WriteFile(filepath.Join(hostDir, "opencode.jsonc"), []byte(changed), 0o600))
		return acquire(slug, name, onWait)
	}
	slugDir, _, err := opencode2SeedAfter(t, files, opts,
		func(_ configpaths.ConfigPaths, dir string) { hostDir = dir })
	return slugDir, err
}

// Whatever the user accepts, a list may not gain an entry nobody asked about.
func TestSeedRefusesAPluginThatAppearsAfterTheQuestions(t *testing.T) {
	const reviewed = `"@fro.bot/opencode-plugin@0.1.0"`
	for name, before := range map[string]string{
		"no list":                   `{"share":"manual"}`,
		"an empty list":             `{"plugins":[]}`,
		"the reviewed plugin":       `{"plugins":[` + reviewed + `]}`,
		"the reviewed plugin twice": `{"plugins":[` + reviewed + `,` + reviewed + `]}`,
	} {
		t.Run(name, func(t *testing.T) {
			var asked []string

			slugDir, err := seedWithConfigChangedBeforeTheLock(t,
				map[string]string{"opencode.jsonc": before}, `{"plugins":["late"]}`,
				SeedOptions{
					Patterns: omitTestPatterns(t, "plugins.**"), SelectPlugin: decidePlugins(&asked, nil),
					Declare: func(DeclareOffer) ([]string, bool) { return []string{"plugins.**"}, true },
				})

			require.ErrorContains(t, err, transfer.ReasonMeaning(transfer.ReasonOmittedEntryChanged))
			require.Empty(t, asked)
			_, ok := managedOpencode2(slugDir, "opencode.jsonc")
			require.False(t, ok)
		})
	}
}

// The kept plugins no longer explain the refusal once the lists changed.
func TestSeedDoesNotBlameTheKeptPluginsForAChangedList(t *testing.T) {
	_, err := seedWithConfigChangedBeforeTheLock(t,
		map[string]string{"opencode.jsonc": `{"plugin":["a"],"plugins":["b"]}`}, `{"plugins":["b"]}`,
		SeedOptions{SelectPlugin: func(PluginOffer) PluginDecision { return PluginImport }})

	require.ErrorContains(t, err, transfer.ReasonMeaning(transfer.ReasonOmittedEntryChanged))
	require.NotContains(t, err.Error(), "plugins you kept")
}

// An empty list has nothing to ask about, so the declare offer still covers it.
func TestSeedImportsADeclaredEmptyPluginList(t *testing.T) {
	var asked []string

	slugDir, _, err := opencode2Seed(t, map[string]string{"opencode.jsonc": `{"plugins":[]}`}, SeedOptions{
		SelectPlugin: decidePlugins(&asked, nil),
		Declare:      func(DeclareOffer) ([]string, bool) { return []string{"plugins.**"}, true },
	})

	require.NoError(t, err)
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.Contains(t, managed, "plugins")
}

// The kept plugins may be what refuses the unit, which only shows with the
// answers given: the report says so, and no later question is asked in vain.
func TestSeedSaysWhenTheKeptPluginsAreWhatRefusesTheImport(t *testing.T) {
	const explanation = "The plugins you kept (`%s`) are one reason the import does not work."
	for name, testCase := range map[string]struct {
		files [][2]string
		kept  string
	}{
		"both spellings kept": {files: [][2]string{{"opencode.jsonc", `{"plugin":["a"],"plugins":["b"]}`}}, kept: "a`, `b"},
		"one kept in each file": {
			files: [][2]string{{"opencode.json", `{"plugins":["a"]}`}, {"opencode.jsonc", `{"plugins":["b"]}`}},
			kept:  "a`, `b",
		},
		"one kept beside the reviewed plugin of another file, before an omission": {
			files: [][2]string{
				{"opencode.json", `{"plugins":["a"],"formatter":{"x":{"command":["x"]}}}`},
				{"opencode.jsonc", `{"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`},
			},
			kept: "a",
		},
		"one named after a server only an omission would clear": {
			files: [][2]string{{
				"opencode.jsonc",
				`{"plugins":["opencode-jira"],"mcp":{"jira":{"type":"local","command":["x"],"environment":{"A":"b"}}}}`,
			}},
			kept: "opencode-jira",
		},
	} {
		t.Run(name, func(t *testing.T) {
			later := 0

			slugDir, result, err := opencode2SeedInOrder(t, testCase.files, SeedOptions{
				SelectPlugin: func(PluginOffer) PluginDecision { return PluginImport },
				OmitEntries:  func(OmitOffer) bool { later++; return true },
				Declare:      func(DeclareOffer) ([]string, bool) { later++; return nil, false },
			})

			require.ErrorContains(t, err, strings.Replace(explanation, "%s", testCase.kept, 1))
			require.Zero(t, later)
			require.Empty(t, result.LeftOutPlugins)
			require.Empty(t, savedOpencode2Patterns())
			_, ok := managedOpencode2(slugDir, "opencode.jsonc")
			require.False(t, ok)
		})
	}
}

func TestSeedDoesNotBlameThePluginsForAnotherRefusal(t *testing.T) {
	var asked []string

	_, _, err := opencode2Seed(t,
		map[string]string{"opencode.jsonc": `{"plugins":["a"],"formatter":{"x":{"command":["x"]}}}`},
		SeedOptions{
			SelectPlugin: decidePlugins(&asked, map[string]PluginDecision{"a": PluginImport}),
			OmitEntries:  func(OmitOffer) bool { return false },
		})

	require.Error(t, err)
	require.Equal(t, []string{"a"}, asked)
	require.NotContains(t, err.Error(), "plugins you kept")
}

func TestSeedKeepsAPluginNamedAfterFormattersWhileLeavingOutTheTable(t *testing.T) {
	var offers []OmitOffer

	slugDir, result, err := opencode2Seed(t,
		map[string]string{
			"opencode.jsonc": `{"plugins":["opencode-formatter@1.0.0"],"formatter":{"x":{"command":["x"]}}}`,
		},
		SeedOptions{
			SelectPlugin: func(PluginOffer) PluginDecision { return PluginImport },
			OmitEntries:  acceptOmissions(&offers),
		})

	require.NoError(t, err)
	require.Equal(t, [][]string{{"formatter"}}, result.OmittedEntries)
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.Contains(t, managed, "opencode-formatter@1.0.0")
}

// The reviewed plugin needs no answer; it stays whatever the user says about
// the others, and alone it needs no saved pattern.
func TestSeedKeepsTheReviewedPluginWithoutAsking(t *testing.T) {
	const reviewed = "@fro.bot/opencode-plugin@0.1.0"
	for _, decision := range []PluginDecision{PluginLeaveOut, PluginImport} {
		var asked []string

		slugDir, _, err := opencode2Seed(t,
			map[string]string{"opencode.jsonc": `{"plugins":["` + reviewed + `","other"]}`},
			SeedOptions{SelectPlugin: decidePlugins(&asked, map[string]PluginDecision{"other": decision})})

		require.NoError(t, err)
		require.Equal(t, []string{"other"}, asked)
		managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
		require.True(t, ok)
		require.Contains(t, managed, reviewed)
		imported := decision == PluginImport
		require.Equal(t, imported, strings.Contains(managed, `"other"`))
		require.Equal(t, imported, slices.Contains(savedOpencode2Patterns(), "plugins.**"))
	}
}
