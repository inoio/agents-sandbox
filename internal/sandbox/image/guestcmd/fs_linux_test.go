//go:build linux

package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"testing"
)

func stubLinuxChownSeams(
	t *testing.T,
	onFile func(fd, uid, gid int) error,
	onAt func(dirfd int, name string, uid, gid, flags int) error,
) {
	t.Helper()
	originalFile, originalAt := fchownFile, fchownAt
	t.Cleanup(func() { fchownFile, fchownAt = originalFile, originalAt })
	fchownFile = onFile
	fchownAt = onAt
}

func TestChownRecursiveWalksPinnedDescriptorsWithoutFollowingSymlinks(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(sub, "file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}

	var directories, entries []string
	stubLinuxChownSeams(t,
		func(_ int, _, _ int) error {
			directories = append(directories, "dir")
			return nil
		},
		func(_ int, name string, uid, gid, flags int) error {
			if uid != 123 || gid != 456 {
				t.Errorf("chown %q = %d:%d, want 123:456", name, uid, gid)
			}
			if flags != atSymlinkNofollow {
				t.Errorf("chown %q flags = %#x, want AT_SYMLINK_NOFOLLOW", name, flags)
			}
			entries = append(entries, name)
			return nil
		},
	)

	code, _, stderr := runFSForTest(t, "chown", "--recursive", "123:456", root)
	if code != exitOK || stderr != "" {
		t.Fatalf("recursive chown = (%d, %q), want success", code, stderr)
	}
	if len(directories) != 2 {
		t.Errorf("directory chowns = %d, want root and sub", len(directories))
	}
	sort.Strings(entries)
	if want := []string{"file", "link"}; !slices.Equal(entries, want) {
		t.Errorf("entry chowns = %v, want %v", entries, want)
	}
}

func TestChownRecursiveChangesDanglingSymlinkWithoutFollowing(t *testing.T) {
	root := t.TempDir()
	if err := os.Symlink(filepath.Join(root, "missing"), filepath.Join(root, "dangling")); err != nil {
		t.Fatal(err)
	}
	var names []string
	stubLinuxChownSeams(t,
		func(int, int, int) error { return nil },
		func(_ int, name string, _, _, _ int) error {
			names = append(names, name)
			return nil
		},
	)
	if err := chownTree(123, 456, true, root); err != nil {
		t.Fatalf("chownTree error = %v, want nil", err)
	}
	if !slices.Equal(names, []string{"dangling"}) {
		t.Errorf("entry chowns = %v, want dangling symlink only", names)
	}
}

func TestChownRecursiveRefusesSymlinkAncestor(t *testing.T) {
	realDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(realDir, "file"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(realDir, alias); err != nil {
		t.Fatal(err)
	}
	var calls int
	stubLinuxChownSeams(t,
		func(int, int, int) error { calls++; return nil },
		func(int, string, int, int, int) error { calls++; return nil },
	)
	err := chownTree(123, 456, true, filepath.Join(alias, "file"))
	if err == nil {
		t.Fatal("chownTree error = nil, want symlink ancestor refusal")
	}
	if calls != 0 {
		t.Errorf("chown calls = %d, want none through the symlink ancestor", calls)
	}
}

func TestOpenParentDirHandlesRootAndAnchorError(t *testing.T) {
	t.Run("root path uses dot", func(t *testing.T) {
		dirFD, name, err := openParentDir("/")
		if err != nil {
			t.Fatalf("openParentDir(/) error = %v", err)
		}
		defer func() { _ = closeFD(dirFD) }()
		if name != "." {
			t.Errorf("openParentDir(/) name = %q, want .", name)
		}
	})

	t.Run("anchor open error", func(t *testing.T) {
		original := openAt
		t.Cleanup(func() { openAt = original })
		sentinel := errors.New("anchor open boom")
		openAt = func(int, string, int, uint32) (int, error) { return -1, sentinel }
		if _, _, err := openParentDir("relative"); !errors.Is(err, sentinel) {
			t.Fatalf("openParentDir error = %v, want anchor open error", err)
		}
	})
}

func TestChownRecursiveReadDirError(t *testing.T) {
	stubLinuxChownSeams(t,
		func(fd, _, _ int) error { return syscall.Close(fd) },
		func(int, string, int, int, int) error { return nil },
	)
	if err := chownTree(1, 2, true, t.TempDir()); err == nil {
		t.Fatal("chownTree error = nil, want the read-dir error on a closed descriptor")
	}
}

func TestChownRecursiveFirstErrorCollectionAndErrors(t *testing.T) {
	t.Run("missing path", func(t *testing.T) {
		err := chownTree(123, 456, true, filepath.Join(t.TempDir(), "missing"))
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("chownTree error = %v, want not found", err)
		}
	})

	t.Run("root chown error", func(t *testing.T) {
		sentinel := errors.New("root chown boom")
		stubLinuxChownSeams(t,
			func(int, int, int) error { return sentinel },
			func(int, string, int, int, int) error { return nil },
		)
		if err := chownTree(1, 2, true, t.TempDir()); !errors.Is(err, sentinel) {
			t.Fatalf("chownTree error = %v, want root chown error", err)
		}
	})

	t.Run("child errors keep the first and continue", func(t *testing.T) {
		root := t.TempDir()
		for _, name := range []string{"a", "b"} {
			if err := os.WriteFile(filepath.Join(root, name), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		first := errors.New("first child boom")
		second := errors.New("second child boom")
		var attempts []string
		stubLinuxChownSeams(t,
			func(int, int, int) error { return nil },
			func(_ int, name string, _, _, _ int) error {
				attempts = append(attempts, name)
				switch name {
				case "a":
					return first
				case "b":
					return second
				default:
					return nil
				}
			},
		)
		err := chownTree(1, 2, true, root)
		if !errors.Is(err, first) || errors.Is(err, second) {
			t.Fatalf("chownTree error = %v, want first child error only", err)
		}
		if !slices.Equal(attempts, []string{"a", "b"}) {
			t.Errorf("attempts = %v, want both children", attempts)
		}
	})
}

func TestChownRecursiveHandlesTreesBeyondPathMax(t *testing.T) {
	root := t.TempDir()
	// Long components exceed PATH_MAX in a few dozen levels, so the walk's one
	// descriptor per level stays well below a typical RLIMIT_NOFILE of 1024.
	const (
		component       = "d"
		componentLength = 200
		depth           = 22
	)
	name := component + strings.Repeat("x", componentLength-len(component))
	dirFD, err := syscall.Open(root, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	for range depth {
		if err := syscall.Mkdirat(dirFD, name, 0o755); err != nil {
			_ = syscall.Close(dirFD)
			t.Fatal(err)
		}
		nextFD, openErr := syscall.Openat(
			dirFD,
			name,
			syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC,
			0,
		)
		_ = syscall.Close(dirFD)
		if openErr != nil {
			t.Fatal(openErr)
		}
		dirFD = nextFD
	}
	fileFD, err := syscall.Openat(dirFD, "file", syscall.O_CREAT|syscall.O_WRONLY|syscall.O_CLOEXEC, 0o644)
	_ = syscall.Close(dirFD)
	if err != nil {
		t.Fatal(err)
	}
	_ = syscall.Close(fileFD)

	var fileChowns, entryChowns int
	stubLinuxChownSeams(t,
		func(int, int, int) error {
			fileChowns++
			return nil
		},
		func(int, string, int, int, int) error {
			entryChowns++
			return nil
		},
	)
	if err := chownTree(123, 456, true, root); err != nil {
		t.Fatalf("chownTree on tree beyond PATH_MAX error = %v", err)
	}
	if fileChowns != depth+1 {
		t.Errorf("directory chowns = %d, want %d", fileChowns, depth+1)
	}
	if entryChowns != 1 {
		t.Errorf("entry chowns = %d, want the deepest file", entryChowns)
	}
	pathLength := len(root) + depth*(len(name)+1) + len("/file")
	if pathLength <= 4096 {
		t.Fatalf("test tree path length = %d, want beyond PATH_MAX", pathLength)
	}
}
