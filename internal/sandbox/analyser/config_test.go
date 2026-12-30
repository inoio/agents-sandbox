package analyser

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/modelsdev"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// configFacts builds the harden facts over a fresh mock config tree, with the
// ordered scopes and a test logger.
func configFacts(t *testing.T, cfg *viperconfig.Config) ConfigFacts {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	if cfg == nil {
		cfg = &viperconfig.Config{}
	}
	return ConfigFacts{
		Paths:  paths,
		Slug:   testSlug,
		Config: cfg,
		Scopes: configpaths.ConfigScopes(paths, testSlug),
		Logger: &termiotest.Mock{},
	}
}

// writeSecretFile writes a scope's env.secret.yaml.
func writeSecretFile(t *testing.T, dir, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o750))
	testutil.WriteFile(t, dir, configpaths.EnvSecretFileName+".yaml", content)
}

// tightFile restricts a scope's env.secret.yaml to 0600, so a finding test that
// only cares about secrets or the network posture is not also reporting C5.
func tightFile(t *testing.T, dir string) {
	t.Helper()
	require.NoError(t, os.Chmod(filepath.Join(dir, configpaths.EnvSecretFileName+".yaml"), 0o600))
}

// findingWithSecretFor returns the finding carrying a secret write for envVar.
func findingWithSecretFor(t *testing.T, findings []Finding, envVar string) Finding {
	t.Helper()
	for _, finding := range findings {
		for _, write := range finding.Writes {
			if write.Secret() != nil && write.Secret().EnvVar == envVar {
				return finding
			}
		}
	}
	t.Fatalf("no finding carries a secret write for %s: %+v", envVar, findings)
	return Finding{}
}

// secretWriteFor returns the finding's secret write with the given removal state.
func secretWriteFor(t *testing.T, finding Finding, remove bool) Write {
	t.Helper()
	for _, write := range finding.Writes {
		if write.Secret() != nil && write.Secret().Remove == remove {
			return write
		}
	}
	t.Fatalf("finding has no secret write with remove=%v: %+v", remove, finding)
	return Write{}
}

// referenceWrite returns the finding's declarative reference write.
func referenceWrite(t *testing.T, finding Finding) Write {
	t.Helper()
	for _, write := range finding.Writes {
		if write.Reference() != nil {
			return write
		}
	}
	t.Fatalf("finding has no reference write: %+v", finding)
	return Write{}
}

// configWriteFor returns the first write proposing key.
func configWriteFor(t *testing.T, findings []Finding, key string) Write {
	t.Helper()
	for _, finding := range findings {
		for _, write := range finding.Writes {
			if keyOf(write) == key {
				return write
			}
		}
	}
	t.Fatalf("no finding proposes a %s write: %+v", key, findings)
	return Write{}
}

// findingWithSummaryContaining returns the finding whose evidence summary
// contains substring.
func findingWithSummaryContaining(t *testing.T, findings []Finding, substring string) Finding {
	t.Helper()
	for _, finding := range findings {
		if strings.Contains(finding.Evidence.Summary, substring) {
			return finding
		}
	}
	t.Fatalf("no finding's summary contains %q: %+v", substring, findings)
	return Finding{}
}

// fileModeFinding returns the finding proposing a file-mode write.
func fileModeFinding(t *testing.T, findings []Finding) Finding {
	t.Helper()
	for _, finding := range findings {
		for _, write := range finding.Writes {
			if fileModeOf(write) != nil {
				return finding
			}
		}
	}
	t.Fatalf("no finding proposes a file-mode write: %+v", findings)
	return Finding{}
}

// isSubset reports whether every entry of subset is in superset.
func isSubset(subset, superset []string) bool {
	for _, entry := range subset {
		if !slices.Contains(superset, entry) {
			return false
		}
	}
	return true
}

// TestConfigFindingsMovesAProjectSecret pins C1: a secret committed in the
// project scope yields one finding whose two writes remove it from the project
// file and add it at the per-slug user scope, with the rotation warning.
func TestConfigFindingsMovesAProjectSecret(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{})
	writeSecretFile(t, f.Paths.ProjectConfigDir(), "OPENAI_API_KEY:\n  value: sk-project\n  host: api.openai.com\n")

	findings := ConfigFindings(f)

	finding := findingWithSecretFor(t, findings, "OPENAI_API_KEY")
	require.Len(t, finding.Writes, 2)

	remove := secretWriteFor(t, finding, true)
	require.Equal(t, ScopeProject, remove.Scope)
	require.Equal(t, []string{"api.openai.com"}, remove.Secret().Hosts)
	require.Contains(t, remove.Text, "git history")
	require.Contains(t, remove.Text, "rotate")

	add := secretWriteFor(t, finding, false)
	require.Equal(t, ScopePerSlugUser, add.Scope)
	require.Equal(t, []string{"api.openai.com"}, add.Secret().Hosts)
}

// TestConfigFindingsDropsDangerousFlagWithHosts pins C2: a secret that allows
// any host and declares a host is rewritten without the flag.
func TestConfigFindingsDropsDangerousFlagWithHosts(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{})
	writeSecretFile(t, f.Paths.UserSlugConfigDir(testSlug),
		"CUSTOM_TOKEN:\n  value: sk-dangerous\n  host: api.example\n  allow_any_host_dangerous: true\n")

	findings := ConfigFindings(f)

	finding := findingWithSecretFor(t, findings, "CUSTOM_TOKEN")
	write := secretWriteFor(t, finding, false)
	require.Equal(t, ScopePerSlugUser, write.Scope)
	require.Equal(t, []string{"api.example"}, write.Secret().Hosts)
	require.Contains(t, write.Text, "allow_any_host_dangerous")
}

// TestConfigFindingsKeepsThePlaceholderItRewrites pins that the C1 move and the
// C2 narrowing carry the parsed spec's placeholder, so the applier rewrites the
// declaration with the placeholder the agent config already sends.
func TestConfigFindingsKeepsThePlaceholderItRewrites(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{})
	writeSecretFile(t, f.Paths.ProjectConfigDir(),
		"PROJECT_KEY:\n  value: sk-project\n  host: api.widget.example\n  placeholder: msb-project\n")
	writeSecretFile(t, f.Paths.UserSlugConfigDir(testSlug),
		"CUSTOM_TOKEN:\n  value: sk-dangerous\n  host: api.example\n  placeholder: msb-custom\n"+
			"  allow_any_host_dangerous: true\n")

	findings := ConfigFindings(f)

	move := findingWithSecretFor(t, findings, "PROJECT_KEY")
	add := secretWriteFor(t, move, false)
	require.Equal(t, "msb-project", add.Secret().Placeholder)
	require.Empty(t, secretWriteFor(t, move, true).Secret().Placeholder,
		"the removal write carries no placeholder")

	narrow := findingWithSecretFor(t, findings, "CUSTOM_TOKEN")
	require.Equal(t, "msb-custom", secretWriteFor(t, narrow, false).Secret().Placeholder)
}

// TestConfigFindingsReportsDangerousWithoutHosts pins C2's foot-gun: a
// dangerous secret with no host has nothing to narrow to, so it is reported and
// proposes no write.
func TestConfigFindingsReportsDangerousWithoutHosts(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{})
	writeSecretFile(t, f.Paths.UserSlugConfigDir(testSlug),
		"CUSTOM_TOKEN:\n  value: sk-dangerous\n  allow_any_host_dangerous: true\n")

	findings := ConfigFindings(f)

	finding := findingWithSummaryContaining(t, findings, "CUSTOM_TOKEN")
	require.Empty(t, finding.Writes, "a dangerous secret with no host is reported, not written")
}

// TestConfigFindingsNarrowsBroadProfile pins C3: a broad profile with a
// non-empty allow list is narrowed to none, kept at the per-slug scope, and the
// allow list is left untouched.
func TestConfigFindingsNarrowsBroadProfile(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Network: network.Policy{
		Profiles:    []network.Profile{network.ProfilePublic},
		EgressAllow: []string{"api.example"},
	}})

	findings := ConfigFindings(f)

	profile := configWriteFor(t, findings, "network.profile")
	require.Equal(t, ScopePerSlugUser, profile.Scope)
	require.Equal(t, network.ProfileNone.String(), profile.ConfigKey().Value)
	for _, finding := range findings {
		for _, write := range finding.Writes {
			require.NotEqual(t, "network.egress-allow", keyOf(write),
				"narrowing the profile keeps the allow list; it does not rewrite it")
		}
	}

	t.Run("the project layer owns the key", func(t *testing.T) {
		pf := configFacts(t, &viperconfig.Config{Network: network.Policy{
			Profiles:    []network.Profile{network.ProfilePublic},
			EgressAllow: []string{"api.example"},
		}})
		testutil.WriteFile(t, pf.Paths.ProjectConfigDir(), "config.yaml", "network:\n  profile: public\n")

		findings := ConfigFindings(pf)

		profile := configWriteFor(t, findings, "network.profile")
		require.Equal(t, ScopeProject, profile.Scope,
			"a key the project layer owns is narrowed in the project scope")
	})
}

// TestConfigFindingsEmptyAllowIsReportedNotWritten pins C3's foot-gun: a broad
// profile with an empty allow list is reported, since narrowing to none would
// deny all egress.
func TestConfigFindingsEmptyAllowIsReportedNotWritten(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Network: network.Policy{
		Profiles: []network.Profile{network.ProfilePublic},
	}})

	findings := ConfigFindings(f)

	require.Len(t, findings, 1, "a broad profile with no allow list is reported once")
	require.Equal(t, KindConfig, findings[0].Kind)
	require.Contains(t, findings[0].Evidence.Summary, "no egress-allow entries",
		"the reported-only finding names why narrowing would deny all egress")
	require.Empty(t, findings[0].Writes)
}

// TestConfigFindingsRemovesWildcardEntry pins C4: a wildcard egress entry is
// dropped and the remaining entries are kept.
func TestConfigFindingsRemovesWildcardEntry(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Network: network.Policy{
		Profiles:    []network.Profile{network.ProfileNone},
		EgressAllow: []string{"*", "api.example"},
	}})

	findings := ConfigFindings(f)

	write := configWriteFor(t, findings, "network.egress-allow")
	require.Equal(t, ScopePerSlugUser, write.Scope)
	require.Equal(t, []string{"api.example"}, write.ConfigKey().Value)
}

