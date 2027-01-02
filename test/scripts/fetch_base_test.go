package scripts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

func TestFetchBase(t *testing.T) {
	t.Parallel()

	t.Run("fetches the branch into its tracking ref and prints it", func(t *testing.T) {
		t.Parallel()
		repo, advanced := seedFetchBaseRepo(t)

		result := RunDevtool(
			t,
			t.TempDir(),
			nil,
			"fetch-base",
			"--repo",
			repo.Dir(),
			"origin",
			"main",
		)

		assertStatus(t, result, 0)
		if strings.TrimSpace(result.Stdout) != "refs/remotes/origin/main" {
			t.Errorf("stdout = %q, want tracking ref", result.Stdout)
		}
		fetched := strings.TrimSpace(gitRun(t, repo.Dir(), "rev-parse", "refs/remotes/origin/main"))
		if fetched != advanced {
			t.Errorf("refs/remotes/origin/main = %s, want %s", fetched, advanced)
		}
	})

	t.Run("fetch suppresses automatic maintenance", func(t *testing.T) {
		t.Parallel()
		repo, _ := seedFetchBaseRepo(t)
		traceFile := filepath.Join(t.TempDir(), "git-trace.log")

		result := RunDevtool(
			t,
			repo.Dir(),
			map[string]string{"GIT_TRACE": traceFile},
			"fetch-base",
			"origin",
			"main",
		)

		assertStatus(t, result, 0)
		trace, err := os.ReadFile(traceFile)
		if err != nil {
			t.Fatalf("read git trace: %v", err)
		}
		if !strings.Contains(string(trace), "git fetch") {
			t.Errorf("git trace missing fetch invocation:\n%s", trace)
		}
		if strings.Contains(string(trace), "maintenance run") {
			t.Errorf("fetch invoked automatic maintenance:\n%s", trace)
		}
	})

	t.Run("fetch ignores a rejecting reference-transaction hook", func(t *testing.T) {
		t.Parallel()
		repo, advanced := seedFetchBaseRepo(t)
		hookMarker := filepath.Join(t.TempDir(), "hook-ran")
		hook := filepath.Join(repo.Dir(), ".git", "hooks", "reference-transaction")
		if err := os.MkdirAll(filepath.Dir(hook), 0o750); err != nil {
			t.Fatalf("create hooks dir: %v", err)
		}
		testutil.WriteExecutable(t, hook, []byte("#!/bin/sh\nprintf ran > "+shellQuote(hookMarker)+"\nexit 1\n"))

		result := RunDevtool(
			t,
			repo.Dir(),
			nil,
			"fetch-base",
			"origin",
			"main",
		)

		assertStatus(t, result, 0)
		if strings.TrimSpace(result.Stdout) != "refs/remotes/origin/main" {
			t.Errorf("stdout = %q, want tracking ref", result.Stdout)
		}
		fetched := strings.TrimSpace(gitRun(t, repo.Dir(), "rev-parse", "refs/remotes/origin/main"))
		if fetched != advanced {
			t.Errorf("refs/remotes/origin/main = %s, want %s", fetched, advanced)
		}
		if _, err := os.Stat(hookMarker); !os.IsNotExist(err) {
			t.Errorf("reference-transaction hook ran during fetch: stat err = %v", err)
		}
	})

	t.Run("ignores inherited git location variables", func(t *testing.T) {
		t.Parallel()
		repo, advanced := seedFetchBaseRepo(t)
		decoy := t.TempDir()

		result := RunDevtool(
			t,
			t.TempDir(),
			map[string]string{
				"GIT_DIR":              filepath.Join(decoy, ".git"),
				"GIT_WORK_TREE":        decoy,
				"GIT_COMMON_DIR":       filepath.Join(decoy, ".git"),
				"GIT_INDEX_FILE":       filepath.Join(decoy, ".git", "index"),
				"GIT_OBJECT_DIRECTORY": filepath.Join(decoy, "objects"),
			},
			"fetch-base",
			"--repo",
			repo.Dir(),
			"origin",
			"main",
		)

		assertStatus(t, result, 0)
		if strings.TrimSpace(result.Stdout) != "refs/remotes/origin/main" {
			t.Errorf("stdout = %q, want tracking ref", result.Stdout)
		}
		fetched := strings.TrimSpace(gitRun(t, repo.Dir(), "rev-parse", "refs/remotes/origin/main"))
		if fetched != advanced {
			t.Errorf("refs/remotes/origin/main = %s, want %s", fetched, advanced)
		}
	})

	t.Run("usage and fetch errors exit two", func(t *testing.T) {
		t.Parallel()
		repo, _ := seedFetchBaseRepo(t)

		if result := RunDevtool(t, repo.Dir(), nil, "fetch-base", "--help"); result.Status != 0 {
			t.Errorf("--help status = %d, want 0", result.Status)
		}
		if result := RunDevtool(t, repo.Dir(), nil, "fetch-base"); result.Status != 2 {
			t.Errorf("missing arguments status = %d, want 2", result.Status)
		}
		if result := RunDevtool(t, repo.Dir(), nil, "fetch-base", "--repo"); result.Status != 2 {
			t.Errorf("missing --repo value status = %d, want 2", result.Status)
		}
		if result := RunDevtool(t, repo.Dir(), nil, "fetch-base", "--unknown"); result.Status != 2 {
			t.Errorf("unknown option status = %d, want 2", result.Status)
		}
		if result := RunDevtool(t, repo.Dir(), nil, "fetch-base", "", "main"); result.Status != 2 {
			t.Errorf("empty remote status = %d, want 2", result.Status)
		}
		missingRepo := filepath.Join(t.TempDir(), "missing-repo")
		result := RunDevtool(t, repo.Dir(), nil, "fetch-base", "--repo", missingRepo, "origin", "main")
		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "directory not found: "+missingRepo)
		outside := t.TempDir()
		if result := RunDevtool(t, outside, nil, "fetch-base", "origin", "main"); result.Status != 2 {
			t.Errorf("non-repository status = %d, want 2", result.Status)
		}
		result = RunDevtool(t, repo.Dir(), nil, "fetch-base", "origin", "no-such-branch")
		assertStatus(t, result, 2)
		assertContains(t, "stderr", result.Stderr, "git fetch origin no-such-branch failed")
	})
}

// seedFetchBaseRepo creates a repository whose origin/main advances past the
// stale local tracking ref.
func seedFetchBaseRepo(tb testing.TB) (*Repo, string) {
	tb.Helper()
	repo := New(tb)
	repo.Write("shared.txt", "base\n")
	base := repo.Commit("base")
	repo.AddBareOrigin()
	repo.SetBranch("main", base)
	repo.Checkout("main")
	repo.Push(tb)
	repo.Write("shared.txt", "advanced\n")
	advanced := repo.Commit("advanced")
	repo.Push(tb)
	repo.SetBranch("main", base)
	repo.SetRemoteRef("origin", "main", base)
	return repo, advanced.String()
}
