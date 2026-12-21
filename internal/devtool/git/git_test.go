package git

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func TestIsRepository(t *testing.T) {
	if IsRepository(t.TempDir()) {
		t.Fatal("plain directory reported as repository")
	}
}

func TestHeadExists(t *testing.T) {
	if HeadExists(t.TempDir()) {
		t.Fatal("plain directory reported a HEAD")
	}
	if !HeadExists(newRepoWithCommit(t)) {
		t.Fatal("committed repository reported no HEAD")
	}
}

func TestMergeBase(t *testing.T) {
	repo := newRepoWithCommit(t)
	base, err := MergeBase(repo, "HEAD")
	if err != nil {
		t.Fatalf("MergeBase: %v", err)
	}
	if base == "" {
		t.Fatal("MergeBase returned an empty hash")
	}
	if _, err := MergeBase(repo, "no-such-ref"); err == nil {
		t.Fatal("expected MergeBase to fail for an unknown ref")
	}
}

func TestTopLevel(t *testing.T) {
	repo := newRepoWithCommit(t)
	top, err := TopLevel(repo)
	if err != nil {
		t.Fatalf("TopLevel: %v", err)
	}
	resolved, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatalf("resolve repo path: %v", err)
	}
	if top != resolved {
		t.Fatalf("TopLevel = %q, want %q", top, resolved)
	}
}

func TestStderr(t *testing.T) {
	repo := newRepoWithCommit(t)
	_, err := Run(repo, "rev-parse", "--verify", "no-such-ref")
	if err == nil {
		t.Fatal("expected Run to fail for an unknown ref")
	}
	if Stderr(err) == "" {
		t.Fatal("Stderr returned empty for a failed git invocation")
	}
	if got := Stderr(errors.New("plain error")); got != "" {
		t.Fatalf("Stderr(plain error) = %q, want empty", got)
	}
}

func TestRun(t *testing.T) {
	repo := newRepoWithCommit(t)
	gitDir, err := Run(repo, "rev-parse", "--git-dir")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if gitDir != ".git" {
		t.Fatalf("gitDir = %q, want .git", gitDir)
	}
	if _, err := Run(repo, "rev-parse", "--verify", "no-such-ref"); err == nil {
		t.Fatal("expected Run to fail for an unknown ref")
	}
}

func TestExitStatus(t *testing.T) {
	if got := ExitStatus(errors.New("plain error")); got != 1 {
		t.Fatalf("ExitStatus(plain error) = %d, want 1", got)
	}
	repo := newRepoWithCommit(t)
	_, err := Run(repo, "rev-parse", "--verify", "no-such-ref")
	if err == nil {
		t.Fatal("expected Run to fail for an unknown ref")
	}
	if got := ExitStatus(err); got != 128 {
		t.Fatalf("ExitStatus(git failure) = %d, want 128", got)
	}
}

func newRepoWithCommit(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	repo, err := gogit.PlainInit(dir, false)
	if err != nil {
		t.Fatalf("init repo: %v", err)
	}
	worktree, err := repo.Worktree()
	if err != nil {
		t.Fatalf("worktree: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "base.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatalf("write base: %v", err)
	}
	if _, err := worktree.Add("base.txt"); err != nil {
		t.Fatalf("add base: %v", err)
	}
	if _, err := worktree.Commit("base", &gogit.CommitOptions{
		Author: &object.Signature{Name: "Test", Email: "test@example.com"},
	}); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return dir
}
