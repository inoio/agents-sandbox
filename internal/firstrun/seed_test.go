package firstrun

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/modelsdev"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretbinding"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// hermesHostConfigPath is the host path the seed test writes the config to.
const hermesHostConfigPath = ".hermes/config.yaml"

// hermesHostConfig is a host config with one inline provider key scoped by its
// entry's endpoint, the shape the seed is built around.
const hermesHostConfig = "model:\n" +
	"  provider: moonshot\n" +
	"  api_key: sk-inline\n" +
	"  base_url: https://api.custom.example/v1\n"

// seedFacts builds the facts the seed reads for the hermes host config under
// home.
func seedFacts(home string) Facts {
	return Facts{
		Agent:     "hermes",
		Slug:      "widget-abc",
		HostFiles: []string{filepath.Join(home, hermesHostConfigPath)},
	}
}

// readSeedSecrets parses the per-slug env.secret.yaml through the loader the VM
// build uses, so the assertion is on the written secret, not a byte string.
func readSeedSecrets(t *testing.T, slugDir string) map[string]envsecret.SecretSpec {
	t.Helper()
	path := filepath.Join(slugDir, "env.secret.yaml")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	ui := termiotest.NewTestMock(t)
	return envsecret.ParseSecretSpecYAMLData(path, data, &ui)
}

// TestSeedFromHostPlaceholdersStaticSecret pins the seed's core contract: a host
// config's inline static value is replaced by its ${ENVVAR} placeholder in the
// managed copy and its value lands only in env.secret.yaml — never the raw value
// in the copy.
func TestSeedFromHostPlaceholdersStaticSecret(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".hermes/config.yaml", hermesHostConfig)

	migrated, err := SeedFromHost(seedFacts(hostHome), paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, 1, migrated.Secrets)

	slugDir := paths.UserSlugConfigDir("widget-abc")
	copied, err := os.ReadFile(filepath.Join(slugDir, "hermes", "config.yaml"))
	require.NoError(t, err)
	require.Contains(t, string(copied), "${MOONSHOT_API_KEY}")
	require.NotContains(t, string(copied), "sk-inline", "the raw value never reaches the copy")

	copiedInfo, err := os.Stat(filepath.Join(slugDir, "hermes", "config.yaml"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o644), copiedInfo.Mode().Perm(),
		"the managed config is ordinary configuration, written 0o644")

	secrets := readSeedSecrets(t, slugDir)
	require.Equal(t, envsecret.SecretSpec{
		Value:       "sk-inline",
		Hosts:       []string{"api.custom.example"},
		Placeholder: "${MOONSHOT_API_KEY}",
	}, secrets["MOONSHOT_API_KEY"])
}

// TestSeedFromHostWarnsOfAProjectMentionOfANewSecret pins that the project
// scope does not refuse a new binding, and that the seed says when project
// config already mentions the name.
func TestSeedFromHostWarnsOfAProjectMentionOfANewSecret(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".hermes/config.yaml", hermesHostConfig)
	projectConfig := filepath.Join(paths.ProjectConfigDir(), "hermes", "config.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(projectConfig), 0o700))
	require.NoError(t, os.WriteFile(projectConfig, []byte("key: ${MOONSHOT_API_KEY}\n"), 0o600))

	// A secret declared before the seed sorts ahead of the new one.
	require.NoError(t, envsecret.WriteSecretSpec(paths.UserSlugConfigDir("widget-abc"), "A_EARLIER",
		envsecret.SecretSpec{Value: "v", Hosts: []string{"api.example"}, Placeholder: "${A_EARLIER}"}))

	seeded, err := SeedFromHost(seedFacts(hostHome), paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, 1, seeded.Secrets)
	require.Len(t, seeded.ProjectReferenceWarnings, 1)
	require.Contains(t, seeded.ProjectReferenceWarnings[0], projectConfig)

	again, err := SeedFromHost(seedFacts(hostHome), paths, hostHome, SeedOptions{})

	require.ErrorContains(t, err, "already exist")
	require.Empty(t, again.ProjectReferenceWarnings, "nothing new was bound")
}

// TestSeedFromHostDropsLoginEntry pins invariant 2: a login store is never
// copied into the managed scope and writes no secret.
func TestSeedFromHostDropsLoginEntry(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".codex/auth.json", `{"tokens":{"access_token":"sk-oauth-secret"}}`)

	migrated, err := SeedFromHost(Facts{
		Agent:     "codex",
		Slug:      "widget-abc",
		HostFiles: []string{filepath.Join(hostHome, ".codex/auth.json")},
	}, paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	require.Zero(t, migrated.Secrets)

	slugDir := paths.UserSlugConfigDir("widget-abc")
	_, copyErr := os.Stat(filepath.Join(slugDir, "codex", "auth.json"))
	require.True(t, os.IsNotExist(copyErr), "a login store is never copied")
	_, secretErr := os.Stat(filepath.Join(slugDir, "env.secret.yaml"))
	require.True(t, os.IsNotExist(secretErr), "a login writes no secret")
}

// TestSeedFromHostDerivesHostFromTheEntry pins invariant 5: the secret's host is
// the endpoint its own config entry names, not a curated provider table.
func TestSeedFromHostDerivesHostFromTheEntry(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".hermes/config.yaml",
		"model:\n  provider: moonshot\n  api_key: sk-inline\n"+
			"  base_url: https://api.notcurated.example:8443/v1\n")

	_, err := SeedFromHost(seedFacts(hostHome), paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	secrets := readSeedSecrets(t, paths.UserSlugConfigDir("widget-abc"))
	require.Equal(t, []string{"api.notcurated.example"}, secrets["MOONSHOT_API_KEY"].Hosts,
		"the host comes from the entry's base_url, with scheme, port, and path dropped")
}

// TestSeedFromHostWritesOnlyThePerSlugScope pins that the seed never writes to
// the project scope: both the managed copy and the secret stay under the
// per-slug user scope.
func TestSeedFromHostWritesOnlyThePerSlugScope(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".hermes/config.yaml", hermesHostConfig)

	_, err := SeedFromHost(seedFacts(hostHome), paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	_, projectCopyErr := os.Stat(filepath.Join(paths.ProjectConfigDir(), "hermes", "config.yaml"))
	require.True(t, os.IsNotExist(projectCopyErr), "no managed copy in the project scope")
	_, projectSecretErr := os.Stat(filepath.Join(paths.ProjectConfigDir(), "env.secret.yaml"))
	require.True(t, os.IsNotExist(projectSecretErr), "no secret in the project scope")
	_, perSlugErr := os.Stat(filepath.Join(paths.UserSlugConfigDir("widget-abc"), "hermes", "config.yaml"))
	require.NoError(t, perSlugErr, "the managed copy lands in the per-slug user scope")
}

// TestSeedFromHostReportsAnUndecodableFile pins the reporting contract: a file
// of a known format that does not decode is reported and left unseeded, while a
// readable sibling is still seeded.
func TestSeedFromHostReportsAnUndecodableFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".hermes/config.yaml", hermesHostConfig)
	writeHostFile(t, hostHome, ".hermes/config-broken.yaml",
		"model:\n  provider: openai\n  api_key: sk\nbroken: !!int notanint\n")

	migrated, err := SeedFromHost(Facts{
		Agent: "hermes",
		Slug:  "widget-abc",
		HostFiles: []string{
			filepath.Join(hostHome, ".hermes/config.yaml"),
			filepath.Join(hostHome, ".hermes/config-broken.yaml"),
		},
	}, paths, hostHome, SeedOptions{})

	require.Equal(t, 1, migrated.Secrets, "the readable sibling is still seeded")
	require.Error(t, err, "the undecodable file is reported")
	require.Contains(t, err.Error(), "config-broken.yaml")
	require.NotContains(t, err.Error(), "merges no snippet",
		"an unseedable-only report must not name the unmergeable clause")
	_, copyErr := os.Stat(filepath.Join(paths.UserSlugConfigDir("widget-abc"), "hermes", "config-broken.yaml"))
	require.True(t, os.IsNotExist(copyErr), "an undecodable file is never copied raw")
}

// TestSeedFromHostSilentlySkipsANonConfigFile pins the expected-skip contract:
// an agent's provision rules select broadly (`**`), so a `.txt` in the tree is
// skipped silently rather than reported as a failure.
func TestSeedFromHostSilentlySkipsANonConfigFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".hermes/config.yaml", hermesHostConfig)
	writeHostFile(t, hostHome, ".hermes/notes.txt", "provider: moonshot\napi_key: sk-raw\n")

	migrated, err := SeedFromHost(Facts{
		Agent: "hermes",
		Slug:  "widget-abc",
		HostFiles: []string{
			filepath.Join(hostHome, ".hermes/config.yaml"),
			filepath.Join(hostHome, ".hermes/notes.txt"),
		},
	}, paths, hostHome, SeedOptions{})

	require.NoError(t, err, "a non-config file is an expected skip, not a failure")
	require.Equal(t, 1, migrated.Secrets)
	_, copyErr := os.Stat(filepath.Join(paths.UserSlugConfigDir("widget-abc"), "hermes", "notes.txt"))
	require.True(t, os.IsNotExist(copyErr), "a non-config file is never copied")
}

