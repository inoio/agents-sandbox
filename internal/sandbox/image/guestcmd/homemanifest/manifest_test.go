package homemanifest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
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
	if _, err := Walk(file); err == nil || !strings.Contains(err.Error(), "is not a directory") {
		t.Fatalf("Walk(file) error = %v, want non-directory root error", err)
	}
	if _, err := Walk(
		filepath.Join(root, "missing"),
	); err == nil || !errors.Is(err, os.ErrNotExist) ||
		!strings.Contains(err.Error(), "stat home root") {
		t.Fatalf("Walk(missing) error = %v, want wrapped stat home root error", err)
	}
}

func TestWalkSortsEntriesByPath(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "a"), 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "a", "z"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write nested file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write sibling file: %v", err)
	}

	manifest, err := Walk(root)
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	paths := make([]string, len(manifest.Entries))
	for index, entry := range manifest.Entries {
		paths[index] = entry.Path
	}
	want := []string{"a", "a.txt", "a/z"}
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("Walk paths = %v, want %v", paths, want)
	}
}

func TestWalkRejectsInvalidUTF8PathAndSymlinkTarget(t *testing.T) {
	t.Run("path", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "x\xff"), []byte("x"), 0o600); err != nil {
			t.Skipf("filesystem rejects invalid UTF-8 names: %v", err)
		}
		if _, err := Walk(root); err == nil || !strings.Contains(err.Error(), "not valid UTF-8") {
			t.Fatalf("Walk error = %v, want invalid UTF-8 path error", err)
		}
	})

	t.Run("symlink target", func(t *testing.T) {
		root := t.TempDir()
		if err := os.Symlink("x\xff", filepath.Join(root, "link")); err != nil {
			t.Skipf("filesystem rejects invalid UTF-8 symlink targets: %v", err)
		}
		if _, err := Walk(root); err == nil || !strings.Contains(err.Error(), "not valid UTF-8") {
			t.Fatalf("Walk error = %v, want invalid UTF-8 symlink target error", err)
		}
	})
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
	sourcePaths := make([]string, len(manifest.Entries))
	for index, entry := range manifest.Entries {
		sourcePaths[index] = entry.Path
	}
	wantSourcePaths := []string{"b.txt", "zlink", "a"}
	if !reflect.DeepEqual(sourcePaths, wantSourcePaths) {
		t.Fatalf("Encode() mutated source entry order to %v, want %v", sourcePaths, wantSourcePaths)
	}

	parsed, err := Parse(encoded)
	if err != nil {
		t.Fatalf("Parse(encoded): %v", err)
	}
	reencoded, err := parsed.Encode()
	if err != nil {
		t.Fatalf("Encode(parsed): %v", err)
	}
	if string(reencoded) != string(encoded) {
		t.Fatalf("Encode(Parse(encoded)) = %s, want %s", reencoded, encoded)
	}
}

func TestEncodeRoundTripsValidUTF8PathAndTarget(t *testing.T) {
	manifest := Manifest{Version: Version, Entries: []Entry{
		{Path: "caf\u00e9", Kind: KindDir, Mode: 0o755},
		{Path: "caf\u00e9/l\u00eenk", Kind: KindSymlink, Mode: 0o777, Target: "../t\u00e4rget"},
	}}
	encoded, err := manifest.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	parsed, err := Parse(encoded)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !reflect.DeepEqual(parsed, manifest) {
		t.Fatalf("Parse(Encode()) = %#v, want %#v", parsed, manifest)
	}
}

