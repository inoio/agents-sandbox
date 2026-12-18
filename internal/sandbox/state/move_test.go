package state

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// writeFile builds a state tree entry, creating the parent directories, so a
// test can lay out a project state directory without repeating MkdirAll.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create parent dir for %s: %v", path, err)
	}
	testutil.WritePath(t, path, content)
}

// TestSlugDirIsStateRootChild pins that SlugDir is the agent-agnostic parent of
// KeyDir, so the two cannot drift apart.
func TestSlugDirIsStateRootChild(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	projectDir := filepath.Join(stateRoot(), "widget-abc")
	require.Equal(t, projectDir, SlugDir("widget-abc"))
	require.Equal(t, projectDir, filepath.Dir(KeyDir(Key{Slug: "widget-abc", Agent: "opencode"})))
}

// requireNonRoot skips a permission-based branch test when running as root,
// where a 0500 directory does not deny access.
func requireNonRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("permission-based test is not meaningful as root")
	}
}

// TestStatefulAgentNames covers the agent enumeration prune uses: only
// directories holding a state file are agents; a project-level subdirectory
// without one (a claim) is not, and a missing slug is empty rather than an
// error.
func TestStatefulAgentNames(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	writeFile(t, filepath.Join(SlugDir("widget-abc"), "opencode", "state.yaml"), "home_volume: v1\n")
	writeFile(t, filepath.Join(SlugDir("widget-abc"), "pi", "state.yaml"), "home_volume: v2\n")
	writeFile(t, filepath.Join(SlugDir("widget-abc"), "claims", "notify.claim"), "x")
	writeFile(t, filepath.Join(SlugDir("widget-abc"), "stray-file"), "x")
	// A non-directory entry sorting before the agents: the walk must skip it and
	// keep scanning, not abandon the enumeration.
	writeFile(t, filepath.Join(SlugDir("widget-abc"), "aaa-stray"), "x")
	// A symlink to an agent directory is not itself an agent: only real
	// directories stat-installed as agents are enumerated.
	if err := os.Symlink(
		filepath.Join(SlugDir("widget-abc"), "opencode"),
		filepath.Join(SlugDir("widget-abc"), "zlink"),
	); err != nil {
		t.Fatalf("create symlink: %v", err)
	}

	names, err := StatefulAgentNames("widget-abc")
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"opencode", "pi"}, names)

	missing, err := StatefulAgentNames("absent-slug")
	require.NoError(t, err)
	require.Empty(t, missing)
}

// TestStatefulAgentNamesErrorsOnUnreadableSlug covers the fail-closed read: a
// slug path that is not a readable directory is an error, not "no agents".
func TestStatefulAgentNamesErrorsOnUnreadableSlug(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	writeFile(t, SlugDir("widget-abc"), "not a directory")

	_, err := StatefulAgentNames("widget-abc")
	require.Error(t, err)
	require.Contains(t, err.Error(), "read state dir")
	var pathErr *fs.PathError
	require.ErrorAs(t, err, &pathErr)
}