// TestSeedFromHostSkipsANonMergeableConfigFile pins that a known-format host
// file the agent's merge never reads is skipped and reported, while a mergeable
// snippet is still seeded: for opencode2, config.json is not matched by
// opencode*.json*, so a managed copy of it would take no effect.
func TestSeedFromHostSkipsANonMergeableConfigFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc",
		`{"provider":{"openai":{"options":{"apiKey":"sk-good",`+
			`"baseURL":"https://api.openai.com/v1"}}}}`)
	writeHostFile(t, hostHome, ".config/opencode/config.json", `{"theme":"dark"}`)

	migrated, err := SeedFromHost(Facts{
		Agent: "opencode2",
		Slug:  "widget-abc",
		HostFiles: []string{
			filepath.Join(hostHome, ".config/opencode/opencode.jsonc"),
			filepath.Join(hostHome, ".config/opencode/config.json"),
		},
	}, paths, hostHome, SeedOptions{})

	require.Equal(t, 1, migrated.Secrets, "the mergeable snippet is still seeded")
	require.Error(t, err, "the non-mergeable config file is reported")
	require.Contains(t, err.Error(), "config.json")
	require.Contains(t, err.Error(), "merges no snippet")
	require.NotContains(t, err.Error(), "could not be seeded",
		"an unmergeable-only report must not name the unseedable clause")
	slugDir := paths.UserSlugConfigDir("widget-abc")
	require.Contains(t, readSlugFile(t, slugDir, "opencode2", "opencode.jsonc"), "${OPENAI_API_KEY}")
	_, configCopyErr := os.Stat(filepath.Join(slugDir, "opencode2", "config.json"))
	require.True(t, os.IsNotExist(configCopyErr),
		"a non-mergeable config file is never written as an ineffective managed file")
}

// TestSeedFromHostRefusesAnMCPAuthorizationHeader pins the Critical guard: an
// MCP entry's Authorization header is not a classified credential, so without
// the secret-shaped-key guard its raw value would reach the managed config. The
// whole file is left unseeded and reported.
func TestSeedFromHostRefusesAnMCPAuthorizationHeader(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc",
		`{"mcp":{"github":{"headers":{"Authorization":"Bearer sk-mcp-secret"}}}}`)

	migrated, err := SeedFromHost(Facts{
		Agent:     "opencode2",
		Slug:      "widget-abc",
		HostFiles: []string{filepath.Join(hostHome, ".config/opencode/opencode.jsonc")},
	}, paths, hostHome, SeedOptions{})

	require.Zero(t, migrated.Secrets)
	require.Error(t, err, "a raw Authorization header must refuse the file")
	slugDir := paths.UserSlugConfigDir("widget-abc")
	_, copyErr := os.Stat(filepath.Join(slugDir, "opencode2", "opencode.jsonc"))
	require.True(t, os.IsNotExist(copyErr), "the file is never copied with a raw Authorization header")
}

// TestSeedFromHostRefusesAnUndeclaredAccessToken pins the guard for a provider
// entry key outside the recognized set: options.accessToken is not classified,
// so its raw value must refuse the file rather than be copied.
func TestSeedFromHostRefusesAnUndeclaredAccessToken(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc",
		`{"provider":{"openai":{"options":{"accessToken":"sk-raw-inline",`+
			`"baseURL":"https://api.openai.com/v1"}}}}`)

	migrated, err := SeedFromHost(Facts{
		Agent:     "opencode2",
		Slug:      "widget-abc",
		HostFiles: []string{filepath.Join(hostHome, ".config/opencode/opencode.jsonc")},
	}, paths, hostHome, SeedOptions{})

	require.Zero(t, migrated.Secrets)
	require.Error(t, err)
	_, copyErr := os.Stat(filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2", "opencode.jsonc"))
	require.True(t, os.IsNotExist(copyErr))
}

// TestSeedFromHostRefusesAnUndeclaredSecretArray pins the Critical guard for a
// secret-shaped key holding an array of raw strings: the array's raw value must
// refuse the whole file rather than be copied verbatim into the managed config.
func TestSeedFromHostRefusesAnUndeclaredSecretArray(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc", `{"apiKeys":["sk-raw"]}`)

	migrated, err := SeedFromHost(Facts{
		Agent:     "opencode2",
		Slug:      "widget-abc",
		HostFiles: []string{filepath.Join(hostHome, ".config/opencode/opencode.jsonc")},
	}, paths, hostHome, SeedOptions{})

	require.Zero(t, migrated.Secrets)
	require.Error(t, err, "a raw secret in an array under a secret-shaped key must refuse the file")
	_, copyErr := os.Stat(filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2", "opencode.jsonc"))
	require.True(t, os.IsNotExist(copyErr), "the file is never copied with a raw array secret")
}

// TestSeedFromHostRefusesAPluralSecretFamilyKey pins the Critical guard for a
// plural secret-list key: the Critical's own example {"tokens":["sk-raw"]} must
// refuse the whole file rather than copy the raw value into the managed config.
func TestSeedFromHostRefusesAPluralSecretFamilyKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc", `{"tokens":["sk-raw"]}`)

	migrated, err := SeedFromHost(Facts{
		Agent:     "opencode2",
		Slug:      "widget-abc",
		HostFiles: []string{filepath.Join(hostHome, ".config/opencode/opencode.jsonc")},
	}, paths, hostHome, SeedOptions{})

	require.Zero(t, migrated.Secrets)
	require.Error(t, err, "a raw secret under a plural secret-list key must refuse the file")
	_, copyErr := os.Stat(filepath.Join(paths.UserSlugConfigDir("widget-abc"), "opencode2", "opencode.jsonc"))
	require.True(t, os.IsNotExist(copyErr), "the file is never copied with a raw plural-key secret")
}

// TestSeedFromHostAcceptsAPluralKeyOfReferences pins that the widened key match
// does not over-refuse the seed: a plural key whose values are all non-strings
// (a token count) is migrated.Secrets, and a plural key of the credential's own
// reference-shaped value is accepted by the guard.
func TestSeedFromHostAcceptsAPluralKeyOfReferences(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc",
		`{"provider":{"openai":{"options":{"apiKey":"sk-good",`+
			`"baseURL":"https://api.openai.com/v1"}}},"tokens":[4096,true,null]}`)

	migrated, err := SeedFromHost(Facts{
		Agent:     "opencode2",
		Slug:      "widget-abc",
		HostFiles: []string{filepath.Join(hostHome, ".config/opencode/opencode.jsonc")},
	}, paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, 1, migrated.Secrets, "a plural key of non-string values is still seeded")
}

// TestSeedFromHostRefusesOnlyTheLeakingFile pins that a refused file does not
// stop the seed: a clean sibling is still migrated.Secrets and copied, while the file
// with an undeclared secret-shaped value is left unseeded and named.
func TestSeedFromHostRefusesOnlyTheLeakingFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".config/opencode/opencode-good.jsonc",
		`{"provider":{"openai":{"options":{"apiKey":"sk-good",`+
			`"baseURL":"https://api.openai.com/v1"}}}}`)
	writeHostFile(t, hostHome, ".config/opencode/opencode-bad.jsonc",
		`{"mcp":{"github":{"headers":{"Authorization":"Bearer sk-mcp-secret"}}}}`)

	migrated, err := SeedFromHost(Facts{
		Agent: "opencode2",
		Slug:  "widget-abc",
		HostFiles: []string{
			filepath.Join(hostHome, ".config/opencode/opencode-good.jsonc"),
			filepath.Join(hostHome, ".config/opencode/opencode-bad.jsonc"),
		},
	}, paths, hostHome, SeedOptions{})

	require.Equal(t, 1, migrated.Secrets, "the clean sibling is still seeded")
	require.Error(t, err)
	require.Contains(t, err.Error(), "opencode-bad.jsonc")
	slugDir := paths.UserSlugConfigDir("widget-abc")
	require.Contains(t, readSlugFile(t, slugDir, "opencode2", "opencode-good.jsonc"), "${OPENAI_API_KEY}")
	_, badCopyErr := os.Stat(filepath.Join(slugDir, "opencode2", "opencode-bad.jsonc"))
	require.True(t, os.IsNotExist(badCopyErr), "the leaking file is left unseeded")
}

// readSlugFile reads a file under the per-slug agent config dir, failing the
// test if it is absent.
func readSlugFile(t *testing.T, slugDir, agentDir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(slugDir, agentDir, name))
	require.NoError(t, err)
	return string(data)
}

// TestSeedFromHostLeavesAnUnscopableFileUnseeded pins the no-raw-value guard: a
// config whose credential has no derivable host cannot be seeded, so the whole
// file is left unseeded rather than copied with its raw value.
func TestSeedFromHostLeavesAnUnscopableFileUnseeded(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".hermes/config.yaml", "model:\n  provider: moonshot\n  api_key: sk-inline\n")

	migrated, err := SeedFromHost(seedFacts(hostHome), paths, hostHome, SeedOptions{})

	require.Zero(t, migrated.Secrets)
	require.Error(t, err)
	slugDir := paths.UserSlugConfigDir("widget-abc")
	_, copyErr := os.Stat(filepath.Join(slugDir, "hermes", "config.yaml"))
	require.True(t, os.IsNotExist(copyErr), "a file with an unscopable credential is never copied raw")
	_, secretErr := os.Stat(filepath.Join(slugDir, "env.secret.yaml"))
	require.True(t, os.IsNotExist(secretErr), "no secret is written for an unscopable credential")
}

// TestSeedFromHostRejectsAnEmptySlug pins that the seed needs a repo slug for
// the per-slug scope it writes into: without one there is nowhere to seed.
func TestSeedFromHostRejectsAnEmptySlug(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	migrated, err := SeedFromHost(Facts{Agent: "hermes"}, configpaths.Get(), t.TempDir(), SeedOptions{})

	require.Error(t, err)
	require.Zero(t, migrated.Secrets)
}

