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

	needs, groupOnly, err := run.hookNeeds(document, []transfer.Hook{hook})
	require.NoError(t, err)

	require.Equal(t, map[transfer.Hook]hookcheck.Needs{hook: {Variables: []string{"MISSING"}}}, needs)
	require.Equal(t,
		map[transfer.Hook][]string{hook: {"GROUP_SECRET", "GROUP_TOKEN"}}, groupOnly)
}

// A name both the generic-user scope and a group supply is not group-only: the
// generic user deletion before the group insertion in the scope chain would
// have left it group-only under per-scope attribution.
func TestHookNeedsDoesNotNameANameAGenericUserScopeAlsoSupplies(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	home, err := paths.UserHomeDir()
	require.NoError(t, err)
	groupConfig := filepath.Join(home, "group", configpaths.ProjectConfigDir)
	projectRoot := filepath.Join(home, "group", "proj")
	require.NoError(t, os.MkdirAll(groupConfig, 0o750))
	require.NoError(t, os.MkdirAll(projectRoot, 0o750))
	writeHostFile(t, paths.UserConfigDir(), "env", "TOKEN=generic\n")
	writeHostFile(t, groupConfig, "env", "TOKEN=group\n")
	paths = groupHookPaths{ConfigPaths: paths, root: projectRoot}
	run := seedRun{paths: paths, slug: "widget-abc", hookScripts: newHookScripts(t.TempDir(), t.TempDir(), nil)}
	hook := transfer.Hook{Command: "echo $TOKEN"}
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(`{}`), 100)
	require.NoError(t, err)

	needs, groupOnly, err := run.hookNeeds(document, []transfer.Hook{hook})
	require.NoError(t, err)

	require.Empty(t, needs)
	require.Empty(t, groupOnly)
}

// Provided names follow the launch loader's merged precedence across scopes:
// a generic-user hostless YAML secret overrides a group legacy secret, so
// TOKEN is dropped and stays needed instead of being reported as provided.
func TestHookNeedsUsesMergedScopePrecedenceForProvidedNames(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	home, err := paths.UserHomeDir()
	require.NoError(t, err)
	groupConfig := filepath.Join(home, "group", configpaths.ProjectConfigDir)
	projectRoot := filepath.Join(home, "group", "proj")
	require.NoError(t, os.MkdirAll(groupConfig, 0o750))
	require.NoError(t, os.MkdirAll(projectRoot, 0o750))
	writeHostFile(t, paths.UserConfigDir(), "env.secret.yaml", "TOKEN:\n  value: generic\n")
	writeHostFile(t, groupConfig, "env.secret", "TOKEN=value@example.com\n")
	paths = groupHookPaths{ConfigPaths: paths, root: projectRoot}
	run := seedRun{paths: paths, slug: "widget-abc", hookScripts: newHookScripts(t.TempDir(), t.TempDir(), nil)}
	hook := transfer.Hook{Command: "echo $TOKEN"}
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(`{}`), 100)
	require.NoError(t, err)

	needs, groupOnly, err := run.hookNeeds(document, []transfer.Hook{hook})
	require.NoError(t, err)

	require.Equal(t, map[transfer.Hook]hookcheck.Needs{hook: {Variables: []string{"TOKEN"}}}, needs)
	require.Empty(t, groupOnly)
	provided, only, err := run.providedVariables(document)
	require.NoError(t, err)
	require.False(t, provided["TOKEN"])
	require.False(t, only["TOKEN"])
}

// The imported settings' env table provides a name and makes it non-group-only,
// while a group name absent from it stays group-only.
func TestProvidedVariablesCountImportedEnvAndExcludeItFromGroupOnly(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	home, err := paths.UserHomeDir()
	require.NoError(t, err)
	groupConfig := filepath.Join(home, "group", configpaths.ProjectConfigDir)
	projectRoot := filepath.Join(home, "group", "proj")
	require.NoError(t, os.MkdirAll(groupConfig, 0o750))
	require.NoError(t, os.MkdirAll(projectRoot, 0o750))
	writeHostFile(t, groupConfig, "env", "GROUP_TOKEN=x\nGROUP_SECRET=y\n")
	paths = groupHookPaths{ConfigPaths: paths, root: projectRoot}
	run := seedRun{paths: paths, slug: "widget-abc", hookScripts: newHookScripts(t.TempDir(), t.TempDir(), nil)}
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON,
		[]byte(`{"env":{"GROUP_TOKEN":"x"},"model":"m"}`), 100)
	require.NoError(t, err)

	provided, groupOnly, err := run.providedVariables(document)
	require.NoError(t, err)

	require.True(t, provided["GROUP_TOKEN"])
	require.True(t, provided["GROUP_SECRET"])
	require.False(t, groupOnly["GROUP_TOKEN"])
	require.True(t, groupOnly["GROUP_SECRET"])
}

func TestHookNeedsCountWhatTheConfiguredFilesProvide(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	writeHostFile(t, paths.UserConfigDir(), "env", "FROM_ENV_FILE=x\n")
	writeHostFile(t, paths.UserSlugConfigDir("widget-abc"), "env.secret.yaml",
		"FROM_SECRET:\n  value: x\n  host: example.com\n")
	run := seedRun{paths: paths, slug: "widget-abc", hookScripts: newHookScripts(t.TempDir(), t.TempDir(), nil)}
	hook := transfer.Hook{Command: "echo $FROM_ENV_FILE $FROM_SECRET $MISSING"}
	provided := transfer.Hook{Command: "echo $FROM_ENV_FILE"}
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(`{}`), 100)
	require.NoError(t, err)

	needs, groupOnly, err := run.hookNeeds(document, []transfer.Hook{hook, provided})
	require.NoError(t, err)

	require.Equal(t, map[transfer.Hook]hookcheck.Needs{hook: {Variables: []string{"MISSING"}}}, needs)
	require.Empty(t, groupOnly)
}

// An unparseable secret file is refused rather than reported as providing
// nothing: a dropped load would make hookNeeds names variables the files
// supply as missing and lose the group attribution.
func TestHookNeedsReportsAnUnparseableSecretFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	writeHostFile(t, paths.UserConfigDir(), "env", "FROM_ENV_FILE=x\n")
	writeHostFile(t, paths.UserSlugConfigDir("widget-abc"), "env.secret.yaml", "FROM_SECRET: [unclosed\n")
	run := seedRun{paths: paths, slug: "widget-abc", hookScripts: newHookScripts(t.TempDir(), t.TempDir(), nil)}
	hook := transfer.Hook{Command: "echo $FROM_ENV_FILE $FROM_SECRET"}
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(`{}`), 100)
	require.NoError(t, err)

	needs, groupOnly, err := run.hookNeeds(document, []transfer.Hook{hook})

	require.Error(t, err)
	require.Contains(t, err.Error(), "env.secret.yaml")
	require.Empty(t, needs)
	require.Empty(t, groupOnly)
}
