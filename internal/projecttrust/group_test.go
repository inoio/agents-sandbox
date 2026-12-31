package projecttrust

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/projectguard"
)

func writeGroupFile(t *testing.T, groupDir, name, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(groupDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(groupDir, name), []byte(content), 0o600))
}

// TestComputeGroupProjectsOnlyConsumedInputs pins that the group projection
// covers the launcher config, env, env.secret, and env.secret.yaml, never
// secret values, and ignores files the slice does not consume.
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
	writeGroupFile(
		t,
		groupDir,
		"config.yaml",
		"memory: 8G\nhome:\n  .profile: {source: dotfiles/profile, hook: startup}\n",
	)
	writeGroupFile(t, filepath.Join(groupDir, "opencode2"), "opencode-model.json", `{"model":"x"}`+"\n")
	writeGroupFile(t, filepath.Join(groupDir, "opencode"), "tui.json", `{"theme":"dark"}`+"\n")
	writeGroupFile(t, groupDir, "notes.txt", "unrelated\n")

	projection, err := ComputeGroup(groupDir)
	require.NoError(t, err)
	require.NotEmpty(t, projection.Inputs)
	for _, input := range projection.Inputs {
		require.Contains(t, []InputKind{KindLauncherConfig, KindEnv, KindSecrets, KindFile}, input.Kind)
		if input.Kind == KindLauncherConfig {
			require.Equal(t, filepath.Join(groupDir, "config.yaml"), input.Path)
			require.Contains(t, input.Entries, `memory: "8G"`)
			require.Contains(t, input.Entries, `home..profile.source: "dotfiles/profile"`)
			require.Contains(t, input.Entries, `home..profile.hook: "startup"`)
		}
	}
	for _, agentFile := range []struct {
		rel     string
		content string
	}{
		{"opencode2/opencode-model.json", `{"model":"x"}` + "\n"},
		{"opencode/tui.json", `{"theme":"dark"}` + "\n"},
	} {
		path := filepath.Join(groupDir, filepath.FromSlash(agentFile.rel))
		input := inputAt(t, projection, path, KindFile)
		require.Equal(t, []string{strings.TrimSuffix(agentFile.content, "\n")}, input.Entries)
		require.Equal(
			t,
			fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(agentFile.content))),
			input.Digest,
		)
	}
	var lines []string
	for _, input := range projection.Inputs {
		lines = append(lines, input.Entries...)
	}
	rendered := strings.Join(lines, "\n")
	require.Contains(t, rendered, "GROUP_ENV=group-value")
	require.Contains(t, rendered, "GROUP_SECRET")
	require.Contains(t, rendered, `memory: "8G"`)
	require.NotContains(t, rendered, "super-secret-value")
	require.NotContains(t, rendered, "legacy-secret")
	require.NotContains(t, rendered, "FROM scratch")
	require.NotContains(t, rendered, "unrelated")
	require.False(t, hasInput(projection, filepath.Join(groupDir, "notes.txt")))
	require.False(t, hasInput(projection, filepath.Join(groupDir, configpaths.DockerFileName)))
}

func TestComputeGroupAgentConfigTreeChangesRequireApproval(t *testing.T) {
	for _, tc := range []struct {
		name         string
		mutate       func(t *testing.T, groupDir string)
		wantApproved bool
	}{
		{
			name:         "unchanged",
			mutate:       func(*testing.T, string) {},
			wantApproved: true,
		},
		{
			name: "changed content",
			mutate: func(t *testing.T, groupDir string) {
				writeGroupFile(
					t,
					filepath.Join(groupDir, "opencode2"),
					"opencode-model.json",
					`{"model":"other"}`+"\n",
				)
			},
		},
		{
			name: "added file",
			mutate: func(t *testing.T, groupDir string) {
				writeGroupFile(t, filepath.Join(groupDir, "opencode2"), "extra.json", `{}`+"\n")
			},
		},
		{
			name: "removed file",
			mutate: func(t *testing.T, groupDir string) {
				require.NoError(
					t,
					os.Remove(filepath.Join(groupDir, "opencode2", "opencode-model.json")),
				)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
			writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=1\n")
			writeGroupFile(
				t,
				filepath.Join(groupDir, "opencode2"),
				"opencode-model.json",
				`{"model":"x"}`+"\n",
			)
			initial, err := ComputeGroup(groupDir)
			require.NoError(t, err)
			approval := toApproval(initial)
			require.True(t, Evaluate(initial, approval).Approved)

			tc.mutate(t, groupDir)
			current, err := ComputeGroup(groupDir)
			require.NoError(t, err)
			require.Equal(t, tc.wantApproved, Evaluate(current, approval).Approved)
		})
	}
}

