package projecttrust

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configread"
)

func writeGroupFile(t *testing.T, groupDir, name, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(groupDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(groupDir, name), []byte(content), 0o600))
}

// TestComputeGroupProjectsOnlyConsumedInputs pins that the group projection
// covers env, env.secret, and env.secret.yaml, never secret values, and ignores
// config files the slice does not consume yet.
func TestComputeGroupProjectsOnlyConsumedInputs(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP_ENV=group-value\n")
	writeGroupFile(t, groupDir, configpaths.EnvSecretFileName, "LEGACY=legacy-secret@legacy.example\n")
	writeGroupFile(
		t,
		groupDir,
		configpaths.EnvSecretFileName+".yaml",
		"GROUP_SECRET:\n  value: super-secret-value\n  host: api.example\n",
	)
	writeGroupFile(t, groupDir, configpaths.DockerFileName, "FROM scratch\n")
	writeGroupFile(t, groupDir, "config.yaml", "memory: 8G\n")
	require.NoError(t, os.MkdirAll(filepath.Join(groupDir, "opencode2"), 0o750))

	projection, err := ComputeGroup(groupDir)
	require.NoError(t, err)
	require.NotEmpty(t, projection.Inputs)
	for _, input := range projection.Inputs {
		require.Contains(t, []InputKind{KindEnv, KindSecrets}, input.Kind)
	}
	var lines []string
	for _, input := range projection.Inputs {
		lines = append(lines, input.Entries...)
	}
	rendered := strings.Join(lines, "\n")
	require.Contains(t, rendered, "GROUP_ENV=group-value")
	require.Contains(t, rendered, "GROUP_SECRET")
	require.NotContains(t, rendered, "super-secret-value")
	require.NotContains(t, rendered, "legacy-secret")
}

func TestComputeGroupHandlesEmptyAndOversizedInputs(t *testing.T) {
	cwd := t.TempDir()
	writeGroupFile(t, cwd, configpaths.EnvFileName, "CWD_ENV=must-not-be-read\n")
	t.Chdir(cwd)
	projection, err := ComputeGroup("")
	require.NoError(t, err)
	require.Empty(t, projection.Inputs)

	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	require.NoError(t, os.MkdirAll(groupDir, 0o750))
	file, err := os.Create(filepath.Join(groupDir, configpaths.EnvFileName))
	require.NoError(t, err)
	require.NoError(t, file.Truncate(configread.MaxBytes+1))
	require.NoError(t, file.Close())
	_, err = ComputeGroup(groupDir)
	require.ErrorIs(t, err, configread.ErrTooLarge)
}
