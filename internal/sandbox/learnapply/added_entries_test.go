package learnapply

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// analysedLockFinding is the egress lock a session analysed under a public
// policy that allowed old.example proposes: it used used.example and keeps
// its agent's login host login.example.
func analysedLockFinding() analyser.Finding {
	return analyser.Finding{
		Kind: analyser.KindObservation,
		Evidence: analyser.Evidence{
			Summary:      "lock egress to the destinations this session used",
			Destinations: []string{"used.example"},
			Count:        1,
			Succeeded:    true,
			Channel:      analyser.EvidenceChannelProxy,
		},
		Writes: []analyser.Write{
			{
				Scope:  analyser.ScopePerSlugUser,
				Text:   "The profile becomes none.",
				Action: &analyser.ConfigKeyWrite{Key: "network.profile", Value: "none"},
			},
			{
				Scope: analyser.ScopePerSlugUser,
				Action: &analyser.ConfigKeyWrite{
					Key:        analyser.EgressAllowKey,
					Value:      []string{"login.example", "old.example", "used.example"},
					LoginHosts: []string{"login.example"},
					AddEntries: []string{"login.example", "used.example"},
				},
			},
		},
	}
}

// withNetworkEnvUnset keeps the developer's or CI's network environment out of
// the configured policy the applier reads.
func withNetworkEnvUnset(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"network.profile", analyser.EgressAllowKey, "network.egress-deny", "network.intercept-tls", "network.disable-strict",
	} {
		unsetKeyEnvironment(t, key)
	}
}

// writeSlugConfig replaces the per-slug config file, as another session's
// saved policy would.
func writeSlugConfig(t *testing.T, cp configpaths.ConfigPaths, content string) string {
	t.Helper()
	dir := cp.UserSlugConfigDir(testSlug)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	path := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func applyAnalysedLock(t *testing.T, cp configpaths.ConfigPaths) ApplyResult {
	t.Helper()
	ui, _ := interactiveUI()
	results := Apply([]analyser.Finding{analysedLockFinding()}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
	})
	require.Len(t, results, 1)
	return results[0]
}

func slugPolicy(t *testing.T, cp configpaths.ConfigPaths) network.Policy {
	t.Helper()
	return agentPolicy(t, cp, "")
}

// agentPolicy is the policy agentName's sandbox runs under.
func agentPolicy(t *testing.T, cp configpaths.ConfigPaths, agentName string) network.Policy {
	t.Helper()
	config, err := configuredConfig(cp, testSlug)
	require.NoError(t, err)
	return config.NetworkFor(agentName).Effective()
}

// TestConfiguredConfigReadsTheConfigFiles pins the reader the additive write
// adds to.
func TestConfiguredConfigReadsTheConfigFiles(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	writeSlugConfig(t, cp, "network:\n  profile: none\n  egress-allow: [b.example]\n")

	policy := slugPolicy(t, cp)

	require.Equal(t, []string{"b.example"}, policy.EgressAllow)
	require.Equal(t, []network.Profile{network.ProfileNone}, policy.Profiles)
}

// TestApplyAddsTheLockToThePolicyItWasAnalysedAgainst: unchanged since the
// analysis, the lock writes the configured list plus the session's hosts.
func TestApplyAddsTheLockToThePolicyItWasAnalysedAgainst(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	writeSlugConfig(t, cp, "network:\n  egress-allow: [old.example]\n")

	result := applyAnalysedLock(t, cp)

	require.Equal(t, OutcomeApplied, result.Outcome, result.Err)
	require.Empty(t, result.Note)
	policy := slugPolicy(t, cp)
	require.Equal(t, []string{"login.example", "old.example", "used.example"}, policy.EgressAllow)
	require.Equal(t, []network.Profile{network.ProfileNone}, policy.Profiles)
}

// TestApplyKeepsANewerLockAndAddsOnlyTheSessionsHosts is #1138's scenario:
// another session saved a narrower lock after this one was analysed. The lock
// keeps the newer entries, never re-adds old.example the newer lock dropped,
// and leaves out the login host the newer lock does not admit, naming it.
func TestApplyKeepsANewerLockAndAddsOnlyTheSessionsHosts(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	writeSlugConfig(t, cp, "network:\n  profile: none\n  egress-allow: [b.example]\n")

	result := applyAnalysedLock(t, cp)

	require.Equal(t, OutcomeApplied, result.Outcome, result.Err)
	require.Equal(t, []string{"b.example", "used.example"}, slugPolicy(t, cp).EgressAllow)
	require.Contains(t, result.Note, "login.example")
}

