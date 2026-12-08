//go:build integration

package journeys

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

// TestStepAddHostWorktreeMatchesGitsLayout pins the step's hand-written layout
// to the one host git writes for the same add, and has host git resolve and
// list the step's worktree, so the two cannot drift apart.
func TestStepAddHostWorktreeMatchesGitsLayout(t *testing.T) {
	byGit := hostWorktreeContext(t).ProjectDir()
	gitHead := readCheckoutHead(t, byGit)
	testutil.RunGit(t, byGit, "worktree", "add", "--no-checkout", "--relative-paths", "--detach",
		filepath.Join(hostWorktreesDir, "wt"))

	c := hostWorktreeContext(t)
	byStep := c.ProjectDir()
	stepHead := readCheckoutHead(t, byStep)
	if err := addHostWorktree(c, byStep, "wt"); err != nil {
		t.Fatal(err)
	}

	registration := filepath.Join(".git", "worktrees", "wt")
	for _, file := range []string{
		filepath.Join(hostWorktreesDir, "wt", ".git"),
		filepath.Join(registration, "commondir"),
		filepath.Join(registration, "gitdir"),
	} {
		if step, git := readProjectText(t, byStep, file), readProjectText(t, byGit, file); step != git {
			t.Errorf("%s = %q, git writes %q", file, step, git)
		}
	}
	for project, head := range map[string]string{byGit: gitHead, byStep: stepHead} {
		if got := readProjectText(t, project, filepath.Join(registration, "HEAD")); got != head+"\n" {
			t.Errorf("%s: worktree HEAD = %q, want the checkout's %s", project, got, head)
		}
	}
	for _, key := range []string{"core.repositoryformatversion", "extensions.relativeWorktrees"} {
		if step, git := testutil.RunGit(
			t,
			byStep,
			"config",
			key,
		), testutil.RunGit(
			t,
			byGit,
			"config",
			key,
		); step != git {
			t.Errorf("%s = %q, git sets %q", key, step, git)
		}
	}

	worktree := filepath.Join(byStep, hostWorktreesDir, "wt")
	if top := strings.TrimSpace(testutil.RunGit(t, worktree, "rev-parse", "--show-toplevel")); top != worktree {
		t.Errorf("git resolves the step's worktree to %s, want %s", top, worktree)
	}
	if listed := testutil.RunGit(t, byStep, "worktree", "list"); !strings.Contains(listed, worktree) {
		t.Errorf("git worktree list = %q, want the step's worktree", listed)
	}
	if _, err := os.Stat(filepath.Join(worktree, worktreeSeedFile)); !os.IsNotExist(err) {
		t.Errorf("the step checked files out (%v)", err)
	}
}
