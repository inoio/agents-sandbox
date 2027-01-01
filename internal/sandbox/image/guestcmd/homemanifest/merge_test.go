package homemanifest

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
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

func legacyReplacementBackupName() string {
	sum := sha256.Sum256([]byte("p"))
	return ".home-merge-backup-" + hex.EncodeToString(sum[:16])
}

func writeTestReplacementJournal(t *testing.T, root, target, backup string) string {
	t.Helper()
	journalPath, err := writeReplacementJournal(root, target, backup)
	if err != nil {
		t.Fatalf("writeReplacementJournal(%q, %q): %v", target, backup, err)
	}
	return journalPath
}

func mergeMetaEntries(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("readdir %s: %v", root, err)
	}
	var names []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".home-merge-") {
			names = append(names, entry.Name())
		}
	}
	return names
}

func assertNoMergeMetaEntries(t *testing.T, root string) {
	t.Helper()
	if entries := mergeMetaEntries(t, root); len(entries) != 0 {
		t.Fatalf("leftover merge entries in %s = %v, want none", root, entries)
	}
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

func TestMergeRejectsInvalidRoot(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	if _, err := Merge(missing, MergeRequest{Theirs: mergeManifest()}); err == nil {
		t.Fatal("Merge(missing) succeeded, want error")
	}

	root := t.TempDir()
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if _, err := Merge(file, MergeRequest{Theirs: mergeManifest()}); err == nil {
		t.Fatal("Merge(file) succeeded, want error")
	}
}

func TestMergePlanPropagatesDigestErrors(t *testing.T) {
	t.Run("removed path errors computing base digest", func(t *testing.T) {
		base := mergeManifest(mergeFileEntry("gone.txt", "base", 0o644))
		volume := t.TempDir()
		writeMergeFile(t, volume, "gone.txt", "user-edited", 0o644)
		source := t.TempDir()
		withMergeImageHome(t, source)
		stubHomemanifestHook(t, &volumeDigestHook, func(string) (string, error) {
			return "", errors.New("digest boom")
		})
		if _, err := Merge(volume, MergeRequest{Base: &base, Theirs: mergeManifest()}); err == nil {
			t.Fatal("Merge succeeded, want digest error")
		}
	})

	t.Run("added path errors computing theirs digest", func(t *testing.T) {
		theirs := mergeManifest(mergeFileEntry("new.txt", "theirs", 0o644))
		volume := t.TempDir()
		writeMergeFile(t, volume, "new.txt", "user-content", 0o644)
		source := t.TempDir()
		withMergeImageHome(t, source)
		stubHomemanifestHook(t, &volumeDigestHook, func(string) (string, error) {
			return "", errors.New("digest boom")
		})
		if _, err := Merge(volume, MergeRequest{Base: new(mergeManifest()), Theirs: theirs}); err == nil {
			t.Fatal("Merge succeeded, want digest error")
		}
	})

	t.Run("changed path errors computing theirs digest", func(t *testing.T) {
		base := mergeManifest(mergeFileEntry("app.txt", "base", 0o644))
		theirs := mergeManifest(mergeFileEntry("app.txt", "new-content", 0o600))
		volume := t.TempDir()
		writeMergeFile(t, volume, "app.txt", "user", 0o600)
		source := t.TempDir()
		withMergeImageHome(t, source)
		stubHomemanifestHook(t, &volumeDigestHook, func(string) (string, error) {
			return "", errors.New("digest boom")
		})
		if _, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs}); err == nil {
			t.Fatal("Merge succeeded, want digest error")
		}
	})

	t.Run("changed path errors computing base digest", func(t *testing.T) {
		base := mergeManifest(mergeFileEntry("app.txt", "base", 0o644))
		theirs := mergeManifest(mergeFileEntry("app.txt", "new-content", 0o600))
		volume := t.TempDir()
		writeMergeFile(t, volume, "app.txt", "user-edited", 0o644)
		source := t.TempDir()
		withMergeImageHome(t, source)
		stubHomemanifestHook(t, &volumeDigestHook, func(string) (string, error) {
			return "", errors.New("digest boom")
		})
		if _, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs}); err == nil {
			t.Fatal("Merge succeeded, want digest error")
		}
	})

	t.Run("load volume entry stat failure", func(t *testing.T) {
		volume := t.TempDir()
		target := filepath.Join(volume, "file.txt")
		original := lstatPath
		stubHomemanifestHook(t, &lstatPath, func(name string) (os.FileInfo, error) {
			if name == target {
				return nil, errors.New("stat boom")
			}
			return original(name)
		})
		theirs := mergeManifest(mergeFileEntry("file.txt", "x", 0o644))
		source := t.TempDir()
		withMergeImageHome(t, source)
		if _, err := Merge(volume, MergeRequest{Base: new(mergeManifest()), Theirs: theirs}); err == nil {
			t.Fatal("Merge succeeded, want stat error")
		}
	})
}

func TestVolumeMatchDefaultsAndDigestError(t *testing.T) {
	matchingFile := mergeFileEntry("x", "a", 0o600)
	volume := &volumeEntry{
		kind:          KindFile,
		mode:          0o600,
		size:          matchingFile.Size,
		mtimeUnixNano: mergeTestMtime,
	}
	if ok, err := volumeMatchesTheirs(volume, matchingFile); err != nil || !ok {
		t.Fatalf("volumeMatchesTheirs matching file = (%v, %v), want (true, nil)", ok, err)
	}

	bogus := Kind("bogus")
	if ok, err := volumeMatchesBase(&volumeEntry{kind: bogus}, Entry{Kind: bogus}); err != nil || ok {
		t.Fatalf("volumeMatchesBase unknown kind = (%v, %v), want (false, nil)", ok, err)
	}
	if ok, err := volumeMatchesTheirs(&volumeEntry{kind: bogus}, Entry{Kind: bogus}); err != nil || ok {
		t.Fatalf("volumeMatchesTheirs unknown kind = (%v, %v), want (false, nil)", ok, err)
	}

	stubHomemanifestHook(t, &volumeDigestHook, func(string) (string, error) {
		return "", errors.New("digest boom")
	})
	if _, err := volumeDigest(&volumeEntry{fullPath: "x"}); err == nil {
		t.Fatal("volumeDigest succeeded, want hook error")
	}
}

func TestMergeSkipsWriteUnderDeletedDirectoryAndKeepsSiblingWrite(t *testing.T) {
	base := mergeManifest(mergeDirEntry("deleted"))
	theirs := mergeManifest(
		mergeDirEntry("deleted"),
		mergeFileEntry("deleted/new.txt", "new", 0o644),
		mergeFileEntry("fresh.txt", "fresh", 0o644),
	)
	source := t.TempDir()
	writeMergeFile(t, source, "deleted/new.txt", "new", 0o644)
	writeMergeFile(t, source, "fresh.txt", "fresh", 0o644)
	withMergeImageHome(t, source)

	volume := t.TempDir()
	result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	assertNoMergeConflicts(t, result)
	if got := readMergeFile(t, volume, "fresh.txt"); got != "fresh" {
		t.Fatalf("fresh.txt = %q, want copied", got)
	}
	if _, err := os.Lstat(filepath.Join(volume, "deleted")); !os.IsNotExist(err) {
		t.Fatalf("deleted lstat error = %v, want not exist", err)
	}
}

func TestMergeImageRemovesPathAlreadyAbsentFromVolume(t *testing.T) {
	base := mergeManifest(mergeFileEntry("gone.txt", "old", 0o644))
	source := t.TempDir()
	withMergeImageHome(t, source)
	volume := t.TempDir()

	result, err := Merge(volume, MergeRequest{Base: &base, Theirs: mergeManifest()})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	assertNoMergeConflicts(t, result)
}

