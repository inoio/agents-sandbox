//go:build integration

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

	"github.com/inoio/agents-sandbox/internal/testutil"
)

const integrationMakefile = "print-check-targets:\n\t@echo \"validate-fmt lint lint-changed test compile-all docs-linkcheck\"\n"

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

func TestIntegrationChangedFiles(t *testing.T) {
	isolateGitEnvironment(t)

	t.Run("missing base exits 3", func(t *testing.T) {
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
	})

	t.Run("prints statuses", func(t *testing.T) {
		repo := newCLIRepo(t)
		if err := os.WriteFile(filepath.Join(repo, "base.txt"), []byte("changed\n"), 0o600); err != nil {
			t.Fatalf("write base: %v", err)
		}
		if err := os.WriteFile(filepath.Join(repo, "new.txt"), []byte("new\n"), 0o600); err != nil {
			t.Fatalf("write new: %v", err)
		}
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-files", "--repo", repo, "--status", "local"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if !strings.Contains(stdout.String(), "M\tbase.txt\n") {
			t.Fatalf("stdout = %q, want modified base.txt", stdout.String())
		}
		if !strings.Contains(stdout.String(), "??\tnew.txt\n") {
			t.Fatalf("stdout = %q, want untracked new.txt", stdout.String())
		}
	})

	t.Run("propagates git failure", func(t *testing.T) {
		repo := newCLIRepo(t)
		corruptCLIIndex(t, repo)
		var stdout, stderr bytes.Buffer
		status := run([]string{"changed-files", "--repo", repo, "local"}, &stdout, &stderr, envMap())
		if status != 128 {
			t.Fatalf("status = %d, want 128; stderr: %s", status, stderr.String())
		}
		if stderr.Len() == 0 {
			t.Fatal("git stderr was not forwarded")
		}
	})
}

