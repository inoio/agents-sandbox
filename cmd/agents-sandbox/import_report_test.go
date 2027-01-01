package main

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/firstrun"
)

func TestNotImportedReportGroupsByFileInTheOrderSeen(t *testing.T) {
	t.Parallel()

	report := notImportedReport("codex", firstrun.SeedResult{
		NotImported: []firstrun.NotImported{
			{Item: "statusLine", Reason: "runs a program", File: "/c/claude/settings.json"},
			{Item: "mcp_servers.jira", Reason: "you left it out", File: "/c/codex/config.toml"},
			{Item: "apiKeyHelper", Reason: "it holds a credential", File: "/c/claude/settings.json"},
		},
		InstructionDir: "/c/claude",
		DeclinedSkills: []string{"skills/release"},
	})

	require.Equal(t, "first-run setup: not imported from your host config. To add one, edit the file it is listed "+
		"under (a skill or local plugin line names a directory to copy into).\n"+
		"  Keep keys in `env.secret.yaml`. To choose again, delete what this import wrote, "+
		"then run `agents-sandbox run --agent codex --setup`.\n"+
		"  /c/claude/settings.json\n"+
		"    statusLine: runs a program\n"+
		"    apiKeyHelper: it holds a credential\n"+
		"  /c/codex/config.toml\n"+
		"    mcp_servers.jira: you left it out\n"+
		"  /c/claude/skills/release\n"+
		"    skill `skills/release`: you left it out", report)
}

func TestNotImportedReportEscapesHostStrings(t *testing.T) {
	t.Parallel()

	report := notImportedReport("codex", firstrun.SeedResult{NotImported: []firstrun.NotImported{
		{Item: "a\x1bb", Reason: "c\nd", File: "/e\x07"},
	}})

	require.NotContains(t, report, "\x1b")
	require.NotContains(t, report, "\x07")
	require.NotContains(t, report, "c\nd")
}

func TestNotImportedReportIsEmptyWhenEverythingWasImported(t *testing.T) {
	t.Parallel()

	require.Empty(t, notImportedReport("codex", firstrun.SeedResult{}))
}

func TestImportSummaryAnswersWhyEachSettingIsLeftOut(t *testing.T) {
	t.Parallel()
	offer := claudeOffer(t, `{"statusLine":{"type":"command","command":"x"},"apiKeyHelper":"/bin/k"}`)

	answer := chooseImportSettings(scripted("a"), offer)

	reasons := map[string]string{}
	for _, index := range answer.LeftOut {
		reasons[offer.Review(nil, nil).Settings[index].Name] = answer.Reasons[index]
	}
	require.Equal(t, "you left it out (runs a program; agents-sandbox has not reviewed it)", reasons["statusLine"])
	require.Contains(t, reasons["apiKeyHelper"], "cannot be taken over: it holds a credential")
}

func TestNotImportedReportBoundsLongListsAndLines(t *testing.T) {
	t.Parallel()
	parts := make([]firstrun.NotImported, 0, maxReportedPerFile+3)
	for range maxReportedPerFile + 3 {
		parts = append(parts, firstrun.NotImported{Item: "x", Reason: strings.Repeat("é", 1000), File: "/c/f"})
	}

	report := notImportedReport("codex", firstrun.SeedResult{NotImported: parts})

	lines := strings.Split(report, "\n")
	require.Len(t, lines, 2+1+maxReportedPerFile+1)
	require.Equal(t, "    and 3 more", lines[len(lines)-1])
	for _, line := range lines[3:] {
		require.LessOrEqual(t, utf8.RuneCountInString(line), maxReportedLineRunes)
	}
}

func TestNotImportedReportKeepsTheReasonOfALongItem(t *testing.T) {
	t.Parallel()
	part := firstrun.NotImported{Item: strings.Repeat("é", 500), Reason: "say drives the host desktop", File: "/c/f"}

	report := notImportedReport("codex", firstrun.SeedResult{NotImported: []firstrun.NotImported{part}})

	require.Contains(t, report, "é...: say drives the host desktop")
}
