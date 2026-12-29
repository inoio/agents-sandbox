package secretbinding

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/projectguard"
)

func TestProjectDeclarationFindsBothSecretFormats(t *testing.T) {
	for name, testCase := range map[string]struct {
		file, content string
	}{
		"YAML":   {"env.secret.yaml", "KEY:\n  value: project-value\n  host: api.example\n"},
		"legacy": {"env.secret", "KEY=project-value@api.example\n"},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			writeFile(t, filepath.Join(paths.ProjectConfigDir(), testCase.file), testCase.content)

			projectFile, err := ProjectDeclaration(paths, "KEY")

			require.NoError(t, err)
			require.Equal(t, testCase.file, projectFile)
		})
	}
}

func TestProjectDeclarationChecksAWithheldLayer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	projectDir := paths.ProjectConfigDir()
	writeFile(t, filepath.Join(projectDir, "env.secret.yaml"), "KEY:\n  value: project-value\n  host: api.example\n")
	t.Cleanup(projectguard.Install([]string{projectDir}, nil))

	_, err := ProjectDeclaration(configpaths.WithoutProjectLayer(paths), "KEY")

	var readError *projectSecretError
	require.ErrorAs(t, err, &readError)
	require.NotContains(t, err.Error(), "project-value")
}

func TestProjectDeclarationRefusesAnUnreadableSecretFileWithoutItsContent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	marker := "private-project-secret-value"
	writeFile(t, filepath.Join(paths.ProjectConfigDir(), "env.secret.yaml"), "KEY: ["+marker+"\n")

	_, err := ProjectDeclaration(paths, "KEY")

	var readError *projectSecretError
	require.ErrorAs(t, err, &readError)
	require.Contains(t, err.Error(), "env.secret.yaml")
	require.NotContains(t, err.Error(), marker)
}

func TestProjectDeclarationDoesNotReadTheWorkingDirectoryWithoutAProjectScope(t *testing.T) {
	workingDir := t.TempDir()
	writeFile(t, filepath.Join(workingDir, "env.secret.yaml"), "KEY:\n  value: local-value\n  host: api.example\n")
	t.Chdir(workingDir)

	projectFile, err := ProjectDeclaration(noProjectConfigPaths{}, "KEY")

	require.NoError(t, err)
	require.Empty(t, projectFile)
}

func TestProjectDeclarationRefusesNonRegularSecretFiles(t *testing.T) {
	secretFiles := []struct {
		name   string
		create func(string) error
	}{
		{name: "directory", create: func(path string) error { return os.Mkdir(path, 0o700) }},
		{name: "character-device symlink", create: func(path string) error { return os.Symlink("/dev/null", path) }},
	}
	for _, name := range []string{"env.secret.yaml", "env.secret"} {
		for _, secretFile := range secretFiles {
			t.Run(name+"/"+secretFile.name, func(t *testing.T) {
				configpathstest.WithMockConfigPaths(t)
				paths := configpaths.Get()
				secretPath := filepath.Join(paths.ProjectConfigDir(), name)
				require.NoError(t, secretFile.create(secretPath))

				_, err := ProjectDeclaration(paths, "KEY")

				var readError *projectSecretError
				require.ErrorAs(t, err, &readError)
				require.Contains(t, err.Error(), name)
			})
		}
	}
}

func TestCheckProjectSecretFileRefusesAStatError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "env.secret.yaml")
	require.NoError(t, os.Symlink(path, path))

	err := checkProjectSecretFile(path)

	var readError *projectSecretError
	require.ErrorAs(t, err, &readError)
	require.Contains(t, err.Error(), "env.secret.yaml")
}

func TestProjectDeclarationRefusesASecretFileThatCannotBeStatted(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	secretPath := filepath.Join(paths.ProjectConfigDir(), "env.secret.yaml")
	require.NoError(t, os.Symlink(secretPath, secretPath))

	_, err := ProjectDeclaration(paths, "KEY")

	var readError *projectSecretError
	require.ErrorAs(t, err, &readError)
	require.Contains(t, err.Error(), "env.secret.yaml")
}

func TestProjectDeclarationRefusesAnUnapprovedLegacyFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	projectDir := paths.ProjectConfigDir()
	legacyPath := filepath.Join(projectDir, configpaths.EnvSecretFileName)
	legacyContent := "KEY=private-project-value@api.example\n"
	writeFile(t, legacyPath, legacyContent)
	t.Cleanup(projectguard.Install([]string{projectDir}, map[string]projectguard.Approval{
		legacyPath: projectguard.ApprovalOf([]byte("different content")),
	}))

	_, err := ProjectDeclaration(paths, "OTHER")

	var readError *projectSecretError
	require.ErrorAs(t, err, &readError)
	require.NotContains(t, err.Error(), "private-project-value")
}

type noProjectConfigPaths struct {
	configpaths.ConfigPaths
}

func (noProjectConfigPaths) ProjectConfigDir() string { return "" }
