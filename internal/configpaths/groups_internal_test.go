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

func TestDiscoverGroupConfigDirsRejectsMissingOrNonDirectoryConfig(t *testing.T) {
	t.Run("missing config dir", func(t *testing.T) {
		home := canonicalTestDir(t, t.TempDir())
		root := filepath.Join(home, "group", "proj")
		mustMkdirAll(t, root)

		if got := discoverGroupConfigDirs(root, home); len(got) != 0 {
			t.Errorf("discoverGroupConfigDirs() = %v, want none without .agents-sandbox", got)
		}
	})

	t.Run("regular file .agents-sandbox", func(t *testing.T) {
		home := canonicalTestDir(t, t.TempDir())
		group := filepath.Join(home, "group")
		root := filepath.Join(group, "proj")
		mustMkdirAll(t, group)
		mustMkdirAll(t, root)
		if err := os.WriteFile(filepath.Join(group, ProjectConfigDir), []byte("not a dir"), 0o600); err != nil {
			t.Fatalf("write .agents-sandbox: %v", err)
		}

		if got := discoverGroupConfigDirs(root, home); len(got) != 0 {
			t.Errorf("discoverGroupConfigDirs() = %v, want none for a regular file", got)
		}
	})

	t.Run("symlink resolving to home itself", func(t *testing.T) {
		home := canonicalTestDir(t, t.TempDir())
		group := filepath.Join(home, "group")
		root := filepath.Join(group, "proj")
		mustMkdirAll(t, group)
		mustMkdirAll(t, root)
		if err := os.Symlink(home, filepath.Join(group, ProjectConfigDir)); err != nil {
			t.Fatalf("symlink: %v", err)
		}

		if got := discoverGroupConfigDirs(root, home); len(got) != 0 {
			t.Errorf("discoverGroupConfigDirs() = %v, want none for a symlink to home", got)
		}
	})

	t.Run("symlink resolving to workspace root itself", func(t *testing.T) {
		home := canonicalTestDir(t, t.TempDir())
		group := filepath.Join(home, "group")
		root := filepath.Join(group, "proj")
		mustMkdirAll(t, group)
		mustMkdirAll(t, root)
		if err := os.Symlink(root, filepath.Join(group, ProjectConfigDir)); err != nil {
			t.Fatalf("symlink: %v", err)
		}

		if got := discoverGroupConfigDirs(root, home); len(got) != 0 {
			t.Errorf("discoverGroupConfigDirs() = %v, want none for a symlink to the workspace root", got)
		}
	})

	t.Run("git marker at home itself", func(t *testing.T) {
		home := canonicalTestDir(t, t.TempDir())
		group := filepath.Join(home, "group")
		root := filepath.Join(group, "proj")
		mustMkdirAll(t, filepath.Join(group, ProjectConfigDir))
		mustMkdirAll(t, root)
		mustMkdirAll(t, filepath.Join(home, ".git"))

		if got := discoverGroupConfigDirs(root, home); len(got) != 0 {
			t.Errorf("discoverGroupConfigDirs() = %v, want none under a home git marker", got)
		}
	})
}

func TestDiscoverGroupConfigDirsAcceptsCanonicalPathsAndCaches(t *testing.T) {
	if got, ok := canonicalGroupPath(""); ok || got != "" {
		t.Errorf("canonicalGroupPath(\"\") = (%q, %v), want empty failure", got, ok)
	}
	missing := filepath.Join(t.TempDir(), "missing")
	if got, ok := canonicalGroupPath(missing); ok || got != "" {
		t.Errorf("canonicalGroupPath(missing) = (%q, %v), want empty failure", got, ok)
	}

	home := canonicalTestDir(t, t.TempDir())
	group := filepath.Join(home, "group")
	root := filepath.Join(group, "proj")
	configDir := filepath.Join(group, ProjectConfigDir)
	mustMkdirAll(t, configDir)
	mustMkdirAll(t, root)
	if got := discoverGroupConfigDirs("", home); len(got) != 0 {
		t.Errorf("discoverGroupConfigDirs(\"\", home) = %v, want none", got)
	}
	if got := discoverGroupConfigDirs(root, ""); len(got) != 0 {
		t.Errorf("discoverGroupConfigDirs(root, \"\") = %v, want none", got)
	}

	want := []string{configDir}
	if got := discoverGroupConfigDirs(root, home); !reflect.DeepEqual(got, want) {
		t.Fatalf("discoverGroupConfigDirs() = %v, want %v", got, want)
	}
	if err := os.RemoveAll(configDir); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}
	if got := discoverGroupConfigDirs(root, home); !reflect.DeepEqual(got, want) {
		t.Errorf("cached discoverGroupConfigDirs() = %v, want previous result %v", got, want)
	}
}

func TestPathWithinEdgeCases(t *testing.T) {
	for _, test := range []struct {
		parent, child string
		want          bool
	}{
		{"/home/user", "/home/user", true},
		{"/home/user", "/home/user/proj", true},
		{"/home/user/", "/home/user/proj", true},
		{"/home/user", "/home/user2", false},
		{"", "", false},
		{"", "/home/user", false},
	} {
		if got := pathWithin(test.parent, test.child); got != test.want {
			t.Errorf("pathWithin(%q, %q) = %v, want %v", test.parent, test.child, got, test.want)
		}
	}
}

func TestIsBareGitDirMarkerEdges(t *testing.T) {
	for _, test := range []struct {
		name  string
		build func(*testing.T, string)
		want  bool
	}{
		{"valid bare git dir", func(t *testing.T, dir string) { mustWriteBareGitDir(t, dir) }, true},
		{"missing head", func(t *testing.T, dir string) {
			mustMkdirAll(t, filepath.Join(dir, "objects"))
			mustMkdirAll(t, filepath.Join(dir, "refs"))
		}, false},
		{"head is directory", func(t *testing.T, dir string) {
			mustMkdirAll(t, filepath.Join(dir, "objects"))
			mustMkdirAll(t, filepath.Join(dir, "refs"))
			mustMkdirAll(t, filepath.Join(dir, "HEAD"))
		}, false},
		{"missing objects", func(t *testing.T, dir string) {
			mustMkdirAll(t, filepath.Join(dir, "refs"))
			if err := os.WriteFile(filepath.Join(dir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
				t.Fatalf("write HEAD: %v", err)
			}
		}, false},
		{"objects is file", func(t *testing.T, dir string) {
			mustMkdirAll(t, filepath.Join(dir, "refs"))
			if err := os.WriteFile(filepath.Join(dir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
				t.Fatalf("write HEAD: %v", err)
			}
			if err := os.WriteFile(filepath.Join(dir, "objects"), []byte("x"), 0o600); err != nil {
				t.Fatalf("write objects: %v", err)
			}
		}, false},
		{"missing refs", func(t *testing.T, dir string) {
			mustMkdirAll(t, filepath.Join(dir, "objects"))
			if err := os.WriteFile(filepath.Join(dir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
				t.Fatalf("write HEAD: %v", err)
			}
		}, false},
		{"refs is file", func(t *testing.T, dir string) {
			mustMkdirAll(t, filepath.Join(dir, "objects"))
			if err := os.WriteFile(filepath.Join(dir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
				t.Fatalf("write HEAD: %v", err)
			}
			if err := os.WriteFile(filepath.Join(dir, "refs"), []byte("x"), 0o600); err != nil {
				t.Fatalf("write refs: %v", err)
			}
		}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			test.build(t, dir)
			if got := isBareGitDirMarker(dir); got != test.want {
				t.Errorf("isBareGitDirMarker() = %v, want %v", got, test.want)
			}
		})
	}
}
