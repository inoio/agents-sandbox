package firstrun

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/projectguard"
)

func TestSetupGroupFoldsAlternativeSpellings(t *testing.T) {
	policy, strict := strictTransferPolicy("opencode2", true)
	require.True(t, strict)
	for first, second := range map[string]string{
		"permission": "permissions", "plugin": "plugins", "snapshot": "snapshots",
		"providers": "provider", "agents": "agent", "commands": "command",
	} {
		require.Equal(t, second, setupGroup(policy, first))
		require.Equal(t, second, setupGroup(policy, second))
	}
	require.Equal(t, "compaction", setupGroup(policy, "compaction"))
	require.Equal(t, "share", setupGroup(policy, "share"))
}

func TestReadSetupSnippetRefusesAnUnreadableFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode-missing.jsonc")
	document, err := readSetupSnippet(path)
	require.ErrorIs(t, err, fs.ErrInvalid)
	require.Nil(t, document)
}

type setupAgentWithoutMerger struct{ agent.Agent }

func TestSetupHomeConflictSkipsProfilesWithoutAMerger(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	writeHostFile(t, paths.UserConfigDir(), "config.yaml", "home: invalid\n")
	require.NoError(t, setupHomeConflict(setupAgentWithoutMerger{}, configpaths.ConfigScopes(paths, "")))
}

func TestReadSetupSnippetReportsAProjectGuardRefusal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "opencode.jsonc")
	require.NoError(t, os.WriteFile(path, []byte(`{"share":"disabled"}`), 0o600))
	restore := projectguard.Install([]string{dir}, nil)
	defer restore()

	document, err := readSetupSnippet(path)
	require.ErrorIs(t, err, projectguard.ErrNotApproved)
	require.Nil(t, document)
}

func TestManagedInstructionCopyReportsASymlinkedDestination(t *testing.T) {
	for name, test := range map[string]struct {
		unitName string
		prepare  func(t *testing.T, targetDir string)
	}{
		"agent config directory": {
			unitName: "CLAUDE.md",
			prepare: func(t *testing.T, targetDir string) {
				t.Helper()
				require.NoError(t, os.Symlink(t.TempDir(), targetDir))
			},
		},
		"intermediate directory": {
			unitName: filepath.Join("commands", "review.md"),
			prepare: func(t *testing.T, targetDir string) {
				t.Helper()
				require.NoError(t, os.MkdirAll(targetDir, 0o700))
				require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(targetDir, "commands")))
			},
		},
		"final file": {
			unitName: "CLAUDE.md",
			prepare: func(t *testing.T, targetDir string) {
				t.Helper()
				require.NoError(t, os.MkdirAll(targetDir, 0o700))
				target := filepath.Join(t.TempDir(), "CLAUDE.md")
				require.NoError(t, os.WriteFile(target, []byte("outside\n"), 0o600))
				require.NoError(t, os.Symlink(target, filepath.Join(targetDir, "CLAUDE.md")))
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			targetDir := filepath.Join(t.TempDir(), "claude")
			test.prepare(t, targetDir)
			lookup := managedInstructionCopy(targetDir, []string{"claude"}, nil)

			require.Equal(t,
				instructionDestination{
					path:      filepath.Join(targetDir, test.unitName),
					symlinked: true,
				},
				lookup(test.unitName),
			)
		})
	}
}