func TestIntegrationChangedPackages(t *testing.T) {
	isolateGitEnvironment(t)

	t.Run("prints packages", func(t *testing.T) {
		repo := newCLIRepo(t)
		if err := os.MkdirAll(filepath.Join(repo, "pkg"), 0o750); err != nil {
			t.Fatalf("mkdir pkg: %v", err)
		}
		if err := os.WriteFile(filepath.Join(repo, "pkg", "pkg.go"), []byte("package pkg\n"), 0o600); err != nil {
			t.Fatalf("write pkg: %v", err)
		}
		var stdout, stderr bytes.Buffer
		status := run([]string{"changed-packages", "--repo", repo, "local"}, &stdout, &stderr, envMap())
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if stdout.String() != "./pkg\n" {
			t.Fatalf("stdout = %q, want ./pkg", stdout.String())
		}

		stdout.Reset()
		stderr.Reset()
		status = run(
			[]string{"changed-packages", "--repo", repo, "--base", "no-such-ref", "branch"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 0 {
			t.Fatalf("branch status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if stdout.String() != "./...\n" {
			t.Fatalf("branch stdout = %q, want ./...", stdout.String())
		}
	})

	t.Run("propagates git failure", func(t *testing.T) {
		repo := newCLIRepo(t)
		corruptCLIIndex(t, repo)
		var stdout, stderr bytes.Buffer
		status := run([]string{"changed-packages", "--repo", repo, "local"}, &stdout, &stderr, envMap())
		if status != 128 {
			t.Fatalf("status = %d, want 128; stderr: %s", status, stderr.String())
		}
	})
}

func TestIntegrationChangedTargets(t *testing.T) {
	isolateGitEnvironment(t)

	t.Run("maps local changes", func(t *testing.T) {
		repo, _ := newCLIRepoWithFiles(t, map[string]string{
			"Makefile":  integrationMakefile,
			"README.md": "# t\n",
		})
		if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# t2\n"), 0o600); err != nil {
			t.Fatalf("write README: %v", err)
		}
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-targets", "--repo", repo, "--make-root", repo, "local"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		if stdout.String() != "docs-linkcheck\n" {
			t.Fatalf("stdout = %q, want docs-linkcheck", stdout.String())
		}
	})

	t.Run("unborn head selects all with explicit root", func(t *testing.T) {
		dir := newCLIUnbornRepo(t)
		if err := os.WriteFile(filepath.Join(dir, "Makefile"), []byte(integrationMakefile), 0o600); err != nil {
			t.Fatalf("write Makefile: %v", err)
		}
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-targets", "--repo", dir, "--make-root", dir, "local"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		want := "compile-all\ndocs-linkcheck\nlint\ntest\nvalidate-fmt\n"
		if stdout.String() != want {
			t.Fatalf("stdout = %q, want %q", stdout.String(), want)
		}
	})

	t.Run("missing make root errors even inside checkout", func(t *testing.T) {
		repo, _ := newCLIRepoWithFiles(t, map[string]string{
			"Makefile":  integrationMakefile,
			"README.md": "# t\n",
		})
		t.Chdir(repo)
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-targets", "--repo", repo, "local"},
			&stdout,
			&stderr,
			envValues(map[string]string{"DEVTOOL_REPO_ROOT": ""}),
		)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if !strings.Contains(stderr.String(), "pass --make-root DIR or set DEVTOOL_REPO_ROOT") {
			t.Fatalf("stderr = %q, want actionable hint", stderr.String())
		}
	})

	t.Run("inspected repo makefile is never the root", func(t *testing.T) {
		trusted, _ := newCLIRepoWithFiles(t, map[string]string{
			"Makefile": "print-check-targets:\n\t@echo \"trusted-only\"\n",
		})
		inspected, _ := newCLIRepoWithFiles(t, map[string]string{
			"Makefile": "print-check-targets:\n\t@echo \"untrusted-only\"\n",
		})
		if err := os.WriteFile(filepath.Join(inspected, "unknown.txt"), []byte("x\n"), 0o600); err != nil {
			t.Fatalf("write unknown: %v", err)
		}

		t.Run("explicit make root", func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			status := run(
				[]string{"changed-targets", "--repo", inspected, "--make-root", trusted, "local"},
				&stdout,
				&stderr,
				envValues(map[string]string{"DEVTOOL_REPO_ROOT": inspected}),
			)
			if status != 0 {
				t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
			}
			if stdout.String() != "trusted-only\n" {
				t.Fatalf("stdout = %q, want trusted-only", stdout.String())
			}
		})

		t.Run("working directory is not a make root", func(t *testing.T) {
			t.Chdir(trusted)
			var stdout, stderr bytes.Buffer
			status := run(
				[]string{"changed-targets", "--repo", inspected, "local"},
				&stdout,
				&stderr,
				envValues(map[string]string{"DEVTOOL_REPO_ROOT": ""}),
			)
			if status != 2 {
				t.Fatalf("status = %d, want 2", status)
			}
			if stdout.String() != "" {
				t.Fatalf("stdout = %q, want empty", stdout.String())
			}
		})
	})

	t.Run("unreadable target list", func(t *testing.T) {
		repo := newCLIRepo(t)
		emptyRoot := t.TempDir()
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-targets", "--repo", repo, "local"},
			&stdout,
			&stderr,
			envValues(map[string]string{"DEVTOOL_REPO_ROOT": emptyRoot}),
		)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		want := "changed-targets: cannot read CHECK_TARGETS from " + filepath.Join(emptyRoot, "Makefile") + "\n"
		if stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
	})

	t.Run("unresolvable base selects all", func(t *testing.T) {
		repo, _ := newCLIRepoWithFiles(t, map[string]string{"Makefile": integrationMakefile})
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-targets", "--repo", repo, "--base", "no-such-ref", "branch"},
			&stdout,
			&stderr,
			envValues(map[string]string{"DEVTOOL_REPO_ROOT": repo}),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		want := "compile-all\ndocs-linkcheck\nlint\ntest\nvalidate-fmt\n"
		if stdout.String() != want {
			t.Fatalf("stdout = %q, want %q", stdout.String(), want)
		}
		if stderr.String() != "changed-files: cannot resolve base ref: no-such-ref\n" {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("bare repository with explicit root selects all", func(t *testing.T) {
		repo := t.TempDir()
		if _, err := git.PlainInit(repo, true); err != nil {
			t.Fatalf("init bare repo: %v", err)
		}
		if err := os.WriteFile(filepath.Join(repo, "Makefile"), []byte(integrationMakefile), 0o600); err != nil {
			t.Fatalf("write Makefile: %v", err)
		}
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-targets", "--repo", repo, "--make-root", repo, "local"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		want := "compile-all\ndocs-linkcheck\nlint\ntest\nvalidate-fmt\n"
		if stdout.String() != want {
			t.Fatalf("stdout = %q, want %q", stdout.String(), want)
		}
	})

	t.Run("propagates git failure", func(t *testing.T) {
		repo, _ := newCLIRepoWithFiles(t, map[string]string{"Makefile": integrationMakefile})
		corruptCLIIndex(t, repo)
		var stdout, stderr bytes.Buffer
		status := run(
			[]string{"changed-targets", "--repo", repo, "--make-root", repo, "local"},
			&stdout,
			&stderr,
			envMap(),
		)
		if status != 128 {
			t.Fatalf("status = %d, want 128; stderr: %s", status, stderr.String())
		}
	})
}

func TestIntegrationReleaseBranch(t *testing.T) {
	isolateGitEnvironment(t)

	t.Run("defaults to working directory", func(t *testing.T) {
		repo, hash := newCLIRepoWithHash(t)
		setCLIRef(t, repo, "refs/heads/release/0.1", hash)
		t.Chdir(repo)
		var stdout, stderr bytes.Buffer
		status := run([]string{"release-branch"}, &stdout, &stderr, envMap())
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr: %s", status, stderr.String())
		}
		want := "0 1 refs/heads/release/0.1 release/0.1\n"
		if stdout.String() != want {
			t.Fatalf("stdout = %q, want %q", stdout.String(), want)
		}
	})

	t.Run("reports git failure", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing")
		var stdout, stderr bytes.Buffer
		status := run([]string{"release-branch", "--repo", missing}, &stdout, &stderr, envMap())
		if status != 128 {
			t.Fatalf("status = %d, want 128", status)
		}
		if !strings.Contains(stderr.String(), "fatal:") || !strings.Contains(stderr.String(), "cannot change to") {
			t.Fatalf("stderr = %q, want git stderr", stderr.String())
		}
	})

	t.Run("no branch", func(t *testing.T) {
		repo := newCLIRepo(t)
		var stdout, stderr bytes.Buffer
		status := run([]string{"release-branch", "--repo", repo}, &stdout, &stderr, envMap())
		if status != 1 {
			t.Fatalf("status = %d, want 1; stderr: %s", status, stderr.String())
		}
		if stdout.String() != "" {
			t.Fatalf("stdout = %q, want empty", stdout.String())
		}
	})

	t.Run("remote wins tie", func(t *testing.T) {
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
	})
}

