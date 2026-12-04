//go:build integration

package git

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

// TestResolveCommitInALinkedWorktree pins that a worktree whose .git is a file
// pointing into the shared git dir resolves refs the same way the plain
// repository does, which is the layout the launcher's /workspace bind uses.
func TestResolveCommitInALinkedWorktree(t *testing.T) {
	root := testutil.InitRepo(t)
	worktree := filepath.Join(t.TempDir(), "feature")
	testutil.RunGit(t, root, "worktree", "add", "-b", "feature", worktree)

	if err := ResolveCommit(worktree, "main"); err != nil {
		t.Errorf("ResolveCommit(%q, main) = %v, want it to resolve", worktree, err)
	}
}

// TestResolveCommitReadsTheLinkedWorktreeReflog pins that the reflog selectors
// use the worktree's own logs/HEAD, which lives in the per-worktree git dir
// rather than the shared common dir.
func TestResolveCommitReadsTheLinkedWorktreeReflog(t *testing.T) {
	root := testutil.InitRepo(t)
	worktree := filepath.Join(t.TempDir(), "feature")
	testutil.RunGit(t, root, "worktree", "add", "-b", "feature", worktree)

	testutil.WriteFile(t, worktree, "second.txt", "second")
	testutil.RunGit(t, worktree, "add", "second.txt")
	testutil.RunGit(t, worktree, "commit", "-m", "second")
	require.Equal(t,
		plumbing.NewHash(strings.TrimSpace(testutil.RunGit(t, worktree, "rev-parse", "@{1}"))),
		resolvedHash(t, worktree, "@{1}"),
	)

	testutil.RunGit(t, worktree, "checkout", "-b", "next")
	require.Equal(t,
		plumbing.NewHash(strings.TrimSpace(testutil.RunGit(t, worktree, "rev-parse", "@{-1}"))),
		resolvedHash(t, worktree, "@{-1}"),
	)
}
