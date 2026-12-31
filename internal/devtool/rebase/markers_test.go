package rebase

import (
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func TestScanConflictMarkers(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"clean.txt":             {Data: []byte("no markers here\n")},
		"ours.txt":              {Data: []byte("<<<<<<< HEAD\n")},
		"sep.txt":               {Data: []byte("a\n=======\nb\n")},
		"theirs.txt":            {Data: []byte(">>>>>>> feature\n")},
		"not-start.txt":         {Data: []byte("x<<<<<<< HEAD\ny=======\nz>>>>>>>\n")},
		"multiple.txt":          {Data: []byte("<<<<<<<\n=======\n>>>>>>>\n")},
		".hidden.txt":           {Data: []byte("=======\n")},
		".git/config":           {Data: []byte("<<<<<<<\n")},
		"nested/dir/marker.txt": {Data: []byte(">>>>>>>\n")},
		"binary.bin":            {Data: []byte{0x00, 0x01, 0x02, '\n', 0x00}},
		"partial.txt":           {Data: []byte("<<<<<<")},
		"long-line.txt": {
			Data: []byte(strings.Repeat("a", 128*1024) + "\n>>>>>>> marker\n"),
		},
		"long-marker-line.txt": {
			Data: []byte("<<<<<<< " + strings.Repeat("a", 128*1024) + "\nclean\n"),
		},
		"long-clean-line.txt": {
			Data: []byte(strings.Repeat("b", 128*1024) + "\nclean\n"),
		},
	}

	got := scanConflictMarkers(context.Background(), fsys)
	want := []string{
		".hidden.txt",
		"long-line.txt",
		"long-marker-line.txt",
		"multiple.txt",
		"nested/dir/marker.txt",
		"ours.txt",
		"sep.txt",
		"theirs.txt",
	}
	if len(got) != len(want) {
		t.Fatalf("scanConflictMarkers = %v, want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("scanConflictMarkers = %v, want %v", got, want)
		}
	}
}

type statErrorFS struct{}

func (statErrorFS) Open(string) (fs.File, error) {
	return nil, fs.ErrNotExist
}

func (statErrorFS) Stat(string) (fs.FileInfo, error) {
	return nil, fs.ErrPermission
}

func TestScanConflictMarkersSkipsUnreadableRoot(t *testing.T) {
	t.Parallel()
	if got := scanConflictMarkers(context.Background(), statErrorFS{}); len(got) != 0 {
		t.Fatalf("scanConflictMarkers = %v, want empty", got)
	}
}

type failingReadFile struct {
	fs.File
}

func (f failingReadFile) Read([]byte) (int, error) {
	return 0, fs.ErrPermission
}

type errorAfterDataFile struct {
	fs.File

	data       []byte
	offset     int
	errorAfter bool
}

func (f *errorAfterDataFile) Read(p []byte) (int, error) {
	if f.offset >= len(f.data) {
		return 0, fs.ErrPermission
	}
	n := copy(p, f.data[f.offset:])
	f.offset += n
	if f.errorAfter && f.offset >= len(f.data) {
		return n, fs.ErrPermission
	}
	return n, nil
}

type partialReadFS struct {
	fstest.MapFS
}

func (f partialReadFS) Open(name string) (fs.File, error) {
	file, err := f.MapFS.Open(name)
	if err != nil {
		return nil, err
	}
	switch name {
	case "zero-byte-marker.txt":
		return failingReadFile{File: file}, nil
	case "partial-marker.txt":
		return &errorAfterDataFile{File: file, data: []byte("<<<<<<<"), errorAfter: true}, nil
	case "marker-then-error.txt":
		return &errorAfterDataFile{File: file, data: []byte("<<<<<<<\n")}, nil
	}
	return file, nil
}

func TestScanConflictMarkersSkipsPartialReadError(t *testing.T) {
	t.Parallel()
	fsys := partialReadFS{MapFS: fstest.MapFS{
		"zero-byte-marker.txt":  {Data: []byte("<<<<<<<\n")},
		"partial-marker.txt":    {Data: []byte("<<<<<<<")},
		"marker-then-error.txt": {Data: []byte("<<<<<<<\n")},
	}}
	if got := scanConflictMarkers(context.Background(), fsys); len(got) != 0 {
		t.Fatalf("scanConflictMarkers = %v, want empty", got)
	}
}

type reverseReadDirFS struct {
	fstest.MapFS
}

func (f reverseReadDirFS) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := f.MapFS.ReadDir(name)
	if err != nil {
		return nil, err
	}
	slices.Reverse(entries)
	return entries, nil
}