func TestComputeGroupProjectsMalformedAgentConfigAsContent(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	content := "{not valid json\n"
	writeGroupFile(t, filepath.Join(groupDir, "opencode2"), "opencode-model.json", content)

	projection, err := ComputeGroup(groupDir)
	require.NoError(t, err)
	input := inputAt(t, projection, filepath.Join(groupDir, "opencode2", "opencode-model.json"), KindFile)
	require.Equal(t, []string{"{not valid json"}, input.Entries)
	require.Equal(t, fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(content))), input.Digest)
}

// TestComputeGroupRejectsUnreadableAgentConfigFile pins that an unreadable
// file under a group agent config tree fails ComputeGroup rather than being
// skipped as an absent input.
func TestComputeGroupRejectsUnreadableAgentConfigFile(t *testing.T) {
	t.Run("non-regular file", func(t *testing.T) {
		groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
		agentDir := filepath.Join(groupDir, "opencode2")
		require.NoError(t, os.MkdirAll(agentDir, 0o750))
		link := filepath.Join(agentDir, "opencode-model.json")
		require.NoError(t, os.Symlink("/dev/zero", link))

		_, err := ComputeGroup(groupDir)
		require.Error(t, err)
		require.ErrorIs(t, err, errNotRegularFile)
	})

	t.Run("unreadable file", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root can read a file without read permission")
		}
		groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
		agentDir := filepath.Join(groupDir, "opencode2")
		path := filepath.Join(agentDir, "opencode-model.json")
		writeGroupFile(t, agentDir, "opencode-model.json", `{"model":"x"}`+"\n")
		require.NoError(t, os.Chmod(path, 0o000))
		t.Cleanup(func() { _ = os.Chmod(path, 0o600) })

		_, err := ComputeGroup(groupDir)
		require.Error(t, err)
		require.ErrorIs(t, err, fs.ErrPermission)
	})
}

func TestComputeGroupRejectsMalformedLauncherConfig(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, "config.yaml", "memory: [unclosed\n")

	_, err := ComputeGroup(groupDir)
	require.Error(t, err)
}

// TestGroupApprovalBindsExplicitNullLauncherSettings pins that adding or
// changing an explicit-null key changes the group projection digest, requires
// approval, and is refused by the guard read until re-approved.
func TestGroupApprovalBindsExplicitNullLauncherSettings(t *testing.T) {
	for _, tc := range []struct {
		name         string
		beforeConfig string
		after        string
		wantEntry    string
	}{
		{
			name:      "env-only group gains a null-only config",
			after:     "memory: null\n",
			wantEntry: "memory: null",
		},
		{
			name:         "existing config gains a null key",
			beforeConfig: "memory: 8G\n",
			after:        "memory: 8G\ntmp-size: null\n",
			wantEntry:    "tmp-size: null",
		},
		{
			name:         "existing config changes a value to null",
			beforeConfig: "memory: 8G\n",
			after:        "memory: null\n",
			wantEntry:    "memory: null",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
			writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=1\n")
			if tc.beforeConfig != "" {
				writeGroupFile(t, groupDir, "config.yaml", tc.beforeConfig)
			}
			initial, err := ComputeGroup(groupDir)
			require.NoError(t, err)
			approval := toApproval(initial)
			require.True(t, Evaluate(initial, approval).Approved)

			t.Cleanup(projectguard.Install(nil, nil))
			GuardLayers(GroupGuardLayer(groupDir, initial))

			writeGroupFile(t, groupDir, "config.yaml", tc.after)
			changed, err := ComputeGroup(groupDir)
			require.NoError(t, err)
			require.NotEqual(t, initial.Digest(), changed.Digest())
			require.False(t, Evaluate(changed, approval).Approved)

			var entries []string
			for _, input := range changed.Inputs {
				if input.Kind == KindLauncherConfig {
					entries = append(entries, input.Entries...)
				}
			}
			require.Contains(t, entries, tc.wantEntry)

			_, err = projectguard.ReadFile(filepath.Join(groupDir, "config.yaml"), os.ReadFile)
			require.ErrorIs(t, err, projectguard.ErrNotApproved)
		})
	}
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

