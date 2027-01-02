package firstrun

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/learnpatterns"
)

// leaveOutSettings records each summary offered and takes over everything but
// the named settings and what cannot be taken over.
func leaveOutSettings(offers *[]SummaryOffer, names ...string) func(SummaryOffer) SummaryAnswer {
	return func(offer SummaryOffer) SummaryAnswer {
		*offers = append(*offers, offer)
		answer := takeEverySetting(offer)
		for index, setting := range offer.Review(nil, nil).Settings {
			if slices.Contains(names, setting.Name) && !slices.Contains(answer.LeftOut, index) {
				answer.LeftOut = append(answer.LeftOut, index)
			}
		}
		return answer
	}
}

// offeredSettings names the settings a summary lists.
func offeredSettings(offer SummaryOffer) []string {
	var names []string
	for index, setting := range offer.Review(nil, nil).Settings {
		if !offer.Hidden[index] {
			names = append(names, setting.Name)
		}
	}
	return names
}

const userAuthorizedMCP = "mcp.**"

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

func TestSeedDoesNotListAPluginTheSeedAdmitsWithoutAsking(t *testing.T) {
	var offers []SummaryOffer

	slugDir, _, err := opencode2Seed(t,
		map[string]string{"opencode.jsonc": `{"share":"manual","plugins":["@fro.bot/opencode-plugin@0.1.0"]}`},
		SeedOptions{ChooseSettings: leaveOutSettings(&offers)})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Equal(t, []string{"share"}, offeredSettings(offers[0]))
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.Contains(t, managed, "@fro.bot/opencode-plugin")
}

func TestSeedWithoutATerminalNamesTheSettingsThatNeedADecision(t *testing.T) {
	slugDir, _, err := opencode2Seed(t,
		map[string]string{"opencode.jsonc": `{"share":"manual","theme":"x"}`}, SeedOptions{})

	require.ErrorContains(t, err, "your decision is needed on theme, and without a terminal nothing is asked")
	require.ErrorContains(t, err, "--agent opencode2 --setup")
	_, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.False(t, ok)
}

func TestSeedReportsTheSettingsTheAnswerLeftOutAndSavesThePatternsItTook(t *testing.T) {
	var offers []SummaryOffer

	_, result, err := opencode2Seed(t,
		map[string]string{"opencode.jsonc": `{"share":"manual","theme":"x","layout":"y"}`},
		SeedOptions{ChooseSettings: leaveOutSettings(&offers, "layout")})

	require.NoError(t, err)
	require.Equal(t, []string{"layout"}, result.LeftOutSettings)
	require.False(t, result.ImportDeclined)
	require.Equal(t, []string{"theme"}, savedOpencode2Patterns())
}

func TestSeedShowsNoSummaryForAConfigOfTheReviewedPluginAlone(t *testing.T) {
	var offers []SummaryOffer

	slugDir, _, err := opencode2Seed(t,
		map[string]string{"opencode.jsonc": `{"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`},
		SeedOptions{ChooseSettings: leaveOutSettings(&offers)})

	require.NoError(t, err)
	require.Empty(t, offers)
	_, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
}

func TestSeedShowsTheSplitServerOfTwoFilesBesideAnUnreviewedSetting(t *testing.T) {
	const server = `{"theme":"x","mcp":{"servers":{"srv":{"type":"remote","url":"https://mcp.example.com/mcp"}}}}`

	_, _, err := opencode2Seed(t,
		map[string]string{"opencode.json": server, "opencode.jsonc": server}, SeedOptions{})

	require.ErrorContains(t, err, "more than one config file gives an MCP server")
}

func TestSeedRefusesAConfigEditedWhileItWaitedForTheLockThoughNothingWasAsked(t *testing.T) {
	acquire := acquireSeedLock
	t.Cleanup(func() { acquireSeedLock = acquire })
	var offers []SummaryOffer
	var hostConfig string

	slugDir, _, err := opencode2SeedAfter(t,
		map[string]string{"opencode.jsonc": `{"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`},
		SeedOptions{ChooseSettings: leaveOutSettings(&offers)},
		func(_ configpaths.ConfigPaths, dir string) {
			hostConfig = dir
			acquireSeedLock = func(slug, name string, onWait func()) (func(), error) {
				release, lockErr := acquire(slug, name, onWait)
				writeHostFile(t, hostConfig, "opencode.jsonc",
					`{"plugins":["@fro.bot/opencode-plugin@0.1.0"],"formatter":true}`)
				return release, lockErr
			}
		})

	require.ErrorContains(t, err, "changed after the import read it")
	require.Empty(t, offers)
	_, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.False(t, ok)
}

func TestSeedInstallsNothingUnshownWhenAManagedCopyDisappearsBeforeTheLock(t *testing.T) {
	acquire := acquireSeedLock
	t.Cleanup(func() { acquireSeedLock = acquire })
	var offers []SummaryOffer
	var managedCopy string

	slugDir, _, err := opencode2SeedAfter(t,
		map[string]string{"opencode.jsonc": `{"formatter":true}`},
		SeedOptions{ChooseSettings: leaveOutSettings(&offers)},
		func(paths configpaths.ConfigPaths, _ string) {
			dir := filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2")
			require.NoError(t, os.MkdirAll(dir, 0o700))
			writeHostFile(t, dir, "opencode.jsonc", `{}`)
			managedCopy = filepath.Join(dir, "opencode.jsonc")
			acquireSeedLock = func(slug, name string, onWait func()) (func(), error) {
				require.NoError(t, os.Remove(managedCopy))
				return acquire(slug, name, onWait)
			}
		})

	require.ErrorContains(t, err, "already exist")
	require.Empty(t, offers)
	_, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.False(t, ok)
}

