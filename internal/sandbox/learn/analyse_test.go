package learn

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/hostlock"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/channel"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/learnapply"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// findingsOf derives the analysis's findings, which must not fail.
func findingsOf(t *testing.T, analysis Analysis, logger termio.Logger) []analyser.Finding {
	t.Helper()
	findings, err := analysis.Findings(logger)
	require.NoError(t, err)
	return findings
}

// networkFinding returns the network finding from findings, or nil.
func networkFinding(findings []analyser.Finding) *analyser.Finding {
	for i := range findings {
		if findings[i].Kind == analyser.KindObservation && findings[i].Evidence.Channel == "proxy" {
			return &findings[i]
		}
	}
	return nil
}

func egressAllowOf(t *testing.T, finding analyser.Finding) []string {
	t.Helper()
	for _, write := range finding.Writes {
		if setting := write.ConfigKey(); setting != nil && strings.HasSuffix(setting.Key, "network.egress-allow") {
			allow, ok := setting.Value.([]string)
			if !ok {
				t.Fatalf("egress-allow value = %#v, want []string", setting.Value)
			}
			return allow
		}
	}
	t.Fatal("the network finding carries no egress-allow write")
	return nil
}

// TestFindingsNetworkDiffUsesCurrentNotOverlay pins the never-widen diff: the
// proposed allow set is the pre-overlay Current policy unioned with the used
// destinations, never the channel overlay's proxy address or upstream CA.
func TestFindingsNetworkDiffUsesCurrentNotOverlay(t *testing.T) {
	analysis := Analysis{
		Current: network.Policy{
			Profiles:    []network.Profile{network.ProfileNone},
			EgressAllow: []string{"existing.example.com"},
		},
		Observation: channel.Observation{Destinations: []channel.Destination{
			{Host: "api.example.com", Protocol: "https", Success: true, Count: 2},
		}},
	}

	finding := networkFinding(findingsOf(t, analysis, nil))
	if finding == nil {
		t.Fatal("no network finding, want one")
	}
	want := []string{"api.example.com", "existing.example.com"}
	if got := egressAllowOf(t, *finding); !slices.Equal(got, want) {
		t.Errorf("egress-allow = %v, want %v", got, want)
	}
}

// TestFindingsLockKeepsTheSessionAgentsLoginHosts pins that the analysis passes
// its agent on, so the lock keeps the hosts that agent's login renews at.
func TestFindingsLockKeepsTheSessionAgentsLoginHosts(t *testing.T) {
	analysis := Analysis{
		Agent: "codex",
		ReadBack: readback.ReadBack{Login: []readback.Credential{
			{Kind: readback.CredentialLogin, Source: ".codex/auth.json", Provider: "codex"},
		}},
		Observation: channel.Observation{Destinations: []channel.Destination{
			{Host: "chatgpt.com", Protocol: "https", Success: true, Count: 2},
		}},
	}

	finding := networkFinding(findingsOf(t, analysis, nil))
	if finding == nil {
		t.Fatal("no network finding, want one")
	}
	want := []string{"auth.openai.com", "chatgpt.com"}
	if got := egressAllowOf(t, *finding); !slices.Equal(got, want) {
		t.Errorf("egress-allow = %v, want %v", got, want)
	}
	for _, write := range finding.Writes {
		if setting := write.ConfigKey(); setting == nil || !strings.HasPrefix(setting.Key, "agents.codex.network.") {
			t.Errorf("write %+v is not codex's own lock", write)
		}
	}
}

// TestFindingsPassTheStrictSwitchToTheSecretFindings pins that a strict codex
// secret says how the launcher config has to name it.
func TestFindingsPassTheStrictSwitchToTheSecretFindings(t *testing.T) {
	analysis := Analysis{
		Agent: "codex", StrictTransfer: true,
		ReadBack: readback.ReadBack{Static: []readback.Credential{{
			Kind: readback.CredentialStatic, Source: ".codex/config.toml", Provider: "corp",
			EnvVar: "CORP_API_KEY", Value: "v", Hosts: []string{"api.example.com"},
			Path: []string{"model_providers", "corp", "experimental_bearer_token"},
		}}},
	}

	findings := findingsOf(t, analysis, nil)

	require.Len(t, findings, 1)
	require.Contains(t, findings[0].Writes[0].Text, `env_key = "CORP_API_KEY"`)
}