// TestSeedFromHostRejectsAnUnknownAgent pins that the seed resolves the agent
// profile before touching the host config.
func TestSeedFromHostRejectsAnUnknownAgent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	migrated, err := SeedFromHost(
		Facts{Agent: "not-a-registered-agent", Slug: "widget-abc"},
		configpaths.Get(),
		t.TempDir(), SeedOptions{},
	)

	require.Error(t, err)
	require.Zero(t, migrated.Secrets)
}

// TestSeedFromHostRejectsAnInvalidAgentConfigDirName pins that the seed
// surfaces ConfigDirNames' invalid-name refusal rather than writing into a
// wrong or parent-traversing scope.
func TestSeedFromHostRejectsAnInvalidAgentConfigDirName(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	agent.Register(badConfigDirAgent{})

	migrated, err := SeedFromHost(
		Facts{Agent: badConfigDirAgent{}.Name(), Slug: "widget-abc"},
		configpaths.Get(),
		t.TempDir(), SeedOptions{},
	)

	require.Error(t, err)
	require.Zero(t, migrated.Secrets)
	require.Error(t, errors.Unwrap(err), "the config-dir-names error must be wrapped, not flattened")
}

// TestSeedFromHostReportsAnOverCapFile pins the bounded read: a host file over
// the read-back cap is left unseeded and reported rather than loaded raw.
func TestSeedFromHostReportsAnOverCapFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, hermesHostConfigPath, strings.Repeat("x", readback.MaxHashedBytes+1))

	migrated, err := SeedFromHost(seedFacts(hostHome), paths, hostHome, SeedOptions{})

	require.Zero(t, migrated.Secrets)
	require.Error(t, err)
}

// TestSeedFromHostReportsAnUnwritableSecretFile pins the secret-write failure
// path: a per-slug secret file the writer cannot edit leaves the whole file
// unseeded and reported, so no placeholder is written without its secret.
func TestSeedFromHostReportsAnUnwritableSecretFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, hermesHostConfigPath, hermesHostConfig)
	scopeDir := paths.UserSlugConfigDir("widget-abc")
	require.NoError(t, os.WriteFile(
		filepath.Join(scopeDir, "env.secret.yaml"),
		[]byte("\tnot: [valid"),
		0o600,
	))

	migrated, err := SeedFromHost(seedFacts(hostHome), paths, hostHome, SeedOptions{})

	require.Zero(t, migrated.Secrets)
	require.Error(t, err)
}

// TestInstallHostFileReportsOnlyTheSecretsAConflictLeft pins that a conflict
// after an earlier secret write reports the secret that is on disk and never
// names the one the conflict did not install.
func TestInstallHostFileReportsOnlyTheSecretsAConflictLeft(t *testing.T) {
	restoreSecret := writeTransferSecret
	t.Cleanup(func() { writeTransferSecret = restoreSecret })
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	scopeDir := paths.UserSlugConfigDir("widget-abc")
	run := testSeedRun(paths, scopeDir, filepath.Join(scopeDir, "hermes"))
	file := admittedFile{
		hostPath:      "/host/config.yaml",
		path:          "config.yaml",
		placeholdered: "api_key: ${KEY}\n",
		credentials: []readback.Credential{
			{EnvVar: "A_API_KEY", Value: "sk-a", Hosts: []string{"a.example"}},
			{EnvVar: "B_API_KEY", Value: "sk-b", Hosts: []string{"b.example"}},
		},
		newBindings: []readback.Credential{
			{EnvVar: "A_API_KEY", Value: "sk-a-secret", Hosts: []string{"a.example"}},
			{EnvVar: "B_API_KEY", Value: "sk-b-secret", Hosts: []string{"b.example"}},
		},
	}
	writes := 0
	writeTransferSecret = func(dir string, credential readback.Credential) (envsecret.SecretEdit, error) {
		writes++
		if writes == 1 {
			return restoreSecret(dir, credential)
		}
		current, readErr := os.ReadFile(run.secretFile())
		require.NoError(t, readErr)
		competing := string(current) + "OPERATOR: {value: user-secret-value, hosts: [mine.example]}\n"
		require.NoError(t, os.WriteFile(run.secretFile(), []byte(competing), 0o600))
		return envsecret.SecretEdit{}, fmt.Errorf("firstrun: write secret %s: secret %q in %s: %w",
			credential.EnvVar, credential.EnvVar, run.secretFile(), envsecret.ErrSecretFileChanged)
	}

	outcome, err := run.installHostFile(file)

	require.ErrorIs(t, err, envsecret.ErrSecretFileChanged)
	require.Zero(t, outcome.migrated)
	require.Equal(t, run.secretFile(), outcome.changedSecretFile)
	require.True(t, outcome.secretWriteConflict)
	require.Equal(t, []string{"A_API_KEY"}, outcome.writtenSecrets)
	content, readErr := os.ReadFile(run.secretFile())
	require.NoError(t, readErr)
	require.Contains(t, string(content), "A_API_KEY")
	require.Contains(t, string(content), "OPERATOR")
	require.NotContains(t, string(content), "B_API_KEY")
	require.NoFileExists(t, filepath.Join(run.targetDir, "config.yaml"))
	var skips seedSkips
	skips.addInstall(outcome)
	warning := skips.err()
	require.ErrorContains(t, warning, run.secretFile())
	require.ErrorContains(t, warning, "conflict")
	require.ErrorContains(t, warning, "the install wrote A_API_KEY there")
	require.NotContains(t, warning.Error(), "B_API_KEY")
	require.NotContains(t, warning.Error(), "user-secret-value")
}

// TestWriteSeedSecretsPreservesTheCause pins the ERRORF_WRAP contract of the
// shared secret writer: a write failure keeps its cause reachable, so a caller
// can tell the failure apart.
func TestWriteSeedSecretsPreservesTheCause(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "env.secret.yaml"), []byte("\tnot: [valid"), 0o600))

	written, err := writeSeedSecrets(dir, []readback.Credential{{
		EnvVar: "MOONSHOT_API_KEY", Value: "sk-inline", Hosts: []string{"h"},
	}})

	require.Error(t, err)
	require.Error(t, errors.Unwrap(err), "the secret-write error must be wrapped, not flattened")
	require.Empty(t, written, "a failed secret is not reported as written")
}

// TestWriteSeedSecretsRecordsTheInstalledNameOnErrInstalled pins that a write
// whose bytes were installed before a durability error still reports its name
// while returning the error unchanged.
func TestWriteSeedSecretsRecordsTheInstalledNameOnErrInstalled(t *testing.T) {
	restore := writeTransferSecret
	t.Cleanup(func() { writeTransferSecret = restore })
	errInstalled := fmt.Errorf("sync dir: %w", atomicwrite.ErrInstalled)
	writeTransferSecret = func(string, readback.Credential) (envsecret.SecretEdit, error) {
		return envsecret.SecretEdit{}, errInstalled
	}

	written, err := writeSeedSecrets(t.TempDir(), []readback.Credential{{
		EnvVar: "MOONSHOT_API_KEY", Value: "sk-inline", Hosts: []string{"h"},
	}})

	require.Equal(t, []string{"MOONSHOT_API_KEY"}, written)
	require.ErrorIs(t, err, atomicwrite.ErrInstalled)
	require.Equal(t, errInstalled, err, "the error must be returned unchanged")
}

// TestWriteSeedSecretsReturnsTheNamesItWrote pins that a successful write
// returns every installed env-var name to the caller.
func TestWriteSeedSecretsReturnsTheNamesItWrote(t *testing.T) {
	dir := t.TempDir()

	written, err := writeSeedSecrets(dir, []readback.Credential{
		{EnvVar: "A_API_KEY", Value: "sk-a", Hosts: []string{"a.example"}},
		{EnvVar: "B_API_KEY", Value: "sk-b", Hosts: []string{"b.example"}},
	})

	require.NoError(t, err)
	require.Equal(t, []string{"A_API_KEY", "B_API_KEY"}, written)
	secrets := readSeedSecrets(t, dir)
	require.Equal(t, "sk-a", secrets["A_API_KEY"].Value)
	require.Equal(t, "sk-b", secrets["B_API_KEY"].Value)
}

// TestSeedSkipsNamesBothAConflictAndTheChangedSecretFile pins that a secret
// conflict keeps the changed-file clause the conflict reason is appended to.
func TestSeedSkipsNamesBothAConflictAndTheChangedSecretFile(t *testing.T) {
	err := seedSkips{
		changedSecretFile:   "/secret/env.secret.yaml",
		secretWriteConflict: true,
		writtenSecrets:      []string{"X_API_KEY"},
	}.err()

	require.ErrorContains(t, err,
		"left /secret/env.secret.yaml as it is, because it changed during a failed install: "+
			"a secret write conflicted with another writer's edit")
	require.ErrorContains(t, err, "the install wrote X_API_KEY there")
}

// TestSeedFromHostReportsAFailedManagedWrite pins the managed-config write
// failure: when the target cannot be written, the file is left unseeded and
// reported. The config holds no credential, so no secret is written first.
func TestSeedFromHostReportsAFailedManagedWrite(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, hermesHostConfigPath, "model:\n  provider: moonshot\n")
	scopeDir := paths.UserSlugConfigDir("widget-abc")
	require.NoError(t, os.WriteFile(filepath.Join(scopeDir, "hermes"), []byte("x"), 0o644))

	migrated, err := SeedFromHost(seedFacts(hostHome), paths, hostHome, SeedOptions{})

	require.Zero(t, migrated.Secrets)
	require.Error(t, err)
}