// TestConfigFindingsAllWildcardEgressIsReportedNotWritten pins the C3/C4
// interaction: an egress-allow list holding only wildcard entries has nothing to
// keep, so neither C3's profile narrowing nor C4's wildcard drop writes — the
// pair would otherwise leave none + an empty allow list, denying all egress.
func TestConfigFindingsAllWildcardEgressIsReportedNotWritten(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Network: network.Policy{
		Profiles:    []network.Profile{network.ProfilePublic},
		EgressAllow: []string{"*", "0.0.0.0/0"},
	}})

	findings := ConfigFindings(f)

	require.Len(t, findings, 2, "the profile and the egress finding are both reported")
	for _, finding := range findings {
		require.Equal(t, KindConfig, finding.Kind)
		require.Contains(t, finding.Evidence.Summary, "only wildcard entries",
			"the reported-only finding names why dropping the last wildcards would deny all egress")
		require.Empty(t, finding.Writes)
	}
}

// TestConfigFindingsEmptyEgressEntriesDoNotCountAsReachable pins that an empty
// egress entry, which the network spec drops, is not a reachable host: a list
// holding only empty entries is no allow list, so C3 reports rather than
// narrowing to none with nothing reachable.
func TestConfigFindingsEmptyEgressEntriesDoNotCountAsReachable(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Network: network.Policy{
		Profiles:    []network.Profile{network.ProfilePublic},
		EgressAllow: []string{""},
	}})

	findings := ConfigFindings(f)

	require.Len(t, findings, 1, "an empty allow list is reported once")
	require.Contains(t, findings[0].Evidence.Summary, "no egress-allow entries")
	require.Empty(t, findings[0].Writes)
}

// TestConfigFindingsWildcardPlusEmptyEgressIsReported pins that an empty entry
// beside a wildcard does not keep the list reachable: dropping the wildcard
// leaves nothing, so C3 and C4 report rather than leave none with an empty allow
// list, which would deny all egress.
func TestConfigFindingsWildcardPlusEmptyEgressIsReported(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Network: network.Policy{
		Profiles:    []network.Profile{network.ProfilePublic},
		EgressAllow: []string{"*", ""},
	}})

	findings := ConfigFindings(f)

	require.Len(t, findings, 2, "the profile and the egress finding are both reported")
	for _, finding := range findings {
		require.Contains(t, finding.Evidence.Summary, "only wildcard entries")
		require.Empty(t, finding.Writes)
	}
}

// TestConfigFindingsSecretFileMode pins C5: a broadly readable secret file
// yields a finding that tightens it to 0600.
func TestConfigFindingsSecretFileMode(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{})
	dir := f.Paths.UserSlugConfigDir(testSlug)
	writeSecretFile(t, dir, "OPENAI_API_KEY:\n  value: sk\n  host: api.example\n")
	secretPath := filepath.Join(dir, configpaths.EnvSecretFileName+".yaml")
	require.NoError(t, os.Chmod(secretPath, 0o644))

	findings := ConfigFindings(f)

	finding := fileModeFinding(t, findings)
	write := finding.Writes[0]
	require.Equal(t, ScopePerSlugUser, write.Scope)
	require.NotNil(t, fileModeOf(write))
	require.Equal(t, os.FileMode(0o600), fileModeOf(write).Mode)
}

// TestConfigFindingsProvisionHostConfig pins C6: provisioning on yields a
// finding proposing it off, with its Text naming the learning run.
func TestConfigFindingsProvisionHostConfig(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{ProvisionHostConfig: true})

	findings := ConfigFindings(f)

	write := configWriteFor(t, findings, "provision-host-config")
	require.Equal(t, false, write.ConfigKey().Value)
	require.Contains(t, write.Text, "run --learn")
}

// TestConfigFindingsMovesAnInlineConfigSecret pins C7: an inline provider key in
// a managed agent config yields a finding that moves the value to
// env.secret.yaml and leaves a reference to the env var in the config.
func TestConfigFindingsMovesAnInlineConfigSecret(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
	dir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), "opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	testutil.WriteFile(t, dir, "opencode.jsonc",
		`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`)

	findings := ConfigFindings(f)

	finding := findingWithSecretFor(t, findings, "OPENAI_API_KEY")
	require.Len(t, finding.Writes, 2)

	secret := secretWriteFor(t, finding, false)
	require.Equal(t, ScopePerSlugUser, secret.Scope)
	require.Equal(t, "openai", secret.Secret().Provider)
	require.Equal(t, []string{"api.openai.com"}, secret.Secret().Hosts)

	reference := referenceWrite(t, finding)
	require.Contains(t, reference.Text, "${OPENAI_API_KEY}")
	require.Equal(t, "OPENAI_API_KEY", reference.Reference().EnvVar)
	require.Equal(t, modelsdev.KeyHeaders(), secret.Secret().HeaderFields)
	require.Equal(t, modelsdev.KeyHeaders(), finding.Evidence.HeaderFields)
}

// TestConfigFindingsMovesAGatewaysKeyWithoutAHeaderLimit: a user's own gateway
// under a listed provider id may take the key in a header of its own.
func TestConfigFindingsMovesAGatewaysKeyWithoutAHeaderLimit(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
	dir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), "opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	testutil.WriteFile(t, dir, "opencode.jsonc",
		`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://gw.example/v1"}}}}`)

	finding := findingWithSecretFor(t, ConfigFindings(f), "OPENAI_API_KEY")

	require.Empty(t, secretWriteFor(t, finding, false).Secret().HeaderFields)
	require.Empty(t, finding.Evidence.HeaderFields)
}

// TestConfigFindingsRefusesAnInlineNameTwoEntriesClaimWithDifferentValues: one
// file can hold a provider entry's key and a top-level env entry for the same
// env-var name. The apply-time value lookup cannot tell which value the proposal
// meant, so neither is moved.
func TestConfigFindingsRefusesAnInlineNameTwoEntriesClaimWithDifferentValues(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
	dir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), "opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	testutil.WriteFile(t, dir, "opencode.jsonc",
		`{"env":{"OPENAI_API_KEY":"sk-top-level"},`+
			`"provider":{"openai":{"options":{"apiKey":"sk-provider","baseURL":"https://api.openai.com/v1"}}}}`)

	findings := ConfigFindings(f)

	for _, finding := range findings {
		require.NotContains(t, finding.Evidence.Summary, "is inline in the managed agent config")
	}
}

// TestAmbiguousInlineEnvVarsIgnoresEmptyValues: an empty value is not a secret,
// so it neither suppresses a non-empty value's finding nor makes the name
// ambiguous. An empty env-var name is never a name two values can conflict on,
// and a name two entries claim with the same value is unambiguous. Every name
// after a conflicted one is still judged.
func TestAmbiguousInlineEnvVarsIgnoresEmptyValues(t *testing.T) {
	ambiguous := ambiguousInlineEnvVars([]readback.Credential{
		{EnvVar: "OPENAI_API_KEY", Value: "sk-provider"},
		{EnvVar: "OPENAI_API_KEY", Value: ""},
		{EnvVar: "", Value: "sk-unnamed"},
		{EnvVar: "", Value: "sk-unnamed-other"},
		{EnvVar: "SAME_TOKEN", Value: "same"},
		{EnvVar: "SAME_TOKEN", Value: "same"},
		{EnvVar: "OTHER_TOKEN", Value: "first"},
		{EnvVar: "OTHER_TOKEN", Value: "second"},
		{EnvVar: "SECOND_TOKEN", Value: "first"},
		{EnvVar: "SECOND_TOKEN", Value: "second"},
	})

	require.Equal(t, map[string]bool{"OTHER_TOKEN": true, "SECOND_TOKEN": true}, ambiguous)
}

// TestAmbiguousInlineEnvVarsComparesHosts: two claims of one name with the same
// value at different endpoints are ambiguous too. Each would propose a write,
// and the per-slug secret file keeps the endpoint set only of the last one
// written, so the proposal would silently scope the secret to one of them.
func TestAmbiguousInlineEnvVarsComparesHosts(t *testing.T) {
	ambiguous := ambiguousInlineEnvVars([]readback.Credential{
		{EnvVar: "OPENAI_API_KEY", Value: "sk-same", Hosts: []string{"api.openai.com"}},
		{EnvVar: "OPENAI_API_KEY", Value: "sk-same", Hosts: []string{"api.openai.com"}},
		{EnvVar: "OPENAI_API_KEY", Value: "sk-same", Hosts: []string{"gateway.example"}},
		{EnvVar: "AGREED_TOKEN", Value: "sk-agreed", Hosts: []string{"api.example", "gw.example"}},
		{EnvVar: "AGREED_TOKEN", Value: "sk-agreed", Hosts: []string{"api.example", "gw.example"}},
	})

	require.Equal(t, map[string]bool{"OPENAI_API_KEY": true}, ambiguous)
}

// TestConfigFindingsReportsASameValueInlineNameAtAnotherEndpoint: the top-level
// env entry and the provider entry hold the same value but name different
// endpoints, so neither is moved; the warning names the name, not a value
// difference.
func TestConfigFindingsReportsASameValueInlineNameAtAnotherEndpoint(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
	logger := &termiotest.Mock{}
	f.Logger = logger
	dir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), "opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	testutil.WriteFile(t, dir, "opencode.jsonc",
		`{"env":{"SAME_API_KEY":"sk-same"},`+
			`"provider":{"same":{"options":{"apiKey":"sk-same","baseURL":"https://api.openai.com/v1"}}}}`)

	findings := ConfigFindings(f)

	require.NotEmpty(t, logger.WarnCalls)
	for _, warning := range logger.WarnCalls {
		require.Contains(
			t,
			warning,
			"holds more than one value or endpoint set for SAME_API_KEY; the inline secret is not moved",
		)
	}
	for _, finding := range findings {
		require.NotContains(t, finding.Evidence.Summary, "SAME_API_KEY")
	}
}

// TestConfigFindingsMovesAnInlineSecretPastAnEmptyEnvValue: an empty top-level
// env entry for the same name does not suppress the provider entry's finding.
func TestConfigFindingsMovesAnInlineSecretPastAnEmptyEnvValue(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
	dir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), "opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	testutil.WriteFile(t, dir, "opencode.jsonc",
		`{"env":{"OPENAI_API_KEY":""},`+
			`"provider":{"openai":{"options":{"apiKey":"sk-provider","baseURL":"https://api.openai.com/v1"}}}}`)

	findings := ConfigFindings(f)

	finding := findingWithSecretFor(t, findings, "OPENAI_API_KEY")
	secret := secretWriteFor(t, finding, false)
	require.Equal(t, []string{"api.openai.com"}, secret.Secret().Hosts)
}

