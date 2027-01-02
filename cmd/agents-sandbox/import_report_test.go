package main

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/go-cmp/cmp"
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

	require.Equal(t, "These parts of your host config were not imported:\n"+
		"  /c/claude/settings.json\n"+
		"    statusLine: runs a program\n"+
		"    apiKeyHelper: it holds a credential\n"+
		"  /c/codex/config.toml\n"+
		"    mcp_servers.jira: you left it out\n"+
		"  /c/claude/skills/release\n"+
		"    skill `skills/release`: you left it out\n"+
		"To add one, edit the file it is listed under, unless its line already says how; for a skill or local plugin, "+
		"copy it into the listed directory.\n"+
		"Keep keys in `env.secret.yaml`. To choose again, delete what this import wrote, "+
		"then run `agents-sandbox run --agent codex --setup`.", report)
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

// TestNotImportedReportShowsTheClaudeMCPServersAndHowToAddOne pins the state
// file's lines: each server the report names under its host path, one per
// line, and the lines tell how to add one in the sandbox.
func TestNotImportedReportShowsTheClaudeMCPServersAndHowToAddOne(t *testing.T) {
	t.Parallel()

	reason := "not copied; to add one, run `claude mcp add --scope user` in the sandbox"
	report := notImportedReport("claude-code", firstrun.SeedResult{NotImported: []firstrun.NotImported{
		{Item: "MCP server `github-mcp`", Reason: reason, File: "/home/you/.claude.json"},
		{Item: "MCP server `value-store`", Reason: reason, File: "/home/you/.claude.json"},
	}})

	if diff := cmp.Diff([]string{
		"These parts of your host config were not imported:",
		"  /home/you/.claude.json",
		"    MCP server `github-mcp`: " + reason,
		"    MCP server `value-store`: " + reason,
		"To add one, edit the file it is listed under, unless its line already says how; for a skill or local plugin, " +
			"copy it into the listed directory.",
		"Keep keys in `env.secret.yaml`. To choose again, delete what this import wrote, " +
			"then run `agents-sandbox run --agent claude-code --setup`.",
	}, strings.Split(report, "\n")); diff != "" {
		t.Errorf("report lines (-want +got):\n%s", diff)
	}
}

// TestNotImportedReportBoundsTheClaudeServerLines pins that many servers of
// the state file are bounded like the other parts of one file: the count grows
// by one per server and the bound hides the rest, where the state-file file
// group is not a long line.
func TestNotImportedReportBoundsTheClaudeServerLines(t *testing.T) {
	t.Parallel()

	parts := make([]firstrun.NotImported, 0, maxReportedPerFile+1)
	for range maxReportedPerFile + 1 {
		parts = append(parts, firstrun.NotImported{
			Item:   "MCP server `s`",
			Reason: "not copied; to add one, run `claude mcp add --scope user` in the sandbox",
			File:   "/home/you/.claude.json",
		})
	}

	report := notImportedReport("claude-code", firstrun.SeedResult{NotImported: parts})

	lines := strings.Split(report, "\n")
	require.Len(t, lines, 1+1+maxReportedPerFile+1+2)
	require.Equal(t, "    and 1 more", lines[len(lines)-3])
	require.Contains(t, report, "run `claude mcp add --scope user` in the sandbox")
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

// TestImportSummarySaysClaudeCodeDoesNotReadTheMCPServers pins #1800: the
// summary lists every server of the mcpServers table of settings.json as one
// setting each that cannot be taken over, with the reason the not-imported
// report states.
func TestImportSummarySaysClaudeCodeDoesNotReadTheMCPServers(t *testing.T) {
	t.Parallel()
	offer := claudeOffer(t, `{"mcpServers":{"jira":{"command":"npx"}}}`)

	ui := scripted("a")
	answer := chooseImportSettings(ui, offer)

	require.Equal(t, []int{0}, answer.LeftOut)
	require.Equal(t, []string{"mcpServers.jira"}, namesOf(offer, answer.LeftOut))
	require.Equal(t, "cannot be taken over: claude-code does not read servers from settings.json",
		answer.Reasons[0])
	require.Contains(t, ui.questions[0], "Leave out:")
	require.Contains(t, ui.questions[0], "mcpServers.jira")
	require.Contains(t, ui.questions[0], "claude-code does not read servers from settings.json")
}

func TestNotImportedReportBoundsLongListsAndLines(t *testing.T) {
	t.Parallel()
	parts := make([]firstrun.NotImported, 0, maxReportedPerFile+3)
	for range maxReportedPerFile + 3 {
		parts = append(parts, firstrun.NotImported{Item: "x", Reason: strings.Repeat("é", 1000), File: "/c/f"})
	}

	report := notImportedReport("codex", firstrun.SeedResult{NotImported: parts})

	lines := strings.Split(report, "\n")
	require.Len(t, lines, 1+1+maxReportedPerFile+1+2)
	require.Equal(t, "    and 3 more", lines[len(lines)-3])
	for _, line := range lines[2 : len(lines)-2] {
		require.LessOrEqual(t, utf8.RuneCountInString(line), maxReportedLineRunes)
	}
}

func TestNotImportedReportKeepsTheReasonOfALongItem(t *testing.T) {
	t.Parallel()
	part := firstrun.NotImported{Item: strings.Repeat("é", 500), Reason: "say drives the host desktop", File: "/c/f"}

	report := notImportedReport("codex", firstrun.SeedResult{NotImported: []firstrun.NotImported{part}})

	require.Contains(t, report, "é...: say drives the host desktop")
}

// reportLineOf lists one part and returns its line, the third of the report.
func reportLineOf(t *testing.T, part firstrun.NotImported) string {
	t.Helper()
	lines := strings.Split(
		notImportedReport("codex", firstrun.SeedResult{NotImported: []firstrun.NotImported{part}}),
		"\n",
	)
	require.GreaterOrEqual(t, len(lines), 3)
	return lines[2]
}

func TestNotImportedReportCutsTheListAtThePerFileBound(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		parts  int
		hidden string
	}{
		"at the bound":   {maxReportedPerFile, ""},
		"over the bound": {maxReportedPerFile + 1, "    and 1 more"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			parts := make([]firstrun.NotImported, test.parts)
			for index := range parts {
				parts[index] = firstrun.NotImported{Item: "x", Reason: "why", File: "/c/f"}
			}

			report := notImportedReport("codex", firstrun.SeedResult{NotImported: parts})

			lines := strings.Split(report, "\n")
			listed := lines[2 : 2+maxReportedPerFile]
			want := make([]string, maxReportedPerFile)
			for index := range want {
				want[index] = "    x: why"
			}
			if diff := cmp.Diff(want, listed); diff != "" {
				t.Errorf("listed parts (-want +got):\n%s", diff)
			}
			// The bound itself lists every part and names no hidden count; one
			// part over names exactly the one.
			if test.hidden == "" {
				require.NotContains(t, report, "and 0 more", "the bound itself names no hidden parts")
			} else {
				require.Equal(t, test.hidden, lines[2+maxReportedPerFile])
			}
		})
	}
}