// TestApplyKeepsALoginHostANewerLockAllows: under a newer none lock, a login
// host one of its allow entries covers is still added and kept for the login.
func TestApplyKeepsALoginHostANewerLockAllows(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	writeSlugConfig(t, cp, "network:\n  profile: none\n  egress-allow: [.example]\n")

	result := applyAnalysedLock(t, cp)

	require.Equal(t, OutcomeApplied, result.Outcome, result.Err)
	require.Empty(t, result.Note)
	require.Equal(t, []string{".example", "login.example", "used.example"}, slugPolicy(t, cp).EgressAllow)
}

// TestApplyLeavesOutALoginHostADenyEntryCovers: deny rules apply first, so
// allowing the host would change nothing.
func TestApplyLeavesOutALoginHostADenyEntryCovers(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	writeSlugConfig(t, cp, "network:\n  egress-deny: [.example]\n")

	result := applyAnalysedLock(t, cp)

	require.Equal(t, OutcomeApplied, result.Outcome, result.Err)
	require.False(t, slices.Contains(slugPolicy(t, cp).EgressAllow, "login.example"))
	require.Contains(t, result.Note, "login.example")
}

// TestApplyFailsTheLockOverAnUnreadablePolicy: a list that cannot be read
// cannot be added to, so nothing is written.
// The inherited generic user config is unreadable while the per-slug target
// stays editable, so only the policy read can stop the write.
func TestApplyFailsTheLockOverAnUnreadablePolicy(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	require.NoError(t, os.MkdirAll(cp.UserConfigDir(), 0o700))
	require.NoError(
		t,
		os.WriteFile(filepath.Join(cp.UserConfigDir(), "config.yaml"), []byte("network: [unclosed\n"), 0o600),
	)
	target := "network:\n  egress-allow: [old.example]\n"
	path := writeSlugConfig(t, cp, target)

	result := applyAnalysedLock(t, cp)

	require.Equal(t, OutcomeFailed, result.Outcome, "a retry of a replayed session can apply it")
	require.Contains(t, result.Note, "the network policy cannot be read to add to it: "+cp.UserConfigDir())
	require.Contains(t, result.Err, "invalid YAML")
	require.Equal(t, target, readFile(t, path), "nothing is written")
}

// TestApplyPromptShowsTheListThatIsWritten: the review shows the list resolved
// against the configured policy, not the analysed one, and why a login host is
// left out. The lock dialog carries no write text: its entries replace those
// statements.
func TestApplyPromptShowsTheListThatIsWritten(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	writeSlugConfig(t, cp, "network:\n  profile: none\n  egress-allow: [b.example]\n")
	ui, _ := interactiveUI()
	var prompt string
	ui.SelectFn = func(question string, _ []termio.Choice, _ string) (string, error) {
		prompt = question
		return applyFindingKey, nil
	}

	Apply(
		[]analyser.Finding{analysedLockFinding()},
		ApplyOptions{Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun},
	)

	require.Contains(t, prompt, "= b.example (already allowed)")
	require.Contains(t, prompt, "  1. used.example")
	require.NotContains(t, prompt, "old.example")
	require.NotContains(t, prompt, "+ login.example")
	require.Contains(t, prompt, "does not admit the agent's login host login.example, so it is not added")
	require.True(t, strings.HasPrefix(prompt, "Lock egress to the destinations this session used"), prompt)
	require.NotContains(t, prompt, "The profile becomes none.")
}

// TestApplyPromptKeepsAnAdmittedLoginHost: a login host the configured policy
// still admits is shown and written as kept for the login.
func TestApplyPromptKeepsAnAdmittedLoginHost(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	writeSlugConfig(t, cp, "network:\n  egress-allow: [old.example]\n")
	ui, _ := interactiveUI()
	var prompt string
	ui.SelectFn = func(question string, _ []termio.Choice, _ string) (string, error) {
		prompt = question
		return applyFindingKey, nil
	}

	results := Apply(
		[]analyser.Finding{analysedLockFinding()},
		ApplyOptions{Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun},
	)

	require.Equal(t, OutcomeApplied, results[0].Outcome, results[0].Err)
	require.Contains(t, prompt, "  2. login.example (kept for the agent's login)")
	require.NotContains(t, prompt, "= login.example")
}