// TestSeedHostFilePreservesTheManagedWriteCause pins the ERRORF_WRAP
// contract of the managed-config write: the OS cause stays reachable through the
// wrapper, so a caller can tell the write failure apart.
func TestSeedHostFilePreservesTheManagedWriteCause(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, hermesHostConfigPath, "model:\n  provider: moonshot\n")
	scopeDir := paths.UserSlugConfigDir("widget-abc")
	targetDir := filepath.Join(scopeDir, "hermes")
	require.NoError(t, os.WriteFile(targetDir, []byte("x"), 0o644))

	migrated, err := seedOneFile(testSeedRun(paths, scopeDir, targetDir), hostHome)

	require.Error(t, err)
	require.Zero(t, migrated)
	require.ErrorIs(t, err, syscall.ENOTDIR, "the OS cause must stay reachable through the wrapper")
}

// TestSeedHostFileReportsZeroOnEachFailure pins the returned migration count
// on every failure path: SeedFromHost discards the count when the error is
// returned, so each path is only observable through a direct call.
func TestSeedHostFileReportsZeroOnEachFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()

	t.Run("over the read cap", func(t *testing.T) {
		hostHome := t.TempDir()
		writeHostFile(t, hostHome, hermesHostConfigPath, strings.Repeat("x", readback.MaxHashedBytes+1))
		scopeDir := paths.UserSlugConfigDir("slug-overcap")
		migrated, err := seedOneFile(testSeedRun(paths, scopeDir, filepath.Join(scopeDir, "hermes")), hostHome)
		require.Error(t, err)
		require.Zero(t, migrated)
	})

	t.Run("an undecodable config", func(t *testing.T) {
		hostHome := t.TempDir()
		writeHostFile(t, hostHome, hermesHostConfigPath,
			"model:\n  provider: openai\n  api_key: sk\nbroken: !!int notanint\n")
		scopeDir := paths.UserSlugConfigDir("slug-undecodable")
		migrated, err := seedOneFile(testSeedRun(paths, scopeDir, filepath.Join(scopeDir, "hermes")), hostHome)
		require.Error(t, err)
		require.Zero(t, migrated)
	})

	t.Run("an unscopable credential", func(t *testing.T) {
		hostHome := t.TempDir()
		writeHostFile(t, hostHome, hermesHostConfigPath, "model:\n  provider: moonshot\n  api_key: sk-inline\n")
		scopeDir := paths.UserSlugConfigDir("slug-unscopable")
		migrated, err := seedOneFile(testSeedRun(paths, scopeDir, filepath.Join(scopeDir, "hermes")), hostHome)
		require.Error(t, err)
		require.Zero(t, migrated)
	})

	t.Run("an unwritable secret file", func(t *testing.T) {
		hostHome := t.TempDir()
		writeHostFile(t, hostHome, hermesHostConfigPath, hermesHostConfig)
		scopeDir := paths.UserSlugConfigDir("slug-secret")
		require.NoError(t, os.WriteFile(filepath.Join(scopeDir, "env.secret.yaml"), []byte("\tnot: [valid"), 0o600))
		migrated, err := seedOneFile(testSeedRun(paths, scopeDir, filepath.Join(scopeDir, "hermes")), hostHome)
		require.Error(t, err)
		require.Zero(t, migrated)
	})

	t.Run("a failed managed write", func(t *testing.T) {
		hostHome := t.TempDir()
		writeHostFile(t, hostHome, hermesHostConfigPath, hermesHostConfig)
		scopeDir := paths.UserSlugConfigDir("slug-managed")
		targetDir := filepath.Join(scopeDir, "hermes")
		require.NoError(t, os.WriteFile(targetDir, []byte("x"), 0o644))
		migrated, err := seedOneFile(testSeedRun(paths, scopeDir, targetDir), hostHome)
		require.Error(t, err)
		require.Zero(t, migrated)
	})
}

// TestHostRelativePathFallsBackOutsideHome pins the fallback: a path outside the
// host home is reduced to its base name, so the classifier still gets a
// meaningful trailing element rather than a parent-traversing path.
func TestHostRelativePathFallsBackOutsideHome(t *testing.T) {
	hostHome := t.TempDir()

	got := hostRelativePath(hostHome, filepath.Join(t.TempDir(), "elsewhere", "config.yaml"))

	require.Equal(t, "config.yaml", got)
}

// TestHostRelativePathFallsBackWhenRelFails pins the fallback for a host home and
// path that cannot be relativized (one relative, one absolute): the base name is
// used rather than an empty key.
func TestHostRelativePathFallsBackWhenRelFails(t *testing.T) {
	got := hostRelativePath("relative/home", filepath.Join(string(filepath.Separator), "abs", "config.yaml"))

	require.Equal(t, "config.yaml", got)
}

// TestHostRelativePathFallsBackAboveHome pins the parent case: a path that is
// the host home's parent relativizes to "..", which is not a usable home-relative
// key, so it falls back to the base name.
func TestHostRelativePathFallsBackAboveHome(t *testing.T) {
	hostHome := filepath.Join(t.TempDir(), "home")

	got := hostRelativePath(hostHome, filepath.Dir(hostHome))

	require.Equal(t, filepath.Base(filepath.Dir(hostHome)), got)
}

// TestPlaceholderStaticValuesRefusesAnUnmigratableCredential pins the guard's
// contract for each missing field: a credential with no value or no host cannot
// be migrated.Secrets, so the whole file is refused rather than copied with a raw value
// or an orphan placeholder. A credential with no env-var name is refused too,
// but by the sanitizer downstream rather than this guard. The content holds the
// value under an ordinary key, so the refuse-undeclared-secret guard does not
// mask the field guard by refusing for its own reason. The no-value row names an
// unknown format: for a known format the sanitizer refuses an empty value for
// its own reason (the empty-value substitution cannot decode), which would mask
// the guard, so only an unknown-format path makes the missing value observable.
func TestPlaceholderStaticValuesRefusesAnUnmigratableCredential(t *testing.T) {
	const knownPath = ".hermes/config.yaml"
	content := []byte("model:\n  name: sk-inline\n")
	tests := []struct {
		name        string
		path        string
		credential  readback.Credential
		wantRefused bool
	}{
		{
			name:        "no env-var name",
			path:        knownPath,
			credential:  readback.Credential{Value: "sk-inline", Hosts: []string{"h"}},
			wantRefused: true,
		},
		{
			name:        "no value",
			path:        "notes.txt",
			credential:  readback.Credential{EnvVar: "MOONSHOT_API_KEY", Hosts: []string{"h"}},
			wantRefused: true,
		},
		{
			name:        "no host",
			path:        knownPath,
			credential:  readback.Credential{EnvVar: "MOONSHOT_API_KEY", Value: "sk-inline"},
			wantRefused: true,
		},
		{
			name:       "migratable",
			path:       knownPath,
			credential: readback.Credential{EnvVar: "MOONSHOT_API_KEY", Value: "sk-inline", Hosts: []string{"h"}},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, ok := placeholderStaticValues(test.path, content, []readback.Credential{test.credential}, "")
			if test.wantRefused {
				require.False(t, ok, "a credential missing a field must refuse the file")
				require.Empty(t, got)
				return
			}
			require.True(t, ok)
			require.Contains(t, got, "${MOONSHOT_API_KEY}")
			require.NotContains(t, got, "sk-inline")
		})
	}
}

// TestSeedFromHostSeedsEveryFileInTheList pins the accumulator: every
// seedable host file is migrated.Secrets, so the returned count is the sum, not the
// last file's count.
func TestSeedFromHostSeedsEveryFileInTheList(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".hermes/config.yaml", hermesHostConfig)
	writeHostFile(t, hostHome, ".hermes/config-second.yaml",
		"model:\n  provider: openai\n  api_key: sk-second\n  base_url: https://api.openai.com/v1\n")

	migrated, err := SeedFromHost(Facts{
		Agent: "hermes",
		Slug:  "widget-abc",
		HostFiles: []string{
			filepath.Join(hostHome, ".hermes/config.yaml"),
			filepath.Join(hostHome, ".hermes/config-second.yaml"),
		},
	}, paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, 2, migrated.Secrets, "both seedable files must contribute to the count")
}