func TestEncodeRejectsInvalidManifest(t *testing.T) {
	cases := []struct {
		name     string
		manifest Manifest
	}{
		{
			name:     "opaque kind",
			manifest: Manifest{Version: 1, Entries: []Entry{{Path: "x", Kind: kindOpaque, Mode: 0o644}}},
		},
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
		{
			name: "invalid UTF-8 path",
			manifest: Manifest{Version: 1, Entries: []Entry{
				{Path: "x\xff", Kind: KindDir, Mode: 0o755},
			}},
		},
		{
			name: "invalid UTF-8 symlink target",
			manifest: Manifest{Version: 1, Entries: []Entry{
				{Path: "link", Kind: KindSymlink, Mode: 0o777, Target: "x\xff"},
			}},
		},
		{
			name: "NUL symlink target",
			manifest: Manifest{Version: 1, Entries: []Entry{
				{Path: "link", Kind: KindSymlink, Mode: 0o777, Target: "x\x00y"},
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
		want string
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
			want: "path is empty",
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
			name: "file digest character below digit range",
			data: marshal(t, Manifest{Version: 1, Entries: []Entry{
				{Path: "a", Kind: KindFile, Mode: 0o600, Digest: strings.Repeat("!", 64)},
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
			name: "symlink target with NUL byte",
			data: []byte(`{"v":1,"e":[{"p":"link","k":"symlink","m":511,"l":"x\u0000y"}]}`),
		},
		{
			name: "document with invalid UTF-8",
			data: []byte("{\"v\":1,\"e\":[{\"p\":\"x\xff\",\"k\":\"dir\",\"m\":493}]}"),
		},
		{
			name: "malformed json",
			data: []byte(`{`),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			manifest, err := Parse(tc.data)
			if err == nil {
				t.Fatalf("Parse(%s) = %#v, want error", tc.data, manifest)
			}
			if tc.want != "" && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Parse(%s) error = %v, want text %q", tc.data, err, tc.want)
			}
		})
	}
}

// TestWalkSkipsUnsupportedEntryTypes pins that runtime leftovers the manifest
// cannot describe (FIFOs, sockets, devices) do not fail the image-build walk.
func TestWalkSkipsUnsupportedEntryTypes(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "keep.txt"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write keep.txt: %v", err)
	}
	if err := syscall.Mkfifo(filepath.Join(root, "pipe"), 0o600); err != nil {
		t.Skipf("mkfifo unsupported: %v", err)
	}
	//nolint:usetesting // t.TempDir() is too long for the macOS Unix socket path limit
	socketDir, err := os.MkdirTemp("/tmp", "homemanifest-sock-")
	if err != nil {
		t.Fatalf("create short socket dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	listener, err := net.Listen(
		"unix",
		filepath.Join(socketDir, "agent.sock"),
	) //testenv:allow creates the socket fixture under a short temp root
	if err != nil {
		t.Fatalf("listen unix socket: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	manifest, err := Walk(root)
	if err != nil {
		t.Fatalf("Walk error = %v, want unsupported entries skipped", err)
	}
	paths := make([]string, len(manifest.Entries))
	for index, entry := range manifest.Entries {
		paths[index] = entry.Path
	}
	if !reflect.DeepEqual(paths, []string{"keep.txt"}) {
		t.Fatalf("Walk entries = %v, want only keep.txt", paths)
	}
}

func TestParseMalformedJSONWrapsSyntaxError(t *testing.T) {
	_, err := Parse([]byte(`{`))
	if err == nil || !strings.Contains(err.Error(), "parse home manifest") {
		t.Fatalf("Parse error = %v, want parse home manifest error", err)
	}
	if _, ok := errors.AsType[*json.SyntaxError](err); !ok {
		t.Fatalf("Parse error = %v, want wrapped *json.SyntaxError", err)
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

func TestWalkPropagatesFilesystemErrors(t *testing.T) {
	t.Run("read directory failure", func(t *testing.T) {
		root := t.TempDir()
		cause := errors.New("readdir boom")
		stubHomemanifestHook(t, &readDirectory, func(string) ([]os.DirEntry, error) {
			return nil, cause
		})
		if _, err := Walk(
			root,
		); err == nil || !strings.Contains(err.Error(), "read directory") ||
			!errors.Is(err, cause) {
			t.Fatalf("Walk error = %v, want wrapped read directory failure", err)
		}
	})

	t.Run("child lstat failure", func(t *testing.T) {
		root := t.TempDir()
		child := filepath.Join(root, "file.txt")
		if err := os.WriteFile(child, []byte("x"), 0o600); err != nil {
			t.Fatalf("write file: %v", err)
		}
		cause := errors.New("lstat boom")
		original := lstatPath
		stubHomemanifestHook(t, &lstatPath, func(name string) (os.FileInfo, error) {
			if name == child {
				return nil, cause
			}
			return original(name)
		})
		if _, err := Walk(
			root,
		); err == nil || !strings.Contains(err.Error(), "stat file.txt") ||
			!errors.Is(err, cause) {
			t.Fatalf("Walk error = %v, want wrapped child stat failure", err)
		}
	})

	t.Run("nested read directory failure", func(t *testing.T) {
		root := t.TempDir()
		nested := filepath.Join(root, "nested")
		if err := os.Mkdir(nested, 0o750); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		cause := errors.New("nested boom")
		original := readDirectory
		stubHomemanifestHook(t, &readDirectory, func(name string) ([]os.DirEntry, error) {
			if name == nested {
				return nil, cause
			}
			return original(name)
		})
		if _, err := Walk(
			root,
		); err == nil || !strings.Contains(err.Error(), "read directory") ||
			!errors.Is(err, cause) {
			t.Fatalf("Walk error = %v, want wrapped nested read directory failure", err)
		}
	})

	t.Run("file open failure", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte("x"), 0o600); err != nil {
			t.Fatalf("write file: %v", err)
		}
		cause := errors.New("open boom")
		stubHomemanifestHook(t, &openPath, func(string) (*os.File, error) {
			return nil, cause
		})
		if _, err := Walk(root); err == nil || !strings.Contains(err.Error(), "open ") || !errors.Is(err, cause) {
			t.Fatalf("Walk error = %v, want wrapped open failure", err)
		}
	})

	t.Run("file hash failure", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte("x"), 0o600); err != nil {
			t.Fatalf("write file: %v", err)
		}
		cause := errors.New("copy boom")
		stubHomemanifestHook(t, &copyContents, func(io.Writer, io.Reader) (int64, error) {
			return 0, cause
		})
		if _, err := Walk(root); err == nil || !strings.Contains(err.Error(), "hash ") || !errors.Is(err, cause) {
			t.Fatalf("Walk error = %v, want wrapped hash failure", err)
		}
	})

	t.Run("readlink failure", func(t *testing.T) {
		root := t.TempDir()
		if err := os.Symlink("target", filepath.Join(root, "link")); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		cause := errors.New("readlink boom")
		stubHomemanifestHook(t, &readlinkPath, func(string) (string, error) {
			return "", cause
		})
		if _, err := Walk(
			root,
		); err == nil || !strings.Contains(err.Error(), "read symlink link") ||
			!errors.Is(err, cause) {
			t.Fatalf("Walk error = %v, want wrapped readlink failure", err)
		}
	})
}
