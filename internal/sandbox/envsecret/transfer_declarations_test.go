package envsecret

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
)

func TestDeclaredForTransferReadsTheUserScopes(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	require.NoError(t, WriteSecretSpec(paths.UserConfigDir(), "GENERIC",
		SecretSpec{Value: "v", Host: "a.example", Hosts: []string{"b.example"}}))
	require.NoError(t, WriteSecretSpec(paths.UserSlugConfigDir("widget-abc"), "SLUG",
		SecretSpec{Value: "v", Hosts: []string{"c.example"}}))
	require.NoError(t, WriteSecretSpec(paths.UserSlugConfigDir("widget-abc"), "ANY",
		SecretSpec{Value: "v", AllowAnyHostDangerous: true}))

	declared := DeclaredForTransfer(paths, "widget-abc")

	require.Equal(t, map[string][]string{
		"GENERIC": {"a.example", "b.example"},
		"SLUG":    {"c.example"},
	}, declared.Hosts)
}

func TestDeclaredForTransferOffersNoHeaderRestrictedDeclaration(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	require.NoError(t, WriteSecretSpec(paths.UserConfigDir(), "RESTRICTED",
		SecretSpec{Value: "v", Hosts: []string{"api.openai.com"}, HeaderFields: []string{"x-api-key"}}))

	declared := DeclaredForTransfer(paths, "widget-abc")

	require.Empty(t, declared.Hosts,
		"the header a provider sends its key in is unknown, so a header-restricted declaration may never substitute")
	require.Equal(t, map[string]HeaderScope{
		"RESTRICTED": {Hosts: []string{"api.openai.com"}, Fields: []string{"x-api-key"}},
	}, declared.HeaderBound)
}

func TestDeclaredForTransferIgnoresTheProjectScope(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	projectDir := paths.ProjectConfigDir()
	require.NotEmpty(t, projectDir)
	require.NoError(t, WriteSecretSpec(projectDir, "PROJECT",
		SecretSpec{Value: "v", Hosts: []string{"p.example"}}))

	declared := DeclaredForTransfer(paths, "widget-abc")

	require.Empty(t, declared.Hosts)
	require.Equal(t, map[string]bool{"PROJECT": true}, declared.ProjectOwned)
}

func TestDeclaredForTransferUsesTheRuntimePrecedence(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slugDir := paths.UserSlugConfigDir("widget-abc")
	require.NoError(t, WriteSecretSpec(slugDir, "SAME_SCOPE",
		SecretSpec{Value: "v", Hosts: []string{"yaml.example"}}))
	require.NoError(t, WriteSecretSpec(paths.UserConfigDir(), "CROSS_SCOPE",
		SecretSpec{Value: "v", Hosts: []string{"generic-yaml.example"}}))
	require.NoError(t, WriteSecretSpec(slugDir, "UNBOUNDED",
		SecretSpec{Value: "v", AllowAnyHostDangerous: true}))
	require.NoError(t, WriteSecretSpec(paths.ProjectConfigDir(), "PROJECT_WINS",
		SecretSpec{Value: "v", Hosts: []string{"project.example"}}))
	require.NoError(t, WriteSecretSpec(slugDir, "PROJECT_WINS",
		SecretSpec{Value: "v", Hosts: []string{"slug.example"}}))
	writeLegacySecrets(t, slugDir, "SAME_SCOPE=v@legacy.example\nCROSS_SCOPE=v@slug-legacy.example\n"+
		"UNBOUNDED=v@bounded.example\nLEGACY_ONLY=v@legacy-only.example\n")

	declared := DeclaredForTransfer(paths, "widget-abc")

	require.Equal(t, map[string][]string{
		"SAME_SCOPE":  {"yaml.example"},
		"CROSS_SCOPE": {"generic-yaml.example"},
		"LEGACY_ONLY": {"legacy-only.example"},
	}, declared.Hosts, "every YAML file loads after every legacy file, and the project scope authorizes nothing")
}

func TestDeclaredForTransferLeavesAProjectLegacyDeclarationToTheUserScope(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	require.NoError(t, os.MkdirAll(paths.ProjectConfigDir(), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(paths.ProjectConfigDir(), "env.secret"),
		[]byte("X_API_KEY=v@other.example\n"), 0o600))

	declared := DeclaredForTransfer(paths, "widget-abc")

	require.False(t, declared.ProjectOwned["X_API_KEY"],
		"every env.secret.yaml loads after every env.secret, so the seed's per-slug YAML wins over it")
	require.NotContains(t, declared.Hosts, "X_API_KEY", "a project declaration authorizes no reference")
}

