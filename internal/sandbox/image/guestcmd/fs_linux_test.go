//go:build linux

package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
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
	if diff := cmp.Diff([]string{"file", "link"}, entries); diff != "" {
		t.Errorf("entry chowns = %v, want %v (-want +got):\n%s", entries, []string{"file", "link"}, diff)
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
	if diff := cmp.Diff([]string{"dangling"}, names, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("entry chowns = %v, want dangling symlink only (-want +got):\n%s", names, diff)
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

type openAtCall struct {
	dirFD int
	name  string
	flags int
	mode  uint32
}

type fchownAtCall struct {
	dirFD int
	name  string
	uid   int
	gid   int
	flags int
}

func stubOpenSeams(
	t *testing.T,
	onOpen func(dirfd int, name string, flags int, mode uint32) (int, error),
) *[]openAtCall {
	t.Helper()
	originalOpen, originalClose := openAt, closeFD
	t.Cleanup(func() { openAt, closeFD = originalOpen, originalClose })
	calls := &[]openAtCall{}
	openAt = func(dirfd int, name string, flags int, mode uint32) (int, error) {
		*calls = append(*calls, openAtCall{dirFD: dirfd, name: name, flags: flags, mode: mode})
		return onOpen(dirfd, name, flags, mode)
	}
	closeFD = func(int) error { return nil }
	return calls
}

func TestLinuxAtConstants(t *testing.T) {
	if atFDCWD != -100 {
		t.Errorf("atFDCWD = %d, want -100", atFDCWD)
	}
	if atSymlinkNofollow != 0x100 {
		t.Errorf("atSymlinkNofollow = %#x, want 0x100", atSymlinkNofollow)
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

	t.Run("root path returns anchor descriptor", func(t *testing.T) {
		calls := stubOpenSeams(t, func(int, string, int, uint32) (int, error) { return 42, nil })
		dirFD, name, err := openParentDir("/")
		if err != nil || dirFD != 42 || name != "." {
			t.Fatalf("openParentDir(/) = (%d, %q, %v), want (42, ., nil)", dirFD, name, err)
		}
		if len(*calls) != 1 {
			t.Errorf("open calls = %+v, want one anchor open", *calls)
		}
	})

	t.Run("anchor open error", func(t *testing.T) {
		original := openAt
		t.Cleanup(func() { openAt = original })
		sentinel := errors.New("anchor open boom")
		openAt = func(int, string, int, uint32) (int, error) { return -1, sentinel }
		dirFD, name, err := openParentDir("relative")
		if !errors.Is(err, sentinel) {
			t.Fatalf("openParentDir error = %v, want anchor open error", err)
		}
		if dirFD != -1 || name != "" {
			t.Errorf("openParentDir error result = (%d, %q), want (-1, empty)", dirFD, name)
		}
	})

	t.Run("intermediate open error", func(t *testing.T) {
		sentinel := errors.New("intermediate open boom")
		nextFD := 30
		calls := stubOpenSeams(t, func(_ int, name string, _ int, _ uint32) (int, error) {
			if name == "b" {
				return -1, sentinel
			}
			fd := nextFD
			nextFD++
			return fd, nil
		})
		dirFD, name, err := openParentDir("/a/b/c")
		if !errors.Is(err, sentinel) {
			t.Fatalf("openParentDir error = %v, want intermediate open error", err)
		}
		if dirFD != -1 || name != "" {
			t.Errorf("openParentDir error result = (%d, %q), want (-1, empty)", dirFD, name)
		}
		if len(*calls) != 3 {
			t.Errorf("open calls = %+v, want anchor, a, and b attempts", *calls)
		}
	})
}

func TestChownRecursiveTraversesSearchOnlyAncestors(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory read-permission checks")
	}
	ancestor := filepath.Join(t.TempDir(), "ancestor")
	target := filepath.Join(ancestor, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ancestor, 0o311); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(ancestor, 0o755) })
	stubLinuxChownSeams(t,
		func(int, int, int) error { return nil },
		func(int, string, int, int, int) error { return nil },
	)
	if err := chownTree(123, 456, true, target); err != nil {
		t.Fatalf("chownTree through search-only ancestor error = %v, want nil", err)
	}
}

func TestOpenParentDirPinsFlagsAndCleansComponents(t *testing.T) {
	t.Run("nested absolute path", func(t *testing.T) {
		nextFD := 10
		calls := stubOpenSeams(t, func(int, string, int, uint32) (int, error) {
			fd := nextFD
			nextFD++
			return fd, nil
		})
		dirFD, name, err := openParentDir("/a/b/c")
		if err != nil || dirFD != 12 || name != "c" {
			t.Fatalf("openParentDir(/a/b/c) = (%d, %q, %v), want (12, c, nil)", dirFD, name, err)
		}
		if len(*calls) != 3 {
			t.Fatalf("open calls = %+v, want anchor and two parents", *calls)
		}
		anchorFlags := oPath | syscall.O_DIRECTORY | syscall.O_CLOEXEC
		if got := (*calls)[0]; got.dirFD != -100 || got.name != "/" || got.flags != anchorFlags || got.mode != 0 {
			t.Errorf("anchor open = %+v, want dirfd -100, name /, flags %#x, mode 0", got, anchorFlags)
		}
		loopFlags := oPath | syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
		for index, wantName := range []string{"a", "b"} {
			got := (*calls)[index+1]
			if got.dirFD != 10+index || got.name != wantName || got.flags != loopFlags || got.mode != 0 {
				t.Errorf(
					"open %d = %+v, want dirfd %d, name %s, flags %#x, mode 0",
					index+1, got, 10+index, wantName, loopFlags,
				)
			}
		}
	})

	t.Run("dot component is skipped", func(t *testing.T) {
		nextFD := 20
		calls := stubOpenSeams(t, func(int, string, int, uint32) (int, error) {
			fd := nextFD
			nextFD++
			return fd, nil
		})
		dirFD, name, err := openParentDir("/a/./b")
		if err != nil || dirFD != 21 || name != "b" {
			t.Fatalf("openParentDir(/a/./b) = (%d, %q, %v), want (21, b, nil)", dirFD, name, err)
		}
		if len(*calls) != 2 {
			t.Fatalf("open calls = %+v, want anchor and a only", *calls)
		}
		if (*calls)[1].name != "a" {
			t.Errorf("parent open name = %q, want a", (*calls)[1].name)
		}
	})
}