// TestFindingAsPlannedReplacesEachAdditiveWriteWithItsOwnPlan: every
// additive write is shown as its own plan resolved it.
func TestFindingAsPlannedReplacesEachAdditiveWriteWithItsOwnPlan(t *testing.T) {
	first := analyser.Write{
		Scope:  analyser.ScopePerSlugUser,
		Action: &analyser.ConfigKeyWrite{Key: "first.list", AddEntries: []string{"a.example"}},
	}
	second := analyser.Write{
		Scope:  analyser.ScopePerSlugUser,
		Action: &analyser.ConfigKeyWrite{Key: "second.list", AddEntries: []string{"b.example"}},
	}
	finding := analyser.Finding{Writes: []analyser.Write{first, second}}
	resolvedFirst := withSettingValue(first, []string{"a.example", "kept.example"})
	resolvedSecond := withSettingValue(second, []string{"b.example"})

	shown := findingAsPlanned(finding, []plannedWrite{
		{write: resolvedFirst, dir: "", secretValue: "", note: ""},
		{write: resolvedSecond, dir: "", secretValue: "", note: "second note"},
	})

	require.Equal(t, []string{"a.example", "kept.example"}, shown.Writes[0].ConfigKey().Value)
	require.Empty(t, shown.Writes[0].Text)
	require.Equal(t, []string{"b.example"}, shown.Writes[1].ConfigKey().Value)
	require.Equal(t, "second note", shown.Writes[1].Text)
	require.Nil(t, finding.Writes[0].ConfigKey().Value, "the finding itself is left as analysed")
}

// TestFindingAsPlannedShowsOnlyAdditiveWritesAsPlanned: a non-additive plan
// (a secret's, keyed by no config key) never replaces a text-only step, and an
// additive plan replaces only the write of its own scope.
func TestFindingAsPlannedShowsOnlyAdditiveWritesAsPlanned(t *testing.T) {
	reference := analyser.Write{Scope: analyser.ScopePerSlugUser, Text: "reference step"}
	perSlug := analyser.Write{
		Scope:  analyser.ScopePerSlugUser,
		Action: &analyser.ConfigKeyWrite{Key: analyser.EgressAllowKey, AddEntries: []string{"a.example"}},
	}
	project := analyser.Write{
		Scope:  analyser.ScopeProject,
		Action: &analyser.ConfigKeyWrite{Key: analyser.EgressAllowKey, Remove: true},
	}
	finding := analyser.Finding{Writes: []analyser.Write{reference, perSlug, project}}
	resolved := withSettingValue(perSlug, []string{"a.example"})

	shown := findingAsPlanned(finding, []plannedWrite{
		{
			write:       analyser.Write{Scope: analyser.ScopePerSlugUser, Action: &analyser.SecretWrite{}},
			dir:         "",
			secretValue: "",
			note:        "",
		},
		{write: resolved, dir: "", secretValue: "", note: ""},
	})

	require.Equal(t, reference, shown.Writes[0])
	require.Equal(t, []string{"a.example"}, shown.Writes[1].ConfigKey().Value)
	require.Equal(t, project, shown.Writes[2])
}

func TestNotAdmittedNoteAgreesInNumber(t *testing.T) {
	require.Equal(t, "The configured network policy does not admit the agent's login host a.example, "+
		"so it is not added; a sign-in renewal through it stays blocked.", notAdmittedNote([]string{"a.example"}))
	require.Equal(t, "The configured network policy does not admit the agent's login hosts a.example, b.example, "+
		"so they are not added; a sign-in renewal through them stays blocked.",
		notAdmittedNote([]string{"a.example", "b.example"}))
}

// codexLockFinding is analysedLockFinding as the lock codex's session proposes:
// written to codex's own agents.codex.network settings.
func codexLockFinding() analyser.Finding {
	finding := analysedLockFinding()
	finding.Writes[0].ConfigKey().Key = "agents.codex.network.profile"
	finding.Writes[1].ConfigKey().Key = "agents.codex.network.egress-allow"
	return finding
}

func applyCodexLock(t *testing.T, cp configpaths.ConfigPaths) ApplyResult {
	t.Helper()
	ui, _ := interactiveUI()
	results := Apply([]analyser.Finding{codexLockFinding()}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
	})
	require.Len(t, results, 1)
	return results[0]
}

// TestApplyLocksOnlyTheSessionsAgent is #1135: codex's lock applies to codex's
// sandbox, and the repository's other agents keep the shared policy.
func TestApplyLocksOnlyTheSessionsAgent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	writeSlugConfig(t, cp, "network:\n  egress-allow: [old.example]\n")

	result := applyCodexLock(t, cp)

	require.Equal(t, OutcomeApplied, result.Outcome, result.Err)
	codex := agentPolicy(t, cp, "codex")
	require.Equal(t, []network.Profile{network.ProfileNone}, codex.Profiles)
	require.ElementsMatch(t, []string{"old.example", "login.example", "used.example"}, codex.EgressAllow)
	pi := agentPolicy(t, cp, "pi")
	require.NotContains(t, pi.Profiles, network.ProfileNone, "another agent keeps the shared policy")
	require.Equal(t, []string{"old.example"}, pi.EgressAllow)
}