func TestMergeApplyPlanErrors(t *testing.T) {
	t.Run("remove file failure", func(t *testing.T) {
		base := mergeManifest(mergeFileEntry("gone.txt", "old", 0o644))
		volume := t.TempDir()
		writeMergeFile(t, volume, "gone.txt", "old", 0o644)
		source := t.TempDir()
		withMergeImageHome(t, source)
		stubHomemanifestHook(t, &removePath, func(string) error {
			return errors.New("remove boom")
		})
		if _, err := Merge(volume, MergeRequest{Base: &base, Theirs: mergeManifest()}); err == nil {
			t.Fatal("Merge succeeded, want remove error")
		}
	})

	t.Run("dir removal read failure", func(t *testing.T) {
		base := mergeManifest(mergeDirEntry("gone"))
		volume := t.TempDir()
		makeMergeDir(t, volume, "gone", 0o755)
		gonePath := filepath.Join(volume, "gone")
		source := t.TempDir()
		withMergeImageHome(t, source)
		original := readDirectory
		stubHomemanifestHook(t, &readDirectory, func(path string) ([]os.DirEntry, error) {
			if path == gonePath {
				return nil, errors.New("readdir boom")
			}
			return original(path)
		})
		if _, err := Merge(volume, MergeRequest{Base: &base, Theirs: mergeManifest()}); err == nil {
			t.Fatal("Merge succeeded, want readdir error")
		}
	})

	t.Run("write failure propagates", func(t *testing.T) {
		theirs := mergeManifest(mergeFileEntry("missing.txt", "x", 0o644))
		volume := t.TempDir()
		source := t.TempDir()
		withMergeImageHome(t, source)
		if _, err := Merge(volume, MergeRequest{Base: new(mergeManifest()), Theirs: theirs}); err == nil {
			t.Fatal("Merge succeeded, want write failure")
		}
	})
}

func TestApplyDirRemovalsBranches(t *testing.T) {
	t.Run("missing directory is skipped", func(t *testing.T) {
		root := t.TempDir()
		plan := newMergePlan()
		plan.dirRemovals = []string{"gone"}
		if err := applyDirRemovals(root, &plan, map[string]struct{}{}); err != nil {
			t.Fatalf("applyDirRemovals: %v", err)
		}
	})

	t.Run("stat failure is returned", func(t *testing.T) {
		root := t.TempDir()
		plan := newMergePlan()
		plan.dirRemovals = []string{"target"}
		stubHomemanifestHook(t, &lstatPath, func(string) (os.FileInfo, error) {
			return nil, errors.New("stat boom")
		})
		if err := applyDirRemovals(root, &plan, map[string]struct{}{}); err == nil {
			t.Fatal("applyDirRemovals succeeded, want stat error")
		}
	})

	t.Run("non-directory is skipped", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "target"), []byte("x"), 0o600); err != nil {
			t.Fatalf("write target: %v", err)
		}
		plan := newMergePlan()
		plan.dirRemovals = []string{"target"}
		if err := applyDirRemovals(root, &plan, map[string]struct{}{}); err != nil {
			t.Fatalf("applyDirRemovals: %v", err)
		}
	})

	t.Run("remove failure is returned", func(t *testing.T) {
		root := t.TempDir()
		makeMergeDir(t, root, "target", 0o755)
		plan := newMergePlan()
		plan.dirRemovals = []string{"target"}
		stubHomemanifestHook(t, &removePath, func(string) error {
			return errors.New("remove boom")
		})
		if err := applyDirRemovals(root, &plan, map[string]struct{}{}); err == nil {
			t.Fatal("applyDirRemovals succeeded, want remove error")
		}
	})
}

func TestMergeSkipsRequiredDirRemovalWithUserContent(t *testing.T) {
	base := mergeManifest(mergeDirEntry("q"))
	theirs := mergeManifest(mergeFileEntry("q", "now a file", 0o600))
	source := t.TempDir()
	writeMergeFile(t, source, "q", "now a file", 0o600)
	withMergeImageHome(t, source)

	volume := t.TempDir()
	makeMergeDir(t, volume, "q", 0o755)
	writeMergeFile(t, volume, "q/user.txt", "user data", 0o600)

	result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if want := []string{"q"}; !reflect.DeepEqual(result.Conflicts, want) {
		t.Fatalf("Conflicts = %v, want %v", result.Conflicts, want)
	}
	if got := readMergeFile(t, volume, "q/user.txt"); got != "user data" {
		t.Fatalf("q/user.txt = %q, want kept", got)
	}
}

func TestMergeRemovesDirectoriesDeepestFirst(t *testing.T) {
	base := mergeManifest(
		mergeDirEntry("deep"),
		mergeDirEntry("deep/nested"),
		mergeDirEntry("shallow"),
	)
	source := t.TempDir()
	withMergeImageHome(t, source)
	volume := t.TempDir()
	makeMergeDir(t, volume, "deep/nested", 0o755)
	makeMergeDir(t, volume, "shallow", 0o755)

	if _, err := Merge(volume, MergeRequest{Base: &base, Theirs: mergeManifest()}); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	for _, relative := range []string{"deep/nested", "deep", "shallow"} {
		if _, err := os.Lstat(filepath.Join(volume, filepath.FromSlash(relative))); !os.IsNotExist(err) {
			t.Fatalf("%s lstat error = %v, want not exist", relative, err)
		}
	}
}

func TestApplyWriteBranches(t *testing.T) {
	t.Run("ancestor stat failure", func(t *testing.T) {
		root := t.TempDir()
		stubHomemanifestHook(t, &lstatPath, func(string) (os.FileInfo, error) {
			return nil, errors.New("stat boom")
		})
		if _, err := applyWrite(root, t.TempDir(), Entry{Path: "a/b.txt", Kind: KindFile}, nil); err == nil {
			t.Fatal("applyWrite succeeded, want ancestor stat error")
		}
	})

	for _, kind := range []Kind{KindFile, KindSymlink} {
		t.Run("parent directory failure for "+string(kind), func(t *testing.T) {
			root := t.TempDir()
			makeMergeDir(t, root, "a", 0o755)
			parent := filepath.Join(root, "a")
			original := lstatPath
			calls := 0
			stubHomemanifestHook(t, &lstatPath, func(name string) (os.FileInfo, error) {
				if name == parent {
					calls++
					if calls > 1 {
						return nil, errors.New("parent stat boom")
					}
				}
				return original(name)
			})
			entry := Entry{Path: "a/leaf", Kind: kind, Mode: 0o644, Target: "target"}
			if _, err := applyWrite(root, t.TempDir(), entry, nil); err == nil {
				t.Fatalf("applyWrite(%s) succeeded, want parent failure", kind)
			}
		})
	}

	t.Run("unknown kind", func(t *testing.T) {
		root := t.TempDir()
		if _, err := applyWrite(root, t.TempDir(), Entry{Path: "x", Kind: Kind("bogus")}, nil); err == nil {
			t.Fatal("applyWrite succeeded, want unknown kind error")
		}
	})
}

func TestWriteDirectoryEntryErrors(t *testing.T) {
	t.Run("parent directory failure", func(t *testing.T) {
		root := t.TempDir()
		writeMergeFile(t, root, "a", "file", 0o644)
		entry := mergeDirEntry("a/b")
		if err := writeDirectoryEntry(root, entry, filepath.Join(root, "a", "b"), nil); err == nil {
			t.Fatal("writeDirectoryEntry succeeded, want parent failure")
		}
	})

	t.Run("path exists as file", func(t *testing.T) {
		root := t.TempDir()
		writeMergeFile(t, root, "p", "file", 0o644)
		entry := mergeDirEntry("p")
		if err := writeDirectoryEntry(root, entry, filepath.Join(root, "p"), nil); err == nil {
			t.Fatal("writeDirectoryEntry succeeded, want non-directory error")
		}
	})

	t.Run("mkdir failure", func(t *testing.T) {
		root := t.TempDir()
		stubHomemanifestHook(t, &makeDirectory, func(string, fs.FileMode) error {
			return errors.New("mkdir boom")
		})
		entry := mergeDirEntry("new")
		if err := writeDirectoryEntry(root, entry, filepath.Join(root, "new"), nil); err == nil {
			t.Fatal("writeDirectoryEntry succeeded, want mkdir error")
		}
	})

	t.Run("stat failure", func(t *testing.T) {
		root := t.TempDir()
		stubHomemanifestHook(t, &lstatPath, func(string) (os.FileInfo, error) {
			return nil, errors.New("stat boom")
		})
		entry := mergeDirEntry("p")
		if err := writeDirectoryEntry(root, entry, filepath.Join(root, "p"), nil); err == nil {
			t.Fatal("writeDirectoryEntry succeeded, want stat error")
		}
	})

	t.Run("chmod failure", func(t *testing.T) {
		root := t.TempDir()
		makeMergeDir(t, root, "p", 0o755)
		stubHomemanifestHook(t, &chmodPath, func(string, fs.FileMode) error {
			return errors.New("chmod boom")
		})
		entry := mergeDirEntry("p")
		if err := writeDirectoryEntry(root, entry, filepath.Join(root, "p"), nil); err == nil {
			t.Fatal("writeDirectoryEntry succeeded, want chmod error")
		}
	})
}