func TestManagedInstructionCopyKeepsALinkedCopyInAnotherScope(t *testing.T) {
	targetDir := filepath.Join(t.TempDir(), "per-repository", "claude")
	scopeDir := t.TempDir()
	linkedFile := filepath.Join(t.TempDir(), "CLAUDE.md")
	require.NoError(t, os.WriteFile(linkedFile, []byte("managed\n"), 0o600))
	destination := filepath.Join(scopeDir, "claude", "CLAUDE.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(destination), 0o700))
	require.NoError(t, os.Symlink(linkedFile, destination))
	scopes := []configpaths.ConfigScope{{Kind: configpaths.ScopeGenericUser, Dir: scopeDir}}
	lookup := managedInstructionCopy(targetDir, []string{"claude"}, scopes)

	require.Equal(t,
		instructionDestination{path: destination, symlinked: false},
		lookup("CLAUDE.md"),
	)
}

func TestHasSymlinkedPathRejectsAPathOutsideItsRoot(t *testing.T) {
	root := t.TempDir()

	require.True(t, hasSymlinkedPath(root, filepath.Join("..", "outside")))
}

func TestSetupSeedDirectorySnippetsPreservesDirectoryReadError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode2")
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	snippets, err := setupSeedDirectorySnippets(path, "opencode2", nil, false, true)
	var cause *fs.PathError
	require.ErrorAs(t, err, &cause)
	require.Equal(t, path, cause.Path)
	require.Empty(t, snippets)
}

func TestCheckSetupSeedWalksTheClaudeStateFileAsItsProjection(t *testing.T) {
	for name, test := range map[string]struct {
		agentName  string
		hostFiles  map[string]string
		hostOrder  []string
		snippetRel string
		snippet    string
		wantErr    string
	}{
		"conflicting state projection": {
			agentName: claudeCodeName,
			hostFiles: map[string]string{
				claudeStateFile: `{"mcpServers":{"docs":{"command":"npx"}},"primaryApiKey":"sk-secret"}`,
			},
			snippetRel: "claude/settings-extra.json",
			snippet:    `{"mcpServers":{}}`,
			wantErr:    "would overlap",
		},
		"state projection leaves out raw state keys": {
			agentName: claudeCodeName,
			hostFiles: map[string]string{
				claudeStateFile: `{"mcpServers":{"docs":{"command":"npx"}},"primaryApiKey":"sk-secret"}`,
			},
			snippetRel: "claude/settings-extra.json",
			snippet:    `{"primaryApiKey":"x"}`,
			wantErr:    "",
		},
		"settings file is read whole": {
			agentName: claudeCodeName,
			hostFiles: map[string]string{
				".claude/settings.json": `{"model":"sonnet","mcpServers":{"docs":{"command":"npx"}}}`,
			},
			snippetRel: "claude/settings-extra.json",
			snippet:    `{"model":"opus"}`,
			wantErr:    "would overlap",
		},
		"another agent does not walk the claude state": {
			agentName: "codex",
			hostFiles: map[string]string{
				claudeStateFile: `{"mcpServers":{"docs":{"command":"npx"}}}`,
			},
			snippetRel: "codex/config-extra.toml",
			snippet:    "mcpServers = 1\n",
			wantErr:    "",
		},
		"the state file continues to the next host file": {
			agentName: claudeCodeName,
			hostFiles: map[string]string{
				claudeStateFile:         `{"mcpServers":{"docs":{"command":"npx"}}}`,
				".claude/settings.json": `{"theme":"dark"}`,
			},
			hostOrder:  []string{claudeStateFile, ".claude/settings.json"},
			snippetRel: "claude/settings-extra.json",
			snippet:    `{"theme":"light"}`,
			wantErr:    "would overlap",
		},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			hostHome := t.TempDir()
			for rel, content := range test.hostFiles {
				writeHostFile(t, hostHome, rel, content)
			}
			order := test.hostOrder
			if order == nil {
				for rel := range test.hostFiles {
					order = append(order, rel)
				}
			}
			var hostFiles []string
			for _, rel := range order {
				hostFiles = append(hostFiles, filepath.Join(hostHome, rel))
			}
			writeHostFile(t, paths.UserSlugConfigDir("widget-abc"), test.snippetRel, test.snippet)
			facts := Facts{
				Agent: test.agentName, Slug: "widget-abc", StrictTransfer: true, HostFiles: hostFiles,
			}

			err := facts.checkSetupSeed(paths, hostHome)

			if test.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, test.wantErr)
		})
	}
}
