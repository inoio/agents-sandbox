package learnapply

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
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