func TestWriteFileEntryErrors(t *testing.T) {
	const content = "content"
	cases := []struct {
		name    string
		prepare func(t *testing.T, source string)
		hook    func(t *testing.T, source, fullPath string)
	}{
		{
			name:    "missing source",
			prepare: func(*testing.T, string) {},
			hook:    nil,
		},
		{
			name: "source not regular",
			prepare: func(t *testing.T, source string) {
				makeMergeDir(t, source, "file.txt", 0o755)
			},
			hook: nil,
		},
		{
			name: "open source failure",
			prepare: func(t *testing.T, source string) {
				writeMergeFile(t, source, "file.txt", content, 0o644)
			},
			hook: func(t *testing.T, _, _ string) {
				stubHomemanifestHook(t, &openPath, func(string) (*os.File, error) {
					return nil, errors.New("open boom")
				})
			},
		},
		{
			name: "create temp failure",
			prepare: func(t *testing.T, source string) {
				writeMergeFile(t, source, "file.txt", content, 0o644)
			},
			hook: func(t *testing.T, _, _ string) {
				stubHomemanifestHook(t, &createTempFile, func(string, string) (*os.File, error) {
					return nil, errors.New("create temp boom")
				})
			},
		},
		{
			name: "copy failure",
			prepare: func(t *testing.T, source string) {
				writeMergeFile(t, source, "file.txt", content, 0o644)
			},
			hook: func(t *testing.T, _, _ string) {
				stubHomemanifestHook(t, &copyContents, func(io.Writer, io.Reader) (int64, error) {
					return 0, errors.New("copy boom")
				})
			},
		},
		{
			name: "content mismatch",
			prepare: func(t *testing.T, source string) {
				writeMergeFile(t, source, "file.txt", "different", 0o644)
			},
			hook: nil,
		},
		{
			name: "close temp failure",
			prepare: func(t *testing.T, source string) {
				writeMergeFile(t, source, "file.txt", content, 0o644)
			},
			hook: func(t *testing.T, _, _ string) {
				stubHomemanifestHook(t, &closeTempFile, func(*os.File) error {
					return errors.New("close boom")
				})
			},
		},
		{
			name: "chtimes failure",
			prepare: func(t *testing.T, source string) {
				writeMergeFile(t, source, "file.txt", content, 0o644)
			},
			hook: func(t *testing.T, _, _ string) {
				stubHomemanifestHook(t, &chtimesPath, func(string, time.Time, time.Time) error {
					return errors.New("chtimes boom")
				})
			},
		},
		{
			name: "chmod failure",
			prepare: func(t *testing.T, source string) {
				writeMergeFile(t, source, "file.txt", content, 0o644)
			},
			hook: func(t *testing.T, _, _ string) {
				stubHomemanifestHook(t, &chmodPath, func(string, fs.FileMode) error {
					return errors.New("chmod boom")
				})
			},
		},
		{
			name: "rename failure",
			prepare: func(t *testing.T, source string) {
				writeMergeFile(t, source, "file.txt", content, 0o644)
			},
			hook: func(t *testing.T, _, _ string) {
				stubHomemanifestHook(t, &renamePath, func(string, string) error {
					return errors.New("rename boom")
				})
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source := t.TempDir()
			destination := t.TempDir()
			tc.prepare(t, source)
			fullPath := filepath.Join(destination, "file.txt")
			if tc.hook != nil {
				tc.hook(t, source, fullPath)
			}
			entry := mergeFileEntry("file.txt", content, 0o644)
			if err := writeFileEntry(source, entry, fullPath); err == nil {
				t.Fatalf("writeFileEntry succeeded, want error")
			}
		})
	}
}

func TestWriteSymlinkEntryErrors(t *testing.T) {
	cases := []struct {
		name string
		hook func(t *testing.T)
	}{
		{
			name: "create temp failure",
			hook: func(t *testing.T) {
				stubHomemanifestHook(t, &createTempFile, func(string, string) (*os.File, error) {
					return nil, errors.New("create temp boom")
				})
			},
		},
		{
			name: "close temp failure",
			hook: func(t *testing.T) {
				stubHomemanifestHook(t, &closeTempFile, func(*os.File) error {
					return errors.New("close boom")
				})
			},
		},
		{
			name: "remove temp failure",
			hook: func(t *testing.T) {
				stubHomemanifestHook(t, &removePath, func(string) error {
					return errors.New("remove boom")
				})
			},
		},
		{
			name: "symlink failure",
			hook: func(t *testing.T) {
				stubHomemanifestHook(t, &symlinkPath, func(string, string) error {
					return errors.New("symlink boom")
				})
			},
		},
		{
			name: "rename failure",
			hook: func(t *testing.T) {
				stubHomemanifestHook(t, &renamePath, func(string, string) error {
					return errors.New("rename boom")
				})
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			destination := t.TempDir()
			tc.hook(t)
			entry := Entry{Path: "link", Kind: KindSymlink, Mode: 0o777, Target: "target"}
			if err := writeSymlinkEntry(entry, filepath.Join(destination, "link")); err == nil {
				t.Fatalf("writeSymlinkEntry succeeded, want error")
			}
		})
	}
}

func TestEnsureParentDirectoriesErrors(t *testing.T) {
	t.Run("file parent", func(t *testing.T) {
		root := t.TempDir()
		writeMergeFile(t, root, "a", "file", 0o644)
		if err := ensureParentDirectories(root, "a/b", nil); err == nil {
			t.Fatal("ensureParentDirectories succeeded, want non-directory error")
		}
	})

	t.Run("mkdir failure", func(t *testing.T) {
		root := t.TempDir()
		stubHomemanifestHook(t, &makeDirectory, func(string, fs.FileMode) error {
			return errors.New("mkdir boom")
		})
		if err := ensureParentDirectories(root, "a/b", nil); err == nil {
			t.Fatal("ensureParentDirectories succeeded, want mkdir error")
		}
	})

	t.Run("chmod failure", func(t *testing.T) {
		root := t.TempDir()
		stubHomemanifestHook(t, &chmodPath, func(string, fs.FileMode) error {
			return errors.New("chmod boom")
		})
		if err := ensureParentDirectories(root, "a/b", nil); err == nil {
			t.Fatal("ensureParentDirectories succeeded, want chmod error")
		}
	})

	t.Run("stat failure", func(t *testing.T) {
		root := t.TempDir()
		stubHomemanifestHook(t, &lstatPath, func(string) (os.FileInfo, error) {
			return nil, errors.New("stat boom")
		})
		if err := ensureParentDirectories(root, "a/b", nil); err == nil {
			t.Fatal("ensureParentDirectories succeeded, want stat error")
		}
	})
}

func TestLoadVolumeEntryErrors(t *testing.T) {
	t.Run("ancestor stat failure", func(t *testing.T) {
		root := t.TempDir()
		stubHomemanifestHook(t, &lstatPath, func(string) (os.FileInfo, error) {
			return nil, errors.New("stat boom")
		})
		if _, _, err := loadVolumeEntry(root, "a/b"); err == nil {
			t.Fatal("loadVolumeEntry succeeded, want ancestor stat error")
		}
	})

	t.Run("entry stat failure", func(t *testing.T) {
		root := t.TempDir()
		target := filepath.Join(root, "file")
		original := lstatPath
		stubHomemanifestHook(t, &lstatPath, func(name string) (os.FileInfo, error) {
			if name == target {
				return nil, errors.New("stat boom")
			}
			return original(name)
		})
		if _, _, err := loadVolumeEntry(root, "file"); err == nil {
			t.Fatal("loadVolumeEntry succeeded, want stat error")
		}
	})

	t.Run("symlink read failure", func(t *testing.T) {
		root := t.TempDir()
		makeMergeSymlink(t, root, "link", "target")
		stubHomemanifestHook(t, &readlinkPath, func(string) (string, error) {
			return "", errors.New("readlink boom")
		})
		if _, _, err := loadVolumeEntry(root, "link"); err == nil {
			t.Fatal("loadVolumeEntry succeeded, want readlink error")
		}
	})

	t.Run("unsupported type is opaque", func(t *testing.T) {
		root := t.TempDir()
		if err := syscall.Mkfifo(filepath.Join(root, "fifo"), 0o600); err != nil {
			t.Skipf("mkfifo unsupported: %v", err)
		}
		entry, exists, err := loadVolumeEntry(root, "fifo")
		if err != nil || !exists {
			t.Fatalf("loadVolumeEntry(fifo) = (%v, %v, %v), want an opaque entry", entry, exists, err)
		}
		if entry.kind != kindOpaque {
			t.Fatalf("loadVolumeEntry(fifo).kind = %q, want %q", entry.kind, kindOpaque)
		}
	})
}

