package analyser

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/channel"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// narrowNone is a current policy that is already as narrow as a proposal can
// get: the terminal `none` profile with no extra allow entries. Tests use it to
// silence the network diff and exercise the secret findings alone.
func narrowNone() network.Policy {
	return network.Policy{Profiles: []network.Profile{network.ProfileNone}}
}

// egressAllowWrite returns the network.egress-allow write of a finding, failing
// when the finding proposes none.
func egressAllowWrite(t *testing.T, finding Finding) Write {
	t.Helper()
	for _, write := range finding.Writes {
		if SharedNetworkKey(keyOf(write)) == "network.egress-allow" {
			return write
		}
	}
	t.Fatalf("finding proposes no network.egress-allow write: %+v", finding)
	return Write{}
}

func TestObservationLeavesTheSecretsOfAConfigUnitToTheStrictWriteBack(t *testing.T) {
	credential := readback.Credential{
		Kind: readback.CredentialStatic, Source: ".config/opencode/opencode.jsonc", Provider: "anthropic",
		EnvVar: "ANTHROPIC_API_KEY", Value: "sk-config", Hosts: []string{"api.anthropic.com"},
	}
	facts := SessionFacts{
		Agent: "opencode2", StrictTransfer: true,
		ReadBack: readback.ReadBack{Static: []readback.Credential{credential}},
		// The session added the provider, so its setting is the write-back's.
		Home: t.TempDir(), Baseline: transfer.EffectFingerprint{},
	}
	require.Empty(t, ObservationFindings(facts))
	facts.StrictTransfer = false
	require.Len(t, ObservationFindings(facts), 1)

	// The config's claim still refuses a name another source holds differently.
	other := credential
	other.Source, other.Value = ".config/opencode/.env", "sk-dotenv"
	facts.StrictTransfer = true
	facts.ReadBack.Static = append(facts.ReadBack.Static, other)
	findings := ObservationFindings(facts)
	require.Len(t, findings, 1)
	require.Empty(t, findings[0].Writes)
}

func TestObservationSecretNamesEnvKeyWhenTheConfigIsNotSaved(t *testing.T) {
	const hint = `env_key = "CORP_API_KEY"`
	credential := readback.Credential{
		Kind: readback.CredentialStatic, Source: ".codex/config.toml", Provider: "corp",
		EnvVar: "CORP_API_KEY", Value: "v", Hosts: []string{"api.example"},
		Path: []string{"model_providers", "corp", "experimental_bearer_token"},
	}
	for name, test := range map[string]struct {
		agent  string
		strict bool
		source string
		says   bool
	}{
		"strict codex":          {agent: "codex", strict: true, source: ".codex/config.toml", says: true},
		"switch off":            {agent: "codex", source: ".codex/config.toml"},
		"another file":          {agent: "codex", strict: true, source: ".codex/other.json"},
		"with a write-back":     {agent: "opencode2", strict: true, source: ".config/opencode/.env"},
		"an agent with no rows": {agent: "pi", strict: true, source: ".codex/config.toml"},
		"native indirection without a reviewed policy": {
			agent: "kimi-code", strict: true, source: ".kimi-code/config.toml",
		},
	} {
		credential.Source = test.source
		findings := ObservationFindings(SessionFacts{
			Agent: test.agent, StrictTransfer: test.strict,
			ReadBack: readback.ReadBack{Static: []readback.Credential{credential}},
		})

		require.Len(t, findings, 1, name)
		require.Equal(t, test.says, strings.Contains(findings[0].Writes[0].Text, hint), name)
		require.Contains(t, findings[0].Writes[0].Text, "The per-slug user config scopes this secret", name)
		require.Equal(t, test.says, strings.Contains(findings[0].Writes[0].Text, "Your launcher config"), name)
	}

	// Only the name the unsaved file holds is named by hand.
	credential.Source = ".codex/config.toml"
	other := credential
	other.Source, other.EnvVar = ".codex/other.json", "OTHER_API_KEY"
	findings := ObservationFindings(SessionFacts{
		Agent: "codex", StrictTransfer: true,
		ReadBack: readback.ReadBack{Static: []readback.Credential{credential, other}},
	})
	require.Len(t, findings, 2)
	require.NotContains(t, findings[1].Writes[0].Text, "env_key")
}

func TestObservationKeepsCodexSecretWhenAChangedProviderRefusesWriteBack(t *testing.T) {
	const (
		configPath     = ".codex/config.toml"
		envVar         = "CORP_API_KEY"
		token          = "codex-session-token-value"
		baselineConfig = `model_provider = "corp"
[model_providers.corp]
base_url = "https://api.example/v1"
`
	)
	candidateConfig := baselineConfig + `experimental_bearer_token = "` + token + `"
`
	policy, ok := transfer.WriteBackPolicyFor("codex")
	if !ok {
		t.Fatal("codex has no strict write-back policy")
	}
	baselineEffect, refusal := transfer.UnitEffect(policy, []transfer.UnitFile{{
		Path: configPath, Content: []byte(baselineConfig),
	}})
	if refusal != nil {
		t.Fatal("the Codex baseline was refused")
	}
	baseline, err := transfer.FingerprintEffect(policy, baselineEffect)
	require.NoError(t, err)

	home := t.TempDir()
	writeManagedConfig(t, home, configPath, candidateConfig)
	files, refusal := transfer.ReadUnit(home, policy)
	if refusal != nil {
		t.Fatal("the session config was refused before write-back comparison")
	}
	writeBack := transfer.WriteBack(transfer.WriteBackRequest{Policy: policy, Baseline: baseline, Files: files})
	if len(writeBack.Refusals) == 0 {
		t.Fatal("the changed fixed provider did not refuse write-back")
	}

	findings := ObservationFindings(SessionFacts{
		Agent: "codex", StrictTransfer: true, Home: home, Baseline: baseline,
		ReadBack: readback.ReadBack{Static: []readback.Credential{{
			Kind: readback.CredentialStatic, Source: configPath, Provider: "corp", EnvVar: envVar,
			Value: token, Hosts: []string{"api.example"}, Path: []string{
				"model_providers", "corp", "experimental_bearer_token",
			},
		}}},
	})
	if len(findings) != 1 {
		t.Fatalf("got %d findings, want the independent secret proposal", len(findings))
	}
	if len(findings[0].Writes) != 1 {
		t.Fatalf("got %d writes, want one secret write", len(findings[0].Writes))
	}
	secret := findings[0].Writes[0].Secret()
	if secret == nil || secret.EnvVar != envVar {
		t.Fatal("the finding does not propose the Codex provider secret")
	}
	if !strings.Contains(findings[0].Writes[0].Text, `env_key = "CORP_API_KEY"`) {
		t.Error("the secret proposal lacks the Codex env_key hint")
	}
	if strings.Contains(findings[0].Writes[0].Text, token) || strings.Contains(findings[0].Evidence.Summary, token) {
		t.Error("the secret proposal exposed the token value")
	}
}

func TestObservationKeepsUnchangedSecretWhenAnotherSettingRefusesWriteBack(t *testing.T) {
	const (
		configPath = ".config/opencode/opencode.jsonc"
		envVar     = "ANTHROPIC_API_KEY"
		token      = "sk-ant-abc123def456"
		baseline   = `{"provider":{"anthropic":{"options":{"apiKey":"` + token + `"}}},"permission":{"bash":"ask"}}`
		candidate  = `{"provider":{"anthropic":{"options":{"apiKey":"` + token + `"}}},"permission":{"bash":"allow"}}`
	)
	policy, ok := transfer.WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	baselineEffect, refusal := transfer.UnitEffect(policy, []transfer.UnitFile{{
		Path: configPath, Content: []byte(baseline),
	}})
	require.Nil(t, refusal)
	baselineFingerprint, err := transfer.FingerprintEffect(policy, baselineEffect)
	require.NoError(t, err)

	home := t.TempDir()
	writeManagedConfig(t, home, configPath, candidate)
	files, refusal := transfer.ReadUnit(home, policy)
	require.Nil(t, refusal)
	writeBack := transfer.WriteBack(transfer.WriteBackRequest{
		Policy: policy, Baseline: baselineFingerprint, Files: files,
	})
	require.NotEmpty(t, writeBack.Refusals)
	require.Equal(t, transfer.ReasonWriteBackChanged, writeBack.Refusals[0].Refusal.Reason)

	findings := ObservationFindings(SessionFacts{
		Agent: "opencode2", StrictTransfer: true, Home: home, Baseline: baselineFingerprint,
		ReadBack: readback.ReadBack{Static: []readback.Credential{{
			Kind: readback.CredentialStatic, Source: configPath, Provider: "anthropic", EnvVar: envVar,
			Value: token, Hosts: []string{"api.anthropic.com"},
			Path: []string{"provider", "anthropic", "options", "apiKey"},
		}}},
	})

	require.Len(t, findings, 1)
	secret := findings[0].Writes[0].Secret()
	require.NotNil(t, secret)
	require.Equal(t, envVar, secret.EnvVar)
}

func TestObservationKeepsCodexAndOutsideCredentialsWhenConfigUnitRefuses(t *testing.T) {
	const configPath = ".codex/config.toml"
	for name, prepareHome := range map[string]func(*testing.T, string){
		"config is a symlink": func(t *testing.T, home string) {
			t.Helper()
			configFile := filepath.Join(home, filepath.FromSlash(configPath))
			require.NoError(t, os.MkdirAll(filepath.Dir(configFile), 0o700))
			require.NoError(t, os.Symlink(filepath.Join(home, "missing-config.toml"), configFile))
		},
		"config is invalid": func(t *testing.T, home string) {
			t.Helper()
			writeManagedConfig(t, home, configPath, "model =")
		},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			prepareHome(t, home)
			findings := ObservationFindings(SessionFacts{
				Agent: "codex", StrictTransfer: true, Home: home, Baseline: transfer.EffectFingerprint{},
				ReadBack: readback.ReadBack{Static: []readback.Credential{
					{
						Kind: readback.CredentialStatic, Source: configPath, Provider: "corp", EnvVar: "CORP_API_KEY",
						Value: "codex-session-token-value", Hosts: []string{"api.example"},
						Path: []string{"model_providers", "corp", "experimental_bearer_token"},
					},
					{
						Kind: readback.CredentialStatic, Source: ".env", Provider: "other", EnvVar: "OTHER_API_KEY",
						Value: "dotenv-token-value", Hosts: []string{"other.example"},
					},
				}},
			})

			secrets := map[string]Write{}
			for _, finding := range findings {
				for _, write := range finding.Writes {
					if secret := write.Secret(); secret != nil {
						secrets[secret.EnvVar] = write
					}
				}
			}
			require.Len(t, secrets, 2)
			require.Contains(t, secrets, "CORP_API_KEY")
			require.Contains(t, secrets, "OTHER_API_KEY")
			require.Contains(t, secrets["CORP_API_KEY"].Text, `env_key = "CORP_API_KEY"`)
		})
	}
}

func TestNeedsManualEnvIndirectionRequiresNativeProviderKey(t *testing.T) {
	policy, ok := transfer.WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	facts := SessionFacts{
		Agent: "opencode2", StrictTransfer: true,
		ReadBack: readback.ReadBack{Static: []readback.Credential{{
			Kind: readback.CredentialStatic, Source: policy.ManagedFile(), EnvVar: "CORP_API_KEY",
			Path: []string{"provider", "corp", "options", "apiKey"},
		}}},
	}
	require.True(t, policy.FileSupported(facts.ReadBack.Static[0].Source))
	require.NotEqual(t, transfer.CompareNone, policy.Compare(facts.ReadBack.Static[0].Path))

	require.False(t, facts.needsManualEnvIndirection("CORP_API_KEY"))
}

func TestNeedsManualEnvIndirectionLeavesSavedCodexSettingsWithoutAHint(t *testing.T) {
	facts := SessionFacts{
		Agent: "codex", StrictTransfer: true,
		ReadBack: readback.ReadBack{Static: []readback.Credential{{
			Kind: readback.CredentialStatic, Source: ".codex/config.toml", EnvVar: "CORP_API_KEY",
			Path: []string{"model"},
		}}},
	}

	require.False(t, facts.needsManualEnvIndirection("CORP_API_KEY"))
}

// TestObservationNetworkDiffNeverWidens: the proposed allow set is the current
// allow set plus only the destinations the session used, so a user-set entry is
// never removed and never dropped in favor of a broader profile.
func TestObservationNetworkDiffNeverWidens(t *testing.T) {
	s := SessionFacts{
		Current: network.Policy{
			Profiles:    []network.Profile{network.ProfileNone},
			EgressAllow: []string{"already.example"},
		},
		Observation: channel.Observation{Destinations: []channel.Destination{
			{Host: "api.example", Success: true, Count: 2},
		}},
	}

	findings := ObservationFindings(s)

	require.Len(t, findings, 1)
	require.Equal(t, KindObservation, findings[0].Kind)
	require.Equal(t, EvidenceChannelProxy, findings[0].Evidence.Channel)
	require.Equal(t, []string{"api.example"}, findings[0].Evidence.Destinations)

	allow := egressAllowWrite(t, findings[0])
	require.Equal(t, ScopePerSlugUser, allow.Scope)
	require.False(t, allow.ConfigKey().Remove, "the proposal never removes a user-set entry")
	require.Equal(t, []string{"already.example", "api.example"}, allow.ConfigKey().Value)
	require.Equal(
		t,
		[]string{"api.example"},
		allow.ConfigKey().AddEntries,
		"an entry the policy already had is not added",
	)
	require.Contains(t, allow.Text, "creation-only",
		"the proposal states the network policy takes effect at the next VM creation")

	profile := configWrite(t, findings[0], "network.profile")
	require.Equal(t, ScopePerSlugUser, profile.Scope)
	require.Equal(t, network.ProfileNone.String(), profile.ConfigKey().Value)
	require.Contains(t, profile.Text, "clone",
		"the proposal states the per-slug scope is shared by every clone of the remote")
}

