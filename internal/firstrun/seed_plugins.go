package firstrun

import (
	"slices"

	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// PluginDecision is the answer to one PluginOffer.
type PluginDecision int

const (
	// PluginStop ends the import: the entry is neither imported nor left out.
	PluginStop PluginDecision = iota
	// PluginImport copies the entry unchanged.
	PluginImport
	// PluginLeaveOut imports the file without the entry.
	PluginLeaveOut
)

// PluginOffer asks about one plugin entry of a host file the policy does not
// admit. ScopeDir is the per-slug agent config directory.
type PluginOffer struct {
	Agent    string
	HostPath string
	ScopeDir string
	Plugin   transfer.Plugin
}

// hostPlugins is the review of one unit member.
type hostPlugins struct {
	hostPath string
	review   transfer.PluginReview
}

// pluginChoices are the answers over every member: what to leave out, what to
// keep, and the patterns that authorize the lists a kept entry stays in.
type pluginChoices struct {
	selections map[string]transfer.PluginSelection
	leftOut    []string
	kept       []string
	raw        []string
	// stoppedAt names the plugin whose question ended the import.
	stoppedAt string
}

// offerPlugins asks about each unadmitted plugin once the unit would import
// without them, and records the answers in collected. A kept plugin can still
// refuse the unit, which only a dry run with the answers shows. Every member's
// lists are pinned, asked about or not, so none gains an entry before the lock.
func (run seedRun) offerPlugins(
	collected *declarations, policy transfer.TransferPolicy, members []seedCandidate,
	declared envsecret.TransferDeclarations, opts SeedOptions,
) {
	var found []hostPlugins
	collected.plugins = map[string]transfer.PluginSelection{}
	asks := false
	patterns := slices.Concat(opts.Patterns, collected.patterns)
	for _, member := range members {
		base := run.transferMember(policy, members, member, patterns, declared)
		review, ok := transfer.ReviewPlugins(policy, base.result.Original)
		asks = asks || ok
		found = append(found, hostPlugins{hostPath: member.hostPath, review: review})
		collected.plugins[member.hostPath] = transfer.PluginSelection{Fingerprint: review.Fingerprint, Left: nil}
	}
	// gomutants:disable-next-line BRANCH_IF reason="it only skips a dry run that would ask nothing"
	if !asks {
		return
	}
	none := run.choosePlugins(found, leaveOutPlugin)
	if !run.importableWithPlugins(*collected, policy, members, none, opts) {
		return
	}
	choices := run.choosePlugins(found, opts.SelectPlugin)
	if choices.stoppedAt != "" {
		collected.stoppedAtPlugin = choices.stoppedAt
		return
	}
	if !run.importableWithPlugins(*collected, policy, members, choices, opts) {
		collected.refusingPlugins = choices.kept
	}
	collected.addPlugins(choices)
}

// leaveOutPlugin is the answer the dry run before the questions gives.
func leaveOutPlugin(PluginOffer) PluginDecision { return PluginLeaveOut }

// choosePlugins asks decide about every plugin found until it stops.
func (run seedRun) choosePlugins(found []hostPlugins, decide func(PluginOffer) PluginDecision) pluginChoices {
	choices := pluginChoices{
		selections: map[string]transfer.PluginSelection{}, leftOut: nil, kept: nil, raw: nil, stoppedAt: "",
	}
	for _, member := range found {
		selection := transfer.PluginSelection{Fingerprint: member.review.Fingerprint, Left: nil}
		for _, plugin := range member.review.Plugins {
			switch decide(PluginOffer{
				Agent: run.agentName, HostPath: member.hostPath, ScopeDir: run.targetDir, Plugin: plugin,
			}) {
			case PluginImport:
				choices.kept = append(choices.kept, plugin.Shown)
				if pattern := plugin.List + ".**"; !slices.Contains(choices.raw, pattern) {
					choices.raw = append(choices.raw, pattern)
				}
			case PluginLeaveOut:
				selection.Left = append(selection.Left, plugin)
				choices.leftOut = append(choices.leftOut, plugin.Shown)
			case PluginStop:
				choices.stoppedAt = plugin.Shown
				return choices
			}
		}
		choices.selections[member.hostPath] = selection
	}
	return choices
}

func (collected *declarations) addPlugins(choices pluginChoices) {
	collected.plugins, collected.leftOutPlugins = choices.selections, choices.leftOut
	for _, raw := range choices.raw {
		// The list keys are valid patterns.
		compiled, _ := keypattern.Compile(raw)
		collected.raw = append(collected.raw, raw)
		collected.patterns = append(collected.patterns, compiled)
	}
}

// refusesOverPlugins reports whether file refuses over a plugin list the
// questions cover: the declare offer never authorizes such a list as a whole.
func refusesOverPlugins(policy transfer.TransferPolicy, file transferredFile) bool {
	review, _ := transfer.ReviewPlugins(policy, file.result.Original)
	return slices.ContainsFunc(review.Plugins, func(plugin transfer.Plugin) bool {
		return slices.ContainsFunc(file.result.Declarable, func(declarable transfer.DeclarablePath) bool {
			return declarable.Path[0] == plugin.List
		})
	})
}

// importableWithPlugins dry-runs the install as a user who gives these answers
// and accepts every later offer would get it.
func (run seedRun) importableWithPlugins(
	collected declarations, policy transfer.TransferPolicy, members []seedCandidate, choices pluginChoices,
	opts SeedOptions,
) bool {
	collected.addPlugins(choices)
	opts.SelectPlugin = nil
	_, ok := run.dryRunInstall(policy, members, collected, opts)
	return ok
}
