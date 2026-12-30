package analyser

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

func secretHostFinding(provider string, hosts ...string) Finding {
	//exhaustruct:ignore // the gate reads the writes alone
	return Finding{Writes: []Write{
		{Scope: ScopePerSlugUser, Text: "note", Action: nil},
		//exhaustruct:ignore // the gate reads the provider and the hosts
		{Scope: ScopePerSlugUser, Action: &SecretWrite{EnvVar: "X_API_KEY", Provider: provider, Hosts: hosts}},
	}}
}

func untrustedHostsOf(finding Finding) []string {
	for _, write := range finding.Writes {
		if secret := write.Secret(); secret != nil {
			return secret.UntrustedHosts
		}
	}
	return nil
}

func TestSecretHostGateRecordsOnlyHostsTheAgentDidNotChoose(t *testing.T) {
	home := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(home, ".codex"), 0o700))
	testutil.WriteFile(t, home, ".codex/config.toml", "[model_providers.corp]\n"+
		"base_url = \"https://Gateway.Example/v1\"\nname = \"Corp\"\n"+
		"[model_providers.new]\nbase_url = \"https://new.example/v1\"\n")
	baseline := strictBaseline(t,
		`{"model_providers":{"corp":{"base_url":"https://Gateway.Example/v1"}}}`)
	for name, test := range map[string]struct {
		strict    bool
		baseline  transfer.EffectFingerprint
		finding   Finding
		untrusted []string
	}{
		"catalogue host":               {true, baseline, secretHostFinding("openai", "API.openai.com"), nil},
		"catalogue host of another id": {true, baseline, secretHostFinding("open-ai", "api.openai.com"), []string{"api.openai.com"}},
		"provisioned endpoint":         {true, baseline, secretHostFinding("corp", "gateway.example"), nil},
		"endpoint of the session":      {true, baseline, secretHostFinding("new", "new.example"), []string{"new.example"}},
		"one foreign host of two": {
			true, baseline, secretHostFinding("corp", "gateway.example", "new.example"), []string{"new.example"},
		},
		"no baseline": {true, nil, secretHostFinding("corp", "gateway.example"), []string{"gateway.example"}},
		"reviewed server of another agent": {
			true, baseline, secretHostFinding("", "mcp.context7.com"), []string{"mcp.context7.com"},
		},
		"strict switch": {false, baseline, secretHostFinding("new", "new.example"), nil},
		"removal": {true, baseline, Finding{Writes: []Write{{
			Scope: ScopePerSlugUser, Text: "drop",
			//exhaustruct:ignore // a removal binds no host
			Action: &SecretWrite{EnvVar: "X_API_KEY", Hosts: []string{"new.example"}, Remove: true},
		}}}, nil}, //exhaustruct:ignore // the gate reads the writes alone
	} {
		t.Run(name, func(t *testing.T) {
			gate := SecretHostGate{
				StrictTransfer: test.strict, Agent: "codex", Home: home, Baseline: test.baseline,
			}

			admitted := gate.Admit([]Finding{test.finding})

			require.Len(t, admitted, 1, "the finding stays proposed for the applier to ask")
			require.Equal(t, test.untrusted, untrustedHostsOf(admitted[0]))
		})
	}
}

func TestSecretHostGateAdmitsReviewedMCPServersForOpencode2(t *testing.T) {
	gate := SecretHostGate{StrictTransfer: true, Agent: "opencode2", Home: t.TempDir()}

	admitted := gate.Admit([]Finding{
		secretHostFinding("", "mcp.context7.com"),
		secretHostFinding("", "api.githubcopilot.com"),
	})

	require.Len(t, admitted, 2)
	require.Empty(t, untrustedHostsOf(admitted[0]))
	require.Empty(t, untrustedHostsOf(admitted[1]))
}

func TestSecretHostGateAdmitsTheUnchangedClaudeEndpoint(t *testing.T) {
	const settings = `{"env":{"ANTHROPIC_BASE_URL":"https://gateway.example"}}`
	home := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(home, ".claude"), 0o700))
	testutil.WriteFile(t, home, ".claude/settings.json", settings)
	gate := SecretHostGate{
		StrictTransfer: true, Agent: "claude-code", Home: home, Baseline: strictBaseline(t, settings),
	}

	admitted := gate.Admit([]Finding{secretHostFinding("anthropic", "gateway.example")})

	require.Empty(t, untrustedHostsOf(admitted[0]))
}

func TestSecretHostGateChecksEverySecretOfAFinding(t *testing.T) {
	finding := secretHostFinding("openai", "api.openai.com")
	finding.Writes = append(finding.Writes, secretHostFinding("corp", "new.example").Writes...)
	//exhaustruct:ignore // a strict gate without a home
	gate := SecretHostGate{StrictTransfer: true, Agent: "codex"}

	admitted := gate.Admit([]Finding{finding})

	require.Len(t, admitted, 1)
	require.Empty(t, finding.Writes[1].Secret().UntrustedHosts)
	require.Equal(t, []string{"new.example"}, finding.Writes[3].Secret().UntrustedHosts)
}