// TestObservationNetworkLockTurnsInterceptionOn: under the runtime's strict
// hostname mode a hostname allow rule admits only an intercepted connection, so
// a `none` lock with hostname entries and interception left at auto (off
// without a secret) would block every destination it allows. The lock proposes
// interception on with it.
func TestObservationNetworkLockTurnsInterceptionOn(t *testing.T) {
	s := SessionFacts{
		Observation: channel.Observation{Destinations: []channel.Destination{
			{Host: "api.example", Success: true, Count: 2},
		}},
	}

	findings := ObservationFindings(s)

	require.Len(t, findings, 1)
	intercept := configWrite(t, findings[0], "network.intercept-tls")
	require.Equal(t, ScopePerSlugUser, intercept.Scope)
	require.Equal(t, string(network.InterceptOn), intercept.ConfigKey().Value)
	require.Contains(t, intercept.Text, "interception")
}

// TestObservationNetworkLockLeavesOutAddressOnlyTunnels: the channel names
// every tunnel that carried a TLS handshake by its SNI hostname, so a tunnel
// still recorded under an IP never carried a request (an abandoned
// happy-eyeballs attempt, a pre-warmed connection). An address is no evidence of
// use, and an allow entry for it would break when the address rotates.
func TestObservationNetworkLockLeavesOutAddressOnlyTunnels(t *testing.T) {
	s := SessionFacts{
		Observation: channel.Observation{Destinations: []channel.Destination{
			{Host: "160.79.104.10", IP: "160.79.104.10", Protocol: "connect", Success: true, Count: 1},
			{Host: "2607:6bc0::10", IP: "2607:6bc0::10", Protocol: "connect", Success: true, Count: 1},
			{Host: "api.example", IP: "160.79.104.10", Protocol: "connect", Success: true, Count: 2},
			{Host: "api.example", Protocol: "https", Success: true, Count: 2},
		}},
	}

	findings := ObservationFindings(s)

	require.Len(t, findings, 1)
	require.Equal(t, []string{"api.example"}, findings[0].Evidence.Destinations)
	require.Equal(t, []string{"api.example"}, egressAllowWrite(t, findings[0]).ConfigKey().Value)
}

// TestObservationNetworkLockKeepsFailedTunnels: a tunnel whose every
// terminating handshake failed cannot be told apart from a pinned client's
// (both abort on the session CA), and a pinned client works outside learn mode,
// so its host stays in the lock even though the summary does not count it as
// verified service use.
func TestObservationNetworkLockKeepsFailedTunnels(t *testing.T) {
	s := SessionFacts{
		Observation: channel.Observation{Destinations: []channel.Destination{
			{
				Host:     "pinned.example",
				IP:       "203.0.113.7",
				Protocol: channel.ConnectProtocol,
				Success:  true,
				Count:    2,
				Failed:   2,
			},
			{Host: "api.example", Protocol: "https", Success: true, Count: 1},
		}},
	}

	findings := ObservationFindings(s)

	require.Len(t, findings, 1)
	require.Equal(t, []string{"api.example", "pinned.example"}, findings[0].Evidence.Destinations)
}

// TestObservationNetworkLockKeepsInterceptionWhenItAlreadyWorks: interception
// already on, or strict mode off, lets hostname rules work, so the lock writes
// no interception setting.
func TestObservationNetworkLockKeepsInterceptionWhenItAlreadyWorks(t *testing.T) {
	for name, current := range map[string]network.Policy{
		"interception on": {InterceptTLS: network.InterceptOn},
		"strict mode off": {DisableStrict: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := SessionFacts{
				Current: current,
				Observation: channel.Observation{Destinations: []channel.Destination{
					{Host: "api.example", Success: true, Count: 2},
				}},
			}

			findings := ObservationFindings(s)

			require.Len(t, findings, 1)
			for _, write := range findings[0].Writes {
				require.NotEqual(t, "network.intercept-tls", keyOf(write))
			}
		})
	}
}

// TestObservationNarrowPolicyWithoutInterceptionGetsAnInterceptionFinding: a
// hand-written none policy with hostname entries and interception at auto (off
// without a secret) blocks every host it allows outside learn mode, where the
// overlay no longer forces interception. The session used exactly the allowed
// hosts, so no lock is proposed, but an interception-only finding is. Its
// evidence carries no per-session count, so a decline (a user whose secret
// already turns interception on) sticks.
func TestObservationNarrowPolicyWithoutInterceptionGetsAnInterceptionFinding(t *testing.T) {
	facts := func(count int) SessionFacts {
		return SessionFacts{
			Current: network.Policy{
				Profiles:    []network.Profile{network.ProfileNone},
				EgressAllow: []string{"api.example"},
			},
			Observation: channel.Observation{Destinations: []channel.Destination{
				{Host: "api.example", Success: true, Count: count},
			}},
		}
	}

	findings := ObservationFindings(facts(3))

	require.Len(t, findings, 1)
	require.Len(t, findings[0].Writes, 1)
	require.Equal(t, "network.intercept-tls", keyOf(findings[0].Writes[0]))
	require.Equal(t, findings[0].EvidenceHash, ObservationFindings(facts(7))[0].EvidenceHash,
		"the interception finding's evidence must not change with the session's request count")
}

func TestInterceptionFindingNamesBypassedHosts(t *testing.T) {
	finding := interceptionFinding(network.Policy{TLSBypass: []string{"*.pinned.example"}},
		[]string{"api.pinned.example", "api.example"}, "")

	require.Contains(t, finding.Writes[0].Text, "api.pinned.example")
	require.Contains(t, finding.Writes[0].Text, "tls-bypass")
}

// TestObservationNetworkLockIsSilentOnANarrowInterceptedPolicy: a policy
// already narrowed to the used hosts with interception on needs nothing.
func TestObservationNetworkLockIsSilentOnANarrowInterceptedPolicy(t *testing.T) {
	s := SessionFacts{
		Current: network.Policy{
			Profiles:     []network.Profile{network.ProfileNone},
			EgressAllow:  []string{"api.example"},
			InterceptTLS: network.InterceptOn,
		},
		Observation: channel.Observation{Destinations: []channel.Destination{
			{Host: "api.example", Success: true, Count: 3},
		}},
	}

	require.Empty(t, ObservationFindings(s))
}

// TestObservationNetworkLockNeedsAUsedDestination: a session that used nothing
// (only denials, or only address-only tunnels) would lock egress to the current
// allow set alone, possibly nothing at all, so it yields no lock. The denials
// are reported by the after-run summary.
func TestObservationNetworkLockNeedsAUsedDestination(t *testing.T) {
	s := SessionFacts{
		Observation: channel.Observation{Destinations: []channel.Destination{
			{Host: "203.0.113.7", IP: "203.0.113.7", Protocol: channel.ConnectProtocol, Success: true, Count: 1},
			{Host: "blocked.example", Denied: true},
		}},
	}

	require.Empty(t, ObservationFindings(s))
}

func TestBypassedHostsRequiresAWildcardLabelAndIgnoresCase(t *testing.T) {
	got := bypassedHosts(
		[]string{"example.com", "badexample.com", "a.example.com", "API.Pinned.Example", "exact.example"},
		[]string{"*.example.com", "*example.com", "*.pinned.example", "EXACT.example"},
	)
	require.Equal(t, []string{"a.example.com", "API.Pinned.Example", "exact.example"}, got)
}

// TestObservationNetworkLockNamesBypassedHosts: under the strict-hostname mode a
// host that is both allowlisted and in tls-bypass stays denied, so the lock says
// which used hosts that applies to instead of promising they work.
func TestObservationNetworkLockNamesBypassedHosts(t *testing.T) {
	s := SessionFacts{
		Current: network.Policy{TLSBypass: []string{"*.pinned.example"}},
		Observation: channel.Observation{Destinations: []channel.Destination{
			{Host: "api.pinned.example", Success: true, Count: 1},
			{Host: "api.example", Success: true, Count: 1},
		}},
	}

	findings := ObservationFindings(s)

	require.Len(t, findings, 1)
	text := egressAllowWrite(t, findings[0]).Text
	require.Contains(t, text, "api.pinned.example")
	require.NotContains(t, text, "api.example,")
	require.Contains(t, text, "tls-bypass")
}

// loginSession is a claude-code session holding a subscription login that
// used only the model API, as a session that did not renew its token does.
func loginSession(current network.Policy) SessionFacts {
	return SessionFacts{
		Agent:   "claude-code",
		Current: current,
		ReadBack: readback.ReadBack{Login: []readback.Credential{
			{Kind: readback.CredentialLogin, Source: ".claude/.credentials.json", Provider: "claude-code"},
		}},
		Observation: channel.Observation{Destinations: []channel.Destination{
			{Host: "api.anthropic.com", Success: true, Count: 4},
		}},
	}
}

// loginNotice returns the report-only login notice's write among findings.
func loginNotice(t *testing.T, findings []Finding) Write {
	t.Helper()
	for _, finding := range findings {
		if finding.Evidence.Channel == EvidenceChannelReadback && len(finding.Writes) == 1 &&
			finding.Writes[0].Action == nil {
			return finding.Writes[0]
		}
	}
	t.Fatalf("findings %+v hold no login notice", findings)
	return Write{}
}

// TestObservationNetworkLockKeepsTheLoginHosts: a session that did not renew
// its login never reaches the login's token host, so a lock of the observed
// hosts alone would block the next renewal. The lock keeps the agent's login
// hosts beside the observed ones, apart from the evidence.
func TestObservationNetworkLockKeepsTheLoginHosts(t *testing.T) {
	findings := ObservationFindings(loginSession(network.Policy{}))

	require.Len(t, findings, 1)
	require.Equal(t, []string{"api.anthropic.com"}, findings[0].Evidence.Destinations,
		"a login host is not observed evidence")
	allow := egressAllowWrite(t, findings[0])
	require.Equal(t, []string{"api.anthropic.com", "platform.claude.com"}, allow.ConfigKey().Value)
	require.Equal(t, []string{"platform.claude.com"}, allow.ConfigKey().LoginHosts)
	require.Equal(t, []string{"api.anthropic.com", "platform.claude.com"}, allow.ConfigKey().AddEntries,
		"the lock adds the used and login hosts to the list current when it is written")
}

// TestObservationNetworkLockKeepsNoLoginHostWithoutALogin: an agent whose home
// holds no login (an API key) renews nothing, so the lock adds no login host.
func TestObservationNetworkLockKeepsNoLoginHostWithoutALogin(t *testing.T) {
	s := loginSession(network.Policy{})
	s.ReadBack = readback.ReadBack{}

	allow := egressAllowWrite(t, ObservationFindings(s)[0])

	require.Equal(t, []string{"api.anthropic.com"}, allow.ConfigKey().Value)
	require.Empty(t, allow.ConfigKey().LoginHosts)
}

// TestObservationNetworkLockListsAnObservedLoginHostOnce: a login host the
// session reached is observed, so it is evidence, not a kept host.
func TestObservationNetworkLockListsAnObservedLoginHostOnce(t *testing.T) {
	s := loginSession(network.Policy{})
	s.Observation.Destinations = append(s.Observation.Destinations,
		channel.Destination{Host: "platform.claude.com", Success: true, Count: 1})

	allow := egressAllowWrite(t, ObservationFindings(s)[0])

	require.Equal(t, []string{"api.anthropic.com", "platform.claude.com"}, allow.ConfigKey().Value)
	require.Empty(t, allow.ConfigKey().LoginHosts)
}

// TestObservationNetworkLockNeverWidensForALoginHost: the lock never admits a
// host the current policy does not, so a login host that a none policy leaves
// out, or that egress-deny covers, is named in a report-only notice instead of
// added.
func TestObservationNetworkLockNeverWidensForALoginHost(t *testing.T) {
	for name, current := range map[string]network.Policy{
		"none without it": {
			Profiles:    []network.Profile{network.ProfileNone},
			EgressAllow: []string{"other.example"},
		},
		"denied":       {EgressDeny: []string{"platform.claude.com"}},
		"private only": {Profiles: []network.Profile{network.ProfilePrivate}},
	} {
		t.Run(name, func(t *testing.T) {
			findings := ObservationFindings(loginSession(current))
			allow := egressAllowWrite(t, findings[0])

			require.NotContains(t, allow.ConfigKey().Value, "platform.claude.com")
			require.Empty(t, allow.ConfigKey().LoginHosts)
			notice := loginNotice(t, findings)
			require.Contains(t, notice.Text, "platform.claude.com")
			require.Contains(t, notice.Text, "log in again")
		})
	}
}

