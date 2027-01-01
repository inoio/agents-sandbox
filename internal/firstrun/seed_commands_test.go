package firstrun

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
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

func TestCommandOfferComputesWhichCommandsNeedNode(t *testing.T) {
	t.Parallel()
	profile, ok := agent.Lookup("opencode2")
	require.True(t, ok)
	run := seedRun{profile: profile}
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
}

func TestSelectCommandsFiltersChosenToTheRunnableOffer(t *testing.T) {
	t.Parallel()
	offered := transfer.Command{Slot: "mcp.servers.a", Shown: "echo a", Program: "echo"}
	foreign := transfer.Command{Slot: "mcp.servers.foreign", Shown: "echo foreign", Program: "echo"}
	run := seedRun{}

	selected, accepted := run.selectCommands(CommandOffer{Runnable: []transfer.Command{offered}}, SeedOptions{
		SelectCommands: func(CommandOffer) ([]transfer.Command, bool) {
			return []transfer.Command{foreign, offered}, true
		},
	})

	require.True(t, accepted)
	require.Equal(t, []transfer.Command{offered}, selected.chosen)
	require.Empty(t, selected.leftOut)
}

func TestSelectCommandsAcceptsAChosenNonEmptySet(t *testing.T) {
	t.Parallel()
	offered := transfer.Command{Slot: "mcp.servers.a", Shown: "echo a", Program: "echo"}
	run := seedRun{}

	selected, accepted := run.selectCommands(CommandOffer{Runnable: []transfer.Command{offered}}, SeedOptions{
		SelectCommands: func(offer CommandOffer) ([]transfer.Command, bool) {
			return offer.Runnable, true
		},
	})

	require.True(t, accepted)
	require.Equal(t, []transfer.Command{offered}, selected.chosen)
	require.Empty(t, selected.leftOut)
}

func TestSelectCommandsKeepsTheNonNodeCommandsWhenNodeIsDeclined(t *testing.T) {
	t.Parallel()
	nodeCommand := transfer.Command{
		Slot: "mcp.servers.node", Shown: "npx -y pkg", Program: "npx", NeedsNode: true,
	}
	plain := transfer.Command{Slot: "mcp.servers.plain", Shown: "echo hi", Program: "echo"}
	offer := CommandOffer{
		Runnable: []transfer.Command{nodeCommand, plain}, NeedsNode: []transfer.Command{nodeCommand},
	}
	var asked []string
	run := seedRun{}

	selected, accepted := run.selectCommands(offer, SeedOptions{
		SelectCommands: func(offer CommandOffer) ([]transfer.Command, bool) { return offer.Runnable, true },
		ImportNodeSettings: func(settings []string) bool {
			asked = append(asked, settings...)
			return false
		},
	})

	require.True(t, accepted)
	require.Equal(t, []string{"`mcp.servers.node`: npx -y pkg"}, asked)
	require.Equal(t, []transfer.Command{plain}, selected.chosen)
	require.Len(t, selected.leftOut, 1)
	require.Equal(t, nodeCommand.Slot, selected.leftOut[0].Slot)
	require.Equal(t, needsNodeReason, selected.leftOut[0].Reason)
	require.Empty(t, selected.nodeSettings)
}

func TestSelectCommandsDoesNotAskAboutNodeWithoutNodeCommands(t *testing.T) {
	t.Parallel()
	plain := transfer.Command{Slot: "mcp.servers.plain", Shown: "echo hi", Program: "echo"}
	called := false
	run := seedRun{}

	selected, accepted := run.selectCommands(CommandOffer{Runnable: []transfer.Command{plain}}, SeedOptions{
		SelectCommands: func(offer CommandOffer) ([]transfer.Command, bool) { return offer.Runnable, true },
		ImportNodeSettings: func([]string) bool {
			called = true
			return false
		},
	})

	require.True(t, accepted)
	require.False(t, called)
	require.Equal(t, []transfer.Command{plain}, selected.chosen)
}

func TestCommandOfferOmitsNodeNeedsForAProfileWhoseImageHasNode(t *testing.T) {
	t.Parallel()
	profile, ok := agent.Lookup("pi")
	require.True(t, ok)
	run := seedRun{profile: profile}
	command := transfer.Command{
		Slot: "mcp.servers.x", Shown: "npx -y pkg", Command: "npx -y pkg",
		Program: "npx", NeedsNode: true,
	}

	offer := run.commandOffer("opencode.jsonc", transfer.CommandReview{Runnable: []transfer.Command{command}})

	require.Empty(t, offer.NeedsNode)
}

