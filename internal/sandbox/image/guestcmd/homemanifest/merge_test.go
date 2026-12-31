package homemanifest

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

const mergeTestMtime int64 = 1_700_000_000_000_000_000

func mergeDigest(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func mergeFileEntry(entryPath, content string, mode fs.FileMode) Entry {
	return Entry{
		Path:          entryPath,
		Kind:          KindFile,
		Mode:          mode,
		Size:          int64(len(content)),
		MtimeUnixNano: mergeTestMtime,
		Digest:        mergeDigest(content),
	}
}

func mergeDirEntry(entryPath string) Entry {
	return Entry{Path: entryPath, Kind: KindDir, Mode: 0o755}
}

func mergeManifest(entries ...Entry) Manifest {
	return Manifest{Version: Version, Entries: entries}
}

func writeMergeFile(t *testing.T, root, relative, content string, mode fs.FileMode) {
	t.Helper()
	writeMergeFileWithMtime(t, root, relative, content, mode, mergeTestMtime)
}

func writeMergeFileWithMtime(t *testing.T, root, relative, content string, mode fs.FileMode, mtime int64) {
	t.Helper()
	fullPath := filepath.Join(root, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		t.Fatalf("mkdir parent of %s: %v", relative, err)
	}
	if err := os.WriteFile(fullPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", relative, err)
	}
	times := time.Unix(0, mtime)
	if err := os.Chtimes(fullPath, times, times); err != nil {
		t.Fatalf("set mtime of %s: %v", relative, err)
	}
	if err := os.Chmod(fullPath, mode); err != nil {
		t.Fatalf("chmod %s: %v", relative, err)
	}
}

func makeMergeDir(t *testing.T, root, relative string, mode fs.FileMode) {
	t.Helper()
	fullPath := filepath.Join(root, filepath.FromSlash(relative))
	if err := os.MkdirAll(fullPath, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", relative, err)
	}
	if err := os.Chmod(fullPath, mode); err != nil {
		t.Fatalf("chmod dir %s: %v", relative, err)
	}
}

func makeMergeSymlink(t *testing.T, root, relative, target string) {
	t.Helper()
	fullPath := filepath.Join(root, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		t.Fatalf("mkdir parent of %s: %v", relative, err)
	}
	if err := os.Symlink(target, fullPath); err != nil {
		t.Fatalf("symlink %s: %v", relative, err)
	}
}

func readMergeFile(t *testing.T, root, relative string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(relative)))
	if err != nil {
		t.Fatalf("read %s: %v", relative, err)
	}
	return string(data)
}

func mergePathMode(t *testing.T, root, relative string) fs.FileMode {
	t.Helper()
	info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(relative)))
	if err != nil {
		t.Fatalf("lstat %s: %v", relative, err)
	}
	return info.Mode().Perm()
}

func mergePathMtime(t *testing.T, root, relative string) int64 {
	t.Helper()
	info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(relative)))
	if err != nil {
		t.Fatalf("lstat %s: %v", relative, err)
	}
	return info.ModTime().UnixNano()
}

func walkMergeTree(t *testing.T, root string) Manifest {
	t.Helper()
	manifest, err := Walk(root)
	if err != nil {
		t.Fatalf("Walk(%s): %v", root, err)
	}
	return manifest
}

func withMergeImageHome(t *testing.T, source string) {
	t.Helper()
	original := imageHomePath
	imageHomePath = source
	t.Cleanup(func() { imageHomePath = original })
}

func assertNoMergeConflicts(t *testing.T, got MergeResult) {
	t.Helper()
	if got.Conflicts == nil || len(got.Conflicts) != 0 {
		t.Fatalf("Conflicts = %v, want empty", got.Conflicts)
	}
}

