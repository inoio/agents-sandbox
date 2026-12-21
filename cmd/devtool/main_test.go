package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	mocks "github.com/inoio/agents-sandbox/internal/testutil/mocks"
)

func TestMain(m *testing.M) {
	mocks.InitFailFastMocks(m)
}

func TestRunChangedFilesHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	status := run([]string{"changed-files", "--help"}, &stdout, &stderr, envMap())
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	if !strings.Contains(stdout.String(), "devtool changed-files") {
		t.Fatalf("stdout = %q, want usage text", stdout.String())
	}
}

func TestRunChangedFilesUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	status := run([]string{"changed-files"}, &stdout, &stderr, envMap())
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if stderr.String() != "changed-files: expected a mode: local or branch\n" {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestRunChangedFilesRejectsNonRepository(t *testing.T) {
	var stdout, stderr bytes.Buffer
	missing := t.TempDir()
	status := run([]string{"changed-files", "--repo", missing, "local"}, &stdout, &stderr, envMap())
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if !strings.Contains(stderr.String(), "changed-files: not a git repository: "+missing) {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestRunChangedFilesMissingBaseExits3(t *testing.T) {
	repo := newCLIRepo(t)
	var stdout, stderr bytes.Buffer
	status := run(
		[]string{"changed-files", "--repo", repo, "--base", "no-such-ref", "branch"},
		&stdout,
		&stderr,
		envMap(),
	)
	if status != 3 {
		t.Fatalf("status = %d, want 3; stderr: %s", status, stderr.String())
	}
	if !strings.Contains(stderr.String(), "changed-files: cannot resolve base ref: no-such-ref") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestRunChangedPackagesUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	status := run([]string{"changed-packages"}, &stdout, &stderr, envMap())
	if status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
	if stderr.String() != "changed-packages: expected a mode: local or branch\n" {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestRunChangedPackagesHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	status := run([]string{"changed-packages", "--help"}, &stdout, &stderr, envMap())
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	if !strings.Contains(stdout.String(), "devtool changed-packages") {
		t.Fatalf("stdout = %q, want usage text", stdout.String())
	}
}

func TestRunChangedTargetsHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	status := run([]string{"changed-targets", "--help"}, &stdout, &stderr, envMap())
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	if !strings.Contains(stdout.String(), "devtool changed-targets") {
		t.Fatalf("stdout = %q, want usage text", stdout.String())
	}
}

func TestRunReleaseBranchNoBranch(t *testing.T) {
	repo := newCLIRepo(t)
	var stdout, stderr bytes.Buffer
	status := run([]string{"release-branch", "--repo", repo}, &stdout, &stderr, envMap())
	if status != 1 {
		t.Fatalf("status = %d, want 1; stderr: %s", status, stderr.String())
	}
	if stdout.String() != "" {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
}

func TestRunReleaseBranchRemoteWinsTie(t *testing.T) {
	repo, hash := newCLIRepoWithHash(t)
	setCLIRef(t, repo, "refs/heads/release/0.1", hash)
	setCLIRef(t, repo, "refs/remotes/origin/release/0.1", hash)

	var stdout, stderr bytes.Buffer
	status := run([]string{"release-branch", "--repo", repo}, &stdout, &stderr, envMap())
	if status != 0 {
		t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
	}
	want := "0 1 refs/remotes/origin/release/0.1 release/0.1\n"
	if stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
}

func envMap() func(string) string {
	return func(string) string { return "" }
}

func newCLIRepo(t *testing.T) string {
	t.Helper()
	repo, _ := newCLIRepoWithHash(t)
	return repo
}

func newCLIRepoWithHash(t *testing.T) (string, plumbing.Hash) {
	t.Helper()
	dir := t.TempDir()
	//nolint:modernize // the embedded InitOptions key is what exhaustruct needs
	options := git.PlainInitOptions{
		InitOptions: git.InitOptions{DefaultBranch: plumbing.Main},
	}
	repo, err := git.PlainInitWithOptions(dir, &options)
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
	hash, err := worktree.Commit("base", &git.CommitOptions{
		Author: &object.Signature{Name: "Test", Email: "test@example.com"},
	})
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	return dir, hash
}

func setCLIRef(t *testing.T, repo string, ref string, hash plumbing.Hash) {
	t.Helper()
	r, err := git.PlainOpen(repo)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	if err := r.Storer.SetReference(plumbing.NewHashReference(plumbing.ReferenceName(ref), hash)); err != nil {
		t.Fatalf("set ref %s: %v", ref, err)
	}
}
