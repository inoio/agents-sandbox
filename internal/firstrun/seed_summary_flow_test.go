package firstrun

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/keypattern"
)

// leaveOutSettings records each summary offered and takes over everything but
// the named settings and what cannot be taken over.
func leaveOutSettings(offers *[]SummaryOffer, names ...string) func(SummaryOffer) SummaryAnswer {
	return func(offer SummaryOffer) SummaryAnswer {
		*offers = append(*offers, offer)
		answer := takeEverySetting(offer)
		for index, setting := range offer.Review(nil).Settings {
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
	for index, setting := range offer.Review(nil).Settings {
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
