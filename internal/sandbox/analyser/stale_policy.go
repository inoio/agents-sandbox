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

// alreadyAdmittedNote reports a network proposal the changed policy already
// covers.
const alreadyAdmittedNote = "the network policy changed after this session was analysed and already admits " +
	"what the session used; nothing to write"

// ConfiguredNetwork reads the network policy the config files and the
// environment set for slug now. The network flags are not config keys, so the
// resolver's policy never carries them: it is the same view the run's resolver
// gave when the session was analysed, which the applier compares before it
// writes.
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

// derivationInputs renders the parts of a policy a network finding is derived
// from: the profiles, the allow and deny lists, and the interception settings.
// The DNS servers and the outbound proxy play no part, so changing them is no
// reason to ask.
func derivationInputs(policy network.Policy) []string {
	return slices.DeleteFunc(policy.Describe(), func(line string) bool {
		return strings.HasPrefix(line, "dns-server: ") || strings.HasPrefix(line, "proxy")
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
	return current, !slices.Equal(derivationInputs(current), derivationInputs(*opts.AnalysedNetwork)), nil
}

// settleChangedNetworkPolicy handles a network finding whose policy changed
// after the analysis, while the slug lock is held. Unchanged, it returns the
// finding as is. Changed, it rebases the finding onto the current policy and,
// when that still changes something, releases the lock to ask (a prompt never
// holds it); on a merge it takes the lock again and rebases onto the policy
// read under it, so a change made while the question was open is kept too. It
// reports stop when the result is final: skipped, nothing left to write, or
// failed.
func settleChangedNetworkPolicy(
	finding Finding,
	plans []plannedWrite,
	opts ApplyOptions,
	release func(),
	result *ApplyResult,
) (Finding, func(), bool) {
	current, changed, err := changedNetworkPolicy(finding, opts)
	if err != nil {
		return finding, release, failed(result, err)
	}
	if !changed {
		return finding, release, false
	}
	merged, proposes := mergedIntoPolicy(finding, current)
	if !proposes {
		return finding, release, nothingLeft(result)
	}
	release()
	release = func() {}
	merge, err := askMergeIntoChangedPolicy(opts.UI, merged, current)
	if err != nil {
		return finding, release, failed(result, err)
	}
	if !merge {
		result.Outcome = OutcomeSkipped
		result.Note = staleNetworkNote
		return finding, release, true
	}
	release, err = lockApplyDestination(finding, plans, opts)
	if err != nil {
		return finding, func() {}, failed(result, err)
	}
	current, err = ConfiguredNetwork(opts.Paths, opts.Slug)
	if err != nil {
		return finding, release, failed(result, err)
	}
	merged, proposes = mergedIntoPolicy(finding, current)
	if !proposes {
		return finding, release, nothingLeft(result)
	}
	result.Note = mergedNetworkNote
	return merged, release, false
}

func failed(result *ApplyResult, err error) bool {
	result.Outcome = OutcomeFailed
	result.Err = err.Error()
	return true
}

func nothingLeft(result *ApplyResult) bool {
	result.Outcome = OutcomeNotApplicable
	result.Note = alreadyAdmittedNote
	return true
}

// mergedIntoPolicy re-derives a network finding against current, the way the
// analysis would have: the allow list becomes current's entries plus the hosts
// the session used and the agent's login hosts, so an entry only the analysed
// policy had is not re-added; the profile is written only while current is not
// already `none`, and interception only while current's hostname rules still
// need it. It reports whether anything is left to write.
func mergedIntoPolicy(finding Finding, current network.Policy) (Finding, bool) {
	merged := finding
	merged.Writes = nil
	proposes := false
	for _, write := range finding.Writes {
		switch {
		case write.ConfigKey == egressAllowKey && !write.Remove:
			allow := sortedUnique(slices.Concat(current.EgressAllow, finding.Evidence.Destinations, write.LoginHosts))
			if slices.Equal(allow, sortedUnique(current.EgressAllow)) {
				continue
			}
			write.ConfigValue = allow
		case write.ConfigKey == profileKey:
			if slices.Equal(current.Profiles, []network.Profile{network.ProfileNone}) {
				continue
			}
		case write.ConfigKey == interceptTLSKey:
			if !hostnameRulesNeedInterception(current) {
				continue
			}
		}
		proposes = proposes || !writeOnlyRendersText(write)
		merged.Writes = append(merged.Writes, write)
	}
	return merged, proposes
}

// changedPolicyPrompt asks whether to merge a rebased network proposal into a
// policy that changed after the analysis, naming each change the merge makes.
func changedPolicyPrompt(merged Finding, current network.Policy) string {
	lines := []string{
		"The network policy changed after this session was analysed, so writing this proposal as it was could undo " +
			"that change. A merge keeps the current policy and makes only these changes:",
	}
	for _, write := range merged.Writes {
		switch write.ConfigKey {
		case egressAllowKey:
			entries, _ := write.ConfigValue.([]string)
			added := slices.DeleteFunc(slices.Clone(entries), func(entry string) bool {
				return slices.Contains(current.EgressAllow, entry)
			})
			lines = append(lines, "- add to network.egress-allow: "+strings.Join(added, ", "))
		case profileKey, interceptTLSKey:
			lines = append(lines, fmt.Sprintf("- set %s to %v", write.ConfigKey, write.ConfigValue))
		}
	}
	return strings.Join(append(lines, "Merge it into the current policy?"), "\n")
}

// askMergeIntoChangedPolicy puts the changed policy to the user, also under
// Save all, which accepted the proposal and not a write over a newer policy.
// The default skips, so an unanswered prompt never writes.
func askMergeIntoChangedPolicy(ui termio.Prompter, merged Finding, current network.Policy) (bool, error) {
	key, err := ui.Select(changedPolicyPrompt(merged, current), []termio.Choice{
		{Key: mergeFindingKey, Label: "Merge", Description: "make only the listed changes to the current policy"},
		{Key: skipFindingKey, Label: "Skip", Description: "write nothing and keep the current policy"},
	}, skipFindingKey)
	if err != nil {
		return false, fmt.Errorf("ask to merge into the changed network policy: %w", err)
	}
	return key == mergeFindingKey, nil
}