// TestFindingsSecretFromConfigEntryFallback pins the config-entry attribution
// fallback: a static credential with no channel attribution is scoped to the
// endpoint its config entry names (readback.Credential.Hosts).
func TestFindingsSecretFromConfigEntryFallback(t *testing.T) {
	analysis := Analysis{
		ReadBack: readback.ReadBack{Static: []readback.Credential{
			{
				Kind:     readback.CredentialStatic,
				Provider: "openai",
				EnvVar:   "OPENAI_API_KEY",
				Hosts:    []string{"api.openai.com"},
				Value:    "sk-secret",
			},
		}},
	}

	findings := findingsOf(t, analysis, nil)
	if len(findings) != 1 {
		t.Fatalf("findings = %+v, want one secret finding", findings)
	}
	write := findings[0].Writes[0]
	if write.Secret() == nil {
		t.Fatal("the finding carries no secret write")
	}
	if diff := cmp.Diff([]string{"api.openai.com"}, write.Secret().Hosts, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("secret hosts = %v, want [api.openai.com] (-want +got):\n%s", write.Secret().Hosts, diff)
	}
}

// TestFindingsNoHostNoSecret pins that an unattributable static credential
// yields no finding: no host means no migration.
func TestFindingsNoHostNoSecret(t *testing.T) {
	analysis := Analysis{
		ReadBack: readback.ReadBack{Static: []readback.Credential{
			{Kind: readback.CredentialStatic, EnvVar: "OPENAI_API_KEY", Value: "sk-secret"},
		}},
	}

	if findings := findingsOf(t, analysis, nil); len(findings) != 0 {
		t.Errorf("findings = %+v, want none for an unattributable credential", findings)
	}
}

func TestSecretValueResolvesByEnvVar(t *testing.T) {
	analysis := Analysis{
		ReadBack: readback.ReadBack{Static: []readback.Credential{
			{Kind: readback.CredentialStatic, EnvVar: "OPENAI_API_KEY", Value: "sk-secret"},
		}},
	}

	value, ok := analysis.SecretValue()(analyser.SecretWrite{EnvVar: "OPENAI_API_KEY"})
	if !ok || value != "sk-secret" {
		t.Errorf("SecretValue = (%q, %v), want (sk-secret, true)", value, ok)
	}
	if _, ok := analysis.SecretValue()(analyser.SecretWrite{EnvVar: "ABSENT_KEY"}); ok {
		t.Error("an unknown env var must not resolve")
	}
}

// TestAnalysisFindingsIncludeManagedConfig pins that Findings appends the
// managed-config findings for the session's read-back: a changed, non-credential
// config file the agent authored yields a finding whose sanitized write is the
// agent config, so the after-run proposes copying it back.
func TestAnalysisFindingsIncludeManagedConfig(t *testing.T) {
	const configPath = ".config/opencode/opencode.jsonc"
	const secret = "sk-live-secret"
	home := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(home, configPath)), 0o750))
	testutil.WriteFile(t, home, configPath, `{
  "provider": { "openai": { "apiKey": "`+secret+`" } }
}
`)

	analysis := Analysis{
		Agent: "opencode2",
		Home:  home,
		ReadBack: readback.ReadBack{
			ConfigPaths: []string{configPath},
			Changed:     []string{configPath},
			Static: []readback.Credential{{
				Kind:     readback.CredentialStatic,
				Source:   configPath,
				Provider: "openai",
				EnvVar:   "OPENAI_API_KEY",
				Hosts:    []string{"api.openai.com"},
				Value:    secret,
			}},
		},
	}

	findings := findingsOf(t, analysis, nil)

	var managed *analyser.Finding
	for i := range findings {
		if len(findings[i].Writes) == 0 {
			continue
		}
		if findings[i].Writes[0].ManagedConfig() != nil {
			managed = &findings[i]
		}
	}
	if managed == nil {
		t.Fatalf("findings = %+v, want a managed-config finding", findings)
	}
	written := managed.Writes[0].ManagedConfig()
	if written.Name != "opencode.jsonc" {
		t.Errorf("managed config name = %q, want opencode.jsonc", written.Name)
	}
	placeholder := envsecret.PlaceholderFor("OPENAI_API_KEY")
	if !strings.Contains(string(written.Content), placeholder) {
		t.Errorf("managed config = %q, want the %s placeholder", written.Content, placeholder)
	}
	if strings.Contains(string(written.Content), secret) {
		t.Errorf("managed config = %q, want no secret value", written.Content)
	}
}

