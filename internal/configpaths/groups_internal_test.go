package configpaths

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestDiscoverGroupConfigDirsOrdersNestedOuterToInner(t *testing.T) {
	home := canonicalTestDir(t, t.TempDir())
	outer := filepath.Join(home, "projects")
	inner := filepath.Join(outer, "group")
	root := filepath.Join(inner, "proj")
	mustMkdirAll(t, filepath.Join(outer, ProjectConfigDir))
	mustMkdirAll(t, filepath.Join(inner, ProjectConfigDir))
	mustMkdirAll(t, root)

	got := discoverGroupConfigDirs(root, home)
	want := []string{
		filepath.Join(outer, ProjectConfigDir),
		filepath.Join(inner, ProjectConfigDir),
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("discoverGroupConfigDirs() = %v, want %v", got, want)
	}
}

func TestDiscoverGroupConfigDirsRejectsBoundaries(t *testing.T) {
	t.Run("root outside home", func(t *testing.T) {
		home := canonicalTestDir(t, t.TempDir())
		outside := canonicalTestDir(t, t.TempDir())
		mustMkdirAll(t, filepath.Join(outside, "group", ProjectConfigDir))
		root := filepath.Join(outside, "group", "proj")
		mustMkdirAll(t, root)

		if got := discoverGroupConfigDirs(root, home); len(got) != 0 {
			t.Errorf("discoverGroupConfigDirs() = %v, want none for a root outside home", got)
		}
	})

	t.Run("home itself", func(t *testing.T) {
		home := canonicalTestDir(t, t.TempDir())
		mustMkdirAll(t, filepath.Join(home, ProjectConfigDir))
		root := filepath.Join(home, "proj")
		mustMkdirAll(t, root)

		if got := discoverGroupConfigDirs(root, home); len(got) != 0 {
			t.Errorf("discoverGroupConfigDirs() = %v, want none when $HOME has .agents-sandbox", got)
		}
	})

	t.Run("candidate has .git", func(t *testing.T) {
		home := canonicalTestDir(t, t.TempDir())
		group := filepath.Join(home, "group")
		mustMkdirAll(t, filepath.Join(group, ProjectConfigDir))
		mustMkdirAll(t, filepath.Join(group, ".git"))
		root := filepath.Join(group, "proj")
		mustMkdirAll(t, root)

		if got := discoverGroupConfigDirs(root, home); len(got) != 0 {
			t.Errorf("discoverGroupConfigDirs() = %v, want none for a git checkout root", got)
		}
	})

	t.Run("candidate lies inside an outer git checkout", func(t *testing.T) {
		home := canonicalTestDir(t, t.TempDir())
		outer := filepath.Join(home, "projects")
		mustMkdirAll(t, filepath.Join(outer, ".git"))
		nested := filepath.Join(outer, "group")
		mustMkdirAll(t, filepath.Join(nested, ProjectConfigDir))
		root := filepath.Join(nested, "proj")
		mustMkdirAll(t, root)

		if got := discoverGroupConfigDirs(root, home); len(got) != 0 {
			t.Errorf("discoverGroupConfigDirs() = %v, want none inside an outer git checkout", got)
		}
	})

	t.Run("bare git-dir ancestor", func(t *testing.T) {
		home := canonicalTestDir(t, t.TempDir())
		bare := filepath.Join(home, "bare")
		mustWriteBareGitDir(t, bare)
		group := filepath.Join(bare, "group")
		mustMkdirAll(t, filepath.Join(group, ProjectConfigDir))
		root := filepath.Join(group, "proj")
		mustMkdirAll(t, root)

		if got := discoverGroupConfigDirs(root, home); len(got) != 0 {
			t.Errorf("discoverGroupConfigDirs() = %v, want none under a bare git dir", got)
		}
	})

	t.Run("symlink into workspace root", func(t *testing.T) {
		home := canonicalTestDir(t, t.TempDir())
		group := filepath.Join(home, "group")
		root := filepath.Join(group, "proj")
		target := filepath.Join(root, "shared-config")
		mustMkdirAll(t, target)
		mustMkdirAll(t, group)
		if err := os.Symlink(target, filepath.Join(group, ProjectConfigDir)); err != nil {
			t.Fatalf("symlink: %v", err)
		}

		if got := discoverGroupConfigDirs(root, home); len(got) != 0 {
			t.Errorf("discoverGroupConfigDirs() = %v, want none for a symlink into the workspace root", got)
		}
	})

	t.Run("symlink escaping home", func(t *testing.T) {
		home := canonicalTestDir(t, t.TempDir())
		outside := canonicalTestDir(t, t.TempDir())
		group := filepath.Join(home, "group")
		mustMkdirAll(t, group)
		if err := os.Symlink(outside, filepath.Join(group, ProjectConfigDir)); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		root := filepath.Join(group, "proj")
		mustMkdirAll(t, root)

		if got := discoverGroupConfigDirs(root, home); len(got) != 0 {
			t.Errorf("discoverGroupConfigDirs() = %v, want none for a symlink escaping home", got)
		}
	})
}

