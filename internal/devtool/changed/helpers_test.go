package changed

import (
	"os"
	"path/filepath"
	"testing"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func newChangedRepo(t *testing.T) string {
	t.Helper()
	repo := initRepo(t)
	write(t, repo, "internal/foo/foo.go", "package foo\n")
	write(t, repo, "docs/guide.md", "# d\n")
	write(t, repo, "README.md", "# t\n")
	commitAll(t, repo, "base")
	return repo
}

func newDivergedChangedRepo(t *testing.T) string {
	t.Helper()
	repo := newChangedRepo(t)
	r := openRepo(t, repo)
	head, err := r.Head()
	if err != nil {
		t.Fatalf("head: %v", err)
	}
	base := head.Hash()
	if err := r.Storer.SetReference(
		plumbing.NewHashReference(plumbing.NewBranchReferenceName("feature"), base),
	); err != nil {
		t.Fatalf("branch feature: %v", err)
	}
	checkout(t, repo, "feature")
	write(t, repo, "internal/foo/foo.go", "package foo // feature\n")
	write(t, repo, "internal/extra.go", "package extra\n")
	commitAllNoStage(t, repo, "feature")
	checkout(t, repo, "main")
	write(t, repo, "README.md", "# t2\n")
	commitAllNoStage(t, repo, "main unreconciled")
	checkout(t, repo, "feature")
	return repo
}

func newUnbornRepo(t *testing.T) string {
	t.Helper()
	return initRepo(t)
}

func initRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	//nolint:modernize // the embedded InitOptions key is what exhaustruct needs
	options := git.PlainInitOptions{
		InitOptions: git.InitOptions{DefaultBranch: plumbing.Main},
	}
	if _, err := git.PlainInitWithOptions(dir, &options); err != nil {
		t.Fatalf("init repo: %v", err)
	}
	return dir
}

func openRepo(t *testing.T, dir string) *git.Repository {
	t.Helper()
	r, err := git.PlainOpen(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	return r
}

func write(t *testing.T, repo, name, content string) {
	t.Helper()
	path := filepath.Join(repo, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(name), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func remove(t *testing.T, repo, name string) {
	t.Helper()
	if err := os.Remove(filepath.Join(repo, name)); err != nil {
		t.Fatalf("remove %s: %v", name, err)
	}
}

func commitAll(t *testing.T, repo, message string) {
	t.Helper()
	r := openRepo(t, repo)
	wt, err := r.Worktree()
	if err != nil {
		t.Fatalf("worktree: %v", err)
	}
	if err := wt.AddWithOptions(&git.AddOptions{All: true}); err != nil {
		t.Fatalf("stage: %v", err)
	}
	if _, err := wt.Commit(message, commitOptions()); err != nil {
		t.Fatalf("commit %s: %v", message, err)
	}
}

func commitAllNoStage(t *testing.T, repo, message string) {
	t.Helper()
	commitAll(t, repo, message)
}

func checkout(t *testing.T, repo, branch string) {
	t.Helper()
	r := openRepo(t, repo)
	wt, err := r.Worktree()
	if err != nil {
		t.Fatalf("worktree: %v", err)
	}
	if err := wt.Checkout(&git.CheckoutOptions{Branch: plumbing.NewBranchReferenceName(branch)}); err != nil {
		t.Fatalf("checkout %s: %v", branch, err)
	}
}

func commitOptions() *git.CommitOptions {
	return &git.CommitOptions{
		Author: &object.Signature{Name: "Test", Email: "test@example.com"},
	}
}

func corruptIndex(t *testing.T, repo string) {
	t.Helper()
	write(t, repo, ".git/index", "garbage")
}

func newChangedPackagesRepo(t *testing.T) string {
	t.Helper()
	repo := newChangedRepo(t)
	write(t, repo, "go.mod", "module example.com/x\n\ngo 1.27\n")
	write(t, repo, "internal/foo/extra.go", "package foo\n")
	write(t, repo, "internal/solo/solo.go", "package solo\n")
	write(t, repo, "nested/module/go.mod", "module example.com/nested\n")
	write(t, repo, "nested/module/main.go", "package main\n")
	write(t, repo, "nested/top.go", "package nested\n")
	commitAll(t, repo, "packages base")
	return repo
}
