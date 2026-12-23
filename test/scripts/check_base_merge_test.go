package scripts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckBaseMerge(t *testing.T) {
	t.Parallel()

	t.Run("fresh base exits zero without compiling", func(t *testing.T) {
		t.Parallel()
		repo := New(t)
		repo.Write("base.txt", "base\n")
		base := repo.Commit("base")
		repo.SetBranch("feature", base)
		repo.Checkout("feature")
		repo.Write("feature.txt", "feature\n")
		repo.Commit("feature change")

		env, scratch, marker := newBaseMergeEnv(t)
		env["CHECK_BASE_MERGE_COMPILE_CMD"] = writeCompileStub(t, "printf ran > \"$COMPILE_RECORD\"\nexit 0\n")

		result := runCheckBaseMerge(t, repo.Dir(), env, "main")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "fresh")
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Errorf("compile command ran for a fresh base: stat marker err = %v", err)
		}
		assertCleanup(t, repo.Dir(), scratch)
	})

	t.Run("clean merge compiles the merged tree", func(t *testing.T) {
		t.Parallel()
		repo := seedBaseMergeRepo(t)

		env, scratch, marker := newBaseMergeEnv(t)
		env["CHECK_BASE_MERGE_COMPILE_CMD"] = writeCompileStub(t,
			"cat main.txt > \"$COMPILE_RECORD\"\nprintf 'fake compile ok\\n'\nexit 0\n")

		result := runCheckBaseMerge(t, repo.Dir(), env, "main")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "fake compile ok")
		assertContains(t, "stdout", result.Stdout, "passed")
		recorded, err := os.ReadFile(marker)
		if err != nil {
			t.Fatalf("read compile marker: %v", err)
		}
		if string(recorded) != "main\n" {
			t.Errorf("compile ran on tree content %q, want merged main.txt %q", recorded, "main\n")
		}
		assertCleanup(t, repo.Dir(), scratch)
	})

	t.Run("clean merge succeeds when merge.ff is only", func(t *testing.T) {
		t.Parallel()
		repo := seedBaseMergeRepo(t)
		gitConfig(t, repo.Dir(), "merge.ff", "only")

		env, scratch, _ := newBaseMergeEnv(t)
		env["CHECK_BASE_MERGE_COMPILE_CMD"] = writeCompileStub(t, "exit 0\n")

		result := runCheckBaseMerge(t, repo.Dir(), env, "main")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "passed")
		assertCleanup(t, repo.Dir(), scratch)
	})

	t.Run("trial merge suppresses automatic maintenance", func(t *testing.T) {
		t.Parallel()
		repo := seedBaseMergeRepo(t)

		traceFile := filepath.Join(t.TempDir(), "git-trace.log")
		env, scratch, _ := newBaseMergeEnv(t)
		env["CHECK_BASE_MERGE_COMPILE_CMD"] = writeCompileStub(t, "exit 0\n")
		env["GIT_TRACE"] = traceFile

		result := runCheckBaseMerge(t, repo.Dir(), env, "main")

		assertStatus(t, result, 0)
		trace, err := os.ReadFile(traceFile)
		if err != nil {
			t.Fatalf("read git trace: %v", err)
		}
		if strings.Contains(string(trace), "maintenance run") {
			t.Errorf("trial merge invoked automatic maintenance:\n%s", trace)
		}
		assertCleanup(t, repo.Dir(), scratch)
	})

	t.Run("clears inherited git location variables", func(t *testing.T) {
		t.Parallel()
		repo := seedBaseMergeRepo(t)
		decoy := New(t)

		env, scratch, marker := newBaseMergeEnv(t)
		env["CHECK_BASE_MERGE_COMPILE_CMD"] = writeCompileStub(t,
			"cat main.txt > \"$COMPILE_RECORD\"\nexit 0\n")
		env["GIT_DIR"] = filepath.Join(decoy.Dir(), ".git")
		env["GIT_WORK_TREE"] = decoy.Dir()
		env["GIT_COMMON_DIR"] = filepath.Join(decoy.Dir(), ".git")
		env["GIT_INDEX_FILE"] = filepath.Join(decoy.Dir(), ".git", "index")

		result := runCheckBaseMerge(t, repo.Dir(), env, "main")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "passed")
		recorded, err := os.ReadFile(marker)
		if err != nil {
			t.Fatalf("read compile marker: %v", err)
		}
		if string(recorded) != "main\n" {
			t.Errorf("compile ran on tree content %q, want merged main.txt %q", recorded, "main\n")
		}
		assertCleanup(t, repo.Dir(), scratch)
	})

	t.Run("clears inherited GIT_OBJECT_DIRECTORY", func(t *testing.T) {
		t.Parallel()
		repo := seedBaseMergeRepo(t)
		emptyObjects := filepath.Join(t.TempDir(), "objects")
		if err := os.MkdirAll(emptyObjects, 0o750); err != nil {
			t.Fatalf("create empty objects dir: %v", err)
		}

		env, scratch, _ := newBaseMergeEnv(t)
		env["CHECK_BASE_MERGE_COMPILE_CMD"] = writeCompileStub(t, "exit 0\n")
		env["GIT_OBJECT_DIRECTORY"] = emptyObjects

		result := runCheckBaseMerge(t, repo.Dir(), env, "main")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "passed")
		assertCleanup(t, repo.Dir(), scratch)
	})

	t.Run("ignores rejecting merge hooks in the temporary worktree", func(t *testing.T) {
		t.Parallel()
		repo := seedBaseMergeRepo(t)
		hooksDir := filepath.Join(repo.Dir(), ".git", "hooks")
		if err := os.MkdirAll(hooksDir, 0o750); err != nil {
			t.Fatalf("create hooks dir: %v", err)
		}
		for _, name := range []string{"post-checkout", "pre-merge-commit", "prepare-commit-msg"} {
			hook := filepath.Join(hooksDir, name)
			if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
				t.Fatalf("write rejecting hook %s: %v", name, err)
			}
		}

		env, scratch, _ := newBaseMergeEnv(t)
		env["CHECK_BASE_MERGE_COMPILE_CMD"] = writeCompileStub(t, "exit 0\n")

		result := runCheckBaseMerge(t, repo.Dir(), env, "main")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "passed")
		assertCleanup(t, repo.Dir(), scratch)
	})

	t.Run("fetch updates a stale origin base in a single-branch clone", func(t *testing.T) {
		t.Parallel()
		repo := New(t)
		repo.Write("shared.txt", "base\n")
		base := repo.Commit("base")
		repo.AddBareOrigin()
		repo.Push(t)
		repo.SetBranch("feature", base)
		repo.Checkout("feature")
		repo.Write("feature.txt", "feature\n")
		repo.Commit("feature change")
		gitRun(
			t,
			repo.Dir(),
			"config",
			"--replace-all",
			"remote.origin.fetch",
			"+refs/heads/feature:refs/remotes/origin/feature",
		)
		repo.Checkout("main")
		repo.Write("main.txt", "main\n")
		repo.Commit("main change")
		repo.Push(t)
		repo.Checkout("feature")
		repo.SetRemoteRef("origin", "main", base)

		env, scratch, _ := newBaseMergeEnv(t)
		env["CHECK_BASE_MERGE_COMPILE_CMD"] = writeCompileStub(t, "exit 0\n")
		env["CHECK_BASE_MERGE_SKIP_FETCH"] = "1"

		skipped := runCheckBaseMerge(t, repo.Dir(), env, "origin/main")
		assertStatus(t, skipped, 0)
		assertContains(t, "stdout", skipped.Stdout, "fresh")

		env["CHECK_BASE_MERGE_SKIP_FETCH"] = "0"
		result := runCheckBaseMerge(t, repo.Dir(), env, "origin/main")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "merged base origin/main")
		assertContains(t, "stdout", result.Stdout, "passed")
		assertCleanup(t, repo.Dir(), scratch)
	})

	t.Run("fetch ignores a rejecting reference-transaction hook", func(t *testing.T) {
		t.Parallel()
		repo := New(t)
		repo.Write("shared.txt", "base\n")
		base := repo.Commit("base")
		repo.AddBareOrigin()
		repo.Push(t)
		repo.SetBranch("feature", base)
		repo.Checkout("feature")
		repo.Write("feature.txt", "feature\n")
		repo.Commit("feature change")
		repo.Checkout("main")
		repo.Write("main.txt", "main\n")
		repo.Commit("main change")
		repo.Push(t)
		repo.Checkout("feature")
		repo.SetRemoteRef("origin", "main", base)

		hookMarker := filepath.Join(t.TempDir(), "hook-ran")
		hook := filepath.Join(repo.Dir(), ".git", "hooks", "reference-transaction")
		if err := os.MkdirAll(filepath.Dir(hook), 0o750); err != nil {
			t.Fatalf("create hooks dir: %v", err)
		}
		if err := os.WriteFile(
			hook,
			[]byte("#!/bin/sh\nprintf ran > "+shellQuote(hookMarker)+"\nexit 1\n"),
			0o755,
		); err != nil {
			t.Fatalf("write reference-transaction hook: %v", err)
		}

		env, scratch, _ := newBaseMergeEnv(t)
		env["CHECK_BASE_MERGE_COMPILE_CMD"] = writeCompileStub(t, "exit 0\n")

		result := runCheckBaseMerge(t, repo.Dir(), env, "origin/main")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "merged base origin/main")
		if _, err := os.Stat(hookMarker); !os.IsNotExist(err) {
			t.Errorf("reference-transaction hook ran during fetch: stat err = %v", err)
		}
		assertCleanup(t, repo.Dir(), scratch)
	})

	t.Run("unprefixed base normalizes under origin and fetches", func(t *testing.T) {
		t.Parallel()
		repo := New(t)
		repo.Write("shared.txt", "base\n")
		base := repo.Commit("base")
		repo.AddBareOrigin()
		repo.SetBranch("release/0.8", base)
		repo.Push(t)
		repo.SetBranch("feature", base)
		repo.Checkout("feature")
		repo.Write("feature.txt", "feature\n")
		repo.Commit("feature change")

		repo.Checkout("release/0.8")
		repo.Write("release.txt", "release\n")
		repo.Commit("release change")
		repo.Push(t)
		repo.Checkout("feature")
		repo.SetBranch("release/0.8", base)
		repo.SetRemoteRef("origin", "release/0.8", base)

		env, scratch, marker := newBaseMergeEnv(t)
		env["CHECK_BASE_MERGE_COMPILE_CMD"] = writeCompileStub(t,
			"cat release.txt > \"$COMPILE_RECORD\"\nexit 0\n")

		result := runCheckBaseMerge(t, repo.Dir(), env, "release/0.8")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "merged base origin/release/0.8")
		recorded, err := os.ReadFile(marker)
		if err != nil {
			t.Fatalf("read compile marker: %v", err)
		}
		if string(recorded) != "release\n" {
			t.Errorf("compile ran on tree content %q, want fetched release.txt %q", recorded, "release\n")
		}
		assertCleanup(t, repo.Dir(), scratch)
	})

	t.Run("compile failure after a clean merge exits one", func(t *testing.T) {
		t.Parallel()
		repo := seedBaseMergeRepo(t)

		env, scratch, marker := newBaseMergeEnv(t)
		env["CHECK_BASE_MERGE_COMPILE_CMD"] = writeCompileStub(t,
			"printf ran > \"$COMPILE_RECORD\"\n"+
				"printf 'internal/foo/foo_test.go:10: undefined: fakeSeam\\n' >&2\n"+
				"exit 1\n")

		result := runCheckBaseMerge(t, repo.Dir(), env, "main")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "internal/foo/foo_test.go:10: undefined: fakeSeam")
		assertContains(t, "stderr", result.Stderr, "compile failed")
		if _, err := os.Stat(marker); err != nil {
			t.Errorf("compile command did not run: %v", err)
		}
		assertCleanup(t, repo.Dir(), scratch)
	})

	t.Run("textual conflict exits one without compiling", func(t *testing.T) {
		t.Parallel()
		repo := seedConflictBaseMergeRepo(t)

		env, scratch, marker := newBaseMergeEnv(t)
		env["CHECK_BASE_MERGE_COMPILE_CMD"] = writeCompileStub(t, "printf ran > \"$COMPILE_RECORD\"\nexit 0\n")

		result := runCheckBaseMerge(t, repo.Dir(), env, "main")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "conflict")
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Errorf("compile command ran despite a conflict: stat marker err = %v", err)
		}
		assertCleanup(t, repo.Dir(), scratch)
	})

	t.Run("cleanup leaves an unrelated absent worktree registered", func(t *testing.T) {
		t.Parallel()
		repo := seedBaseMergeRepo(t)
		absent := filepath.Join(t.TempDir(), "absent-worktree")
		gitWorktreeAddDetached(t, repo.Dir(), absent, "main")
		if err := os.RemoveAll(absent); err != nil {
			t.Fatalf("remove absent worktree dir: %v", err)
		}

		env, scratch, _ := newBaseMergeEnv(t)
		env["CHECK_BASE_MERGE_COMPILE_CMD"] = writeCompileStub(t, "exit 0\n")

		result := runCheckBaseMerge(t, repo.Dir(), env, "main")

		assertStatus(t, result, 0)
		listed := gitRun(t, repo.Dir(), "worktree", "list", "--porcelain")
		if !strings.Contains(listed, "worktree "+absent) {
			t.Errorf("unrelated absent worktree registration was pruned:\n%s", listed)
		}
		if strings.Contains(listed, scratch+string(os.PathSeparator)) {
			t.Errorf("temporary worktree under %s was not removed:\n%s", scratch, listed)
		}
		entries, err := os.ReadDir(scratch)
		if err != nil {
			t.Fatalf("read scratch dir: %v", err)
		}
		if len(entries) != 0 {
			t.Errorf("scratch dir not cleaned up: %d entries", len(entries))
		}
	})

	t.Run("makefile target passes a metacharacter base as data", func(t *testing.T) {
		t.Parallel()
		assertMakeTargetPassesBaseAsData(t, "check-base-merge")
	})

	t.Run("usage and git errors", func(t *testing.T) {
		t.Parallel()
		repo := seedBaseMergeRepo(t)
		env, _, _ := newBaseMergeEnv(t)
		env["CHECK_BASE_MERGE_COMPILE_CMD"] = writeCompileStub(t, "exit 0\n")

		if result := RunScript(
			t,
			repo.Dir(),
			env,
			repositoryScript(t, "check-base-merge.sh"),
			"--help",
		); result.Status != 0 {
			t.Errorf("--help status = %d, want 0", result.Status)
		}
		if result := RunScript(
			t,
			repo.Dir(),
			env,
			repositoryScript(t, "check-base-merge.sh"),
			"--unknown",
		); result.Status != 2 {
			t.Errorf("--unknown status = %d, want 2", result.Status)
		}
		if result := RunScript(
			t,
			repo.Dir(),
			env,
			repositoryScript(t, "check-base-merge.sh"),
			"main",
			"extra",
		); result.Status != 2 {
			t.Errorf("extra argument status = %d, want 2", result.Status)
		}
		if result := runCheckBaseMerge(t, repo.Dir(), env, "no-such-base"); result.Status != 1 {
			t.Errorf("missing base status = %d, want 1", result.Status)
		}
		outside := t.TempDir()
		if result := RunScript(t, outside, env, repositoryScript(t, "check-base-merge.sh")); result.Status != 1 {
			t.Errorf("non-repository status = %d, want 1", result.Status)
		}
	})
}

