//go:build integration

package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/inoio/agents-sandbox/internal/devtool/proc"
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
	ctx := context.Background()
	runner := DefaultRunner()
	if IsRepositoryContext(ctx, runner, t.TempDir()) {
		t.Fatal("plain directory reported as repository")
	}
	if !IsRepositoryContext(ctx, runner, newRepoWithCommit(t)) {
		t.Fatal("git repository reported as not a repository")
	}
}

func TestIntegrationHeadExists(t *testing.T) {
	isolateGitEnvironment(t)
	ctx := context.Background()
	runner := DefaultRunner()
	if HeadExistsContext(ctx, runner, t.TempDir()) {
		t.Fatal("plain directory reported a HEAD")
	}
	if !HeadExistsContext(ctx, runner, newRepoWithCommit(t)) {
		t.Fatal("committed repository reported no HEAD")
	}
	unborn := t.TempDir()
	if _, err := gogit.PlainInit(unborn, false); err != nil {
		t.Fatalf("init unborn repo: %v", err)
	}
	if HeadExistsContext(ctx, runner, unborn) {
		t.Fatal("unborn repository reported a HEAD")
	}
}

func TestIntegrationMergeBase(t *testing.T) {
	isolateGitEnvironment(t)
	ctx := context.Background()
	runner := DefaultRunner()
	repo := newRepoWithCommit(t)
	base, err := runner.Run(ctx, repo, "merge-base", "HEAD", "HEAD")
	if err != nil {
		t.Fatalf("merge-base: %v", err)
	}
	if base == "" {
		t.Fatal("merge-base returned an empty hash")
	}
	if _, err := runner.Run(ctx, repo, "merge-base", "no-such-ref", "HEAD"); err == nil {
		t.Fatal("expected merge-base to fail for an unknown ref")
	}
}

func TestIntegrationStderr(t *testing.T) {
	isolateGitEnvironment(t)
	ctx := context.Background()
	repo := newRepoWithCommit(t)
	_, err := DefaultRunner().Run(ctx, repo, "rev-parse", "--verify", "no-such-ref")
	if err == nil {
		t.Fatal("expected Run to fail for an unknown ref")
	}
	if proc.Stderr(err) == "" {
		t.Fatal("Stderr returned empty for a failed git invocation")
	}
	if got := proc.Stderr(errors.New("plain error")); got != "" {
		t.Fatalf("Stderr(plain error) = %q, want empty", got)
	}
}

func TestIntegrationRun(t *testing.T) {
	isolateGitEnvironment(t)
	ctx := context.Background()
	runner := DefaultRunner()
	repo := newRepoWithCommit(t)
	gitDir, err := runner.Run(ctx, repo, "rev-parse", "--git-dir")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if gitDir != ".git" {
		t.Fatalf("gitDir = %q, want .git", gitDir)
	}
	if _, err := runner.Run(ctx, repo, "rev-parse", "--verify", "no-such-ref"); err == nil {
		t.Fatal("expected Run to fail for an unknown ref")
	}
}

func TestIntegrationExitStatus(t *testing.T) {
	isolateGitEnvironment(t)
	if got := proc.ExitStatus(errors.New("plain error")); got != 1 {
		t.Fatalf("ExitStatus(plain error) = %d, want 1", got)
	}
	ctx := context.Background()
	repo := newRepoWithCommit(t)
	_, err := DefaultRunner().Run(ctx, repo, "rev-parse", "--verify", "no-such-ref")
	if err == nil {
		t.Fatal("expected Run to fail for an unknown ref")
	}
	if got := proc.ExitStatus(err); got != 128 {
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