// TestConfigFindingsLeavesANameUnlimitedWhenItsHeaderLimitsDiffer: the applier
// keeps one write per env var, so a limit only some of the name's credentials
// carry is dropped from all of them, within one file or across files.
func TestConfigFindingsLeavesANameUnlimitedWhenItsHeaderLimitsDiffer(t *testing.T) {
	limited := `"openai":{"options":{"apiKey":"sk-same","baseURL":"https://api.openai.com/v1"}}`
	unlimited := `"corp":{"env":{"OPENAI_API_KEY":"sk-same"},"options":{"baseURL":"https://api.openai.com/v1"}}`
	for name, files := range map[string]map[string]string{
		"one file":  {"opencode.jsonc": `{"provider":{` + limited + `,` + unlimited + `}}`},
		"two files": {"a.jsonc": `{"provider":{` + limited + `}}`, "b.jsonc": `{"provider":{` + unlimited + `}}`},
	} {
		t.Run(name, func(t *testing.T) {
			f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
			dir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), "opencode2")
			require.NoError(t, os.MkdirAll(dir, 0o750))
			for file, content := range files {
				testutil.WriteFile(t, dir, file, content)
			}

			var writes int
			for _, finding := range ConfigFindings(f) {
				for _, write := range finding.Writes {
					if secret := write.Secret(); secret != nil && secret.EnvVar == "OPENAI_API_KEY" {
						writes++
						require.Empty(t, secret.HeaderFields)
						require.Empty(t, finding.Evidence.HeaderFields)
					}
				}
			}
			require.Equal(t, 2, writes)
		})
	}
}

// TestConfigFindingsReportsAnAmbiguousInlineName: a name two entries claim with
// different values is skipped with a warning, and the skip does not end the
// file's walk: a later unambiguous credential still yields its finding.
func TestConfigFindingsReportsAnAmbiguousInlineName(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
	logger := &termiotest.Mock{}
	f.Logger = logger
	dir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), "opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	testutil.WriteFile(t, dir, "opencode.jsonc",
		`{"env":{"ALPHA_API_KEY":"sk-alpha-env"},`+
			`"provider":{`+
			`"alpha":{"options":{"apiKey":"sk-alpha-provider","baseURL":"https://alpha.example/v1"}},`+
			`"zeta":{"options":{"apiKey":"sk-zeta-provider","baseURL":"https://zeta.example/v1"}}}}`)

	findings := ConfigFindings(f)

	require.NotEmpty(t, logger.WarnCalls)
	for _, warning := range logger.WarnCalls {
		require.Contains(
			t,
			warning,
			"holds more than one value or endpoint set for ALPHA_API_KEY; the inline secret is not moved",
		)
	}
	for _, finding := range findings {
		require.NotContains(t, finding.Evidence.Summary, "ALPHA_API_KEY")
	}
	finding := findingWithSecretFor(t, findings, "ZETA_API_KEY")
	require.Equal(t, []string{"zeta.example"}, secretWriteFor(t, finding, false).Secret().Hosts)
}

// TestConfigFindingsReportsAnInlineSecretTheProjectYAMLSecretDefines pins C7's
// project-declaration report: an inline credential whose env var the project
// env.secret.yaml declares is reported, not moved, and names the project file,
// with the key left in the config in plain text. The project move (C1) is
// unaffected.
func TestConfigFindingsReportsAnInlineSecretTheProjectYAMLSecretDefines(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
	writeSecretFile(t, f.Paths.ProjectConfigDir(),
		"CUSTOM_KEY:\n  value: sk-project\n  host: api.openai.example\n")
	dir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), "opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	testutil.WriteFile(t, dir, "opencode.jsonc",
		`{"provider":{"openai":{"env":{"CUSTOM_KEY":"sk-inline"},"options":{"baseURL":"https://api.openai.com/v1"}}}}`)

	findings := ConfigFindings(f)

	// C1 still moves the committed project entry.
	move := secretWriteFor(t, findingWithSecretFor(t, findings, "CUSTOM_KEY"), true)
	require.Equal(t, ScopeProject, move.Scope)
	require.Equal(t, "CUSTOM_KEY", move.Secret().EnvVar)

	reported := findingWithSummaryContaining(t, findings, "is inline in the managed agent config")
	require.Contains(t, reported.Evidence.Summary,
		filepath.Join(f.Paths.ProjectConfigDir(), configpaths.EnvSecretFileName+".yaml"))
	require.Contains(t, reported.Evidence.Summary, "the key stays in the config in plain text")
	require.Empty(t, reported.Writes,
		"the project declaration wins the loaded merge, so the per-slug move would be shadowed")
}

// TestConfigFindingsReportsAnInlineSecretTheProjectLegacySecretDefines pins that
// the project declaration report covers the legacy env.secret spelling too: its
// loaded entry outranks a per-slug env.secret.yaml entry, so the move would
// shadow the carried value in every clone of the remote.
func TestConfigFindingsReportsAnInlineSecretTheProjectLegacySecretDefines(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
	require.NoError(t, os.MkdirAll(f.Paths.ProjectConfigDir(), 0o750))
	testutil.WriteFile(t, f.Paths.ProjectConfigDir(), configpaths.EnvSecretFileName,
		"CUSTOM_KEY=sk-project@api.openai.example\n")
	dir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), "opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	testutil.WriteFile(t, dir, "opencode.jsonc",
		`{"provider":{"openai":{"env":{"CUSTOM_KEY":"sk-inline"},"options":{"baseURL":"https://api.openai.com/v1"}}}}`)

	findings := ConfigFindings(f)

	reported := findingWithSummaryContaining(t, findings, "is inline in the managed agent config")
	require.Contains(t, reported.Evidence.Summary,
		filepath.Join(f.Paths.ProjectConfigDir(), configpaths.EnvSecretFileName)+" declares CUSTOM_KEY")
	require.Contains(t, reported.Evidence.Summary, "the key stays in the config in plain text")
	require.Empty(t, reported.Writes)
}

// TestConfigFindingsNamesTheProjectYAMLDeclarationWhenBothSpellingsDefineNames
// pins which project file a C7 report names when the name is declared in both
// spellings: the loaded merge reads every legacy spec before any YAML spec, so
// the YAML entry is the declaration for the name.
func TestConfigFindingsNamesTheProjectYAMLDeclarationWhenBothSpellingsDefineNames(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
	writeSecretFile(t, f.Paths.ProjectConfigDir(),
		"CUSTOM_KEY:\n  value: sk-project\n  host: api.openai.example\n")
	testutil.WriteFile(t, f.Paths.ProjectConfigDir(), configpaths.EnvSecretFileName,
		"CUSTOM_KEY=sk-legacy@api.openai.example\n")
	dir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), "opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	testutil.WriteFile(t, dir, "opencode.jsonc",
		`{"provider":{"openai":{"env":{"CUSTOM_KEY":"sk-inline"},"options":{"baseURL":"https://api.openai.com/v1"}}}}`)

	findings := ConfigFindings(f)

	reported := findingWithSummaryContaining(t, findings, "is inline in the managed agent config")
	require.Contains(t, reported.Evidence.Summary, configpaths.EnvSecretFileName+".yaml declares CUSTOM_KEY")
	require.NotContains(t, reported.Evidence.Summary, configpaths.EnvSecretFileName+" declares CUSTOM_KEY")
}

// TestConfigFindingsReportsAnInlineSecretAProjectMergeKeyDeclares pins that the
// C7 project-declaration report covers a declaration the env.secret.yaml file
// reaches only through a merge key, with the env-var name written nowhere
// literally: the session's YAML decode expands merge keys, so the runtime
// entry shadows the per-slug move of the same name.
func TestConfigFindingsReportsAnInlineSecretAProjectMergeKeyDeclares(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
	writeSecretFile(t, f.Paths.ProjectConfigDir(),
		"<<: &base\n  MERGED_KEY:\n    value: sk-project\n    host: api.openai.example\n")
	dir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), "opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	inlineConfig := filepath.Join(dir, "opencode.jsonc")
	testutil.WriteFile(t, dir, "opencode.jsonc",
		`{"provider":{"openai":{"env":{"MERGED_KEY":"sk-inline"},"options":{"baseURL":"https://api.openai.com/v1"}}}}`)

	findings := ConfigFindings(f)

	reported := findingWithSummaryContaining(t, findings, "is inline in the managed agent config")
	require.Contains(t, reported.Evidence.Summary,
		filepath.Join(f.Paths.ProjectConfigDir(), configpaths.EnvSecretFileName+".yaml"))
	require.Contains(t, reported.Evidence.Summary, "declares MERGED_KEY")
	require.Contains(t, reported.Evidence.Summary, "the key stays in the config in plain text")
	require.Empty(t, reported.Writes)
	for _, finding := range findings {
		for _, write := range finding.Writes {
			if secret := write.Secret(); secret != nil && !secret.Remove && secret.Source == inlineConfig {
				t.Fatalf("the merge-keyed project declaration must not let the inline config write: %+v", write)
			}
		}
	}
}

// TestConfigFindingsDoesNotMoveAnInlineSecretAProjectFileCannotBeChecked pins
// the fail-closed read: a project secret file that exists but cannot be checked
// may declare the name, so the inline credential is reported without a move
// instead of proposing one the file could shadow once it is readable. The YAML
// file is checked first, then the legacy one, as the applier's project-name check
// does.
func TestConfigFindingsDoesNotMoveAnInlineSecretAProjectFileCannotBeChecked(t *testing.T) {
	for name, tc := range map[string]struct {
		prepare  func(t *testing.T, dir string)
		wantFile func(dir string) string
	}{
		"an unparseable env.secret.yaml": {
			prepare: func(t *testing.T, dir string) {
				t.Helper()
				writeSecretFile(t, dir, "BROKEN_KEY: [unterminated\n")
			},
			wantFile: func(dir string) string { return filepath.Join(dir, configpaths.EnvSecretFileName+".yaml") },
		},
		"a directory named env.secret": {
			prepare: func(t *testing.T, dir string) {
				t.Helper()
				require.NoError(t, os.MkdirAll(filepath.Join(dir, configpaths.EnvSecretFileName), 0o750))
			},
			wantFile: func(dir string) string { return filepath.Join(dir, configpaths.EnvSecretFileName) },
		},
		"both project files cannot be checked": {
			prepare: func(t *testing.T, dir string) {
				t.Helper()
				writeSecretFile(t, dir, "BROKEN_KEY: [unterminated\n")
				require.NoError(t, os.MkdirAll(filepath.Join(dir, configpaths.EnvSecretFileName), 0o750))
			},
			wantFile: func(dir string) string { return filepath.Join(dir, configpaths.EnvSecretFileName) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
			tc.prepare(t, f.Paths.ProjectConfigDir())
			dir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), "opencode2")
			require.NoError(t, os.MkdirAll(dir, 0o750))
			testutil.WriteFile(t, dir, "opencode.jsonc",
				`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`)

			findings := ConfigFindings(f)

			reported := findingWithSummaryContaining(t, findings, "is inline in the managed agent config")
			require.Contains(t, reported.Evidence.Summary, tc.wantFile(f.Paths.ProjectConfigDir()))
			require.Contains(t, reported.Evidence.Summary, "cannot be checked")
			require.Empty(t, reported.Writes)
			for _, finding := range findings {
				require.Empty(t, finding.Writes,
					"a project file that cannot be checked must not lead to a shadowed write")
			}
		})
	}
}

