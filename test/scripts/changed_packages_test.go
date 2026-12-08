package scripts

import (
	"path/filepath"
	"testing"
)

// TestChangedPackages covers the package-directory projection of the changed
// files: a Go change selects its directory, a module-wide change selects `./...`.
func TestChangedPackages(t *testing.T) {
	t.Parallel()
	t.Run("clean tree lists nothing", func(t *testing.T) {
		t.Parallel()
		repo := newChangedPackagesRepo(t)
		result := runChangedPackages(t, repo.Dir(), "local", "")
		assertStatus(t, result, 0)
		assertFileList(t, result)
	})

	t.Run("modified Go file under internal selects its directory", func(t *testing.T) {
		t.Parallel()
		repo := newChangedPackagesRepo(t)
		repo.Write("internal/foo/foo.go", "package foo // x\n")
		result := runChangedPackages(t, repo.Dir(), "local", "")
		assertStatus(t, result, 0)
		assertFileList(t, result, "./internal/foo")
	})

	t.Run("two files in one directory deduplicate", func(t *testing.T) {
		t.Parallel()
		repo := newChangedPackagesRepo(t)
		repo.Write("internal/foo/foo.go", "package foo // x\n")
		repo.Write("internal/foo/extra.go", "package foo\n")
		result := runChangedPackages(t, repo.Dir(), "local", "")
		assertFileList(t, result, "./internal/foo")
	})

	t.Run("deleted Go file with no remaining Go selects nothing", func(t *testing.T) {
		t.Parallel()
		repo := newChangedPackagesRepo(t)
		repo.Remove("internal/solo/solo.go")
		result := runChangedPackages(t, repo.Dir(), "local", "")
		assertStatus(t, result, 0)
		assertFileList(t, result)
	})

	t.Run("deleted Go file beside another selects the directory", func(t *testing.T) {
		t.Parallel()
		repo := newChangedPackagesRepo(t)
		repo.Remove("internal/foo/extra.go")
		result := runChangedPackages(t, repo.Dir(), "local", "")
		assertFileList(t, result, "./internal/foo")
	})

	t.Run("go.mod selects the whole module", func(t *testing.T) {
		t.Parallel()
		repo := newChangedPackagesRepo(t)
		repo.Write("go.mod", "module example.com/x\n\ngo 1.28\n")
		assertFileList(t, runChangedPackages(t, repo.Dir(), "local", ""), "./...")
	})

	t.Run("go.sum selects the whole module", func(t *testing.T) {
		t.Parallel()
		repo := newChangedPackagesRepo(t)
		repo.Write("go.sum", "")
		assertFileList(t, runChangedPackages(t, repo.Dir(), "local", ""), "./...")
	})

	t.Run("golangci config selects the whole module", func(t *testing.T) {
		t.Parallel()
		repo := newChangedPackagesRepo(t)
		repo.Write(".golangci.yml", "# x\n")
		assertFileList(t, runChangedPackages(t, repo.Dir(), "local", ""), "./...")
	})

	t.Run("nested directories select each package", func(t *testing.T) {
		t.Parallel()
		repo := newChangedPackagesRepo(t)
		repo.Write("internal/deep/a/b/leaf.go", "package b // x\n")
		repo.Write("cmd/app/main.go", "package main // x\n")
		assertFileList(t, runChangedPackages(t, repo.Dir(), "local", ""), "./cmd/app", "./internal/deep/a/b")
	})

	t.Run("nested module is excluded", func(t *testing.T) {
		t.Parallel()
		repo := newChangedPackagesRepo(t)
		repo.Write("nested/module/main.go", "package main // x\n")
		assertFileList(t, runChangedPackages(t, repo.Dir(), "local", ""))
	})

	t.Run("root package beside a nested module is selected", func(t *testing.T) {
		t.Parallel()
		repo := newChangedPackagesRepo(t)
		repo.Write("nested/top.go", "package nested // x\n")
		assertFileList(t, runChangedPackages(t, repo.Dir(), "local", ""), "./nested")
	})

	t.Run("non-Go change selects nothing", func(t *testing.T) {
		t.Parallel()
		repo := newChangedPackagesRepo(t)
		repo.Write("README.md", "# t2\n")
		assertFileList(t, runChangedPackages(t, repo.Dir(), "local", ""))
	})

	t.Run("branch mode uses the merge base", func(t *testing.T) {
		t.Parallel()
		repo := newChangedPackagesDivergedRepo(t)
		result := runChangedPackages(t, repo.Dir(), "branch", "main")
		assertStatus(t, result, 0)
		assertFileList(t, result, "./internal/foo")
	})

	t.Run("unresolvable base selects the whole module", func(t *testing.T) {
		t.Parallel()
		repo := newChangedPackagesDivergedRepo(t)
		assertFileList(t, runChangedPackages(t, repo.Dir(), "branch", "no-such-ref"), "./...")
	})

	t.Run("usage", func(t *testing.T) {
		t.Parallel()
		repo := newChangedPackagesRepo(t)
		if result := runChangedPackages(t, repo.Dir(), "", ""); result.Status != 2 {
			t.Errorf("no mode exit status = %d, want 2", result.Status)
		}
		if result := runChangedPackages(t, repo.Dir(), "bogus", ""); result.Status != 2 {
			t.Errorf("unknown mode exit status = %d, want 2", result.Status)
		}
		missing := filepath.Join(t.TempDir(), "does-not-exist")
		result := RunScript(
			t,
			t.TempDir(),
			nil,
			repositoryScript(t, "changed-packages.sh"),
			"--repo",
			missing,
			"local",
		)
		if result.Status != 2 {
			t.Errorf("non-repository exit status = %d, want 2", result.Status)
		}
		if result := RunScript(
			t,
			t.TempDir(),
			nil,
			repositoryScript(t, "changed-packages.sh"),
			"--help",
		); result.Status != 0 {
			t.Errorf("--help exit status = %d, want 0", result.Status)
		}
	})
}