func commandSeedSetup(t *testing.T, document string) (seedRun, transfer.TransferPolicy, []seedCandidate, string) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	hostHome := t.TempDir()
	hostPath := filepath.Join(hostHome, ".config", "opencode", "opencode.jsonc")
	require.NoError(t, os.MkdirAll(filepath.Dir(hostPath), 0o700))
	require.NoError(t, os.WriteFile(hostPath, []byte(document), 0o600))
	profile, ok := agent.Lookup("opencode2")
	require.True(t, ok)
	policy, ok := transfer.PolicyFor("opencode2")
	require.True(t, ok)
	targetDir := filepath.Join(t.TempDir(), "opencode2")
	run := seedRun{
		agentName: "opencode2", profile: profile, paths: configpaths.Get(), slug: "widget-abc",
		targetDir: targetDir, hookScripts: newHookScripts(hostHome, targetDir, nil),
	}
	members := []seedCandidate{{hostPath: hostPath, path: ".config/opencode/opencode.jsonc"}}
	return run, policy, members, hostPath
}

func TestDryRunWithCommandsCopiesTheSelectionWithoutMutatingCollected(t *testing.T) {
	run, policy, members, hostPath := commandSeedSetup(t,
		`{"mcp":{"servers":{"keep":{"type":"local","command":["echo","keep"]},`+
			`"block":{"type":"local","command":["deno","fmt"]}}}}`)
	declared := envsecret.DeclaredForTransfer(run.paths, run.slug)
	base := run.transferMember(policy, members, members[0], nil, declared)
	review, ok := transfer.ReviewCommands(policy, base.result.Original)
	require.True(t, ok)
	selection := commandSelectionOf(review, review.Runnable)
	collected := declarations{
		commands:      map[string]transfer.CommandSelection{"/previous": {}},
		askedCommands: map[string][][]string{},
	}

	admitted, importable := run.dryRunWithCommands(
		collected, policy, members, hostPath, selection, SeedOptions{ChooseSettings: takeEverySetting},
	)

	require.True(t, importable)
	require.Len(t, admitted, 1)
	require.NotContains(t, collected.commands, hostPath, "the dry run does not record its selection in the caller")
	require.Contains(t, collected.commands, "/previous")
	require.Nil(t, transfer.LookupTransferPath(admitted[0].result.Installed, []string{"mcp", "servers", "block"}))
	require.NotNil(t, transfer.LookupTransferPath(admitted[0].result.Installed, []string{"mcp", "servers", "keep"}))
}

func TestDryRunInstallAsksNoCommandConsent(t *testing.T) {
	run, policy, members, _ := commandSeedSetup(t,
		`{"share":"disabled","mcp":{"servers":{`+commandEverything+`}}}`)

	_, ok := run.dryRunInstall(policy, members, declarations{},
		SeedOptions{ChooseSettings: takeEverySetting})

	require.True(t, ok)
}

func TestOfferLaterDeclarationsSkipsTheUnconsentedCheckInADryRun(t *testing.T) {
	run, policy, members, _ := commandSeedSetup(t,
		`{"share":"disabled","mcp":{"servers":{`+commandEverything+`}}}`)
	asked := false
	collected := declarations{dryRun: true}

	run.offerLaterDeclarations(&collected, policy, members, SeedOptions{
		ChooseSettings: func(offer SummaryOffer) SummaryAnswer {
			asked = true
			return takeEverySetting(offer)
		},
	})

	require.True(t, asked)
	require.False(t, collected.unconsentedCommands)
}

func TestOfferLaterDeclarationsSkipsTheUnconsentedCheckWhenCommandsWereDecided(t *testing.T) {
	run, policy, members, _ := commandSeedSetup(t,
		`{"share":"disabled","mcp":{"servers":{`+commandEverything+`}}}`)
	asked := false
	collected := declarations{commands: map[string]transfer.CommandSelection{}}

	run.offerLaterDeclarations(&collected, policy, members, SeedOptions{
		ChooseSettings: func(offer SummaryOffer) SummaryAnswer {
			asked = true
			return takeEverySetting(offer)
		},
	})

	require.True(t, asked)
	require.False(t, collected.unconsentedCommands)
}

func TestOfferLaterDeclarationsNotesUnconsentedCommandsOutsideADryRun(t *testing.T) {
	run, policy, members, _ := commandSeedSetup(t,
		`{"mcp":{"servers":{`+commandEverything+`}}}`)
	collected := declarations{}

	run.offerLaterDeclarations(&collected, policy, members, SeedOptions{
		ChooseSettings: takeEverySetting,
	})

	require.True(t, collected.unconsentedCommands)
}
