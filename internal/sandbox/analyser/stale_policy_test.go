package analyser

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// staleLockFinding is the egress lock a session analysed under a policy that
// allowed old.example proposes: it keeps old.example and adds the used host
// and the agent's login host.
func staleLockFinding() Finding {
	return Finding{
		Kind: KindObservation,
		Evidence: Evidence{
			Summary:      "lock egress to the destinations this session used",
			Destinations: []string{"used.example"},
			Count:        1,
			Succeeded:    true,
			Channel:      evidenceChannelProxy,
		},
		Writes: []Write{
			{Scope: ScopePerSlugUser, ConfigKey: "network.profile", ConfigValue: "none"},
			{
				Scope:       ScopePerSlugUser,
				ConfigKey:   egressAllowKey,
				ConfigValue: []string{"login.example", "old.example", "used.example"},
				LoginHosts:  []string{"login.example"},
			},
		},
	}
}

// withNetworkEnvUnset keeps the developer's or CI's network environment out of
// the configured policy the applier reads.
func withNetworkEnvUnset(t *testing.T) {
	t.Helper()
	for _, key := range []string{"network.profile", "network.egress-allow", "network.intercept-tls"} {
		unsetKeyEnvironment(t, key)
	}
}

// writeSlugConfig replaces the per-slug config file, as another session's
// saved lock would.
func writeSlugConfig(t *testing.T, cp configpaths.ConfigPaths, content string) string {
	t.Helper()
	dir := cp.UserSlugConfigDir(testSlug)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// staleAnsweringUI accepts the finding and answers the changed-policy question
// with answer, recording that question's prompt.
func staleAnsweringUI(answer string, stalePrompt *string) *termiotest.Mock {
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(prompt string, choices []termio.Choice, _ string) (string, error) {
		if slices.ContainsFunc(choices, func(choice termio.Choice) bool { return choice.Key == mergeFindingKey }) {
			*stalePrompt = prompt
			return answer, nil
		}
		return applyFindingKey, nil
	}
	return ui
}

func analysedPublic() *network.Policy {
	//exhaustruct:ignore // the zero policy is the default public profile
	policy := network.Policy{EgressAllow: []string{"old.example"}}
	return &policy
}

func readSlugPolicy(t *testing.T, cp configpaths.ConfigPaths) network.Policy {
	t.Helper()
	policy, err := ConfiguredNetwork(cp, testSlug)
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

// TestConfiguredNetworkReadsTheConfigFiles pins the baseline reader: it
// resolves the policy the config files set for the slug.
func TestConfiguredNetworkReadsTheConfigFiles(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	writeSlugConfig(t, cp, "network:\n  profile: none\n  egress-allow: [b.example]\n")

	policy := readSlugPolicy(t, cp)

	if !slices.Equal(policy.EgressAllow, []string{"b.example"}) {
		t.Errorf("EgressAllow = %v; want [b.example]", policy.EgressAllow)
	}
	if !slices.Equal(policy.Profiles, []network.Profile{network.ProfileNone}) {
		t.Errorf("Profiles = %v; want [none]", policy.Profiles)
	}
}

// TestConfiguredNetworkReportsAnUnreadableConfig: a config the resolver
// rejects is an error, never an empty policy that would read as unchanged.
func TestConfiguredNetworkReportsAnUnreadableConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	writeSlugConfig(t, cp, "network: [unclosed\n")

	if _, err := ConfiguredNetwork(cp, testSlug); err == nil {
		t.Fatal("ConfiguredNetwork returned no error for an unparsable config")
	}
}

// TestApplyWritesTheLockWhenThePolicyIsUnchanged: the configured policy the
// session was analysed against is still current, so the lock is written after
// the one finding prompt, with no changed-policy question.
func TestApplyWritesTheLockWhenThePolicyIsUnchanged(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	writeSlugConfig(t, cp, "network:\n  egress-allow: [old.example]\n")
	ui, answered := interactiveUI()

	results := Apply([]Finding{staleLockFinding()}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun, AnalysedNetwork: analysedPublic(),
	})

	if results[0].Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q (%s, %s); want applied", results[0].Outcome, results[0].Note, results[0].Err)
	}
	if *answered != 1 {
		t.Errorf("prompts = %d; want only the finding prompt", *answered)
	}
	want := []string{"login.example", "old.example", "used.example"}
	if got := readSlugPolicy(t, cp).EgressAllow; !slices.Equal(got, want) {
		t.Errorf("egress-allow = %v; want %v", got, want)
	}
}

