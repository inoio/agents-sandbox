package firstrun

import (
	"io/fs"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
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