func TestNotImportedReportCutsEachLineAtTheBound(t *testing.T) {
	t.Parallel()
	// The line holds the indent, the item, ": ", and the reason; a line over the
	// bound keeps its prefix and is cut to the bound, marked where it ended.
	const itemLine = "    x: "
	prefix := len(itemLine)
	for name, test := range map[string]struct {
		reason string
		want   string
	}{
		"at the bound": {
			strings.Repeat("r", maxReportedLineRunes-prefix),
			itemLine + strings.Repeat("r", maxReportedLineRunes-prefix),
		},
		"over the bound": {
			strings.Repeat("r", maxReportedLineRunes-prefix+1),
			itemLine + strings.Repeat("r", maxReportedLineRunes-prefix-len(truncationMark)) + truncationMark,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			part := firstrun.NotImported{Item: "x", Reason: test.reason, File: "/c/f"}

			line := reportLineOf(t, part)

			require.Equal(t, maxReportedLineRunes, utf8.RuneCountInString(line))
			if diff := cmp.Diff(test.want, line); diff != "" {
				t.Errorf("line (-want +got):\n%s", diff)
			}
		})
	}
}

func TestNotImportedReportCutsEachLineAtAWordBoundary(t *testing.T) {
	t.Parallel()
	// The reason is one word repeated; a line over the bound is cut at the
	// last whole word within it, not mid-word.
	part := firstrun.NotImported{Item: "x", Reason: strings.Repeat("word ", 50), File: "/c/f"}

	line := reportLineOf(t, part)

	require.LessOrEqual(t, utf8.RuneCountInString(line), maxReportedLineRunes)
	require.True(t, strings.HasSuffix(line, truncationMark), "line = %q, want the cut marked", line)
	require.True(
		t,
		strings.HasSuffix(strings.TrimSuffix(line, truncationMark), "word"),
		"line = %q, want the cut at a word boundary, not mid-word",
		line,
	)
}

func TestNotImportedReportCutsEachItemAtTheBound(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		item string
		want string
	}{
		"at the bound":   {strings.Repeat("é", maxReportedItemRunes), strings.Repeat("é", maxReportedItemRunes) + ": why"},
		"over the bound": {strings.Repeat("é", maxReportedItemRunes+1), strings.Repeat("é", maxReportedItemRunes-len(truncationMark)) + truncationMark + ": why"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			part := firstrun.NotImported{Item: test.item, Reason: "why", File: "/c/f"}

			line := reportLineOf(t, part)

			if diff := cmp.Diff("    "+test.want, line); diff != "" {
				t.Errorf("line (-want +got):\n%s", diff)
			}
		})
	}
}

func TestReportLineCountsAMultiByteItemInRunes(t *testing.T) {
	t.Parallel()
	item := strings.Repeat("🙂", 80)
	line := reportLine(item, strings.Repeat("word ", 60))
	require.Contains(t, line, item+": word word")
	require.LessOrEqual(t, utf8.RuneCountInString(line), maxReportedLineRunes)
}
