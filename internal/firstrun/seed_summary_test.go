package firstrun

import (
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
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

// TestWalkRefusalTextsKeepsTheRefusalARecomputedSettingLoses pins per setting
// the texts the record falls back to when a left-out setting recomputed beside
// what remains has lost the refusal its own pass had: the pass refusal's
// explanation, an invalidity's, and empty for a setting that carried none.
func TestWalkRefusalTextsKeepsTheRefusalARecomputedSettingLoses(t *testing.T) {
	t.Parallel()
	review := transfer.ImportReview{
		Settings: []transfer.ImportSetting{
			{Name: "held", Refusal: &transfer.TransferRefusal{Meaning: "held out by the walk in any case"}},
			{Name: "beside", Invalid: &transfer.TransferRefusal{Meaning: "left invalid beside what remains"}},
			{Name: "open"},
		},
		LeftOutPaths: nil, Refusals: nil,
	}

	require.Empty(t, cmp.Diff(
		[]string{"held out by the walk in any case", "left invalid beside what remains", ""},
		walkRefusalTexts(review),
	))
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

func TestAnnotateClaudeMCPScopesNamesEachServerAndItsRefusal(t *testing.T) {
	t.Parallel()
	review := transfer.ImportReview{
		Settings: []transfer.ImportSetting{
			{File: "/other/settings.json", Paths: [][]string{{claudeMCPServersKey, "docs"}}},
			{File: "/h/.claude.json", Paths: [][]string{{claudeMCPServersKey}}},
			{File: "/h/.claude.json", Paths: [][]string{{claudeMCPServersKey, "unknown"}}},
			{
				File: "/h/.claude.json", Paths: [][]string{{claudeMCPServersKey, "docs"}},
				Shown: "https://docs.example/mcp",
			},
			{
				File: "/h/.claude.json", Paths: [][]string{{claudeMCPServersKey, "bad"}},
				Refusal: &transfer.TransferRefusal{Reason: transfer.ReasonValueOutsideDomain},
			},
			{
				File: "/h/.claude.json", Paths: [][]string{{claudeMCPServersKey, "bad2"}},
				Refusal: &transfer.TransferRefusal{
					Reason: transfer.ReasonValueOutsideDomain, Meaning: "has a member",
				},
				Shown: "x",
			},
			{File: "/h/.claude.json", Paths: nil},
			{File: "/h/.claude.json", Paths: [][]string{{"other", "docs"}}},
		},
		LeftOutPaths: nil, Refusals: nil, PlainTextProviders: nil, PlainTextCollisions: nil,
	}
	annotated := annotateClaudeMCPScopes(review,
		map[string]string{"docs": "local", "bad": "user", "bad2": "user"})

	require.Equal(t, transfer.ImportReview{
		Settings: []transfer.ImportSetting{
			{File: "/other/settings.json", Paths: [][]string{{claudeMCPServersKey, "docs"}}},
			{File: "/h/.claude.json", Paths: [][]string{{claudeMCPServersKey}}},
			{File: "/h/.claude.json", Paths: [][]string{{claudeMCPServersKey, "unknown"}}},
			{
				File: "/h/.claude.json", Paths: [][]string{{claudeMCPServersKey, "docs"}},
				Shown: "https://docs.example/mcp (local scope)",
			},
			{
				File: "/h/.claude.json", Paths: [][]string{{claudeMCPServersKey, "bad"}},
				Shown:   "user scope",
				Refusal: &transfer.TransferRefusal{Reason: transfer.ReasonValueOutsideDomain, Meaning: "user scope"},
			},
			{
				File: "/h/.claude.json", Paths: [][]string{{claudeMCPServersKey, "bad2"}},
				Refusal: &transfer.TransferRefusal{
					Reason: transfer.ReasonValueOutsideDomain, Meaning: "has a member (user scope)",
				},
				Shown: "x (user scope)",
			},
			{File: "/h/.claude.json", Paths: nil},
			{File: "/h/.claude.json", Paths: [][]string{{"other", "docs"}}},
		},
		LeftOutPaths: nil, Refusals: nil, PlainTextProviders: nil, PlainTextCollisions: nil,
	}, annotated)
	require.Equal(t, review, annotateClaudeMCPScopes(review, nil))
}

func TestClaudeMCPProjectionScopesRequiresEveryGuardAndAServer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := claudeMCPPaths{ConfigPaths: configpaths.Get(), root: "/home/you/work/widget"}
	hostHome := t.TempDir()
	writeClaudeState(t, hostHome, `{"mcpServers":{"docs":{"command":"npx"}}}`)
	run := func(agentName string, strict bool, paths configpaths.ConfigPaths, hostHome string) seedRun {
		return seedRun{agentName: agentName, strict: strict, paths: paths, hostHome: hostHome}
	}

	require.Equal(
		t,
		map[string]string{"docs": "user"},
		run(claudeCodeName, true, paths, hostHome).claudeMCPProjectionScopes(),
	)
	require.Nil(t, run(claudeCodeName, true, paths, t.TempDir()).claudeMCPProjectionScopes())
	require.Nil(t, run("opencode2", true, paths, hostHome).claudeMCPProjectionScopes())
	require.Nil(t, run(claudeCodeName, false, paths, hostHome).claudeMCPProjectionScopes())
	require.Nil(t, run(claudeCodeName, true, nil, hostHome).claudeMCPProjectionScopes())
	cwd := t.TempDir()
	t.Chdir(cwd)
	writeClaudeState(t, cwd, `{"mcpServers":{"docs":{"command":"npx"}}}`)
	require.Nil(t, run(claudeCodeName, true, paths, "").claudeMCPProjectionScopes())
}