func TestAnalysisFindingsPassSelectedPartsToStrictWriteBack(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const configPath = ".config/opencode/opencode.jsonc"
	paths := configpaths.Get()
	home := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(home, configPath)), 0o700))
	testutil.WriteFile(t, home, configPath, `{"compaction":{"auto":true,"buffer":"2%"}}`)

	findings := findingsOf(t, Analysis{
		Agent: "opencode2", Paths: paths, Slug: "proj", Home: home, StrictTransfer: true,
		ManagedBaseline: testBaseline(t, `{}`), ManagedBaselineMembers: []string{},
		SelectedParts: &transfer.WriteBackSelection{Parts: []transfer.PartSelection{{
			Paths: [][]string{{"compaction", "buffer"}},
		}}},
	}, &termiotest.Mock{})

	var managed *analyser.ManagedConfigWrite
	for _, finding := range findings {
		for _, write := range finding.Writes {
			if config := write.ManagedConfig(); config != nil {
				managed = config
			}
		}
	}
	require.NotNil(t, managed, "the selected setting is saved through the shared Analysis path")
	require.JSONEq(t, `{"compaction":{"buffer":"2%"}}`, string(managed.Content))
	require.NotContains(t, string(managed.Content), "auto")
}

// TestFindingsMovesAQwenAuthKey drives the real qwen settings shape end to end:
// the read-back binds the top-level env key to the provider entry whose envKey
// names it, the secret finding scopes it to that endpoint, and the managed-config
// write-back substitutes the placeholder for the literal.
func TestFindingsMovesAQwenAuthKey(t *testing.T) {
	const configPath = ".qwen/settings.json"
	const secret = "sk-dashscope-inline"
	home := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(home, configPath)), 0o750))
	testutil.WriteFile(t, home, configPath, `{
		"env": {"DASHSCOPE_API_KEY": "`+secret+`"},
		"modelProviders": {"openai": [{
			"id": "qwen3-coder-plus",
			"baseUrl": "https://dashscope.aliyuncs.com/compatible-mode/v1",
			"envKey": "DASHSCOPE_API_KEY"
		}]}
	}`)

	readBack, err := readback.Read(home, "qwen-code", readback.Manifest{})
	require.NoError(t, err)

	findings := findingsOf(t, Analysis{Agent: "qwen-code", Home: home, ReadBack: readBack}, nil)

	var secretFinding, managed *analyser.Finding
	for i := range findings {
		for _, write := range findings[i].Writes {
			if write.Secret() != nil && write.Secret().EnvVar == "DASHSCOPE_API_KEY" {
				secretFinding = &findings[i]
			}
			if write.ManagedConfig() != nil {
				managed = &findings[i]
			}
		}
	}
	require.NotNil(t, secretFinding, "the bound key must be proposed as a secret")
	hosts := secretFinding.Writes[0].Secret().Hosts
	require.Equal(t, []string{"dashscope.aliyuncs.com"}, hosts)

	require.NotNil(t, managed, "the changed settings file must be written back")
	content := string(managed.Writes[0].ManagedConfig().Content)
	require.Contains(t, content, envsecret.PlaceholderFor("DASHSCOPE_API_KEY"))
	require.NotContains(t, content, secret)
}

// qwenUnboundEnvSettings is a qwen settings.json whose envKey-only provider
// entry names the top-level env key but declares no endpoint, so the read-back
// leaves the key unbound.
const qwenUnboundEnvSettings = `{
	"env": {"DASHSCOPE_API_KEY": "sk-dashscope-inline"},
	"modelProviders": {"openai": [{"id": "qwen3-coder-plus", "envKey": "DASHSCOPE_API_KEY"}]}
}`

// writeQwenUnboundEnvSettings writes qwenUnboundEnvSettings into home.
func writeQwenUnboundEnvSettings(t *testing.T, home string) {
	t.Helper()
	const configPath = ".qwen/settings.json"
	require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(home, configPath)), 0o750))
	testutil.WriteFile(t, home, configPath, qwenUnboundEnvSettings)
}