func TestMergeModeChangeOnBaseFileIsAConflict(t *testing.T) {
	t.Run("image removes base file whose mode the user changed", func(t *testing.T) {
		base := mergeManifest(mergeFileEntry("locked.txt", "old", 0o644))
		volume := t.TempDir()
		writeMergeFile(t, volume, "locked.txt", "old", 0o600)
		source := t.TempDir()
		withMergeImageHome(t, source)

		result, err := Merge(volume, MergeRequest{Base: &base, Theirs: mergeManifest()})
		if err != nil {
			t.Fatalf("Merge: %v", err)
		}
		if want := []string{"locked.txt"}; !reflect.DeepEqual(result.Conflicts, want) {
			t.Fatalf("Conflicts = %v, want %v", result.Conflicts, want)
		}
		if got := readMergeFile(t, volume, "locked.txt"); got != "old" {
			t.Fatalf("locked.txt = %q, want kept", got)
		}
		if got := mergePathMode(t, volume, "locked.txt"); got != 0o600 {
			t.Fatalf("locked.txt mode = %#o, want kept %#o", got, 0o600)
		}
	})

	t.Run("image changes base file whose mode the user changed", func(t *testing.T) {
		base := mergeManifest(mergeFileEntry("locked.txt", "old", 0o644))
		volume := t.TempDir()
		writeMergeFile(t, volume, "locked.txt", "old", 0o600)
		source := t.TempDir()
		writeMergeFile(t, source, "locked.txt", "new", 0o644)
		theirs := walkMergeTree(t, source)
		withMergeImageHome(t, source)

		result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
		if err != nil {
			t.Fatalf("Merge: %v", err)
		}
		if want := []string{"locked.txt"}; !reflect.DeepEqual(result.Conflicts, want) {
			t.Fatalf("Conflicts = %v, want %v", result.Conflicts, want)
		}
		if got := readMergeFile(t, volume, "locked.txt"); got != "old" {
			t.Fatalf("locked.txt = %q, want kept", got)
		}
		if got := mergePathMode(t, volume, "locked.txt"); got != 0o600 {
			t.Fatalf("locked.txt mode = %#o, want kept %#o", got, 0o600)
		}
	})
}

func TestMergeUpdatesImageChangedWhenStatTupleMatchesBase(t *testing.T) {
	base := mergeManifest(mergeFileEntry("app.conf", "old", 0o644))
	volume := t.TempDir()
	writeMergeFile(t, volume, "app.conf", "old", 0o644)

	source := t.TempDir()
	writeMergeFile(t, source, "app.conf", "new", 0o644)
	theirs := walkMergeTree(t, source)
	withMergeImageHome(t, source)

	result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	assertNoMergeConflicts(t, result)
	if got := readMergeFile(t, volume, "app.conf"); got != "new" {
		t.Fatalf("app.conf = %q, want updated to image content", got)
	}
}

func TestMergeBaseStatMatchUpdatesWithoutHashingVolume(t *testing.T) {
	stubHomemanifestHook(t, &volumeDigestHook, func(string) (string, error) {
		return "", errors.New("unexpected hash of stat-matching file")
	})
	base := mergeManifest(mergeFileEntry("app.conf", "old", 0o644))
	volume := t.TempDir()
	writeMergeFile(t, volume, "app.conf", "old", 0o644)

	source := t.TempDir()
	writeMergeFileWithMtime(t, source, "app.conf", "new content", 0o644, mergeTestMtime+1)
	theirs := walkMergeTree(t, source)
	withMergeImageHome(t, source)

	result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	assertNoMergeConflicts(t, result)
	if got := readMergeFile(t, volume, "app.conf"); got != "new content" {
		t.Fatalf("app.conf = %q, want updated to image content", got)
	}
}

func TestMergeKeepsSpecialFileConflict(t *testing.T) {
	if err := syscall.Mkfifo(filepath.Join(t.TempDir(), "probe"), 0o600); err != nil {
		t.Skipf("mkfifo unsupported: %v", err)
	}

	t.Run("image adds path where volume has a fifo", func(t *testing.T) {
		volume := t.TempDir()
		fifo := filepath.Join(volume, "pipe")
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatalf("mkfifo: %v", err)
		}
		theirs := mergeManifest(mergeFileEntry("pipe", "image", 0o644))
		withMergeImageHome(t, t.TempDir())

		result, err := Merge(volume, MergeRequest{Base: new(mergeManifest()), Theirs: theirs})
		if err != nil {
			t.Fatalf("Merge: %v", err)
		}
		if want := []string{"pipe"}; !reflect.DeepEqual(result.Conflicts, want) {
			t.Fatalf("Conflicts = %v, want %v", result.Conflicts, want)
		}
		info, err := os.Lstat(fifo)
		if err != nil {
			t.Fatalf("lstat fifo: %v", err)
		}
		if info.Mode()&os.ModeNamedPipe == 0 {
			t.Fatalf("fifo mode = %v, want named pipe kept", info.Mode())
		}
	})

	t.Run("image changes path where volume has a fifo", func(t *testing.T) {
		base := mergeManifest(mergeFileEntry("pipe", "old", 0o644))
		volume := t.TempDir()
		fifo := filepath.Join(volume, "pipe")
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatalf("mkfifo: %v", err)
		}
		source := t.TempDir()
		writeMergeFile(t, source, "pipe", "new", 0o644)
		theirs := walkMergeTree(t, source)
		withMergeImageHome(t, source)

		result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
		if err != nil {
			t.Fatalf("Merge: %v", err)
		}
		if want := []string{"pipe"}; !reflect.DeepEqual(result.Conflicts, want) {
			t.Fatalf("Conflicts = %v, want %v", result.Conflicts, want)
		}
	})
}

func TestMergeRejectsUnsupportedImageManifestKind(t *testing.T) {
	theirs := manifestWithUnknownKind()
	if _, err := Merge(t.TempDir(), MergeRequest{Base: new(mergeManifest()), Theirs: theirs}); err == nil {
		t.Fatal("Merge succeeded, want unsupported manifest kind error")
	}
}

func manifestWithUnknownKind() Manifest {
	return mergeManifest(Entry{Path: "socket", Kind: Kind("socket"), Mode: 0o600})
}

func TestMergeFailureRollsBackAndRetryCompletesReplacement(t *testing.T) {
	t.Run("directory replaced by image file", func(t *testing.T) {
		base := mergeManifest(mergeDirEntry("p"))
		volume := t.TempDir()
		makeMergeDir(t, volume, "p", 0o755)
		source := t.TempDir()
		writeMergeFile(t, source, "p", "now a file", 0o600)
		theirs := walkMergeTree(t, source)
		withMergeImageHome(t, source)

		originalRename := renamePath
		failInstall := true
		stubHomemanifestHook(t, &renamePath, func(oldPath, newPath string) error {
			if failInstall && filepath.Base(newPath) == "p" &&
				strings.HasPrefix(filepath.Base(oldPath), ".home-merge-") &&
				!strings.HasPrefix(filepath.Base(oldPath), ".home-merge-backup-") {
				return errors.New("install boom")
			}
			return originalRename(oldPath, newPath)
		})

		if _, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs}); err == nil {
			t.Fatal("Merge succeeded, want install failure")
		}
		info, err := os.Lstat(filepath.Join(volume, "p"))
		if err != nil {
			t.Fatalf("lstat p after rollback: %v", err)
		}
		if !info.IsDir() {
			t.Fatalf("p mode = %v, want original directory restored", info.Mode())
		}
		assertNoMergeMetaEntries(t, volume)

		failInstall = false
		result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
		if err != nil {
			t.Fatalf("retry Merge: %v", err)
		}
		assertNoMergeConflicts(t, result)
		if got := readMergeFile(t, volume, "p"); got != "now a file" {
			t.Fatalf("p = %q, want replaced file", got)
		}
		if got := mergePathMode(t, volume, "p"); got != 0o600 {
			t.Fatalf("p mode = %#o, want %#o", got, 0o600)
		}
	})

	t.Run("file replaced by image directory with child", func(t *testing.T) {
		base := mergeManifest(mergeFileEntry("p", "base file", 0o644))
		volume := t.TempDir()
		writeMergeFile(t, volume, "p", "base file", 0o644)
		source := t.TempDir()
		makeMergeDir(t, source, "p", 0o755)
		writeMergeFile(t, source, "p/inside.txt", "inside", 0o640)
		theirs := walkMergeTree(t, source)
		withMergeImageHome(t, source)

		originalRename := renamePath
		failInstall := true
		stubHomemanifestHook(t, &renamePath, func(oldPath, newPath string) error {
			if failInstall && strings.HasSuffix(filepath.ToSlash(newPath), "p/inside.txt") {
				return errors.New("install child boom")
			}
			return originalRename(oldPath, newPath)
		})

		if _, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs}); err == nil {
			t.Fatal("Merge succeeded, want install failure")
		}
		if got := readMergeFile(t, volume, "p"); got != "base file" {
			t.Fatalf("p = %q, want original file restored", got)
		}

		failInstall = false
		result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
		if err != nil {
			t.Fatalf("retry Merge: %v", err)
		}
		assertNoMergeConflicts(t, result)
		if got := readMergeFile(t, volume, "p/inside.txt"); got != "inside" {
			t.Fatalf("p/inside.txt = %q, want copied", got)
		}
		if got := mergePathMode(t, volume, "p"); got != 0o755 {
			t.Fatalf("p mode = %#o, want directory %#o", got, 0o755)
		}
	})
}