func TestSeedDoesNotInstallBesideAManagedCopyThatAppearedAfterTheSummary(t *testing.T) {
	acquire := acquireSeedLock
	t.Cleanup(func() { acquireSeedLock = acquire })
	var offers []SummaryOffer
	var dir string

	_, _, err := opencode2SeedAfter(t,
		map[string]string{"opencode.jsonc": `{"formatter":true}`},
		SeedOptions{ChooseSettings: leaveOutSettings(&offers)},
		func(paths configpaths.ConfigPaths, _ string) {
			dir = filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2")
			acquireSeedLock = func(slug, name string, onWait func()) (func(), error) {
				require.NoError(t, os.MkdirAll(dir, 0o700))
				writeHostFile(t, dir, "opencode.jsonc", `{}`)
				return acquire(slug, name, onWait)
			}
		})

	require.ErrorContains(t, err, "already exists")
	require.Len(t, offers, 1)
}

// TestSeedSavesNoConsentForTheMCPServersItDoesNotRead pins that the import
// saves no pattern for the mcpServers table it never takes over.
func TestSeedSavesNoConsentForTheMCPServersItDoesNotRead(t *testing.T) {
	var offers []SummaryOffer

	slugDir, result, err := claudeCodeStrictSeedWith(t,
		`{"mcpServers":{"docs":{"command":"npx"},"jira":{"command":"npx"}}}`,
		SeedOptions{ChooseSettings: leaveOutSettings(&offers)})

	require.NoError(t, err)
	require.Equal(t, []string{"mcpServers.docs", "mcpServers.jira"}, result.LeftOutSettings)
	managed, err := os.ReadFile(filepath.Join(slugDir, "claude", "settings.json"))
	require.NoError(t, err)
	require.NotContains(t, string(managed), "docs")
	require.NotContains(t, string(managed), "jira")
	var saved []string
	for _, pattern := range learnpatterns.Load(configpaths.Get(), "widget-abc", "claude-code").Patterns {
		saved = append(saved, pattern.String())
	}
	require.Empty(t, saved)
}

// TestPiSeedSummaryAsksAboutTheSettingsNobodyReviewed lists the legacy keys of
// pi's settings as its questions and the host-paths entries as refused, in the
// order of the host file.
func TestPiSeedSummaryAsksAboutTheSettingsNobodyReviewed(t *testing.T) {
	var offers []SummaryOffer

	slugDir, result, err := piSeedFiles(t, map[string]string{"settings.json": `{
		"theme": "dark",
		"defaultTools": ["read", "bash", "-powershell"],
		"queueMode": "one-at-a-time",
		"showCacheMissNotices": false,
		"packages": ["npm:@example/pi-tools@1.0.0"],
		"lastChangelogVersion": "1.12.0"
	}`}, SeedOptions{ChooseSettings: leaveOutSettings(&offers, "showCacheMissNotices")})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Equal(t, []string{
		"theme", "defaultTools", "queueMode", "showCacheMissNotices", "packages",
	}, offeredSettings(offers[0]))
	require.Equal(t, []string{"showCacheMissNotices", "packages"}, result.LeftOutSettings)
	require.Equal(t, []string{"lastChangelogVersion"}, result.DroppedState)
	managed, ok := managedPi(slugDir, "settings.json")
	require.True(t, ok)
	require.Contains(t, managed, `"queueMode": "one-at-a-time"`, managed)
	require.NotContains(t, managed, "showCacheMissNotices", managed)
	require.NotContains(t, managed, "packages", managed)
}

func TestSeedShowsNoSummaryWhileAMemberCannotBeRead(t *testing.T) {
	var offers []SummaryOffer

	_, _, err := opencode2Seed(t, map[string]string{
		"opencode.json":  `{"theme":"x"}`,
		"opencode.jsonc": `{"layout":"` + strings.Repeat("y", configread.MaxBytes) + `"}`,
	}, SeedOptions{ChooseSettings: leaveOutSettings(&offers)})

	require.Error(t, err)
	require.Empty(t, offers)
}

func TestSeedReportsNoLeftOutSettingsForARefusedUnit(t *testing.T) {
	choose := func(offer SummaryOffer) SummaryAnswer {
		var offers []SummaryOffer
		answer := leaveOutSettings(&offers, "layout")(offer)
		writeHostFile(t, filepath.Dir(offer.HostPaths[0]), "opencode.jsonc", `{"theme":["x"],"layout":"y"}`)
		return answer
	}

	_, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": `{"theme":"x","layout":"y"}`},
		SeedOptions{ChooseSettings: choose})

	require.ErrorContains(t, err, "changed after the import read it")
	require.Empty(t, result.LeftOutSettings)
}

func TestSeedAsksNothingMoreOnceThePluginsAreStopped(t *testing.T) {
	var offers []SummaryOffer
	var asked []string

	_, _, err := opencode2Seed(t,
		map[string]string{"opencode.jsonc": `{"share":"manual","plugins":["./local.ts"]}`},
		SeedOptions{
			SelectPlugin:   decidePlugins(&asked, map[string]PluginDecision{"./local.ts": PluginStop}),
			ChooseSettings: leaveOutSettings(&offers),
		})

	require.Error(t, err)
	require.Empty(t, offers)
	require.NotContains(t, err.Error(), "changed after the import read it")
}
