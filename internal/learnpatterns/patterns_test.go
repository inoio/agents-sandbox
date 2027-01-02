package learnpatterns_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/learnpatterns"
)

const slug = "github.com-inoio-example"

// scopedPaths resolves the three config scopes under one temp root.
type scopedPaths struct {
	configpaths.ConfigPaths

	root string
}

func (p scopedPaths) UserConfigDir() string             { return filepath.Join(p.root, "user") }
func (p scopedPaths) UserSlugConfigDir(s string) string { return filepath.Join(p.root, "user", s) }
func (p scopedPaths) ProjectConfigDir() string          { return filepath.Join(p.root, "project") }
func (p scopedPaths) ProjectConfigDirAbs() string       { return p.ProjectConfigDir() }
func (p scopedPaths) UserHomeDir() (string, error)      { return p.root, nil }
func (p scopedPaths) WorkspaceRoot() string             { return filepath.Join(p.root, "project") }

func newPaths(t *testing.T) scopedPaths {
	t.Helper()
	paths := scopedPaths{ConfigPaths: nil, root: t.TempDir()}
	for _, dir := range []string{paths.UserConfigDir(), paths.UserSlugConfigDir(slug), paths.ProjectConfigDir()} {
		require.NoError(t, os.MkdirAll(dir, 0o700))
	}
	return paths
}

func writeConfig(t *testing.T, dir, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(content), 0o600))
}

func patternStrings(set learnpatterns.Set) []string {
	strings := make([]string, 0, len(set.Patterns))
	for _, pattern := range set.Patterns {
		strings = append(strings, pattern.String())
	}
	return strings
}

func TestLoadReadsGenericAndPerSlugUserScopes(t *testing.T) {
	t.Parallel()
	paths := newPaths(t)
	writeConfig(t, paths.UserConfigDir(), "learn:\n  safe-key-patterns:\n    opencode2: [mcp.srv]\n    pi: [theme]\n")
	writeConfig(t, paths.UserSlugConfigDir(slug), "learn:\n  safe-key-patterns:\n    opencode2: [agent.**]\n")

	set := learnpatterns.Load(paths, slug, "opencode2")

	require.Equal(t, []string{"mcp.srv", "agent.**"}, patternStrings(set))
	require.Empty(t, set.Diagnostics)
}

func TestLoadWithoutAnyConfigIsEmpty(t *testing.T) {
	t.Parallel()

	set := learnpatterns.Load(newPaths(t), slug, "opencode2")

	require.Empty(t, set.Patterns)
	require.Empty(t, set.Diagnostics)
}

func TestLoadRejectsAnInvalidPattern(t *testing.T) {
	t.Parallel()
	paths := newPaths(t)
	writeConfig(t, paths.UserSlugConfigDir(slug), "learn:\n  safe-key-patterns:\n    opencode2: ['**', theme]\n")

	set := learnpatterns.Load(paths, slug, "opencode2")

	require.Equal(t, []string{"theme"}, patternStrings(set))
	require.Len(t, set.Diagnostics, 1)
	require.Equal(t, "repository user", set.Diagnostics[0].Scope)
	require.Equal(t, "**", set.Diagnostics[0].Entry)
	require.Equal(t, "learn.safe-key-patterns.opencode2", set.Diagnostics[0].Key)
	require.NotEmpty(t, set.Diagnostics[0].Reason)
}

func TestLoadIgnoresAProjectEntryAndDiagnoses(t *testing.T) {
	t.Parallel()
	paths := newPaths(t)
	writeConfig(t, paths.ProjectConfigDir(), "learn:\n  safe-key-patterns:\n    opencode2: [mcp.srv]\n")
	_, _, found, err := configdecode.FindFile(paths.ProjectConfigDir())
	require.NoError(t, err)
	require.True(t, found)

	set := learnpatterns.Load(paths, slug, "opencode2")

	require.Empty(t, set.Patterns)
	require.Equal(t, []learnpatterns.Diagnostic{{
		Scope: "project", Key: "learn.safe-key-patterns.opencode2", Entry: "",
		Reason: "ignored: only a user config can authorize paths",
	}}, set.Diagnostics)
}

func TestLoadDiagnosesAnUnreadableConfig(t *testing.T) {
	t.Parallel()
	paths := newPaths(t)
	writeConfig(t, paths.UserConfigDir(), "learn: [unclosed\n")
	writeConfig(t, paths.UserSlugConfigDir(slug), "learn:\n  safe-key-patterns:\n    opencode2: [theme]\n")

	set := learnpatterns.Load(paths, slug, "opencode2")

	require.Equal(t, []string{"theme"}, patternStrings(set), "a later scope still loads")
	require.Equal(t, []learnpatterns.Diagnostic{{
		Scope: "user", Key: "learn.safe-key-patterns.opencode2", Entry: "", Reason: "the config file could not be read",
	}}, set.Diagnostics)
}

