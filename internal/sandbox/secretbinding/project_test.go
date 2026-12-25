package secretbinding

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
)

func TestProjectWarningNamesTheMentioningFile(t *testing.T) {
	for _, content := range []string{`{"key":"{env:KEY}"}`, `{"key":"$KEY"}`} {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		config := filepath.Join(paths.ProjectConfigDir(), "opencode", "opencode.json")
		writeFile(t, config, content)

		warning := ProjectWarning(paths, testSlug, "KEY")

		require.Contains(t, warning, "mentions KEY")
		require.Contains(t, warning, config)
		require.Contains(t, warning, "also applies to that project config")
		require.Contains(t, warning, "rename or remove the name there")
		require.Contains(t, warning, "Removing KEY from "+
			filepath.Join(paths.UserSlugConfigDir(testSlug), "env.secret.yaml")+
			" instead leaves the imported config with an unresolved placeholder")
		require.Contains(t, warning, "not workspace files such as opencode.json, .mcp.json, "+
			".claude/settings.json or .codex/config.toml")
	}
}

func TestProjectWarningNamesEveryMentioningFileOnce(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	first := filepath.Join(paths.ProjectConfigDir(), "opencode", "a.json")
	second := filepath.Join(paths.ProjectConfigDir(), "opencode", "b.json")
	source := filepath.Join(paths.ProjectConfigDir(), "tool.env")
	for _, file := range []string{first, second, source} {
		writeFile(t, file, `{"key":"$KEY"}`)
	}
	writeFile(t, filepath.Join(paths.ProjectConfigDir(), "config.yaml"),
		"home:\n  .tool.env: tool.env\n  .other.json: opencode/a.json\n")

	warning := ProjectWarning(paths, testSlug, "KEY")

	for _, file := range []string{first, second, source} {
		require.Equal(t, 1, strings.Count(warning, file), warning)
	}
}

func TestProjectWarningIgnoresALegacyLineTheLoaderSkips(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	config := filepath.Join(paths.ProjectConfigDir(), "opencode", "opencode.json")
	writeFile(t, config, `{"key":"$KEY"}`)
	writeFile(t, filepath.Join(paths.ProjectConfigDir(), "env.secret"), "KEY=hostless\n")

	require.Contains(t, ProjectWarning(paths, testSlug, "KEY"), config)

	writeFile(t, filepath.Join(paths.ProjectConfigDir(), "env.secret"), "KEY=v@api.example\n")

	require.Empty(t, ProjectWarning(paths, testSlug, "KEY"))
}

func TestProjectWarningSeesAProjectHomeSource(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	writeFile(t, filepath.Join(paths.ProjectConfigDir(), "config.yaml"), "home:\n  .tool.env: tool.env\n")
	source := filepath.Join(paths.ProjectConfigDir(), "tool.env")
	writeFile(t, source, "TOKEN=${KEY}\n")

	require.Contains(t, ProjectWarning(paths, testSlug, "KEY"), source)
}

func TestProjectWarningIsEmptyWithoutAMention(t *testing.T) {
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
	t.Run("legacy secret file", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		require.NoError(t, os.MkdirAll(filepath.Join(paths.ProjectConfigDir(), "env.secret"), 0o700))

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