// TestFindingsRefusesAnUnboundQwenAuthKey: an envKey-only binding leaves the
// top-level env key unbound, so with no observation it yields no secret
// finding, the name is not among the proposed secrets, and the managed-config
// write-back refuses the settings file rather than copy the raw key.
func TestFindingsRefusesAnUnboundQwenAuthKey(t *testing.T) {
	home := t.TempDir()
	writeQwenUnboundEnvSettings(t, home)
	readBack, err := readback.Read(home, "qwen-code", readback.Manifest{})
	require.NoError(t, err)
	logger := &termiotest.Mock{}

	findings := findingsOf(t, Analysis{Agent: "qwen-code", Home: home, ReadBack: readBack}, logger)

	require.Empty(t, findings, "an unbound key is not proposed and its file is not copied")
	require.Contains(t, strings.Join(logger.WarnCalls, "\n"), "credential that cannot be replaced")
}

// TestFindingsMovesAnUnboundQwenAuthKeySeenOnTheWire: the same unbound key whose
// value the session was observed sending is scoped by that attribution, so the
// name is proposed, the settings file is written back, and the literal becomes
// the key's placeholder.
func TestFindingsMovesAnUnboundQwenAuthKeySeenOnTheWire(t *testing.T) {
	const secret = "sk-dashscope-inline"
	home := t.TempDir()
	writeQwenUnboundEnvSettings(t, home)
	readBack, err := readback.Read(home, "qwen-code", readback.Manifest{})
	require.NoError(t, err)
	analysis := Analysis{
		Agent:    "qwen-code",
		Home:     home,
		ReadBack: readBack,
		ConfiguredSecrets: map[string]analyser.ConfiguredSecret{
			"DASHSCOPE_API_KEY": {Value: secret, Hosts: []string{"*"}},
		},
		Observation: channel.Observation{
			Destinations: []channel.Destination{
				{Host: "dashscope.aliyuncs.com", Protocol: "https", Success: true, Count: 1},
			},
			Attribution: []channel.Attribution{
				{Host: "dashscope.aliyuncs.com", Credential: "DASHSCOPE_API_KEY", SawReal: true},
			},
		},
	}

	findings := findingsOf(t, analysis, nil)

	var secretFinding, managed *analyser.Finding
	for i := range findings {
		for _, write := range findings[i].Writes {
			if write.Secret() != nil && write.Secret().EnvVar == "DASHSCOPE_API_KEY" {
				secretFinding = &findings[i]
			}
			if write.ManagedConfig() != nil {
				managed = &findings[i]
			}
		}
	}
	require.NotNil(t, secretFinding, "an observed key must be proposed as a secret")
	require.Equal(t, []string{"dashscope.aliyuncs.com"}, secretFinding.Writes[0].Secret().Hosts)

	require.NotNil(t, managed, "the changed settings file must be written back")
	content := string(managed.Writes[0].ManagedConfig().Content)
	require.Contains(t, content, envsecret.PlaceholderFor("DASHSCOPE_API_KEY"))
	require.NotContains(t, content, secret)
}

// TestAnalyseReadsBackAndApplies pins the after-run flow: Analyse reads the home
// back, derives the findings, and hands them to the applier exactly once.
func TestAnalyseReadsBackAndApplies(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	origRead, origApply := readBack, applyFindings
	readBack = func(string, string, readback.Manifest) (readback.ReadBack, error) {
		return readback.ReadBack{}, nil
	}
	var applied []analyser.Finding
	applyFindings = func(findings []analyser.Finding, _ learnapply.ApplyOptions) []learnapply.ApplyResult {
		applied = findings
		results := make([]learnapply.ApplyResult, 0, len(findings))
		for _, finding := range findings {
			results = append(results, learnapply.ApplyResult{Finding: finding, Outcome: learnapply.OutcomeApplied})
		}
		return results
	}
	t.Cleanup(func() { readBack, applyFindings = origRead, origApply })

	analysis := Analysis{
		Slug:  "proj",
		Agent: "opencode",
		Home:  "/home/vol",
		Observation: channel.Observation{Destinations: []channel.Destination{
			{Host: "api.example.com", Protocol: "https", Success: true, Count: 3},
		}},
		Current: network.Policy{Profiles: []network.Profile{network.ProfilePublic}},
	}

	summary, err := Analyse(context.Background(), analysis, &termiotest.Mock{}, options.ModeRun, nil)
	if err != nil {
		t.Fatalf("Analyse: %v", err)
	}
	if len(applied) != 1 {
		t.Fatalf("Apply got %d findings, want 1", len(applied))
	}
	if summary.ServicesReached != 1 {
		t.Errorf("ServicesReached = %d, want 1", summary.ServicesReached)
	}
	if len(summary.Results) != 1 {
		t.Errorf("Results = %+v, want one result", summary.Results)
	}
}