// TestConfigFindingsDoesNotBlockOnAProjectSecretFIFO pins that a named pipe in
// the withheld project layer is refused unopened: the audit reports the inline
// credential naming the pipe instead of hanging on it.
func TestConfigFindingsDoesNotBlockOnAProjectSecretFIFO(t *testing.T) {
	for _, name := range []string{configpaths.EnvSecretFileName + ".yaml", configpaths.EnvSecretFileName} {
		t.Run(name, func(t *testing.T) {
			f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
			projectDir := f.Paths.ProjectConfigDir()
			require.NoError(t, os.MkdirAll(projectDir, 0o750))
			require.NoError(t, syscall.Mkfifo(filepath.Join(projectDir, name), 0o600))
			f.Paths = configpaths.WithoutProjectLayer(f.Paths)
			f.Scopes = configpaths.ConfigScopes(f.Paths, testSlug)
			dir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), "opencode2")
			require.NoError(t, os.MkdirAll(dir, 0o750))
			testutil.WriteFile(t, dir, "opencode.jsonc",
				`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`)

			done := make(chan []Finding, 1)
			go func() { done <- ConfigFindings(f) }()
			var findings []Finding
			select {
			case findings = <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("config harden blocked on a project secret FIFO")
			}

			reported := findingWithSummaryContaining(t, findings, "is inline in the managed agent config")
			require.Contains(t, reported.Evidence.Summary, filepath.Join(projectDir, name))
			require.Contains(t, reported.Evidence.Summary, "cannot be checked, so the key is not moved")
			require.Empty(t, reported.Writes)
		})
	}
}

// TestConfigFindingsReportsEveryInlineSecretWhenTheProjectLegacyFileCannotBeChecked
// pins that a project secret file that cannot be checked blocks every move,
// including a name the sibling YAML file declares: the declaration check fails
// closed like the applier's project-name check and names the unchecked file.
func TestConfigFindingsReportsEveryInlineSecretWhenTheProjectLegacyFileCannotBeChecked(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
	writeSecretFile(t, f.Paths.ProjectConfigDir(),
		"MERGED_KEY:\n  value: sk-project\n  host: api.openai.example\n")
	require.NoError(t, os.MkdirAll(
		filepath.Join(f.Paths.ProjectConfigDir(), configpaths.EnvSecretFileName), 0o750))
	dir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), "opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	testutil.WriteFile(t, dir, "opencode.jsonc",
		`{"provider":{`+
			`"openai":{"env":{"MERGED_KEY":"sk-inline"},"options":{"baseURL":"https://api.openai.com/v1"}},`+
			`"zeta":{"options":{"apiKey":"sk-zeta","baseURL":"https://zeta.example/v1"}}}}`)

	findings := ConfigFindings(f)

	var inline []Finding
	for _, finding := range findings {
		if strings.Contains(finding.Evidence.Summary, "is inline in the managed agent config") {
			inline = append(inline, finding)
		}
	}
	require.Len(t, inline, 2)
	for _, envVar := range []string{"MERGED_KEY", "ZETA_API_KEY"} {
		blocked := findingWithSummaryContaining(t, inline, envVar)
		require.Contains(
			t,
			blocked.Evidence.Summary,
			filepath.Join(
				f.Paths.ProjectConfigDir(),
				configpaths.EnvSecretFileName,
			)+" cannot be checked, so the key is not moved",
		)
		require.Empty(t, blocked.Writes, "a name the unchecked file may declare is not moved")
	}
}

// TestConfigFindingsInlineSecretKeepsItsEnvVarDefault pins C7's placeholder: the
// proposed declaration carries the env-var default, and a declaration any other
// scope or env var carries is never borrowed — its token would name a secret the
// per-slug write does not substitute.
func TestConfigFindingsInlineSecretKeepsItsEnvVarDefault(t *testing.T) {
	for name, declaration := range map[string]struct {
		dir          func(f ConfigFacts) string
		fileName     string
		fileContents string
	}{
		"a generic declaration of the same env var": {
			dir:          func(f ConfigFacts) string { return f.Paths.UserConfigDir() },
			fileName:     configpaths.EnvSecretFileName + ".yaml",
			fileContents: "OPENAI_API_KEY:\n  value: sk-generic\n  host: api.example\n  placeholder: msb-generic\n",
		},
		"a generic declaration of another env var": {
			dir:          func(f ConfigFacts) string { return f.Paths.UserConfigDir() },
			fileName:     configpaths.EnvSecretFileName + ".yaml",
			fileContents: "GITHUB_TOKEN:\n  value: sk-generic\n  host: api.github.com\n  placeholder: msb-generic\n",
		},
		"a per-slug declaration of another env var": {
			dir:          func(f ConfigFacts) string { return f.Paths.UserSlugConfigDir(testSlug) },
			fileName:     configpaths.EnvSecretFileName + ".yaml",
			fileContents: "GITHUB_TOKEN:\n  value: sk-user\n  host: api.github.com\n  placeholder: msb-per-slug\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
			writeSecretFile(t, declaration.dir(f), declaration.fileContents)
			dir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), "opencode2")
			require.NoError(t, os.MkdirAll(dir, 0o750))
			testutil.WriteFile(t, dir, "opencode.jsonc",
				`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`)

			findings := ConfigFindings(f)

			finding := findingWithSecretFor(t, findings, "OPENAI_API_KEY")
			secret := secretWriteFor(t, finding, false)
			require.Equal(t, "${OPENAI_API_KEY}", secret.Secret().Placeholder,
				"another scope's or env var's placeholder must not be borrowed")
		})
	}
}

// TestConfigFindingsToleratesAMalformedScopeSecret pins that resolving an inline
// credential's placeholder never aborts the audit: a scope file the parser cannot
// read yields the default placeholder, and the unrelated inline finding is still
// produced.
func TestConfigFindingsToleratesAMalformedScopeSecret(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
	writeSecretFile(t, f.Paths.UserSlugConfigDir(testSlug), "BROKEN_KEY: [unterminated\n")
	dir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), "opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	testutil.WriteFile(t, dir, "opencode.jsonc",
		`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`)

	findings := ConfigFindings(f)

	finding := findingWithSecretFor(t, findings, "OPENAI_API_KEY")
	secret := secretWriteFor(t, finding, false)
	require.Equal(t, "${OPENAI_API_KEY}", secret.Secret().Placeholder,
		"an unparseable declaration supplies no custom placeholder")
}

// TestConfigFindingsReportsAnInlineCredentialThePerSlugScopeAlreadyDeclares pins
// that C7 does not move an inline credential whose env var the per-slug secret
// file already declares: C7's only secret target is the per-slug scope, so the
// write would overwrite the value and host scope the user set there.
func TestConfigFindingsReportsAnInlineCredentialThePerSlugScopeAlreadyDeclares(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
	dir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), "opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	testutil.WriteFile(t, dir, "opencode.jsonc",
		`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`)
	writeSecretFile(t, f.Paths.UserSlugConfigDir(testSlug),
		"OPENAI_API_KEY:\n  value: sk-repo\n  host: api.corp.example\n")
	tightFile(t, f.Paths.UserSlugConfigDir(testSlug))

	findings := ConfigFindings(f)

	var inline []Finding
	for _, finding := range findings {
		if strings.Contains(finding.Evidence.Summary, "inline in the managed agent config") {
			inline = append(inline, finding)
		}
	}
	require.Len(t, inline, 1)
	require.Contains(t, inline[0].Evidence.Summary, "the per-slug scope already declares it")
	require.Empty(t, inline[0].Writes, "the per-slug entry must not be overwritten")
}

// TestConfigFindingsReportsAnInlineCredentialTheLegacyPerSlugSecretDeclares pins
// that the per-slug declaration guard sees the legacy `env.secret` spelling too:
// the launcher merges legacy specs before YAML specs, so a new YAML entry would
// override a per-slug legacy secret.
func TestConfigFindingsReportsAnInlineCredentialTheLegacyPerSlugSecretDeclares(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
	dir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), "opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	testutil.WriteFile(t, dir, "opencode.jsonc",
		`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`)
	testutil.WriteFile(t, f.Paths.UserSlugConfigDir(testSlug), configpaths.EnvSecretFileName,
		"OPENAI_API_KEY=sk-work@api.corp.example\n")

	findings := ConfigFindings(f)

	var inline []Finding
	for _, finding := range findings {
		if strings.Contains(finding.Evidence.Summary, "inline in the managed agent config") {
			inline = append(inline, finding)
		}
	}
	require.Len(t, inline, 1)
	require.Contains(t, inline[0].Evidence.Summary, "the per-slug scope already declares it")
	require.Empty(t, inline[0].Writes, "the per-slug legacy entry must not be overwritten")
}

// TestConfigFindingsInlineWithoutAPerSlugScopeReportsASharedInlineSecret pins
// that a user-wide inline credential is reported even when the projection has no
// per-slug scope: the shared config's key is a user-wide secret, and the report
// points at the hand move into the shared env.secret.yaml.
func TestConfigFindingsInlineWithoutAPerSlugScopeReportsASharedInlineSecret(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
	f.Scopes = []configpaths.ConfigScope{{Kind: configpaths.ScopeGenericUser, Dir: f.Paths.UserConfigDir()}}
	dir := filepath.Join(f.Paths.UserConfigDir(), "opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	testutil.WriteFile(t, dir, "opencode.jsonc",
		`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`)

	findings := ConfigFindings(f)

	finding := findingWithSummaryContaining(t, findings, "is inline in the managed agent config")
	require.Empty(t, finding.Writes, "a shared inline credential is reported, not moved")
	require.Contains(t, finding.Evidence.Summary, filepath.Join(
		f.Paths.UserConfigDir(), configpaths.EnvSecretFileName+".yaml"))
	require.Contains(t, finding.Evidence.Summary, "leaves other repositories without the key")
}