func TestAppendWritesThePerSlugUserScope(t *testing.T) {
	t.Parallel()
	paths := newPaths(t)
	writeConfig(t, paths.UserSlugConfigDir(slug), "learn:\n  safe-key-patterns:\n    opencode2: [theme]\n")

	require.NoError(t, learnpatterns.Append(paths, slug, "opencode2", []string{"mcp.srv", "theme"}))
	require.NoError(t, learnpatterns.Append(paths, slug, "opencode2", []string{"mcp.srv"}))

	require.Equal(t, []string{"theme", "mcp.srv"}, patternStrings(learnpatterns.Load(paths, slug, "opencode2")))
	_, err := os.Stat(filepath.Join(paths.UserConfigDir(), "config.yaml"))
	require.ErrorIs(t, err, os.ErrNotExist, "the generic user scope is untouched")
}

func TestAppendCreatesThePerSlugConfig(t *testing.T) {
	t.Parallel()
	paths := newPaths(t)

	require.NoError(t, learnpatterns.Append(paths, slug, "opencode2", []string{"agent.**"}))

	require.Equal(t, []string{"agent.**"}, patternStrings(learnpatterns.Load(paths, slug, "opencode2")))
}

func TestAppendRejectsAnUncompilablePattern(t *testing.T) {
	t.Parallel()
	paths := newPaths(t)

	err := learnpatterns.Append(paths, slug, "opencode2", []string{"theme", "**"})

	require.ErrorContains(t, err, "learn.safe-key-patterns.opencode2")
	require.NotContains(t, err.Error(), "**")
	_, statErr := os.Stat(filepath.Join(paths.UserSlugConfigDir(slug), "config.yaml"))
	require.ErrorIs(t, statErr, os.ErrNotExist)
}

func TestAppendNeedsASlug(t *testing.T) {
	t.Parallel()

	require.Error(t, learnpatterns.Append(newPaths(t), "", "opencode2", []string{"theme"}))
}

func TestAppendLeavesAConfigUntouchedWhenNothingIsNew(t *testing.T) {
	t.Parallel()
	paths := newPaths(t)
	const content = "# kept as written\nlearn:\n  safe-key-patterns:\n    opencode2: [theme]\n"
	writeConfig(t, paths.UserSlugConfigDir(slug), content)

	require.NoError(t, learnpatterns.Append(paths, slug, "opencode2", []string{"theme"}))

	data, err := os.ReadFile(filepath.Join(paths.UserSlugConfigDir(slug), "config.yaml"))
	require.NoError(t, err)
	require.Equal(t, content, string(data))
}

func TestAppendRefusesAnUnreadablePerSlugConfig(t *testing.T) {
	t.Parallel()
	paths := newPaths(t)
	writeConfig(t, paths.UserSlugConfigDir(slug), "learn: [unclosed\n")

	require.Error(t, learnpatterns.Append(paths, slug, "opencode2", []string{"theme"}))
}

func TestLoadDiagnosesAnUnreadableProjectConfigByItsScope(t *testing.T) {
	t.Parallel()
	paths := newPaths(t)
	writeConfig(t, paths.ProjectConfigDir(), "learn: [unclosed\n")

	set := learnpatterns.Load(paths, slug, "opencode2")

	require.Empty(t, set.Patterns)
	require.Equal(t, []learnpatterns.Diagnostic{{
		Scope: "project", Key: "learn.safe-key-patterns.opencode2", Entry: "",
		Reason: "the config file could not be read",
	}}, set.Diagnostics)
}

func TestLoadDiagnosesAMalformedShape(t *testing.T) {
	t.Parallel()
	for content, want := range map[string]learnpatterns.Diagnostic{
		"learn: enabled\n": {Scope: "user", Key: "learn", Reason: "is not a mapping"},
		"learn:\n  safe-key-patterns: mcp.srv.command\n": {
			Scope: "user", Key: "learn.safe-key-patterns", Reason: "is not a mapping",
		},
		"learn:\n  safe-key-patterns:\n    opencode2: mcp.srv.command\n": {
			Scope: "user", Key: "learn.safe-key-patterns.opencode2", Reason: "is not a list of strings",
		},
		"learn:\n  safe-key-patterns:\n    opencode2: [theme, {mcp: srv}]\n": {
			Scope: "user", Key: "learn.safe-key-patterns.opencode2", Reason: "is not a list of strings",
		},
	} {
		paths := newPaths(t)
		writeConfig(t, paths.UserConfigDir(), content)
		writeConfig(t, paths.UserSlugConfigDir(slug), "learn:\n  safe-key-patterns:\n    opencode2: [share]\n")

		set := learnpatterns.Load(paths, slug, "opencode2")

		require.Equal(t, []string{"share"}, patternStrings(set), "a later scope still loads: %q", content)
		require.Equal(t, []learnpatterns.Diagnostic{want}, set.Diagnostics, content)
	}
}

