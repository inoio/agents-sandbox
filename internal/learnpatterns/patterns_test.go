package learnpatterns_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/learnpatterns"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

const (
	testSlug  = "owner-repo"
	testAgent = "opencode2"
)

func TestLoadReadsGenericAndPerSlugUserScopes(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	writePatterns(t, paths.UserConfigDir(), "mcp.*.command")
	writePatterns(t, paths.UserSlugConfigDir(testSlug), "agent.**.permission")

	set := learnpatterns.Load(paths, testSlug, testAgent)

	require.Empty(t, set.Diagnostics)
	require.Len(t, set.Patterns, 2)
	require.True(t, set.Patterns[0].Match([]string{"mcp", "server", "command"}))
	require.True(t, set.Patterns[1].Match([]string{"agent", "reviewer", "permission"}))
}

func TestLoadRejectsAnInvalidPattern(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	writePatterns(t, paths.UserConfigDir(), "**")

	set := learnpatterns.Load(paths, testSlug, testAgent)

	require.Empty(t, set.Patterns)
	require.Len(t, set.Diagnostics, 1)
	require.Equal(t, "generic user", set.Diagnostics[0].Scope)
	require.Equal(t, "**", set.Diagnostics[0].Entry)
	require.Contains(t, set.Diagnostics[0].Reason, "invalid pattern")
}

func TestLoadIgnoresAProjectEntryAndDiagnoses(t *testing.T) {
	t.Run("approved", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		writeApprovedProjectPatterns(t, paths, "**")

		set := learnpatterns.Load(paths, testSlug, testAgent)

		require.Empty(t, set.Patterns)
		require.Len(t, set.Diagnostics, 1)
		require.Equal(t, "project", set.Diagnostics[0].Scope)
	})

	t.Run("unapproved", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		writePatterns(t, paths.ProjectConfigDir(), "**")
		restore := projectguard.Install([]string{paths.ProjectConfigDir()}, nil)
		t.Cleanup(restore)

		set := learnpatterns.Load(paths, testSlug, testAgent)

		require.Empty(t, set.Patterns)
		require.Len(t, set.Diagnostics, 1)
		require.Equal(t, "project", set.Diagnostics[0].Scope)
	})
}

func TestAppendWritesThePerSlugUserScope(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()

	require.NoError(t, learnpatterns.Append(paths, testSlug, testAgent, []string{"mcp.*.command"}))
	require.Equal(t, []string{"mcp.*.command"}, readPerSlugPatterns(t, paths))

	require.NoError(t, learnpatterns.Append(
		paths, testSlug, testAgent, []string{"MCP.*.command", "agent.**.permission"},
	))
	require.Equal(t, []string{"mcp.*.command", "agent.**.permission"}, readPerSlugPatterns(t, paths))
}

func TestAppendRefusesANonYAMLUserConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	dir := paths.UserSlugConfigDir(testSlug)
	const original = `{"learn": {"safe-key-patterns": {"opencode2": ["mcp.*"]}}}`
	testutil.WriteFile(t, dir, "config.jsonc", original)

	err := learnpatterns.Append(paths, testSlug, testAgent, []string{"mcp.*.command"})

	require.Error(t, err)
	require.Contains(t, err.Error(), "config.jsonc")
	require.Contains(t, err.Error(), "JSON")
	require.Contains(t, err.Error(), "config.yaml")
	require.NotContains(t, err.Error(), "mcp.*.command")

	data, readErr := os.ReadFile(filepath.Join(dir, "config.jsonc"))
	require.NoError(t, readErr)
	require.JSONEq(t, original, string(data))
	_, statErr := os.Stat(filepath.Join(dir, "config.yaml"))
	require.ErrorIs(t, statErr, os.ErrNotExist)
}

func TestAppendRejectsAnUncompilablePattern(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()

	err := learnpatterns.Append(paths, testSlug, testAgent, []string{"**"})

	require.Error(t, err)
	require.Contains(t, err.Error(), "learn.safe-key-patterns.opencode2")
	require.NotContains(t, err.Error(), "**")
	_, statErr := os.Stat(filepath.Join(paths.UserSlugConfigDir(testSlug), "config.yaml"))
	require.ErrorIs(t, statErr, os.ErrNotExist)
}

// writePatterns writes one agent's pattern list to config.yaml in dir.
func writePatterns(t *testing.T, dir string, patterns ...string) {
	t.Helper()
	items := make([]any, len(patterns))
	for index, pattern := range patterns {
		items[index] = pattern
	}
	testutil.WriteYAML(t, dir, "config.yaml", map[string]any{
		"learn": map[string]any{
			"safe-key-patterns": map[string]any{testAgent: items},
		},
	})
}

// writeApprovedProjectPatterns writes the project config and approves exactly
// those bytes, since a project config read goes through projectguard.
func writeApprovedProjectPatterns(t *testing.T, paths configpaths.ConfigPaths, patterns ...string) {
	t.Helper()
	dir := paths.ProjectConfigDir()
	writePatterns(t, dir, patterns...)
	path := filepath.Join(dir, "config.yaml")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	restore := projectguard.Install([]string{dir}, map[string]projectguard.Approval{
		path: projectguard.ApprovalOf(data),
	})
	t.Cleanup(restore)
}

// readPerSlugPatterns decodes the per-slug config's list for the test agent.
func readPerSlugPatterns(t *testing.T, paths configpaths.ConfigPaths) []string {
	t.Helper()
	path := filepath.Join(paths.UserSlugConfigDir(testSlug), "config.yaml")
	values, err := configdecode.DecodeFile(path, "test config")
	require.NoError(t, err)
	learn, ok := values["learn"].(map[string]any)
	require.True(t, ok)
	safe, ok := learn["safe-key-patterns"].(map[string]any)
	require.True(t, ok)
	raw, ok := safe[testAgent].([]any)
	require.True(t, ok)
	patterns := make([]string, len(raw))
	for index, item := range raw {
		pattern, ok := item.(string)
		require.True(t, ok)
		patterns[index] = pattern
	}
	return patterns
}