func TestMergeCopiesNewEntries(t *testing.T) {
	source := t.TempDir()
	makeMergeDir(t, source, "newdir", 0o700)
	writeMergeFile(t, source, "newdir/file.txt", "new content\n", 0o640)
	makeMergeSymlink(t, source, "newlink", "newdir/file.txt")
	theirs := walkMergeTree(t, source)
	withMergeImageHome(t, source)

	volume := t.TempDir()
	writeMergeFile(t, volume, "user.txt", "keep me", 0o600)

	result, err := Merge(volume, MergeRequest{Base: new(mergeManifest()), Theirs: theirs})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	assertNoMergeConflicts(t, result)
	if result.Kept != 0 {
		t.Fatalf("Kept = %d, want 0", result.Kept)
	}

	if got := readMergeFile(t, volume, "newdir/file.txt"); got != "new content\n" {
		t.Fatalf("copied file content = %q, want %q", got, "new content\n")
	}
	if got := mergePathMode(t, volume, "newdir/file.txt"); got != 0o640 {
		t.Fatalf("copied file mode = %#o, want %#o", got, 0o640)
	}
	if got := mergePathMtime(t, volume, "newdir/file.txt"); got != mergeTestMtime {
		t.Fatalf("copied file mtime = %d, want %d", got, mergeTestMtime)
	}
	if got := mergePathMode(t, volume, "newdir"); got != 0o700 {
		t.Fatalf("copied dir mode = %#o, want %#o", got, 0o700)
	}
	target, err := os.Readlink(filepath.Join(volume, "newlink"))
	if err != nil {
		t.Fatalf("readlink newlink: %v", err)
	}
	if target != "newdir/file.txt" {
		t.Fatalf("newlink target = %q, want %q", target, "newdir/file.txt")
	}
	if got := readMergeFile(t, volume, "user.txt"); got != "keep me" {
		t.Fatalf("user file content = %q, want untouched", got)
	}
	if got := mergePathMode(t, volume, "user.txt"); got != 0o600 {
		t.Fatalf("user file mode = %#o, want untouched %#o", got, 0o600)
	}
}

func TestMergePreservesUserDeletion(t *testing.T) {
	baseEntry := mergeFileEntry("deleted.txt", "old content", 0o644)
	base := mergeManifest(baseEntry)

	source := t.TempDir()
	writeMergeFile(t, source, "deleted.txt", "old content", 0o644)
	theirs := walkMergeTree(t, source)
	withMergeImageHome(t, source)

	volume := t.TempDir()
	result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	assertNoMergeConflicts(t, result)
	if result.Kept != 0 {
		t.Fatalf("Kept = %d, want 0", result.Kept)
	}
	if _, err := os.Lstat(filepath.Join(volume, "deleted.txt")); !os.IsNotExist(err) {
		t.Fatalf("deleted file lstat error = %v, want not exist", err)
	}
}

func TestMergeUpdatesImageChangedWhenVolumeEqualsBase(t *testing.T) {
	baseTree := t.TempDir()
	writeMergeFile(t, baseTree, "app.conf", "old conf", 0o644)
	makeMergeDir(t, baseTree, "dir", 0o755)
	writeMergeFile(t, baseTree, "dir/tool", "old tool", 0o755)
	makeMergeSymlink(t, baseTree, "link", "app.conf")
	base := walkMergeTree(t, baseTree)

	volume := t.TempDir()
	writeMergeFile(t, volume, "app.conf", "old conf", 0o644)
	makeMergeDir(t, volume, "dir", 0o755)
	writeMergeFile(t, volume, "dir/tool", "old tool", 0o755)
	makeMergeSymlink(t, volume, "link", "app.conf")

	source := t.TempDir()
	writeMergeFile(t, source, "app.conf", "new conf", 0o600)
	makeMergeDir(t, source, "dir", 0o700)
	writeMergeFile(t, source, "dir/tool", "new tool", 0o700)
	makeMergeSymlink(t, source, "link", "new-target")
	theirs := walkMergeTree(t, source)
	withMergeImageHome(t, source)

	result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	assertNoMergeConflicts(t, result)

	if got := readMergeFile(t, volume, "app.conf"); got != "new conf" {
		t.Fatalf("app.conf = %q, want updated", got)
	}
	if got := mergePathMode(t, volume, "app.conf"); got != 0o600 {
		t.Fatalf("app.conf mode = %#o, want %#o", got, 0o600)
	}
	if got := mergePathMode(t, volume, "dir"); got != 0o700 {
		t.Fatalf("dir mode = %#o, want %#o", got, 0o700)
	}
	if got := readMergeFile(t, volume, "dir/tool"); got != "new tool" {
		t.Fatalf("dir/tool = %q, want updated", got)
	}
	if got := mergePathMode(t, volume, "dir/tool"); got != 0o700 {
		t.Fatalf("dir/tool mode = %#o, want %#o", got, 0o700)
	}
	target, err := os.Readlink(filepath.Join(volume, "link"))
	if err != nil {
		t.Fatalf("readlink link: %v", err)
	}
	if target != "new-target" {
		t.Fatalf("link target = %q, want %q", target, "new-target")
	}
}

