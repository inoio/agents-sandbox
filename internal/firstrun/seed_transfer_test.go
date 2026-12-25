package firstrun

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

func TestDeclareOfferPatternSpellsTheExactKeys(t *testing.T) {
	t.Parallel()
	offer := DeclareOffer{Agent: "opencode2", HostPath: "h", Paths: nil, decoded: []transfer.DeclarablePath{
		{Path: []string{"mcp", "srv"}, Container: true},
		{Path: []string{"theme"}, Container: false},
		{Path: []string{"mcp", "Srv"}, Container: true},
		{Path: []string{"mcp", "srvName"}, Container: false},
		{Path: []string{"mcp", "srv_name"}, Container: false},
		{Path: []string{"mcp", ""}, Container: false},
		{Path: []string{"mcp", "*"}, Container: false},
		{Path: []string{"srv2"}, Container: false},
	}}
	for index, want := range map[int]string{
		0: "mcp.srv.**", 1: "theme", 2: "mcp.Srv.**", 3: "mcp.srvName", 4: "mcp.srv_name", 7: "srv2",
	} {
		got, ok := offer.Pattern(index)
		require.True(t, ok, index)
		require.Equal(t, want, got)
	}
	for _, index := range []int{5, 6, -1, 8} {
		_, ok := offer.Pattern(index)
		require.False(t, ok, index)
	}
}

func TestDeclareOfferPatternRefusesAnEmptySegment(t *testing.T) {
	t.Parallel()
	offer := DeclareOffer{decoded: []transfer.DeclarablePath{{Path: []string{""}, Container: false}}}

	_, ok := offer.Pattern(0)
	require.False(t, ok)
}

func TestDeclareOfferPatternRefusesAKeyNoPatternCanSpell(t *testing.T) {
	t.Parallel()
	offer := DeclareOffer{decoded: []transfer.DeclarablePath{{Path: []string{"a/b"}, Container: false}}}

	_, ok := offer.Pattern(0)
	require.False(t, ok)
}

func TestDeclareOfferPatternRefusesADoubleWildcardSegment(t *testing.T) {
	t.Parallel()
	offer := DeclareOffer{decoded: []transfer.DeclarablePath{{Path: []string{"a", "**"}, Container: false}}}

	_, ok := offer.Pattern(0)
	require.False(t, ok)
}

// Reopening setup never copies instructions, so it withholds none either.
func TestWithheldInstructionsAreNoneWhenSetupIsReopened(t *testing.T) {
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".claude/CLAUDE.md", "# rules\n")
	run := seedRun{targetDir: t.TempDir()}
	require.Len(t, run.withheldInstructions(claudeCodeAgent(t), hostHome).admitted, 1)

	run.reopenSetup = true

	require.Empty(t, run.withheldInstructions(claudeCodeAgent(t), hostHome).admitted)
}