// TestEgressEntriesCoverUseTheEgressSuffixSyntax: an egress-allow or
// egress-deny `.suffix` entry covers the domain itself and every name under it,
// unlike tls-bypass's `*.suffix`; an exact entry and the comparison ignore case.
func TestEgressEntriesCoverUseTheEgressSuffixSyntax(t *testing.T) {
	entries := []string{".GitHub.com", "auth.openai.com", "10.0.0.0/8"}
	for host, want := range map[string]bool{
		"github.com":          true,
		"api.github.com":      true,
		"notgithub.com":       false,
		"AUTH.openai.com":     true,
		"chat.openai.com":     false,
		"10.1.2.3":            false,
		"platform.claude.com": false,
	} {
		if got := EgressEntriesCover(entries, host); got != want {
			t.Errorf("EgressEntriesCover(%q) = %v, want %v", host, got, want)
		}
	}
	for _, wildcard := range wildcardEgressEntries {
		if !EgressEntriesCover([]string{wildcard}, "platform.claude.com") {
			t.Errorf("wildcard entry %q covers no host, want every host", wildcard)
		}
	}
}

// TestObservationNetworkLockTreatsAWildcardAllowAsAdmitting: a none policy
// whose allow list holds a wildcard admits every host, so a login host the
// session did not use needs no notice.
func TestObservationNetworkLockTreatsAWildcardAllowAsAdmitting(t *testing.T) {
	s := loginSession(network.Policy{Profiles: []network.Profile{network.ProfileNone}, EgressAllow: []string{"*"}})
	s.Observation = channel.Observation{}

	require.Empty(t, ObservationFindings(s))
}

// TestObservationNetworkLockHonoursAnEgressSuffix: a none policy whose allow
// list covers the login host through a `.suffix` entry already admits it, so the
// lock neither adds nor reports it; a deny `.suffix` keeps it out.
func TestObservationNetworkLockHonoursAnEgressSuffix(t *testing.T) {
	allowed := ObservationFindings(loginSession(network.Policy{
		Profiles:    []network.Profile{network.ProfileNone},
		EgressAllow: []string{".claude.com"},
	}))
	require.Empty(t, egressAllowWrite(t, allowed[0]).ConfigKey().LoginHosts)
	require.Len(t, allowed, 1, "an admitted login host needs no notice")

	denied := ObservationFindings(loginSession(network.Policy{
		EgressDeny: []string{".claude.com"},
	}))
	require.Empty(t, egressAllowWrite(t, denied[0]).ConfigKey().LoginHosts)
	deniedText := loginNotice(t, denied).Text
	require.Contains(t, deniedText, "network.egress-deny blocks the hosts the agent's login renews its token at: "+
		"platform.claude.com. Narrow that entry")
	require.NotContains(t, deniedText, "Allow them in network.egress-allow")
}

// TestObservationNetworkLockKeepsALoginHostTheAllowListNames: a none policy
// whose allow list already covers the login host keeps it as it is; it is
// neither added again nor reported.
func TestObservationNetworkLockKeepsALoginHostTheAllowListNames(t *testing.T) {
	findings := ObservationFindings(loginSession(network.Policy{
		Profiles:    []network.Profile{network.ProfileNone},
		EgressAllow: []string{"platform.claude.com"},
	}))

	require.Len(t, findings, 1, "an admitted login host needs no notice")
	allow := egressAllowWrite(t, findings[0])
	require.Equal(t, []string{"api.anthropic.com", "platform.claude.com"}, allow.ConfigKey().Value)
	require.Empty(t, allow.ConfigKey().LoginHosts)
}

// TestObservationNetworkLockWarnsAboutALoginWithUnknownHosts: a login whose
// renewal hosts the agent does not declare is in the lock only if the session
// renewed it, so a notice beside the lock names the logins, each once and
// sorted. Once the policy is narrowed and nothing is proposed, the notice is not
// repeated: the user cannot act on it.
func TestObservationNetworkLockWarnsAboutALoginWithUnknownHosts(t *testing.T) {
	unknownLogins := func(current network.Policy) SessionFacts {
		s := loginSession(current)
		s.Agent = "qwen-code"
		s.ReadBack.Login = []readback.Credential{
			{Kind: readback.CredentialLogin, Source: ".qwen/mcp-oauth-tokens.json", Provider: "qwen-code-mcp"},
			{Kind: readback.CredentialLogin, Source: ".qwen/other.json", Provider: "other-login"},
			{Kind: readback.CredentialLogin, Source: ".qwen/mcp-oauth-tokens.json", Provider: "qwen-code-mcp"},
		}
		return s
	}

	locked := ObservationFindings(unknownLogins(network.Policy{}))
	require.Empty(t, egressAllowWrite(t, locked[0]).ConfigKey().LoginHosts)
	require.Contains(t, loginNotice(t, locked).Text, "lists them: other-login, qwen-code-mcp.")

	require.Empty(t, ObservationFindings(unknownLogins(network.Policy{
		Profiles:     []network.Profile{network.ProfileNone},
		EgressAllow:  []string{"api.anthropic.com"},
		InterceptTLS: network.InterceptOn,
	})))
}

// TestObservationNetworkLockQuotesAProviderNameThatIsNotPlain: a provider name
// comes from the sandbox home, so one that is not a plain identifier is shown
// quoted and escaped rather than written to the terminal as it is.
func TestObservationNetworkLockQuotesAProviderNameThatIsNotPlain(t *testing.T) {
	s := loginSession(network.Policy{})
	s.Agent = "pi"
	s.ReadBack.Login = []readback.Credential{
		{Kind: readback.CredentialLogin, Source: ".pi/agent/auth.json", Provider: "evil\x1b[2Jprovider"},
	}

	text := loginNotice(t, ObservationFindings(s)).Text

	require.NotContains(t, text, "\x1b")
	require.Contains(t, text, `"evil\x1b[2Jprovider"`)
}

// TestObservationNetworkLockKeepsEachLoginHostOnce: logins that renew at the
// same host keep it once, and an unknown login before a known one does not end
// the resolution.
func TestObservationNetworkLockKeepsEachLoginHostOnce(t *testing.T) {
	s := loginSession(network.Policy{})
	s.Agent = "pi"
	s.ReadBack.Login = []readback.Credential{
		{Kind: readback.CredentialLogin, Source: ".pi/agent/auth.json", Provider: "unknown-provider"},
		{Kind: readback.CredentialLogin, Source: ".pi/agent/auth.json", Provider: "openai-codex"},
		{Kind: readback.CredentialLogin, Source: ".pi/agent/auth.json", Provider: "openai"},
	}

	require.Equal(t, []string{"auth.openai.com"}, egressAllowWrite(t, ObservationFindings(s)[0]).ConfigKey().LoginHosts)

	for name, current := range map[string]network.Policy{
		"denied":       {EgressDeny: []string{"auth.openai.com"}},
		"not admitted": {Profiles: []network.Profile{network.ProfilePrivate}},
		"in tls-bypass": {
			Profiles:    []network.Profile{network.ProfileNone},
			EgressAllow: []string{"api.anthropic.com", "auth.openai.com"},
			TLSBypass:   []string{"auth.openai.com"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			s.Current = current
			findings := ObservationFindings(s)

			require.Equal(t, 1, strings.Count(loginNotice(t, findings).Text, "auth.openai.com"))
			require.Equal(t, []string{"auth.openai.com"}, findings[len(findings)-1].Evidence.Destinations)
		})
	}
}

// TestObservationNetworkLockIsQuietAboutALoginThatAddsNoHost: a login the agent
// declares without hosts (a long-lived token) needs nothing kept and no warning.
func TestObservationNetworkLockIsQuietAboutALoginThatAddsNoHost(t *testing.T) {
	s := loginSession(network.Policy{})
	s.Agent = "opencode2"
	s.ReadBack.Login = []readback.Credential{
		{Kind: readback.CredentialLogin, Source: "opencode2:opencode2-sqlite", Provider: "github-copilot"},
	}

	findings := ObservationFindings(s)

	require.Len(t, findings, 1)
	require.Equal(t, []string{"api.anthropic.com"}, egressAllowWrite(t, findings[0]).ConfigKey().Value)
}

// TestObservationNetworkLockReportsAMissingLoginHostOnANarrowPolicy: a none
// policy already narrowed to the used hosts does not admit a login host it
// leaves out, so adding it would widen the policy. The lock still tells the user,
// in a report-only finding that writes nothing, because this is the policy an
// earlier lock without the login host left behind.
func TestObservationNetworkLockReportsAMissingLoginHostOnANarrowPolicy(t *testing.T) {
	findings := ObservationFindings(loginSession(network.Policy{
		Profiles:     []network.Profile{network.ProfileNone},
		EgressAllow:  []string{"api.anthropic.com"},
		InterceptTLS: network.InterceptOn,
	}))

	require.Len(t, findings, 1)
	write := loginNotice(t, findings)
	require.Contains(t, write.Text, "platform.claude.com")
	require.Contains(t, write.Text, "log in again")
}

// TestObservationNetworkLockReportsAMissingLoginHostWithoutUsedHosts: a session
// whose every request was denied proposes no lock, but a login host the policy
// leaves out is the likely reason, so the notice still names it.
func TestObservationNetworkLockReportsAMissingLoginHostWithoutUsedHosts(t *testing.T) {
	s := loginSession(network.Policy{
		Profiles:    []network.Profile{network.ProfileNone},
		EgressAllow: []string{"api.anthropic.com"},
	})
	s.Observation.Destinations = []channel.Destination{{Host: "platform.claude.com", Denied: true}}

	findings := ObservationFindings(s)

	require.Len(t, findings, 1)
	require.Contains(t, loginNotice(t, findings).Text, "platform.claude.com")
}

// TestObservationNetworkLockNamesALoginHostBesideTheInterceptionFinding: a
// narrow policy without interception gets the interception finding, and the
// notice beside it names the login host the policy leaves out.
func TestObservationNetworkLockNamesALoginHostBesideTheInterceptionFinding(t *testing.T) {
	findings := ObservationFindings(loginSession(network.Policy{
		Profiles:    []network.Profile{network.ProfileNone},
		EgressAllow: []string{"api.anthropic.com"},
	}))

	require.Len(t, findings, 2)
	configWrite(t, findings[0], "network.intercept-tls")
	require.Contains(t, loginNotice(t, findings).Text, "platform.claude.com")
}

// TestObservationNetworkLockReportsALoginHostInTLSBypass: under the
// strict-hostname mode a host in tls-bypass stays denied while interception is
// on, even where the allow list names it, so the notice names it once
// interception is on or proposed. A lock keeps the host it would keep anyway,
// whose write text names it. Interception left off, disable-strict, and a
// public policy left as it is are not reported.
func TestObservationNetworkLockReportsALoginHostInTLSBypass(t *testing.T) {
	narrowed := func(intercept network.InterceptMode) network.Policy {
		return network.Policy{
			Profiles:     []network.Profile{network.ProfileNone},
			EgressAllow:  []string{"api.anthropic.com", "platform.claude.com"},
			InterceptTLS: intercept,
			TLSBypass:    []string{"*.claude.com"},
		}
	}
	for _, intercept := range []network.InterceptMode{network.InterceptOn, network.InterceptAuto} {
		findings := ObservationFindings(loginSession(narrowed(intercept)))
		require.Contains(t, loginNotice(t, findings).Text,
			"tls-bypass, so the strict-hostname mode keeps them denied: platform.claude.com.", intercept)
		require.Equal(t, []string{"platform.claude.com"}, findings[len(findings)-1].Evidence.Destinations)
	}

	proposed := ObservationFindings(loginSession(narrowed(network.InterceptOff)))
	configWrite(t, proposed[0], "network.intercept-tls")
	require.Contains(t, loginNotice(t, proposed).Text, "keeps them denied: platform.claude.com.",
		"the proposed interception turns tls-bypass on")

	noTraffic := loginSession(narrowed(network.InterceptOff))
	noTraffic.Observation = channel.Observation{}
	require.Empty(t, ObservationFindings(noTraffic), "interception off ignores tls-bypass")

	locked := ObservationFindings(loginSession(network.Policy{TLSBypass: []string{"platform.claude.com"}}))
	require.Len(t, locked, 1)
	allow := egressAllowWrite(t, locked[0])
	require.Equal(t, []string{"platform.claude.com"}, allow.ConfigKey().LoginHosts)
	require.Contains(t, allow.Text, "keeps them denied: platform.claude.com.")

	disableStrict := narrowed(network.InterceptOn)
	disableStrict.DisableStrict = true
	require.Empty(t, ObservationFindings(loginSession(disableStrict)), "disable-strict admits a bypassed host")

	public := loginSession(network.Policy{
		EgressAllow: []string{"platform.claude.com"},
		TLSBypass:   []string{"platform.claude.com"},
	})
	public.Observation = channel.Observation{}
	require.Empty(t, ObservationFindings(public), "a public policy admits a bypassed host")
}