// TestSeedFromHostContinuesPastASkippedFile pins that a skip does not end the
// loop: a skipped file earlier in the list must not stop a later seedable file
// from being migrated.Secrets.
func TestSeedFromHostContinuesPastASkippedFile(t *testing.T) {
	t.Run("an inline-credential store", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		hostHome := t.TempDir()
		writeHostFile(t, hostHome, ".local/share/opencode/auth.json", `{"openai":{"type":"api","key":"sk-a"}}`)
		writeHostFile(t, hostHome, ".config/opencode/opencode.jsonc",
			`{"provider":{"openai":{"options":{"apiKey":"sk-good",`+
				`"baseURL":"https://api.openai.com/v1"}}}}`)

		migrated, err := SeedFromHost(Facts{
			Agent: "opencode2",
			Slug:  "widget-abc",
			HostFiles: []string{
				filepath.Join(hostHome, ".local/share/opencode/auth.json"),
				filepath.Join(hostHome, ".config/opencode/opencode.jsonc"),
			},
		}, paths, hostHome, SeedOptions{})

		require.NoError(t, err)
		require.Equal(t, 1, migrated.Secrets, "a skipped value store must not stop the later seedable file")
	})

	t.Run("a non-config file", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		hostHome := t.TempDir()
		writeHostFile(t, hostHome, ".hermes/notes.txt", "provider: moonshot\napi_key: sk-raw\n")
		writeHostFile(t, hostHome, ".hermes/config.yaml", hermesHostConfig)

		migrated, err := SeedFromHost(Facts{
			Agent: "hermes",
			Slug:  "widget-abc",
			HostFiles: []string{
				filepath.Join(hostHome, ".hermes/notes.txt"),
				filepath.Join(hostHome, ".hermes/config.yaml"),
			},
		}, paths, hostHome, SeedOptions{})

		require.NoError(t, err)
		require.Equal(t, 1, migrated.Secrets, "a skipped non-config file must not stop the later seedable file")
	})

	t.Run("a non-mergeable config file", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		hostHome := t.TempDir()
		writeHostFile(t, hostHome, ".hermes/settings.yaml", "model:\n  provider: openai\n")
		writeHostFile(t, hostHome, ".hermes/config.yaml", hermesHostConfig)

		migrated, err := SeedFromHost(Facts{
			Agent: "hermes",
			Slug:  "widget-abc",
			HostFiles: []string{
				filepath.Join(hostHome, ".hermes/settings.yaml"),
				filepath.Join(hostHome, ".hermes/config.yaml"),
			},
		}, paths, hostHome, SeedOptions{})

		require.Equal(t, 1, migrated.Secrets, "a skipped non-mergeable file must not stop the later seedable file")
		require.Error(t, err, "the non-mergeable file is still reported")
	})
}

func TestTruncatedListNamesTheFirstTenPaths(t *testing.T) {
	paths := make([]string, 12)
	for i := range paths {
		paths[i] = fmt.Sprintf("/home/dev/.claude/skills/s%02d.md", i)
	}

	require.Equal(t, strings.Join(paths[:10], ", "), truncatedList(paths[:10]), "ten paths are all named")
	require.Equal(t, strings.Join(paths[:10], ", ")+", and 2 more", truncatedList(paths))
}

func TestSeedSkipsReportsASingleOverCapFile(t *testing.T) {
	err := seedSkips{overCapInstructions: 1}.err()

	require.EqualError(t, err, fmt.Sprintf(
		"firstrun: skipped 1 instruction file(s) over the seed cap of %d files and %d bytes",
		maxSeedInstructionFiles, maxSeedInstructionBytes))
}

// TestSeedFromHostWritesCodexsNativeIndirection pins that the seed writes a
// harness's native env indirection where it does not expand ${VAR} in its
// config: codex's inline experimental_bearer_token becomes env_key naming the
// secret's variable, which msb fills with the placeholder.
func TestSeedFromHostWritesCodexsNativeIndirection(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".codex/config.toml", `model_provider = "corp"

[model_providers.corp]
name = "corp"
base_url = "https://llm.corp.example/v1"
experimental_bearer_token = "sk-corp-inline"
`)
	facts := Facts{
		Agent:     "codex",
		Slug:      "widget-abc",
		HostFiles: []string{filepath.Join(hostHome, ".codex/config.toml")},
	}

	migrated, err := SeedFromHost(facts, paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, 1, migrated.Secrets)
	slugDir := paths.UserSlugConfigDir("widget-abc")
	copied, err := os.ReadFile(filepath.Join(slugDir, "codex", "config.toml"))
	require.NoError(t, err)
	require.Contains(t, string(copied), `env_key = "CORP_API_KEY"`)
	require.NotContains(t, string(copied), "experimental_bearer_token")
	require.NotContains(t, string(copied), "sk-corp-inline", "the raw value never reaches the copy")
	require.Equal(t, []string{"llm.corp.example"}, readSeedSecrets(t, slugDir)["CORP_API_KEY"].Hosts)
}

// TestSeedFromHostRefusesACodexHeaderToken pins that a token in a codex
// provider's http_headers, which the read-back does not classify, keeps the
// file out of the managed scope rather than reaching it verbatim.
func TestSeedFromHostRefusesACodexHeaderToken(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".codex/config.toml", `[model_providers.corp]
base_url = "https://llm.corp.example/v1"
http_headers = { "X-Corp-Auth" = "corp-secret-value-123" }
`)
	facts := Facts{
		Agent:     "codex",
		Slug:      "widget-abc",
		HostFiles: []string{filepath.Join(hostHome, ".codex/config.toml")},
	}

	_, err := SeedFromHost(facts, paths, hostHome, SeedOptions{})

	require.Error(t, err)
	_, statErr := os.Stat(filepath.Join(paths.UserSlugConfigDir("widget-abc"), "codex", "config.toml"))
	require.ErrorIs(t, statErr, os.ErrNotExist, "the file is not seeded")
}

// TestSeedFromHostRefusesACodexQueryParamSecret pins that a credential in a
// codex provider's query_params, under a name no secret rule knows (Azure's
// sig), keeps the file out of the managed scope; a version parameter does not.
func TestSeedFromHostRefusesACodexQueryParamSecret(t *testing.T) {
	for name, test := range map[string]struct {
		params string
		seeded bool
	}{
		"a signature":      {params: `{ "api-version" = "2025-04-01", sig = "abcdEFGH1234zzzz" }`, seeded: false},
		"only the version": {params: `{ "api-version" = "2025-04-01" }`, seeded: true},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			hostHome := t.TempDir()
			writeHostFile(t, hostHome, ".codex/config.toml", `[model_providers.az]
base_url = "https://az.example/openai"
experimental_bearer_token = "sk-az-inline"
query_params = `+test.params+"\n")
			facts := Facts{
				Agent:     "codex",
				Slug:      "widget-abc",
				HostFiles: []string{filepath.Join(hostHome, ".codex/config.toml")},
			}
			_, err := SeedFromHost(facts, paths, hostHome, SeedOptions{})
			_, statErr := os.Stat(filepath.Join(paths.UserSlugConfigDir("widget-abc"), "codex", "config.toml"))
			if test.seeded {
				require.NoError(t, err)
				require.NoError(t, statErr)
				return
			}
			require.Error(t, err)
			require.ErrorIs(t, statErr, os.ErrNotExist, "the file is not seeded")
		})
	}
}

// TestSeedFromHostRefusesADuplicateCodexEnvKey pins that a provider entry which
// already names an env_key beside an inline token is refused: the rewrite would
// leave two env_key keys, which TOML rejects.
func TestSeedFromHostRefusesADuplicateCodexEnvKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".codex/config.toml", `[model_providers.corp]
base_url = "https://llm.corp.example/v1"
env_key = "OLD_KEY"
experimental_bearer_token = "sk-corp-inline"
`)
	facts := Facts{
		Agent:     "codex",
		Slug:      "widget-abc",
		HostFiles: []string{filepath.Join(hostHome, ".codex/config.toml")},
	}

	_, err := SeedFromHost(facts, paths, hostHome, SeedOptions{})

	require.Error(t, err)
}

// TestSeedFromHostWritesKimisNativeIndirection pins that the seed rewrites
// kimi's inline api_key to its api_key_env form, which kimi reads, rather than a
// ${VAR} it would send literally.
func TestSeedFromHostWritesKimisNativeIndirection(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".kimi-code/config.toml", `[providers.moonshot]
type = "kimi"
base_url = "https://api.moonshot.ai/v1"
api_key = "sk-moon-inline"
`)
	facts := Facts{
		Agent:     "kimi-code",
		Slug:      "widget-abc",
		HostFiles: []string{filepath.Join(hostHome, ".kimi-code/config.toml")},
	}

	migrated, err := SeedFromHost(facts, paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, 1, migrated.Secrets)
	copied, err := os.ReadFile(filepath.Join(paths.UserSlugConfigDir("widget-abc"), "kimi-code", "config.toml"))
	require.NoError(t, err)
	require.Contains(t, string(copied), `api_key_env = "MOONSHOT_API_KEY"`)
	require.NotContains(t, string(copied), "${MOONSHOT_API_KEY}")
	require.NotContains(t, string(copied), "sk-moon-inline")
}

// testSeedRun is the seed run one host file needs, with no other candidate
// claiming a name and no managed copy replaced.
func testSeedRun(paths configpaths.ConfigPaths, scopeDir, targetDir string) seedRun {
	return seedRun{
		agentName:  "hermes",
		paths:      paths,
		slug:       filepath.Base(scopeDir),
		scopeDir:   scopeDir,
		targetDir:  targetDir,
		conflicted: map[string]bool{},
	}
}

// seedOneFile prepares, admits, and installs the hermes host config alone.
func seedOneFile(run seedRun, hostHome string) (int, error) {
	file, err := run.prepareHostFile(seedCandidate{
		hostPath: filepath.Join(hostHome, hermesHostConfigPath),
		path:     hermesHostConfigPath,
	})
	if err != nil {
		return 0, err
	}
	admitted, refused := run.admit([]preparedFile{file})
	if len(refused) > 0 {
		return 0, errors.New(refused[0])
	}
	outcome, err := run.installHostFile(admitted[0])
	return outcome.migrated, err
}

// secondHermesConfigPath is a second host config the hermes merge reads.
const secondHermesConfigPath = ".hermes/config-second.yaml"

// hermesConfigWithKey is hermesHostConfig with another inline key: the same
// env-var name, MOONSHOT_API_KEY, claimed with a different value.
func hermesConfigWithKey(key string) string {
	return strings.Replace(hermesHostConfig, "sk-inline", key, 1)
}

func twoHermesFiles(hostHome string, order ...string) Facts {
	facts := seedFacts(hostHome)
	facts.HostFiles = nil
	for _, path := range order {
		facts.HostFiles = append(facts.HostFiles, filepath.Join(hostHome, path))
	}
	return facts
}