// TestConfigFindingsReportsAnInlineSecretInASharedAgentConfig pins C7's
// shared-config rule: an inline credential whose managed agent config reaches
// the VM from the plain user config dir is reported with the way out named as a
// hand move, because a per-repository secret plus a reference in the shared
// config leaves other repositories of the same user without the key.
func TestConfigFindingsReportsAnInlineSecretInASharedAgentConfig(t *testing.T) {
	const inlineConfig = `{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`

	t.Run("with no declaration anywhere", func(t *testing.T) {
		f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
		dir := filepath.Join(f.Paths.UserConfigDir(), "opencode2")
		require.NoError(t, os.MkdirAll(dir, 0o750))
		testutil.WriteFile(t, dir, "opencode.jsonc", inlineConfig)

		findings := ConfigFindings(f)

		finding := findingWithSummaryContaining(t, findings, "is inline in the managed agent config")
		require.Contains(t, finding.Evidence.Summary,
			filepath.Join(f.Paths.UserConfigDir(), configpaths.EnvSecretFileName+".yaml"))
		require.Contains(t, finding.Evidence.Summary, "leaves other repositories without the key")
		require.Empty(t, finding.Writes, "the shared config's inline secret is not moved to the per-slug scope")
	})

	t.Run("with a per-slug declaration of the name", func(t *testing.T) {
		f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
		dir := filepath.Join(f.Paths.UserConfigDir(), "opencode2")
		require.NoError(t, os.MkdirAll(dir, 0o750))
		testutil.WriteFile(t, dir, "opencode.jsonc", inlineConfig)
		writeSecretFile(t, f.Paths.UserSlugConfigDir(testSlug),
			"OPENAI_API_KEY:\n  value: sk-repo\n  host: api.corp.example\n")
		tightFile(t, f.Paths.UserSlugConfigDir(testSlug))

		findings := ConfigFindings(f)

		finding := findingWithSummaryContaining(t, findings, "is inline in the managed agent config")
		require.Contains(t, finding.Evidence.Summary, "leaves other repositories without the key",
			"the shared-config reason holds even when the per-slug scope declares the name")
		require.NotContains(t, finding.Evidence.Summary, "the per-slug scope already declares it")
		require.Empty(t, finding.Writes)
	})
}

// TestConfigFindingsTreatsAGroupScopeLikeASharedAgentConfig pins C7's group
// handling: a group-scope agent config reaches the finding the way the user-wide
// one does, so its inline credential is reported with the group env.secret.yaml
// as the hand-move target. harden's scope chain does not include group scopes
// yet; the test drives one directly, so a flip that adds them picks C7 up
// already hardened.
func TestConfigFindingsTreatsAGroupScopeLikeASharedAgentConfig(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
	group := configpaths.ConfigScope{
		Kind: configpaths.ScopeGroup,
		Dir:  filepath.Join(f.Paths.UserConfigDir(), "group", ".agents-sandbox"),
	}
	f.Scopes = append(f.Scopes, group)
	dir := filepath.Join(group.Dir, "opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	testutil.WriteFile(t, dir, "opencode.jsonc",
		`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`)

	findings := ConfigFindings(f)

	finding := findingWithSummaryContaining(t, findings, "is inline in the managed agent config")
	require.Contains(t, finding.Evidence.Summary, "leaves other repositories without the key")
	require.Contains(t, finding.Evidence.Summary, group.EnvSecretYAMLFile())
	require.Empty(t, finding.Writes)
}

// TestConfigFindingsReportsALinkedPerSlugConfigWithoutMovingIt pins C7's
// symlink rule: a per-slug agent config reached through a symlink is reported
// and never moved, whatever the target is; a duplicate shared-walk report is
// fine, a user-config file no walk scans is still reported, and a hard link is
// moved.
func TestConfigFindingsReportsALinkedPerSlugConfigWithoutMovingIt(t *testing.T) {
	const inlineConfig = `{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`
	writeConfig := func(t *testing.T, dir string) string {
		t.Helper()
		require.NoError(t, os.MkdirAll(dir, 0o750))
		testutil.WriteFile(t, dir, "opencode.jsonc", inlineConfig)
		return filepath.Join(dir, "opencode.jsonc")
	}
	perSlug := func(f ConfigFacts) (string, string) {
		dir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), "opencode2")
		return dir, filepath.Join(dir, "opencode.jsonc")
	}
	linkAt := func(t *testing.T, target, link string, makeDir bool) string {
		t.Helper()
		if makeDir {
			require.NoError(t, os.MkdirAll(filepath.Dir(link), 0o750))
		}
		require.NoError(t, os.Symlink(target, link))
		return link
	}

	for name, tc := range map[string]struct {
		link       func(t *testing.T, f *ConfigFacts) string
		wantInline int
		wantMove   bool
	}{
		"a per-slug config file linked onto a shared config file": {
			link: func(t *testing.T, f *ConfigFacts) string {
				generic := writeConfig(t, filepath.Join(f.Paths.UserConfigDir(), "opencode2"))
				_, linked := perSlug(*f)
				return linkAt(t, generic, linked, true)
			},
			wantInline: 2,
		},
		"a directory between the scope dir and the file linked onto a shared config directory": {
			link: func(t *testing.T, f *ConfigFacts) string {
				generic := writeConfig(t, filepath.Join(f.Paths.UserConfigDir(), "opencode2"))
				dir, linked := perSlug(*f)
				require.NoError(t, os.MkdirAll(dir, 0o750))
				require.NoError(t, os.Remove(dir))
				require.NoError(t, os.Symlink(filepath.Dir(generic), dir))
				return linked
			},
			wantInline: 2,
		},
		"the per-slug scope dir linked onto a shared config dir": {
			link: func(t *testing.T, f *ConfigFacts) string {
				writeConfig(t, filepath.Join(f.Paths.UserConfigDir(), "opencode2"))
				scopeDir := f.Paths.UserSlugConfigDir(testSlug)
				require.NoError(t, os.Remove(scopeDir))
				return filepath.Join(linkAt(t, f.Paths.UserConfigDir(), scopeDir, false), "opencode2", "opencode.jsonc")
			},
			wantInline: 2,
		},
		"a per-slug config linked onto a group config": {
			link: func(t *testing.T, f *ConfigFacts) string {
				home, err := f.Paths.UserHomeDir()
				require.NoError(t, err)
				group := configpaths.ConfigScope{
					Kind: configpaths.ScopeGroup,
					Dir:  filepath.Join(home, "groups", "hub", ".agents-sandbox"),
				}
				target := writeConfig(t, filepath.Join(group.Dir, "opencode2"))
				_, linked := perSlug(*f)
				f.Scopes = append(f.Scopes, group)
				return linkAt(t, target, linked, true)
			},
			wantInline: 2,
		},
		"a shared config that is itself a link": {
			link: func(t *testing.T, f *ConfigFacts) string {
				target := writeConfig(t, t.TempDir())
				genericFile := filepath.Join(f.Paths.UserConfigDir(), "opencode2", "opencode.jsonc")
				require.NoError(t, os.MkdirAll(filepath.Dir(genericFile), 0o750))
				require.NoError(t, os.Symlink(target, genericFile))
				_, linked := perSlug(*f)
				return linkAt(t, genericFile, linked, true)
			},
			wantInline: 2,
		},
		"a per-slug config linked onto a user config file no walk scans": {
			link: func(t *testing.T, f *ConfigFacts) string {
				target := writeConfig(t, filepath.Join(f.Paths.UserConfigDir(), "elsewhere"))
				_, linked := perSlug(*f)
				return linkAt(t, target, linked, true)
			},
			wantInline: 1,
		},
		"a hard linked config file keeps its own path": {
			link: func(t *testing.T, f *ConfigFacts) string {
				generic := writeConfig(t, filepath.Join(f.Paths.UserConfigDir(), "opencode2"))
				dir, linked := perSlug(*f)
				require.NoError(t, os.MkdirAll(dir, 0o750))
				require.NoError(t, os.Link(generic, linked))
				return linked
			},
			wantInline: 2,
			wantMove:   true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
			perSlugPath := tc.link(t, &f)

			findings := ConfigFindings(f)

			var inline []Finding
			for _, finding := range findings {
				if strings.Contains(finding.Evidence.Summary, "is inline in the managed agent config") {
					inline = append(inline, finding)
				}
			}
			require.Len(t, inline, tc.wantInline)
			if tc.wantMove {
				var perSlugMove bool
				for _, finding := range inline {
					for _, write := range finding.Writes {
						if secret := write.Secret(); secret != nil && !secret.Remove &&
							secret.Source == perSlugPath {
							perSlugMove = true
						}
					}
				}
				require.True(t, perSlugMove, "a hard link keeps the per-repository path")
				return
			}
			report := findingWithSummaryContaining(t, inline, perSlugPath)
			require.Empty(t, report.Writes, "a linked per-slug config is reported, not moved")
			require.Contains(t, report.Evidence.Summary, "reached through a symlink")
			require.Contains(t, report.Evidence.Summary, "move it by hand")
			for _, finding := range inline {
				require.Empty(t, finding.Writes, "no linked per-slug config is moved")
			}
		})
	}
}

// TestConfigFindingsChecksAWithheldProjectLayer pins that C7 judges a project
// declaration even when the trust gate withheld the project layer: with the
// project scope out of the chain, the applier's project-name check still reads
// the files, so a genuine declaration shadows the move and one that cannot be
// read blocks it — the scan proposing anything else would let a dry run preview
// a move a real run refuses.
func TestConfigFindingsChecksAWithheldProjectLayer(t *testing.T) {
	for name, tc := range map[string]struct {
		projectFile string
		wantSummary string
	}{
		"a name the project env.secret.yaml declares": {
			projectFile: "OPENAI_API_KEY:\n  value: sk-project\n  host: api.openai.example\n",
			wantSummary: "declares OPENAI_API_KEY",
		},
		"a project env.secret.yaml that cannot be read": {
			projectFile: "OPENAI_API_KEY: [unterminated\n",
			wantSummary: "cannot be checked, so the key is not moved",
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
			writeSecretFile(t, f.Paths.ProjectConfigDir(), tc.projectFile)
			f.Paths = configpaths.WithoutProjectLayer(f.Paths)
			f.Scopes = configpaths.ConfigScopes(f.Paths, testSlug)
			dir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), "opencode2")
			require.NoError(t, os.MkdirAll(dir, 0o750))
			testutil.WriteFile(t, dir, "opencode.jsonc",
				`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`)

			findings := ConfigFindings(f)

			reported := findingWithSummaryContaining(t, findings, "is inline in the managed agent config")
			require.Contains(t, reported.Evidence.Summary, tc.wantSummary)
			require.Empty(t, reported.Writes,
				"a project secret the run would refuse must not preview as a move")
			for _, finding := range findings {
				for _, write := range finding.Writes {
					if write.Secret() != nil && !write.Secret().Remove {
						t.Fatalf("the withheld project layer must not lead to a move: %+v", write)
					}
				}
			}
		})
	}
}