func TestChownTreeRecursivePropagatesOpenParentDirError(t *testing.T) {
	sentinel := errors.New("parent open boom")
	var calls *[]openAtCall
	calls = stubOpenSeams(t, func(_ int, _ string, _ int, _ uint32) (int, error) {
		if len(*calls) == 1 {
			return -1, sentinel
		}
		return -1, errors.New("unexpected entry open")
	})
	err := chownTreeRecursive(123, 456, "/a/b")
	if !errors.Is(err, sentinel) {
		t.Fatalf("chownTreeRecursive error = %v, want parent open error", err)
	}
	if len(*calls) != 1 {
		t.Errorf("open calls = %d, want only the parent open attempt", len(*calls))
	}
}

func TestChownEntryPinsOpenFlagsAndFallsBackOnlyForFilesAndSymlinks(t *testing.T) {
	openFlags := syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
	for _, tc := range []struct {
		name         string
		openErr      error
		wantFallback bool
	}{
		{name: "symlink", openErr: syscall.ELOOP, wantFallback: true},
		{name: "non-directory", openErr: syscall.ENOTDIR, wantFallback: true},
		{name: "other error", openErr: syscall.ENOENT, wantFallback: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			originalFile, originalAt := fchownFile, fchownAt
			t.Cleanup(func() { fchownFile, fchownAt = originalFile, originalAt })
			var openCalls []openAtCall
			originalOpen, originalClose := openAt, closeFD
			t.Cleanup(func() { openAt, closeFD = originalOpen, originalClose })
			openAt = func(dirfd int, name string, flags int, mode uint32) (int, error) {
				openCalls = append(openCalls, openAtCall{dirFD: dirfd, name: name, flags: flags, mode: mode})
				return -1, tc.openErr
			}
			closeFD = func(int) error { return nil }
			fchownFile = func(int, int, int) error {
				t.Error("fchownFile called without an open directory")
				return nil
			}
			var atCalls []fchownAtCall
			fchownAt = func(dirfd int, name string, uid, gid, flags int) error {
				atCalls = append(atCalls, fchownAtCall{dirFD: dirfd, name: name, uid: uid, gid: gid, flags: flags})
				return nil
			}

			err := chownEntry(7, "entry", 123, 456)
			if len(openCalls) != 1 {
				t.Fatalf("open calls = %+v, want one entry open", openCalls)
			}
			if got := openCalls[0]; got.dirFD != 7 || got.name != "entry" || got.flags != openFlags || got.mode != 0 {
				t.Errorf("entry open = %+v, want dirfd 7, name entry, flags %#x, mode 0", got, openFlags)
			}
			if !tc.wantFallback {
				if !errors.Is(err, tc.openErr) {
					t.Fatalf("chownEntry error = %v, want %v", err, tc.openErr)
				}
				if len(atCalls) != 0 {
					t.Errorf("fchownAt calls = %+v, want none", atCalls)
				}
				return
			}
			if err != nil {
				t.Fatalf("chownEntry error = %v, want nil fallback", err)
			}
			if len(atCalls) != 1 ||
				atCalls[0] != (fchownAtCall{dirFD: 7, name: "entry", uid: 123, gid: 456, flags: 0x100}) {
				t.Errorf("fchownAt calls = %+v, want one no-follow chown", atCalls)
			}
		})
	}
}

type namedDirEntry string

func (e namedDirEntry) Name() string             { return string(e) }
func (namedDirEntry) IsDir() bool                { return false }
func (namedDirEntry) Type() fs.FileMode          { return 0 }
func (namedDirEntry) Info() (fs.FileInfo, error) { return nil, fs.ErrNotExist }

func TestEntryNameLessIsStrict(t *testing.T) {
	if !entryNameLess(namedDirEntry("a"), namedDirEntry("b")) {
		t.Error("entryNameLess(a, b) = false, want true")
	}
	if entryNameLess(namedDirEntry("b"), namedDirEntry("a")) {
		t.Error("entryNameLess(b, a) = true, want false")
	}
	if entryNameLess(namedDirEntry("a"), namedDirEntry("a")) {
		t.Error("entryNameLess(a, a) = true, want false for equal names")
	}
}

func TestSortEntriesByNameOrdersAscending(t *testing.T) {
	for _, order := range [][]string{
		{"a", "b", "c"},
		{"c", "a", "b"},
		{"b", "c", "a"},
	} {
		entries := make([]os.DirEntry, len(order))
		for index, name := range order {
			entries[index] = namedDirEntry(name)
		}
		sortEntriesByName(entries)
		got := make([]string, len(entries))
		for index, entry := range entries {
			got[index] = entry.Name()
		}
		if diff := cmp.Diff([]string{"a", "b", "c"}, got); diff != "" {
			t.Errorf("sortEntriesByName(%v) = %v, want %v (-want +got):\n%s", order, got, []string{"a", "b", "c"}, diff)
		}
	}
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
		if diff := cmp.Diff([]string{"a", "b"}, attempts, cmpopts.EquateEmpty()); diff != "" {
			t.Errorf("attempts = %v, want both children (-want +got):\n%s", attempts, diff)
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
