package firstrun

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

func TestSelectCommandsCountsNoneOfANonEmptySetAsDeclining(t *testing.T) {
	t.Parallel()
	command := transfer.Command{
		Slot: "mcp.servers.x", Shown: "echo hi", Command: "echo hi", Program: "echo", Disabled: false, NeedsNode: false,
	}
	offer := CommandOffer{Runnable: []transfer.Command{command}}
	run := seedRun{}

	selected, accepted := run.selectCommands(offer, SeedOptions{
		SelectCommands: func(CommandOffer) ([]transfer.Command, bool) {
			return nil, true
		},
	})

	require.False(t, accepted)
	require.Empty(t, selected.chosen)
	require.Equal(t, []transfer.Command{command}, selected.leftOut)
}

func TestSelectCommandsAsksAboutNodeCommandsAndLeavesThemOutOnNo(t *testing.T) {
	t.Parallel()
	command := transfer.Command{
		Slot: "mcp.servers.x", Shown: "npx -y pkg", Program: "npx", NeedsNode: true,
	}
	offer := CommandOffer{Runnable: []transfer.Command{command}, NeedsNode: []transfer.Command{command}}
	var asked []string
	run := seedRun{}

	selected, accepted := run.selectCommands(offer, SeedOptions{
		SelectCommands: func(offer CommandOffer) ([]transfer.Command, bool) {
			return offer.Runnable, true
		},
		ImportNodeSettings: func(settings []string) bool {
			asked = append(asked, settings...)
			return false
		},
	})

	require.False(t, accepted)
	require.Equal(t, []string{"`mcp.servers.x`: npx -y pkg"}, asked)
	require.Empty(t, selected.chosen)
	require.Empty(t, selected.nodeSettings)
	require.Len(t, selected.leftOut, 1)
	require.Equal(t, needsNodeReason, selected.leftOut[0].Reason)
}

func TestCommandOfferComputesAdvisoryNeedsAndNode(t *testing.T) {
	t.Parallel()
	profile, ok := agent.Lookup("opencode2")
	require.True(t, ok)
	run := seedRun{
		profile: profile,
		hookScripts: newRunHookScripts(
			hookcheck.OpenCode2, t.TempDir(), t.TempDir(), nil, SeedOptions{},
		),
	}
	review := transfer.CommandReview{Runnable: []transfer.Command{
		{
			Slot: "mcp.servers.x", Shown: "npx -y pkg", Command: "'npx' '-y' 'pkg'",
			Program: "npx", NeedsNode: true,
		},
		{
			Slot: "mcp.servers.y", Shown: "deno fmt", Command: "'deno' 'fmt'",
			Program: "deno", NeedsNode: false,
		},
	}}

	offer := run.commandOffer("opencode.jsonc", review)

	require.Equal(t, []transfer.Command{review.Runnable[0]}, offer.NeedsNode)
	needs, found := offer.Needs[review.Runnable[1]]
	require.True(t, found)
	require.Equal(t, []string{"deno"}, needs.Programs)
	_, nodeHadPrograms := offer.Needs[review.Runnable[0]]
	require.False(t, nodeHadPrograms, "the node family is named by the node line, not as a missing program")
}