// TestConfigFindingsWalksPastALinkedEntry pins that a per-slug walk reports a
// linked config without moving it and still classifies a later own entry.
func TestConfigFindingsWalksPastALinkedEntry(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
	target := filepath.Join(t.TempDir(), "target.jsonc")
	testutil.WriteFile(t, filepath.Dir(target), "target.jsonc",
		`{"provider":{"openai":{"options":{"apiKey":"sk-shared","baseURL":"https://api.openai.com/v1"}}}}`)
	perSlugDir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), "opencode2")
	require.NoError(t, os.MkdirAll(perSlugDir, 0o750))
	linked := filepath.Join(perSlugDir, "a-linked.jsonc")
	require.NoError(t, os.Symlink(target, linked))
	testutil.WriteFile(t, perSlugDir, "b-own.jsonc",
		`{"provider":{"openai":{"options":{"apiKey":"sk-own","baseURL":"https://api.openai.com/v1"}}}}`)

	findings := ConfigFindings(f)

	var inline []Finding
	for _, finding := range findings {
		if strings.Contains(finding.Evidence.Summary, "is inline in the managed agent config") {
			inline = append(inline, finding)
		}
	}
	require.Len(t, inline, 2, "the linked report and the own file")
	require.Empty(t, findingWithSummaryContaining(t, inline, linked).Writes)
	require.NotEmpty(t, findingWithSummaryContaining(t, inline, filepath.Join(perSlugDir, "b-own.jsonc")).Writes)
}

// TestReachedThroughSymlinkIgnoresAPathOutsideTheScopeDir pins that a path
// outside scopeDir is not judged: with a symlinked parent above the per-slug
// user config dir, a regular project file's `..` relative path must not resolve
// through the link and read as linked.
func TestReachedThroughSymlinkIgnoresAPathOutsideTheScopeDir(t *testing.T) {
	root := t.TempDir()
	realUserConfigDir := filepath.Join(t.TempDir(), "real-userconfig")
	require.NoError(t, os.MkdirAll(filepath.Join(realUserConfigDir, testSlug), 0o750))
	userConfigDir := filepath.Join(root, "userconfig")
	require.NoError(t, os.Symlink(realUserConfigDir, userConfigDir))
	scopeDir := filepath.Join(userConfigDir, testSlug)
	projectPath := filepath.Join(root, "project", ".agents-sandbox", "opencode2", "opencode.jsonc")
	require.NoError(t, os.MkdirAll(filepath.Dir(projectPath), 0o750))
	testutil.WriteFile(t, filepath.Dir(projectPath), "opencode.jsonc", "{}")

	require.False(t, ReachedThroughSymlink(projectPath, scopeDir))
}

// TestReachedThroughSymlinkErrorsReadAsNotLinked pins that an unresolved file,
// parent or relative path yields false instead of a guess.
func TestReachedThroughSymlinkErrorsReadAsNotLinked(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.jsonc")
	testutil.WriteFile(t, dir, "config.jsonc", "{}")
	require.False(t, ReachedThroughSymlink(filepath.Join(dir, "missing"), filepath.Join(dir, "scope")))
	require.False(t, ReachedThroughSymlink(filepath.Join(dir, "scope", "missing"), filepath.Join(dir, "scope")))
	require.False(t, ReachedThroughSymlink(path, filepath.Join(dir, "missing", "scope")))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "relative"), 0o750))
	t.Chdir(dir)
	require.False(t, ReachedThroughSymlink(path, filepath.Join("relative", "scope")))
}

// TestConfigFindingsMovesARegularPerSlugConfigUnderASymlinkedParent pins that a
// symlink above the per-slug scope dir does not make a regular config linked.
func TestConfigFindingsMovesARegularPerSlugConfigUnderASymlinkedParent(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
	userConfigDir := f.Paths.UserConfigDir()
	realUserConfigDir := filepath.Join(filepath.Dir(userConfigDir), "real-userconfig")
	require.NoError(t, os.Rename(userConfigDir, realUserConfigDir))
	require.NoError(t, os.Symlink(realUserConfigDir, userConfigDir))
	dir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), "opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	testutil.WriteFile(t, dir, "opencode.jsonc",
		`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`)

	findings := ConfigFindings(f)

	finding := findingWithSecretFor(t, findings, "OPENAI_API_KEY")
	write := secretWriteFor(t, finding, false)
	require.Equal(t, filepath.Join(dir, "opencode.jsonc"), write.Secret().Source)
	require.Equal(t, ScopePerSlugUser, write.Scope, "a regular config under a symlinked parent is moved")
}

// TestConfigFindingsReadsAProjectLinkOntoASharedConfig pins that the linked
// report is a per-slug walk's rule: a project agent config linked onto the
// user-wide config is read where it lies and keeps its own finding.
func TestConfigFindingsReadsAProjectLinkOntoASharedConfig(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Agent: "opencode2"})
	genericDir := filepath.Join(f.Paths.UserConfigDir(), "opencode2")
	require.NoError(t, os.MkdirAll(genericDir, 0o750))
	genericFile := filepath.Join(genericDir, "opencode.jsonc")
	testutil.WriteFile(t, genericDir, "opencode.jsonc",
		`{"provider":{"openai":{"options":{"apiKey":"sk-shared","baseURL":"https://api.openai.com/v1"}}}}`)
	projectDir := filepath.Join(f.Paths.ProjectConfigDir(), "opencode2")
	require.NoError(t, os.MkdirAll(projectDir, 0o750))
	require.NoError(t, os.Symlink(
		genericFile, filepath.Join(projectDir, "opencode.jsonc")))

	findings := ConfigFindings(f)

	projectFinding := findingWithSummaryContaining(
		t, findings, filepath.Join(projectDir, "opencode.jsonc"))
	require.NotEmpty(t, projectFinding.Writes,
		"the project walk classifies the linked config where it lies")
}

// TestConfigFindingsStampEvidenceHash pins that every finding carries the
// digest of its own evidence, so the decline memory keys on real evidence.
func TestConfigFindingsStampEvidenceHash(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{ProvisionHostConfig: true})

	findings := ConfigFindings(f)

	require.NotEmpty(t, findings)
	for _, finding := range findings {
		require.NotEmpty(t, finding.EvidenceHash)
		require.Equal(t, finding.Evidence.Hash(), finding.EvidenceHash)
	}
}

// TestConfigFindingsAreDeterministic pins that two analyses of the same
// configuration emit the same findings in the same order, independent of map
// iteration order.
func TestConfigFindingsAreDeterministic(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{
		Agent:               "opencode",
		ProvisionHostConfig: true,
		Network: network.Policy{
			Profiles:    []network.Profile{network.ProfilePublic},
			EgressAllow: []string{"*", "api.example"},
		},
	})
	writeSecretFile(t, f.Paths.ProjectConfigDir(), "PROJECT_KEY:\n  value: sk-project\n  host: api.example\n")
	writeSecretFile(t, f.Paths.UserSlugConfigDir(testSlug),
		"CUSTOM_TOKEN:\n  value: sk-dangerous\n  host: api.example\n  allow_any_host_dangerous: true\n")
	dir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), "opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	testutil.WriteFile(t, dir, "opencode.jsonc",
		`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`)

	hashes := func(findings []Finding) []string {
		result := make([]string, len(findings))
		for i, finding := range findings {
			result[i] = finding.EvidenceHash
		}
		return result
	}

	first := hashes(ConfigFindings(f))
	require.NotEmpty(t, first)
	require.Equal(t, first, hashes(ConfigFindings(f)))
}

// TestConfigFindingsNeverWidens pins invariant 4 over a configuration that
// triggers every finding: each proposed write only narrows or relocates.
func TestConfigFindingsNeverWidens(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{
		Agent:               "opencode",
		ProvisionHostConfig: true,
		Network: network.Policy{
			Profiles:    []network.Profile{network.ProfilePublic},
			EgressAllow: []string{"*", "api.example"},
		},
	})
	writeSecretFile(t, f.Paths.ProjectConfigDir(), "PROJECT_KEY:\n  value: sk-project\n  host: api.example\n")
	writeSecretFile(t, f.Paths.UserSlugConfigDir(testSlug),
		"CUSTOM_TOKEN:\n  value: sk-dangerous\n  host: api.example\n  allow_any_host_dangerous: true\n")
	dir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), "opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	testutil.WriteFile(t, dir, "opencode.jsonc",
		`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`)

	findings := ConfigFindings(f)
	require.NotEmpty(t, findings)

	current := f.Config.Network.Effective().EgressAllow
	for _, finding := range findings {
		for _, write := range finding.Writes {
			require.Truef(t, writeNarrowsOrRelocates(write, current),
				"finding %q proposes a widening write: %+v", finding.Evidence.Summary, write)
		}
	}
}

// TestConfigFindingsSkipsALoginStoreInAScope pins invariant 2: a login store
// provisioned from a scope's agent config dir is never classified as a static
// secret, even when it is shaped like a provider entry the inline walk would
// otherwise classify (codex's auth.json carries a "token").
func TestConfigFindingsSkipsALoginStoreInAScope(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{
		Agent:   "codex",
		Network: network.Policy{Profiles: []network.Profile{network.ProfileNone}},
	})
	dir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), "codex")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	testutil.WriteFile(t, dir, "auth.json", `{"provider":"codex","token":"super-secret"}`)

	require.Empty(t, ConfigFindings(f), "a login store is not a static secret")
}

// TestConfigFindingsReadsAProjectAgentConfigThroughTheGuard pins that C7 reads a
// project-scope agent config through the project guard: an approved file yields
// a finding, and a file that is not approved is refused.
func TestConfigFindingsReadsAProjectAgentConfigThroughTheGuard(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{
		Agent:   "opencode2",
		Network: network.Policy{Profiles: []network.Profile{network.ProfileNone}},
	})
	dir := filepath.Join(f.Paths.ProjectConfigDir(), "opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	const content = `{"provider":{"openai":{"options":{"apiKey":"sk-project","baseURL":"https://api.openai.com/v1"}}}}`
	testutil.WriteFile(t, dir, "opencode.jsonc", content)
	path := filepath.Join(dir, "opencode.jsonc")

	t.Run("an approved project file yields a finding", func(t *testing.T) {
		restore := projectguard.Install(
			[]string{f.Paths.ProjectConfigDir()},
			map[string]projectguard.Approval{path: projectguard.ApprovalOf([]byte(content))},
		)
		t.Cleanup(restore)

		findings := ConfigFindings(f)

		require.Len(t, findings, 1)
		require.Contains(t, findings[0].Evidence.Summary, "OPENAI_API_KEY")
		require.Equal(t, ScopeProject, referenceWrite(t, findings[0]).Scope,
			"the reference write targets the scope the config lives in")
	})

	t.Run("an unapproved project file is refused", func(t *testing.T) {
		restore := projectguard.Install([]string{f.Paths.ProjectConfigDir()}, nil)
		t.Cleanup(restore)

		require.Empty(t, ConfigFindings(f))
	})
}

