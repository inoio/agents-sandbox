package scripts

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

// TestRebaseStatus ports every case of the bash harness
// scripts/test-rebase-status.sh, asserting the same exit codes and output
// substrings. The fixture drives the real git binary through the porcelain
// helpers (which apply GitIsolationEnvironment), and RunDevtool strips the
// ambient git settings from devtool's environment itself.
func TestRebaseStatus(t *testing.T) {
	t.Parallel()
	t.Run("clean repository reports no rebase", func(t *testing.T) {
		t.Parallel()
		repo := seedRebaseStatusRepo(t)

		result := runRebaseStatus(t, repo, "--repo", repo)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "no rebase in progress")
		assertContains(t, "stdout", result.Stdout, "unmerged paths: 0")
		assertContains(t, "stdout", result.Stdout, "files with conflict markers: 0")
	})

	t.Run("default cwd reports the repository cleanly", func(t *testing.T) {
		t.Parallel()
		repo := seedRebaseStatusRepo(t)

		result := RunDevtool(t, repo, nil, "rebase-status")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "rebase status: "+repo+"\n")
		assertContains(t, "stdout", result.Stdout, "no rebase in progress")
	})

	t.Run("conflicted rebase reports step, target, and markers", func(t *testing.T) {
		t.Parallel()
		repo := seedRebaseStatusRepo(t)
		gitCheckout(t, repo, "feature")

		// The rebase applies the clean commit, advancing HEAD, then stops on the
		// conflicting rewrite of conflict.txt at step 2/2.
		if err := gitRebase(t, repo, "main"); err == nil {
			t.Fatal("rebase onto main succeeded, want a conflict")
		}
		mainTip := gitRevParseShort(t, repo, "main")

		result := runRebaseStatus(t, repo, "--repo", repo)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "rebase in progress")
		assertNotContains(t, "stdout", result.Stdout, "no rebase in progress")
		assertContains(t, "stdout", result.Stdout, "step 2/2")
		assertContains(t, "stdout", result.Stdout, "onto "+mainTip)
		assertContains(t, "stdout", result.Stdout, "unmerged paths: 1")
		assertContains(t, "stdout", result.Stdout, "conflict.txt")
		assertContains(t, "stdout", result.Stdout, "files with conflict markers: 1")
	})

	t.Run("staged file with conflict markers is reported", func(t *testing.T) {
		t.Parallel()
		repo := seedRebaseStatusRepo(t)
		writeFixture(t, filepath.Join(repo, "staged.txt"), "<<<<<<< HEAD\n")
		gitRun(t, repo, "add", "staged.txt")

		result := runRebaseStatus(t, repo, "--repo", repo)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "files with conflict markers: 1")
		assertContains(t, "stdout", result.Stdout, "    staged.txt\n")
		assertContains(t, "stdout", result.Stdout, "working tree: 1 staged, 0 untracked")
	})

	t.Run("clean again after abort", func(t *testing.T) {
		t.Parallel()
		repo := seedRebaseStatusRepo(t)
		gitCheckout(t, repo, "feature")
		if err := gitRebase(t, repo, "main"); err == nil {
			t.Fatal("rebase onto main succeeded, want a conflict")
		}
		gitRebaseAbort(t, repo)

		result := runRebaseStatus(t, repo, "--repo", repo)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "no rebase in progress")
		assertNotContains(t, "stdout", result.Stdout, "rebase in progress (")
	})

	t.Run("missing repository is an error", func(t *testing.T) {
		t.Parallel()
		missing := filepath.Join(t.TempDir(), "does-not-exist")

		result := runRebaseStatus(t, t.TempDir(), "--repo", missing)

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "not a git repository")
	})

	t.Run("help exits zero", func(t *testing.T) {
		t.Parallel()
		result := runRebaseStatus(t, t.TempDir(), "--help")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "devtool rebase-status")
	})

	t.Run("repo missing value is a usage error", func(t *testing.T) {
		t.Parallel()
		result := runRebaseStatus(t, t.TempDir(), "--repo")

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "rebase-status: --repo needs a directory")
	})

	t.Run("unknown argument is a usage error", func(t *testing.T) {
		t.Parallel()
		result := runRebaseStatus(t, t.TempDir(), "--bogus")

		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "rebase-status: unknown argument: --bogus")
	})

	t.Run("unexpected git failure propagates stderr and status", func(t *testing.T) {
		t.Parallel()
		repo := seedRebaseStatusRepo(t)
		binDir := t.TempDir()
		testutil.WriteExecutable(t, filepath.Join(binDir, "git"), []byte(`#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = "--git-dir" ]; then
    exit 0
  fi
done
printf 'fatal: simulated git failure\n' >&2
exit 42
`))

		result := RunDevtool(t, repo, map[string]string{
			"PATH": binDir + string(os.PathListSeparator) + envOption("PATH"),
		}, "rebase-status", "--repo", repo)

		assertStatus(t, result, 42)
		if result.Stderr != "fatal: simulated git failure\n" {
			t.Fatalf("stderr = %q, want the captured git stderr forwarded", result.Stderr)
		}
	})
}

// runRebaseStatus runs devtool rebase-status from dir with args.
func runRebaseStatus(t *testing.T, dir string, args ...string) ScriptResult {
	t.Helper()
	return RunDevtool(t, dir, nil, append([]string{"rebase-status"}, args...)...)
}

// seedRebaseStatusRepo builds the bash harness's fixture: a repository on main
// with conflict.txt, a feature branch that diverges with a clean commit
// (clean.txt) then a commit rewriting conflict.txt the way main also rewrote it,
// so a rebase onto main applies the first and stops on the second. HEAD lands on
// main; the conflicted cases check out feature themselves.
func seedRebaseStatusRepo(tb testing.TB) string {
	tb.Helper()
	repo := tb.TempDir()
	gitInit(tb, repo)
	gitConfig(tb, repo, "user.email", "test@example.com")
	gitConfig(tb, repo, "user.name", "test")
	gitSymbolicRefHead(tb, repo, "refs/heads/main")

	writeFixture(tb, filepath.Join(repo, "conflict.txt"), "one\ntwo\n")
	gitCommit(tb, repo, "base")
	gitBranch(tb, repo, "feature", "")

	// main rewrites the first line; feature rewrites it differently.
	writeFixture(tb, filepath.Join(repo, "conflict.txt"), "main-line\ntwo\n")
	gitRun(tb, repo, "commit", "-q", "-am", "main")

	gitCheckout(tb, repo, "feature")
	// feature has a clean commit (clean.txt) then a conflicting one (conflict.txt):
	// the rebase applies the first, advancing HEAD to its rewritten commit, then
	// stops on the second.
	writeFixture(tb, filepath.Join(repo, "clean.txt"), "feature-only\n")
	gitCommit(tb, repo, "feature-clean")
	writeFixture(tb, filepath.Join(repo, "conflict.txt"), "feature-line\ntwo\n")
	gitRun(tb, repo, "commit", "-q", "-am", "feature")

	gitCheckout(tb, repo, "main")
	return repo
}