func TestDiscoverGroupConfigDirsIgnoresWorkspaceRootConfig(t *testing.T) {
	home := canonicalTestDir(t, t.TempDir())
	group := filepath.Join(home, "group")
	root := filepath.Join(group, "myproject")
	mustMkdirAll(t, filepath.Join(group, ProjectConfigDir))
	mustWriteBareGitDir(t, root)

	got := discoverGroupConfigDirs(root, home)
	want := []string{filepath.Join(group, ProjectConfigDir)}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("discoverGroupConfigDirs() = %v, want %v (the workspace root is never a group)", got, want)
	}
}

func TestDiscoverGroupConfigDirsReturnsCanonicalConfigDir(t *testing.T) {
	home := canonicalTestDir(t, t.TempDir())
	group := filepath.Join(home, "group")
	shared := filepath.Join(home, "shared-config")
	mustMkdirAll(t, shared)
	mustMkdirAll(t, group)
	if err := os.Symlink(shared, filepath.Join(group, ProjectConfigDir)); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	root := filepath.Join(group, "proj")
	mustMkdirAll(t, root)

	got := discoverGroupConfigDirs(root, home)
	want := []string{shared}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("discoverGroupConfigDirs() = %v, want canonical %v", got, want)
	}
}

func TestWorkspaceRootUsesInstalledLocator(t *testing.T) {
	previous := GetWorkspaceRootLocator()
	t.Cleanup(func() { UseWorkspaceRootLocator(previous) })

	cwd := canonicalTestDir(t, t.TempDir())
	want := canonicalTestDir(t, t.TempDir())
	var gotCwd string
	UseWorkspaceRootLocator(func(got string) (string, bool) {
		gotCwd = got
		return want, true
	})
	t.Chdir(cwd)

	if got := NewRealConfigPaths().WorkspaceRoot(); got != want {
		t.Errorf("WorkspaceRoot() = %q, want %q", got, want)
	}
	if gotCwd != cwd {
		t.Errorf("locator cwd = %q, want %q", gotCwd, cwd)
	}
}

func TestWorkspaceRootDefaultLocatorReturnsCanonicalCWD(t *testing.T) {
	previous := GetWorkspaceRootLocator()
	t.Cleanup(func() { UseWorkspaceRootLocator(previous) })
	UseWorkspaceRootLocator(nil)

	physical := canonicalTestDir(t, t.TempDir())
	link := filepath.Join(canonicalTestDir(t, t.TempDir()), "link")
	if err := os.Symlink(physical, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	t.Chdir(physical)
	if got := NewRealConfigPaths().WorkspaceRoot(); got != physical {
		t.Errorf("WorkspaceRoot() = %q, want canonical %q", got, physical)
	}
	got, ok := GetWorkspaceRootLocator()(link)
	if !ok || got != physical {
		t.Errorf("default locator(%q) = (%q, %v), want (%q, true)", link, got, ok, physical)
	}
}

func TestWorkspaceRootFailedLocatorReturnsEmpty(t *testing.T) {
	previous := GetWorkspaceRootLocator()
	t.Cleanup(func() { UseWorkspaceRootLocator(previous) })
	UseWorkspaceRootLocator(func(string) (string, bool) { return "/ignored", false })
	t.Chdir(canonicalTestDir(t, t.TempDir()))

	if got := NewRealConfigPaths().WorkspaceRoot(); got != "" {
		t.Errorf("WorkspaceRoot() = %q, want empty when the locator reports failure", got)
	}
}

func canonicalTestDir(t *testing.T, dir string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", dir, err)
	}
	return resolved
}

func mustMkdirAll(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll(%q): %v", dir, err)
	}
}

func mustWriteBareGitDir(t *testing.T, dir string) {
	t.Helper()
	mustMkdirAll(t, filepath.Join(dir, "objects"))
	mustMkdirAll(t, filepath.Join(dir, "refs"))
	if err := os.WriteFile(filepath.Join(dir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatalf("write HEAD: %v", err)
	}
}