// TestApplyAddsToTheAgentsOwnList: a newer codex lock is kept, and an entry
// the shared list already names is not repeated in codex's own list.
func TestApplyAddsToTheAgentsOwnList(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	path := writeSlugConfig(t, cp, "network:\n  egress-allow: [used.example]\n"+
		"agents:\n  codex:\n    network:\n      profile: none\n      egress-allow: [b.example]\n")

	result := applyCodexLock(t, cp)

	require.Equal(t, OutcomeApplied, result.Outcome, result.Err)
	codexList, err := viperconfig.LayerAgentEgressAllow(cp.UserSlugConfigDir(testSlug), "codex")
	require.NoError(t, err)
	require.Equal(t, []string{"b.example"}, codexList, readFile(t, path))
	require.Contains(t, result.Note, "login.example", "codex's newer lock does not admit the login host")
}

// TestApplyCarriesForwardOnlyThePerSlugAgentList: an agent's list adds up
// across layers, so the generic user config's entries stay there, where
// removing one still takes effect.
func TestApplyCarriesForwardOnlyThePerSlugAgentList(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	require.NoError(t, os.MkdirAll(cp.UserConfigDir(), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(cp.UserConfigDir(), "config.yaml"),
		[]byte("agents:\n  codex:\n    network:\n      egress-allow: [generic.example, used.example]\n"), 0o600))

	result := applyCodexLock(t, cp)

	require.Equal(t, OutcomeApplied, result.Outcome, result.Err)
	codexList, err := viperconfig.LayerAgentEgressAllow(cp.UserSlugConfigDir(testSlug), "codex")
	require.NoError(t, err)
	require.Equal(t, []string{"login.example"}, codexList,
		"neither the generic entry nor a host it already allows is copied")
}

// TestApplyAddsTheHostsAfterOneTheAgentAlreadyAllows: a host the shared list
// already names is skipped, and the hosts after it are still added.
func TestApplyAddsTheHostsAfterOneTheAgentAlreadyAllows(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	writeSlugConfig(t, cp, "network:\n  egress-allow: [login.example]\n")

	result := applyCodexLock(t, cp)

	require.Equal(t, OutcomeApplied, result.Outcome, result.Err)
	codexList, err := viperconfig.LayerAgentEgressAllow(cp.UserSlugConfigDir(testSlug), "codex")
	require.NoError(t, err)
	require.Equal(t, []string{"used.example"}, codexList)
}

// TestApplyPromptShowsTheEntriesAnAgentInherits: codex's own list does not
// carry the shared entries, but the prompt names them as still allowed, and
// the written list holds only codex's own. The generic config's codex list
// repeats the shared entry, which the prompt still names once.
func TestApplyPromptShowsTheEntriesAnAgentInherits(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	writeSlugConfig(t, cp, "network:\n  egress-allow: ['*']\n")
	require.NoError(t, os.MkdirAll(cp.UserConfigDir(), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(cp.UserConfigDir(), "config.yaml"),
		[]byte("agents:\n  codex:\n    network:\n      egress-allow: ['*']\n"), 0o600))
	ui, _ := interactiveUI()
	var prompt string
	ui.SelectFn = func(question string, _ []termio.Choice, _ string) (string, error) {
		prompt = question
		return applyFindingKey, nil
	}

	results := Apply(
		[]analyser.Finding{codexLockFinding()},
		ApplyOptions{Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun},
	)

	require.Equal(t, 1, strings.Count(prompt, "= * (already allowed)"), "an entry two layers allow is named once")
	require.Equal(t, OutcomeApplied, results[0].Outcome, results[0].Err)
	codexList, err := viperconfig.LayerAgentEgressAllow(cp.UserSlugConfigDir(testSlug), "codex")
	require.NoError(t, err)
	require.Equal(t, []string{"login.example", "used.example"}, codexList)
}

// withSettingValue returns write with a copy of its config-key action set to
// value, as the planner resolves one, leaving write's own action untouched.
func withSettingValue(write analyser.Write, value any) analyser.Write {
	setting := *write.ConfigKey()
	setting.Value = value
	write.Action = &setting
	return write
}
