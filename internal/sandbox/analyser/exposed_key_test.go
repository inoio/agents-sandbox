package analyser

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/modelsdev"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

// exposedCodexKey is a read-back report of a plain-text key in codex's auth.json.
var exposedCodexKey = readback.ExposedKey{
	Source:           ".codex/auth.json",
	Provider:         "openai",
	EnvVar:           "OPENAI_API_KEY",
	Hosts:            []string{"api.openai.com"},
	Value:            "sk-proj-real",
	ProvisionedStore: `{"auth_mode":"apikey","OPENAI_API_KEY":%q}` + "\n",
}

// provisionedCodexStore is the auth.json the proposal provisions: the secret's
// explicit placeholder in place of the key.
const provisionedCodexStore = `{"auth_mode":"apikey","OPENAI_API_KEY":"${OPENAI_API_KEY}"}` + "\n"

func exposedKeyFindingFor(t *testing.T, key readback.ExposedKey) Finding {
	t.Helper()
	//exhaustruct:ignore // only the exposed key matters
	findings := ObservationFindings(SessionFacts{
		ReadBack: readback.ReadBack{Exposed: []readback.ExposedKey{key}},
		Current:  narrowNone(),
	})
	require.Len(t, findings, 1)
	return findings[0]
}

func TestObservationFindingsMoveAnExposedCodexKeyIntoASecretAndAProvisionedStore(t *testing.T) {
	t.Parallel()

	finding := exposedKeyFindingFor(t, exposedCodexKey)

	require.Equal(t, "An API key is stored in plain text in ~/.codex/auth.json on the home volume.",
		finding.Evidence.Summary)
	require.Equal(t, []string{"api.openai.com"}, finding.Evidence.Destinations)
	require.NotEmpty(t, finding.EvidenceHash)
	require.Len(t, finding.Writes, 2)
	secret := finding.Writes[0]
	require.Equal(t, ScopePerSlugUser, secret.Scope)
	//exhaustruct:ignore // the value is resolved at apply time
	require.Equal(t, &SecretWrite{
		EnvVar: "OPENAI_API_KEY", Provider: "openai", Hosts: []string{"api.openai.com"},
		HeaderFields: modelsdev.KeyHeaders(),
	}, secret.Secret())
	require.Contains(t, secret.Text, "a new one is sent only in authentication headers",
		"a reused declaration keeps its own header scope")
	require.Empty(t, finding.Evidence.HeaderFields, "evidence names observed headers, and a stored decline stays valid")
	store := finding.Writes[1]
	require.Equal(t, &HomeFileWrite{
		Target:  ".codex/auth.json",
		Name:    "codex-auth.json",
		Content: []byte(provisionedCodexStore),
	}, store.HomeFile())
	for _, write := range finding.Writes {
		require.NotContains(t, write.Text, "sk-proj-real", "the key never reaches the proposal text")
	}
	require.NotContains(t, string(store.HomeFile().Content), "sk-proj-real")
}

// TestObservationFindingsSkipAnExposedKeyForAConflictedName: a name two static
// sources claim with a different value, host, or header scope is ambiguous and is
// refused rather than migrated — including an exposed login store that holds a
// plain-text key for the same name. The exposed-key finding would otherwise emit
// both a secret write and its store-provisioning write for the refused name,
// contradicting the guarantee that a conflicted name is neither proposed nor
// substituted anywhere. The conflict's own report finding is still emitted.
func TestObservationFindingsSkipAnExposedKeyForAConflictedName(t *testing.T) {
	t.Parallel()

	findings := ObservationFindings(SessionFacts{
		Current: narrowNone(),
		ReadBack: readback.ReadBack{
			Exposed: []readback.ExposedKey{exposedCodexKey},
			Static: []readback.Credential{
				staticCredential("sk-one", "api.openai.com"),
				staticCredential("sk-two", "api.openai.com"),
			},
		},
	})

	require.Len(t, findings, 1, "only the conflict's report finding is emitted")
	require.Empty(t, findings[0].Writes, "the conflicted name proposes no write")
	require.Contains(t, findings[0].Evidence.Summary, exposedCodexKey.EnvVar)
	require.Contains(t, findings[0].Evidence.Summary, "it is not migrated")
}