// TestSummarizeDoesNotCountADeniedHostsTunnel: a host whose request was denied
// still has an accepted CONNECT tunnel; like the egress lock, the summary does
// not count it as reached.
func TestSummarizeDoesNotCountADeniedHostsTunnel(t *testing.T) {
	analysis := Analysis{Observation: channel.Observation{Destinations: []channel.Destination{
		{Host: "dead.example", Protocol: channel.ConnectProtocol, Success: true, Count: 1},
		{Host: "dead.example", Protocol: "https", Denied: true, Count: 1},
		{Host: "api.example", Protocol: "https", Success: true, Count: 1},
	}}}

	summary := summarize(analysis, nil)

	if summary.ServicesReached != 1 || len(summary.Denied) != 1 {
		t.Errorf("summary = %+v, want api.example reached and dead.example only denied", summary)
	}
}

// TestSummarizeExcludesUnverifiedTunnels: a tunnel whose every terminating
// handshake failed is not verified application use, while the egress proposal
// keeps it conservatively.
func TestSummarizeExcludesUnverifiedTunnels(t *testing.T) {
	analysis := Analysis{Observation: channel.Observation{Destinations: []channel.Destination{
		{Host: "pinned.example", Protocol: channel.ConnectProtocol, Success: true, Count: 1, Failed: 1},
		{Host: "api.example", Protocol: "https", Success: true, Count: 1},
		{Host: "attempted.example", Protocol: "https", Success: false, Count: 1},
	}}}

	summary := summarize(analysis, nil)

	if summary.ServicesReached != 1 {
		t.Errorf("ServicesReached = %d, want only the verified request", summary.ServicesReached)
	}
}

// TestSummarizeLeavesOutAddressOnlyTunnels: a tunnel still recorded under an IP
// carried no attributable request, so it is not a service the session reached,
// matching what the egress lock proposes.
func TestSummarizeLeavesOutAddressOnlyTunnels(t *testing.T) {
	analysis := Analysis{Observation: channel.Observation{Destinations: []channel.Destination{
		{Host: "160.79.104.10", IP: "160.79.104.10", Protocol: channel.ConnectProtocol, Success: true, Count: 1},
		{Host: "api.example", Protocol: "https", Success: true, Count: 1},
	}}}

	summary := summarize(analysis, nil)

	if summary.ServicesReached != 1 {
		t.Errorf("ServicesReached = %d, want 1 (the address-only tunnel is not a service)", summary.ServicesReached)
	}
}

// TestSummarizeCountsServicesDeniedAndKeys pins summarize's counting: a blank
// host is skipped even when denied (it must not reach the Denied note), a denied
// destination lands in Denied (never ServicesReached), a successful one in
// ServicesReached, and KeysUsed counts only applied, non-removing static-secret
// writes — a skipped finding and a removal do not count, and a non-secret write
// never does.
func TestSummarizeCountsServicesDeniedAndKeys(t *testing.T) {
	analysis := Analysis{Observation: channel.Observation{Destinations: []channel.Destination{
		{Host: "", Denied: true},
		{Host: "denied.example", Denied: true},
		{Host: "blocked.example", Denied: true},
		{Host: "ok.example", Success: true},
	}}}
	results := []learnapply.ApplyResult{
		{
			Outcome: learnapply.OutcomeSkipped,
			Finding: analyser.Finding{Writes: []analyser.Write{
				{Action: &analyser.SecretWrite{EnvVar: "SKIPPED_KEY"}},
			}},
		},
		{
			Outcome: learnapply.OutcomeApplied,
			Finding: analyser.Finding{Writes: []analyser.Write{
				{Action: &analyser.ConfigKeyWrite{Key: "network.egress-allow"}},
				{Action: &analyser.SecretWrite{EnvVar: "OPENAI_API_KEY"}},
				{Action: &analyser.SecretWrite{EnvVar: "REMOVED_KEY", Remove: true}},
			}},
		},
	}

	summary := summarize(analysis, results)

	if summary.ServicesReached != 1 {
		t.Errorf("ServicesReached = %d, want 1 (the blank host is skipped)", summary.ServicesReached)
	}
	if diff := cmp.Diff([]string{"blocked.example", "denied.example"}, summary.Denied); diff != "" {
		t.Errorf(
			"Denied = %v, want %v sorted (-want +got):\n%s",
			summary.Denied,
			[]string{"blocked.example", "denied.example"},
			diff,
		)
	}
	if summary.KeysUsed != 1 {
		t.Errorf("KeysUsed = %d, want 1 (only the applied, non-removing secret)", summary.KeysUsed)
	}
	if len(summary.Results) != len(results) {
		t.Errorf("Results = %+v, want the results passed through", summary.Results)
	}
}

