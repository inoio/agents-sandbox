//go:build integration

package git

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"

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

func TestIntegrationIsRepository(t *testing.T) {
	isolateGitEnvironment(t)
	if IsRepository(t.TempDir()) {
		t.Fatal("plain directory reported as repository")
	}
	if !IsRepository(newRepoWithCommit(t)) {
		t.Fatal("git repository reported as not a repository")
	}
}

func TestIntegrationHeadExists(t *testing.T) {
	isolateGitEnvironment(t)
	if HeadExists(t.TempDir()) {
		t.Fatal("plain directory reported a HEAD")
	}
	if !HeadExists(newRepoWithCommit(t)) {
		t.Fatal("committed repository reported no HEAD")
	}
	unborn := t.TempDir()
	if _, err := gogit.PlainInit(unborn, false); err != nil {
		t.Fatalf("init unborn repo: %v", err)
	}
	if HeadExists(unborn) {
		t.Fatal("unborn repository reported a HEAD")
	}
}

func TestIntegrationMergeBase(t *testing.T) {
	isolateGitEnvironment(t)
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

func TestIntegrationTopLevel(t *testing.T) {
	isolateGitEnvironment(t)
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

func TestIntegrationStderr(t *testing.T) {
	isolateGitEnvironment(t)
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

func TestIntegrationRun(t *testing.T) {
	isolateGitEnvironment(t)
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

func TestIntegrationExitStatus(t *testing.T) {
	isolateGitEnvironment(t)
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
