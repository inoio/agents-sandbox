package firstrun

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

func TestHookNeedsCountGroupProvidedVariables(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	home, err := paths.UserHomeDir()
	require.NoError(t, err)
	groupConfig := filepath.Join(home, "group", configpaths.ProjectConfigDir)
	projectRoot := filepath.Join(home, "group", "proj")
	require.NoError(t, os.MkdirAll(groupConfig, 0o750))
	require.NoError(t, os.MkdirAll(projectRoot, 0o750))
	writeHostFile(t, groupConfig, "env", "GROUP_TOKEN=x\n")
	writeHostFile(t, groupConfig, "env.secret.yaml", "GROUP_SECRET:\n  value: x\n  host: example.com\n")
	paths = groupHookPaths{ConfigPaths: paths, root: projectRoot}
	run := seedRun{paths: paths, slug: "widget-abc", hookScripts: newHookScripts(t.TempDir(), t.TempDir(), nil)}
	hook := transfer.Hook{Command: "echo $GROUP_TOKEN $GROUP_SECRET $MISSING"}
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(`{}`), 100)
	require.NoError(t, err)

	needs := run.hookNeeds(document, []transfer.Hook{hook})

	require.Equal(t, map[transfer.Hook]hookcheck.Needs{hook: {Variables: []string{"MISSING"}}}, needs)
}