// TestComputeGroupPropagatesStatErrors pins that an unsearchable group config
// dir is an error rather than an empty projection.
func TestComputeGroupPropagatesStatErrors(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can search a directory without search permission")
	}
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=1\n")
	require.NoError(t, os.Chmod(groupDir, 0o000))
	t.Cleanup(func() { _ = os.Chmod(groupDir, 0o750) })

	_, err := ComputeGroup(groupDir)
	require.ErrorIs(t, err, fs.ErrPermission)
}

// TestComputeGroupKeepsMissingAndNonRegularInputsAbsent pins that missing and
// non-regular inputs still project as absent; only other stat failures error.
func TestComputeGroupKeepsMissingAndNonRegularInputsAbsent(t *testing.T) {
	missing := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	projection, err := ComputeGroup(missing)
	require.NoError(t, err)
	require.True(t, projection.Empty())

	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	require.NoError(t, os.MkdirAll(filepath.Join(groupDir, configpaths.EnvFileName), 0o750))
	projection, err = ComputeGroup(groupDir)
	require.NoError(t, err)
	require.True(t, projection.Empty())

	loopDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	require.NoError(t, os.MkdirAll(loopDir, 0o750))
	require.NoError(t, os.Symlink(
		filepath.Join(loopDir, configpaths.EnvFileName),
		filepath.Join(loopDir, configpaths.EnvFileName),
	))
	_, err = ComputeGroup(loopDir)
	require.Error(t, err)
	require.NotErrorIs(t, err, fs.ErrNotExist)
}

// TestGroupGuardLayerEmptyGroupDirHasNoRoots pins that an empty group dir
// yields the projection without relative roots that would resolve against the
// process working directory.
func TestGroupGuardLayerEmptyGroupDirHasNoRoots(t *testing.T) {
	projection, err := ComputeGroup("")
	require.NoError(t, err)
	layer := GroupGuardLayer("", projection)
	require.Equal(t, projection, layer.Projection)
	require.Empty(t, layer.Roots)
	require.Empty(t, layer.ExactFileRoots)
	require.Empty(t, layer.GroupLocations)
}

// TestGroupGuardLayerCapturesAnIdentityWhenTheProjectionHasNone pins the
// fallback for a manually built projection: the identity is still recorded so
// replacing the group directory afterwards is refused.
func TestGroupGuardLayerCapturesAnIdentityWhenTheProjectionHasNone(t *testing.T) {
	base := t.TempDir()
	groupDir := filepath.Join(base, "group", configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=1\n")
	other := filepath.Join(base, "other")
	writeGroupFile(t, other, configpaths.EnvFileName, "GROUP=1\n")
	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GroupGuardLayer(groupDir, Projection{}))
	require.NoError(t, os.RemoveAll(groupDir))
	require.NoError(t, os.Symlink(other, groupDir))

	err := projectguard.Missing(filepath.Join(groupDir, configpaths.EnvFileName))
	require.ErrorIs(t, err, projectguard.ErrNotApproved)
}