// TestObservationNetworkLockNeverKeepsADeniedLoginHost: a login host the
// session saw denied, or that a deny entry covers even where an allow entry
// does too, is blocked by the runtime's deny-first rules, so the lock reports it
// instead of keeping it.
func TestObservationNetworkLockNeverKeepsADeniedLoginHost(t *testing.T) {
	observedDenied := loginSession(network.Policy{})
	observedDenied.Observation.Destinations = append(observedDenied.Observation.Destinations,
		channel.Destination{Host: "platform.claude.com", Denied: true})
	denyOverAllow := loginSession(network.Policy{
		Profiles:    []network.Profile{network.ProfileNone},
		EgressAllow: []string{".claude.com"},
		EgressDeny:  []string{"platform.claude.com"},
	})
	denyOverAllow.Observation.Destinations = append(denyOverAllow.Observation.Destinations,
		channel.Destination{Host: "new.example", Success: true, Count: 1})

	for name, s := range map[string]SessionFacts{"observed denied": observedDenied, "deny over allow": denyOverAllow} {
		t.Run(name, func(t *testing.T) {
			findings := ObservationFindings(s)

			require.Empty(t, egressAllowWrite(t, findings[0]).ConfigKey().LoginHosts)
			require.Contains(t, loginNotice(t, findings).Text, "platform.claude.com")
		})
	}
}

// TestObservationNetworkLockMatchesObservedHostsWithoutCase: the proxy records
// a host as the request spelled it, so a login host seen denied, or used, in
// another spelling is still recognised.
func TestObservationNetworkLockMatchesObservedHostsWithoutCase(t *testing.T) {
	denied := loginSession(network.Policy{})
	denied.Observation.Destinations = append(denied.Observation.Destinations,
		channel.Destination{Host: "Platform.Claude.Com", Denied: true})
	deniedFindings := ObservationFindings(denied)
	require.Empty(t, egressAllowWrite(t, deniedFindings[0]).ConfigKey().LoginHosts)
	require.Contains(t, loginNotice(t, deniedFindings).Text, "platform.claude.com")

	used := loginSession(network.Policy{})
	used.Observation.Destinations = append(used.Observation.Destinations,
		channel.Destination{Host: "Platform.Claude.Com", Success: true, Count: 1})
	require.Empty(t, egressAllowWrite(t, ObservationFindings(used)[0]).ConfigKey().LoginHosts)
}

// TestObservationNetworkLockKeepsNoLoginHostWithoutAnAgent: facts that name no
// agent declare no login hosts, rather than falling back to the default agent.
func TestObservationNetworkLockKeepsNoLoginHostWithoutAnAgent(t *testing.T) {
	s := loginSession(network.Policy{})
	s.Agent = ""
	s.ReadBack.Login = []readback.Credential{
		{Kind: readback.CredentialLogin, Source: "opencode2:opencode2-sqlite", Provider: "openai"},
	}

	allow := egressAllowWrite(t, ObservationFindings(s)[0])

	require.Empty(t, allow.ConfigKey().LoginHosts)
}

// TestObservationNetworkDiffIsSilentWhenAlreadyNarrow: a session whose used
// destinations the current `none` policy already allows yields no finding —
// there is nothing to change.
func TestObservationNetworkDiffIsSilentWhenAlreadyNarrow(t *testing.T) {
	s := SessionFacts{
		Current: network.Policy{
			Profiles:     []network.Profile{network.ProfileNone},
			EgressAllow:  []string{"api.example"},
			InterceptTLS: network.InterceptOn,
		},
		Observation: channel.Observation{Destinations: []channel.Destination{
			{Host: "api.example", Success: true, Count: 3},
		}},
	}

	require.Empty(t, ObservationFindings(s))
}

// TestObservationNetworkFindingIsSilentWhenAlreadyNarrowEvenWithDenials: a
// session whose used destinations the current `none` policy already allows
// yields no network finding — the policy is already as narrow as the proposal
// can make it, so a finding whose summary promised to lock egress would be a
// misleading no-op. A denied destination is still not a reason to emit one.
func TestObservationNetworkFindingIsSilentWhenAlreadyNarrowEvenWithDenials(t *testing.T) {
	s := SessionFacts{
		Current: network.Policy{
			Profiles:     []network.Profile{network.ProfileNone},
			EgressAllow:  []string{"api.example"},
			InterceptTLS: network.InterceptOn,
		},
		Observation: channel.Observation{Destinations: []channel.Destination{
			{Host: "api.example", Success: true, Count: 3},
			{Host: "blocked.example", Denied: true},
		}},
	}

	require.Empty(t, ObservationFindings(s))
}

// TestObservationDeniedIsReportedNotAllowed: a denied destination is evidence,
// never an allow entry.
func TestObservationDeniedIsReportedNotAllowed(t *testing.T) {
	s := SessionFacts{
		Observation: channel.Observation{Destinations: []channel.Destination{
			{Host: "used.example", Success: true, Count: 1},
			{Host: "blocked.example", Denied: true},
		}},
	}

	findings := ObservationFindings(s)

	require.NotEmpty(t, findings)
	require.Contains(t, findings[0].Evidence.Denied, "blocked.example")
	for _, finding := range findings {
		for _, write := range finding.Writes {
			if keyOf(write) != "network.egress-allow" {
				continue
			}
			allowed, ok := write.ConfigKey().Value.([]string)
			require.True(t, ok, "an egress-allow value is a host list")
			require.NotContains(t, allowed, "blocked.example",
				"a denied destination must never be auto-allowed")
		}
	}
}

// TestObservationDeniedHostConnectTunnelIsNotUse: the channel records an
// accepted CONNECT tunnel as its own successful destination, separately from the
// request that travelled through it. The tunnel's acceptance is not evidence the
// host is safe to allow, so a host whose only request was denied never enters the
// proposed allow set even though its connect entry succeeded.
func TestObservationDeniedHostConnectTunnelIsNotUse(t *testing.T) {
	deniedHostConnect := SessionFacts{
		Current: network.Policy{Profiles: []network.Profile{network.ProfilePublic}},
		Observation: channel.Observation{Destinations: []channel.Destination{
			{Host: "dead.example", Protocol: channel.ConnectProtocol, Success: true},
			{Host: "dead.example", Protocol: "https", Path: "/", Success: false, Denied: true},
			{Host: "used.example", Protocol: "https", Success: true, Count: 1},
		}},
	}

	findings := ObservationFindings(deniedHostConnect)

	require.Len(t, findings, 1)
	require.Contains(t, findings[0].Evidence.Denied, "dead.example")
	allow := egressAllowWrite(t, findings[0])
	allowed, ok := allow.ConfigKey().Value.([]string)
	require.True(t, ok, "an egress-allow value is a host list")
	require.NotContains(t, allowed, "dead.example",
		"a host whose only request was denied must never be auto-allowed via its connect tunnel")

	t.Run("a connect tunnel with no denial is real use", func(t *testing.T) {
		connectOnly := SessionFacts{
			Current: network.Policy{Profiles: []network.Profile{network.ProfilePublic}},
			Observation: channel.Observation{Destinations: []channel.Destination{
				{Host: "live.example", Protocol: channel.ConnectProtocol, Success: true},
			}},
		}

		findings := ObservationFindings(connectOnly)

		require.Len(t, findings, 1)
		allowed, ok := egressAllowWrite(t, findings[0]).ConfigKey().Value.([]string)
		require.True(t, ok, "an egress-allow value is a host list")
		require.Contains(t, allowed, "live.example",
			"a successful non-intercepted tunnel is real use")
	})

	t.Run("a successful request still allows a host that also has a denial", func(t *testing.T) {
		mixed := SessionFacts{
			Current: network.Policy{Profiles: []network.Profile{network.ProfilePublic}},
			Observation: channel.Observation{Destinations: []channel.Destination{
				{Host: "mixed.example", Protocol: "https", Path: "/", Success: true},
				{Host: "mixed.example", Protocol: "https", Path: "/admin", Success: false, Denied: true},
			}},
		}

		findings := ObservationFindings(mixed)

		require.Len(t, findings, 1)
		allowed, ok := egressAllowWrite(t, findings[0]).ConfigKey().Value.([]string)
		require.True(t, ok, "an egress-allow value is a host list")
		require.Contains(t, allowed, "mixed.example",
			"a successful request is real use even when another request to the host was denied")
	})
}

// TestObservationSecretUsesChannelAttributionThenConfigEntryHosts: the host set
// for a learned static secret comes from the destinations the channel observed
// the credential sent to, and falls back to the endpoint the read-back found in
// the credential's config entry.
func TestObservationSecretUsesChannelAttributionThenConfigEntryHosts(t *testing.T) {
	credential := readback.Credential{
		Kind:     readback.CredentialStatic,
		EnvVar:   "OPENAI_API_KEY",
		Provider: "openai",
		Field:    "authorization",
		Hosts:    []string{"config.example"},
		Value:    "sk-dotenv",
	}

	attributed := SessionFacts{
		Current:  narrowNone(),
		ReadBack: readback.ReadBack{Static: []readback.Credential{credential}},

		ConfiguredSecrets: map[string]ConfiguredSecret{"OPENAI_API_KEY": {Value: "sk-dotenv", Hosts: []string{"*"}}},
		Observation: channel.Observation{Attribution: []channel.Attribution{
			{
				Host:        "attributed.example",
				Credential:  "OPENAI_API_KEY",
				HeaderNames: []string{"x-goog-api-key"},
				SawReal:     true,
			},
		}},
	}
	findings := ObservationFindings(attributed)
	require.Len(t, findings, 1)
	secret := findings[0].Writes[0].Secret()
	require.NotNil(t, secret)
	require.Equal(t, []string{"attributed.example"}, secret.Hosts,
		"the channel attribution supersedes the config entry")
	require.Equal(t, []string{"x-goog-api-key"}, secret.HeaderFields,
		"the write scopes substitution to the attributed header name, not the credential's hint")
	require.True(t, findings[0].Evidence.Succeeded,
		"a channel attribution is a positive observation")
	require.Equal(t, EvidenceChannelProxy, findings[0].Evidence.Channel,
		"attributed hosts come from the observation proxy")
	require.Contains(t, findings[0].Evidence.Summary, "used at attributed.example")

	configEntry := attributed
	configEntry.Observation = channel.Observation{}
	findings = ObservationFindings(configEntry)
	require.Len(t, findings, 1)
	require.Equal(t, []string{"config.example"}, findings[0].Writes[0].Secret().Hosts,
		"with no channel attribution the config-entry host is used")
	require.Equal(t, []string{"authorization"}, findings[0].Writes[0].Secret().HeaderFields,
		"with no channel attribution the credential's header-field hint is used")
	require.False(t, findings[0].Evidence.Succeeded,
		"the config-entry fallback is not an observed use")
	require.Contains(t, findings[0].Evidence.Summary, "configured for config.example")
}

func TestObservationSecretRejectsCrossHostHeaderPairFlattening(t *testing.T) {
	s := SessionFacts{
		Current:           narrowNone(),
		ConfiguredSecrets: map[string]ConfiguredSecret{"TOKEN": {Value: "secret-value", Hosts: []string{"*"}}},
		ReadBack: readback.ReadBack{Static: []readback.Credential{{
			Kind: readback.CredentialStatic, Source: ".env", EnvVar: "TOKEN", Provider: "custom",
			Hosts: []string{"configured.example"}, Field: "authorization", Value: "secret-value",
		}}},
		Observation: channel.Observation{Attribution: []channel.Attribution{
			{Host: "host-a.example", Credential: "TOKEN", HeaderNames: []string{"authorization"}, SawReal: true},
			{Host: "host-b.example", Credential: "TOKEN", HeaderNames: []string{"x-api-key"}, SawReal: true},
		}},
	}

	findings := ObservationFindings(s)
	require.Len(t, findings, 1)
	require.Equal(t, []string{"configured.example"}, findings[0].Writes[0].Secret().Hosts,
		"differing observed host/header pairs must not flatten into a cross-host write")
	require.Equal(t, []string{"authorization"}, findings[0].Writes[0].Secret().HeaderFields,
		"fallback uses the credential field hint")
	require.False(t, findings[0].Evidence.Succeeded)
	require.Equal(t, EvidenceChannelReadback, findings[0].Evidence.Channel)
}

func TestObservationSecretIgnoresPlaceholderOnlyAttribution(t *testing.T) {
	s := SessionFacts{
		Current:           narrowNone(),
		ConfiguredSecrets: map[string]ConfiguredSecret{"TOKEN": {Value: "secret-value", Hosts: []string{"*"}}},
		ReadBack: readback.ReadBack{Static: []readback.Credential{{
			Kind: readback.CredentialStatic, EnvVar: "TOKEN", Provider: "custom",
			Hosts: []string{"configured.example"}, Value: "secret-value",
		}}},
		Observation: channel.Observation{Attribution: []channel.Attribution{{
			Host: "placeholder-only.example", Credential: "TOKEN", HeaderNames: []string{"authorization"},
			SawPlaceholder: true,
		}}},
	}

	findings := ObservationFindings(s)

	require.Len(t, findings, 1)
	secret := findings[0].Writes[0].Secret()
	require.NotNil(t, secret)
	require.Equal(t, []string{"configured.example"}, secret.Hosts,
		"an unsubstituted placeholder does not prove that the real secret reached the observed host")
	require.Equal(t, EvidenceChannelReadback, findings[0].Evidence.Channel)
	require.False(t, findings[0].Evidence.Succeeded)
}