func TestCheckBaseMergeCleanupFailure(t *testing.T) {
	t.Parallel()

	t.Run("cleanup failure reports the worktree path and preserves it", func(t *testing.T) {
		t.Parallel()
		repo := seedBaseMergeRepo(t)

		env, scratch, _ := newBaseMergeEnv(t)
		env["CHECK_BASE_MERGE_COMPILE_CMD"] = writeCompileStub(t, "git worktree lock .\nexit 0\n")

		result := runCheckBaseMerge(t, repo.Dir(), env, "main")

		assertStatus(t, result, 1)
		assertContains(t, "stderr", result.Stderr, "failed to remove temporary worktree")
		listed := gitRun(t, repo.Dir(), "worktree", "list", "--porcelain")
		prefix := "worktree " + scratch + string(os.PathSeparator)
		worktreePath := ""
		for line := range strings.SplitSeq(listed, "\n") {
			if strings.HasPrefix(line, prefix) {
				worktreePath = strings.TrimPrefix(line, "worktree ")
			}
		}
		if worktreePath == "" {
			t.Fatalf("temporary worktree under %s was not left registered:\n%s", scratch, listed)
		}
		assertContains(t, "stderr", result.Stderr, worktreePath)
		assertContains(t, "stderr", result.Stderr, "worktree remove --force --force")
		if _, err := os.Stat(worktreePath); err != nil {
			t.Errorf("preserved worktree path is not accessible: %v", err)
		}
	})
}