func TestMergeRemovesImageRemovedEntriesWhenVolumeEqualsBase(t *testing.T) {
	baseTree := t.TempDir()
	writeMergeFile(t, baseTree, "old.txt", "old", 0o644)
	makeMergeSymlink(t, baseTree, "oldlink", "old.txt")
	base := walkMergeTree(t, baseTree)

	volume := t.TempDir()
	writeMergeFile(t, volume, "old.txt", "old", 0o644)
	makeMergeSymlink(t, volume, "oldlink", "old.txt")

	source := t.TempDir()
	theirs := walkMergeTree(t, source)
	withMergeImageHome(t, source)

	result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	assertNoMergeConflicts(t, result)

	for _, relative := range []string{"old.txt", "oldlink"} {
		if _, err := os.Lstat(filepath.Join(volume, relative)); !os.IsNotExist(err) {
			t.Fatalf("%s lstat error = %v, want not exist", relative, err)
		}
	}
}

func TestMergeKeepsBothChangedSortedOnce(t *testing.T) {
	base := mergeManifest(
		mergeFileEntry("a.txt", "base a", 0o644),
		mergeFileEntry("z.txt", "base z", 0o644),
	)
	volume := t.TempDir()
	writeMergeFile(t, volume, "a.txt", "user a edited", 0o644)
	writeMergeFile(t, volume, "z.txt", "user z edited", 0o644)

	source := t.TempDir()
	writeMergeFile(t, source, "a.txt", "image a edited", 0o644)
	writeMergeFile(t, source, "z.txt", "image z edited", 0o644)
	theirs := walkMergeTree(t, source)
	withMergeImageHome(t, source)

	result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if want := []string{"a.txt", "z.txt"}; !reflect.DeepEqual(result.Conflicts, want) {
		t.Fatalf("Conflicts = %v, want %v", result.Conflicts, want)
	}
	if got := readMergeFile(t, volume, "a.txt"); got != "user a edited" {
		t.Fatalf("a.txt = %q, want user version", got)
	}
	if got := readMergeFile(t, volume, "z.txt"); got != "user z edited" {
		t.Fatalf("z.txt = %q, want user version", got)
	}
}

func TestMergeLeavesUserChangedUntouchedWhenImageUnchanged(t *testing.T) {
	baseEntry := mergeFileEntry("note.txt", "base", 0o644)
	base := mergeManifest(baseEntry)
	imageEntry := baseEntry
	imageEntry.MtimeUnixNano = mergeTestMtime + 999

	volume := t.TempDir()
	writeMergeFile(t, volume, "note.txt", "user edit", 0o644)
	beforeMtime := mergePathMtime(t, volume, "note.txt")

	result, err := Merge(volume, MergeRequest{
		Base:   &base,
		Theirs: mergeManifest(imageEntry),
	})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	assertNoMergeConflicts(t, result)
	if got := readMergeFile(t, volume, "note.txt"); got != "user edit" {
		t.Fatalf("note.txt = %q, want user version untouched", got)
	}
	if got := mergePathMtime(t, volume, "note.txt"); got != beforeMtime {
		t.Fatalf("note.txt mtime = %d, want unchanged %d", got, beforeMtime)
	}
}