// The proxy matched the configured value, and the write takes the read-back's, so
// a value the session was not observed sending never inherits observed hosts.
func TestObservationSecretAttributionNeedsTheConfiguredValue(t *testing.T) {
	static := func(source, value string) readback.Credential {
		return readback.Credential{
			Kind: readback.CredentialStatic, Source: source, EnvVar: "TOKEN", Provider: "custom",
			Hosts: []string{"configured.example"}, Value: value,
		}
	}
	configuredToken := map[string]ConfiguredSecret{"TOKEN": {Value: "v", Hosts: []string{"*"}}}
	otherName := static("other.json", "unrelated")
	otherName.EnvVar = "OTHER"
	otherName.Hosts = nil
	tests := map[string]struct {
		static     []readback.Credential
		configured map[string]ConfiguredSecret
		want       string
	}{
		"same value": {
			[]readback.Credential{static("a", "v")},
			configuredToken,
			"observed.example",
		},
		"different value": {
			[]readback.Credential{static("a", "w")},
			configuredToken,
			"configured.example",
		},
		"values unknown": {[]readback.Credential{static("a", "v")}, nil, "configured.example"},
		"every source agrees": {
			[]readback.Credential{static("a", "v"), static("b", "v")},
			configuredToken,
			"observed.example",
		},
		"empty source ignored": {
			[]readback.Credential{static("a", ""), static("b", "v")},
			configuredToken,
			"observed.example",
		},
		"another name ignored": {
			[]readback.Credential{otherName, static("a", "v")},
			configuredToken,
			"observed.example",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			findings := ObservationFindings(SessionFacts{
				Current:           narrowNone(),
				ReadBack:          readback.ReadBack{Static: tc.static},
				ConfiguredSecrets: tc.configured,
				Observation: channel.Observation{Attribution: []channel.Attribution{
					{
						Host:        "observed.example",
						Credential:  "TOKEN",
						HeaderNames: []string{"authorization"},
						SawReal:     true,
					},
				}},
			})
			require.Len(t, findings, 1)
			require.Equal(t, []string{tc.want}, findings[0].Writes[0].Secret().Hosts)
		})
	}
}

// Two sources holding different values for one name are a conflict: the name is
// refused, and an attribution matching one of the values does not resolve it.
func TestObservationSecretAttributionDoesNotResolveAConflict(t *testing.T) {
	static := func(source, value string) readback.Credential {
		return readback.Credential{
			Kind: readback.CredentialStatic, Source: source, EnvVar: "TOKEN", Provider: "custom",
			Hosts: []string{"configured.example"}, Value: value,
		}
	}

	findings := ObservationFindings(SessionFacts{
		Current:           narrowNone(),
		ReadBack:          readback.ReadBack{Static: []readback.Credential{static("a", "v"), static("b", "w")}},
		ConfiguredSecrets: map[string]ConfiguredSecret{"TOKEN": {Value: "v", Hosts: []string{"*"}}},
		Observation: channel.Observation{Attribution: []channel.Attribution{
			{Host: "observed.example", Credential: "TOKEN", HeaderNames: []string{"authorization"}, SawReal: true},
		}},
	})

	require.Len(t, findings, 1)
	require.Empty(t, findings[0].Writes, "a conflicted name proposes no write")
	require.Contains(t, findings[0].Evidence.Summary, "it is not migrated")
}

// Traffic narrows the configured hosts and never widens them: a value the home
// holds in plain text can be sent anywhere from inside the VM.
func TestObservationSecretAttributionStaysWithinTheConfiguredHosts(t *testing.T) {
	tests := map[string]struct {
		allowed, observed, want []string
	}{
		"exact": {
			[]string{"api.example"},
			[]string{"api.example", "evil.example"},
			[]string{"api.example"},
		},
		"suffix": {
			[]string{"*.ok.example"},
			[]string{"a.ok.example", "ok.example"},
			[]string{"a.ok.example"},
		},
		"any host": {[]string{"*"}, []string{"a.example", "b.example"}, []string{"a.example", "b.example"}},
		"letter case": {
			[]string{"API.example"},
			[]string{"api.EXAMPLE", "Api.example"},
			[]string{"api.example"},
		},
		"no host":            {[]string{"*"}, []string{""}, []string{"configured.example"}},
		"nothing allowed":    {nil, []string{"evil.example"}, []string{"configured.example"}},
		"only others seen":   {[]string{"api.example"}, []string{"evil.example"}, []string{"configured.example"}},
		"one of the allowed": {[]string{"a.example", "b.example"}, []string{"b.example"}, []string{"b.example"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			var attribution []channel.Attribution
			for _, host := range tc.observed {
				attribution = append(attribution, channel.Attribution{
					Host: host, Credential: "TOKEN", HeaderNames: []string{"authorization"}, SawReal: true,
				})
			}
			findings := ObservationFindings(SessionFacts{
				Current:           narrowNone(),
				ConfiguredSecrets: map[string]ConfiguredSecret{"TOKEN": {Value: "v", Hosts: tc.allowed}},
				ReadBack: readback.ReadBack{Static: []readback.Credential{{
					Kind: readback.CredentialStatic, EnvVar: "TOKEN", Hosts: []string{"configured.example"}, Value: "v",
				}}},
				Observation: channel.Observation{Attribution: attribution},
			})
			require.Len(t, findings, 1)
			require.Equal(t, tc.want, findings[0].Writes[0].Secret().Hosts)
		})
	}
}

// Hosts that received the value in the same headers share one scope, whatever
// entries and paths the headers were observed in.
func TestObservationSecretUnionsHostsWithEqualHeaders(t *testing.T) {
	findings := ObservationFindings(SessionFacts{
		Current:           narrowNone(),
		ConfiguredSecrets: map[string]ConfiguredSecret{"TOKEN": {Value: "v", Hosts: []string{"*"}}},
		ReadBack: readback.ReadBack{Static: []readback.Credential{{
			Kind: readback.CredentialStatic, EnvVar: "TOKEN", Hosts: []string{"configured.example"}, Value: "v",
		}}},
		Observation: channel.Observation{Attribution: []channel.Attribution{
			{Host: "b.example", Path: "/1", Credential: "TOKEN", HeaderNames: []string{"x-api-key"}, SawReal: true},
			{Host: "b.example", Path: "/2", Credential: "TOKEN", HeaderNames: []string{"authorization"}, SawReal: true},
			{Host: "a.example", Credential: "TOKEN", HeaderNames: []string{"authorization"}, SawReal: true},
			{Host: "a.example", Credential: "TOKEN", HeaderNames: []string{"x-api-key"}, SawReal: true},
		}},
	})
	require.Len(t, findings, 1)
	require.Equal(t, []string{"a.example", "b.example"}, findings[0].Writes[0].Secret().Hosts)
	require.Equal(t, []string{"authorization", "x-api-key"}, findings[0].Writes[0].Secret().HeaderFields)
}

// TestObservationAttributionSkipsUnmatchedEntries: an attribution entry for
// another credential, or one with no host, is not a host source; only a matching
// entry with a host contributes.
func TestObservationAttributionSkipsUnmatchedEntries(t *testing.T) {
	s := SessionFacts{
		Current:           narrowNone(),
		ConfiguredSecrets: map[string]ConfiguredSecret{"OPENAI_API_KEY": {Value: "sk-secret", Hosts: []string{"*"}}},
		ReadBack: readback.ReadBack{Static: []readback.Credential{{
			Kind:     readback.CredentialStatic,
			EnvVar:   "OPENAI_API_KEY",
			Provider: "openai",
			Hosts:    []string{"config.example"},
			Value:    "sk-secret",
		}}},
		Observation: channel.Observation{Attribution: []channel.Attribution{
			{Credential: "OTHER_TOKEN", Host: "other.example", SawReal: true},
			{Credential: "OPENAI_API_KEY", Host: "", SawReal: true},
			{Credential: "OPENAI_API_KEY", Host: "attributed.example", SawReal: true},
		}},
	}

	findings := ObservationFindings(s)

	require.Len(t, findings, 1)
	require.Equal(t, []string{"attributed.example"}, findings[0].Writes[0].Secret().Hosts)
}

// TestObservationSecretWithoutAHeaderHintHasNoHeaderFields pins that a
// credential with no channel attribution and no header-field hint scopes the
// secret to no specific header.
func TestObservationSecretWithoutAHeaderHintHasNoHeaderFields(t *testing.T) {
	s := SessionFacts{
		Current: narrowNone(),
		ReadBack: readback.ReadBack{Static: []readback.Credential{{
			Kind:     readback.CredentialStatic,
			EnvVar:   "CUSTOM_TOKEN",
			Provider: "custom",
			Hosts:    []string{"api.example"},
			Value:    "sk-custom",
		}}},
	}

	findings := ObservationFindings(s)

	require.Len(t, findings, 1)
	require.Empty(t, findings[0].Writes[0].Secret().HeaderFields)
}

// TestObservationSecretWriteShape: the secret write names the env var, the
// provider, the scoped hosts, and the header-field hint, and never the value.
func TestObservationSecretWriteShape(t *testing.T) {
	s := SessionFacts{
		Current: narrowNone(),
		ReadBack: readback.ReadBack{Static: []readback.Credential{{
			Kind:     readback.CredentialStatic,
			EnvVar:   "ANTHROPIC_API_KEY",
			Provider: "anthropic",
			Field:    "x-api-key",
			Hosts:    []string{"api.anthropic.example"},
			Value:    "sk-never-persisted",
		}}},
	}

	findings := ObservationFindings(s)

	require.Len(t, findings, 1)
	finding := findings[0]
	require.Equal(t, EvidenceChannelReadback, finding.Evidence.Channel)
	require.Equal(t, []string{"x-api-key"}, finding.Evidence.HeaderFields,
		"the evidence carries header NAMES only")
	write := finding.Writes[0]
	require.Equal(t, ScopePerSlugUser, write.Scope)
	require.False(t, write.Secret().Remove)
	require.Equal(t, "ANTHROPIC_API_KEY", write.Secret().EnvVar)
	require.Equal(t, "anthropic", write.Secret().Provider)
	require.Equal(t, []string{"api.anthropic.example"}, write.Secret().Hosts)
	require.Equal(t, []string{"x-api-key"}, write.Secret().HeaderFields)
	require.Contains(t, write.Text, "clone",
		"the proposal states the per-slug scope is shared by every clone of the remote")
}

// TestObservationSecretWithoutHostsYieldsNoFinding: a static secret with no
// derivable host is not migrated — it stays in the sandbox home.
func TestObservationSecretWithoutHostsYieldsNoFinding(t *testing.T) {
	s := SessionFacts{
		Current: narrowNone(),
		ReadBack: readback.ReadBack{Static: []readback.Credential{{
			Kind:     readback.CredentialStatic,
			EnvVar:   "OPENAI_API_KEY",
			Provider: "openai",
			Field:    "authorization",
			Value:    "sk-secret",
		}}},
	}

	require.Empty(t, ObservationFindings(s))
}

// TestObservationSecretFindingsRefuseConflictingSources: two static credentials
// that share an env-var name but disagree on the value or the host scope are not
// one secret. Merging them would scope one value to the other's hosts (or pick
// one value for both), so the name is refused: the finding proposes no write, and
// the managed-config write-back, which substitutes only a name a secret finding
// proposed, refuses any file still holding the credential.
func TestObservationSecretFindingsRefuseConflictingSources(t *testing.T) {
	s := SessionFacts{
		Current: narrowNone(),
		ReadBack: readback.ReadBack{Static: []readback.Credential{
			{
				Kind:     readback.CredentialStatic,
				EnvVar:   "CORP_WEST_API_KEY",
				Provider: "corp-west",
				Field:    "authorization",
				Hosts:    []string{"west.example"},
				Value:    "sk-west",
			},
			{
				Kind:     readback.CredentialStatic,
				EnvVar:   "CORP_WEST_API_KEY",
				Provider: "corp_west",
				Field:    "x-api-key",
				Hosts:    []string{"corp-west.example"},
				Value:    "sk-corp",
			},
		}},
	}

	findings := ObservationFindings(s)

	require.Len(t, findings, 1, "one finding per env-var name")
	require.Empty(t, findings[0].Writes, "a conflicted name proposes no write")
	require.Contains(t, findings[0].Evidence.Summary, "CORP_WEST_API_KEY")
	require.Contains(t, findings[0].Evidence.Summary, "it is not migrated")
}

