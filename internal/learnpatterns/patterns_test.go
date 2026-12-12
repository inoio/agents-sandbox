package learnpatterns_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"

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

// TestLoadDiagnosesAUserScopeReadError pins that an unreadable user scope is
// reported rather than silently contributing no patterns. The reason stays
// value-free, so no document text reaches a diagnostic.
func TestLoadDiagnosesAUserScopeReadError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	writePatterns(t, paths.UserSlugConfigDir(testSlug), "mcp.*.command")
	if err := os.Mkdir(filepath.Join(paths.UserConfigDir(), "config.yaml"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	set := learnpatterns.Load(paths, testSlug, testAgent)

	require.Len(t, set.Patterns, 1)
	require.Len(t, set.Diagnostics, 1)
	require.Equal(t, "generic user", set.Diagnostics[0].Scope)
	require.Empty(t, set.Diagnostics[0].Entry)
	require.Equal(t, "config could not be read", set.Diagnostics[0].Reason)
}

// TestLoadDiagnosesAMalformedShape pins that a declaration present with the
// wrong shape is diagnosed by its key path instead of being read as absent, so
// a mistyped declaration cannot vanish silently.
func TestLoadDiagnosesAMalformedShape(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content string
		want    string
	}{
		{name: "learn is not a mapping", content: "learn: enabled\n", want: "learn"},
		{
			name:    "safe-key-patterns is not a mapping",
			content: "learn:\n  safe-key-patterns: mcp.*.command\n",
			want:    "learn.safe-key-patterns",
		},
		{
			name:    "agent entry is not a list",
			content: "learn:\n  safe-key-patterns:\n    opencode2: mcp.*.command\n",
			want:    "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			testutil.WriteFile(t, paths.UserConfigDir(), "config.yaml", tc.content)

			set := learnpatterns.Load(paths, testSlug, testAgent)

			require.Empty(t, set.Patterns)
			require.Len(t, set.Diagnostics, 1)
			diagnostic := set.Diagnostics[0]
			require.Equal(t, "generic user", diagnostic.Scope)
			require.NotContains(t, diagnostic.Reason, "mcp.*.command")
			if tc.want == "" {
				require.Empty(t, diagnostic.Entry)
				require.Contains(t, diagnostic.Reason, "not a list of strings")
				return
			}
			require.Equal(t, tc.want, diagnostic.Entry)
			require.Contains(t, diagnostic.Reason, "not a mapping")
		})
	}
}

// TestAppendUpdatesADifferentlyCasedDeclaration pins that Append writes through
// the same case folding Load reads with: a hand-spelled `Learn:` /
// `Safe-Key-Patterns:` / `OpenCode2:` declaration is updated in place, so no
// second case-differing key is added at any level.
func TestAppendUpdatesADifferentlyCasedDeclaration(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	dir := paths.UserSlugConfigDir(testSlug)
	const original = "Learn:\n  Safe-Key-Patterns:\n    OpenCode2:\n      - mcp.*.command\n"
	testutil.WriteFile(t, dir, "config.yaml", original)

	require.NoError(t, learnpatterns.Append(paths, testSlug, testAgent, []string{"agent.**.permission"}))

	data, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	require.NoError(t, err)
	learnings := strings.Count(strings.ToLower(string(data)), "learn:")
	require.Equal(t, 1, learnings)
	require.Equal(t, 1, strings.Count(strings.ToLower(string(data)), "opencode2:"))
	require.Contains(t, string(data), "Learn:")
	require.Contains(t, string(data), "Safe-Key-Patterns:")
	require.Contains(t, string(data), "OpenCode2:")
	parsed := parseMapping(t, data)
	learn := nestedMapping(t, parsed, "Learn")
	safe := nestedMapping(t, learn, "Safe-Key-Patterns")
	require.Equal(t, []any{"mcp.*.command", "agent.**.permission"}, safe["OpenCode2"])
}

// TestAppendRefusesAMalformedShape pins that Append refuses to write beneath a
// declaration whose shape is wrong, naming the key path rather than replacing a
// value the user meant as a declaration.
func TestAppendRefusesAMalformedShape(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	dir := paths.UserSlugConfigDir(testSlug)
	const original = "learn: enabled\n"
	testutil.WriteFile(t, dir, "config.yaml", original)

	err := learnpatterns.Append(paths, testSlug, testAgent, []string{"mcp.*.command"})

	require.Error(t, err)
	require.Contains(t, err.Error(), "learn in ")
	require.Contains(t, err.Error(), "is not a mapping")
	require.NotContains(t, err.Error(), "enabled")
	data, readErr := os.ReadFile(filepath.Join(dir, "config.yaml"))
	require.NoError(t, readErr)
	require.Equal(t, original, string(data))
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

// parseMapping decodes a YAML document into its top-level mapping.
func parseMapping(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var parsed map[string]any
	require.NoError(t, yaml.Unmarshal(data, &parsed))
	return parsed
}

// nestedMapping returns the mapping stored under key.
func nestedMapping(t *testing.T, parsed map[string]any, key string) map[string]any {
	t.Helper()
	nested, ok := parsed[key].(map[string]any)
	require.True(t, ok, "%s is %T, want a mapping", key, parsed[key])
	return nested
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