func TestMergeRecoversInterruptedReplacementAfterCrash(t *testing.T) {
	base := mergeManifest(mergeDirEntry("p"))
	volume := t.TempDir()
	makeMergeDir(t, volume, "p", 0o755)
	// Simulate a crash after the old directory was journaled and set aside and
	// before the replacement file was installed: the path is absent, the
	// journal names the backup, and only the backup remains.
	backup := filepath.Join(volume, ".home-merge-backup-crash")
	writeTestReplacementJournal(t, volume, "p", backup)
	if err := os.Rename(filepath.Join(volume, "p"), backup); err != nil {
		t.Fatalf("simulate crash set-aside: %v", err)
	}
	source := t.TempDir()
	writeMergeFile(t, source, "p", "now a file", 0o600)
	theirs := walkMergeTree(t, source)
	withMergeImageHome(t, source)

	result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	assertNoMergeConflicts(t, result)
	if got := readMergeFile(t, volume, "p"); got != "now a file" {
		t.Fatalf("p = %q, want replacement installed", got)
	}
	assertNoMergeMetaEntries(t, volume)
}

func TestMergeRecoveryIgnoresUnjournaledBackupLikeUserEntries(t *testing.T) {
	base := mergeManifest(mergeDirEntry("p"))
	volume := t.TempDir()
	makeMergeDir(t, volume, "p", 0o755)
	writeMergeFile(t, volume, "p/user-data", "precious user data", 0o600)
	// An ordinary user file that happens to carry the legacy deterministic
	// backup name (and a journal-like user file) must never be interpreted as
	// merge ownership.
	legacyBackup := filepath.Join(volume, legacyReplacementBackupName())
	writeMergeFile(t, volume, legacyReplacementBackupName(), "ordinary user file", 0o600)
	writeMergeFile(t, volume, ".home-merge-journal-notes", "ordinary journal-like user file", 0o600)
	source := t.TempDir()
	withMergeImageHome(t, source)

	result, err := Merge(volume, MergeRequest{Base: &base, Theirs: base})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	assertNoMergeConflicts(t, result)
	if got := readMergeFile(t, volume, "p/user-data"); got != "precious user data" {
		t.Fatalf("p/user-data = %q, want user data preserved", got)
	}
	if got := readMergeFile(t, volume, legacyReplacementBackupName()); got != "ordinary user file" {
		t.Fatalf("legacy backup-like file = %q, want untouched", got)
	}
	if got := readMergeFile(t, volume, ".home-merge-journal-notes"); got != "ordinary journal-like user file" {
		t.Fatalf("journal-like user file = %q, want untouched", got)
	}
	if info, err := os.Lstat(legacyBackup); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("legacy backup-like file stat = (%v, %v), want regular user file", info, err)
	}
}

func TestMergeReplacementDoesNotClobberBackupLikeSibling(t *testing.T) {
	base := mergeManifest(mergeDirEntry("p"))
	volume := t.TempDir()
	makeMergeDir(t, volume, "p", 0o755)
	legacyName := legacyReplacementBackupName()
	writeMergeFile(t, volume, legacyName, "ordinary user file", 0o600)
	source := t.TempDir()
	writeMergeFile(t, source, "p", "now a file", 0o600)
	theirs := walkMergeTree(t, source)
	withMergeImageHome(t, source)

	result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	assertNoMergeConflicts(t, result)
	if got := readMergeFile(t, volume, "p"); got != "now a file" {
		t.Fatalf("p = %q, want replacement installed", got)
	}
	if got := readMergeFile(t, volume, legacyName); got != "ordinary user file" {
		t.Fatalf("backup-like sibling = %q, want untouched", got)
	}
	if got := mergeMetaEntries(t, volume); !reflect.DeepEqual(got, []string{legacyName}) {
		t.Fatalf("merge entries = %v, want only the user's backup-like file", got)
	}
}

func TestMergeReplacementAllocatesAnotherNameWhenCandidateExists(t *testing.T) {
	base := mergeManifest(mergeDirEntry("p"))
	volume := t.TempDir()
	makeMergeDir(t, volume, "p", 0o755)
	collision := ".home-merge-backup-collision"
	writeMergeFile(t, volume, collision, "ordinary user file", 0o600)
	suffixes := []string{"collision", "fresh"}
	stubHomemanifestHook(t, &replacementRandomSuffix, func() string {
		next := suffixes[0]
		suffixes = suffixes[1:]
		return next
	})
	source := t.TempDir()
	writeMergeFile(t, source, "p", "now a file", 0o600)
	theirs := walkMergeTree(t, source)
	withMergeImageHome(t, source)

	result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	assertNoMergeConflicts(t, result)
	if got := readMergeFile(t, volume, collision); got != "ordinary user file" {
		t.Fatalf("existing collision file = %q, want untouched", got)
	}
	if got := readMergeFile(t, volume, "p"); got != "now a file" {
		t.Fatalf("p = %q, want replacement installed", got)
	}
	if got := mergeMetaEntries(t, volume); !reflect.DeepEqual(got, []string{collision}) {
		t.Fatalf("merge entries = %v, want only the existing collision file", got)
	}
}

func TestMergeRecoverySkipsBlockedAncestors(t *testing.T) {
	t.Run("recovery skips looping symlink ancestor", func(t *testing.T) {
		root := t.TempDir()
		makeMergeSymlink(t, root, ".config", ".config")
		backup := filepath.Join(root, ".config", ".home-merge-backup-test")
		writeTestReplacementJournal(t, root, ".config/app.conf", backup)
		if err := recoverInterruptedReplacements(root); err != nil {
			t.Fatalf("recoverInterruptedReplacements: %v", err)
		}
		info, err := os.Lstat(filepath.Join(root, ".config"))
		if err != nil {
			t.Fatalf("lstat .config: %v", err)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			t.Fatal(".config symlink was replaced; want user symlink kept")
		}
	})

	t.Run("merge keeps looping symlink ancestor", func(t *testing.T) {
		volume := t.TempDir()
		makeMergeSymlink(t, volume, ".config", ".config")
		base := mergeManifest(
			mergeDirEntry(".config"),
			mergeFileEntry(".config/app.conf", "old", 0o644),
		)
		theirs := mergeManifest(
			mergeDirEntry(".config"),
			mergeFileEntry(".config/app.conf", "new", 0o644),
		)
		result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
		if err != nil {
			t.Fatalf("Merge: %v", err)
		}
		assertNoMergeConflicts(t, result)
		info, err := os.Lstat(filepath.Join(volume, ".config"))
		if err != nil {
			t.Fatalf("lstat .config: %v", err)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			t.Fatal(".config symlink was replaced; want user symlink kept")
		}
	})

	t.Run("recovery reports blocked ancestor stat error", func(t *testing.T) {
		root := t.TempDir()
		backup := filepath.Join(root, ".config", ".home-merge-backup-test")
		writeTestReplacementJournal(t, root, ".config/app.conf", backup)
		parent := filepath.Join(root, ".config")
		original := lstatPath
		stubHomemanifestHook(t, &lstatPath, func(name string) (os.FileInfo, error) {
			if name == parent {
				return nil, errors.New("ancestor stat boom")
			}
			return original(name)
		})
		if err := recoverInterruptedReplacements(root); err == nil {
			t.Fatal("recoverInterruptedReplacements succeeded, want ancestor stat error")
		}
	})
}