func TestMergeConvergesWhenVolumeMatchesImage(t *testing.T) {
	base := mergeManifest(mergeFileEntry("changed.txt", "old", 0o644))

	source := t.TempDir()
	writeMergeFile(t, source, "changed.txt", "new content", 0o600)
	writeMergeFile(t, source, "added.txt", "added content", 0o644)
	theirs := walkMergeTree(t, source)
	withMergeImageHome(t, source)

	volume := t.TempDir()
	customMtime := mergeTestMtime + 555
	writeMergeFileWithMtime(t, volume, "changed.txt", "new content", 0o600, customMtime)
	writeMergeFileWithMtime(t, volume, "added.txt", "added content", 0o644, customMtime)

	result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	assertNoMergeConflicts(t, result)
	if got := readMergeFile(t, volume, "changed.txt"); got != "new content" {
		t.Fatalf("changed.txt = %q, want converged content", got)
	}
	if got := mergePathMtime(t, volume, "changed.txt"); got != customMtime {
		t.Fatalf("changed.txt mtime = %d, want no-op mtime %d", got, customMtime)
	}
	if got := readMergeFile(t, volume, "added.txt"); got != "added content" {
		t.Fatalf("added.txt = %q, want converged content", got)
	}
	if got := mergePathMtime(t, volume, "added.txt"); got != customMtime {
		t.Fatalf("added.txt mtime = %d, want no-op mtime %d", got, customMtime)
	}
}

func TestMergeTypeConflictsKeepOursAndUpdateWhenOursEqualsBase(t *testing.T) {
	t.Run("keeps user file over image directory", func(t *testing.T) {
		base := mergeManifest(mergeFileEntry("p", "base file", 0o644))
		volume := t.TempDir()
		writeMergeFile(t, volume, "p", "user file changed", 0o644)

		source := t.TempDir()
		makeMergeDir(t, source, "p", 0o755)
		theirs := walkMergeTree(t, source)
		withMergeImageHome(t, source)

		result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
		if err != nil {
			t.Fatalf("Merge: %v", err)
		}
		if want := []string{"p"}; !reflect.DeepEqual(result.Conflicts, want) {
			t.Fatalf("Conflicts = %v, want %v", result.Conflicts, want)
		}
		if got := readMergeFile(t, volume, "p"); got != "user file changed" {
			t.Fatalf("p = %q, want user file changed", got)
		}
	})

	t.Run("keeps user file over removed base directory", func(t *testing.T) {
		base := mergeManifest(mergeDirEntry("p"))
		volume := t.TempDir()
		writeMergeFile(t, volume, "p", "user file", 0o644)

		source := t.TempDir()
		theirs := walkMergeTree(t, source)
		withMergeImageHome(t, source)

		result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
		if err != nil {
			t.Fatalf("Merge: %v", err)
		}
		if want := []string{"p"}; !reflect.DeepEqual(result.Conflicts, want) {
			t.Fatalf("Conflicts = %v, want %v", result.Conflicts, want)
		}
		if got := readMergeFile(t, volume, "p"); got != "user file" {
			t.Fatalf("p = %q, want user file", got)
		}
	})

	t.Run("updates base file to image directory with children", func(t *testing.T) {
		base := mergeManifest(mergeFileEntry("p", "base file", 0o644))
		volume := t.TempDir()
		writeMergeFile(t, volume, "p", "base file", 0o644)

		source := t.TempDir()
		makeMergeDir(t, source, "p", 0o755)
		writeMergeFile(t, source, "p/inside.txt", "inside", 0o640)
		theirs := walkMergeTree(t, source)
		withMergeImageHome(t, source)

		result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
		if err != nil {
			t.Fatalf("Merge: %v", err)
		}
		assertNoMergeConflicts(t, result)
		if got := readMergeFile(t, volume, "p/inside.txt"); got != "inside" {
			t.Fatalf("p/inside.txt = %q, want %q", got, "inside")
		}
	})

	t.Run("updates base directory to image file", func(t *testing.T) {
		base := mergeManifest(mergeDirEntry("q"))
		volume := t.TempDir()
		makeMergeDir(t, volume, "q", 0o755)

		source := t.TempDir()
		writeMergeFile(t, source, "q", "now a file", 0o600)
		theirs := walkMergeTree(t, source)
		withMergeImageHome(t, source)

		result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
		if err != nil {
			t.Fatalf("Merge: %v", err)
		}
		assertNoMergeConflicts(t, result)
		if got := readMergeFile(t, volume, "q"); got != "now a file" {
			t.Fatalf("q = %q, want %q", got, "now a file")
		}
		if got := mergePathMode(t, volume, "q"); got != 0o600 {
			t.Fatalf("q mode = %#o, want %#o", got, 0o600)
		}
	})
}

