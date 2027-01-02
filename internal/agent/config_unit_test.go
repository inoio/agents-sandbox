package agent_test

import (
	"path"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/agent"
)

func opencode2ConfigUnit(t *testing.T) (agent.Agent, agent.ConfigUnit) {
	t.Helper()
	profile, ok := agent.Lookup("opencode2")
	require.True(t, ok)
	unit, ok := agent.ConfigUnitOf(profile)
	require.True(t, ok)
	return profile, unit
}

func TestOpencode2ConfigUnitNamesTheFilesItReadsTogether(t *testing.T) {
	t.Parallel()
	_, unit := opencode2ConfigUnit(t)

	// opencode2 reads only opencode.json and opencode.jsonc; config.json is the
	// v1 name it no longer reads, so it is outside the unit while staying a
	// config-file family name.
	require.Equal(t, ".config/opencode", unit.Dir)
	require.Equal(t, []string{"opencode.json", "opencode.jsonc"}, unit.Files)
	require.Equal(t, "opencode.jsonc", unit.Managed)
	require.Equal(t, "provider", unit.ProviderKey)
	require.Equal(t, []string{".local/share/opencode/auth.json"}, unit.CredentialStores)
	require.Equal(t, []string{".config/opencode/service.json"}, unit.RetiredPaths())
	require.Equal(t, []string{".config/opencode/*", ".local/share/opencode/auth.json"}, unit.ReadBackPaths())
	require.Equal(t, []string{".config/opencode/opencode.json", ".config/opencode/opencode.jsonc"}, unit.HomePaths())
	require.Equal(t, ".config/opencode/opencode.jsonc", unit.ManagedPath())
	require.False(t, unit.Reads("config.json"))
	require.False(t, unit.Reads("opencode.yaml"))
}

// TestConfigUnitAgreesWithTheProfile pins the facts the profile states beside
// the unit: its merged config path, the names the merged config supersedes, and
// the paths read back and provisioned. A profile that names a file the unit
// leaves out, or a unit file the profile never reads back, fails here.
func TestConfigUnitAgreesWithTheProfile(t *testing.T) {
	t.Parallel()
	profile, unit := opencode2ConfigUnit(t)
	merger, ok := profile.(agent.ConfigMerger)
	require.True(t, ok)

	require.Equal(t, filepath.Join("/home/dev", unit.ManagedPath()), merger.VMConfigPath("/home/dev"))
	require.Contains(t, unit.Files, unit.Managed)
	for _, home := range unit.HomePaths() {
		require.True(t, readBackCovers(profile, home), "read back covers %s", home)
		require.True(t, provisionCovers(profile, home), "provisioning covers %s", home)
	}
}

func TestConfigUnitCredentialStoresAreReadBackAndProvisioned(t *testing.T) {
	t.Parallel()
	profile, unit := opencode2ConfigUnit(t)

	require.NotEmpty(t, unit.CredentialStores)
	for _, store := range unit.CredentialStores {
		require.True(t, readBackCovers(profile, store), "read back covers %s", store)
		require.True(t, provisionCovers(profile, store), "provisioning covers %s", store)
	}
}

func readBackCovers(profile agent.Agent, home string) bool {
	reader, ok := agent.AsReadBackDescriber(profile)
	if !ok {
		return false
	}
	for _, pattern := range reader.ReadBackPaths() {
		if matched, _ := path.Match(pattern, home); matched {
			return true
		}
	}
	return false
}

func provisionCovers(profile agent.Agent, home string) bool {
	provisioner, ok := profile.(agent.Provisioner)
	if !ok {
		return false
	}
	for _, rule := range provisioner.ProvisionRules() {
		if rel, within := cutDir(home, rule.Dir); within && agent.SelectProvisionRule(rule, rel, false) {
			return true
		}
	}
	return false
}

func cutDir(home, dir string) (string, bool) {
	if len(home) > len(dir) && home[:len(dir)] == dir && home[len(dir)] == '/' {
		return home[len(dir)+1:], true
	}
	return "", false
}