func TestMergeAbandonedBlockedReplacementCannotDeleteLaterUserData(t *testing.T) {
	root := t.TempDir()
	makeMergeDir(t, root, "a", 0o755)
	writeMergeFile(t, root, "a/p", "base", 0o644)
	backup := filepath.Join(root, "a", ".home-merge-backup-old")
	if err := os.Rename(filepath.Join(root, "a/p"), backup); err != nil {
		t.Fatalf("simulate interrupted replacement: %v", err)
	}
	journal := writeTestReplacementJournal(t, root, "a/p", backup)

	// The user moves a aside and replaces it with a symlink, and a later image
	// removes a. Recovery skips the blocked replacement, then the merge succeeds
	// and advances the recorded manifest.
	aside := filepath.Join(root, "a-aside")
	if err := os.Rename(filepath.Join(root, "a"), aside); err != nil {
		t.Fatalf("move a aside: %v", err)
	}
	makeMergeSymlink(t, root, "a", "a-aside")
	source := t.TempDir()
	withMergeImageHome(t, source)
	base := mergeManifest(
		mergeDirEntry("a"),
		mergeFileEntry("a/p", "base", 0o644),
	)
	if _, err := Merge(root, MergeRequest{Base: &base, Theirs: mergeManifest()}); err != nil {
		t.Fatalf("baseline Merge: %v", err)
	}
	if _, err := os.Lstat(journal); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("blocked replacement journal stat = %v, want removed", err)
	}

	// The user restores a and creates new data under a/p.
	if err := os.Remove(filepath.Join(root, "a")); err != nil {
		t.Fatalf("remove a symlink: %v", err)
	}
	if err := os.Rename(aside, filepath.Join(root, "a")); err != nil {
		t.Fatalf("restore a: %v", err)
	}
	writeMergeFile(t, root, "a/p/user-data", "precious", 0o644)

	// A later unrelated image merge must not revive the abandoned journal.
	writeMergeFile(t, source, "b.txt", "new", 0o644)
	newerBase := mergeManifest()
	newerTheirs := mergeManifest(mergeFileEntry("b.txt", "new", 0o644))
	result, err := Merge(root, MergeRequest{Base: &newerBase, Theirs: newerTheirs})
	if err != nil {
		t.Fatalf("later Merge: %v", err)
	}
	assertNoMergeConflicts(t, result)
	if got := readMergeFile(t, root, "a/p/user-data"); got != "precious" {
		t.Fatalf("a/p/user-data = %q, want preserved", got)
	}
	if got := readMergeFile(t, root, "a/.home-merge-backup-old"); got != "base" {
		t.Fatalf("backup = %q, want preserved", got)
	}
}

func TestMergeRecoveryErrors(t *testing.T) {
	t.Run("merge propagates recovery stat error", func(t *testing.T) {
		root := t.TempDir()
		base := mergeManifest(mergeFileEntry("x", "old", 0o644))
		backup := filepath.Join(root, ".home-merge-backup-test")
		writeTestReplacementJournal(t, root, "x", backup)
		original := lstatPath
		stubHomemanifestHook(t, &lstatPath, func(name string) (os.FileInfo, error) {
			if name == backup {
				return nil, errors.New("backup stat boom")
			}
			return original(name)
		})
		if _, err := Merge(root, MergeRequest{Base: &base, Theirs: base}); err == nil {
			t.Fatal("Merge succeeded, want recovery stat error")
		}
	})

	t.Run("apply plan dir removal error rolls back replacement", func(t *testing.T) {
		base := mergeManifest(
			mergeFileEntry("p", "base file", 0o644),
			mergeDirEntry("gone"),
		)
		volume := t.TempDir()
		writeMergeFile(t, volume, "p", "base file", 0o644)
		makeMergeDir(t, volume, "gone", 0o755)
		source := t.TempDir()
		makeMergeDir(t, source, "p", 0o755)
		writeMergeFile(t, source, "p/inside.txt", "inside", 0o640)
		theirs := walkMergeTree(t, source)
		withMergeImageHome(t, source)
		gonePath := filepath.Join(volume, "gone")
		original := readDirectory
		stubHomemanifestHook(t, &readDirectory, func(path string) ([]os.DirEntry, error) {
			if path == gonePath {
				return nil, errors.New("dir removal read boom")
			}
			return original(path)
		})
		if _, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs}); err == nil {
			t.Fatal("Merge succeeded, want dir removal error")
		}
		if got := readMergeFile(t, volume, "p"); got != "base file" {
			t.Fatalf("p = %q, want base file restored by rollback", got)
		}
		assertNoMergeMetaEntries(t, volume)
	})

	t.Run("recovery removes unfinished target and restores backup", func(t *testing.T) {
		root := t.TempDir()
		target := filepath.Join(root, "x")
		backup := filepath.Join(root, ".home-merge-backup-test")
		if err := os.WriteFile(target, []byte("unfinished"), 0o600); err != nil {
			t.Fatalf("write target: %v", err)
		}
		if err := os.WriteFile(backup, []byte("backup"), 0o600); err != nil {
			t.Fatalf("write backup: %v", err)
		}
		writeTestReplacementJournal(t, root, "x", backup)
		if err := recoverInterruptedReplacements(root); err != nil {
			t.Fatalf("recoverInterruptedReplacements: %v", err)
		}
		if got := readMergeFile(t, root, "x"); got != "backup" {
			t.Fatalf("x = %q, want restored backup", got)
		}
		assertNoMergeMetaEntries(t, root)
	})

	t.Run("recovery removes stale journal whose backup is gone", func(t *testing.T) {
		root := t.TempDir()
		backup := filepath.Join(root, ".home-merge-backup-test")
		writeTestReplacementJournal(t, root, "x", backup)
		if err := recoverInterruptedReplacements(root); err != nil {
			t.Fatalf("recoverInterruptedReplacements: %v", err)
		}
		assertNoMergeMetaEntries(t, root)
	})

	t.Run("recovery ignores malformed journal file", func(t *testing.T) {
		root := t.TempDir()
		writeMergeFile(t, root, ".home-merge-journal-user", "not a journal", 0o600)
		if err := recoverInterruptedReplacements(root); err != nil {
			t.Fatalf("recoverInterruptedReplacements: %v", err)
		}
		if got := readMergeFile(t, root, ".home-merge-journal-user"); got != "not a journal" {
			t.Fatalf("journal-like file = %q, want untouched", got)
		}
	})

	t.Run("recovery ignores invalid journal record", func(t *testing.T) {
		root := t.TempDir()
		writeMergeFile(t, root, ".home-merge-journal-invalid", `{"v":1,"target":"x","backup":"y"}`, 0o600)
		if err := recoverInterruptedReplacements(root); err != nil {
			t.Fatalf("recoverInterruptedReplacements: %v", err)
		}
		if got := readMergeFile(t, root, ".home-merge-journal-invalid"); got != `{"v":1,"target":"x","backup":"y"}` {
			t.Fatalf("invalid journal-like file = %q, want untouched", got)
		}
	})
}