func TestMergePreManifestKeepsExistingAndCopiesAbsent(t *testing.T) {
	source := t.TempDir()
	writeMergeFile(t, source, "existing.txt", "image version", 0o644)
	makeMergeDir(t, source, "shareddir", 0o755)
	writeMergeFile(t, source, "fresh.txt", "fresh", 0o644)
	makeMergeDir(t, source, "newdir", 0o700)
	writeMergeFile(t, source, "newdir/inner.txt", "inner", 0o640)
	theirs := walkMergeTree(t, source)
	withMergeImageHome(t, source)

	volume := t.TempDir()
	writeMergeFile(t, volume, "existing.txt", "user version", 0o600)
	makeMergeDir(t, volume, "shareddir", 0o700)

	result, err := Merge(volume, MergeRequest{Theirs: theirs})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	assertNoMergeConflicts(t, result)
	if result.Kept != 2 {
		t.Fatalf("Kept = %d, want 2", result.Kept)
	}
	if got := readMergeFile(t, volume, "existing.txt"); got != "user version" {
		t.Fatalf("existing.txt = %q, want user version", got)
	}
	if got := mergePathMode(t, volume, "existing.txt"); got != 0o600 {
		t.Fatalf("existing.txt mode = %#o, want %#o", got, 0o600)
	}
	if got := mergePathMode(t, volume, "shareddir"); got != 0o700 {
		t.Fatalf("shareddir mode = %#o, want kept %#o", got, 0o700)
	}
	if got := readMergeFile(t, volume, "fresh.txt"); got != "fresh" {
		t.Fatalf("fresh.txt = %q, want copied", got)
	}
	if got := readMergeFile(t, volume, "newdir/inner.txt"); got != "inner" {
		t.Fatalf("newdir/inner.txt = %q, want copied", got)
	}
	if got := mergePathMode(t, volume, "newdir"); got != 0o700 {
		t.Fatalf("newdir mode = %#o, want %#o", got, 0o700)
	}
}

func TestMergeRemovesBaseDirectoriesOnlyWhenEmpty(t *testing.T) {
	baseTree := t.TempDir()
	makeMergeDir(t, baseTree, "emptied", 0o755)
	writeMergeFile(t, baseTree, "emptied/old.txt", "old", 0o644)
	makeMergeDir(t, baseTree, "kept", 0o755)
	base := walkMergeTree(t, baseTree)

	volume := t.TempDir()
	makeMergeDir(t, volume, "emptied", 0o755)
	writeMergeFile(t, volume, "emptied/old.txt", "old", 0o644)
	makeMergeDir(t, volume, "kept", 0o755)
	writeMergeFile(t, volume, "kept/user.txt", "user data", 0o644)

	source := t.TempDir()
	theirs := walkMergeTree(t, source)
	withMergeImageHome(t, source)

	result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	assertNoMergeConflicts(t, result)

	if _, err := os.Lstat(filepath.Join(volume, "emptied")); !os.IsNotExist(err) {
		t.Fatalf("emptied dir lstat error = %v, want not exist", err)
	}
	if got := readMergeFile(t, volume, "kept/user.txt"); got != "user data" {
		t.Fatalf("kept/user.txt = %q, want user data", got)
	}
}