// TestSecretValueEmptyValueDoesNotResolve pins that a matched credential with an
// empty value does not resolve: a static write must never be applied with a
// blank secret.
func TestSecretValueEmptyValueDoesNotResolve(t *testing.T) {
	analysis := Analysis{
		ReadBack: readback.ReadBack{Static: []readback.Credential{
			{Kind: readback.CredentialStatic, EnvVar: "EMPTY_KEY", Value: ""},
		}},
	}

	value, ok := analysis.SecretValue()(analyser.SecretWrite{EnvVar: "EMPTY_KEY"})
	if ok || value != "" {
		t.Errorf("SecretValue = (%q, %v), want (\"\", false) for an empty value", value, ok)
	}
}

// TestSecretValuePrefersANonEmptyCredential pins that SecretValue resolves the
// first same-env-var credential that carries a value, skipping an earlier empty
// one, and still reports no value when every match is empty.
func TestSecretValuePrefersANonEmptyCredential(t *testing.T) {
	analysis := Analysis{
		ReadBack: readback.ReadBack{Static: []readback.Credential{
			{Kind: readback.CredentialStatic, EnvVar: "OPENAI_API_KEY", Value: ""},
			{Kind: readback.CredentialStatic, EnvVar: "OPENAI_API_KEY", Value: "sk-real"},
		}},
	}

	value, ok := analysis.SecretValue()(analyser.SecretWrite{EnvVar: "OPENAI_API_KEY"})
	if !ok || value != "sk-real" {
		t.Errorf("SecretValue = (%q, %v), want (sk-real, true) past the empty source", value, ok)
	}

	allEmpty := Analysis{
		ReadBack: readback.ReadBack{Static: []readback.Credential{
			{Kind: readback.CredentialStatic, EnvVar: "OPENAI_API_KEY", Value: ""},
			{Kind: readback.CredentialStatic, EnvVar: "OPENAI_API_KEY", Value: ""},
		}},
	}
	if value, ok := allEmpty.SecretValue()(analyser.SecretWrite{EnvVar: "OPENAI_API_KEY"}); ok || value != "" {
		t.Errorf("SecretValue = (%q, %v), want (\"\", false) when every match is empty", value, ok)
	}
}

// TestAnalyseDerivesSecretFindingFromReadBack pins that Analyse threads the
// read-back it just read into the findings: a static credential with hosts must
// yield the derived secret finding. If the assignment were dropped the findings
// would derive from a zero ReadBack and none would appear.
func TestAnalyseDerivesSecretFindingFromReadBack(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	origRead, origApply := readBack, applyFindings
	readBack = func(string, string, readback.Manifest) (readback.ReadBack, error) {
		return readback.ReadBack{Static: []readback.Credential{
			{
				Kind:     readback.CredentialStatic,
				Provider: "openai",
				EnvVar:   "OPENAI_API_KEY",
				Hosts:    []string{"api.openai.com"},
				Value:    "sk-secret",
			},
		}}, nil
	}
	var applied []analyser.Finding
	applyFindings = func(findings []analyser.Finding, _ learnapply.ApplyOptions) []learnapply.ApplyResult {
		applied = findings
		return nil
	}
	t.Cleanup(func() { readBack, applyFindings = origRead, origApply })

	_, err := Analyse(context.Background(), Analysis{
		Slug:  "proj",
		Agent: "opencode",
		Home:  "/home/vol",
	}, &termiotest.Mock{}, options.ModeRun, nil)
	if err != nil {
		t.Fatalf("Analyse: %v", err)
	}
	if len(applied) != 1 {
		t.Fatalf("applied findings = %+v, want the derived secret finding", applied)
	}
	if applied[0].Writes[0].Secret() == nil || applied[0].Writes[0].Secret().EnvVar != "OPENAI_API_KEY" {
		t.Errorf("finding = %+v, want the OPENAI_API_KEY secret write", applied[0])
	}
}