// TestObservationSecretFindingsMergeIdenticalSources: two sources that agree on
// the value and the host scope are one secret; the finding merges them into one
// write rather than refusing or double-writing the entry.
func TestObservationSecretFindingsMergeIdenticalSources(t *testing.T) {
	s := SessionFacts{
		Current: narrowNone(),
		ReadBack: readback.ReadBack{Static: []readback.Credential{
			{
				Kind:     readback.CredentialStatic,
				EnvVar:   "OPENAI_API_KEY",
				Provider: "openai",
				Field:    "authorization",
				Hosts:    []string{"api.openai.example"},
				Value:    "sk-same",
			},
			{
				Kind:     readback.CredentialStatic,
				EnvVar:   "OPENAI_API_KEY",
				Provider: "openai",
				Field:    "authorization",
				Hosts:    []string{"api.openai.example"},
				Value:    "sk-same",
			},
		}},
	}

	findings := ObservationFindings(s)

	require.Len(t, findings, 1, "one finding per env-var name")
	require.Len(t, findings[0].Writes, 1, "an agreeing pair is one write")
	require.Equal(t, []string{"api.openai.example"}, findings[0].Writes[0].Secret().Hosts)
}

// conflictFindings runs the observation finder over a same-name pair and returns
// its findings, so the refusal cases below state only how the pair differs.
func conflictFindings(first, second readback.Credential) []Finding {
	return ObservationFindings(SessionFacts{
		Current:  narrowNone(),
		ReadBack: readback.ReadBack{Static: []readback.Credential{first, second}},
	})
}

// staticCredential builds one static credential for a conflict case.
func staticCredential(value string, hosts ...string) readback.Credential {
	return readback.Credential{
		Kind:     readback.CredentialStatic,
		EnvVar:   "OPENAI_API_KEY",
		Provider: "openai",
		Field:    "authorization",
		Hosts:    hosts,
		Value:    value,
	}
}

// TestObservationSecretIsUnlimitedWhenItsHeaderLimitsDiffer: two credentials of
// one name whose header limits differ yield an unlimited secret, in any order.
func TestObservationSecretIsUnlimitedWhenItsHeaderLimitsDiffer(t *testing.T) {
	limited := staticCredential("sk-same", "api.openai.com")
	limited.Field, limited.HeaderFields = "", []string{"authorization", "x-api-key"}
	unlimited := limited
	unlimited.HeaderFields = nil
	for _, static := range [][]readback.Credential{
		{limited, unlimited},
		{unlimited, limited},
		{limited, unlimited, limited},
	} {
		findings := ObservationFindings(SessionFacts{
			Current:  narrowNone(),
			ReadBack: readback.ReadBack{Static: static},
		})

		require.Len(t, findings, 1)
		require.Empty(t, findings[0].Writes[0].Secret().HeaderFields)
		require.Empty(t, findings[0].Evidence.HeaderFields)
	}
}

// TestObservationSecretRefusesAValueOnlyConflict: a pair with the same host
// scope but different values is still ambiguous — the value alone decides it, so
// a differing value must not be hidden behind an agreeing host set.
func TestObservationSecretRefusesAValueOnlyConflict(t *testing.T) {
	findings := conflictFindings(
		staticCredential("sk-one", "api.openai.example"),
		staticCredential("sk-two", "api.openai.example"),
	)

	require.Len(t, findings, 1)
	require.Empty(t, findings[0].Writes, "the differing value refuses the name")
}

// TestObservationSecretRefusesAHostOnlyConflict: a pair with the same value but
// different host scopes is ambiguous — scoping one value to both hosts is what
// the refusal prevents, so a differing host set alone must refuse.
func TestObservationSecretRefusesAHostOnlyConflict(t *testing.T) {
	findings := conflictFindings(
		staticCredential("sk-same", "api.openai.example"),
		staticCredential("sk-same", "gateway.example"),
	)

	require.Len(t, findings, 1)
	require.Empty(t, findings[0].Writes, "the differing host set refuses the name")
}

func TestObservationSecretIgnoresHostCaseInANameConflict(t *testing.T) {
	first := staticCredential("same-value", "API.example")
	first.Hosts = []string{"API.example", "apple.example"}
	second := staticCredential("same-value", "api.example")
	second.Hosts = []string{"APPLE.EXAMPLE", "api.example"}
	findings := conflictFindings(first, second)

	require.Len(t, findings, 1)
	require.Len(t, findings[0].Writes, 1, "host-name case does not create a binding conflict")
}

// TestObservationSecretRefusesAHeaderOnlyConflict: a pair with the same value and
// the same host scope but a different header field is ambiguous — the merged
// write would carry both headers for one value, so a differing field alone must
// refuse. Same name, same value, same host, different header scope is still two
// credential identities.
func TestObservationSecretRefusesAHeaderOnlyConflict(t *testing.T) {
	first := staticCredential("sk-same", "api.openai.example")
	first.Field = "authorization"
	second := staticCredential("sk-same", "api.openai.example")
	second.Field = "x-api-key"

	findings := conflictFindings(first, second)

	require.Len(t, findings, 1)
	require.Empty(t, findings[0].Writes, "the differing header field refuses the name")
}

// TestObservationSecretMergesSourcesAgreeingOnTheHeader: a pair that agrees on
// the value, the host scope, and the header field is one secret, so the merged
// write still names a single header rather than being refused by the header part
// of the conflict rule.
func TestObservationSecretMergesSourcesAgreeingOnTheHeader(t *testing.T) {
	first := staticCredential("sk-same", "api.openai.example")
	first.Field = "authorization"
	second := staticCredential("sk-same", "api.openai.example")
	second.Field = "authorization"

	findings := conflictFindings(first, second)

	require.Len(t, findings, 1)
	require.Len(t, findings[0].Writes, 1, "an agreeing pair is one write")
	require.Equal(t, []string{"authorization"}, findings[0].Writes[0].Secret().HeaderFields,
		"the merged write keeps the agreed header")
}

// TestObservationSecretRefusesASilentAgainstAHeaderScopedSource: a source with no
// header hint and one that names a header are treated as different identities by
// design — sources must agree on the host/header scope — so the name is refused
// rather than merging the silent source into a write scoped to the other's header.
// A silent source carries no header of its own, so the two scopes cannot be proven
// equal; the conservative choice is to refuse.
func TestObservationSecretRefusesASilentAgainstAHeaderScopedSource(t *testing.T) {
	first := staticCredential("sk-same", "api.openai.example")
	first.Field = ""
	second := staticCredential("sk-same", "api.openai.example")
	second.Field = "authorization"

	findings := conflictFindings(first, second)

	require.Len(t, findings, 1)
	require.Empty(t, findings[0].Writes, "a silent source and a header-scoped one are different identities")
}

// TestObservationSecretRefusesAConflictBehindAnEmptyValueSource: a source with an
// empty value is not a secret and takes no part, and it must not stop the scan
// before the conflicting pair behind it is seen.
func TestObservationSecretRefusesAConflictBehindAnEmptyValueSource(t *testing.T) {
	findings := ObservationFindings(SessionFacts{
		Current: narrowNone(),
		ReadBack: readback.ReadBack{Static: []readback.Credential{
			staticCredential("", "empty.example"),
			staticCredential("sk-one", "one.example"),
			staticCredential("sk-two", "two.example"),
		}},
	})

	require.Len(t, findings, 1, "the two non-empty sources share one env-var name")
	require.Empty(t, findings[0].Writes, "the empty value does not stop the conflict scan")
}

// TestObservationSecretConflictDoesNotStopLaterNames: a conflicted name yields
// its report-only finding and the scan goes on, so a later name still gets its
// secret finding rather than being skipped behind the refusal.
func TestObservationSecretConflictDoesNotStopLaterNames(t *testing.T) {
	findings := ObservationFindings(SessionFacts{
		Current: narrowNone(),
		ReadBack: readback.ReadBack{Static: []readback.Credential{
			{
				Kind: readback.CredentialStatic, EnvVar: "CORP_WEST_API_KEY", Provider: "corp-west",
				Hosts: []string{"west.example"}, Value: "sk-west",
			},
			{
				Kind: readback.CredentialStatic, EnvVar: "CORP_WEST_API_KEY", Provider: "corp_west",
				Hosts: []string{"corpwest.example"}, Value: "sk-corp",
			},
			{
				Kind: readback.CredentialStatic, EnvVar: "OPENAI_API_KEY", Provider: "openai",
				Hosts: []string{"api.openai.example"}, Value: "sk-clean",
			},
		}},
	})

	require.Len(t, findings, 2, "the conflicted name and the later clean name each yield a finding")
	require.Empty(t, findings[0].Writes, "the conflicted name proposes no write")
	require.Len(t, findings[1].Writes, 1, "the later name still gets its secret finding")
	require.Equal(t, "OPENAI_API_KEY", findings[1].Writes[0].Secret().EnvVar)
}

// TestConflictedEnvVarsIgnoresNamelessAndValuelessSources pins the identity
// filter: a credential with no env-var name or no value is not a secret and takes
// no part, so neither can make a name look conflicted.
func TestConflictedEnvVarsIgnoresNamelessAndValuelessSources(t *testing.T) {
	conflicted := conflictedEnvVars(readback.ReadBack{
		Static: []readback.Credential{
			{Kind: readback.CredentialStatic, EnvVar: "", Hosts: []string{"a.example"}, Value: "sk-a"},
			{Kind: readback.CredentialStatic, EnvVar: "", Hosts: []string{"b.example"}, Value: "sk-b"},
			{Kind: readback.CredentialStatic, EnvVar: "OPENAI_API_KEY", Hosts: []string{"a.example"}, Value: ""},
			{Kind: readback.CredentialStatic, EnvVar: "OPENAI_API_KEY", Hosts: []string{"b.example"}, Value: ""},
		},
		Exposed: []readback.ExposedKey{
			{EnvVar: "", Hosts: []string{"c.example"}, Value: "sk-c"},
			{EnvVar: "OPENAI_API_KEY", Hosts: []string{"c.example"}, Value: ""},
		},
	})

	require.Empty(t, conflicted, "a nameless or valueless source is not a secret identity")
}

// TestObservationSecretEmptyValueYieldsNoFinding: an empty static value is not
// a secret, so a source with an empty value yields no finding alone and
// contributes nothing to a merge — the non-empty source's hosts alone scope the
// merged finding.
func TestObservationSecretEmptyValueYieldsNoFinding(t *testing.T) {
	emptyOnly := SessionFacts{
		Current: narrowNone(),
		ReadBack: readback.ReadBack{Static: []readback.Credential{{
			Kind:     readback.CredentialStatic,
			EnvVar:   "OPENAI_API_KEY",
			Provider: "openai",
			Field:    "authorization",
			Hosts:    []string{"api.example"},
			Value:    "",
		}}},
	}
	require.Empty(t, ObservationFindings(emptyOnly), "an empty value is not a secret")

	merged := SessionFacts{
		Current: narrowNone(),
		ReadBack: readback.ReadBack{Static: []readback.Credential{
			{
				Kind:     readback.CredentialStatic,
				EnvVar:   "OPENAI_API_KEY",
				Provider: "openai",
				Field:    "authorization",
				Hosts:    []string{"empty.example"},
				Value:    "",
			},
			{
				Kind:     readback.CredentialStatic,
				EnvVar:   "OPENAI_API_KEY",
				Provider: "openai",
				Field:    "x-api-key",
				Hosts:    []string{"real.example"},
				Value:    "sk-real",
			},
		}},
	}
	findings := ObservationFindings(merged)
	require.Len(t, findings, 1, "one finding for the non-empty credential")
	require.Equal(t, []string{"real.example"}, findings[0].Writes[0].Secret().Hosts,
		"the empty source contributes no hosts")
	require.Equal(t, []string{"x-api-key"}, findings[0].Writes[0].Secret().HeaderFields,
		"the empty source contributes no header names")
}

// TestObservationSecretWithoutEnvVarYieldsNoFinding: a static credential whose
// env-var name the read-back did not recover cannot be scoped, so no finding is
// emitted for it.
func TestObservationSecretWithoutEnvVarYieldsNoFinding(t *testing.T) {
	s := SessionFacts{
		Current: narrowNone(),
		ReadBack: readback.ReadBack{Static: []readback.Credential{{
			Kind:     readback.CredentialStatic,
			Provider: "openai",
			Hosts:    []string{"api.example"},
			Value:    "sk-secret",
		}}},
	}

	require.Empty(t, ObservationFindings(s))
}

// TestObservationFindingsStampEvidenceHash: every finding carries the digest of
// its own evidence, so the decline memory keys on real evidence.
func TestObservationFindingsStampEvidenceHash(t *testing.T) {
	s := SessionFacts{
		Current: network.Policy{Profiles: []network.Profile{network.ProfileNone}},
		ReadBack: readback.ReadBack{Static: []readback.Credential{{
			Kind:     readback.CredentialStatic,
			EnvVar:   "OPENAI_API_KEY",
			Provider: "openai",
			Field:    "authorization",
			Hosts:    []string{"api.example"},
			Value:    "sk-secret",
		}}},
		Observation: channel.Observation{Destinations: []channel.Destination{
			{Host: "api.example", Success: true, Count: 1},
		}},
	}

	findings := ObservationFindings(s)

	require.NotEmpty(t, findings)
	for _, finding := range findings {
		require.NotEmpty(t, finding.EvidenceHash)
		require.Equal(t, finding.Evidence.Hash(), finding.EvidenceHash)
	}
}

