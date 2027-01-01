package firstrun

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

func TestConsentPatternSpellsTheExactKeys(t *testing.T) {
	t.Parallel()

	require.Equal(t, "mcp.srv.**",
		consentPattern(transfer.DeclarablePath{Path: []string{"mcp", "srv"}, Container: true}))
	require.Equal(t, "theme", consentPattern(transfer.DeclarablePath{Path: []string{"theme"}, Container: false}))
}

func reviewOffer(review func(leftOut []int) transfer.ImportReview) SummaryOffer {
	return SummaryOffer{
		Agent: "opencode2", HostPaths: nil, Hidden: nil,
		Review: func(leftOut []int, _ []transfer.PlainTextOccurrence) transfer.ImportReview {
			return review(leftOut)
		},
	}
}

func TestTakeEverySettingFollowsDependentsOfDependents(t *testing.T) {
	t.Parallel()
	offer := reviewOffer(func(leftOut []int) transfer.ImportReview {
		settings := make([]transfer.ImportSetting, 2)
		settings[1].Missing = []transfer.MissingSecret{{EnvVar: "KEY"}}
		if slices.Contains(leftOut, 1) {
			settings[0].Invalid = &transfer.TransferRefusal{}
		}
		return transfer.ImportReview{Settings: settings, LeftOutPaths: nil, Refusals: nil}
	})

	require.Equal(t, []int{1, 0}, takeEverySetting(offer).LeftOut)
}

func TestCoveredSettingsHidesOnlyWhatAQuestionDecidedOrNeedsNone(t *testing.T) {
	t.Parallel()
	plugins := func(file string, refusal *transfer.TransferRefusal) transfer.ImportSetting {
		return transfer.ImportSetting{
			File: file, Paths: [][]string{{keyPlugins}}, Refusal: refusal,
			Consent: nil,
		}
	}
	asked := plugins("asked", &transfer.TransferRefusal{})
	review := transfer.ImportReview{
		Settings: []transfer.ImportSetting{
			asked,
			plugins("admitted", nil),
			plugins("refused", &transfer.TransferRefusal{}),
		},
		LeftOutPaths: nil,
		Refusals:     nil,
	}
	var collected declarations
	collected.askedPlugins = map[string][]string{"asked": {keyPlugins}}

	require.Equal(t, map[int]bool{0: true, 1: true}, coveredSettings(review, collected))
}

func TestCoveredSettingsHidesOnlyTheExactPathsTheCommandQuestionDecided(t *testing.T) {
	t.Parallel()
	setting := func(path []string) transfer.ImportSetting {
		return transfer.ImportSetting{File: "f", Paths: [][]string{path}}
	}
	review := transfer.ImportReview{
		Settings: []transfer.ImportSetting{
			setting([]string{"mcp", "servers", "everything"}),
			setting([]string{"mcp", "servers", "context7"}),
			setting([]string{"mcp", "servers", "other"}),
		},
		LeftOutPaths: nil, Refusals: nil,
	}
	var collected declarations
	collected.askedCommands = map[string][][]string{
		"f": {{"mcp", "servers", "everything"}},
	}

	require.Equal(t, map[int]bool{0: true}, coveredSettings(review, collected))
}

func TestRecordTakesNothingFromASettingItDidNotList(t *testing.T) {
	t.Parallel()
	setting := transfer.ImportSetting{
		Name: "plugins", File: "f", Paths: [][]string{{keyPlugins}},
		Secrets: []transfer.HeaderSecret{{Host: "h"}},
		Consent: []transfer.DeclarablePath{{Path: []string{keyPlugins}}},
	}
	offer := reviewOffer(nil)
	offer.Hidden = map[int]bool{0: true}
	var collected declarations

	collected.record(offer, transfer.ImportReview{
		Settings: []transfer.ImportSetting{setting}, LeftOutPaths: nil, Refusals: nil,
	})

	require.Empty(t, collected.headerSecrets)
	require.Empty(t, collected.raw)
}

func TestRefusalWithoutAskingNamesNoSettingThatCannotBeTaken(t *testing.T) {
	t.Parallel()
	run := seedRun{agentName: "opencode2"}
	review := transfer.ImportReview{
		Settings: []transfer.ImportSetting{
			{Name: "refused", Refusal: &transfer.TransferRefusal{}},
			{Name: "open"},
		},
		LeftOutPaths: nil, Refusals: nil,
	}

	refusal := run.refusalWithoutAsking(review, nil)

	require.Contains(t, refusal, "open")
	require.NotContains(t, refusal, "refused")
}