func newCLIRepo(t *testing.T) string {
	t.Helper()
	repo, _ := newCLIRepoWithHash(t)
	return repo
}

func newCLIRepoWithHash(t *testing.T) (string, plumbing.Hash) {
	t.Helper()
	return newCLIRepoWithFiles(t, map[string]string{"base.txt": "base\n"})
}

func newCLIRepoWithFiles(t *testing.T, files map[string]string) (string, plumbing.Hash) {
	t.Helper()
	dir, repo := initCLIRepo(t)
	worktree, err := repo.Worktree()
	if err != nil {
		t.Fatalf("worktree: %v", err)
	}
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(name), err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	if err := worktree.AddWithOptions(&git.AddOptions{All: true}); err != nil {
		t.Fatalf("stage: %v", err)
	}
	hash, err := worktree.Commit("base", &git.CommitOptions{
		Author: &object.Signature{Name: "Test", Email: "test@example.com"},
	})
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	return dir, hash
}

func newCLIUnbornRepo(t *testing.T) string {
	t.Helper()
	dir, _ := initCLIRepo(t)
	return dir
}

func initCLIRepo(t *testing.T) (string, *git.Repository) {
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
	return dir, repo
}

func corruptCLIIndex(t *testing.T, repo string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, ".git", "index"), []byte("garbage"), 0o600); err != nil {
		t.Fatalf("corrupt index: %v", err)
	}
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