func TestCheckBaseMergeBaseRefResolution(t *testing.T) {
	t.Parallel()

	t.Run("explicit commit SHA base is not normalized under origin", func(t *testing.T) {
		t.Parallel()
		repo, _ := seedStaleOriginBaseMergeRepo(t)
		base := repo.BranchHash("main").String()

		env, scratch, marker := newBaseMergeEnv(t)
		env["CHECK_BASE_MERGE_COMPILE_CMD"] = writeCompileStub(t,
			"cat main.txt > \"$COMPILE_RECORD\"\nexit 0\n")

		result := runCheckBaseMerge(t, repo.Dir(), env, base)

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "merged base "+base)
		recorded, err := os.ReadFile(marker)
		if err != nil {
			t.Fatalf("read compile marker: %v", err)
		}
		if string(recorded) != "main\n" {
			t.Errorf("compile ran on tree content %q, want merged main.txt %q", recorded, "main\n")
		}
		assertCleanup(t, repo.Dir(), scratch)
	})

	t.Run("symbolic origin/HEAD base resolves to the target branch before fetching", func(t *testing.T) {
		t.Parallel()
		repo, _ := seedStaleOriginBaseMergeRepo(t)
		gitSymbolicOriginHead(t, repo.Dir())

		env, scratch, marker := newBaseMergeEnv(t)
		env["CHECK_BASE_MERGE_COMPILE_CMD"] = writeCompileStub(t,
			"cat main.txt > \"$COMPILE_RECORD\"\nexit 0\n")

		result := runCheckBaseMerge(t, repo.Dir(), env, "origin/HEAD")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "merged base origin/HEAD")
		recorded, err := os.ReadFile(marker)
		if err != nil {
			t.Fatalf("read compile marker: %v", err)
		}
		if string(recorded) != "main\n" {
			t.Errorf("compile ran on tree content %q, want merged main.txt %q", recorded, "main\n")
		}
		assertCleanup(t, repo.Dir(), scratch)
	})

	t.Run("symbolic origin/HEAD skip-fetch uses the stale local target", func(t *testing.T) {
		t.Parallel()
		repo, _ := seedStaleOriginBaseMergeRepo(t)
		gitSymbolicOriginHead(t, repo.Dir())

		env, scratch, marker := newBaseMergeEnv(t)
		env["CHECK_BASE_MERGE_SKIP_FETCH"] = "1"
		env["CHECK_BASE_MERGE_COMPILE_CMD"] = writeCompileStub(t,
			"printf ran > \"$COMPILE_RECORD\"\nexit 0\n")

		result := runCheckBaseMerge(t, repo.Dir(), env, "origin/HEAD")

		assertStatus(t, result, 0)
		assertContains(t, "stdout", result.Stdout, "fresh")
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Errorf("compile command ran for a fresh base: stat marker err = %v", err)
		}
		assertCleanup(t, repo.Dir(), scratch)
	})

	t.Run("fetch uses the fully qualified tracking ref when a ref collides with origin/base", func(t *testing.T) {
		t.Parallel()
		collisions := []struct {
			name   string
			create func(*testing.T, *Repo, string)
		}{
			{
				name: "tag",
				create: func(t *testing.T, repo *Repo, base string) {
					gitRun(t, repo.Dir(), "tag", "origin/main", base)
				},
			},
			{
				name: "local branch",
				create: func(t *testing.T, repo *Repo, base string) {
					gitRun(t, repo.Dir(), "branch", "origin/main", base)
				},
			},
		}
		for _, collision := range collisions {
			t.Run(collision.name, func(t *testing.T) {
				t.Parallel()
				repo, base := seedStaleOriginBaseMergeRepo(t)
				collision.create(t, repo, base)

				env, scratch, marker := newBaseMergeEnv(t)
				env["CHECK_BASE_MERGE_COMPILE_CMD"] = writeCompileStub(t,
					"cat main.txt > \"$COMPILE_RECORD\"\nexit 0\n")

				result := runCheckBaseMerge(t, repo.Dir(), env, "origin/main")

				assertStatus(t, result, 0)
				assertContains(t, "stdout", result.Stdout, "merged base origin/main")
				recorded, err := os.ReadFile(marker)
				if err != nil {
					t.Fatalf("read compile marker: %v", err)
				}
				if string(recorded) != "main\n" {
					t.Errorf("compile ran on tree content %q, want merged main.txt %q", recorded, "main\n")
				}
				assertCleanup(t, repo.Dir(), scratch)
			})
		}
	})
}