// newChangedPackagesRepo builds a repo whose Go files sit in several package
// directories, with one directory holding two files.
func newChangedPackagesRepo(tb testing.TB) *Repo {
	tb.Helper()
	repo := New(tb)
	repo.Write("go.mod", "module example.com/x\n\ngo 1.27\n")
	repo.Write("internal/foo/foo.go", "package foo\n")
	repo.Write("internal/foo/extra.go", "package foo\n")
	repo.Write("internal/solo/solo.go", "package solo\n")
	repo.Write("cmd/app/main.go", "package main\n")
	repo.Write("nested/module/go.mod", "module example.com/nested\n\ngo 1.27\n")
	repo.Write("nested/module/main.go", "package main\n")
	repo.Write("nested/top.go", "package nested\n")
	repo.Write("README.md", "# t\n")
	repo.Commit("base")
	return repo
}

// newChangedPackagesDivergedRepo leaves a feature branch that changes one
// package while main advances after the divergence.
func newChangedPackagesDivergedRepo(tb testing.TB) *Repo {
	tb.Helper()
	repo := newChangedPackagesRepo(tb)
	base, err := repo.Head()
	if err != nil {
		tb.Fatalf("read HEAD: %v", err)
	}

	repo.SetBranch("feature", base)
	repo.Checkout("feature")
	repo.Write("internal/foo/foo.go", "package foo // f\n")
	repo.Commit("feature")

	repo.Checkout("main")
	repo.Write("README.md", "# t2\n")
	repo.Commit("main unreconciled")

	repo.Checkout("feature")
	return repo
}

// runChangedPackages runs scripts/changed-packages.sh in repoDir.
func runChangedPackages(t *testing.T, repoDir, mode, base string) ScriptResult {
	t.Helper()
	args := []string{"--repo", repoDir}
	if base != "" {
		args = append(args, "--base", base)
	}
	args = append(args, mode)
	return RunScript(t, repoDir, nil, repositoryScript(t, "changed-packages.sh"), args...)
}
