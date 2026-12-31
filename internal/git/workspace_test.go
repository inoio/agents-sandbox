package git

import (
	"os"
	"path/filepath"
	"testing"
)

// TestWithinSeparatorBoundary pins the separator-aware prefix check: a sibling
// whose name merely starts with the parent's must not count as inside it.
func TestWithinSeparatorBoundary(t *testing.T) {
	base := t.TempDir()
	parent := filepath.Join(base, "b")
	sibling := filepath.Join(base, "bc")
	for _, dir := range []string{parent, sibling} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if !within(parent, parent) {
		t.Error("a path must be within itself")
	}
	if !within(parent, filepath.Join(parent, "c")) {
		t.Error("a child is within its parent")
	}
	if within(parent, sibling) {
		t.Error("a sibling sharing the parent's name prefix is not within it")
	}
	if within(filepath.Join(parent, "c"), parent) {
		t.Error("the parent is not within its descendant")
	}
	if !within("a/b", "a/b/c") {
		t.Error("relative a/b/c is within a/b")
	}
	if within("a/b", "a/bc") {
		t.Error("relative a/bc is not within a/b")
	}
}

// TestWithinComparesExistingComponentsByFilesystemIdentity pins that a
// differently-spelled alias of an existing directory still counts as the same
// path, while unresolved components stay lexical.
func TestWithinComparesExistingComponentsByFilesystemIdentity(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	realDir := filepath.Join(base, "Upper")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(base, "alias")
	if err := os.Symlink(realDir, alias); err != nil {
		t.Fatal(err)
	}
	if !within(realDir, filepath.Join(alias, "missing", "child")) {
		t.Error("within(realdir, alias/missing/child) = false, want true by filesystem identity")
	}
	if !within(alias, realDir) {
		t.Error("within(alias, realdir) = false, want true by filesystem identity")
	}
	if within(filepath.Join(base, "Missing"), filepath.Join(base, "missing", "child")) {
		t.Error("within(Missing, missing/child) = true, want lexically distinct unresolved paths rejected")
	}
	if !within(filepath.Join(base, "Missing"), filepath.Join(base, "Missing", "child")) {
		t.Error("within(Missing, Missing/child) = false, want lexical descendant match")
	}
}

// TestIsNamedBareGitDirRequiresBareConfig pins the final isBare check: a
// directory under a name other than ".git" that holds a HEAD file is still not a
// bare git dir unless its config says core.bare = true. A stray "config" with
// core.bare = false (or no config at all) must not pass as a repository.
func TestIsNamedBareGitDirRequiresBareConfig(t *testing.T) {
	base := mustResolvePath(t, t.TempDir())
	writeHead := func(dir string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("MkdirAll(%s): %v", dir, err)
		}
		if err := os.WriteFile(filepath.Join(dir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
			t.Fatalf("WriteFile(HEAD): %v", err)
		}
	}

	t.Run("HEAD file without a config", func(t *testing.T) {
		dir := filepath.Join(base, "head-only")
		writeHead(dir)
		if isNamedBareGitDir(dir) {
			t.Errorf("isNamedBareGitDir(%q) = true, want false without a bare config", dir)
		}
	})

	t.Run("HEAD file with core.bare = false", func(t *testing.T) {
		dir := filepath.Join(base, "non-bare-config")
		writeHead(dir)
		if err := os.WriteFile(filepath.Join(dir, "config"), []byte("[core]\n\tbare = false\n"), 0o644); err != nil {
			t.Fatalf("WriteFile(config): %v", err)
		}
		if isNamedBareGitDir(dir) {
			t.Errorf("isNamedBareGitDir(%q) = true, want false for core.bare = false", dir)
		}
	})
}

func TestHasCheckoutChild(t *testing.T) {
	t.Run("child with .git directory", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "repo", ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		if !HasCheckoutChild(root) {
			t.Error("HasCheckoutChild() = false, want true for child with .git dir")
		}
	})
	t.Run("child with .git file", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "repo"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "repo", ".git"), []byte("gitdir: /elsewhere\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if !HasCheckoutChild(root) {
			t.Error("HasCheckoutChild() = false, want true for child with .git file")
		}
	})
	t.Run("child named bare git dir", func(t *testing.T) {
		root := t.TempDir()
		bare := filepath.Join(root, "repo.git")
		if err := os.MkdirAll(bare, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bare, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bare, "config"), []byte("[core]\n\tbare = true\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if !HasCheckoutChild(root) {
			t.Error("HasCheckoutChild() = false, want true for child named bare git dir")
		}
	})
	t.Run("no checkout child", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "notes"), 0o755); err != nil {
			t.Fatal(err)
		}
		if HasCheckoutChild(root) {
			t.Error("HasCheckoutChild() = true, want false with no checkout child")
		}
	})
	t.Run("broken symlink and file entries are skipped", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(root, "missing"), filepath.Join(root, "broken")); err != nil {
			t.Fatal(err)
		}
		if HasCheckoutChild(root) {
			t.Error("HasCheckoutChild() = true, want false for file and broken symlink")
		}
	})
	t.Run("unreadable directory", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing")
		if HasCheckoutChild(missing) {
			t.Error("HasCheckoutChild(missing) = true, want false")
		}
	})
	t.Run("regular file", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "file.txt")
		if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if HasCheckoutChild(file) {
			t.Error("HasCheckoutChild(file) = true, want false")
		}
	})
	t.Run("symlink to external checkout is ignored", func(t *testing.T) {
		root := mustResolvePath(t, t.TempDir())
		external := mustResolvePath(t, t.TempDir())
		if err := os.MkdirAll(filepath.Join(external, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(external, filepath.Join(root, "external-link")); err != nil {
			t.Fatal(err)
		}
		if HasCheckoutChild(root) {
			t.Error("HasCheckoutChild() = true, want false for symlink to checkout outside dir")
		}
	})
	t.Run("symlink to checkout inside dir is detected", func(t *testing.T) {
		root := mustResolvePath(t, t.TempDir())
		target := filepath.Join(root, "nested", "repo")
		if err := os.MkdirAll(filepath.Join(target, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(root, "repo-link")); err != nil {
			t.Fatal(err)
		}
		if !HasCheckoutChild(root) {
			t.Error("HasCheckoutChild() = false, want true for symlink to checkout inside dir")
		}
	})
}
