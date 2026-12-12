package analyser

import (
	"fmt"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// mergeFindingKey is the Select key that merges a network proposal into a
// policy that changed after the session was analysed.
const mergeFindingKey = "m"

// networkKeyPrefix prefixes every network policy config key.
const networkKeyPrefix = "network."

// staleNetworkNote explains a network proposal skipped over a changed policy.
const staleNetworkNote = "the network policy changed after this session was analysed; nothing was written, " +
	"so the newer policy stays. A new learning session proposes against it"

// mergedNetworkNote reports a network proposal merged into a changed policy.
const mergedNetworkNote = "merged into the network policy that changed after this session was analysed"

// ConfiguredNetwork reads the network policy the config files and the
// environment set for slug now. Flags are left out, so a flag on either run
// does not read as a policy change: a learn proposal records this policy when
// it is analysed and the applier compares it again before writing.
func ConfiguredNetwork(paths configpaths.ConfigPaths, slug string) (network.Policy, error) {
	resolver, err := viperconfig.NewResolver(nil, paths, slug)
	if err != nil {
		return network.Policy{}, fmt.Errorf("read the network policy: %w", err)
	}
	return resolver.Config().Network.Effective(), nil
}

// writesNetworkPolicy reports whether a finding was derived against the
// session's network policy and writes it: the egress lock and the
// interception finding.
func writesNetworkPolicy(finding Finding) bool {
	return finding.Kind == KindObservation && slices.ContainsFunc(finding.Writes, func(write Write) bool {
		return strings.HasPrefix(write.ConfigKey, networkKeyPrefix)
	})
}

// changedNetworkPolicy reads the configured policy and reports whether it
// differs from the one the finding was analysed against. A finding that
// writes no network key, or a caller that recorded no analysed policy, is
// never changed.
func changedNetworkPolicy(finding Finding, opts ApplyOptions) (network.Policy, bool, error) {
	if opts.AnalysedNetwork == nil || !writesNetworkPolicy(finding) {
		return network.Policy{}, false, nil
	}
	current, err := ConfiguredNetwork(opts.Paths, opts.Slug)
	if err != nil {
		return network.Policy{}, false, err
	}
	return current, !slices.Equal(current.Describe(), opts.AnalysedNetwork.Describe()), nil
}

// mergedIntoPolicy rebases a network finding onto current: its allow list
// becomes current's entries plus the hosts the session used and the agent's
// login hosts, so an entry the analysed policy had and current dropped is not
// re-added. Its other writes are kept.
func mergedIntoPolicy(finding Finding, current network.Policy) Finding {
	merged := finding
	merged.Writes = slices.Clone(finding.Writes)
	for i, write := range merged.Writes {
		if write.ConfigKey != egressAllowKey || write.Remove {
			continue
		}
		merged.Writes[i].ConfigValue = sortedUnique(
			slices.Concat(current.EgressAllow, finding.Evidence.Destinations, write.LoginHosts),
		)
	}
	return merged
}

// addedByMerge returns the allow entries a merge adds to current.
func addedByMerge(finding Finding, current network.Policy) []string {
	allow, ok := egressAllowWriteOf(mergedIntoPolicy(finding, current))
	if !ok {
		return nil
	}
	entries, _ := allow.ConfigValue.([]string)
	return slices.DeleteFunc(slices.Clone(entries), func(entry string) bool {
		return slices.Contains(current.EgressAllow, entry)
	})
}

// changedPolicyPrompt asks whether to merge a network proposal into a policy
// that changed after the analysis, naming what the merge adds.
func changedPolicyPrompt(finding Finding, current network.Policy) string {
	addition := "The merge keeps the current egress-allow entries and adds no egress-allow entry."
	if added := addedByMerge(finding, current); len(added) > 0 {
		addition = "The merge keeps the current egress-allow entries and adds: " + strings.Join(added, ", ") + "."
	}
	return strings.Join([]string{
		"The network policy changed after this session was analysed, so writing this proposal could undo that change.",
		addition,
		"Merge it into the current policy?",
	}, "\n")
}

// askMergeIntoChangedPolicy puts the changed policy to the user, also under
// Save all, which accepted the proposal and not a write over a newer policy.
// The default skips, so an unanswered prompt never writes.
func askMergeIntoChangedPolicy(ui termio.Prompter, finding Finding, current network.Policy) (bool, error) {
	key, err := ui.Select(changedPolicyPrompt(finding, current), []termio.Choice{
		{Key: mergeFindingKey, Label: "Merge", Description: "add this session's hosts to the current policy"},
		{Key: skipFindingKey, Label: "Skip", Description: "write nothing and keep the current policy"},
	}, skipFindingKey)
	if err != nil {
		return false, fmt.Errorf("ask to merge into the changed network policy: %w", err)
	}
	return key == mergeFindingKey, nil
}
