package release

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func TestLatestBranch(t *testing.T) {
	t.Run("no release branch", func(t *testing.T) {
		repo := newTestRepo(t)
		branch, ok, err := LatestBranch(repo)
		if err != nil {
			t.Fatalf("LatestBranch: %v", err)
		}
		if ok || branch != (Branch{}) {
			t.Fatalf("got %+v, %v; want none", branch, ok)
		}
	})

	t.Run("highest numeric version ignored non-version branches", func(t *testing.T) {
		repo, hash := newTestRepoWithCommit(t)
		setRef(t, repo, "refs/heads/release/0.2", hash)
		setRef(t, repo, "refs/heads/release/0.10", hash)
		setRef(t, repo, "refs/remotes/origin/release/0.9", hash)
		setRef(t, repo, "refs/heads/release/unversioned", hash)

		branch, ok, err := LatestBranch(repo)
		if err != nil {
			t.Fatalf("LatestBranch: %v", err)
		}
		if !ok {
			t.Fatal("LatestBranch returned no branch")
		}
		if branch.Major != "0" || branch.Minor != "10" || branch.Name != "release/0.10" ||
			branch.Ref != "refs/heads/release/0.10" {
			t.Fatalf("got %+v", branch)
		}
	})

	t.Run("remote ref wins a version tie", func(t *testing.T) {
		repo, hash := newTestRepoWithCommit(t)
		setRef(t, repo, "refs/heads/release/0.1", hash)
		setRef(t, repo, "refs/remotes/origin/release/0.1", hash)

		branch, ok, err := LatestBranch(repo)
		if err != nil {
			t.Fatalf("LatestBranch: %v", err)
		}
		if !ok {
			t.Fatal("LatestBranch returned no branch")
		}
		if branch.Ref != "refs/remotes/origin/release/0.1" || branch.Name != "release/0.1" {
			t.Fatalf("got %+v", branch)
		}
	})

	t.Run("remote-only branch is returned with its branch name", func(t *testing.T) {
		repo, hash := newTestRepoWithCommit(t)
		setRef(t, repo, "refs/remotes/origin/release/1.4", hash)

		branch, ok, err := LatestBranch(repo)
		if err != nil {
			t.Fatalf("LatestBranch: %v", err)
		}
		if !ok {
			t.Fatal("LatestBranch returned no branch")
		}
		if branch.Major != "1" || branch.Minor != "4" ||
			branch.Ref != "refs/remotes/origin/release/1.4" || branch.Name != "release/1.4" {
			t.Fatalf("got %+v", branch)
		}
	})

	t.Run("major versions sort numerically", func(t *testing.T) {
		repo, hash := newTestRepoWithCommit(t)
		setRef(t, repo, "refs/heads/release/0.9", hash)
		setRef(t, repo, "refs/heads/release/1.0", hash)

		branch, ok, err := LatestBranch(repo)
		if err != nil {
			t.Fatalf("LatestBranch: %v", err)
		}
		if !ok {
			t.Fatal("LatestBranch returned no branch")
		}
		if branch.Major != "1" || branch.Minor != "0" || branch.Name != "release/1.0" {
			t.Fatalf("got %+v", branch)
		}
	})

	t.Run("git failure is reported", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: missing\n"), 0o600); err != nil {
			t.Fatalf("write .git file: %v", err)
		}
		if _, _, err := LatestBranch(dir); err == nil {
			t.Fatal("expected LatestBranch to report the git failure")
		}
	})
}

func TestNumericPrefix(t *testing.T) {
	cases := []struct {
		value string
		want  float64
	}{
		{value: "12", want: 12},
		{value: "x", want: 0},
		{value: "", want: 0},
		{value: strings.Repeat("9", 400), want: 0},
	}
	for _, tc := range cases {
		if got := numericPrefix(tc.value); got != tc.want {
			t.Errorf("numericPrefix(%q) = %v, want %v", tc.value, got, tc.want)
		}
	}
}

func newTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if _, err := git.PlainInit(dir, false); err != nil {
		t.Fatalf("init repo: %v", err)
	}
	return dir
}

func newTestRepoWithCommit(t *testing.T) (string, plumbing.Hash) {
	t.Helper()
	dir := t.TempDir()
	repo, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatalf("init repo: %v", err)
	}
	worktree, err := repo.Worktree()
	if err != nil {
		t.Fatalf("worktree: %v", err)
	}
	if err := writeFile(dir, "base.txt", "base\n"); err != nil {
		t.Fatalf("write base: %v", err)
	}
	if _, err := worktree.Add("base.txt"); err != nil {
		t.Fatalf("add base: %v", err)
	}
	hash, err := worktree.Commit("base", &git.CommitOptions{
		Author: &object.Signature{Name: "Test", Email: "test@example.com"},
	})
	if err != nil {
		t.Fatalf("commit base: %v", err)
	}
	return dir, hash
}

func setRef(t *testing.T, repo string, ref string, hash plumbing.Hash) {
	t.Helper()
	r, err := git.PlainOpen(repo)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	if err := r.Storer.SetReference(plumbing.NewHashReference(plumbing.ReferenceName(ref), hash)); err != nil {
		t.Fatalf("set ref %s: %v", ref, err)
	}
}