// TestApplySkipsTheLockWhenThePolicyChangedAndTheUserSkips is #1138's
// scenario: another session saved a narrower lock after this one was analysed.
// Skipping writes nothing, so the newer lock survives.
func TestApplySkipsTheLockWhenThePolicyChangedAndTheUserSkips(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	newer := "network:\n  profile: none\n  egress-allow: [b.example]\n"
	path := writeSlugConfig(t, cp, newer)
	var stalePrompt string

	results := Apply([]Finding{staleLockFinding()}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: staleAnsweringUI(skipFindingKey, &stalePrompt), Mode: options.ModeRun,
		AnalysedNetwork: analysedPublic(),
	})

	if results[0].Outcome != OutcomeSkipped {
		t.Fatalf("outcome = %q; want skipped", results[0].Outcome)
	}
	if !strings.Contains(results[0].Note, "network policy changed") {
		t.Errorf("note = %q; want it to name the changed network policy", results[0].Note)
	}
	if got := readFile(t, path); got != newer {
		t.Errorf("config.yaml = %q; want the newer lock untouched", got)
	}
	for _, host := range []string{"login.example", "used.example"} {
		if !strings.Contains(stalePrompt, host) {
			t.Errorf("changed-policy prompt = %q; want it to name the added host %s", stalePrompt, host)
		}
	}
	if strings.Contains(stalePrompt, "old.example") {
		t.Errorf("changed-policy prompt = %q; want no host the newer policy dropped", stalePrompt)
	}
}

// TestApplyMergesTheLockIntoAChangedPolicy: merging keeps the newer allow
// list and adds only the hosts this session used and its login hosts, never an
// entry of the analysed policy the newer one dropped.
func TestApplyMergesTheLockIntoAChangedPolicy(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	writeSlugConfig(t, cp, "network:\n  profile: none\n  egress-allow: [b.example]\n")
	var stalePrompt string

	results := Apply([]Finding{staleLockFinding()}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: staleAnsweringUI(mergeFindingKey, &stalePrompt), Mode: options.ModeRun,
		AnalysedNetwork: analysedPublic(),
	})

	if results[0].Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q (%s, %s); want applied", results[0].Outcome, results[0].Note, results[0].Err)
	}
	want := []string{"b.example", "login.example", "used.example"}
	if got := readSlugPolicy(t, cp).EgressAllow; !slices.Equal(got, want) {
		t.Errorf("egress-allow = %v; want %v", got, want)
	}
	if !strings.Contains(results[0].Note, "merged") {
		t.Errorf("note = %q; want it to say the lock was merged", results[0].Note)
	}
}

// TestApplyAsksAboutAChangedPolicyUnderSaveAll: Save all accepts the
// findings, not a write over a policy that changed since the analysis.
func TestApplyAsksAboutAChangedPolicyUnderSaveAll(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	newer := "network:\n  profile: none\n  egress-allow: [b.example]\n"
	path := writeSlugConfig(t, cp, newer)
	var stalePrompt string

	results := Apply([]Finding{staleLockFinding()}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: staleAnsweringUI(skipFindingKey, &stalePrompt), Mode: options.ModeRun,
		AnalysedNetwork: analysedPublic(), AcceptAll: true,
	})

	if stalePrompt == "" {
		t.Fatal("Save all wrote over a changed policy without asking")
	}
	if results[0].Outcome != OutcomeSkipped {
		t.Errorf("outcome = %q; want skipped", results[0].Outcome)
	}
	if got := readFile(t, path); got != newer {
		t.Errorf("config.yaml = %q; want the newer lock untouched", got)
	}
}

// TestApplyFailsWhenTheChangedPolicyCannotBeRead: an unreadable config cannot
// be compared, so the lock is not written against it.
func TestApplyFailsWhenTheChangedPolicyCannotBeRead(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	broken := "network: [unclosed\n"
	path := writeSlugConfig(t, cp, broken)
	ui, _ := interactiveUI()

	results := Apply([]Finding{staleLockFinding()}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun, AnalysedNetwork: analysedPublic(),
	})

	if results[0].Outcome == OutcomeApplied {
		t.Fatal("outcome = applied; want the lock refused over an unreadable config")
	}
	if got := readFile(t, path); got != broken {
		t.Errorf("config.yaml = %q; want it untouched", got)
	}
}

// TestApplyWithoutAnAnalysedPolicySkipsTheCheck: a caller that records no
// analysed policy (config harden) is not asked about a change.
func TestApplyWithoutAnAnalysedPolicySkipsTheCheck(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	writeSlugConfig(t, cp, "network:\n  profile: none\n  egress-allow: [b.example]\n")
	ui, answered := interactiveUI()

	results := Apply([]Finding{staleLockFinding()}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
	})

	if results[0].Outcome != OutcomeApplied || *answered != 1 {
		t.Errorf("outcome = %q after %d prompts; want applied after the finding prompt alone",
			results[0].Outcome, *answered)
	}
}

// TestApplyDoesNotAskAboutAChangedPolicyForAFindingWithoutANetworkWrite: a
// secret or managed-config finding does not depend on the network policy.
func TestApplyDoesNotAskAboutAChangedPolicyForAFindingWithoutANetworkWrite(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	unsetKeyEnvironment(t, "memory")
	cp := configpaths.Get()
	writeSlugConfig(t, cp, "network:\n  profile: none\n  egress-allow: [b.example]\n")
	ui, answered := interactiveUI()
	finding := perSlugWrite("memory", "4G")
	finding.Kind = KindObservation

	results := Apply([]Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun, AnalysedNetwork: analysedPublic(),
	})

	if results[0].Outcome != OutcomeApplied || *answered != 1 {
		t.Errorf("outcome = %q after %d prompts; want applied after the finding prompt alone",
			results[0].Outcome, *answered)
	}
}