// TestConfigFindingsSecretFileModeSkipsTheGenericScope pins R8: the generic user
// scope's env.secret.yaml yields no C5 finding, since the applier has no
// generic-scope file-mode target and a file mode cannot be shadowed.
func TestConfigFindingsSecretFileModeSkipsTheGenericScope(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Network: network.Policy{Profiles: []network.Profile{network.ProfileNone}}})
	dir := f.Paths.UserConfigDir()
	writeSecretFile(t, dir, "OPENAI_API_KEY:\n  value: sk\n  host: api.example\n")
	secretPath := filepath.Join(dir, configpaths.EnvSecretFileName+".yaml")
	require.NoError(t, os.Chmod(secretPath, 0o644))

	require.Empty(t, ConfigFindings(f), "the generic scope has no file-mode target")
}

// TestConfigFindingsInlineSourcesHashDistinctly pins that two inline copies of
// the same secret (opencode2's primary and alias dirs) yield two findings whose
// evidence hashes differ, so a decline for one does not skip the other.
func TestConfigFindingsInlineSourcesHashDistinctly(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{
		Agent:   "opencode2",
		Network: network.Policy{Profiles: []network.Profile{network.ProfileNone}},
	})
	const content = `{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`
	for _, name := range []string{"opencode2", "opencode"} {
		dir := filepath.Join(f.Paths.UserSlugConfigDir(testSlug), name)
		require.NoError(t, os.MkdirAll(dir, 0o750))
		testutil.WriteFile(t, dir, "opencode.jsonc", content)
	}

	findings := ConfigFindings(f)

	require.Len(t, findings, 2)
	require.NotEqual(t, findings[0].EvidenceHash, findings[1].EvidenceHash,
		"two inline sources of the same secret hash distinctly")
}

// TestConfigFindingsInlineSkipsAnUnknownAgent pins that C7 yields nothing when
// the configured agent is not a registered profile, rather than scanning a
// guessed config dir.
func TestConfigFindingsInlineSkipsAnUnknownAgent(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{
		Agent:   "no-such-agent",
		Network: network.Policy{Profiles: []network.Profile{network.ProfileNone}},
	})

	require.Empty(t, ConfigFindings(f))
}

// TestInlineConfigFindingsInScopeSkipsDirectories pins that a directory under an
// agent config dir is not read as a config file.
func TestInlineConfigFindingsInScopeSkipsDirectories(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Network: network.Policy{Profiles: []network.Profile{network.ProfileNone}}})
	scope := f.Scopes[len(f.Scopes)-1]
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "nested"), 0o750))

	require.Empty(t, inlineConfigFindingsInScope(scope, nil, dir, nil, f.Paths))
}

// TestInlineConfigFindingRejectsAnIncompleteCredential pins that a credential
// without an env-var name, a host, or a literal value yields no finding, since
// there is nothing to move.
func TestInlineConfigFindingRejectsAnIncompleteCredential(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Network: network.Policy{Profiles: []network.Profile{network.ProfileNone}}})
	scope := f.Scopes[len(f.Scopes)-1]

	_, ok := inlineConfigFinding(scope, readback.Credential{}, false, nil, f.Paths)

	require.False(t, ok, "an empty credential cannot be moved to env.secret.yaml")
}

// TestScopeLabelNamesEveryScope pins the scope label a finding's evidence uses
// for each scope kind, including the unknown-kind fallback.
func TestScopeLabelNamesEveryScope(t *testing.T) {
	labels := map[configpaths.ScopeKind]string{
		configpaths.ScopeProject:     "project scope",
		configpaths.ScopePerSlugUser: "per-slug user scope",
		configpaths.ScopeGenericUser: "generic user scope",
		configpaths.ScopeGroup:       "group scope",
		configpaths.ScopeKind(99):    "config scope",
	}
	for kind, want := range labels {
		require.Equal(t, want, scopeLabel(kind))
	}
}

// TestConfigFindingsOrderBySummaryNotGenerationOrder pins that ConfigFindings
// orders the emitted findings by their key rather than leaving them in the order
// the finder built them: the policy finding is appended after the project-secret
// finding, but its summary sorts first.
func TestConfigFindingsOrderBySummaryNotGenerationOrder(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{
		ProvisionHostConfig: true,
		Network:             network.Policy{Profiles: []network.Profile{network.ProfileNone}},
	})
	writeSecretFile(t, f.Paths.ProjectConfigDir(), "PROJECT_KEY:\n  value: sk\n  host: api.example\n")
	tightFile(t, f.Paths.ProjectConfigDir())

	findings := ConfigFindings(f)

	require.Len(t, findings, 2)
	require.Contains(t, findings[0].Evidence.Summary, "host-config provisioning")
	require.Contains(t, findings[1].Evidence.Summary, "PROJECT_KEY")
}

// TestConfigFindingsReportsAGenericDangerousSecretWithoutWriting pins that a
// dangerous secret in the generic user scope is reported, not written: the
// applier's only secret target is the per-slug scope, so writing it would move a
// lower-precedence value up and could overwrite a per-slug entry.
func TestConfigFindingsReportsAGenericDangerousSecretWithoutWriting(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Network: network.Policy{Profiles: []network.Profile{network.ProfileNone}}})
	writeSecretFile(t, f.Paths.UserConfigDir(),
		"WIDGET_TOKEN:\n  value: sk-generic\n  host: a.example\n  allow_any_host_dangerous: true\n")
	writeSecretFile(t, f.Paths.UserSlugConfigDir(testSlug),
		"WIDGET_TOKEN:\n  value: sk-perslug\n  host: b.example\n")
	tightFile(t, f.Paths.UserSlugConfigDir(testSlug))

	findings := ConfigFindings(f)

	require.Len(t, findings, 1)
	require.Contains(t, findings[0].Evidence.Summary, "WIDGET_TOKEN")
	require.Contains(t, findings[0].Evidence.Summary, "generic user scope")
	require.Empty(t, findings[0].Writes,
		"a generic-scope dangerous secret has no in-place narrowing target")
}

// TestConfigFindingsMovesEveryProjectSecret pins that each secret in the project
// scope yields its own C1 move, not only the first.
func TestConfigFindingsMovesEveryProjectSecret(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Network: network.Policy{Profiles: []network.Profile{network.ProfileNone}}})
	writeSecretFile(t, f.Paths.ProjectConfigDir(),
		"ALPHA_KEY:\n  value: sk-a\n  host: api.example\n"+
			"BETA_KEY:\n  value: sk-b\n  host: api.example\n")
	tightFile(t, f.Paths.ProjectConfigDir())

	findings := ConfigFindings(f)

	for _, envVar := range []string{"ALPHA_KEY", "BETA_KEY"} {
		finding := findingWithSecretFor(t, findings, envVar)
		require.Len(t, finding.Writes, 2, "%s is removed and re-added", envVar)
	}
}

// TestConfigFindingsSecretFileModeSkipsATightFile pins that a secret file
// already at 0600 yields no C5 finding.
func TestConfigFindingsSecretFileModeSkipsATightFile(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Network: network.Policy{Profiles: []network.Profile{network.ProfileNone}}})
	dir := f.Paths.UserSlugConfigDir(testSlug)
	writeSecretFile(t, dir, "OPENAI_API_KEY:\n  value: sk\n  host: api.example\n")
	tightFile(t, dir)

	require.Empty(t, ConfigFindings(f), "a 0600 secret file needs no tightening")
}

// TestConfigFindingsSecretFileModeSkipsANonRegularFile pins that the secret
// file's mode is only reportable for a regular file.
func TestConfigFindingsSecretFileModeSkipsANonRegularFile(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Network: network.Policy{Profiles: []network.Profile{network.ProfileNone}}})
	dir := f.Paths.UserSlugConfigDir(testSlug)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, configpaths.EnvSecretFileName+".yaml"), 0o750))

	require.Empty(t, ConfigFindings(f), "a directory named like the secret file has no mode to tighten")
}

// TestConfigFindingsAllWildcardEgressAloneIsReported pins C4's foot-gun on its
// own: with no broad profile to narrow, an all-wildcard allow list is still
// reported rather than written empty.
func TestConfigFindingsAllWildcardEgressAloneIsReported(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Network: network.Policy{
		Profiles:    []network.Profile{network.ProfileNone},
		EgressAllow: []string{"*"},
	}})

	findings := ConfigFindings(f)

	require.Len(t, findings, 1)
	require.Equal(t, KindConfig, findings[0].Kind)
	require.Contains(t, findings[0].Evidence.Summary, "only wildcard entries")
	require.Empty(t, findings[0].Writes)
}

// TestInlineConfigFindingsInScopeReturnsNothingWhenTheDirCannotBeRead pins that
// an absent agent config dir yields no findings.
func TestInlineConfigFindingsInScopeReturnsNothingWhenTheDirCannotBeRead(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Network: network.Policy{Profiles: []network.Profile{network.ProfileNone}}})
	scope := f.Scopes[len(f.Scopes)-1]

	require.Empty(
		t,
		inlineConfigFindingsInScope(
			scope,
			nil,
			filepath.Join(t.TempDir(), "missing"),
			nil,
			f.Paths,
		),
	)
}

// TestInlineConfigFindingsInScopeSkipsALoginStore pins that a login store is
// never read as a managed config, even when its content would classify, so a
// credential store's value is not moved.
func TestInlineConfigFindingsInScopeSkipsALoginStore(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Network: network.Policy{Profiles: []network.Profile{network.ProfileNone}}})
	scope := f.Scopes[len(f.Scopes)-1]
	dir := filepath.Join(t.TempDir(), ".codex")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	testutil.WriteFile(t, dir, "auth.json",
		`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`)

	findings := inlineConfigFindingsInScope(scope, nil, dir, nil, f.Paths)

	require.Empty(t, findings, "a login store is never read as a managed config")
}

// TestInlineConfigFindingsInScopeProcessesEveryEntry pins that a directory, a
// skipped login store, and an unreadable file each pass by without stopping the
// scan, so a later valid file still yields its finding.
func TestInlineConfigFindingsInScopeProcessesEveryEntry(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Network: network.Policy{Profiles: []network.Profile{network.ProfileNone}}})
	scope := f.Scopes[len(f.Scopes)-1]
	dir := t.TempDir()
	testutil.WriteFile(t, dir, ".env", "OPENAI_API_KEY=sk-dotenv\n")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "a-nested"), 0o750))
	require.NoError(t, os.Symlink(filepath.Join(dir, "missing"), filepath.Join(dir, "b-unreadable")))
	testutil.WriteFile(t, dir, "c-opencode.jsonc",
		`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`)

	findings := inlineConfigFindingsInScope(scope, nil, dir, nil, f.Paths)

	require.Len(t, findings, 1)
	require.Contains(t, findings[0].Evidence.Summary, "OPENAI_API_KEY")
}

