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

func TestManagedInstructionCopyTreatsASymlinkedTargetDirectoryAsManaged(t *testing.T) {
	parent := t.TempDir()
	targetDir := filepath.Join(parent, "claude")
	require.NoError(t, os.Symlink(t.TempDir(), targetDir))

	lookup := managedInstructionCopy(targetDir, []string{"claude"}, nil)

	require.Equal(t, filepath.Join(targetDir, "CLAUDE.md"), lookup("CLAUDE.md"))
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