// TestSecretValueResolvesAnExposedLoginKey pins that a key a harness's login
// stored in plain text resolves for the secret it moves into, skipping an
// exposed key of another env var and one without a value.
func TestSecretValueResolvesAnExposedLoginKey(t *testing.T) {
	analysis := Analysis{
		ReadBack: readback.ReadBack{Exposed: []readback.ExposedKey{
			{EnvVar: "ANTHROPIC_API_KEY", Value: "sk-ant"},
			{EnvVar: "OPENAI_API_KEY", Value: ""},
			{EnvVar: "OPENAI_API_KEY", Value: "sk-proj"},
		}},
	}

	value, ok := analysis.SecretValue()(analyser.SecretWrite{EnvVar: "OPENAI_API_KEY"})
	if !ok || value != "sk-proj" {
		t.Errorf("SecretValue = (%q, %v), want (sk-proj, true)", value, ok)
	}
}

// TestAnalyseCarriesTheUndeterminedSources pins that the summary names the
// read-back sources the session could not determine, so the after-run reports
// them instead of finishing as if the read-back were complete.
func TestAnalyseCarriesTheUndeterminedSources(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	origRead, origApply := readBack, applyFindings
	//exhaustruct:ignore // only the undetermined sources matter
	readBack = func(string, string, readback.Manifest) (readback.ReadBack, error) {
		return readback.ReadBack{Unreadable: []string{".kimi-code/credentials/*.json"}}, nil
	}
	applyFindings = func([]analyser.Finding, learnapply.ApplyOptions) []learnapply.ApplyResult { return nil }
	t.Cleanup(func() { readBack, applyFindings = origRead, origApply })

	//exhaustruct:ignore // a read-back-only analysis
	summary, err := Analyse(context.Background(), Analysis{Agent: "kimi-code", Home: "/home/vol"},
		&termiotest.Mock{}, options.ModeRun, nil)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{".kimi-code/credentials/*.json"}, summary.Undetermined); diff != "" {
		t.Errorf(
			"Undetermined = %v, want %v (-want +got):\n%s",
			summary.Undetermined,
			[]string{".kimi-code/credentials/*.json"},
			diff,
		)
	}
}

// TestAnalyseFailsTheStrictAnalysisWithoutTheBaselineLock pins that a lock it
// cannot take fails the analysis, which a replayed session retries, before the
// home is read back.
func TestAnalyseFailsTheStrictAnalysisWithoutTheBaselineLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode2"}
	require.NoError(
		t,
		os.MkdirAll(filepath.Join(state.ProjectVMLockDir(key), managedBaselineLockName, "blocked"), 0o700),
	)
	origRead := readBack
	t.Cleanup(func() { readBack = origRead })
	readBack = func(string, string, readback.Manifest) (readback.ReadBack, error) {
		t.Fatal("the home is not read back")
		return readback.ReadBack{}, nil
	}

	//exhaustruct:ignore // only the lock matters
	_, err := Analyse(context.Background(), Analysis{Key: key, Agent: "opencode2", StrictTransfer: true},
		&termiotest.Mock{}, options.ModeRun, nil)

	require.ErrorContains(t, err, "lock the managed config baseline")
	var cause syscall.Errno
	require.ErrorAs(t, err, &cause)
}

func TestDerivedFindingsCarryTheBaselineMembersAndHeldPaths(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode2"}
	pattern, err := keypattern.Compile("compaction.**")
	require.NoError(t, err)
	require.NoError(t, (&Run{}).RecordManagedBaseline(key, map[string][]byte{
		provisionedPath: []byte(`{"compaction":{"auto":true}}`),
	}, true, drawGeneration(t, key), opencode2WriteBack(t), []keypattern.Pattern{pattern}))
	origRead, origApply := readBack, applyFindings
	t.Cleanup(func() { readBack, applyFindings = origRead, origApply })
	readBack = func(string, string, readback.Manifest) (readback.ReadBack, error) { return readback.ReadBack{}, nil }

	//exhaustruct:ignore // only the key, agent, and strict transfer matter
	analysis, _, err := Analysis{Key: key, Agent: "opencode2", Paths: configpaths.Get(), StrictTransfer: true}.
		derivedFindings(context.Background(), &termiotest.Mock{})

	require.NoError(t, err)
	require.Equal(t, []string{".config/opencode/opencode.jsonc"}, analysis.ManagedBaselineMembers)
	require.Len(t, analysis.ManagedBaselineHeld, 2)
}

