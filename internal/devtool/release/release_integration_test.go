//go:build integration

package release

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	devtoolgit "github.com/inoio/agents-sandbox/internal/devtool/git"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

func isolateGitEnvironment(t *testing.T) {
	t.Helper()
	original := os.Environ()
	isolated := testutil.GitIsolationEnvironment(original)
	originalValues := make(map[string]string, len(original))
	for _, entry := range original {
		name, value, _ := strings.Cut(entry, "=")
		originalValues[name] = value
	}
	isolatedValues := make(map[string]string, len(isolated))
	for _, entry := range isolated {
		name, value, _ := strings.Cut(entry, "=")
		isolatedValues[name] = value
	}
	for name, value := range originalValues {
		if _, kept := isolatedValues[name]; !kept {
			_ = os.Unsetenv(name)
			//nolint:usetesting // t.Setenv from a cleanup registers its own cleanup that undoes the restore
			t.Cleanup(func() { _ = os.Setenv(name, value) })
		}
	}
	for name, value := range isolatedValues {
		if previous, existed := originalValues[name]; !existed || previous != value {
			t.Setenv(name, value)
		}
	}
}

func TestIntegrationLatestBranch(t *testing.T) {
	isolateGitEnvironment(t)

	t.Run("no release branch", func(t *testing.T) {
		repo := newTestRepo(t)
		branch, ok, err := LatestBranch(context.Background(), devtoolgit.DefaultRunner(), repo)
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

		branch, ok, err := LatestBranch(context.Background(), devtoolgit.DefaultRunner(), repo)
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

		branch, ok, err := LatestBranch(context.Background(), devtoolgit.DefaultRunner(), repo)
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

		branch, ok, err := LatestBranch(context.Background(), devtoolgit.DefaultRunner(), repo)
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

		branch, ok, err := LatestBranch(context.Background(), devtoolgit.DefaultRunner(), repo)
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
		if _, _, err := LatestBranch(context.Background(), devtoolgit.DefaultRunner(), dir); err == nil {
			t.Fatal("expected LatestBranch to report the git failure")
		}
	})
}

func TestIntegrationLatestBranchNumericOrdering(t *testing.T) {
	isolateGitEnvironment(t)

	t.Run("overflow-sized numeric refs sort by magnitude", func(t *testing.T) {
		repo, hash := newTestRepoWithCommit(t)
		hugeMinor := strings.Repeat("9", 400)
		setRef(t, repo, "refs/heads/release/1.2", hash)
		setRef(t, repo, "refs/heads/release/1."+strings.Repeat("8", 200), hash)
		setRef(t, repo, "refs/heads/release/2.0", hash)
		packedRefs := hash.String() + " refs/heads/release/2." + hugeMinor + "\n"
		if err := os.WriteFile(filepath.Join(repo, ".git", "packed-refs"), []byte(packedRefs), 0o600); err != nil {
			t.Fatalf("write packed-refs: %v", err)
		}

		branch, ok, err := LatestBranch(context.Background(), devtoolgit.DefaultRunner(), repo)
		if err != nil {
			t.Fatalf("LatestBranch: %v", err)
		}
		if !ok {
			t.Fatal("LatestBranch returned no branch")
		}
		if branch.Name != "release/2."+hugeMinor {
			t.Fatalf("got %+v, want the overflow-sized minor branch", branch)
		}
	})

	t.Run("leading zeros compare numerically", func(t *testing.T) {
		repo, hash := newTestRepoWithCommit(t)
		setRef(t, repo, "refs/heads/release/0.010", hash)
		setRef(t, repo, "refs/heads/release/0.2", hash)

		branch, ok, err := LatestBranch(context.Background(), devtoolgit.DefaultRunner(), repo)
		if err != nil {
			t.Fatalf("LatestBranch: %v", err)
		}
		if !ok {
			t.Fatal("LatestBranch returned no branch")
		}
		if branch.Name != "release/0.010" {
			t.Fatalf("got %+v, want release/0.010", branch)
		}
	})

	t.Run("sort -n parity", func(t *testing.T) {
		repo, hash := newTestRepoWithCommit(t)
		setRef(t, repo, "refs/heads/release/1.-1", hash)
		setRef(t, repo, "refs/heads/release/1.-2", hash)
		setRef(t, repo, "refs/heads/release/1.2rc", hash)
		setRef(t, repo, "refs/heads/release/1.2.1", hash)

		branch, ok, err := LatestBranch(context.Background(), devtoolgit.DefaultRunner(), repo)
		if err != nil {
			t.Fatalf("LatestBranch: %v", err)
		}
		if !ok {
			t.Fatal("LatestBranch returned no branch")
		}
		if branch.Name != "release/1.2.1" {
			t.Fatalf("got %+v, want release/1.2.1", branch)
		}
	})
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