func TestScanConflictMarkersSortsUnsortedWalkOrder(t *testing.T) {
	t.Parallel()
	fsys := reverseReadDirFS{MapFS: fstest.MapFS{
		"a.txt": {Data: []byte("<<<<<<<\n")},
		"z.txt": {Data: []byte(">>>>>>>\n")},
	}}
	got := scanConflictMarkers(context.Background(), fsys)
	want := []string{"a.txt", "z.txt"}
	if !slices.Equal(got, want) {
		t.Fatalf("scanConflictMarkers = %v, want %v", got, want)
	}
}

func TestScanConflictMarkersDirFSSkipsSymlinksAndUnreadableFiles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeMarkerTestFile(t, filepath.Join(root, "real.txt"), "<<<<<<<\n")
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o750); err != nil {
		t.Fatal(err)
	}
	writeMarkerTestFile(t, filepath.Join(root, ".git", "ignored.txt"), "=======\n")
	if err := os.Symlink(filepath.Join(root, "real.txt"), filepath.Join(root, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		unreadable := filepath.Join(root, "unreadable.txt")
		writeMarkerTestFile(t, unreadable, ">>>>>>>\n")
		if err := os.Chmod(unreadable, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(unreadable, 0o600) })
	}

	got := scanConflictMarkers(context.Background(), os.DirFS(root))
	if len(got) != 1 || got[0] != "real.txt" {
		t.Fatalf("scanConflictMarkers = %v, want [real.txt]", got)
	}
}

func TestScanConflictMarkersStopsOnCancellation(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"a.txt": {Data: []byte("<<<<<<<\n")},
		"b.txt": {Data: []byte("=======\n")},
	}
	t.Run("already canceled", func(t *testing.T) {
		t.Parallel()
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		if got := scanConflictMarkers(canceled, fsys); len(got) != 0 {
			t.Fatalf("scanConflictMarkers = %v, want empty", got)
		}
	})
	t.Run("canceled while opening stops traversal", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		canceledFS := &recordingCancelFS{
			MapFS: fstest.MapFS{
				"a.txt":       {Data: []byte("<<<<<<<\n")},
				"b.txt":       {Data: []byte("=======\n")},
				"later/c.txt": {Data: []byte(">>>>>>>\n")},
			},
			cancel: cancel,
		}
		if got := scanConflictMarkers(ctx, canceledFS); len(got) != 0 {
			t.Fatalf("scanConflictMarkers = %v, want empty", got)
		}
		if !slices.Equal(canceledFS.opened, []string{"a.txt"}) {
			t.Fatalf("opened files = %v, want only a.txt", canceledFS.opened)
		}
		if !slices.Equal(canceledFS.readDirs, []string{"."}) {
			t.Fatalf("read directories = %v, want only the root", canceledFS.readDirs)
		}
	})
	t.Run("canceled after first read", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		data := []byte("<<<<<<<\ntail\n")
		files := fstest.MapFS{"marker.txt": {Data: data}}
		opened, err := files.Open("marker.txt")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = opened.Close() })
		file := &cancelAfterFirstReadFile{File: opened, data: data, cancel: cancel}
		canceledFS := wrapFileFS{MapFS: files, file: file}
		if got := scanConflictMarkers(ctx, canceledFS); len(got) != 0 {
			t.Fatalf("scanConflictMarkers = %v, want empty", got)
		}
		if file.reachedEOF {
			t.Fatal("scan read the canceled file to EOF")
		}
		if file.reads != 1 {
			t.Fatalf("file reads = %d, want 1", file.reads)
		}
	})
}

type recordingCancelFS struct {
	fstest.MapFS

	cancel   func()
	opened   []string
	readDirs []string
}

func (f *recordingCancelFS) Open(name string) (fs.File, error) {
	f.opened = append(f.opened, name)
	if name == "a.txt" {
		f.cancel()
	}
	return f.MapFS.Open(name)
}

func (f *recordingCancelFS) ReadDir(name string) ([]fs.DirEntry, error) {
	f.readDirs = append(f.readDirs, name)
	return f.MapFS.ReadDir(name)
}

type wrapFileFS struct {
	fstest.MapFS

	file fs.File
}

func (f wrapFileFS) Open(name string) (fs.File, error) {
	if name == "marker.txt" {
		return f.file, nil
	}
	return f.MapFS.Open(name)
}

type cancelAfterFirstReadFile struct {
	fs.File

	data       []byte
	offset     int
	reads      int
	reachedEOF bool
	cancel     func()
}

func (f *cancelAfterFirstReadFile) Read(p []byte) (int, error) {
	f.reads++
	if f.offset >= len(f.data) {
		f.reachedEOF = true
		return 0, io.EOF
	}
	n := copy(p, f.data[f.offset:])
	f.offset += n
	if f.reads == 1 {
		f.cancel()
	}
	return n, nil
}

func writeMarkerTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
