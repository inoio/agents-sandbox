package learnapply

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// configuredConfig reads the config the config files and the environment set
// for slug now. The network flags are not config keys, so its policy never
// carries them.
func configuredConfig(paths configpaths.ConfigPaths, slug string) (*viperconfig.Config, error) {
	resolver, err := viperconfig.NewResolver(nil, paths, slug)
	if err != nil {
		return nil, err
	}
	return resolver.Config(), nil
}

// resolveAddedEntries turns an additive allow-list write into the list to
// write: the list its key holds now plus the write's entries. An agent's own
// list (agents.<agent>.network.egress-allow) adds up across the layers, so the
// write carries forward only the per-slug file's own entries and adds a host
// only when no layer's shared or agent list already names it. A login
// host is added only while the policy the agent's sandbox runs under admits it
// (the lock's rule: no deny entry covers it, and an allow entry covers it or
// the public profile is selected), since another session may have saved a
// narrower policy after the analysis; the returned note names a host left out
// for that reason.
func resolveAddedEntries(write analyser.Write, opts ApplyOptions) (analyser.Write, string, error) {
	setting := *write.ConfigKey()
	agentName, _, ownList := viperconfig.ParseAgentNetworkKey(setting.Key)
	config, configErr := configuredConfig(opts.Paths, opts.Slug)
	var ownEntries []string
	var ownErr error
	if ownList {
		ownEntries, ownErr = viperconfig.LayerAgentEgressAllow(opts.Paths.UserSlugConfigDir(opts.Slug), agentName)
	}
	if err := errors.Join(configErr, ownErr); err != nil {
		return analyser.Write{}, "", err
	}
	current := config.NetworkFor(agentName).Effective()
	listed := current.EgressAllow
	if ownList {
		listed = ownEntries
	}
	added := []string{}
	var keptLogins, notAdmitted []string
	for _, host := range setting.AddEntries {
		isLogin := containsHost(setting.LoginHosts, host)
		if isLogin && !admitsLoginHost(current, host) {
			notAdmitted = append(notAdmitted, host)
			continue
		}
		if isLogin {
			keptLogins = append(keptLogins, host)
		}
		if !slices.Contains(current.EgressAllow, host) {
			added = append(added, host)
		}
	}
	setting.Value = sortedUnique(slices.Concat(listed, added))
	setting.InheritedEntries = sortedUnique(withoutEntries(current.EgressAllow, listed))
	setting.LoginHosts = keptLogins
	// The resolved write names only what it newly allows.
	setting.AddEntries = added
	write.Action = &setting
	if len(notAdmitted) == 0 {
		return write, "", nil
	}
	return write, notAdmittedNote(notAdmitted), nil
}

// findingAsPlanned returns finding with its additive allow-list write as the
// plan resolved it, so the prompt shows the list that is written and why a
// login host is left out.
func findingAsPlanned(finding analyser.Finding, plans []plannedWrite) analyser.Finding {
	finding.Writes = slices.Clone(finding.Writes)
	for index, write := range finding.Writes {
		for _, plan := range plans {
			if !addsEntries(plan.write) || write.ConfigKey() == nil ||
				plan.write.ConfigKey().Key != write.ConfigKey().Key || plan.write.Scope != write.Scope {
				continue
			}
			shown := plan.write
			if plan.note != "" {
				shown.Text = strings.TrimSpace(shown.Text + "\n" + plan.note)
			}
			finding.Writes[index] = shown
		}
	}
	return finding
}

// planAddedEntries resolves an additive allow-list write's list against the
// policy configured when it is planned under the slug lock, which is the list
// written. Any other write is returned as it is.
func planAddedEntries(plan plannedWrite, opts ApplyOptions) (plannedWrite, error) {
	if !addsEntries(plan.write) {
		return plan, nil
	}
	resolved, note, err := resolveAddedEntries(plan.write, opts)
	if err != nil {
		// gomutants:disable-next-line ERRORF_WRAP reason="the apply result keeps only the error's text, so no caller unwraps it"
		return plannedWrite{}, fmt.Errorf("the network policy cannot be read to add to it: %w", err)
	}
	plan.write, plan.note = resolved, note
	return plan, nil
}

// addsEntries reports whether write is an additive allow-list write.
func addsEntries(write analyser.Write) bool {
	setting := write.ConfigKey()
	return setting != nil && setting.AddEntries != nil
}

// notAdmittedNote names the login hosts the configured policy does not admit.
func notAdmittedNote(hosts []string) string {
	listed := strings.Join(hosts, ", ")
	if len(hosts) == 1 {
		return "The configured network policy does not admit the agent's login host " + listed +
			", so it is not added; a sign-in renewal through it stays blocked."
	}
	return "The configured network policy does not admit the agent's login hosts " + listed +
		", so they are not added; a sign-in renewal through them stays blocked."
}

// withoutEntries returns the entries of all that listed does not hold.
func withoutEntries(all, listed []string) []string {
	var rest []string
	for _, entry := range all {
		if !slices.Contains(listed, entry) {
			rest = append(rest, entry)
		}
	}
	return rest
}

// admitsLoginHost reports whether policy lets a login host through.
func admitsLoginHost(policy network.Policy, host string) bool {
	if analyser.EgressEntriesCover(policy.EgressDeny, host) {
		return false
	}
	return analyser.EgressEntriesCover(policy.EgressAllow, host) ||
		slices.Contains(policy.Profiles, network.ProfilePublic)
}
