package firstrun

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

func TestAuthorizeAcceptsEachPatternOnce(t *testing.T) {
	t.Parallel()
	var collected declarations

	collected.authorize("theme", "theme", "layout")

	require.Equal(t, []string{"theme", "layout"}, collected.raw)
	require.Len(t, collected.patterns, 2)
}

func TestSummaryRefusalsDoNotClaimAnEditWhenNothingWasRead(t *testing.T) {
	t.Parallel()

	require.Empty(t, summaryRefusals("opencode2", declarations{}, []seedMemberWalk{{}}, nil))
}

func TestSplitRefusalsRendersOnlySplitSettings(t *testing.T) {
	t.Parallel()
	refusal := func(file string, reason transfer.TransferReason) transfer.UnitRefusal {
		return transfer.UnitRefusal{File: file, Refusal: transfer.FileRefusal(reason)}
	}

	refusals := splitRefusals("opencode2", []transfer.UnitRefusal{
		refusal("other", transfer.ReasonExcludedPath),
		refusal("ambiguous", transfer.ReasonAmbiguousDocument),
		refusal("server", transfer.ReasonSplitMCPServer),
	}, nil)

	require.Len(t, refusals, 2)
	require.Contains(t, refusals[0], "ambiguous")
	require.Contains(t, refusals[1], "server")
}

func TestNoSummaryIsAskedOnceNoAnswerCouldImportTheUnit(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	hostPath := filepath.Join(t.TempDir(), "opencode.jsonc")
	require.NoError(t, os.WriteFile(hostPath, []byte(`{"share":"manual"}`), 0o600))
	policy, ok := transfer.PolicyFor("opencode2")
	require.True(t, ok)
	run := seedRun{
		agentName: "opencode2", paths: configpaths.Get(), slug: "widget-abc",
		targetDir: filepath.Join(t.TempDir(), "opencode2"),
	}
	members := []seedCandidate{{hostPath: hostPath, path: "opencode.jsonc"}}

	for name, test := range map[string]struct {
		collected declarations
		asked     int
	}{
		"nothing stands in the way": {declarations{}, 1},
		"nothing is imported":       {declarations{importNothing: true}, 0},
		"a plugin stopped it":       {declarations{stoppedAtPlugin: "a"}, 0},
		"kept plugins refuse it":    {declarations{refusingPlugins: []string{"a"}}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			asked := 0
			collected := test.collected

			run.offerLaterDeclarations(&collected, policy, members, SeedOptions{
				ChooseSettings: func(offer SummaryOffer) SummaryAnswer {
					asked++
					return takeEverySetting(offer)
				},
			})

			require.Equal(t, test.asked, asked)
		})
	}
}

func TestUnitShapeRefusalsNameAServerSplitAcrossMembers(t *testing.T) {
	t.Parallel()
	const server = `{"mcp":{"servers":{"srv":{"type":"remote","url":"https://mcp.example.com/mcp"}}}}`
	policy, ok := transfer.PolicyFor("opencode2")
	require.True(t, ok)
	walk := transfer.WalkUnit(transfer.UnitWalkRequest{
		Policy: policy, Direction: transfer.TransferSeed,
		Files: []transfer.UnitFile{
			{Path: "/h/opencode.json", Content: []byte(server)},
			{Path: "/h/opencode.jsonc", Content: []byte(server)},
		},
		Shared: transfer.TransferRequest{Direction: transfer.TransferSeed},
	})

	refusals := unitShapeRefusals(policy, walk)

	require.NotEmpty(t, refusals)
	require.Contains(t, refusals[0], "more than one config file gives an MCP server")
}
