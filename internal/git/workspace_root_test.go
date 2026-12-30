package git

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBindRoot(t *testing.T) {
	t.Run("repo root and subdirectory bind the checkout root", func(t *testing.T) {
		root := newRepo(t, "")
		sub := filepath.Join(root, "internal", "pkg")
		require.NoError(t, os.MkdirAll(sub, 0o755))

		for _, cwd := range []string{root, sub} {
			got, ok := BindRoot(cwd)
			require.True(t, ok, "BindRoot(%q) reported failure", cwd)
			require.Equal(t, root, got)
		}
	})

	t.Run("non-repo directory binds its canonical path", func(t *testing.T) {
		dir := mustResolvePath(t, t.TempDir())
		link := filepath.Join(mustResolvePath(t, t.TempDir()), "link")
		require.NoError(t, os.Symlink(dir, link))

		got, ok := BindRoot(link)
		require.True(t, ok)
		require.Equal(t, dir, got)
	})

	t.Run("linked worktree inside checkout binds the checkout root", func(t *testing.T) {
		root := mustResolvePath(t, t.TempDir())
		writeLinkedWorktree(t, root, "main")

		got, ok := BindRoot(filepath.Join(root, "main"))
		require.True(t, ok)
		require.Equal(t, root, got)
	})

	t.Run("outside worktree binds its own root", func(t *testing.T) {
		checkout := mustResolvePath(t, t.TempDir())
		worktree := filepath.Join(mustResolvePath(t, t.TempDir()), "wt")
		writeOutsideWorktree(t, checkout, worktree)

		got, ok := BindRoot(worktree)
		require.True(t, ok)
		require.Equal(t, worktree, got)
	})

	t.Run("unresolvable directory fails", func(t *testing.T) {
		got, ok := BindRoot(filepath.Join(t.TempDir(), "missing"))
		require.False(t, ok)
		require.Empty(t, got)
	})
}

func writeLinkedWorktree(t *testing.T, root, name string) {
	t.Helper()
	gitDir := filepath.Join(root, ".git")
	require.NoError(t, os.MkdirAll(filepath.Join(gitDir, "worktrees", name), 0o755))
	writeGitdirFile(t, filepath.Join(root, name), filepath.Join(gitDir, "worktrees", name))
	require.NoError(t, os.WriteFile(filepath.Join(gitDir, "worktrees", name, "commondir"), []byte("../..\n"), 0o644))
}

func writeOutsideWorktree(t *testing.T, checkout, worktree string) {
	t.Helper()
	gitDir := filepath.Join(checkout, ".git")
	require.NoError(t, os.MkdirAll(filepath.Join(gitDir, "worktrees", "wt"), 0o755))
	writeGitdirFile(t, worktree, filepath.Join(gitDir, "worktrees", "wt"))
	require.NoError(t, os.WriteFile(filepath.Join(gitDir, "worktrees", "wt", "commondir"), []byte("../..\n"), 0o644))
}