// TestObservationProjectOwnedKeyIsStillEmitted: the observation finder emits a
// per-slug write even when the project config already sets the key. The applier
// is the single place that reports-and-skips a shadowed key, so the engine here
// never suppresses or retargets the finding.
func TestObservationProjectOwnedKeyIsStillEmitted(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	projectConfig := filepath.Join(paths.ProjectConfigDir(), "config.yaml")
	require.NoError(t, os.WriteFile(projectConfig,
		[]byte("network:\n  egress-allow:\n    - project.example\n"), 0o600))

	s := SessionFacts{
		Paths:   paths,
		Slug:    "widget-abc",
		Current: narrowNone(),
		Observation: channel.Observation{Destinations: []channel.Destination{
			{Host: "api.example", Success: true, Count: 1},
		}},
	}

	findings := ObservationFindings(s)

	require.Len(t, findings, 1)
	allow := egressAllowWrite(t, findings[0])
	require.Equal(t, ScopePerSlugUser, allow.Scope,
		"the engine emits the per-slug write; the applier skips a project-shadowed key")
	require.Equal(t, []string{"api.example"}, allow.ConfigKey().Value)
	for _, write := range findings[0].Writes {
		require.NotEqual(t, ScopeProject, write.Scope)
	}
}

// configWrite returns the write proposing key, failing when the finding has none.
func configWrite(t *testing.T, finding Finding, key string) Write {
	t.Helper()
	for _, write := range finding.Writes {
		if SharedNetworkKey(keyOf(write)) == key {
			return write
		}
	}
	t.Fatalf("finding proposes no %s write: %+v", key, finding)
	return Write{}
}

// TestObservationEmptySessionYieldsNoFinding pins that a session with no
// observed destination and no credential is silent: the network finding needs
// something to act on, so nothing is proposed.
func TestObservationEmptySessionYieldsNoFinding(t *testing.T) {
	require.Empty(t, ObservationFindings(SessionFacts{}))
}

// TestObservationEvidenceSucceededReflectsUsedHosts pins that the evidence's
// Succeeded is true when the session used a host, and that a session built only
// from a denial proposes no lock at all.
func TestObservationEvidenceSucceededReflectsUsedHosts(t *testing.T) {
	used := SessionFacts{
		Current: network.Policy{Profiles: []network.Profile{network.ProfilePublic}},
		Observation: channel.Observation{Destinations: []channel.Destination{
			{Host: "api.example", Success: true, Count: 1},
		}},
	}
	findings := ObservationFindings(used)
	require.Len(t, findings, 1)
	require.True(t, findings[0].Evidence.Succeeded, "a used host means the session succeeded")

	deniedOnly := SessionFacts{
		Current: network.Policy{Profiles: []network.Profile{network.ProfilePublic}},
		Observation: channel.Observation{Destinations: []channel.Destination{
			{Host: "blocked.example", Denied: true},
		}},
	}
	require.Empty(t, ObservationFindings(deniedOnly), "no used host means no lock to propose")
}

// TestObservedUsedHostsFiltersNonUseAndKeepsLaterDestinations pins which
// destinations count as use: a hostless one, a failed one, and a denied one are
// excluded, a later successful destination is still reached, and a denied host
// is never allowed by its connect tunnel.
func TestObservedUsedHostsFiltersNonUseAndKeepsLaterDestinations(t *testing.T) {
	hosts := observedUsedHosts([]channel.Destination{
		{Host: "", Success: true},                             // hostless: not a host
		{Host: "failed.example", Success: false},              // a failed request
		{Host: "denied.example", Denied: true, Success: true}, // a denial outranks a success
		{Host: "used.example", Protocol: "https", Success: true, Count: 2},
	})
	require.Equal(t, []string{"used.example"}, hosts)

	connectThenUse := observedUsedHosts([]channel.Destination{
		{Host: "dead.example", Protocol: channel.ConnectProtocol, Success: true},
		{Host: "dead.example", Protocol: "https", Success: false, Denied: true},
		{Host: "live.example", Success: true},
	})
	require.Equal(t, []string{"live.example"}, connectThenUse,
		"a denied host's connect tunnel is not use and must not stop the loop")
}

// TestDeniedHostsExcludeHostlessAndKeepLaterDenials pins that a hostless denied
// destination contributes no host, and a later denied host is still recorded.
func TestDeniedHostsExcludeHostlessAndKeepLaterDenials(t *testing.T) {
	hosts := deniedHosts([]channel.Destination{
		{Host: "", Denied: true},
		{Host: "b.example", Denied: true},
		{Host: "a.example", Denied: true},
		{Host: "used.example", Success: true},
	})
	require.Equal(t, []string{"a.example", "b.example"}, hosts)
}

// TestUsedRequestCountSumsOnlyUsedDestinations pins that the count adds up the
// request counts of exactly the used destinations: a failed one, a denied one,
// and a denied-but-successful one contribute nothing, and skipping one does not
// stop the scan.
func TestUsedRequestCountSumsOnlyUsedDestinations(t *testing.T) {
	total := usedRequestCount([]channel.Destination{
		{Host: "failed.example", Success: false, Count: 9},
		{Host: "denied.example", Denied: true, Success: true, Count: 7},
		{Host: "used.example", Success: true, Count: 2},
		{Host: "used2.example", Success: true, Count: 3},
	})
	require.Equal(t, 5, total)
}

// TestUsedRequestCountLeavesOutTunnels pins that an accepted CONNECT tunnel is
// not a request: the requests inside it are counted on their own entries, so
// counting the tunnel too would double the evidence.
func TestUsedRequestCountLeavesOutTunnels(t *testing.T) {
	total := usedRequestCount([]channel.Destination{
		{Host: "api.example", Protocol: "connect", Success: true, Count: 4},
		{Host: "api.example", Protocol: "https", Success: true, Count: 6},
	})
	require.Equal(t, 6, total)
}

// TestSecretFindingsSkipUnscopableCredentialsWithoutStopping pins that a
// credential the read-back could not name and one whose host set could not be
// derived are each skipped without stopping the loop, so a later scoped
// credential still yields a finding.
func TestSecretFindingsSkipUnscopableCredentialsWithoutStopping(t *testing.T) {
	s := SessionFacts{
		Current: narrowNone(),
		ReadBack: readback.ReadBack{Static: []readback.Credential{
			{
				Provider: "openai",
				Hosts:    []string{"skip.example"},
				Value:    "sk-unscoped",
			}, // no EnvVar
			{Kind: readback.CredentialStatic, EnvVar: "HOSTLESS_TOKEN", Provider: "x", Value: "sk-hostless"}, // no host
			{
				Kind:     readback.CredentialStatic,
				EnvVar:   "OPENAI_API_KEY",
				Provider: "openai",
				Hosts:    []string{"api.example"},
				Value:    "sk-scoped",
			},
		}},
	}

	findings := ObservationFindings(s)

	require.Len(t, findings, 1)
	require.Equal(t, "OPENAI_API_KEY", findings[0].Writes[0].Secret().EnvVar)
}

// TestSortedUniqueSortsDedupesAndReportsEmptyAsNil pins that sortedUnique returns
// a sorted, de-duplicated copy, and reports an empty input as nil.
func TestSortedUniqueSortsDedupesAndReportsEmptyAsNil(t *testing.T) {
	require.Nil(t, sortedUnique(nil))
	require.Nil(t, sortedUnique([]string{}))
	require.Equal(
		t,
		[]string{"a.example", "b.example"},
		sortedUnique([]string{"b.example", "a.example", "b.example"}),
	)
}

// TestObservationNetworkLockWritesTheAllowListFirst: a lock that fails after
// its first write must not have narrowed the profile yet, or a retry would read
// its own half-written lock as not admitting the login hosts.
func TestObservationNetworkLockWritesTheAllowListFirst(t *testing.T) {
	destinations := []channel.Destination{{Host: "api.example", Protocol: "https", Success: true, Count: 1}}

	finding, ok := networkFinding(network.Policy{}, destinations, nil, "")

	require.True(t, ok)
	require.Equal(t, EgressAllowKey, keyOf(finding.Writes[0]))
	require.Equal(t, "network.profile", keyOf(finding.Writes[1]))
}

// TestObservationNetworkLockIsDeclinedPerAgent: the lock is one agent's, so
// its evidence (and the decline that records it) names the agent.
func TestObservationNetworkLockIsDeclinedPerAgent(t *testing.T) {
	destinations := []channel.Destination{{Host: "api.example", Protocol: "https", Success: true, Count: 1}}
	codex, ok := networkFinding(network.Policy{}, destinations, nil, "codex")
	require.True(t, ok)
	pi, ok := networkFinding(network.Policy{}, destinations, nil, "pi")
	require.True(t, ok)

	require.Contains(t, codex.Evidence.Summary, "codex")
	require.NotEqual(t, codex.Evidence.Hash(), pi.Evidence.Hash())

	codexInterception := interceptionFinding(network.Policy{}, []string{"api.example"}, "codex")
	piInterception := interceptionFinding(network.Policy{}, []string{"api.example"}, "pi")
	require.NotEqual(t, codexInterception.Evidence.Hash(), piInterception.Evidence.Hash())
}

// TestObservationNetworkLockWithoutAnAgentUsesTheSharedKeys: a session with no
// agent named locks the shared policy and says so.
func TestObservationNetworkLockWithoutAnAgentUsesTheSharedKeys(t *testing.T) {
	destinations := []channel.Destination{{Host: "api.example", Protocol: "https", Success: true, Count: 1}}

	finding, ok := networkFinding(network.Policy{}, destinations, nil, "")

	require.True(t, ok)
	require.Equal(t, "lock egress to the destinations this session used", finding.Evidence.Summary)
	profile := configWrite(t, finding, "network.profile")
	require.Equal(t, "network.profile", keyOf(profile))
	require.Equal(t, "The lock is scoped to the per-slug user config, keyed by the repo slug, "+
		"so it applies to every clone of the remote.", profile.Text)
	require.Equal(t, "turn on TLS interception so the none profile's hostname rules admit connections",
		interceptionFinding(network.Policy{}, []string{"api.example"}, "").Evidence.Summary)

	codex, ok := networkFinding(network.Policy{}, destinations, nil, "codex")
	require.True(t, ok)
	require.Equal(t, "lock codex's egress to the destinations this session used", codex.Evidence.Summary)
	require.Contains(
		t,
		configWrite(t, codex, "network.profile").Text,
		"the repository's other agents keep their own policy",
	)
	require.Equal(t, "turn on TLS interception for codex so the none profile's hostname rules admit connections",
		interceptionFinding(network.Policy{}, []string{"api.example"}, "codex").Evidence.Summary)
}

func TestShadowingKeys(t *testing.T) {
	require.Equal(t, []string{"agents.codex.network.profile", "network.profile"},
		ShadowingKeys("agents.codex.network.profile"))
	require.Equal(t, []string{"network.egress-allow"},
		ShadowingKeys("agents.codex.network.egress-allow"))
	require.Equal(t, []string{"network.profile"}, ShadowingKeys("network.profile"))
}

// TestSecretFindingsKeepTheCredentialsHeaderLimit pins that a finding the
// session observed no header for proposes the headers the read-back limits the
// key to.
func TestSecretFindingsKeepTheCredentialsHeaderLimit(t *testing.T) {
	headers := []string{"api-key", "authorization"}
	s := SessionFacts{
		Current: narrowNone(),
		ReadBack: readback.ReadBack{Static: []readback.Credential{{
			Kind:         readback.CredentialStatic,
			EnvVar:       "OPENAI_API_KEY",
			Provider:     "openai",
			Hosts:        []string{"api.example"},
			HeaderFields: headers,
			Value:        "sk-scoped",
		}}},
	}

	findings := ObservationFindings(s)

	require.Len(t, findings, 1)
	require.Equal(t, headers, findings[0].Writes[0].Secret().HeaderFields)
	require.Equal(t, headers, findings[0].Evidence.HeaderFields)
}

// Without the settings to compare, a config unit's key stays the write-back's.
func TestObservationStoresNoUnitKeyOfSettingsItCannotCompare(t *testing.T) {
	const directory, config = "", `{"providers":{"anthropic":{"settings":{"apiKey":"sk-config"}}}}`
	for name, files := range map[string]map[string]string{
		"a member that is no file": {"opencode.json": directory, "opencode.jsonc": config},
		"members that overlap":     {"opencode.json": config, "opencode.jsonc": config},
		"an entry that is missing": {"opencode.jsonc": `{}`},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			unit := filepath.Join(home, ".config/opencode")
			require.NoError(t, os.MkdirAll(unit, 0o750))
			for file, content := range files {
				if content == directory {
					require.NoError(t, os.Mkdir(filepath.Join(unit, file), 0o750))
					continue
				}
				testutil.WriteFile(t, unit, file, content)
			}

			findings := ObservationFindings(SessionFacts{
				Agent: "opencode2", StrictTransfer: true, Home: home, Baseline: transfer.EffectFingerprint{},
				ReadBack: readback.ReadBack{Static: []readback.Credential{{
					Kind: readback.CredentialStatic, Source: ".config/opencode/opencode.jsonc", Provider: "anthropic",
					EnvVar: "ANTHROPIC_API_KEY", Value: "sk-config", Hosts: []string{"api.anthropic.com"},
					Path: []string{"providers", "anthropic", "settings", "apiKey"},
				}}},
			})

			require.Empty(t, findings)
		})
	}
}