func seedBaseMergeRepo(tb testing.TB) *Repo {
	tb.Helper()
	repo := New(tb)
	repo.Write("shared.txt", "base\n")
	repo.Write("branch.txt", "base\n")
	base := repo.Commit("base")
	repo.SetBranch("feature", base)
	repo.Checkout("feature")
	repo.Write("branch.txt", "branch\n")
	repo.Commit("branch change")
	repo.Checkout("main")
	repo.Write("main.txt", "main\n")
	repo.Commit("main change")
	repo.Checkout("feature")
	return repo
}

// seedStaleOriginBaseMergeRepo creates a feature branch whose stale
// refs/remotes/origin/main points behind the remote's advanced main branch.
func seedStaleOriginBaseMergeRepo(tb testing.TB) (*Repo, string) {
	tb.Helper()
	repo := New(tb)
	repo.Write("shared.txt", "base\n")
	base := repo.Commit("base")
	repo.AddBareOrigin()
	repo.Push(tb)
	repo.SetBranch("feature", base)
	repo.Checkout("feature")
	repo.Write("feature.txt", "feature\n")
	repo.Commit("feature change")
	repo.Checkout("main")
	repo.Write("main.txt", "main\n")
	repo.Commit("main change")
	repo.Push(tb)
	repo.Checkout("feature")
	repo.SetRemoteRef("origin", "main", base)
	return repo, base.String()
}