// TestSeedFromHostRefusesANameTwoFilesClaimDifferently pins that two host files
// deriving one env-var name with different values seed neither, in either file
// order: no first or last value wins, and no secret is written.
func TestSeedFromHostRefusesANameTwoFilesClaimDifferently(t *testing.T) {
	for _, order := range [][]string{
		{hermesHostConfigPath, secondHermesConfigPath},
		{secondHermesConfigPath, hermesHostConfigPath},
	} {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		hostHome := t.TempDir()
		writeHostFile(t, hostHome, hermesHostConfigPath, hermesHostConfig)
		writeHostFile(t, hostHome, secondHermesConfigPath, hermesConfigWithKey("sk-other"))

		migrated, err := SeedFromHost(twoHermesFiles(hostHome, order...), paths, hostHome, SeedOptions{})

		require.Error(t, err)
		require.Contains(t, err.Error(), "config-second.yaml")
		require.NotContains(t, err.Error(), "sk-")
		require.Zero(t, migrated.Secrets)
		slugDir := paths.UserSlugConfigDir("widget-abc")
		require.NoFileExists(t, filepath.Join(slugDir, "env.secret.yaml"))
		require.NoFileExists(t, filepath.Join(slugDir, "hermes", "config.yaml"))
		require.NoFileExists(t, filepath.Join(slugDir, "hermes", "config-second.yaml"))
	}
}

// TestSeedFromHostSeedsANameTwoFilesClaimAlike pins the positive control: two
// files that claim one name with the same binding both seed, sharing one
// declaration.
func TestSeedFromHostSeedsANameTwoFilesClaimAlike(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, hermesHostConfigPath, hermesHostConfig)
	writeHostFile(t, hostHome, secondHermesConfigPath, hermesHostConfig)

	migrated, err := SeedFromHost(
		twoHermesFiles(hostHome, hermesHostConfigPath, secondHermesConfigPath), paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, 2, migrated.Secrets)
	secrets := readSeedSecrets(t, paths.UserSlugConfigDir("widget-abc"))
	require.Equal(t, "sk-inline", secrets["MOONSHOT_API_KEY"].Value)
}

// TestSeedFromHostKeepsADifferentUserSecret pins that a name a user scope
// already declares differently leaves the file unseeded and the declaration as
// the user wrote it.
func TestSeedFromHostKeepsADifferentUserSecret(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, hermesHostConfigPath, hermesHostConfig)
	require.NoError(t, envsecret.WriteSecretSpec(paths.UserConfigDir(), "MOONSHOT_API_KEY", envsecret.SecretSpec{
		Value: "sk-users-own", Hosts: []string{"api.custom.example"}, Placeholder: "${MOONSHOT_API_KEY}",
	}))
	before, err := os.ReadFile(filepath.Join(paths.UserConfigDir(), "env.secret.yaml"))
	require.NoError(t, err)

	migrated, err := SeedFromHost(seedFacts(hostHome), paths, hostHome, SeedOptions{})

	require.Error(t, err)
	require.Zero(t, migrated.Secrets)
	require.NoFileExists(t, filepath.Join(paths.UserSlugConfigDir("widget-abc"), "env.secret.yaml"))
	after, err := os.ReadFile(filepath.Join(paths.UserConfigDir(), "env.secret.yaml"))
	require.NoError(t, err)
	require.Equal(t, before, after)
}

// TestSeedFromHostReusesTheSameUserSecret pins that a name a user scope already
// declares as the same binding seeds the config without rewriting the secret.
func TestSeedFromHostReusesTheSameUserSecret(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, hermesHostConfigPath, hermesHostConfig)
	slugDir := paths.UserSlugConfigDir("widget-abc")
	testSecrets := "# mine\nMOONSHOT_API_KEY:\n  value: sk-inline\n  hosts: [api.custom.example]\n" +
		"  placeholder: ${MOONSHOT_API_KEY}\n"
	require.NoError(t, os.WriteFile(filepath.Join(slugDir, "env.secret.yaml"), []byte(testSecrets), 0o600))

	migrated, err := SeedFromHost(seedFacts(hostHome), paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, 1, migrated.Secrets)
	require.FileExists(t, filepath.Join(slugDir, "hermes", "config.yaml"))
	after, err := os.ReadFile(filepath.Join(slugDir, "env.secret.yaml"))
	require.NoError(t, err)
	require.Equal(t, testSecrets, string(after))
}

// TestSeedFromHostReusesAKeyHeaderLimitedSecret pins that a secret an import
// limited to the key headers serves the same key seeded without a limit.
func TestSeedFromHostReusesAKeyHeaderLimitedSecret(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, hermesHostConfigPath, hermesHostConfig)
	slugDir := paths.UserSlugConfigDir("widget-abc")
	testSecrets := "MOONSHOT_API_KEY:\n  value: sk-inline\n  hosts: [api.custom.example]\n" +
		"  placeholder: ${MOONSHOT_API_KEY}\n  header_fields: [" + strings.Join(modelsdev.KeyHeaders(), ", ") + "]\n"
	require.NoError(t, os.WriteFile(filepath.Join(slugDir, "env.secret.yaml"), []byte(testSecrets), 0o600))

	_, err := SeedFromHost(seedFacts(hostHome), paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	after, err := os.ReadFile(filepath.Join(slugDir, "env.secret.yaml"))
	require.NoError(t, err)
	require.Equal(t, testSecrets, string(after))
}

// TestSeedFromHostRefusesToActivateAnOlderManagedConfig pins that a new secret
// is not written when a managed config already references its name without a
// declaration — also the copy the seed is about to replace, whose older content
// stays if the replacement fails.
func TestSeedFromHostRefusesToActivateAnOlderManagedConfig(t *testing.T) {
	for _, name := range []string{"older.yaml", "config.yaml"} {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		hostHome := t.TempDir()
		writeHostFile(t, hostHome, hermesHostConfigPath, hermesHostConfig)
		agentDir := filepath.Join(paths.UserSlugConfigDir("widget-abc"), "hermes")
		require.NoError(t, os.MkdirAll(agentDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(agentDir, name), []byte("api_key: ${MOONSHOT_API_KEY}\n"), 0o600))

		_, err := SeedFromHost(seedFacts(hostHome), paths, hostHome, SeedOptions{})

		require.Error(t, err, name)
		require.Contains(t, err.Error(), filepath.Join(agentDir, name), name)
		require.NoFileExists(t, filepath.Join(paths.UserSlugConfigDir("widget-abc"), "env.secret.yaml"), name)
	}
}

// TestSeedFromHostKeepsAManagedCopyThatAlreadyExists pins that a managed copy
// in place when the seed holds the lock, such as one a learn review saved while
// the seed waited, is kept: the host copy and its secret are not written, and
// the seed names the kept file.
func TestSeedFromHostKeepsAManagedCopyThatAlreadyExists(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, hermesHostConfigPath, hermesHostConfig)
	slugDir := paths.UserSlugConfigDir("widget-abc")
	saved := filepath.Join(slugDir, "hermes", "config.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(saved), 0o700))
	require.NoError(t, os.WriteFile(saved, []byte("model:\n  provider: saved-by-review\n"), 0o644))

	migrated, err := SeedFromHost(seedFacts(hostHome), paths, hostHome, SeedOptions{})

	require.ErrorContains(t, err, "kept 1 managed config file(s) that already exist instead of the host copy: "+saved)
	require.Zero(t, migrated.Secrets)
	require.Equal(t, "model:\n  provider: saved-by-review\n", readFileString(t, saved))
	require.NoFileExists(t, filepath.Join(slugDir, "env.secret.yaml"), "the kept file's secret is not written")
}

// TestSeedFromHostTakesTheSlugLock pins that the seed writes under the per-slug
// lock the learn applier takes, and writes nothing when it cannot take it.
func TestSeedFromHostTakesTheSlugLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, hermesHostConfigPath, hermesHostConfig)
	restore := acquireSeedLock
	t.Cleanup(func() { acquireSeedLock = restore })
	var locked []string
	acquireSeedLock = func(slug, name string, onWait func()) (func(), error) {
		locked = append(locked, slug+"/"+name)
		onWait()
		return func() {}, nil
	}
	waits := 0

	_, err := SeedFromHost(seedFacts(hostHome), paths, hostHome, SeedOptions{OnLockWait: func() { waits++ }})

	require.NoError(t, err)
	require.Equal(t, []string{"widget-abc/" + secretbinding.LockName}, locked)
	require.Equal(t, 1, waits, "the seed says why it waits")

	acquireSeedLock = func(string, string, func()) (func(), error) { return nil, errors.New("lock unavailable") }

	_, err = SeedFromHost(seedFacts(hostHome), paths, hostHome, SeedOptions{})

	require.ErrorContains(t, err, "lock unavailable")
}

// TestSeedFromHostRefusesWhenTheBindingStateCannotBeRead pins that a user
// secret file the seed cannot parse refuses the file rather than assume the
// name is free.
func TestSeedFromHostRefusesWhenTheBindingStateCannotBeRead(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, hermesHostConfigPath, hermesHostConfig)
	require.NoError(
		t,
		os.WriteFile(filepath.Join(paths.UserConfigDir(), "env.secret.yaml"), []byte("\tnot: [valid"), 0o600),
	)

	migrated, err := SeedFromHost(seedFacts(hostHome), paths, hostHome, SeedOptions{})

	require.Error(t, err)
	require.Zero(t, migrated.Secrets)
}