// TestApplyReportsAChangedPolicyThatAlreadyAdmitsTheSession: the newer
// policy already holds every host the session needs, so there is nothing to
// merge and nothing to ask.
func TestApplyReportsAChangedPolicyThatAlreadyAdmitsTheSession(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	newer := "network:\n  profile: none\n  egress-allow: [login.example, used.example]\n"
	path := writeSlugConfig(t, cp, newer)
	var stalePrompt string

	results := Apply([]Finding{staleLockFinding()}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: staleAnsweringUI(mergeFindingKey, &stalePrompt), Mode: options.ModeRun,
		AnalysedNetwork: analysedPublic(),
	})

	if results[0].Outcome != OutcomeNotApplicable || stalePrompt != "" {
		t.Errorf("outcome = %q, prompt %q; want not applicable without a question", results[0].Outcome, stalePrompt)
	}
	if got := readFile(t, path); got != newer {
		t.Errorf("config.yaml = %q; want it untouched", got)
	}
}

// TestApplyMergeNamesTheProfileItSets: another session unlocked the policy;
// a merge locks it again, and the question says so.
func TestApplyMergeNamesTheProfileItSets(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	writeSlugConfig(t, cp, "network:\n  profile: public\n  egress-allow: [b.example]\n")
	var stalePrompt string

	results := Apply([]Finding{staleLockFinding()}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: staleAnsweringUI(mergeFindingKey, &stalePrompt), Mode: options.ModeRun,
		AnalysedNetwork: analysedPublic(),
	})

	if !strings.Contains(stalePrompt, "set network.profile to none") {
		t.Errorf("prompt = %q; want it to name the profile change", stalePrompt)
	}
	if results[0].Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q (%s); want applied", results[0].Outcome, results[0].Err)
	}
	if got := readSlugPolicy(t, cp).Profiles; !slices.Equal(got, []network.Profile{network.ProfileNone}) {
		t.Errorf("profiles = %v; want [none]", got)
	}
}

// TestApplyMergeKeepsAChangeMadeWhileTheQuestionWasOpen: the merge rebases
// onto the policy read after the answer, under the lock again.
func TestApplyMergeKeepsAChangeMadeWhileTheQuestionWasOpen(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	writeSlugConfig(t, cp, "network:\n  profile: none\n  egress-allow: [b.example]\n")
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(_ string, choices []termio.Choice, _ string) (string, error) {
		if slices.ContainsFunc(choices, func(choice termio.Choice) bool { return choice.Key == mergeFindingKey }) {
			writeSlugConfig(t, cp, "network:\n  profile: none\n  egress-allow: [b.example, c.example]\n")
			return mergeFindingKey, nil
		}
		return applyFindingKey, nil
	}

	results := Apply([]Finding{staleLockFinding()}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun, AnalysedNetwork: analysedPublic(),
	})

	if results[0].Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q (%s); want applied", results[0].Outcome, results[0].Err)
	}
	want := []string{"b.example", "c.example", "login.example", "used.example"}
	if got := readSlugPolicy(t, cp).EgressAllow; !slices.Equal(got, want) {
		t.Errorf("egress-allow = %v; want %v", got, want)
	}
}

// TestApplyDropsTheInterceptionWriteTheChangedPolicyNoLongerNeeds: the newer
// policy already intercepts, so an interception-only finding has nothing left.
func TestApplyDropsTheInterceptionWriteTheChangedPolicyNoLongerNeeds(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	writeSlugConfig(t, cp, "network:\n  profile: none\n  egress-allow: [b.example]\n  intercept-tls: \"on\"\n")
	var stalePrompt string
	finding := Finding{Kind: KindObservation, Writes: []Write{interceptionWrite()}}

	results := Apply([]Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: staleAnsweringUI(mergeFindingKey, &stalePrompt), Mode: options.ModeRun,
		AnalysedNetwork: analysedPublic(),
	})

	if results[0].Outcome != OutcomeNotApplicable || stalePrompt != "" {
		t.Errorf("outcome = %q, prompt %q; want not applicable without a question", results[0].Outcome, stalePrompt)
	}
}

// TestApplyIgnoresAChangeTheProposalDoesNotDependOn: the DNS servers play no
// part in the lock, so changing them is no reason to ask.
func TestApplyIgnoresAChangeTheProposalDoesNotDependOn(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	unsetKeyEnvironment(t, "network.dns-servers")
	cp := configpaths.Get()
	writeSlugConfig(t, cp, "network:\n  egress-allow: [old.example]\n  dns-servers: [9.9.9.9]\n")
	ui, answered := interactiveUI()

	results := Apply([]Finding{staleLockFinding()}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun, AnalysedNetwork: analysedPublic(),
	})

	if results[0].Outcome != OutcomeApplied || *answered != 1 {
		t.Errorf("outcome = %q after %d prompts; want applied after the finding prompt alone",
			results[0].Outcome, *answered)
	}
}
