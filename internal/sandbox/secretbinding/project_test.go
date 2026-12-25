package secretbinding

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
)

func TestProjectWarningNamesTheReferencingFile(t *testing.T) {
	for _, content := range []string{`{"key":"{env:KEY}"}`, `{"key":"$KEY"}`} {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		config := filepath.Join(paths.ProjectConfigDir(), "opencode", "opencode.json")
		writeFile(t, config, content)

		warning := ProjectWarning(paths, testSlug, "KEY")

		require.Contains(t, warning, config)
		require.Contains(t, warning, "also applies to that project config")
		require.Contains(t, warning, "remove KEY from "+
			filepath.Join(paths.UserSlugConfigDir(testSlug), "env.secret.yaml"))
	}
}

func TestProjectWarningSeesAProjectHomeSource(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	writeFile(t, filepath.Join(paths.ProjectConfigDir(), "config.yaml"), "home:\n  .tool.env: tool.env\n")
	source := filepath.Join(paths.ProjectConfigDir(), "tool.env")
	writeFile(t, source, "TOKEN=${KEY}\n")

	require.Contains(t, ProjectWarning(paths, testSlug, "KEY"), source)
}

func TestProjectWarningIsEmptyWithoutAReference(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	writeFile(t, filepath.Join(paths.ProjectConfigDir(), "opencode", "opencode.json"), `{"key":"$OTHER"}`)
	writeFile(t, filepath.Join(paths.UserConfigDir(), "opencode", "opencode.json"), `{"key":"$KEY"}`)

	require.Empty(t, ProjectWarning(paths, testSlug, "KEY"))
	require.Empty(t, ProjectWarning(configpaths.WithoutProjectLayer(paths), testSlug, "KEY"))
}

func TestProjectWarningIsEmptyWhenTheProjectDeclaresTheName(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	writeFile(t, filepath.Join(paths.ProjectConfigDir(), "opencode", "opencode.json"), `{"key":"$KEY"}`)
	require.NoError(t, envsecret.WriteSecretSpec(paths.ProjectConfigDir(), "KEY", proposedSpec()))

	require.Empty(t, ProjectWarning(paths, testSlug, "KEY"))
}

func TestProjectWarningReportsAnUnreadableProject(t *testing.T) {
	t.Run("secret file", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		writeFile(t, filepath.Join(paths.ProjectConfigDir(), "env.secret.yaml"), "KEY: [")

		require.Contains(t, ProjectWarning(paths, testSlug, "KEY"), "Could not check")
	})
	t.Run("unapproved file", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		config := filepath.Join(paths.ProjectConfigDir(), "config.yaml")
		writeFile(t, config, "home: {}\n")
		root, err := filepath.Abs(paths.ProjectConfigDir())
		require.NoError(t, err)
		root, err = filepath.EvalSymlinks(root)
		require.NoError(t, err)
		t.Cleanup(projectguard.Install([]string{root}, map[string]projectguard.Approval{}))
		_, err = os.Stat(config)
		require.NoError(t, err)

		require.Contains(t, ProjectWarning(paths, testSlug, "KEY"), "Could not check")
	})
}