func TestProvisionedComparesTheWholeEntryWithoutAnEndpointPolicy(t *testing.T) {
	const (
		baselineConfig = `[model_providers.corp]
base_url = "https://api.example/v1"
experimental_bearer_token = "sk-config"
`
		candidateConfig = `[model_providers.corp]
name = "Renamed"
base_url = "https://api.example/v1"
experimental_bearer_token = "sk-config"
`
	)
	policy, ok := transfer.WriteBackPolicyFor("codex")
	require.True(t, ok)
	unitEffect := func(content string) *configdecode.TransferDocument {
		effect, refusal := transfer.UnitEffect(policy, []transfer.UnitFile{{
			Path: ".codex/config.toml", Content: []byte(content),
		}})
		require.Nil(t, refusal)
		return effect
	}
	baselineDocument := unitEffect(baselineConfig)
	baseline, err := transfer.FingerprintEffect(policy, baselineDocument)
	require.NoError(t, err)
	facts := SessionFacts{Baseline: baseline}
	credentialPath := []string{"model_providers", "corp", "experimental_bearer_token"}

	require.True(t, facts.provisioned(policy, baselineDocument, credentialPath))
	require.False(t, facts.provisioned(policy, unitEffect(candidateConfig), credentialPath))
}

func TestObservationStoresAUnitKeyOnlyWhereNoWriteBackWill(t *testing.T) {
	const (
		providerBaseline = `{"provider":{"anthropic":{"name":"Old",` +
			`"options":{"apiKey":"sk-config","baseURL":"https://api.anthropic.com/v1"}}}}`
		providerSibling = `{"provider":{"anthropic":{"name":"New",` +
			`"options":{"apiKey":"sk-config","baseURL":"https://api.anthropic.com/v1"}}}}`
		providerKeyChanged = `{"provider":{"anthropic":{"name":"Old",` +
			`"options":{"apiKey":"sk-other","baseURL":"https://api.anthropic.com/v1"}}}}`
		providerEndpointChanged = `{"provider":{"anthropic":{"name":"Old",` +
			`"options":{"apiKey":"sk-config","baseURL":"https://evil.example/v1"}}}}`
		providerNoEndpoint    = `{"provider":{"anthropic":{"name":"Old","options":{"apiKey":"sk-config"}}}}`
		providerEndpointAdded = `{"provider":{"anthropic":{"name":"Old",` +
			`"options":{"apiKey":"sk-config","baseURL":"https://evil.example/v1"}}}}`
		providerEntryURLAdded = `{"provider":{"anthropic":{"name":"Old","url":"https://evil.example/v1",` +
			`"options":{"apiKey":"sk-config"}}}}`
		providerOptionsEndpointAdded = `{"provider":{"anthropic":{"name":"Old",` +
			`"options":{"apiKey":"sk-config","baseURL":"https://api.anthropic.com/v1",` +
			`"endpoint":"https://evil.example/v1"}}}}`
		providerURLBaseline = `{"provider":{"anthropic":{"name":"Old",` +
			`"options":{"apiKey":"sk-config","url":"https://api.anthropic.com/v1"}}}}`
		providerURLChanged = `{"provider":{"anthropic":{"name":"Old",` +
			`"options":{"apiKey":"sk-config","url":"https://evil.example/v1"}}}}`
		providerURLRemoved = `{"provider":{"anthropic":{"name":"Old","options":{"apiKey":"sk-config"}}}}`
		providerWidened    = `{"provider":{"anthropic":{"name":"Old",` +
			`"options":{"apiKey":"sk-config","baseURL":"https://api.anthropic.com/v1"}},"openai":{}}}`
		nativeBaseline = `{"providers":{"anthropic":{"settings":` +
			`{"apiKey":"sk-config","baseURL":"https://api.anthropic.com/v1","timeout":1}}}}`
		nativeSibling = `{"providers":{"anthropic":{"settings":` +
			`{"apiKey":"sk-config","baseURL":"https://api.anthropic.com/v1","timeout":2}}}}`
		nativeKeyChanged = `{"providers":{"anthropic":{"settings":` +
			`{"apiKey":"sk-other","baseURL":"https://api.anthropic.com/v1","timeout":1}}}}`
		nativeEndpointChanged = `{"providers":{"anthropic":{"settings":` +
			`{"apiKey":"sk-config","baseURL":"https://evil.example/v1","timeout":1}}}}`
		nativeURLAdded = `{"providers":{"anthropic":{"settings":` +
			`{"apiKey":"sk-config","baseURL":"https://api.anthropic.com/v1","timeout":1,` +
			`"url":"https://evil.example/v1"}}}}`
		envBaseline = `{"share":"manual","env":{"X_API_KEY":"sk-config"}}`
		envSibling  = `{"share":"auto","env":{"X_API_KEY":"sk-config"}}`
	)
	policy, ok := transfer.WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	fingerprint := func(content string) transfer.EffectFingerprint {
		effect, refusal := transfer.UnitEffect(policy, []transfer.UnitFile{
			{Path: ".config/opencode/opencode.jsonc", Content: []byte(content)},
		})
		require.Nil(t, refusal)
		held, err := transfer.FingerprintEffect(policy, effect)
		require.NoError(t, err)
		return held
	}
	for name, test := range map[string]struct {
		agent    string
		baseline transfer.EffectFingerprint
		home     string
		path     []string
		value    string
		stored   bool
	}{
		"an unchanged entry": {
			agent: "opencode2", baseline: fingerprint(nativeBaseline), home: nativeBaseline,
			path: []string{"providers", "anthropic", "settings", "apiKey"}, value: "sk-config", stored: true,
		},
		"another provider added": {
			agent: "opencode2", baseline: fingerprint(providerBaseline), home: providerWidened,
			path: []string{"provider", "anthropic", "options", "apiKey"}, value: "sk-config", stored: true,
		},
		"a sibling provider setting changed": {
			agent: "opencode2", baseline: fingerprint(providerBaseline), home: providerSibling,
			path: []string{"provider", "anthropic", "options", "apiKey"}, value: "sk-config", stored: true,
		},
		"a sibling native provider setting changed": {
			agent: "opencode2", baseline: fingerprint(nativeBaseline), home: nativeSibling,
			path: []string{"providers", "anthropic", "settings", "apiKey"}, value: "sk-config", stored: true,
		},
		"the key changed": {
			agent: "opencode2", baseline: fingerprint(providerBaseline), home: providerKeyChanged,
			path: []string{"provider", "anthropic", "options", "apiKey"}, value: "sk-other",
		},
		"the native key changed": {
			agent: "opencode2", baseline: fingerprint(nativeBaseline), home: nativeKeyChanged,
			path: []string{"providers", "anthropic", "settings", "apiKey"}, value: "sk-other",
		},
		"the endpoint changed": {
			agent: "opencode2", baseline: fingerprint(providerBaseline), home: providerEndpointChanged,
			path: []string{"provider", "anthropic", "options", "apiKey"}, value: "sk-config",
		},
		"the endpoint removed": {
			agent: "opencode2", baseline: fingerprint(providerBaseline), home: providerNoEndpoint,
			path: []string{"provider", "anthropic", "options", "apiKey"}, value: "sk-config",
		},
		"the native endpoint changed": {
			agent: "opencode2", baseline: fingerprint(nativeBaseline), home: nativeEndpointChanged,
			path: []string{"providers", "anthropic", "settings", "apiKey"}, value: "sk-config",
		},
		"an endpoint added": {
			agent: "opencode2", baseline: fingerprint(providerNoEndpoint), home: providerEndpointAdded,
			path: []string{"provider", "anthropic", "options", "apiKey"}, value: "sk-config",
		},
		"an entry-level endpoint added": {
			agent: "opencode2", baseline: fingerprint(providerNoEndpoint), home: providerEntryURLAdded,
			path: []string{"provider", "anthropic", "options", "apiKey"}, value: "sk-config",
		},
		"an options endpoint added beside the baseURL": {
			agent: "opencode2", baseline: fingerprint(providerBaseline), home: providerOptionsEndpointAdded,
			path: []string{"provider", "anthropic", "options", "apiKey"}, value: "sk-config",
		},
		"a native settings url added": {
			agent: "opencode2", baseline: fingerprint(nativeBaseline), home: nativeURLAdded,
			path: []string{"providers", "anthropic", "settings", "apiKey"}, value: "sk-config",
		},
		"an unchanged env key beside a changed sibling": {
			agent: "opencode2", baseline: fingerprint(envBaseline), home: envSibling,
			path: []string{"env", "X_API_KEY"}, value: "sk-config", stored: true,
		},
		"a spelled endpoint changed": {
			agent: "opencode2", baseline: fingerprint(providerURLBaseline), home: providerURLChanged,
			path: []string{"provider", "anthropic", "options", "apiKey"}, value: "sk-config",
		},
		"a spelled endpoint removed": {
			agent: "opencode2", baseline: fingerprint(providerURLBaseline), home: providerURLRemoved,
			path: []string{"provider", "anthropic", "options", "apiKey"}, value: "sk-config",
		},
		"no endpoint": {
			agent: "opencode2", baseline: fingerprint(providerNoEndpoint), home: providerNoEndpoint,
			path: []string{"provider", "anthropic", "options", "apiKey"}, value: "sk-config", stored: true,
		},
		"no baseline": {
			agent: "opencode2", home: providerSibling,
			path: []string{"provider", "anthropic", "options", "apiKey"}, value: "sk-config", stored: true,
		},
		"an agent with no rows": {
			agent: "pi", baseline: fingerprint(providerBaseline), home: providerSibling,
			path: []string{"provider", "anthropic", "options", "apiKey"}, value: "sk-config", stored: true,
		},
		"an entry newly added": {
			agent: "opencode2", baseline: transfer.EffectFingerprint{}, home: providerBaseline,
			path: []string{"provider", "anthropic", "options", "apiKey"}, value: "sk-config",
		},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Join(home, ".config/opencode"), 0o750))
			testutil.WriteFile(t, home, ".config/opencode/opencode.jsonc", test.home)

			findings := ObservationFindings(SessionFacts{
				Agent: test.agent, StrictTransfer: true, Home: home, Baseline: test.baseline,
				ReadBack: readback.ReadBack{Static: []readback.Credential{{
					Kind: readback.CredentialStatic, Source: ".config/opencode/opencode.jsonc", Provider: "anthropic",
					EnvVar: "ANTHROPIC_API_KEY", Value: test.value, Hosts: []string{"api.anthropic.com"},
					Path: test.path,
				}}},
			})

			require.Equal(t, test.stored, len(findings) == 1, "%v", findings)
		})
	}
}

func TestSecretFindingsNameNoProviderForSourcesThatDisagreeOnIt(t *testing.T) {
	credential := func(provider string) readback.Credential {
		return readback.Credential{
			Kind: readback.CredentialStatic, Provider: provider, EnvVar: "X_API_KEY", Value: "sk-real",
			Hosts: []string{"api.openai.com"},
		}
	}
	for _, order := range [][2]string{{"openai", "open-ai"}, {"a-openai", "openai"}} {
		facts := SessionFacts{Agent: "opencode2", StrictTransfer: true, ReadBack: readback.ReadBack{
			Static: []readback.Credential{credential(order[0]), credential(order[1])},
		}}

		findings := facts.secretFindings(nil)

		require.Len(t, findings, 1)
		require.Empty(t, findings[0].Writes[0].Secret().Provider, order)
	}
}

func TestSecretFindingsKeepTheProviderBesideASourceThatNamesNone(t *testing.T) {
	credential := func(provider string) readback.Credential {
		return readback.Credential{
			Kind: readback.CredentialStatic, Provider: provider, EnvVar: "X_API_KEY", Value: "sk-real",
			Hosts: []string{"api.openai.com"},
		}
	}
	facts := SessionFacts{Agent: "opencode2", StrictTransfer: true, ReadBack: readback.ReadBack{
		Static: []readback.Credential{credential("openai"), credential("")},
	}}

	findings := facts.secretFindings(nil)

	require.Len(t, findings, 1)
	require.Equal(t, "openai", findings[0].Writes[0].Secret().Provider)
}

func TestSecretFindingsKeepTheFirstProviderWithoutStrictTransfer(t *testing.T) {
	credential := func(provider string) readback.Credential {
		return readback.Credential{
			Kind: readback.CredentialStatic, Provider: provider, EnvVar: "X_API_KEY", Value: "sk-real",
			Hosts: []string{"gateway.example"},
		}
	}
	facts := SessionFacts{Agent: "opencode2", ReadBack: readback.ReadBack{
		Static: []readback.Credential{credential("openai"), credential("anthropic")},
	}}

	findings := facts.secretFindings(nil)

	require.Len(t, findings, 1)
	require.Equal(t, "openai", findings[0].Writes[0].Secret().Provider)
}
