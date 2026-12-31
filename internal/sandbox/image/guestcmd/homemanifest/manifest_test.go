package homemanifest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

func stubHomemanifestHook[T any](t *testing.T, hook *T, replacement T) {
	t.Helper()
	original := *hook
	*hook = replacement
	t.Cleanup(func() { *hook = original })
}

func unixTime(nanoseconds int64) time.Time {
	return time.Unix(0, nanoseconds)
}

func TestWalkRecordsFileDirSymlink(t *testing.T) {
	root := t.TempDir()

	fileContent := []byte("hello\n")
	filePath := filepath.Join(root, "a.txt")
	if err := os.WriteFile(filePath, fileContent, 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if err := os.Chmod(filePath, 0o640); err != nil {
		t.Fatalf("chmod file: %v", err)
	}
	mtime := int64(1_700_000_000_123_456_789)
	if err := os.Chtimes(filePath, unixTime(mtime), unixTime(mtime)); err != nil {
		t.Fatalf("chtimes file: %v", err)
	}

	dirPath := filepath.Join(root, "dir")
	if err := os.Mkdir(dirPath, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Chmod(dirPath, 0o750); err != nil {
		t.Fatalf("chmod dir: %v", err)
	}

	nestedContent := []byte{0x00, 0x01, 0xff}
	nestedPath := filepath.Join(dirPath, "b.bin")
	if err := os.WriteFile(nestedPath, nestedContent, 0o600); err != nil {
		t.Fatalf("write nested file: %v", err)
	}
	if err := os.Chmod(nestedPath, 0o600); err != nil {
		t.Fatalf("chmod nested file: %v", err)
	}
	nestedMtime := int64(1_600_000_000_000_000_001)
	if err := os.Chtimes(nestedPath, unixTime(nestedMtime), unixTime(nestedMtime)); err != nil {
		t.Fatalf("chtimes nested file: %v", err)
	}

	if err := os.Symlink("a.txt", filepath.Join(root, "link")); err != nil {
		t.Fatalf("symlink file: %v", err)
	}
	if err := os.Symlink("dir", filepath.Join(root, "dirlink")); err != nil {
		t.Fatalf("symlink dir: %v", err)
	}
	linkInfo, err := os.Lstat(filepath.Join(root, "link"))
	if err != nil {
		t.Fatalf("lstat link: %v", err)
	}
	dirlinkInfo, err := os.Lstat(filepath.Join(root, "dirlink"))
	if err != nil {
		t.Fatalf("lstat dirlink: %v", err)
	}

	manifest, err := Walk(root)
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}

	digest := func(content []byte) string {
		sum := sha256.Sum256(content)
		return hex.EncodeToString(sum[:])
	}
	want := Manifest{
		Version: 1,
		Entries: []Entry{
			{
				Path:          "a.txt",
				Kind:          KindFile,
				Mode:          0o640,
				Size:          int64(len(fileContent)),
				MtimeUnixNano: mtime,
				Digest:        digest(fileContent),
			},
			{
				Path: "dir",
				Kind: KindDir,
				Mode: 0o750,
			},
			{
				Path:          "dir/b.bin",
				Kind:          KindFile,
				Mode:          0o600,
				Size:          int64(len(nestedContent)),
				MtimeUnixNano: nestedMtime,
				Digest:        digest(nestedContent),
			},
			{
				Path:   "dirlink",
				Kind:   KindSymlink,
				Mode:   dirlinkInfo.Mode().Perm(),
				Target: "dir",
			},
			{
				Path:   "link",
				Kind:   KindSymlink,
				Mode:   linkInfo.Mode().Perm(),
				Target: "a.txt",
			},
		},
	}
	if !reflect.DeepEqual(manifest, want) {
		t.Fatalf("Walk() = %#v, want %#v", manifest, want)
	}
}

func TestWalkRejectsNonDirectoryRoot(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if _, err := Walk(file); err == nil {
		t.Fatal("Walk(file) succeeded, want error for non-directory root")
	}
	if _, err := Walk(filepath.Join(root, "missing")); err == nil {
		t.Fatal("Walk(missing) succeeded, want error")
	}
}

func TestEncodeIsCanonical(t *testing.T) {
	digest := strings.Repeat("ab", 32)
	manifest := Manifest{
		Version: 1,
		Entries: []Entry{
			{
				Path:          "b.txt",
				Kind:          KindFile,
				Mode:          0o644,
				Size:          3,
				MtimeUnixNano: 100,
				Digest:        digest,
			},
			{
				Path:   "zlink",
				Kind:   KindSymlink,
				Mode:   0o777,
				Target: "../target",
			},
			{
				Path: "a",
				Kind: KindDir,
				Mode: 0o755,
			},
		},
	}

	encoded, err := manifest.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	want := `{"v":1,"e":[` +
		`{"p":"a","k":"dir","m":493},` +
		`{"p":"b.txt","k":"file","m":420,"s":3,"t":100,"d":"` + digest + `"},` +
		`{"p":"zlink","k":"symlink","m":511,"l":"../target"}` +
		`]}`
	if string(encoded) != want {
		t.Fatalf("Encode() = %s, want %s", encoded, want)
	}

	parsed, err := Parse(encoded)
	if err != nil {
		t.Fatalf("Parse(encoded): %v", err)
	}
	if !parsed.Equal(manifest) {
		t.Fatalf("Parse(encoded) = %#v, want equal to %#v", parsed, manifest)
	}
}

func TestEncodeRejectsInvalidManifest(t *testing.T) {
	cases := []struct {
		name     string
		manifest Manifest
	}{
		{
			name:     "wrong version",
			manifest: Manifest{Version: 2},
		},
		{
			name: "unsafe path",
			manifest: Manifest{Version: 1, Entries: []Entry{
				{Path: "../x", Kind: KindDir, Mode: 0o755},
			}},
		},
		{
			name: "duplicate path",
			manifest: Manifest{Version: 1, Entries: []Entry{
				{Path: "a", Kind: KindDir, Mode: 0o755},
				{Path: "a", Kind: KindDir, Mode: 0o755},
			}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.manifest.Encode(); err == nil {
				t.Fatalf("Encode(%#v) succeeded, want error", tc.manifest)
			}
		})
	}
}

func TestParseRejectsUnsafePath(t *testing.T) {
	validDigest := strings.Repeat("0", 64)
	marshal := func(t *testing.T, manifest Manifest) []byte {
		t.Helper()
		data, err := json.Marshal(manifest)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		return data
	}
	cases := []struct {
		name string
		data []byte
	}{
		{
			name: "parent traversal",
			data: marshal(t, Manifest{Version: 1, Entries: []Entry{
				{Path: "../x", Kind: KindDir, Mode: 0o755},
			}}),
		},
		{
			name: "absolute path",
			data: marshal(t, Manifest{Version: 1, Entries: []Entry{
				{Path: "/x", Kind: KindDir, Mode: 0o755},
			}}),
		},
		{
			name: "interior traversal",
			data: marshal(t, Manifest{Version: 1, Entries: []Entry{
				{Path: "a/../b", Kind: KindDir, Mode: 0o755},
			}}),
		},
		{
			name: "empty path",
			data: marshal(t, Manifest{Version: 1, Entries: []Entry{
				{Path: "", Kind: KindDir, Mode: 0o755},
			}}),
		},
		{
			name: "dot path",
			data: marshal(t, Manifest{Version: 1, Entries: []Entry{
				{Path: ".", Kind: KindDir, Mode: 0o755},
			}}),
		},
		{
			name: "unclean path",
			data: marshal(t, Manifest{Version: 1, Entries: []Entry{
				{Path: "a//b", Kind: KindDir, Mode: 0o755},
			}}),
		},
		{
			name: "trailing slash",
			data: marshal(t, Manifest{Version: 1, Entries: []Entry{
				{Path: "a/", Kind: KindDir, Mode: 0o755},
			}}),
		},
		{
			name: "duplicate paths",
			data: marshal(t, Manifest{Version: 1, Entries: []Entry{
				{Path: "a", Kind: KindDir, Mode: 0o755},
				{Path: "a", Kind: KindDir, Mode: 0o755},
			}}),
		},
		{
			name: "version 2",
			data: marshal(t, Manifest{Version: 2}),
		},
		{
			name: "missing version",
			data: []byte(`{"e":[]}`),
		},
		{
			name: "unknown kind",
			data: marshal(t, Manifest{Version: 1, Entries: []Entry{
				{Path: "a", Kind: Kind("socket"), Mode: 0o755},
			}}),
		},
		{
			name: "file missing digest",
			data: marshal(t, Manifest{Version: 1, Entries: []Entry{
				{Path: "a", Kind: KindFile, Mode: 0o600},
			}}),
		},
		{
			name: "file short digest",
			data: marshal(t, Manifest{Version: 1, Entries: []Entry{
				{Path: "a", Kind: KindFile, Mode: 0o600, Digest: "abc"},
			}}),
		},
		{
			name: "file uppercase digest",
			data: marshal(t, Manifest{Version: 1, Entries: []Entry{
				{Path: "a", Kind: KindFile, Mode: 0o600, Digest: strings.Repeat("A", 64)},
			}}),
		},
		{
			name: "file non-hex digest",
			data: marshal(t, Manifest{Version: 1, Entries: []Entry{
				{Path: "a", Kind: KindFile, Mode: 0o600, Digest: strings.Repeat("g", 64)},
			}}),
		},
		{
			name: "file target set",
			data: marshal(t, Manifest{Version: 1, Entries: []Entry{
				{Path: "a", Kind: KindFile, Mode: 0o600, Digest: validDigest, Target: "x"},
			}}),
		},
		{
			name: "symlink missing target",
			data: marshal(t, Manifest{Version: 1, Entries: []Entry{
				{Path: "a", Kind: KindSymlink, Mode: 0o777},
			}}),
		},
		{
			name: "dir digest set",
			data: marshal(t, Manifest{Version: 1, Entries: []Entry{
				{Path: "a", Kind: KindDir, Mode: 0o755, Digest: validDigest},
			}}),
		},
		{
			name: "dir size set",
			data: marshal(t, Manifest{Version: 1, Entries: []Entry{
				{Path: "a", Kind: KindDir, Mode: 0o755, Size: 1},
			}}),
		},
		{
			name: "symlink size set",
			data: marshal(t, Manifest{Version: 1, Entries: []Entry{
				{Path: "a", Kind: KindSymlink, Mode: 0o777, Target: "x", Size: 1},
			}}),
		},
		{
			name: "negative size",
			data: marshal(t, Manifest{Version: 1, Entries: []Entry{
				{Path: "a", Kind: KindFile, Mode: 0o600, Size: -1, Digest: validDigest},
			}}),
		},
		{
			name: "mode carries type bits",
			data: marshal(t, Manifest{Version: 1, Entries: []Entry{
				{Path: "a", Kind: KindFile, Mode: 0o100644, Digest: validDigest},
			}}),
		},
		{
			name: "dir target set",
			data: marshal(t, Manifest{Version: 1, Entries: []Entry{
				{Path: "a", Kind: KindDir, Mode: 0o755, Target: "x"},
			}}),
		},
		{
			name: "symlink digest set",
			data: marshal(t, Manifest{Version: 1, Entries: []Entry{
				{Path: "a", Kind: KindSymlink, Mode: 0o777, Target: "x", Digest: validDigest},
			}}),
		},
		{
			name: "path with NUL byte",
			data: marshal(t, Manifest{Version: 1, Entries: []Entry{
				{Path: "a\x00b", Kind: KindDir, Mode: 0o755},
			}}),
		},
		{
			name: "malformed json",
			data: []byte(`{`),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if manifest, err := Parse(tc.data); err == nil {
				t.Fatalf("Parse(%s) = %#v, want error", tc.data, manifest)
			}
		})
	}
}

