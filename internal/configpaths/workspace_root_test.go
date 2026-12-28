package configpaths

import (
	"os"
	"path/filepath"
	"testing"
)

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

func TestCanonicalWorkspaceRootRejectsUnresolvablePath(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	if got, ok := canonicalWorkspaceRoot(missing); ok || got != "" {
		t.Errorf("canonicalWorkspaceRoot(%q) = (%q, %v), want (\"\", false)", missing, got, ok)
	}
}

func TestLookupWorkspaceRootCachesTheLocatorResult(t *testing.T) {
	previous := GetWorkspaceRootLocator()
	t.Cleanup(func() { UseWorkspaceRootLocator(previous) })
	cwd := canonicalTestDir(t, t.TempDir())
	root := canonicalTestDir(t, t.TempDir())
	calls := 0
	UseWorkspaceRootLocator(func(string) (string, bool) {
		calls++
		return root, true
	})

	t.Chdir(cwd)
	for range 2 {
		if got := NewRealConfigPaths().WorkspaceRoot(); got != root {
			t.Errorf("WorkspaceRoot() = %q, want %q", got, root)
		}
	}
	if calls != 1 {
		t.Errorf("locator calls = %d, want 1 cached lookup", calls)
	}
}

func TestLookupWorkspaceRootCachesFailure(t *testing.T) {
	previous := GetWorkspaceRootLocator()
	t.Cleanup(func() { UseWorkspaceRootLocator(previous) })
	cwd := canonicalTestDir(t, t.TempDir())
	calls := 0
	UseWorkspaceRootLocator(func(string) (string, bool) {
		calls++
		return "/ignored", false
	})
	t.Chdir(cwd)

	for range 2 {
		if got := NewRealConfigPaths().WorkspaceRoot(); got != "" {
			t.Errorf("WorkspaceRoot() = %q, want empty failure", got)
		}
	}
	if calls != 1 {
		t.Errorf("locator calls = %d, want 1 cached failure", calls)
	}
}

func TestUseWorkspaceRootLocatorClearsWorkspaceRootCache(t *testing.T) {
	previous := GetWorkspaceRootLocator()
	t.Cleanup(func() { UseWorkspaceRootLocator(previous) })
	cwd := canonicalTestDir(t, t.TempDir())
	first := canonicalTestDir(t, t.TempDir())
	second := canonicalTestDir(t, t.TempDir())
	t.Chdir(cwd)

	UseWorkspaceRootLocator(func(string) (string, bool) { return first, true })
	if got := NewRealConfigPaths().WorkspaceRoot(); got != first {
		t.Fatalf("WorkspaceRoot() = %q, want %q", got, first)
	}
	UseWorkspaceRootLocator(func(string) (string, bool) { return second, true })
	if got := NewRealConfigPaths().WorkspaceRoot(); got != second {
		t.Errorf("WorkspaceRoot() after locator swap = %q, want %q", got, second)
	}
}

func TestUseWorkspaceRootLocatorClearsGroupDirCache(t *testing.T) {
	previous := GetWorkspaceRootLocator()
	t.Cleanup(func() { UseWorkspaceRootLocator(previous) })
	home := canonicalTestDir(t, t.TempDir())
	t.Setenv("HOME", home)
	root := filepath.Join(home, "group", "proj")
	mustMkdirAll(t, root)
	configDir := filepath.Join(home, "group", ProjectConfigDir)
	locator := func(string) (string, bool) { return root, true }
	t.Chdir(root)
	UseWorkspaceRootLocator(locator)
	paths := NewRealConfigPaths()

	if got := discoverGroupConfigDirs(root, home); len(got) != 0 {
		t.Fatalf("discoverGroupConfigDirs() = %v, want none before the group dir exists", got)
	}
	mustMkdirAll(t, configDir)
	UseWorkspaceRootLocator(locator)
	got := discoverGroupConfigDirs(root, home)
	if len(got) != 1 || got[0] != configDir {
		t.Errorf("discoverGroupConfigDirs() after cache reset = %v, want [%s]", got, configDir)
	}
	if scopes := ConfigScopesWithGroups(paths, ""); len(scopes) == 0 {
		t.Fatal("ConfigScopesWithGroups() omitted cleared group discovery")
	}
}

func TestCanonicalAndWorkspacePathsFailOnRemovedCWD(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.Remove(dir); err != nil {
		t.Skipf("cannot remove cwd: %v", err)
	}
	previous := GetWorkspaceRootLocator()
	t.Cleanup(func() { UseWorkspaceRootLocator(previous) })
	UseWorkspaceRootLocator(func(string) (string, bool) { return "/would-be-root", true })

	if got := NewRealConfigPaths().WorkspaceRoot(); got != "" {
		t.Errorf("WorkspaceRoot() = %q, want empty when the CWD cannot be read", got)
	}
	if got := canonicalGroupPath("relative"); got != "" {
		t.Errorf("canonicalGroupPath(relative) = %q, want empty failure", got)
	}
	if got, ok := canonicalWorkspaceRoot("relative"); ok || got != "" {
		t.Errorf("canonicalWorkspaceRoot(relative) = (%q, %v), want empty failure", got, ok)
	}
}