func seedConflictBaseMergeRepo(tb testing.TB) *Repo {
	tb.Helper()
	repo := New(tb)
	repo.Write("shared.txt", "base\n")
	base := repo.Commit("base")
	repo.SetBranch("feature", base)
	repo.Checkout("feature")
	repo.Write("shared.txt", "branch\n")
	repo.Commit("branch change")
	repo.Checkout("main")
	repo.Write("shared.txt", "main\n")
	repo.Commit("main change")
	repo.Checkout("feature")
	return repo
}

func newBaseMergeEnv(tb testing.TB) (map[string]string, string, string) {
	tb.Helper()
	scratch := tb.TempDir()
	marker := filepath.Join(tb.TempDir(), "compile-record")
	return map[string]string{
		"TMPDIR":                      scratch,
		"COMPILE_RECORD":              marker,
		"CHECK_BASE_MERGE_SKIP_FETCH": "0",
	}, scratch, marker
}

func writeCompileStub(tb testing.TB, body string) string {
	tb.Helper()
	path := filepath.Join(tb.TempDir(), "fake-compile.sh")
	if err := os.WriteFile(path, []byte("#!/usr/bin/env bash\nset -euo pipefail\n"+body), 0o755); err != nil {
		tb.Fatalf("write compile stub: %v", err)
	}
	return shellQuote(path)
}

func runCheckBaseMerge(t *testing.T, repoDir string, env map[string]string, args ...string) ScriptResult {
	t.Helper()
	return RunScript(t, repoDir, env, repositoryScript(t, "check-base-merge.sh"), args...)
}

func assertCleanup(t *testing.T, repoDir, scratch string) {
	t.Helper()
	list := gitRun(t, repoDir, "worktree", "list", "--porcelain")
	worktrees := 0
	for line := range strings.SplitSeq(list, "\n") {
		if strings.HasPrefix(line, "worktree ") {
			worktrees++
		}
	}
	if worktrees != 1 {
		t.Errorf("registered worktrees = %d, want only the main worktree\n%s", worktrees, list)
	}
	entries, err := os.ReadDir(scratch)
	if err != nil {
		t.Fatalf("read scratch dir: %v", err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Errorf("scratch dir not cleaned up: %v", names)
	}
}
