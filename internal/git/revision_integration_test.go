//go:build integration

package git

import (
	"path/filepath"
	"testing"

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
	if err := ResolveCommit(worktree, "@{1}"); err != nil {
		t.Errorf("ResolveCommit(%q, @{1}) = %v, want the prior worktree HEAD", worktree, err)
	}

	testutil.RunGit(t, worktree, "checkout", "-b", "next")
	if err := ResolveCommit(worktree, "@{-1}"); err != nil {
		t.Errorf("ResolveCommit(%q, @{-1}) = %v, want the previous branch", worktree, err)
	}
}