func TestMergeRecoveryFailurePaths(t *testing.T) {
	t.Run("recovery root read error", func(t *testing.T) {
		root := t.TempDir()
		stubHomemanifestHook(t, &readDirectory, func(string) ([]os.DirEntry, error) {
			return nil, errors.New("root readdir boom")
		})
		if err := recoverInterruptedReplacements(root); err == nil ||
			!strings.Contains(err.Error(), "read home root for replacement journals") {
			t.Fatalf("recoverInterruptedReplacements error = %v, want root read error", err)
		}
	})

	t.Run("recovery propagates journal read error", func(t *testing.T) {
		root := t.TempDir()
		writeMergeFile(t, root, ".home-merge-journal-read", "{}", 0o600)
		stubHomemanifestHook(t, &readJournalFile, func(string) ([]byte, error) {
			return nil, errors.New("read journal boom")
		})
		if err := recoverInterruptedReplacements(
			root,
		); err == nil ||
			!strings.Contains(err.Error(), "read journal boom") {
			t.Fatalf("recoverInterruptedReplacements error = %v, want journal read error", err)
		}
	})

	t.Run("recovery blocked ancestor journal remove error", func(t *testing.T) {
		root := t.TempDir()
		makeMergeSymlink(t, root, ".config", ".config")
		backup := filepath.Join(root, ".config", ".home-merge-backup-test")
		writeTestReplacementJournal(t, root, ".config/app.conf", backup)
		stubHomemanifestHook(t, &removePath, func(string) error {
			return errors.New("journal remove boom")
		})
		if err := recoverInterruptedReplacements(
			root,
		); err == nil ||
			!strings.Contains(err.Error(), "remove abandoned replacement journal") {
			t.Fatalf("recoverInterruptedReplacements error = %v, want abandoned journal remove error", err)
		}
	})

	t.Run("recovery stale journal remove error", func(t *testing.T) {
		root := t.TempDir()
		backup := filepath.Join(root, ".home-merge-backup-test")
		writeTestReplacementJournal(t, root, "x", backup)
		stubHomemanifestHook(t, &removePath, func(string) error {
			return errors.New("journal remove boom")
		})
		if err := recoverInterruptedReplacements(
			root,
		); err == nil ||
			!strings.Contains(err.Error(), "remove stale replacement journal") {
			t.Fatalf("recoverInterruptedReplacements error = %v, want stale journal remove error", err)
		}
	})

	t.Run("recovery journal remove error after restore", func(t *testing.T) {
		root := t.TempDir()
		backup := filepath.Join(root, ".home-merge-backup-test")
		if err := os.WriteFile(backup, []byte("backup"), 0o600); err != nil {
			t.Fatalf("write backup: %v", err)
		}
		writeTestReplacementJournal(t, root, "x", backup)
		stubHomemanifestHook(t, &removePath, func(string) error {
			return errors.New("journal remove boom")
		})
		if err := recoverInterruptedReplacements(
			root,
		); err == nil ||
			!strings.Contains(err.Error(), "remove replacement journal") {
			t.Fatalf("recoverInterruptedReplacements error = %v, want journal remove error", err)
		}
		if got := readMergeFile(t, root, "x"); got != "backup" {
			t.Fatalf("x = %q, want restored backup", got)
		}
	})

	t.Run("recovery target remove error", func(t *testing.T) {
		root := t.TempDir()
		target := filepath.Join(root, "x")
		backup := filepath.Join(root, ".home-merge-backup-test")
		if err := os.WriteFile(target, []byte("unfinished"), 0o600); err != nil {
			t.Fatalf("write target: %v", err)
		}
		if err := os.WriteFile(backup, []byte("backup"), 0o600); err != nil {
			t.Fatalf("write backup: %v", err)
		}
		writeTestReplacementJournal(t, root, "x", backup)
		stubHomemanifestHook(t, &removeTree, func(string) error {
			return errors.New("remove tree boom")
		})
		if err := recoverInterruptedReplacements(root); err == nil {
			t.Fatal("recoverInterruptedReplacements succeeded, want remove error")
		}
	})

	t.Run("recovery target stat error", func(t *testing.T) {
		root := t.TempDir()
		target := filepath.Join(root, "x")
		backup := filepath.Join(root, ".home-merge-backup-test")
		if err := os.WriteFile(backup, []byte("backup"), 0o600); err != nil {
			t.Fatalf("write backup: %v", err)
		}
		writeTestReplacementJournal(t, root, "x", backup)
		original := lstatPath
		stubHomemanifestHook(t, &lstatPath, func(name string) (os.FileInfo, error) {
			if name == target {
				return nil, errors.New("target stat boom")
			}
			return original(name)
		})
		if err := recoverInterruptedReplacements(root); err == nil {
			t.Fatal("recoverInterruptedReplacements succeeded, want target stat error")
		}
	})

	t.Run("recovery restore rename error", func(t *testing.T) {
		root := t.TempDir()
		backup := filepath.Join(root, ".home-merge-backup-test")
		if err := os.WriteFile(backup, []byte("backup"), 0o600); err != nil {
			t.Fatalf("write backup: %v", err)
		}
		writeTestReplacementJournal(t, root, "x", backup)
		stubHomemanifestHook(t, &renamePath, func(string, string) error {
			return errors.New("rename boom")
		})
		if err := recoverInterruptedReplacements(root); err == nil {
			t.Fatal("recoverInterruptedReplacements succeeded, want rename error")
		}
	})
}

func TestMergeRenameAsideErrors(t *testing.T) {
	t.Run("rename aside missing path is a no-op", func(t *testing.T) {
		root := t.TempDir()
		plan := newMergePlan()
		if err := renameAsideReplacement(root, &plan, "x", filepath.Join(root, "x")); err != nil {
			t.Fatalf("renameAsideReplacement: %v", err)
		}
	})

	t.Run("rename aside stat error", func(t *testing.T) {
		root := t.TempDir()
		plan := newMergePlan()
		stubHomemanifestHook(t, &lstatPath, func(string) (os.FileInfo, error) {
			return nil, errors.New("stat boom")
		})
		if err := renameAsideReplacement(root, &plan, "x", filepath.Join(root, "x")); err == nil {
			t.Fatal("renameAsideReplacement succeeded, want stat error")
		}
	})

	t.Run("rename aside rename error", func(t *testing.T) {
		root := t.TempDir()
		writeMergeFile(t, root, "x", "old", 0o644)
		plan := newMergePlan()
		stubHomemanifestHook(t, &renamePath, func(string, string) error {
			return errors.New("rename boom")
		})
		if err := renameAsideReplacement(root, &plan, "x", filepath.Join(root, "x")); err == nil {
			t.Fatal("renameAsideReplacement succeeded, want rename error")
		}
		assertNoMergeMetaEntries(t, root)
	})

	t.Run("rename aside candidate stat error", func(t *testing.T) {
		root := t.TempDir()
		writeMergeFile(t, root, "x", "old", 0o644)
		plan := newMergePlan()
		stubHomemanifestHook(t, &replacementRandomSuffix, func() string {
			return "boom"
		})
		candidate := filepath.Join(root, replacementBackupPrefix+"boom")
		original := lstatPath
		stubHomemanifestHook(t, &lstatPath, func(name string) (os.FileInfo, error) {
			if name == candidate {
				return nil, errors.New("candidate stat boom")
			}
			return original(name)
		})
		if err := renameAsideReplacement(root, &plan, "x", filepath.Join(root, "x")); err == nil {
			t.Fatal("renameAsideReplacement succeeded, want candidate stat error")
		}
	})

	t.Run("rename aside rename and journal remove errors join", func(t *testing.T) {
		root := t.TempDir()
		writeMergeFile(t, root, "x", "old", 0o644)
		plan := newMergePlan()
		stubHomemanifestHook(t, &renamePath, func(string, string) error {
			return errors.New("rename boom")
		})
		stubHomemanifestHook(t, &removePath, func(string) error {
			return errors.New("journal remove boom")
		})
		if err := renameAsideReplacement(root, &plan, "x", filepath.Join(root, "x")); err == nil {
			t.Fatal("renameAsideReplacement succeeded, want joined error")
		}
	})

	t.Run("rename aside cannot allocate unique name", func(t *testing.T) {
		root := t.TempDir()
		writeMergeFile(t, root, "x", "old", 0o644)
		plan := newMergePlan()
		stubHomemanifestHook(t, &replacementRandomSuffix, func() string {
			return "taken"
		})
		writeMergeFile(t, root, replacementBackupPrefix+"taken", "existing", 0o600)
		if err := renameAsideReplacement(root, &plan, "x", filepath.Join(root, "x")); err == nil {
			t.Fatal("renameAsideReplacement succeeded, want allocation error")
		}
	})

	t.Run("rename aside journal create error", func(t *testing.T) {
		root := t.TempDir()
		writeMergeFile(t, root, "x", "old", 0o644)
		plan := newMergePlan()
		stubHomemanifestHook(t, &createTempFile, func(string, string) (*os.File, error) {
			return nil, errors.New("journal create boom")
		})
		if err := renameAsideReplacement(root, &plan, "x", filepath.Join(root, "x")); err == nil {
			t.Fatal("renameAsideReplacement succeeded, want journal create error")
		}
	})

	t.Run("rename aside journal write error", func(t *testing.T) {
		root := t.TempDir()
		writeMergeFile(t, root, "x", "old", 0o644)
		plan := newMergePlan()
		stubHomemanifestHook(t, &createTempFile, func(dir, pattern string) (*os.File, error) {
			file, err := os.CreateTemp(dir, pattern)
			if err != nil {
				return nil, err
			}
			if err := file.Close(); err != nil {
				return nil, err
			}
			return file, nil
		})
		if err := renameAsideReplacement(root, &plan, "x", filepath.Join(root, "x")); err == nil {
			t.Fatal("renameAsideReplacement succeeded, want journal write error")
		}
	})

	t.Run("rename aside journal sync error", func(t *testing.T) {
		root := t.TempDir()
		writeMergeFile(t, root, "x", "old", 0o644)
		plan := newMergePlan()
		stubHomemanifestHook(t, &syncJournal, func(*os.File) error {
			return errors.New("sync boom")
		})
		if err := renameAsideReplacement(root, &plan, "x", filepath.Join(root, "x")); err == nil {
			t.Fatal("renameAsideReplacement succeeded, want journal sync error")
		}
	})

	t.Run("rename aside journal close error", func(t *testing.T) {
		root := t.TempDir()
		writeMergeFile(t, root, "x", "old", 0o644)
		plan := newMergePlan()
		stubHomemanifestHook(t, &closeTempFile, func(*os.File) error {
			return errors.New("close boom")
		})
		if err := renameAsideReplacement(root, &plan, "x", filepath.Join(root, "x")); err == nil {
			t.Fatal("renameAsideReplacement succeeded, want journal close error")
		}
	})

	t.Run("apply plan rename aside error joins rollback", func(t *testing.T) {
		base := mergeManifest(mergeFileEntry("p", "base file", 0o644))
		volume := t.TempDir()
		writeMergeFile(t, volume, "p", "base file", 0o644)
		source := t.TempDir()
		makeMergeDir(t, source, "p", 0o755)
		writeMergeFile(t, source, "p/inside.txt", "inside", 0o640)
		theirs := walkMergeTree(t, source)
		withMergeImageHome(t, source)
		stubHomemanifestHook(t, &renamePath, func(string, string) error {
			return errors.New("set aside boom")
		})
		if _, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs}); err == nil {
			t.Fatal("Merge succeeded, want set-aside error")
		}
	})
}

