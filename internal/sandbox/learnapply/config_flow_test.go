package learnapply

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// TestConfigFindingsReportsAnAgentSectionThatWidensEgress: C3/C4 write the
// shared keys, which never reach an agent's own section, so an agent section
// with a broad profile or a wildcard entry is reported for the user to narrow.
func TestConfigFindingsReportsAnAgentSectionThatWidensEgress(t *testing.T) {
	f := configFacts(t, nil)
	withNetworkEnvUnset(t)
	writeSlugConfig(t, f.Paths, "network:\n  profile: none\n  egress-allow: [api.example]\n"+
		"agents:\n  codex:\n    network:\n      profile: public\n      egress-allow: ['*']\n"+
		"  pi:\n    network:\n      egress-allow: [pi.example]\n")
	resolver, err := viperconfig.NewResolver(nil, f.Paths, testSlug)
	require.NoError(t, err)
	f.Config = resolver.Config()

	var reported []string
	for _, finding := range analyser.ConfigFindings(f) {
		if strings.HasPrefix(finding.Evidence.Summary, "agents.") {
			require.Empty(t, finding.Writes)
			reported = append(reported, finding.Evidence.Summary)
		}
	}

	require.Len(t, reported, 1, "pi's section only adds a host")
	require.Contains(t, reported[0], "agents.codex.network gives codex broad egress of its own")
	require.Contains(t, reported[0], "the profile public")
	require.Contains(t, reported[0], "the wildcard egress-allow entry *")
}

// TestConfigFindingsJudgesAnAgentSectionOnItsOwnValues: a broad agent
// profile is reported even while the shared profile is just as broad, because
// C3 narrows the shared one and the agent's would stay; a section that sets
// none and host entries is not.
func TestConfigFindingsJudgesAnAgentSectionOnItsOwnValues(t *testing.T) {
	f := configFacts(t, nil)
	withNetworkEnvUnset(t)
	writeSlugConfig(t, f.Paths, "network:\n  profile: public\n  egress-allow: ['*', api.example]\n"+
		"agents:\n  codex:\n    network:\n      profile: public\n"+
		"  pi:\n    network:\n      profile: none\n      egress-allow: [pi.example]\n")
	resolver, err := viperconfig.NewResolver(nil, f.Paths, testSlug)
	require.NoError(t, err)
	f.Config = resolver.Config()

	var reported []string
	for _, finding := range analyser.ConfigFindings(f) {
		require.NotEmpty(t, finding.Evidence.Summary)
		if strings.HasPrefix(finding.Evidence.Summary, "agents.") {
			reported = append(reported, finding.Evidence.Summary)
		}
	}

	require.Equal(t, []string{"agents.codex.network gives codex broad egress of its own: the profile public; " +
		"narrow that section to harden it"}, reported)
}

// TestConfigHardenWritesLiteralOverrideForLiteralGroupKey pins the harden flow
// over a group's literal dotted network profile: the finding targets the
// per-slug scope, the applied literal override resolves the narrowed profile,
// and a nested group key keeps a nested per-slug write.
func TestConfigHardenWritesLiteralOverrideForLiteralGroupKey(t *testing.T) {
	for _, tc := range []struct {
		name, groupConfig, wantPerSlug string
	}{
		{
			name:        "literal group key",
			groupConfig: "network.profile: public\nnetwork:\n  egress-allow: [api.example]\n",
			wantPerSlug: "network.profile: none\n",
		},
		{
			name:        "nested group key",
			groupConfig: "network:\n  profile: public\n  egress-allow: [api.example]\n",
			wantPerSlug: "network:\n  profile: none\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			groupDir, paths := withGroupLauncherConfig(t)
			withNetworkEnvUnset(t)
			testutil.WriteFile(t, groupDir, "config.yaml", tc.groupConfig)
			resolver, err := viperconfig.NewResolver(nil, paths, testSlug)
			require.NoError(t, err)
			facts := analyser.ConfigFacts{
				Paths:  paths,
				Slug:   testSlug,
				Config: resolver.Config(),
				Scopes: configpaths.ConfigScopes(paths, testSlug),
				Logger: &termiotest.Mock{},
			}
			findings := analyser.ConfigFindings(facts)
			var profileFinding analyser.Finding
			found := false
			for _, finding := range findings {
				for _, write := range finding.Writes {
					if setting := write.ConfigKey(); setting != nil && setting.Key == "network.profile" {
						profileFinding = finding
						found = true
						break
					}
				}
				if found {
					break
				}
			}
			require.True(t, found, "harden should propose narrowing network.profile")
			require.Equal(t, analyser.ScopePerSlugUser, profileFinding.Writes[0].Scope)

			ui, _ := interactiveUI()
			results := Apply([]analyser.Finding{profileFinding}, ApplyOptions{
				Paths: paths, Slug: testSlug, UI: ui, Mode: options.ModeRun,
			})
			require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
			content := readFile(t, filepath.Join(paths.UserSlugConfigDir(testSlug), "config.yaml"))
			require.Equal(t, tc.wantPerSlug, content)
			value, owned := viperconfig.SettingValue(paths, testSlug, "network.profile")
			require.True(t, owned)
			require.Equal(t, "none", value)
			resolver, err = viperconfig.NewResolver(nil, paths, testSlug)
			require.NoError(t, err)
			require.Equal(t, []network.Profile{network.ProfileNone}, resolver.Config().Network.Effective().Profiles)
		})
	}
}
