package rebase

import (
	"os"
	"path/filepath"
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
	}

	got := scanConflictMarkers(fsys)
	want := []string{
		".hidden.txt",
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

	got := scanConflictMarkers(os.DirFS(root))
	if len(got) != 1 || got[0] != "real.txt" {
		t.Fatalf("scanConflictMarkers = %v, want [real.txt]", got)
	}
}

func writeMarkerTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