func TestMergeCommitAndRollbackErrors(t *testing.T) {
	t.Run("remove empty replacement journal is a no-op", func(t *testing.T) {
		if err := removeReplacementJournal(""); err != nil {
			t.Fatalf("removeReplacementJournal empty = %v, want nil", err)
		}
	})

	t.Run("commit replacements remove error", func(t *testing.T) {
		plan := newMergePlan()
		plan.replacementBackups["x"] = "/backup/x"
		stubHomemanifestHook(t, &removePath, func(string) error {
			return errors.New("remove boom")
		})
		if err := commitReplacements(&plan); err == nil {
			t.Fatal("commitReplacements succeeded, want remove error")
		}
	})

	t.Run("commit replacements journal remove error", func(t *testing.T) {
		plan := newMergePlan()
		plan.replacementBackups["x"] = "/backup/x"
		plan.replacementJournals["x"] = "/journal/x"
		stubHomemanifestHook(t, &removePath, func(name string) error {
			if name == "/journal/x" {
				return errors.New("journal remove boom")
			}
			return nil
		})
		if err := commitReplacements(&plan); err == nil {
			t.Fatal("commitReplacements succeeded, want journal remove error")
		}
	})

	t.Run("rollback remove error", func(t *testing.T) {
		root := t.TempDir()
		writeMergeFile(t, root, "x", "new", 0o644)
		plan := newMergePlan()
		plan.replacementBackups["x"] = filepath.Join(root, ".home-merge-backup-test")
		stubHomemanifestHook(t, &removeTree, func(string) error {
			return errors.New("remove tree boom")
		})
		if err := rollbackReplacements(root, &plan); err == nil {
			t.Fatal("rollbackReplacements succeeded, want remove error")
		}
	})

	t.Run("rollback target stat error", func(t *testing.T) {
		root := t.TempDir()
		plan := newMergePlan()
		plan.replacementBackups["x"] = filepath.Join(root, ".home-merge-backup-test")
		original := lstatPath
		stubHomemanifestHook(t, &lstatPath, func(name string) (os.FileInfo, error) {
			if name == filepath.Join(root, "x") {
				return nil, errors.New("target stat boom")
			}
			return original(name)
		})
		if err := rollbackReplacements(root, &plan); err == nil {
			t.Fatal("rollbackReplacements succeeded, want stat error")
		}
	})

	t.Run("rollback rename error", func(t *testing.T) {
		root := t.TempDir()
		plan := newMergePlan()
		plan.replacementBackups["x"] = filepath.Join(root, ".home-merge-backup-test")
		stubHomemanifestHook(t, &renamePath, func(string, string) error {
			return errors.New("rename boom")
		})
		if err := rollbackReplacements(root, &plan); err == nil {
			t.Fatal("rollbackReplacements succeeded, want rename error")
		}
	})

	t.Run("rollback journal remove error", func(t *testing.T) {
		root := t.TempDir()
		backup := filepath.Join(root, ".home-merge-backup-test")
		journal := filepath.Join(root, ".home-merge-journal-test")
		if err := os.WriteFile(backup, []byte("backup"), 0o600); err != nil {
			t.Fatalf("write backup: %v", err)
		}
		if err := os.WriteFile(journal, []byte("journal"), 0o600); err != nil {
			t.Fatalf("write journal: %v", err)
		}
		plan := newMergePlan()
		plan.replacementBackups["x"] = backup
		plan.replacementJournals["x"] = journal
		stubHomemanifestHook(t, &removePath, func(string) error {
			return errors.New("journal remove boom")
		})
		if err := rollbackReplacements(root, &plan); err == nil {
			t.Fatal("rollbackReplacements succeeded, want journal remove error")
		}
		if got := readMergeFile(t, root, "x"); got != "backup" {
			t.Fatalf("x = %q, want restored backup", got)
		}
	})
}

func TestApplyWriteRejectsOpaqueKind(t *testing.T) {
	if _, err := applyWrite(t.TempDir(), t.TempDir(), Entry{Path: "p", Kind: kindOpaque}, nil); err == nil {
		t.Fatal("applyWrite succeeded, want unknown kind error")
	}
}

func TestVolumeMatchesKindsAndOpaque(t *testing.T) {
	dir := Entry{Path: "d", Kind: KindDir, Mode: 0o755}
	if ok, err := volumeMatchesBase(&volumeEntry{kind: KindDir, mode: 0o755}, dir); err != nil || !ok {
		t.Fatalf("volumeMatchesBase dir = (%v, %v), want (true, nil)", ok, err)
	}
	if ok, err := volumeMatchesTheirs(&volumeEntry{kind: KindDir, mode: 0o700}, dir); err != nil || ok {
		t.Fatalf("volumeMatchesTheirs dir mode mismatch = (%v, %v), want (false, nil)", ok, err)
	}
	if ok, err := volumeMatchesTheirs(&volumeEntry{kind: KindDir, mode: 0o755}, dir); err != nil || !ok {
		t.Fatalf("volumeMatchesTheirs dir = (%v, %v), want (true, nil)", ok, err)
	}
	link := Entry{Path: "l", Kind: KindSymlink, Mode: 0o777, Target: "t"}
	if ok, err := volumeMatchesTheirs(
		&volumeEntry{kind: KindSymlink, mode: 0o777, target: "t"},
		link,
	); err != nil ||
		!ok {
		t.Fatalf("volumeMatchesTheirs symlink = (%v, %v), want (true, nil)", ok, err)
	}
	if ok, err := volumeMatchesTheirs(
		&volumeEntry{kind: KindSymlink, mode: 0o700, target: "t"},
		link,
	); err != nil ||
		ok {
		t.Fatalf("volumeMatchesTheirs symlink mismatch = (%v, %v), want (false, nil)", ok, err)
	}
	opaque := &volumeEntry{kind: kindOpaque}
	opaqueEntry := Entry{Path: "o", Kind: kindOpaque}
	if ok, err := volumeMatchesBase(opaque, opaqueEntry); err != nil || ok {
		t.Fatalf("volumeMatchesBase opaque = (%v, %v), want (false, nil)", ok, err)
	}
	if ok, err := volumeMatchesTheirs(opaque, opaqueEntry); err != nil || ok {
		t.Fatalf("volumeMatchesTheirs opaque = (%v, %v), want (false, nil)", ok, err)
	}
}