func TestLoadIsSilentForAConfigWithoutATierEntry(t *testing.T) {
	t.Parallel()
	for _, content := range []string{
		"network:\n  profile: none\n",
		"learn:\n  enabled: true\n",
		"learn:\n  safe-key-patterns:\n    other: [theme]\n",
		"learn:\n  safe-key-patterns:\n    opencode2:\n",
		"learn:\n  safe-key-patterns:\n",
		"learn:\n",
	} {
		paths := newPaths(t)
		writeConfig(t, paths.UserConfigDir(), content)

		set := learnpatterns.Load(paths, slug, "opencode2")

		require.Empty(t, set.Patterns, content)
		require.Empty(t, set.Diagnostics, content)
	}
}

func TestLoadIgnoresAnotherHarnessesMalformedEntry(t *testing.T) {
	t.Parallel()
	paths := newPaths(t)
	writeConfig(t, paths.UserConfigDir(), "learn:\n  safe-key-patterns:\n    other: theme\n    opencode2: [share]\n")

	set := learnpatterns.Load(paths, slug, "opencode2")

	require.Equal(t, []string{"share"}, patternStrings(set))
	require.Empty(t, set.Diagnostics)
}

func TestAppendFillsAnEmptyHarnessEntry(t *testing.T) {
	t.Parallel()
	paths := newPaths(t)
	writeConfig(t, paths.UserSlugConfigDir(slug), "learn:\n  safe-key-patterns:\n    opencode2:\n")

	require.NoError(t, learnpatterns.Append(paths, slug, "opencode2", []string{"theme"}))

	set := learnpatterns.Load(paths, slug, "opencode2")
	require.Equal(t, []string{"theme"}, patternStrings(set))
	require.Empty(t, set.Diagnostics)
}

func TestAppendRefusesAMalformedShapeAndLeavesTheFile(t *testing.T) {
	t.Parallel()
	paths := newPaths(t)
	const original = "learn: enabled\n"
	writeConfig(t, paths.UserSlugConfigDir(slug), original)

	err := learnpatterns.Append(paths, slug, "opencode2", []string{"theme"})

	require.EqualError(t, err, "learn is not a mapping")
	data, readErr := os.ReadFile(filepath.Join(paths.UserSlugConfigDir(slug), "config.yaml"))
	require.NoError(t, readErr)
	require.Equal(t, original, string(data))
}

func TestAppendRefusesANonYAMLUserConfig(t *testing.T) {
	t.Parallel()
	paths := newPaths(t)
	dir := paths.UserSlugConfigDir(slug)
	const original = `{"learn": {"safe-key-patterns": {"opencode2": ["mcp.srv"]}}}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.jsonc"), []byte(original), 0o600))

	require.Error(t, learnpatterns.Append(paths, slug, "opencode2", []string{"theme"}))

	data, readErr := os.ReadFile(filepath.Join(dir, "config.jsonc"))
	require.NoError(t, readErr)
	require.JSONEq(t, original, string(data))
	require.NoFileExists(t, filepath.Join(dir, "config.yaml"))
}

// TestAppendRefusesGroupConfigAlias pins that the seed's pattern write refuses
// a per-slug config that links to a shared group config file, leaving the group
// file byte-identical.
func TestAppendRefusesGroupConfigAlias(t *testing.T) {
	t.Parallel()
	base := newPaths(t)
	groupDir := filepath.Join(base.root, "group", ".agents-sandbox")
	require.NoError(t, os.MkdirAll(groupDir, 0o700))
	const groupConfig = "learn:\n  safe-key-patterns:\n    opencode2: [theme]\n"
	require.NoError(t, os.WriteFile(filepath.Join(groupDir, "config.yaml"), []byte(groupConfig), 0o600))
	require.NoError(t, os.Symlink(
		filepath.Join(groupDir, "config.yaml"),
		filepath.Join(base.UserSlugConfigDir(slug), "config.yaml"),
	))
	workspace := filepath.Join(base.root, "group", "project")
	require.NoError(t, os.MkdirAll(workspace, 0o700))
	paths := nestedScopedPaths{scopedPaths: base, workspace: workspace}

	err := learnpatterns.Append(paths, slug, "opencode2", []string{"mcp.srv"})
	require.ErrorContains(t, err, "group config")
	got, readErr := os.ReadFile(filepath.Join(groupDir, "config.yaml"))
	require.NoError(t, readErr)
	require.Equal(t, groupConfig, string(got))
}

// nestedScopedPaths anchors group discovery under root/group while sharing the
// same config dirs, so a group config scope is discovered beside the workspace.
type nestedScopedPaths struct {
	scopedPaths

	workspace string
}

func (p nestedScopedPaths) WorkspaceRoot() string { return p.workspace }