func TestParseAcceptsEmptyManifest(t *testing.T) {
	manifest, err := Parse([]byte(`{"v":1}`))
	if err != nil {
		t.Fatalf("Parse empty manifest: %v", err)
	}
	if manifest.Version != 1 || len(manifest.Entries) != 0 {
		t.Fatalf("Parse empty manifest = %#v, want version 1 and no entries", manifest)
	}
}

func TestEqualIgnoresOrdering(t *testing.T) {
	first := Entry{
		Path:          "b",
		Kind:          KindFile,
		Mode:          0o644,
		Size:          3,
		MtimeUnixNano: 7,
		Digest:        strings.Repeat("1", 64),
	}
	second := Entry{Path: "a", Kind: KindDir, Mode: 0o755}

	left := Manifest{Version: 1, Entries: []Entry{first, second}}
	right := Manifest{Version: 1, Entries: []Entry{second, first}}
	if !left.Equal(right) {
		t.Fatal("Equal() = false for the same entries in different order")
	}
	identical := left
	if !identical.Equal(left) {
		t.Fatal("Equal() = false for identical manifests")
	}

	different := []struct {
		name     string
		manifest Manifest
	}{
		{
			name:     "different version",
			manifest: Manifest{Version: 2, Entries: []Entry{second, first}},
		},
		{
			name:     "missing entry",
			manifest: Manifest{Version: 1, Entries: []Entry{second}},
		},
		{
			name: "different digest",
			manifest: Manifest{Version: 1, Entries: []Entry{
				{Path: "b", Kind: KindFile, Mode: 0o644, Size: 3, MtimeUnixNano: 7, Digest: strings.Repeat("2", 64)},
				second,
			}},
		},
		{
			name: "different mode",
			manifest: Manifest{Version: 1, Entries: []Entry{
				{Path: "b", Kind: KindFile, Mode: 0o600, Size: 3, MtimeUnixNano: 7, Digest: strings.Repeat("1", 64)},
				second,
			}},
		},
		{
			name: "different kind",
			manifest: Manifest{Version: 1, Entries: []Entry{
				{Path: "b", Kind: KindSymlink, Mode: 0o644, Target: "x"},
				second,
			}},
		},
	}
	for _, tc := range different {
		t.Run(tc.name, func(t *testing.T) {
			if left.Equal(tc.manifest) {
				t.Fatalf("Equal(%#v) = true, want false", tc.manifest)
			}
		})
	}
}