func TestConfigUnitOfReportsAProfileWithoutAUnit(t *testing.T) {
	t.Parallel()
	profile, ok := agent.Lookup("goose")
	require.True(t, ok)

	unit, declared := agent.ConfigUnitOf(profile)

	require.False(t, declared)
	require.Empty(t, unit.Files)
}

func TestPiConfigUnitNamesItsSettingsFile(t *testing.T) {
	t.Parallel()
	profile, ok := agent.Lookup("pi")
	require.True(t, ok)

	unit, declared := agent.ConfigUnitOf(profile)

	require.True(t, declared)
	require.Equal(t, ".pi/agent", unit.Dir)
	require.Equal(t,
		[]string{".pi/agent/settings.json", ".pi/agent/models.json", ".pi/agent/mcp.json"}, unit.HomePaths())
	require.Equal(t, "settings.json", unit.Managed)
	require.Equal(t, ".pi/agent/settings.json", unit.ManagedPath())
	require.Equal(t, "providers", unit.ProviderKey)
	require.Equal(t, []string{".pi/agent/auth.json"}, unit.CredentialStores)
	require.True(t, unit.Reads("models.json"), "models.json carries the providers the unit reads beside them")
	require.True(t, unit.Reads("mcp.json"), "mcp.json carries the servers the unit reads beside them")
	require.False(t, unit.Reads("auth.json"), "the login store is never part of the unit")

	for _, home := range unit.HomePaths() {
		require.True(t, readBackCovers(profile, home), "read back covers %s", home)
	}
	require.True(t, provisionCovers(profile, ".pi/agent/settings.json"), "the drop-in copies settings")
	// The login store stays on the host: pi signs in inside the sandbox, so
	// provisioning never copies it.
	require.True(t,
		readBackCovers(profile, unit.CredentialStores[0]),
		"read back covers %s", unit.CredentialStores[0],
	)
	require.False(
		t,
		provisionCovers(profile, unit.CredentialStores[0]),
		"provisioning keeps the login store on the host",
	)
	// models.json and mcp.json are unit members the drop-in rules leave on the
	// host, because their raw copies can carry keys or headers; the strict seed
	// reads them directly.
	for _, covered := range []string{".pi/agent/models.json", ".pi/agent/mcp.json"} {
		require.True(t, readBackCovers(profile, covered), "read back covers %s", covered)
		require.False(t, provisionCovers(profile, covered), "raw provisioning keeps %s on the host", covered)
	}
}

func TestCodexConfigUnitNamesItsConfigFile(t *testing.T) {
	t.Parallel()
	profile, ok := agent.Lookup("codex")
	require.True(t, ok)

	unit, declared := agent.ConfigUnitOf(profile)

	require.True(t, declared)
	require.Equal(t, []string{".codex/config.toml"}, unit.HomePaths())
	require.Equal(t, ".codex/config.toml", unit.ManagedPath())
	require.False(t, unit.Reads("work.config.toml"), "a profile file is not part of the unit")
	require.Equal(t, "model_providers", unit.ProviderKey)
	require.Equal(t, []string{".codex/auth.json"}, unit.CredentialStores)
	for _, home := range append(unit.HomePaths(), unit.CredentialStores...) {
		require.True(t, readBackCovers(profile, home), "read back covers %s", home)
	}
}

func TestClaudeCodeConfigUnitNamesItsSettingsFile(t *testing.T) {
	t.Parallel()
	profile, ok := agent.Lookup("claude-code")
	require.True(t, ok)

	unit, declared := agent.ConfigUnitOf(profile)

	require.True(t, declared)
	require.Equal(t, []string{".claude/settings.json"}, unit.HomePaths())
	require.Equal(t, ".claude/settings.json", unit.ManagedPath())
	require.Equal(t, []string{".claude/.credentials.json"}, unit.CredentialStores)
}