// TestSeedFromHostKeepsTheOlderCopyOfARefusedFile pins that a file the seed
// refuses keeps its older managed copy, and that copy's reference then refuses
// the secret another file would add.
func TestSeedFromHostKeepsTheOlderCopyOfARefusedFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, hermesHostConfigPath, hermesHostConfig)
	writeHostFile(t, hostHome, secondHermesConfigPath, "model: [unclosed\n")
	agentDir := filepath.Join(paths.UserSlugConfigDir("widget-abc"), "hermes")
	require.NoError(t, os.MkdirAll(agentDir, 0o700))
	olderCopy := filepath.Join(agentDir, "config-second.yaml")
	require.NoError(t, os.WriteFile(olderCopy, []byte("api_key: ${MOONSHOT_API_KEY}\n"), 0o600))

	migrated, err := SeedFromHost(
		twoHermesFiles(hostHome, hermesHostConfigPath, secondHermesConfigPath), paths, hostHome, SeedOptions{})

	require.Error(t, err)
	require.Contains(t, err.Error(), "could not be bound")
	require.Contains(t, err.Error(), olderCopy, "the reason names the older reference")
	require.Zero(t, migrated.Secrets)
	require.NoFileExists(t, filepath.Join(paths.UserSlugConfigDir("widget-abc"), "env.secret.yaml"))
}

// TestSeedFromHostSeedsTheFilesAfterAnUnpreparableOne pins that a host file the
// seed cannot prepare leaves the files after it to be seeded.
func TestSeedFromHostSeedsTheFilesAfterAnUnpreparableOne(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, hermesHostConfigPath, strings.Repeat("#", readback.MaxHashedBytes+1))
	writeHostFile(t, hostHome, secondHermesConfigPath, hermesHostConfig)

	migrated, err := SeedFromHost(
		twoHermesFiles(hostHome, hermesHostConfigPath, secondHermesConfigPath), paths, hostHome, SeedOptions{})

	require.Error(t, err)
	require.Equal(t, 1, migrated.Secrets)
}

// TestSeedFromHostWrapsTheLockError pins that a lock failure keeps its cause.
func TestSeedFromHostWrapsTheLockError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, hermesHostConfigPath, hermesHostConfig)
	restore := acquireSeedLock
	t.Cleanup(func() { acquireSeedLock = restore })
	unavailable := errors.New("lock unavailable")
	acquireSeedLock = func(string, string, func()) (func(), error) { return nil, unavailable }

	_, err := SeedFromHost(seedFacts(hostHome), configpaths.Get(), hostHome, SeedOptions{})

	require.ErrorIs(t, err, unavailable)
}

// TestInstallHostFileWritesNoCopyWithoutItsSecrets pins that a file whose
// secrets cannot be written gets no managed copy referencing them.
func TestInstallHostFileWritesNoCopyWithoutItsSecrets(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	scopeDir := paths.UserSlugConfigDir("widget-abc")
	targetDir := filepath.Join(scopeDir, "hermes")
	run := testSeedRun(paths, scopeDir, targetDir)
	file := admittedFile{
		hostPath:      "/host/config.yaml",
		path:          "config.yaml",
		placeholdered: "api_key: ${KEY}\n",
		newBindings:   []readback.Credential{{EnvVar: "KEY", Value: "", Hosts: []string{"a.example"}}},
	}

	_, err := run.installHostFile(file)

	require.Error(t, err)
	require.NoFileExists(t, filepath.Join(targetDir, "config.yaml"))
}

func readFileString(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(content)
}

// TestSeedSecretSpecNarrowsToTheNamedHeadersOnly: a dotenv key's field is a
// hint and narrows nothing.
func TestSeedSecretSpecNarrowsToTheNamedHeadersOnly(t *testing.T) {
	t.Parallel()
	credential := readback.Credential{
		Kind: readback.CredentialStatic, EnvVar: "K", Hosts: []string{"a.example"}, Value: "v", Field: "authorization",
	}

	require.Empty(t, seedSecretSpec(credential).HeaderFields)

	credential.HeaderFields = []string{"x-api-key"}
	require.Equal(t, []string{"x-api-key"}, seedSecretSpec(credential).HeaderFields)
}

func TestSeedCandidatesLetOnlyTheUnitsOwnPathPastTheCredentialSkip(t *testing.T) {
	hostHome := t.TempDir()
	unit := filepath.Join(hostHome, ".claude", "settings.json")
	store := filepath.Join(hostHome, ".config", "anthropic", "credentials", "settings.json")
	login := filepath.Join(hostHome, ".claude", ".credentials.json")
	facts := Facts{Agent: "claude-code", StrictTransfer: true, HostFiles: []string{unit, store, login}}

	candidates, _ := seedCandidates(facts, hostHome)

	require.Equal(t, []string{unit}, hostPathsOf(candidates))
	facts.StrictTransfer = false
	candidates, _ = seedCandidates(facts, hostHome)
	require.Empty(t, candidates, "the heuristic seed keeps withholding settings.json")
}

func hostPathsOf(candidates []seedCandidate) []string {
	var paths []string
	for _, candidate := range candidates {
		paths = append(paths, candidate.hostPath)
	}
	return paths
}

func TestWriteSeedSecretNamesTheSecretItCouldNotWrite(t *testing.T) {
	t.Parallel()
	_, err := writeSeedSecret(t.TempDir(), readback.Credential{EnvVar: "X_API_KEY"})

	require.ErrorContains(t, err, "firstrun: write secret X_API_KEY")
}

// TestSeedFromHostLimitsAKnownProvidersKeyToItsHeaders pins that the heuristic
// seed limits a listed provider's key to the headers it is sent in.
func TestSeedFromHostLimitsAKnownProvidersKeyToItsHeaders(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".hermes/config.yaml",
		"model:\n  provider: openai\n  base_url: https://api.openai.com/v1\n  api_key: sk-inline\n")

	_, err := SeedFromHost(seedFacts(hostHome), paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	secrets := readSeedSecrets(t, paths.UserSlugConfigDir("widget-abc"))
	require.Equal(t, modelsdev.KeyHeaders(), secrets["OPENAI_API_KEY"].HeaderFields)
}

// TestInstallAdmittedReportsRemainingHostFilesAfterASecretConflict pins that a
// secret-file conflict stops the installed files and reports every remaining
// admitted host file as unseedable without attempting its install.
func TestInstallAdmittedReportsRemainingHostFilesAfterASecretConflict(t *testing.T) {
	restoreSecret := writeTransferSecret
	t.Cleanup(func() { writeTransferSecret = restoreSecret })
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	scopeDir := paths.UserSlugConfigDir("widget-abc")
	run := testSeedRun(paths, scopeDir, filepath.Join(scopeDir, "hermes"))
	writes := 0
	writeTransferSecret = func(string, readback.Credential) (envsecret.SecretEdit, error) {
		writes++
		return envsecret.SecretEdit{}, fmt.Errorf(
			"firstrun: write secret X_API_KEY: %w",
			envsecret.ErrSecretFileChanged,
		)
	}
	admitted := []admittedFile{
		{
			hostPath:      "/host/first.yaml",
			path:          "first.yaml",
			placeholdered: "api_key: ${X_API_KEY}\n",
			newBindings:   []readback.Credential{{EnvVar: "X_API_KEY", Value: "sk-x", Hosts: []string{"a.example"}}},
		},
		{
			hostPath:      "/host/second.yaml",
			path:          "second.yaml",
			placeholdered: "api_key: ${X_API_KEY}\n",
			newBindings:   []readback.Credential{{EnvVar: "X_API_KEY", Value: "sk-x", Hosts: []string{"a.example"}}},
		},
		{
			hostPath:      "/host/third.yaml",
			path:          "third.yaml",
			placeholdered: "api_key: ${X_API_KEY}\n",
			newBindings:   []readback.Credential{{EnvVar: "X_API_KEY", Value: "sk-x", Hosts: []string{"a.example"}}},
		},
	}

	outcome, failed, existing := run.installAdmitted(admitted)

	require.Equal(t, 1, writes, "the conflict stops the remaining installs")
	require.True(t, outcome.secretWriteConflict)
	require.Equal(t, run.secretFile(), outcome.changedSecretFile)
	require.Equal(t, []string{"/host/first.yaml", "/host/second.yaml", "/host/third.yaml"}, failed)
	require.Empty(t, existing)
	require.NoDirExists(t, run.targetDir, "no managed copy is installed")
}