// A plain-text login key and a static credential propose the same env secret,
// so a pair that disagrees on the value or the host set is ambiguous and the name
// is refused. The login key carries no header-field hint, so the static
// credential's header hint alone never makes the pair disagree.
func TestObservationFindingsRefuseAnExposedKeyThatDisagreesWithAStaticCredential(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		static       readback.Credential
		wantConflict bool
	}{
		"different value":      {staticCredential("sk-other", "api.openai.com"), true},
		"different hosts":      {staticCredential(exposedCodexKey.Value, "proxy.example"), true},
		"same value and hosts": {staticCredential(exposedCodexKey.Value, "api.openai.com"), false},
		"empty static value":   {staticCredential("", "proxy.example"), false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			findings := ObservationFindings(SessionFacts{
				Current: narrowNone(),
				ReadBack: readback.ReadBack{
					Static:  []readback.Credential{tc.static},
					Exposed: []readback.ExposedKey{exposedCodexKey},
				},
			})

			if tc.wantConflict {
				require.Len(t, findings, 1, "only the conflict's report finding is emitted")
				require.Empty(t, findings[0].Writes, "the conflicted name proposes no write")
				require.Contains(t, findings[0].Evidence.Summary, "it is not migrated")
				return
			}
			require.NotEmpty(t, findings)
			require.NotEmpty(t, findings[len(findings)-1].Writes, "an agreeing login key is still moved")
			require.NotNil(t, findings[len(findings)-1].Writes[0].Secret())
		})
	}
}

// Two login stores holding different keys for one env-var name are as ambiguous
// as two static credentials; with no static source to report it, the conflict is
// reported once by the exposed-key findings.
func TestObservationFindingsRefuseTwoExposedKeysThatDisagree(t *testing.T) {
	t.Parallel()

	other := exposedCodexKey
	other.Source = ".config/other/auth.json"
	other.Value = "sk-proj-other"

	findings := ObservationFindings(SessionFacts{
		Current:  narrowNone(),
		ReadBack: readback.ReadBack{Exposed: []readback.ExposedKey{exposedCodexKey, other}},
	})

	require.Len(t, findings, 1, "one report per conflicted name")
	require.Empty(t, findings[0].Writes)
	require.Contains(t, findings[0].Evidence.Summary, exposedCodexKey.EnvVar)
}

// TestObservationFindingsKeepAnExposedKeyForAnUnconflictedName: the skip is
// scoped to the conflicted name alone, so an exposed key whose env-var name no
// static conflict claims still produces its secret and store writes even while a
// different name is conflicted.
func TestObservationFindingsKeepAnExposedKeyForAnUnconflictedName(t *testing.T) {
	t.Parallel()

	conflictedFirst := staticCredential("sk-one", "api.anthropic.com")
	conflictedFirst.EnvVar = "ANTHROPIC_API_KEY"
	conflictedSecond := staticCredential("sk-two", "api.anthropic.com")
	conflictedSecond.EnvVar = "ANTHROPIC_API_KEY"

	findings := ObservationFindings(SessionFacts{
		Current: narrowNone(),
		ReadBack: readback.ReadBack{
			Exposed: []readback.ExposedKey{exposedCodexKey},
			Static:  []readback.Credential{conflictedFirst, conflictedSecond},
		},
	})

	require.Len(t, findings, 2, "the conflict report and the unconflicted exposed key")
	require.Empty(t, findings[0].Writes, "the conflicted name proposes no write")
	require.Len(t, findings[1].Writes, 2, "an unconflicted exposed key keeps its secret and store writes")
	require.Equal(t, "OPENAI_API_KEY", findings[1].Writes[0].Secret().EnvVar)
}

func TestProvisionedStoreName(t *testing.T) {
	t.Parallel()
	for source, name := range map[string]string{
		".codex/auth.json":      "codex-auth.json",
		"./.codex//auth.json":   "codex-auth.json",
		".config/tool/key.json": "config-tool-key.json",
	} {
		require.Equal(t, name, provisionedStoreName(source), source)
	}
}