func TestMergeRejectsInvalidManifestsWithoutChangingVolume(t *testing.T) {
	validBase := mergeManifest()
	validTheirs := mergeManifest()
	cases := []struct {
		name   string
		base   *Manifest
		theirs Manifest
	}{
		{
			name: "unsafe theirs path parent traversal",
			base: &validBase,
			theirs: mergeManifest(Entry{
				Path: "../escape", Kind: KindDir, Mode: 0o755,
			}),
		},
		{
			name: "unsafe base path parent traversal",
			base: new(mergeManifest(Entry{
				Path: "../escape", Kind: KindDir, Mode: 0o755,
			})),
			theirs: validTheirs,
		},
		{
			name: "unsafe theirs absolute path",
			base: &validBase,
			theirs: mergeManifest(Entry{
				Path: "/absolute", Kind: KindDir, Mode: 0o755,
			}),
		},
		{
			name: "unsafe theirs empty path",
			base: &validBase,
			theirs: mergeManifest(Entry{
				Path: "", Kind: KindDir, Mode: 0o755,
			}),
		},
		{
			name:   "wrong theirs version",
			base:   &validBase,
			theirs: Manifest{Version: 2},
		},
		{
			name:   "wrong base version",
			base:   new(Manifest{Version: 2}),
			theirs: validTheirs,
		},
		{
			name: "duplicate theirs path",
			base: &validBase,
			theirs: mergeManifest(
				mergeDirEntry("dup"),
				mergeDirEntry("dup"),
			),
		},
		{
			name: "malformed theirs file digest",
			base: &validBase,
			theirs: mergeManifest(Entry{
				Path: "file", Kind: KindFile, Mode: 0o644,
			}),
		},
		{
			name: "malformed theirs dir size",
			base: &validBase,
			theirs: mergeManifest(Entry{
				Path: "dir", Kind: KindDir, Mode: 0o755, Size: 1,
			}),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			volume := t.TempDir()
			writeMergeFile(t, volume, "keep.txt", "keep", 0o644)

			if _, err := Merge(volume, MergeRequest{Base: tc.base, Theirs: tc.theirs}); err == nil {
				t.Fatal("Merge succeeded, want error")
			}
			if got := readMergeFile(t, volume, "keep.txt"); got != "keep" {
				t.Fatalf("keep.txt = %q, want unchanged", got)
			}
			entries, err := os.ReadDir(volume)
			if err != nil {
				t.Fatalf("readdir volume: %v", err)
			}
			if len(entries) != 1 || entries[0].Name() != "keep.txt" {
				t.Fatalf("volume entries = %v, want only keep.txt", entries)
			}
		})
	}
}

func TestMergeStatMatchingBaseFileWithModeZeroSucceedsWithoutHashing(t *testing.T) {
	originalDigest := volumeDigestHook
	volumeDigestHook = func(path string) (string, error) {
		return "", fmt.Errorf("unexpected hash of stat-matching file %s", path)
	}
	t.Cleanup(func() { volumeDigestHook = originalDigest })

	base := mergeManifest(mergeFileEntry("locked.txt", "aaaa", 0o000))
	volume := t.TempDir()
	writeMergeFile(t, volume, "locked.txt", "bbbb", 0o000)

	source := t.TempDir()
	writeMergeFile(t, source, "locked.txt", "theirs", 0o644)
	theirs := walkMergeTree(t, source)
	withMergeImageHome(t, source)

	result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	assertNoMergeConflicts(t, result)
	if got := readMergeFile(t, volume, "locked.txt"); got != "theirs" {
		t.Fatalf("locked.txt = %q, want %q", got, "theirs")
	}
	if got := mergePathMode(t, volume, "locked.txt"); got != 0o644 {
		t.Fatalf("locked.txt mode = %#o, want %#o", got, 0o644)
	}
}