func TestAnalyseWithoutTheStrictTransferDoesNotWaitForTheBaselineLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode2"}
	release, err := hostlock.AcquireExclusive(state.ProjectVMLockDir(key), managedBaselineLockName)
	require.NoError(t, err)
	defer release()
	origRead, origApply := readBack, applyFindings
	t.Cleanup(func() { readBack, applyFindings = origRead, origApply })
	readBack = func(string, string, readback.Manifest) (readback.ReadBack, error) { return readback.ReadBack{}, nil }
	applyFindings = func([]analyser.Finding, learnapply.ApplyOptions) []learnapply.ApplyResult { return nil }

	done := make(chan error, 1)
	go func() {
		//exhaustruct:ignore // a heuristic review
		_, err := Analyse(context.Background(), Analysis{Key: key, Agent: "opencode2"}, &termiotest.Mock{},
			options.ModeRun, nil)
		done <- err
	}()

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("a heuristic review waits for the baseline lock")
	}
}

func TestAppliedSecretCountCountsOnlyAppliedStaticSecretWrites(t *testing.T) {
	secretFinding := func(remove bool) analyser.Finding {
		//exhaustruct:ignore // only the writes are read
		return analyser.Finding{Writes: []analyser.Write{
			{
				Action: &analyser.SecretWrite{EnvVar: "A_KEY", Remove: remove},
			}, //exhaustruct:ignore // only the action is read
			{Action: &analyser.ConfigKeyWrite{}}, //exhaustruct:ignore // not a secret
		}}
	}
	results := []learnapply.ApplyResult{
		{
			Finding: secretFinding(false),
			Outcome: learnapply.OutcomeApplied,
		}, //exhaustruct:ignore // outcome and finding only
		{
			Finding: secretFinding(false),
			Outcome: learnapply.OutcomeDeclined,
		}, //exhaustruct:ignore // outcome and finding only
		{
			Finding: secretFinding(false),
			Outcome: learnapply.OutcomeFailed,
		}, //exhaustruct:ignore // outcome and finding only
		{
			Finding: secretFinding(true),
			Outcome: learnapply.OutcomeApplied,
		}, //exhaustruct:ignore // a removal is not a saved secret
	}

	require.Equal(t, 1, appliedSecretCount(results))
}

func TestFindingsCarryTheHostConfigSwitchToTheManagedConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome, err := paths.UserHomeDir()
	require.NoError(t, err)
	hostDir := filepath.Join(hostHome, ".config", "opencode")
	require.NoError(t, os.MkdirAll(hostDir, 0o700))
	testutil.WriteFile(t, hostDir, "opencode.json", `{"share":"manual"}`)
	home := t.TempDir()
	vmDir := filepath.Join(home, ".config", "opencode")
	require.NoError(t, os.MkdirAll(vmDir, 0o700))
	testutil.WriteFile(t, vmDir, "opencode.jsonc", `{"compaction":{"buffer":"2%"}}`)
	for _, provision := range []bool{true, false} {
		ui := &termiotest.Mock{}
		//exhaustruct:ignore // only the managed config is derived
		findings, err := Analysis{
			Agent: "opencode2", Paths: paths, Slug: "proj", Home: home, StrictTransfer: true,
			ManagedBaseline: testBaseline(t, `{}`), ManagedBaselineMembers: []string{},
			ProvisionHostConfig: provision,
		}.Findings(ui)

		require.NoError(t, err)
		require.Equal(t, !provision, slices.ContainsFunc(findings, func(finding analyser.Finding) bool {
			return slices.ContainsFunc(finding.Writes, func(write analyser.Write) bool {
				return write.ManagedConfig() != nil
			})
		}), "provision-host-config=%v: %v", provision, ui.WarnCalls)
	}
}