// TestInlineConfigFindingRequiresEachField pins that a credential missing any
// one of its env-var name, a host, or a literal value yields no finding.
func TestInlineConfigFindingRequiresEachField(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Network: network.Policy{Profiles: []network.Profile{network.ProfileNone}}})
	scope := f.Scopes[len(f.Scopes)-1]
	complete := readback.Credential{
		EnvVar:   "OPENAI_API_KEY",
		Provider: "openai",
		Hosts:    []string{"api.openai.com"},
		Value:    "sk",
	}
	without := func(edit func(*readback.Credential)) readback.Credential {
		credential := complete
		edit(&credential)
		return credential
	}

	for _, tc := range []struct {
		name       string
		credential readback.Credential
		wantOK     bool
	}{
		{name: "complete", credential: complete, wantOK: true},
		{name: "no env var", credential: without(func(c *readback.Credential) { c.EnvVar = "" })},
		{name: "no host", credential: without(func(c *readback.Credential) { c.Hosts = nil })},
		{name: "no value", credential: without(func(c *readback.Credential) { c.Value = "" })},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, ok := inlineConfigFinding(scope, tc.credential, false, nil, f.Paths)
			require.Equal(t, tc.wantOK, ok)
		})
	}
}

// TestOwnerScopePicksTheOwningLayer pins that a key the project layer owns maps
// to the project scope and every other key to the per-slug scope.
func TestOwnerScopePicksTheOwningLayer(t *testing.T) {
	f := configFacts(t, &viperconfig.Config{Network: network.Policy{Profiles: []network.Profile{network.ProfileNone}}})
	testutil.WriteFile(t, f.Paths.ProjectConfigDir(), "config.yaml", "memory: 8G\n")
	testutil.WriteFile(t, f.Paths.UserSlugConfigDir(testSlug), "config.yaml", "disk-size: 10G\n")

	require.Equal(t, ScopeProject, f.ownerScope("memory"), "the project layer owns memory")
	require.Equal(t, ScopePerSlugUser, f.ownerScope("disk-size"), "a lower layer owns disk-size")
	require.Equal(t, ScopePerSlugUser, f.ownerScope("no-such-key"))
}

// noProjectConfigPaths is a ConfigPaths whose project config dir does not
// resolve, as it does not for a bare command outside a checkout.
type noProjectConfigPaths struct{}

func (noProjectConfigPaths) UserConfigDir() string            { return "" }
func (noProjectConfigPaths) UserSlugConfigDir(string) string  { return "" }
func (noProjectConfigPaths) UserCacheDir() string             { return "" }
func (noProjectConfigPaths) UserStateDir() string             { return "" }
func (noProjectConfigPaths) UserDataDir() string              { return "" }
func (noProjectConfigPaths) UserHomeDir() (string, error)     { return "", nil }
func (noProjectConfigPaths) ProjectConfigDir() string         { return "" }
func (noProjectConfigPaths) ProjectConfigDirAbs() string      { return "" }
func (noProjectConfigPaths) ProjectDockerfile() string        { return "" }
func (noProjectConfigPaths) IgnoredWorktreeConfigDir() string { return "" }
func (noProjectConfigPaths) WorkspaceRoot() string            { return "" }

// TestOwnerScopeWithoutAProjectConfigDirIsPerSlug pins that an unowned key maps
// to the per-slug scope even when the project config dir does not resolve, so
// the ownership check is what decides, not a degenerate empty-path comparison.
func TestOwnerScopeWithoutAProjectConfigDirIsPerSlug(t *testing.T) {
	f := ConfigFacts{Paths: noProjectConfigPaths{}, Slug: testSlug}

	require.Equal(t, ScopePerSlugUser, f.ownerScope("no-such-key"))
}

// TestScopeWriteScopeMapsProjectAndOthers pins the write-scope mapping: only the
// project layer maps to the project write scope.
func TestScopeWriteScopeMapsProjectAndOthers(t *testing.T) {
	require.Equal(t, ScopeProject, scopeWriteScope(configpaths.ScopeProject))
	require.Equal(t, ScopePerSlugUser, scopeWriteScope(configpaths.ScopePerSlugUser))
	require.Equal(t, ScopePerSlugUser, scopeWriteScope(configpaths.ScopeGenericUser))
	require.Equal(t, ScopePerSlugUser, scopeWriteScope(configpaths.ScopeKind(99)))
}

// TestSortedSpecKeysReturnsAStableSortedOrder pins that a secret-spec map's keys
// are returned sorted, so findings do not depend on map iteration order.
func TestSortedSpecKeysReturnsAStableSortedOrder(t *testing.T) {
	specs := make(map[string]envsecret.SecretSpec)
	for _, key := range []string{"ECHO", "DELTA", "CHARLIE", "BRAVO", "ALPHA"} {
		specs[key] = envsecret.SecretSpec{Value: "sk"}
	}

	require.Equal(t, []string{"ALPHA", "BRAVO", "CHARLIE", "DELTA", "ECHO"}, sortedSpecKeys(specs))
}

// TestProfileListJoinsEveryProfile pins that every profile in a policy is
// rendered, not just the first.
func TestProfileListJoinsEveryProfile(t *testing.T) {
	require.Equal(t, "public, host", profileList([]network.Profile{network.ProfilePublic, network.ProfileHost}))
}

// TestSortFindingsOrdersByItsKey pins that sortFindings reorders by the key, not
// by input order, and leaves an already-ordered input unchanged.
func TestSortFindingsOrdersByItsKey(t *testing.T) {
	early := Finding{Kind: KindConfig, Evidence: Evidence{Summary: "a"}}
	middle := Finding{Kind: KindConfig, Evidence: Evidence{Summary: "b"}}
	late := Finding{Kind: KindConfig, Evidence: Evidence{Summary: "c"}}

	got := []Finding{late, middle, early}
	sortFindings(got)
	require.Equal(t, []Finding{early, middle, late}, got)

	already := []Finding{early, middle, late}
	sortFindings(already)
	require.Equal(t, []Finding{early, middle, late}, already)
}

// TestSortFindingsDiscriminatesEveryKeyComponent pins that each component of the
// ordering key takes part in the order: two findings that differ only in that
// component are still ordered by it rather than left in input order.
func TestSortFindingsDiscriminatesEveryKeyComponent(t *testing.T) {
	base := Finding{Kind: KindConfig, Evidence: Evidence{Summary: "summary"}}
	withKind := func(k Kind) Finding { finding := base; finding.Kind = k; return finding }
	withSummary := func(s string) Finding { finding := base; finding.Evidence.Summary = s; return finding }
	withWrite := func(w Write) Finding { finding := base; finding.Writes = []Write{w}; return finding }
	withWrites := func(writes []Write) Finding { finding := base; finding.Writes = writes; return finding }

	perSlug := Write{Scope: ScopePerSlugUser}
	secret := func(envVar string) Write {
		return Write{Scope: ScopePerSlugUser, Action: &SecretWrite{EnvVar: envVar}}
	}

	for _, tc := range []struct {
		name    string
		low     Finding
		high    Finding
		lowKey  string
		highKey string
		probe   func(Finding) string
	}{
		{
			name: "kind", low: withKind(KindConfig), high: withKind(KindObservation),
			lowKey: "config", highKey: "observation",
			probe: func(f Finding) string { return string(f.Kind) },
		},
		{
			name: "summary", low: withSummary("a"), high: withSummary("b"),
			lowKey: "a", highKey: "b",
			probe: func(f Finding) string { return f.Evidence.Summary },
		},
		{
			name: "write scope", low: withWrite(perSlug), high: withWrite(Write{Scope: ScopeProject}),
			lowKey: string(ScopePerSlugUser), highKey: string(ScopeProject),
			probe: func(f Finding) string { return string(f.Writes[0].Scope) },
		},
		{
			name:   "config key",
			low:    withWrite(Write{Scope: ScopePerSlugUser, Action: &ConfigKeyWrite{Key: "a"}}),
			high:   withWrite(Write{Scope: ScopePerSlugUser, Action: &ConfigKeyWrite{Key: "b"}}),
			lowKey: "a", highKey: "b",
			probe: func(f Finding) string { return keyOf(f.Writes[0]) },
		},
		{
			name: "secret env var", low: withWrite(secret("A")), high: withWrite(secret("B")),
			lowKey: "A", highKey: "B",
			probe: func(f Finding) string { return f.Writes[0].Secret().EnvVar },
		},
		{
			name:   "file mode",
			low:    withWrite(perSlug),
			high:   withWrite(Write{Scope: ScopePerSlugUser, Action: &FileModeWrite{Mode: 0o600}}),
			lowKey: "plain", highKey: "file-mode",
			probe: func(f Finding) string {
				if fileModeOf(f.Writes[0]) != nil {
					return "file-mode"
				}
				return "plain"
			},
		},
		{
			name:   "second write",
			low:    withWrites([]Write{perSlug, {Scope: ScopePerSlugUser, Action: &ConfigKeyWrite{Key: "a"}}}),
			high:   withWrites([]Write{perSlug, {Scope: ScopePerSlugUser, Action: &ConfigKeyWrite{Key: "b"}}}),
			lowKey: "a", highKey: "b",
			probe: func(f Finding) string { return keyOf(f.Writes[1]) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := []Finding{tc.high, tc.low}
			sortFindings(got)
			require.Equal(t, tc.lowKey, tc.probe(got[0]), "the lower-keyed finding sorts first")
			require.Equal(t, tc.highKey, tc.probe(got[1]))
		})
	}
}

// fileModeOf returns the write's secret-file mode change, or nil.
func fileModeOf(write Write) *FileModeWrite {
	action, _ := write.Action.(*FileModeWrite)
	return action
}

// writeNarrowsOrRelocates reports whether a write only narrows the effective
// configuration or relocates a secret to a lower-precedence scope.
func writeNarrowsOrRelocates(write Write, currentAllow []string) bool {
	switch {
	case write.ConfigKey() != nil && write.ConfigKey().Remove, fileModeOf(write) != nil, write.RendersTextOnly():
		return true
	case write.Secret() != nil:
		return !slices.Contains(write.Secret().Hosts, "*")
	case keyOf(write) == "network.profile":
		return write.ConfigKey().Value == network.ProfileNone.String()
	case keyOf(write) == "network.egress-allow":
		proposed, ok := write.ConfigKey().Value.([]string)
		return ok && isSubset(proposed, currentAllow)
	case keyOf(write) == "provision-host-config":
		return write.ConfigKey().Value == false
	default:
		return false
	}
}