func writeLegacySecrets(t *testing.T, dir, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, configpaths.EnvSecretFileName), []byte(content), 0o600))
}

func TestDeclaredForTransferMarksADeclarationHoldingItsOwnPlaceholder(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	require.NoError(t, WriteSecretSpec(paths.UserConfigDir(), "LITERAL",
		SecretSpec{Value: "v", Host: "a.example", Placeholder: PlaceholderFor("LITERAL")}))
	require.NoError(t, WriteSecretSpec(paths.UserConfigDir(), "OWN",
		SecretSpec{Value: "v", Host: "b.example", Placeholder: "custom"}))

	declared := DeclaredForTransfer(paths, "widget-abc")

	require.Equal(t, map[string]bool{"LITERAL": true}, declared.LiteralPlaceholders)
}

func TestDeclaredForTransferRecordsAnAnyHostSecretApartFromTheAuthorizedOnes(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	require.NoError(t, WriteSecretSpec(paths.UserSlugConfigDir("widget-abc"), "ANYHOST",
		SecretSpec{Value: "v", AllowAnyHostDangerous: true}))
	require.NoError(t, WriteSecretSpec(paths.UserSlugConfigDir("widget-abc"), "PINNED",
		SecretSpec{Value: "v", Host: "a.example.com"}))

	declared := DeclaredForTransfer(paths, "widget-abc")

	require.Equal(t, map[string]bool{"ANYHOST": true}, declared.AnyHost)
	require.NotContains(t, declared.Hosts, "ANYHOST")
	require.Contains(t, declared.Hosts, "PINNED")
}

// TestDeclaredForTransferTreatsGroupWinnersAsUnauthorizing pins the
// launch-equivalent declaration view: a group winner contributes no reference
// authorization to the shared per-slug target, a group-only name is undeclared,
// and an overridden generic declaration is not revived.
func TestDeclaredForTransferTreatsGroupWinnersAsUnauthorizing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	configpathstest.WithRealConfigPaths(t)
	home, err := configpaths.Get().UserHomeDir()
	require.NoError(t, err)
	home, err = filepath.EvalSymlinks(home)
	require.NoError(t, err)
	groupRoot := filepath.Join(home, "group")
	groupConfig := filepath.Join(groupRoot, configpaths.ProjectConfigDir)
	projectRoot := filepath.Join(groupRoot, "proj")
	require.NoError(t, os.MkdirAll(groupConfig, 0o750))
	require.NoError(t, os.MkdirAll(projectRoot, 0o750))
	t.Chdir(projectRoot)
	configpathstest.WithWorkspaceRootLocator(t, func(string) (string, bool) { return projectRoot, true })

	paths := configpaths.Get()
	require.NoError(t, WriteSecretSpec(paths.UserConfigDir(), "SHARED",
		SecretSpec{Value: "v", Hosts: []string{"generic.example"}}))
	require.NoError(t, WriteSecretSpec(groupConfig, "SHARED",
		SecretSpec{Value: "v", Hosts: []string{"group.example"}}))
	require.NoError(t, WriteSecretSpec(groupConfig, "GROUP_ONLY",
		SecretSpec{Value: "v", Hosts: []string{"only.example"}}))
	require.NoError(t, WriteSecretSpec(groupConfig, "GROUP_ANY",
		SecretSpec{Value: "v", AllowAnyHostDangerous: true}))
	require.NoError(t, WriteSecretSpec(groupConfig, "SLUG_WINS",
		SecretSpec{Value: "v", Hosts: []string{"group.example"}}))
	require.NoError(t, WriteSecretSpec(paths.UserSlugConfigDir("widget-abc"), "SLUG_WINS",
		SecretSpec{Value: "v", Hosts: []string{"slug.example"}}))
	writeLegacySecrets(t, paths.UserSlugConfigDir("widget-abc"), "SHARED=v@legacy.example\n")

	declared := DeclaredForTransfer(paths, "widget-abc")

	require.Equal(t, map[string][]string{"SLUG_WINS": {"slug.example"}}, declared.Hosts)
	require.Equal(t, map[string]bool{"GROUP_ANY": true}, declared.AnyHost)
	require.Equal(t, map[string]bool{"SHARED": true, "GROUP_ONLY": true}, declared.GroupOwned,
		"a group winner is recorded as group-owned so admission refuses the shared target")
}
