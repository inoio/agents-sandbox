package analyser

import (
	"fmt"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configpaths"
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
// write: the allow list configured now plus the write's entries. A login host
// is added only while the configured policy admits it (the lock's rule: no
// deny entry covers it, and an allow entry covers it or the public profile is
// selected), since another session may have saved a narrower policy after the
// analysis; the returned note names a host left out for that reason.
func resolveAddedEntries(write Write, opts ApplyOptions) (Write, string, error) {
	config, err := configuredConfig(opts.Paths, opts.Slug)
	if err != nil {
		return Write{}, "", err
	}
	current := config.Network.Effective()
	var added, keptLogins, notAdmitted []string
	for _, host := range write.AddEntries {
		isLogin := containsHost(write.LoginHosts, host)
		if isLogin && !admitsLoginHost(current, host) {
			notAdmitted = append(notAdmitted, host)
			continue
		}
		if isLogin {
			keptLogins = append(keptLogins, host)
		}
		added = append(added, host)
	}
	write.ConfigValue = sortedUnique(slices.Concat(current.EgressAllow, added))
	write.LoginHosts = keptLogins
	if len(notAdmitted) == 0 {
		return write, "", nil
	}
	return write, notAdmittedNote(notAdmitted), nil
}

// findingAsPlanned returns finding with its additive allow-list write as the
// plan resolved it, so the prompt shows the list that is written and why a
// login host is left out.
func findingAsPlanned(finding Finding, plans []plannedWrite) Finding {
	finding.Writes = slices.Clone(finding.Writes)
	for index, write := range finding.Writes {
		for _, plan := range plans {
			if plan.write.AddEntries == nil || plan.write.ConfigKey != write.ConfigKey ||
				plan.write.Scope != write.Scope {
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
// policy configured when it is planned; the plan rebuilt under the slug lock
// is the one written. Any other write is returned as it is.
func planAddedEntries(plan plannedWrite, opts ApplyOptions) (plannedWrite, error) {
	if plan.write.AddEntries == nil {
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

// admitsLoginHost reports whether policy lets a login host through.
func admitsLoginHost(policy network.Policy, host string) bool {
	if egressEntriesCover(policy.EgressDeny, host) {
		return false
	}
	return egressEntriesCover(policy.EgressAllow, host) || slices.Contains(policy.Profiles, network.ProfilePublic)
}