func TestWalkPropagatesFilesystemErrors(t *testing.T) {
	t.Run("read directory failure", func(t *testing.T) {
		root := t.TempDir()
		stubHomemanifestHook(t, &readDirectory, func(string) ([]os.DirEntry, error) {
			return nil, errors.New("readdir boom")
		})
		if _, err := Walk(root); err == nil || !strings.Contains(err.Error(), "read directory") {
			t.Fatalf("Walk error = %v, want read directory failure", err)
		}
	})

	t.Run("child lstat failure", func(t *testing.T) {
		root := t.TempDir()
		child := filepath.Join(root, "file.txt")
		if err := os.WriteFile(child, []byte("x"), 0o600); err != nil {
			t.Fatalf("write file: %v", err)
		}
		original := lstatPath
		stubHomemanifestHook(t, &lstatPath, func(name string) (os.FileInfo, error) {
			if name == child {
				return nil, errors.New("lstat boom")
			}
			return original(name)
		})
		if _, err := Walk(root); err == nil || !strings.Contains(err.Error(), "stat file.txt") {
			t.Fatalf("Walk error = %v, want child stat failure", err)
		}
	})

	t.Run("nested read directory failure", func(t *testing.T) {
		root := t.TempDir()
		nested := filepath.Join(root, "nested")
		if err := os.Mkdir(nested, 0o750); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		original := readDirectory
		stubHomemanifestHook(t, &readDirectory, func(name string) ([]os.DirEntry, error) {
			if name == nested {
				return nil, errors.New("nested boom")
			}
			return original(name)
		})
		if _, err := Walk(root); err == nil || !strings.Contains(err.Error(), "read directory") {
			t.Fatalf("Walk error = %v, want nested read directory failure", err)
		}
	})

	t.Run("unsupported entry type", func(t *testing.T) {
		root := t.TempDir()
		if err := syscall.Mkfifo(filepath.Join(root, "pipe"), 0o600); err != nil {
			t.Skipf("mkfifo unsupported: %v", err)
		}
		if _, err := Walk(root); err == nil || !strings.Contains(err.Error(), "unsupported file type") {
			t.Fatalf("Walk error = %v, want unsupported type failure", err)
		}
	})

	t.Run("file open failure", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte("x"), 0o600); err != nil {
			t.Fatalf("write file: %v", err)
		}
		stubHomemanifestHook(t, &openPath, func(string) (*os.File, error) {
			return nil, errors.New("open boom")
		})
		if _, err := Walk(root); err == nil || !strings.Contains(err.Error(), "open ") {
			t.Fatalf("Walk error = %v, want open failure", err)
		}
	})

	t.Run("file hash failure", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte("x"), 0o600); err != nil {
			t.Fatalf("write file: %v", err)
		}
		stubHomemanifestHook(t, &copyContents, func(io.Writer, io.Reader) (int64, error) {
			return 0, errors.New("copy boom")
		})
		if _, err := Walk(root); err == nil || !strings.Contains(err.Error(), "hash ") {
			t.Fatalf("Walk error = %v, want hash failure", err)
		}
	})

	t.Run("readlink failure", func(t *testing.T) {
		root := t.TempDir()
		if err := os.Symlink("target", filepath.Join(root, "link")); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		stubHomemanifestHook(t, &readlinkPath, func(string) (string, error) {
			return "", errors.New("readlink boom")
		})
		if _, err := Walk(root); err == nil || !strings.Contains(err.Error(), "read symlink link") {
			t.Fatalf("Walk error = %v, want readlink failure", err)
		}
	})
}
