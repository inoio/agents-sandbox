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
