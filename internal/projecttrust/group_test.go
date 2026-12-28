package projecttrust

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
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

func TestApproveGroupRecordsTheProjectionOnApproval(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=1\n")
	projection, err := ComputeGroup(groupDir)
	require.NoError(t, err)
	decision := Evaluate(projection, state.ApprovedProjectLayer{})
	ui := &termiotest.Mock{IsInteractiveResult: true}
	var prompt string
	ui.SelectFn = func(message string, _ []termio.Choice, defaultKey string) (string, error) {
		prompt = message
		require.Equal(t, declineKey, defaultKey)
		return approveKey, nil
	}

	require.NoError(t, ApproveGroup(ui, groupDir, decision))
	require.Contains(t, prompt, "project group config")
	require.Contains(t, prompt, groupDir)
	require.Contains(t, prompt, "not approved yet")
	require.Contains(t, prompt, "GROUP=1")
	approval, found, err := LoadGroupApproval(groupDir)
	require.NoError(t, err)
	require.True(t, found)
	require.True(t, Evaluate(projection, approval).Approved)

	writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=2\n")
	changedProjection, err := ComputeGroup(groupDir)
	require.NoError(t, err)
	changed := Evaluate(changedProjection, approval)
	require.False(t, changed.Approved)
	require.Contains(t, RenderGroupChanges(changed, groupDir), "changed since you last approved")
	require.Contains(t, IgnoredGroupWarning(changed, groupDir), "project group config changed and is not approved")
}

func TestApproveGroupIsNoOpWhenApprovedAndReportsPromptErrors(t *testing.T) {
	require.NoError(t, ApproveGroup(&termiotest.Mock{}, "/tmp/group", Decision{Approved: true}))

	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=1\n")
	projection, err := ComputeGroup(groupDir)
	require.NoError(t, err)
	decision := Evaluate(projection, state.ApprovedProjectLayer{})
	ui := &termiotest.Mock{IsInteractiveResult: true}
	promptErr := os.ErrPermission
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "", promptErr }
	err = ApproveGroup(ui, groupDir, decision)
	require.ErrorIs(t, err, promptErr)
}

func TestGroupApprovalSurfacesRootStateErrors(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=1\n")
	projection, err := ComputeGroup(groupDir)
	require.NoError(t, err)
	testutil.WriteFile(t, configpaths.Get().UserStateDir(), "state.yaml", "schema: [not-valid")

	foundBefore, _, err := LoadGroupApproval(groupDir)
	require.ErrorIs(t, err, state.ErrStateUnparsable)
	require.Zero(t, foundBefore)
	require.ErrorIs(t, RecordGroupApproval(groupDir, projection), state.ErrStateUnparsable)
}

func TestApproveGroupRefusesWithoutTerminalOrOnDecline(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=1\n")
	projection, err := ComputeGroup(groupDir)
	require.NoError(t, err)
	decision := Evaluate(projection, state.ApprovedProjectLayer{})

	err = ApproveGroup(&termiotest.Mock{}, groupDir, decision)
	require.ErrorIs(t, err, ErrGroupApprovalRequired)
	_, found, loadErr := LoadGroupApproval(groupDir)
	require.NoError(t, loadErr)
	require.False(t, found)

	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return declineKey, nil }
	err = ApproveGroup(ui, groupDir, decision)
	require.ErrorIs(t, err, ErrGroupDeclined)
	require.ErrorIs(t, err, termio.ErrCancelled)
	_, found, loadErr = LoadGroupApproval(groupDir)
	require.NoError(t, loadErr)
	require.False(t, found)
}

func TestGroupApprovalIsKeyedByCanonicalGroupDir(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=1\n")
	projection, err := ComputeGroup(groupDir)
	require.NoError(t, err)
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(groupDir, link))

	require.NoError(t, RecordGroupApproval(link, projection))
	for _, dir := range []string{groupDir, link} {
		approval, found, err := LoadGroupApproval(dir)
		require.NoError(t, err)
		require.True(t, found)
		require.True(t, Evaluate(projection, approval).Approved)
	}
}

func TestGroupApprovalRemedyNamesAProjectInsideTheParent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	groupDir := filepath.Join(t.TempDir(), "group", configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=1\n")
	projection, err := ComputeGroup(groupDir)
	require.NoError(t, err)
	decision := Evaluate(projection, state.ApprovedProjectLayer{})

	err = ApproveGroup(&termiotest.Mock{}, groupDir, decision)
	require.ErrorIs(t, err, ErrGroupApprovalRequired)
	require.Contains(t, err.Error(), "in a project inside "+filepath.Dir(groupDir))
	require.NotContains(t, err.Error(), "interactively under "+groupDir)
}

func TestGuardLayersRejectsAReplacedGroupDirectory(t *testing.T) {
	base := t.TempDir()
	groupDir := filepath.Join(base, "group", configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=1\n")
	projection, err := ComputeGroup(groupDir)
	require.NoError(t, err)
	other := filepath.Join(t.TempDir(), "other")
	writeGroupFile(t, other, configpaths.EnvFileName, "GROUP=2\n")
	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GroupGuardLayer(groupDir, projection))

	require.NoError(t, os.RemoveAll(groupDir))
	require.NoError(t, os.Symlink(other, groupDir))
	_, err = projectguard.ReadFile(filepath.Join(groupDir, configpaths.EnvFileName), os.ReadFile)

	require.ErrorIs(t, err, projectguard.ErrNotApproved)
}

func TestGuardLayersVerifiesGroupReads(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=1\n")
	projection, err := ComputeGroup(groupDir)
	require.NoError(t, err)
	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GroupGuardLayer(groupDir, projection))

	path := filepath.Join(groupDir, configpaths.EnvFileName)
	data, err := projectguard.ReadFile(path, os.ReadFile)
	require.NoError(t, err)
	require.Equal(t, "GROUP=1\n", string(data))

	require.NoError(t, os.WriteFile(path, []byte("GROUP=2\n"), 0o600))
	_, err = projectguard.ReadFile(path, os.ReadFile)
	require.ErrorIs(t, err, projectguard.ErrNotApproved)
}