func TestMergePreManifestTreatsBlockedChildrenAsKept(t *testing.T) {
	source := t.TempDir()
	makeMergeDir(t, source, "blocked", 0o755)
	writeMergeFile(t, source, "blocked/child.txt", "image child", 0o644)
	writeMergeFile(t, source, "fresh.txt", "fresh", 0o644)
	theirs := walkMergeTree(t, source)
	withMergeImageHome(t, source)

	volume := t.TempDir()
	writeMergeFile(t, volume, "blocked", "user file", 0o600)

	result, err := Merge(volume, MergeRequest{Theirs: theirs})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	assertNoMergeConflicts(t, result)
	if result.Kept != 2 {
		t.Fatalf("Kept = %d, want 2 (the blocking file and its blocked child)", result.Kept)
	}
	if got := readMergeFile(t, volume, "blocked"); got != "user file" {
		t.Fatalf("blocked = %q, want user file", got)
	}
	if got := readMergeFile(t, volume, "fresh.txt"); got != "fresh" {
		t.Fatalf("fresh.txt = %q, want copied", got)
	}
}

func TestMergeDoesNotReviveSkippedUserDeletedDirectory(t *testing.T) {
	baseTree := t.TempDir()
	makeMergeDir(t, baseTree, "deleted", 0o755)
	base := walkMergeTree(t, baseTree)

	source := t.TempDir()
	makeMergeDir(t, source, "deleted", 0o755)
	writeMergeFile(t, source, "deleted/new.txt", "new", 0o644)
	theirs := walkMergeTree(t, source)
	withMergeImageHome(t, source)

	volume := t.TempDir()
	result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	assertNoMergeConflicts(t, result)
	if _, err := os.Lstat(filepath.Join(volume, "deleted")); !os.IsNotExist(err) {
		t.Fatalf("deleted dir lstat error = %v, want not exist", err)
	}
}

func TestMergeBlocksSymlinkedVolumeAncestor(t *testing.T) {
	outside := t.TempDir()
	volume := t.TempDir()
	makeMergeSymlink(t, volume, "escape", outside)

	source := t.TempDir()
	writeMergeFile(t, source, "escape/injected.txt", "injected", 0o644)
	theirs := walkMergeTree(t, source)
	withMergeImageHome(t, source)

	result, err := Merge(volume, MergeRequest{Base: new(mergeManifest()), Theirs: theirs})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if !reflect.DeepEqual(result.Conflicts, []string{"escape", "escape/injected.txt"}) {
		t.Fatalf("Conflicts = %v, want escape and its child blocked", result.Conflicts)
	}
	if _, err := os.Lstat(filepath.Join(outside, "injected.txt")); !os.IsNotExist(err) {
		t.Fatalf("outside/injected.txt lstat error = %v, want not exist", err)
	}
}

func TestEnsureParentDirectoriesUsesManifestDirectoryMode(t *testing.T) {
	root := t.TempDir()
	modes := map[string]fs.FileMode{
		"first":        0o701,
		"first/second": 0o711,
	}
	if err := ensureParentDirectories(root, "first/second/leaf.txt", modes); err != nil {
		t.Fatalf("ensureParentDirectories: %v", err)
	}
	if got := mergePathMode(t, root, "first"); got != 0o701 {
		t.Fatalf("first mode = %#o, want %#o", got, 0o701)
	}
	if got := mergePathMode(t, root, "first/second"); got != 0o711 {
		t.Fatalf("first/second mode = %#o, want %#o", got, 0o711)
	}
}