// TestInstallAdmittedSkipsExistingCopyAndAggregatesWrittenSecrets pins that an
// existing managed copy is kept without stopping later files, and that the
// written secret names from every installed file are aggregated.
func TestInstallAdmittedSkipsExistingCopyAndAggregatesWrittenSecrets(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	scopeDir := paths.UserSlugConfigDir("widget-abc")
	run := testSeedRun(paths, scopeDir, filepath.Join(scopeDir, "hermes"))
	require.NoError(t, os.MkdirAll(run.targetDir, 0o700))
	first := seedCandidate{hostPath: "/host/first.yaml", path: "first.yaml"}
	existingCopy := run.managedCopy(first)
	require.NoError(t, os.WriteFile(existingCopy, []byte("user's copy\n"), 0o644))
	admitted := []admittedFile{
		{
			hostPath:      first.hostPath,
			path:          first.path,
			placeholdered: "api_key: ${FIRST_API_KEY}\n",
			credentials: []readback.Credential{
				{EnvVar: "FIRST_API_KEY", Value: "sk-first", Hosts: []string{"a.example"}},
			},
			newBindings: []readback.Credential{
				{EnvVar: "FIRST_API_KEY", Value: "sk-first", Hosts: []string{"a.example"}},
			},
		},
		{
			hostPath:      "/host/second.yaml",
			path:          "second.yaml",
			placeholdered: "api_key: ${SECOND_API_KEY}\n",
			credentials: []readback.Credential{
				{EnvVar: "SECOND_API_KEY", Value: "sk-second", Hosts: []string{"a.example"}},
			},
			newBindings: []readback.Credential{
				{EnvVar: "SECOND_API_KEY", Value: "sk-second", Hosts: []string{"a.example"}},
			},
		},
		{
			hostPath:      "/host/third.yaml",
			path:          "third.yaml",
			placeholdered: "api_key: ${THIRD_API_KEY}\n",
			credentials: []readback.Credential{
				{EnvVar: "THIRD_API_KEY", Value: "sk-third", Hosts: []string{"a.example"}},
			},
			newBindings: []readback.Credential{
				{EnvVar: "THIRD_API_KEY", Value: "sk-third", Hosts: []string{"a.example"}},
			},
		},
	}

	outcome, failed, existing := run.installAdmitted(admitted)

	require.Empty(t, failed)
	require.Equal(t, []string{existingCopy}, existing)
	require.Equal(t, 2, outcome.migrated)
	require.Equal(t, []string{"SECOND_API_KEY", "THIRD_API_KEY"}, outcome.writtenSecrets)
	require.Equal(t, "user's copy\n", readFileString(t, existingCopy))
	for _, name := range []string{"second.yaml", "third.yaml"} {
		content, err := os.ReadFile(filepath.Join(run.targetDir, name))
		require.NoError(t, err)
		require.Contains(t, string(content), "api_key:")
	}
	secrets := readSeedSecrets(t, scopeDir)
	require.Contains(t, secrets, "SECOND_API_KEY")
	require.Contains(t, secrets, "THIRD_API_KEY")
	require.NotContains(t, secrets, "FIRST_API_KEY")
}

// TestInstallHostFileKeepsWrittenSecretsWhenManagedCopyWriteFails pins that a
// failed managed-copy write still reports the secrets written before it.
func TestInstallHostFileKeepsWrittenSecretsWhenManagedCopyWriteFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	scopeDir := paths.UserSlugConfigDir("widget-abc")
	targetFile := filepath.Join(scopeDir, "hermes")
	require.NoError(t, os.MkdirAll(filepath.Dir(targetFile), 0o700))
	require.NoError(t, os.WriteFile(targetFile, []byte("not a directory"), 0o644))
	run := testSeedRun(paths, scopeDir, targetFile)
	credential := readback.Credential{EnvVar: "X_API_KEY", Value: "sk-x", Hosts: []string{"a.example"}}
	file := admittedFile{
		hostPath:      "/host/config.yaml",
		path:          "config.yaml",
		placeholdered: "api_key: ${X_API_KEY}\n",
		credentials:   []readback.Credential{credential},
		newBindings:   []readback.Credential{credential},
	}

	outcome, err := run.installHostFile(file)

	require.ErrorContains(t, err, "write managed config config.yaml")
	require.Zero(t, outcome.migrated)
	require.Equal(t, []string{"X_API_KEY"}, outcome.writtenSecrets)
	secrets := readSeedSecrets(t, scopeDir)
	require.Equal(t, "sk-x", secrets["X_API_KEY"].Value)
}

// TestInstallAdmittedReportsAnInstalledSecretOnErrInstalledBeforeAConflict pins
// that a secret whose bytes were installed before an ErrInstalled is reported
// with the later conflict's warning, while the conflicting secret is not.
func TestInstallAdmittedReportsAnInstalledSecretOnErrInstalledBeforeAConflict(t *testing.T) {
	restore := writeTransferSecret
	t.Cleanup(func() { writeTransferSecret = restore })
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	scopeDir := paths.UserSlugConfigDir("widget-abc")
	run := testSeedRun(paths, scopeDir, filepath.Join(scopeDir, "hermes"))
	errInstalled := fmt.Errorf("sync dir: %w", atomicwrite.ErrInstalled)
	writeTransferSecret = func(_ string, credential readback.Credential) (envsecret.SecretEdit, error) {
		if credential.EnvVar == "A_API_KEY" {
			return envsecret.SecretEdit{}, errInstalled
		}
		return envsecret.SecretEdit{}, fmt.Errorf(
			"firstrun: write secret %s: secret %q in %s: %w",
			credential.EnvVar, credential.EnvVar, run.secretFile(), envsecret.ErrSecretFileChanged,
		)
	}
	admitted := []admittedFile{
		{
			hostPath:      "/host/first.yaml",
			path:          "first.yaml",
			placeholdered: "api_key: ${A_API_KEY}\n",
			newBindings:   []readback.Credential{{EnvVar: "A_API_KEY", Value: "sk-a", Hosts: []string{"a.example"}}},
		},
		{
			hostPath:      "/host/second.yaml",
			path:          "second.yaml",
			placeholdered: "api_key: ${B_API_KEY}\n",
			newBindings:   []readback.Credential{{EnvVar: "B_API_KEY", Value: "sk-b", Hosts: []string{"b.example"}}},
		},
	}

	outcome, failed, existing := run.installAdmitted(admitted)

	require.Empty(t, existing)
	require.Equal(t, []string{"/host/first.yaml", "/host/second.yaml"}, failed)
	require.Equal(t, []string{"A_API_KEY"}, outcome.writtenSecrets)
	require.Equal(t, run.secretFile(), outcome.changedSecretFile)
	require.True(t, outcome.secretWriteConflict)
	var skips seedSkips
	skips.addInstall(outcome)
	warning := skips.err()
	require.ErrorContains(t, warning, run.secretFile())
	require.ErrorContains(t, warning, "conflict")
	require.ErrorContains(t, warning, "the install wrote A_API_KEY there")
	require.NotContains(t, warning.Error(), "B_API_KEY")
}

func TestNotImportedPartsNameNothingForARefusedOrDeclinedUnit(t *testing.T) {
	t.Parallel()
	run := seedRun{targetDir: "/target"}
	decl := declarations{
		leftOutSettings: []NotImported{{Item: "a", Reason: "you left it out", File: "/h/f"}},
	}

	require.Empty(t, run.notImportedParts(transferUnit{refusals: []string{"the unit refuses"}}, decl))
	require.Empty(t, run.notImportedParts(
		transferUnit{}, declarations{importNothing: true, leftOutSettings: decl.leftOutSettings}))
	if diff := cmp.Diff([]NotImported{
		{Item: "a", Reason: "you left it out", File: filepath.Join("/target", "f")},
	}, run.notImportedParts(transferUnit{}, decl)); diff != "" {
		t.Errorf("parts (-want +got):\n%s", diff)
	}
}

func TestWithClaudeMCPMembersForSeedOnlyForStrictClaude(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := claudeMCPPaths{ConfigPaths: configpaths.Get(), root: "/home/you/work/widget"}
	hostHome := t.TempDir()
	writeClaudeState(t, hostHome, `{"mcpServers":{"docs":{"command":"npx"}}}`)
	statePath := filepath.Join(hostHome, claudeStateFile)

	for name, test := range map[string]struct {
		agentName string
		strict    bool
		want      []string
	}{
		"strict claude-code":    {claudeCodeName, true, []string{statePath}},
		"heuristic claude-code": {claudeCodeName, false, nil},
		"strict another agent":  {"opencode2", true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			facts := Facts{Agent: test.agentName, Slug: "widget-abc", StrictTransfer: test.strict}

			withClaudeMCPMembersForSeed(&facts, hostHome, paths, SeedOptions{}, test.strict)

			require.Equal(t, test.want, facts.HostFiles)
		})
	}
}

func TestSeedCandidatesWalksTheClaudeStateFileUnderStrictClaude(t *testing.T) {
	for name, test := range map[string]struct {
		agentName   string
		strict      bool
		rel         string
		content     string
		want        []seedCandidate
		unmergeable []string
	}{
		"strict claude state file": {
			claudeCodeName, true, claudeStateFile, `{"mcpServers":{"docs":{"command":"npx"}}}`,
			[]seedCandidate{{hostPath: "", path: claudeStateFile}},
			nil,
		},
		"heuristic claude state file": {
			claudeCodeName, false, claudeStateFile, `{"mcpServers":{"docs":{"command":"npx"}}}`,
			nil,
			[]string{""},
		},
		"strict another agent state path": {
			"opencode2", true, claudeStateFile, `{"mcpServers":{"docs":{"command":"npx"}}}`,
			nil,
			[]string{""},
		},
		"strict claude other json file": {
			claudeCodeName, true, ".claude/config.json", `{"theme":"dark"}`,
			nil,
			[]string{""},
		},
		"strict claude settings file": {
			claudeCodeName, true, ".claude/settings.json", `{"model":"sonnet"}`,
			[]seedCandidate{{hostPath: "", path: ".claude/settings.json"}},
			nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			hostHome := t.TempDir()
			writeHostFile(t, hostHome, test.rel, test.content)
			hostPath := filepath.Join(hostHome, test.rel)
			if test.want != nil {
				test.want[0].hostPath = hostPath
			}
			if len(test.unmergeable) > 0 {
				test.unmergeable[0] = hostPath
			}
			facts := Facts{
				Agent: test.agentName, Slug: "widget-abc", StrictTransfer: test.strict,
				HostFiles: []string{hostPath},
			}

			candidates, unmergeable := seedCandidates(facts, hostHome)

			require.Equal(t, test.want, candidates)
			require.Equal(t, test.unmergeable, unmergeable)
		})
	}
}
