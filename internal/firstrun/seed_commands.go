package firstrun

import (
	"maps"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// CommandOffer asks the user to import the local MCP server commands of a host
// file that can run in the sandbox. Runnable may be empty.
type CommandOffer struct {
	Agent         string
	HostPath      string
	MoreHostPaths []string
	Runnable      []transfer.Command
	Blocked       []transfer.Command
	// Needs names, per runnable command, what it calls that the sandbox lacks.
	Needs map[transfer.Command]hookcheck.Needs
	// NeedsNode are the runnable commands that need node.
	NeedsNode []transfer.Command
}

// offerCommands offers, per member with local MCP server commands, to import
// the ones that can run in the sandbox.
func (run seedRun) offerCommands(
	collected *declarations, policy transfer.TransferPolicy, members []seedCandidate, opts SeedOptions,
) {
	collected.commands = map[string]transfer.CommandSelection{}
	collected.askedCommands = map[string][][]string{}
	patterns := slices.Concat(opts.Patterns, collected.patterns)
	declared := withCreatedSecrets(envsecret.DeclaredForTransfer(run.paths, run.slug), collected.created)
	for _, member := range members {
		run.commands = collected.commands
		run.offerMemberCommands(collected, policy, members, member, patterns, declared, opts)
	}
}

// noteUnconsentedCommands records that a member holds commands no question
// would consent to without a terminal.
func (run seedRun) noteUnconsentedCommands(
	collected *declarations, policy transfer.TransferPolicy, members []seedCandidate, opts SeedOptions,
) {
	patterns := slices.Concat(opts.Patterns, collected.patterns)
	declared := withCreatedSecrets(envsecret.DeclaredForTransfer(run.paths, run.slug), collected.created)
	for _, member := range members {
		base := run.transferMember(policy, members, member, patterns, declared)
		review, ok := transfer.ReviewCommands(policy, base.result.Original)
		if ok && len(review.Runnable)+len(review.Blocked) > 0 {
			collected.unconsentedCommands = true
			return
		}
	}
}

func (run seedRun) offerMemberCommands(
	collected *declarations, policy transfer.TransferPolicy, members []seedCandidate, member seedCandidate,
	patterns []keypattern.Pattern, declared envsecret.TransferDeclarations, opts SeedOptions,
) {
	base := run.transferMember(policy, members, member, patterns, declared)
	review, ok := transfer.ReviewCommands(policy, base.result.Original)
	if !ok {
		return
	}
	selection := commandSelectionOf(review, review.Runnable)
	asked := commandPaths(review)
	admitted, importable := run.dryRunWithCommands(
		*collected, policy, members, member.hostPath, selection, asked, opts,
	)
	if !importable {
		collected.unconsentedCommands = true
		return
	}
	run.hookScripts.credentials = credentialValues(admitted)
	review = review.Withholding(run.holdsCredential)
	offer := run.commandOffer(member.hostPath, review)
	selected, accepted := run.selectCommands(offer, opts)
	chosen := selected.chosen
	leftOut := selected.leftOut
	if !accepted {
		collected.commands[member.hostPath] = commandSelectionOf(review, nil)
		collected.askedCommands[member.hostPath] = commandPaths(review)
		if len(review.Runnable) == 0 {
			collected.importNothing = true
			return
		}
		for _, command := range leftOut {
			collected.leftOutNames = append(collected.leftOutNames, command.Slot)
		}
		return
	}
	collected.commands[member.hostPath] = commandSelectionOf(review, chosen)
	collected.askedCommands[member.hostPath] = commandPaths(review)
	for _, command := range leftOut {
		collected.leftOutNames = append(collected.leftOutNames, command.Slot)
	}
	collected.nodeSettings = append(collected.nodeSettings, selected.nodeSettings...)
}

func (run seedRun) commandOffer(hostPath string, review transfer.CommandReview) CommandOffer {
	needs := map[transfer.Command]hookcheck.Needs{}
	var needsNode []transfer.Command
	for _, command := range review.Runnable {
		need := run.hookScripts.agent.CommandNeeds(command.Command)
		need.Programs = run.hookScripts.agent.Programs(command.Command)
		need.Programs = slices.DeleteFunc(need.Programs, func(program string) bool {
			return slices.Contains(nodePrograms, program)
		})
		if len(need.Variables)+len(need.Programs) > 0 {
			needs[command] = need
		}
		if command.NeedsNode && !run.profile.ImageSpec().RequiresNode {
			needsNode = append(needsNode, command)
		}
	}
	return CommandOffer{
		Agent: run.agentName, HostPath: hostPath, MoreHostPaths: nil,
		Runnable: review.Runnable, Blocked: review.Blocked, Needs: needs, NeedsNode: needsNode,
	}
}

type selectedCommands struct {
	chosen       []transfer.Command
	leftOut      []transfer.Command
	nodeSettings []string
}

func (run seedRun) selectCommands(offer CommandOffer, opts SeedOptions) (selectedCommands, bool) {
	chosen, accepted := opts.SelectCommands(offer)
	chosen = slices.DeleteFunc(slices.Clone(chosen), func(command transfer.Command) bool {
		return !slices.Contains(offer.Runnable, command)
	})
	if len(chosen) == 0 && len(offer.Runnable) > 0 {
		accepted = false
	}
	if !accepted {
		return selectedCommands{
			chosen: nil, leftOut: slices.Concat(offer.Blocked, offer.Runnable), nodeSettings: nil,
		}, false
	}
	leftOut := slices.Clone(offer.Blocked)
	for _, command := range offer.Runnable {
		if !slices.Contains(chosen, command) {
			leftOut = append(leftOut, command)
		}
	}
	var nodeCommands []transfer.Command
	for _, command := range chosen {
		if slices.Contains(offer.NeedsNode, command) {
			nodeCommands = append(nodeCommands, command)
		}
	}
	var nodeNamed []string
	for _, command := range nodeCommands {
		nodeNamed = append(nodeNamed, nodeSettingLine(command))
	}
	if len(nodeCommands) > 0 && len(nodeNamed) > 0 && opts.ImportNodeSettings != nil &&
		!opts.ImportNodeSettings(nodeNamed) {
		chosen = slices.DeleteFunc(chosen, func(command transfer.Command) bool {
			return slices.Contains(nodeCommands, command)
		})
		for _, command := range nodeCommands {
			command.Reason = needsNodeReason
			leftOut = append(leftOut, command)
		}
		nodeNamed = nil
	}
	if len(chosen) == 0 && len(offer.Runnable) > 0 {
		return selectedCommands{chosen: nil, leftOut: leftOut, nodeSettings: nil}, false
	}
	return selectedCommands{chosen: chosen, leftOut: leftOut, nodeSettings: nodeNamed}, true
}

func nodeSettingLine(command transfer.Command) string {
	return "`" + command.Slot + "`: " + command.Shown
}

func commandSelectionOf(
	review transfer.CommandReview, chosen []transfer.Command,
) transfer.CommandSelection {
	var left []transfer.Command
	for _, command := range slices.Concat(review.Runnable, review.Blocked) {
		if !slices.Contains(chosen, command) {
			left = append(left, command)
		}
	}
	return transfer.CommandSelection{Fingerprint: review.Fingerprint, Left: left}
}

func commandPaths(review transfer.CommandReview) [][]string {
	var paths [][]string
	for _, command := range slices.Concat(review.Runnable, review.Blocked) {
		paths = append(paths, strings.Split(command.Slot, "."))
	}
	return paths
}

func (run seedRun) dryRunWithCommands(
	collected declarations, policy transfer.TransferPolicy, members []seedCandidate,
	hostPath string, selection transfer.CommandSelection, asked [][]string, opts SeedOptions,
) ([]admittedTransfer, bool) {
	decl := collected
	decl.commands = map[string]transfer.CommandSelection{}
	maps.Copy(decl.commands, collected.commands)
	decl.commands[hostPath] = selection
	decl.askedCommands = map[string][][]string{}
	maps.Copy(decl.askedCommands, collected.askedCommands)
	decl.askedCommands[hostPath] = asked
	return run.dryRunInstall(policy, members, decl, acceptEveryLaterOffer(opts))
}
