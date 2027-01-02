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

func TestMergeTypeConflictsKeepOurs(t *testing.T) {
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
}

func TestMergeBaseKindChangeConflictsKeepOurs(t *testing.T) {
	t.Run("keeps base file over image directory", func(t *testing.T) {
		base := mergeManifest(mergeFileEntry("p", "base file", 0o644))
		volume := t.TempDir()
		writeMergeFile(t, volume, "p", "base file", 0o644)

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
		if got := readMergeFile(t, volume, "p"); got != "base file" {
			t.Fatalf("p = %q, want base file kept", got)
		}
		if got := mergePathMode(t, volume, "p"); got != 0o644 {
			t.Fatalf("p mode = %#o, want kept %#o", got, 0o644)
		}
		assertNoMergeMetaEntries(t, volume)
	})

	t.Run("keeps base file over image directory with children", func(t *testing.T) {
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
		if want := []string{"p", "p/inside.txt"}; !reflect.DeepEqual(result.Conflicts, want) {
			t.Fatalf("Conflicts = %v, want %v", result.Conflicts, want)
		}
		if got := readMergeFile(t, volume, "p"); got != "base file" {
			t.Fatalf("p = %q, want base file kept", got)
		}
		assertNoMergeMetaEntries(t, volume)
	})

	t.Run("keeps base directory over image file", func(t *testing.T) {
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
		if want := []string{"q"}; !reflect.DeepEqual(result.Conflicts, want) {
			t.Fatalf("Conflicts = %v, want %v", result.Conflicts, want)
		}
		info, err := os.Lstat(filepath.Join(volume, "q"))
		if err != nil {
			t.Fatalf("lstat q: %v", err)
		}
		if !info.IsDir() {
			t.Fatalf("q mode = %v, want kept directory", info.Mode())
		}
		if got := mergePathMode(t, volume, "q"); got != 0o755 {
			t.Fatalf("q mode = %#o, want kept %#o", got, 0o755)
		}
		assertNoMergeMetaEntries(t, volume)
	})
}

func TestMergeBaseKindChangeKeepsDirectoryContents(t *testing.T) {
	baseTree := t.TempDir()
	makeMergeDir(t, baseTree, "tool", 0o755)
	writeMergeFile(t, baseTree, "tool/run", "base run", 0o755)
	makeMergeDir(t, baseTree, "tool/sub", 0o755)
	base := walkMergeTree(t, baseTree)

	cases := []struct {
		name        string
		volumeMode  fs.FileMode
		buildTheirs func(t *testing.T, source string)
	}{
		{
			name:       "directory replaced by file",
			volumeMode: 0o755,
			buildTheirs: func(t *testing.T, source string) {
				writeMergeFile(t, source, "tool", "now a file", 0o600)
			},
		},
		{
			name:       "directory replaced by symlink",
			volumeMode: 0o755,
			buildTheirs: func(t *testing.T, source string) {
				makeMergeSymlink(t, source, "tool", "/opt/tool")
			},
		},
		{
			name:       "directory mode changed and replaced by file",
			volumeMode: 0o700,
			buildTheirs: func(t *testing.T, source string) {
				writeMergeFile(t, source, "tool", "now a file", 0o600)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			volume := t.TempDir()
			makeMergeDir(t, volume, "tool", tc.volumeMode)
			writeMergeFile(t, volume, "tool/run", "base run", 0o755)
			makeMergeDir(t, volume, "tool/sub", 0o755)

			source := t.TempDir()
			tc.buildTheirs(t, source)
			theirs := walkMergeTree(t, source)
			withMergeImageHome(t, source)

			result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
			if err != nil {
				t.Fatalf("Merge: %v", err)
			}
			if want := []string{"tool"}; !reflect.DeepEqual(result.Conflicts, want) {
				t.Fatalf("Conflicts = %v, want %v", result.Conflicts, want)
			}
			info, err := os.Lstat(filepath.Join(volume, "tool"))
			if err != nil {
				t.Fatalf("lstat tool: %v", err)
			}
			if !info.IsDir() {
				t.Fatalf("tool mode = %v, want kept directory", info.Mode())
			}
			if got := mergePathMode(t, volume, "tool"); got != tc.volumeMode {
				t.Fatalf("tool mode = %#o, want kept %#o", got, tc.volumeMode)
			}
			if got := readMergeFile(t, volume, "tool/run"); got != "base run" {
				t.Fatalf("tool/run = %q, want kept base run", got)
			}
			subInfo, err := os.Lstat(filepath.Join(volume, "tool", "sub"))
			if err != nil {
				t.Fatalf("lstat tool/sub: %v", err)
			}
			if !subInfo.IsDir() {
				t.Fatalf("tool/sub mode = %v, want kept directory", subInfo.Mode())
			}
			assertNoMergeMetaEntries(t, volume)
		})
	}
}

func TestMergeSymlinkTypeChangeConflictsKeepOurs(t *testing.T) {
	t.Run("keeps base file over image symlink", func(t *testing.T) {
		base := mergeManifest(mergeFileEntry("link", "base file", 0o644))
		volume := t.TempDir()
		writeMergeFile(t, volume, "link", "base file", 0o644)

		source := t.TempDir()
		makeMergeSymlink(t, source, "link", "target")
		theirs := walkMergeTree(t, source)
		withMergeImageHome(t, source)

		result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
		if err != nil {
			t.Fatalf("Merge: %v", err)
		}
		if want := []string{"link"}; !reflect.DeepEqual(result.Conflicts, want) {
			t.Fatalf("Conflicts = %v, want %v", result.Conflicts, want)
		}
		if got := readMergeFile(t, volume, "link"); got != "base file" {
			t.Fatalf("link = %q, want base file kept", got)
		}
		assertNoMergeMetaEntries(t, volume)
	})

	t.Run("keeps base symlink over image file", func(t *testing.T) {
		baseTree := t.TempDir()
		makeMergeSymlink(t, baseTree, "link", "old-target")
		base := walkMergeTree(t, baseTree)
		volume := t.TempDir()
		makeMergeSymlink(t, volume, "link", "old-target")

		source := t.TempDir()
		writeMergeFile(t, source, "link", "now a file", 0o600)
		theirs := walkMergeTree(t, source)
		withMergeImageHome(t, source)

		result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
		if err != nil {
			t.Fatalf("Merge: %v", err)
		}
		if want := []string{"link"}; !reflect.DeepEqual(result.Conflicts, want) {
			t.Fatalf("Conflicts = %v, want %v", result.Conflicts, want)
		}
		target, err := os.Readlink(filepath.Join(volume, "link"))
		if err != nil {
			t.Fatalf("readlink link: %v", err)
		}
		if target != "old-target" {
			t.Fatalf("link target = %q, want %q", target, "old-target")
		}
		assertNoMergeMetaEntries(t, volume)
	})

	t.Run("keeps base directory over image symlink", func(t *testing.T) {
		base := mergeManifest(mergeDirEntry("p"))
		volume := t.TempDir()
		makeMergeDir(t, volume, "p", 0o755)

		source := t.TempDir()
		makeMergeSymlink(t, source, "p", "target")
		theirs := walkMergeTree(t, source)
		withMergeImageHome(t, source)

		result, err := Merge(volume, MergeRequest{Base: &base, Theirs: theirs})
		if err != nil {
			t.Fatalf("Merge: %v", err)
		}
		if want := []string{"p"}; !reflect.DeepEqual(result.Conflicts, want) {
			t.Fatalf("Conflicts = %v, want %v", result.Conflicts, want)
		}
		info, err := os.Lstat(filepath.Join(volume, "p"))
		if err != nil {
			t.Fatalf("lstat p: %v", err)
		}
		if !info.IsDir() {
			t.Fatalf("p mode = %v, want kept directory", info.Mode())
		}
		assertNoMergeMetaEntries(t, volume)
	})

	t.Run("keeps base symlink over image directory", func(t *testing.T) {
		baseTree := t.TempDir()
		makeMergeSymlink(t, baseTree, "p", "old-target")
		base := walkMergeTree(t, baseTree)
		volume := t.TempDir()
		makeMergeSymlink(t, volume, "p", "old-target")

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
		target, err := os.Readlink(filepath.Join(volume, "p"))
		if err != nil {
			t.Fatalf("readlink p: %v", err)
		}
		if target != "old-target" {
			t.Fatalf("p target = %q, want %q", target, "old-target")
		}
		assertNoMergeMetaEntries(t, volume)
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
	} else if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "stat home root") {
		t.Fatalf("Merge(missing) error = %v, want wrapped stat home root not-exist", err)
	}

	root := t.TempDir()
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if _, err := Merge(file, MergeRequest{Theirs: mergeManifest()}); err == nil {
		t.Fatal("Merge(file) succeeded, want error")
	} else if !strings.Contains(err.Error(), "is not a directory") {
		t.Fatalf("Merge(file) error = %v, want not-a-directory", err)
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
		statErr := errors.New("stat boom")
		stubHomemanifestHook(t, &lstatPath, func(name string) (os.FileInfo, error) {
			if name == target {
				return nil, statErr
			}
			return original(name)
		})
		theirs := mergeManifest(mergeFileEntry("file.txt", "x", 0o644))
		source := t.TempDir()
		withMergeImageHome(t, source)
		_, err := Merge(volume, MergeRequest{Base: new(mergeManifest()), Theirs: theirs})
		if !errors.Is(err, statErr) || !strings.Contains(err.Error(), "stat file.txt") {
			t.Fatalf("Merge error = %v, want wrapped stat file.txt error", err)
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
		removeErr := errors.New("remove boom")
		stubHomemanifestHook(t, &removePath, func(string) error {
			return removeErr
		})
		_, err := Merge(volume, MergeRequest{Base: &base, Theirs: mergeManifest()})
		if !errors.Is(err, removeErr) || !strings.Contains(err.Error(), "remove gone.txt") {
			t.Fatalf("Merge error = %v, want wrapped remove gone.txt error", err)
		}
	})

	t.Run("remove file not exist is ignored", func(t *testing.T) {
		base := mergeManifest(mergeFileEntry("gone.txt", "old", 0o644))
		volume := t.TempDir()
		writeMergeFile(t, volume, "gone.txt", "old", 0o644)
		source := t.TempDir()
		withMergeImageHome(t, source)
		stubHomemanifestHook(t, &removePath, func(string) error {
			return fs.ErrNotExist
		})
		if _, err := Merge(volume, MergeRequest{Base: &base, Theirs: mergeManifest()}); err != nil {
			t.Fatalf("Merge error = %v, want not-exist removal ignored", err)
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
		readErr := errors.New("readdir boom")
		stubHomemanifestHook(t, &readDirectory, func(path string) ([]os.DirEntry, error) {
			if path == gonePath {
				return nil, readErr
			}
			return original(path)
		})
		_, err := Merge(volume, MergeRequest{Base: &base, Theirs: mergeManifest()})
		if !errors.Is(err, readErr) || !strings.Contains(err.Error(), "read directory gone") {
			t.Fatalf("Merge error = %v, want wrapped read directory gone error", err)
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
		if err := applyDirRemovals(root, &plan); err != nil {
			t.Fatalf("applyDirRemovals: %v", err)
		}
	})

	t.Run("stat failure is returned", func(t *testing.T) {
		root := t.TempDir()
		plan := newMergePlan()
		plan.dirRemovals = []string{"target"}
		statErr := errors.New("stat boom")
		stubHomemanifestHook(t, &lstatPath, func(string) (os.FileInfo, error) {
			return nil, statErr
		})
		err := applyDirRemovals(root, &plan)
		if !errors.Is(err, statErr) || !strings.Contains(err.Error(), "stat target") {
			t.Fatalf("applyDirRemovals error = %v, want wrapped stat target error", err)
		}
	})

	t.Run("non-directory is skipped", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "target"), []byte("x"), 0o600); err != nil {
			t.Fatalf("write target: %v", err)
		}
		plan := newMergePlan()
		plan.dirRemovals = []string{"target"}
		if err := applyDirRemovals(root, &plan); err != nil {
			t.Fatalf("applyDirRemovals: %v", err)
		}
	})

	t.Run("remove failure is returned", func(t *testing.T) {
		root := t.TempDir()
		makeMergeDir(t, root, "target", 0o755)
		plan := newMergePlan()
		plan.dirRemovals = []string{"target"}
		removeErr := errors.New("remove boom")
		stubHomemanifestHook(t, &removePath, func(string) error {
			return removeErr
		})
		err := applyDirRemovals(root, &plan)
		if !errors.Is(err, removeErr) || !strings.Contains(err.Error(), "remove directory target") {
			t.Fatalf("applyDirRemovals error = %v, want wrapped remove directory target error", err)
		}
	})

	t.Run("remove not exist is ignored", func(t *testing.T) {
		root := t.TempDir()
		makeMergeDir(t, root, "target", 0o755)
		plan := newMergePlan()
		plan.dirRemovals = []string{"target"}
		stubHomemanifestHook(t, &removePath, func(string) error {
			return fs.ErrNotExist
		})
		if err := applyDirRemovals(root, &plan); err != nil {
			t.Fatalf("applyDirRemovals error = %v, want not-exist removal ignored", err)
		}
	})
}

func TestMergeKeepsUserDirectoryWhenImageReplacesWithFile(t *testing.T) {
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
		statErr := errors.New("stat boom")
		stubHomemanifestHook(t, &lstatPath, func(string) (os.FileInfo, error) {
			return nil, statErr
		})
		blocked, err := applyWrite(root, t.TempDir(), Entry{Path: "a/b.txt", Kind: KindFile})
		if blocked || !errors.Is(err, statErr) || !strings.Contains(err.Error(), "stat a") {
			t.Fatalf("applyWrite = (blocked=%v, err=%v), want unblocked wrapped stat a error", blocked, err)
		}
	})

	for _, kind := range []Kind{KindFile, KindSymlink} {
		t.Run("parent directory failure for "+string(kind), func(t *testing.T) {
			root := t.TempDir()
			makeMergeDir(t, root, "a", 0o755)
			parent := filepath.Join(root, "a")
			original := lstatPath
			parentErr := errors.New("parent stat boom")
			calls := 0
			stubHomemanifestHook(t, &lstatPath, func(name string) (os.FileInfo, error) {
				if name == parent {
					calls++
					if calls > 1 {
						return nil, parentErr
					}
				}
				return original(name)
			})
			entry := Entry{Path: "a/leaf", Kind: kind, Mode: 0o644, Target: "target"}
			blocked, err := applyWrite(root, t.TempDir(), entry)
			if blocked || !errors.Is(err, parentErr) || !strings.Contains(err.Error(), "stat parent directory a") {
				t.Fatalf(
					"applyWrite(%s) = (blocked=%v, err=%v), want unblocked wrapped parent stat error",
					kind,
					blocked,
					err,
				)
			}
		})
	}

	t.Run("unknown kind", func(t *testing.T) {
		root := t.TempDir()
		if blocked, err := applyWrite(root, t.TempDir(), Entry{Path: "x", Kind: Kind("bogus")}); err == nil || blocked {
			t.Fatalf("applyWrite = (blocked=%v, err=%v), want unblocked unknown kind error", blocked, err)
		}
	})
}

func TestWriteDirectoryEntryErrors(t *testing.T) {
	t.Run("parent directory failure", func(t *testing.T) {
		root := t.TempDir()
		writeMergeFile(t, root, "a", "file", 0o644)
		entry := mergeDirEntry("a/b")
		err := writeDirectoryEntry(root, entry, filepath.Join(root, "a", "b"))
		if err == nil || !strings.Contains(err.Error(), "create parent directory for a/b") {
			t.Fatalf("writeDirectoryEntry error = %v, want parent failure", err)
		}
	})

	t.Run("path exists as file", func(t *testing.T) {
		root := t.TempDir()
		writeMergeFile(t, root, "p", "file", 0o644)
		entry := mergeDirEntry("p")
		if err := writeDirectoryEntry(root, entry, filepath.Join(root, "p")); err == nil {
			t.Fatal("writeDirectoryEntry succeeded, want non-directory error")
		}
	})

	t.Run("mkdir failure", func(t *testing.T) {
		root := t.TempDir()
		mkdirErr := errors.New("mkdir boom")
		stubHomemanifestHook(t, &makeDirectory, func(string, fs.FileMode) error {
			return mkdirErr
		})
		entry := mergeDirEntry("new")
		err := writeDirectoryEntry(root, entry, filepath.Join(root, "new"))
		if !errors.Is(err, mkdirErr) || !strings.Contains(err.Error(), "create directory new") {
			t.Fatalf("writeDirectoryEntry error = %v, want wrapped create directory error", err)
		}
	})

	t.Run("stat failure", func(t *testing.T) {
		root := t.TempDir()
		statErr := errors.New("stat boom")
		stubHomemanifestHook(t, &lstatPath, func(string) (os.FileInfo, error) {
			return nil, statErr
		})
		entry := mergeDirEntry("p")
		err := writeDirectoryEntry(root, entry, filepath.Join(root, "p"))
		if !errors.Is(err, statErr) || !strings.Contains(err.Error(), "stat p") {
			t.Fatalf("writeDirectoryEntry error = %v, want wrapped stat p error", err)
		}
	})

	t.Run("chmod failure on pre-existing directory preserves it", func(t *testing.T) {
		root := t.TempDir()
		makeMergeDir(t, root, "p", 0o755)
		chmodErr := errors.New("chmod boom")
		stubHomemanifestHook(t, &chmodPath, func(string, fs.FileMode) error {
			return chmodErr
		})
		entry := mergeDirEntry("p")
		err := writeDirectoryEntry(root, entry, filepath.Join(root, "p"))
		if !errors.Is(err, chmodErr) || !strings.Contains(err.Error(), "chmod p") {
			t.Fatalf("writeDirectoryEntry error = %v, want wrapped chmod p error", err)
		}
		if _, statErr := os.Lstat(filepath.Join(root, "p")); statErr != nil {
			t.Fatalf("pre-existing directory was removed after chmod failure: %v", statErr)
		}
	})

	t.Run("chmod failure removes newly created directory", func(t *testing.T) {
		root := t.TempDir()
		chmodErr := errors.New("chmod boom")
		stubHomemanifestHook(t, &chmodPath, func(string, fs.FileMode) error {
			return chmodErr
		})
		entry := mergeDirEntry("new")
		err := writeDirectoryEntry(root, entry, filepath.Join(root, "new"))
		if !errors.Is(err, chmodErr) || !strings.Contains(err.Error(), "chmod new") {
			t.Fatalf("writeDirectoryEntry error = %v, want wrapped chmod new error", err)
		}
		if _, statErr := os.Lstat(filepath.Join(root, "new")); !os.IsNotExist(statErr) {
			t.Fatalf("newly created directory lstat error = %v, want not exist", statErr)
		}
	})

	t.Run("chmod failure keeps populated newly created directory", func(t *testing.T) {
		root := t.TempDir()
		chmodErr := errors.New("chmod boom")
		stubHomemanifestHook(t, &chmodPath, func(name string, _ fs.FileMode) error {
			if writeErr := os.WriteFile(filepath.Join(name, "keep"), []byte("x"), 0o600); writeErr != nil {
				t.Fatalf("populate new directory: %v", writeErr)
			}
			return chmodErr
		})
		entry := mergeDirEntry("new")
		err := writeDirectoryEntry(root, entry, filepath.Join(root, "new"))
		if !errors.Is(err, chmodErr) {
			t.Fatalf("writeDirectoryEntry error = %v, want wrapped chmod error", err)
		}
		if _, statErr := os.Lstat(filepath.Join(root, "new", "keep")); statErr != nil {
			t.Fatalf("populated new directory was removed after chmod failure: %v", statErr)
		}
	})

	t.Run("chmod failure reports failed cleanup", func(t *testing.T) {
		root := t.TempDir()
		removeErr := errors.New("remove boom")
		stubHomemanifestHook(t, &chmodPath, func(string, fs.FileMode) error {
			return errors.New("chmod boom")
		})
		stubHomemanifestHook(t, &removePath, func(string) error {
			return removeErr
		})
		entry := mergeDirEntry("new")
		err := writeDirectoryEntry(root, entry, filepath.Join(root, "new"))
		if !errors.Is(err, removeErr) || !strings.Contains(err.Error(), "remove created directory new") {
			t.Fatalf("writeDirectoryEntry error = %v, want joined cleanup failure", err)
		}
	})
}

func TestWriteFileEntryErrors(t *testing.T) {
	const content = "content"
	cases := []struct {
		name        string
		prepare     func(t *testing.T, source string)
		hook        func(t *testing.T, source, fullPath string)
		adjustEntry func(*Entry)
		wantText    string
		wantWrapped bool
	}{
		{
			name:        "missing source",
			prepare:     func(*testing.T, string) {},
			hook:        nil,
			wantText:    "stat image file file.txt",
			wantWrapped: true,
		},
		{
			name: "source not regular",
			prepare: func(t *testing.T, source string) {
				makeMergeDir(t, source, "file.txt", 0o755)
			},
			hook:     nil,
			wantText: "not a regular file",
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
			wantText:    "open image file file.txt",
			wantWrapped: true,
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
			wantText:    "create temporary file for file.txt",
			wantWrapped: true,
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
			wantText:    "copy image file file.txt",
			wantWrapped: true,
		},
		{
			name: "content mismatch",
			prepare: func(t *testing.T, source string) {
				writeMergeFile(t, source, "file.txt", "different", 0o644)
			},
			hook:     nil,
			wantText: "does not match its manifest entry",
		},
		{
			name: "size mismatch only",
			prepare: func(t *testing.T, source string) {
				writeMergeFile(t, source, "file.txt", content, 0o644)
			},
			hook: nil,
			adjustEntry: func(entry *Entry) {
				entry.Size++
			},
			wantText: "does not match its manifest entry",
		},
		{
			name: "digest mismatch only",
			prepare: func(t *testing.T, source string) {
				writeMergeFile(t, source, "file.txt", "contenx", 0o644)
			},
			hook:     nil,
			wantText: "does not match its manifest entry",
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
			wantText:    "close temporary file for file.txt",
			wantWrapped: true,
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
			wantText:    "set mtime of file.txt",
			wantWrapped: true,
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
			wantText:    "chmod file.txt",
			wantWrapped: true,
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
			wantText:    "install file.txt",
			wantWrapped: true,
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
			if tc.adjustEntry != nil {
				tc.adjustEntry(&entry)
			}
			err := writeFileEntry(source, entry, fullPath)
			if err == nil {
				t.Fatalf("writeFileEntry succeeded, want error")
			}
			if !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("writeFileEntry error = %v, want text %q", err, tc.wantText)
			}
			if gotWrapped := errors.Unwrap(err) != nil; gotWrapped != tc.wantWrapped {
				t.Fatalf("writeFileEntry error wrapped = %v, want %v (err=%v)", gotWrapped, tc.wantWrapped, err)
			}
			if leftovers := mergeMetaEntries(t, destination); len(leftovers) != 0 {
				t.Fatalf("writeFileEntry left temporary entries %v, want none", leftovers)
			}
		})
	}
}

func TestDefaultCloseTempFileClosesTheFile(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "close-*")
	if err != nil {
		t.Fatalf("create temp: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close temp: %v", err)
	}
	if err := closeTempFile(file); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("closeTempFile on closed file error = %v, want os.ErrClosed", err)
	}
}

func TestWriteFileEntrySuccessDoesNotRemoveAfterRename(t *testing.T) {
	source := t.TempDir()
	destination := t.TempDir()
	const content = "content"
	writeMergeFile(t, source, "file.txt", content, 0o644)
	original := removePath
	removeCalls := []string{}
	stubHomemanifestHook(t, &removePath, func(name string) error {
		removeCalls = append(removeCalls, name)
		return original(name)
	})
	fullPath := filepath.Join(destination, "file.txt")
	entry := mergeFileEntry("file.txt", content, 0o644)
	if err := writeFileEntry(source, entry, fullPath); err != nil {
		t.Fatalf("writeFileEntry: %v", err)
	}
	if len(removeCalls) != 0 {
		t.Fatalf("writeFileEntry removed %v after a successful rename, want no removals", removeCalls)
	}
	if got := readMergeFile(t, destination, "file.txt"); got != content {
		t.Fatalf("installed content = %q, want %q", got, content)
	}
}

func TestWriteSymlinkEntryErrors(t *testing.T) {
	cases := []struct {
		name     string
		hook     func(t *testing.T)
		wantText string
	}{
		{
			name: "create temp failure",
			hook: func(t *testing.T) {
				stubHomemanifestHook(t, &createTempFile, func(string, string) (*os.File, error) {
					return nil, errors.New("create temp boom")
				})
			},
			wantText: "reserve temporary path for link",
		},
		{
			name: "close temp failure",
			hook: func(t *testing.T) {
				stubHomemanifestHook(t, &closeTempFile, func(*os.File) error {
					return errors.New("close boom")
				})
			},
			wantText: "reserve temporary path for link",
		},
		{
			name: "remove temp failure",
			hook: func(t *testing.T) {
				stubHomemanifestHook(t, &removePath, func(string) error {
					return errors.New("remove boom")
				})
			},
			wantText: "reserve temporary path for link",
		},
		{
			name: "symlink failure",
			hook: func(t *testing.T) {
				stubHomemanifestHook(t, &symlinkPath, func(string, string) error {
					return errors.New("symlink boom")
				})
			},
			wantText: "create symlink link",
		},
		{
			name: "rename failure",
			hook: func(t *testing.T) {
				stubHomemanifestHook(t, &renamePath, func(string, string) error {
					return errors.New("rename boom")
				})
			},
			wantText: "install symlink link",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			destination := t.TempDir()
			tc.hook(t)
			entry := Entry{Path: "link", Kind: KindSymlink, Mode: 0o777, Target: "target"}
			err := writeSymlinkEntry(entry, filepath.Join(destination, "link"))
			if err == nil {
				t.Fatalf("writeSymlinkEntry succeeded, want error")
			}
			if !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("writeSymlinkEntry error = %v, want text %q", err, tc.wantText)
			}
			if errors.Unwrap(err) == nil {
				t.Fatalf("writeSymlinkEntry error = %v, want wrapped cause", err)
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
		mkdirErr := errors.New("mkdir boom")
		stubHomemanifestHook(t, &makeDirectory, func(string, fs.FileMode) error {
			return mkdirErr
		})
		err := ensureParentDirectories(root, "a/b", nil)
		if !errors.Is(err, mkdirErr) || !strings.Contains(err.Error(), "create parent directory for a/b") {
			t.Fatalf("ensureParentDirectories error = %v, want wrapped mkdir error", err)
		}
	})

	t.Run("chmod failure removes newly created directory", func(t *testing.T) {
		root := t.TempDir()
		chmodErr := errors.New("chmod boom")
		stubHomemanifestHook(t, &chmodPath, func(string, fs.FileMode) error {
			return chmodErr
		})
		err := ensureParentDirectories(root, "a/b", nil)
		if !errors.Is(err, chmodErr) || !strings.Contains(err.Error(), "chmod parent directory a") {
			t.Fatalf("ensureParentDirectories error = %v, want wrapped chmod error", err)
		}
		if _, statErr := os.Lstat(filepath.Join(root, "a")); !os.IsNotExist(statErr) {
			t.Fatalf("newly created parent directory lstat error = %v, want not exist", statErr)
		}
	})

	t.Run("chmod failure preserves pre-existing directory and removes new child", func(t *testing.T) {
		root := t.TempDir()
		makeMergeDir(t, root, "a", 0o755)
		chmodErr := errors.New("chmod boom")
		stubHomemanifestHook(t, &chmodPath, func(name string, _ fs.FileMode) error {
			if filepath.Base(name) != "b" {
				t.Fatalf("chmod called on %q, want only the newly created a/b", name)
			}
			return chmodErr
		})
		err := ensureParentDirectories(root, "a/b/leaf.txt", nil)
		if !errors.Is(err, chmodErr) || !strings.Contains(err.Error(), "chmod parent directory a/b") {
			t.Fatalf("ensureParentDirectories error = %v, want wrapped chmod error", err)
		}
		if _, statErr := os.Lstat(filepath.Join(root, "a")); statErr != nil {
			t.Fatalf("pre-existing parent directory was removed after chmod failure: %v", statErr)
		}
		if _, statErr := os.Lstat(filepath.Join(root, "a", "b")); !os.IsNotExist(statErr) {
			t.Fatalf("newly created child directory lstat error = %v, want not exist", statErr)
		}
	})

	t.Run("chmod failure reports failed cleanup", func(t *testing.T) {
		root := t.TempDir()
		removeErr := errors.New("remove boom")
		stubHomemanifestHook(t, &chmodPath, func(string, fs.FileMode) error {
			return errors.New("chmod boom")
		})
		stubHomemanifestHook(t, &removePath, func(string) error {
			return removeErr
		})
		err := ensureParentDirectories(root, "a/b", nil)
		if !errors.Is(err, removeErr) || !strings.Contains(err.Error(), "remove created parent directory a") {
			t.Fatalf("ensureParentDirectories error = %v, want joined cleanup failure", err)
		}
	})

	t.Run("stat failure", func(t *testing.T) {
		root := t.TempDir()
		statErr := errors.New("stat boom")
		stubHomemanifestHook(t, &lstatPath, func(string) (os.FileInfo, error) {
			return nil, statErr
		})
		err := ensureParentDirectories(root, "a/b", nil)
		if !errors.Is(err, statErr) || !strings.Contains(err.Error(), "stat parent directory a") {
			t.Fatalf("ensureParentDirectories error = %v, want wrapped stat error", err)
		}
	})
}

func TestEnsureParentDirectoriesDefaultMode(t *testing.T) {
	root := t.TempDir()
	createdMode := fs.FileMode(0o777)
	stubHomemanifestHook(t, &makeDirectory, func(_ string, mode fs.FileMode) error {
		createdMode = mode
		return nil
	})
	stubHomemanifestHook(t, &chmodPath, func(string, fs.FileMode) error {
		return nil
	})
	if err := ensureParentDirectories(root, "a/b", nil); err != nil {
		t.Fatalf("ensureParentDirectories: %v", err)
	}
	if createdMode != 0o750 {
		t.Fatalf("default parent directory mode = %#o, want %#o", createdMode, fs.FileMode(0o750))
	}
}

func TestEnsureParentDirectoriesTopLevelSkipsRoot(t *testing.T) {
	calls := 0
	stubHomemanifestHook(t, &lstatPath, func(string) (os.FileInfo, error) {
		calls++
		return nil, errors.New("unexpected stat")
	})
	if err := ensureParentDirectories(t.TempDir(), "leaf.txt", nil); err != nil {
		t.Fatalf("ensureParentDirectories leaf: %v", err)
	}
	if calls != 0 {
		t.Fatalf("ensureParentDirectories stat calls = %d, want 0", calls)
	}
}

func TestLoadVolumeEntryErrors(t *testing.T) {
	t.Run("ancestor stat failure", func(t *testing.T) {
		root := t.TempDir()
		ancestorErr := errors.New("ancestor stat boom")
		original := lstatPath
		stubHomemanifestHook(t, &lstatPath, func(name string) (os.FileInfo, error) {
			if name == filepath.Join(root, "a") {
				return nil, ancestorErr
			}
			return original(name)
		})
		entry, exists, err := loadVolumeEntry(root, "a/b")
		if entry != nil || exists || !errors.Is(err, ancestorErr) || !strings.Contains(err.Error(), "stat a") {
			t.Fatalf("loadVolumeEntry = (%v, %v, %v), want wrapped ancestor stat error", entry, exists, err)
		}
	})

	t.Run("entry stat failure", func(t *testing.T) {
		root := t.TempDir()
		target := filepath.Join(root, "file")
		original := lstatPath
		statErr := errors.New("stat boom")
		stubHomemanifestHook(t, &lstatPath, func(name string) (os.FileInfo, error) {
			if name == target {
				return nil, statErr
			}
			return original(name)
		})
		entry, exists, err := loadVolumeEntry(root, "file")
		if entry != nil || exists || !errors.Is(err, statErr) || !strings.Contains(err.Error(), "stat file") {
			t.Fatalf("loadVolumeEntry = (%v, %v, %v), want wrapped entry stat error", entry, exists, err)
		}
	})

	t.Run("symlink read failure", func(t *testing.T) {
		root := t.TempDir()
		makeMergeSymlink(t, root, "link", "target")
		readErr := errors.New("readlink boom")
		stubHomemanifestHook(t, &readlinkPath, func(string) (string, error) {
			return "", readErr
		})
		entry, exists, err := loadVolumeEntry(root, "link")
		if entry != nil || exists || !errors.Is(err, readErr) || !strings.Contains(err.Error(), "read symlink link") {
			t.Fatalf("loadVolumeEntry = (%v, %v, %v), want wrapped readlink error", entry, exists, err)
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

func TestMergeLeavesMergeLikeUserFilesUntouched(t *testing.T) {
	base := mergeManifest(mergeDirEntry("p"))
	volume := t.TempDir()
	makeMergeDir(t, volume, "p", 0o755)
	writeMergeFile(t, volume, "p/user-data", "precious user data", 0o600)
	// Ordinary user files that happen to carry merge-like names are never
	// interpreted as merge artifacts.
	backupLike := ".home-merge-backup-user"
	journalLike := ".home-merge-journal-notes"
	writeMergeFile(t, volume, backupLike, "ordinary user file", 0o600)
	writeMergeFile(t, volume, journalLike, "ordinary journal-like user file", 0o600)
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
	if got := readMergeFile(t, volume, backupLike); got != "ordinary user file" {
		t.Fatalf("backup-like file = %q, want untouched", got)
	}
	if got := readMergeFile(t, volume, journalLike); got != "ordinary journal-like user file" {
		t.Fatalf("journal-like user file = %q, want untouched", got)
	}
}

func TestMergeKeepsLoopingSymlinkAncestor(t *testing.T) {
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
}

func TestApplyWriteRejectsOpaqueKind(t *testing.T) {
	if blocked, err := applyWrite(t.TempDir(), t.TempDir(), Entry{Path: "p", Kind: kindOpaque}); err == nil || blocked {
		t.Fatalf("applyWrite = (blocked=%v, err=%v), want unblocked unknown kind error", blocked, err)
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

func TestVolumeMatchesComparesKindModeStatsDigestTarget(t *testing.T) {
	baseFile := Entry{
		Path: "f", Kind: KindFile, Mode: 0o644, Size: 3,
		MtimeUnixNano: mergeTestMtime, Digest: "base-digest",
	}
	theirsFile := Entry{
		Path: "f", Kind: KindFile, Mode: 0o644, Size: 3,
		MtimeUnixNano: mergeTestMtime, Digest: "theirs-digest",
	}

	if ok, err := volumeMatchesBase(
		&volumeEntry{kind: KindDir, mode: 0o644, size: 3, mtimeUnixNano: mergeTestMtime},
		baseFile,
	); err != nil || ok {
		t.Fatalf("volumeMatchesBase mismatched kind = (%v, %v), want (false, nil)", ok, err)
	}
	if ok, err := volumeMatchesTheirs(
		&volumeEntry{kind: KindDir, mode: 0o644, size: 3, mtimeUnixNano: mergeTestMtime},
		theirsFile,
	); err != nil || ok {
		t.Fatalf("volumeMatchesTheirs mismatched kind = (%v, %v), want (false, nil)", ok, err)
	}

	if ok, err := volumeMatchesBase(
		&volumeEntry{
			kind: KindFile, mode: 0o644, size: 3,
			mtimeUnixNano: mergeTestMtime + 1, digest: "other", digestLoaded: true,
		},
		baseFile,
	); err != nil || ok {
		t.Fatalf("volumeMatchesBase mtime mismatch = (%v, %v), want (false, nil)", ok, err)
	}
	if ok, err := volumeMatchesTheirs(
		&volumeEntry{
			kind: KindFile, mode: 0o644, size: 3,
			mtimeUnixNano: mergeTestMtime + 1, digest: "other", digestLoaded: true,
		},
		theirsFile,
	); err != nil || ok {
		t.Fatalf("volumeMatchesTheirs mtime mismatch = (%v, %v), want (false, nil)", ok, err)
	}

	if ok, err := volumeMatchesBase(
		&volumeEntry{
			kind: KindFile, mode: 0o644, size: 3,
			mtimeUnixNano: mergeTestMtime + 1, digest: "base-digest", digestLoaded: true,
		},
		baseFile,
	); err != nil || !ok {
		t.Fatalf("volumeMatchesBase digest match = (%v, %v), want (true, nil)", ok, err)
	}
	if ok, err := volumeMatchesTheirs(
		&volumeEntry{
			kind: KindFile, mode: 0o644, size: 3,
			mtimeUnixNano: mergeTestMtime + 1, digest: "theirs-digest", digestLoaded: true,
		},
		theirsFile,
	); err != nil || !ok {
		t.Fatalf("volumeMatchesTheirs digest match = (%v, %v), want (true, nil)", ok, err)
	}

	if ok, err := volumeMatchesBase(
		&volumeEntry{kind: KindDir, mode: 0o700},
		Entry{Path: "d", Kind: KindDir, Mode: 0o755},
	); err != nil || ok {
		t.Fatalf("volumeMatchesBase dir mode mismatch = (%v, %v), want (false, nil)", ok, err)
	}

	baseLink := Entry{Path: "l", Kind: KindSymlink, Mode: 0o777, Target: "target"}
	theirsLink := Entry{Path: "l", Kind: KindSymlink, Mode: 0o777, Target: "target"}
	for _, tc := range []struct {
		name   string
		volume *volumeEntry
	}{
		{name: "mode mismatch", volume: &volumeEntry{kind: KindSymlink, mode: 0o700, target: "target"}},
		{name: "target mismatch", volume: &volumeEntry{kind: KindSymlink, mode: 0o777, target: "other"}},
	} {
		if ok, err := volumeMatchesBase(tc.volume, baseLink); err != nil || ok {
			t.Fatalf("volumeMatchesBase symlink %s = (%v, %v), want (false, nil)", tc.name, ok, err)
		}
	}
	if ok, err := volumeMatchesTheirs(
		&volumeEntry{kind: KindSymlink, mode: 0o777, target: "other"},
		theirsLink,
	); err != nil || ok {
		t.Fatalf("volumeMatchesTheirs symlink target mismatch = (%v, %v), want (false, nil)", ok, err)
	}

	digestErr := errors.New("digest boom")
	stubHomemanifestHook(t, &volumeDigestHook, func(string) (string, error) {
		return "", digestErr
	})
	if ok, err := volumeMatchesBase(
		&volumeEntry{kind: KindFile, mode: 0o644, size: 3, mtimeUnixNano: mergeTestMtime + 1},
		baseFile,
	); ok || !errors.Is(err, digestErr) {
		t.Fatalf("volumeMatchesBase digest error = (%v, %v), want (false, wrapped)", ok, err)
	}
	if ok, err := volumeMatchesTheirs(
		&volumeEntry{kind: KindFile, mode: 0o644, size: 3, mtimeUnixNano: mergeTestMtime + 1},
		theirsFile,
	); ok || !errors.Is(err, digestErr) {
		t.Fatalf("volumeMatchesTheirs digest error = (%v, %v), want (false, wrapped)", ok, err)
	}
}

func TestVolumeDigestCachesComputedDigest(t *testing.T) {
	calls := 0
	stubHomemanifestHook(t, &volumeDigestHook, func(string) (string, error) {
		calls++
		return "computed-digest", nil
	})
	volume := &volumeEntry{fullPath: "x"}
	first, err := volumeDigest(volume)
	if err != nil || first != "computed-digest" {
		t.Fatalf("first volumeDigest = (%q, %v), want computed-digest", first, err)
	}
	second, err := volumeDigest(volume)
	if err != nil || second != "computed-digest" {
		t.Fatalf("second volumeDigest = (%q, %v), want cached computed-digest", second, err)
	}
	if calls != 1 {
		t.Fatalf("volumeDigest hook calls = %d, want 1", calls)
	}
}

func TestSemanticEntryEqualComparesEveryField(t *testing.T) {
	base := Entry{Path: "p", Kind: KindFile, Mode: 0o644, Digest: "digest", Target: ""}
	same := base
	if !semanticEntryEqual(base, same) {
		t.Fatal("semanticEntryEqual equal entries = false, want true")
	}
	changedKind := base
	changedKind.Kind = KindDir
	if semanticEntryEqual(base, changedKind) {
		t.Fatal("semanticEntryEqual differing kind = true, want false")
	}
	changedMode := base
	changedMode.Mode = 0o600
	if semanticEntryEqual(base, changedMode) {
		t.Fatal("semanticEntryEqual differing mode = true, want false")
	}
	changedDigest := base
	changedDigest.Digest = "other"
	if semanticEntryEqual(base, changedDigest) {
		t.Fatal("semanticEntryEqual differing digest = true, want false")
	}
	changedTarget := base
	changedTarget.Target = "target"
	if semanticEntryEqual(base, changedTarget) {
		t.Fatal("semanticEntryEqual differing target = true, want false")
	}
}

func TestBuildMergeIndexSortsPaths(t *testing.T) {
	base := mergeManifest(
		mergeFileEntry("c.txt", "c", 0o644),
		mergeFileEntry("a.txt", "a", 0o644),
	)
	theirs := mergeManifest(
		mergeFileEntry("b.txt", "b", 0o644),
		mergeFileEntry("a.txt", "a", 0o644),
	)
	_, _, paths := buildMergeIndex(MergeRequest{Base: &base, Theirs: theirs})
	want := []string{"a.txt", "b.txt", "c.txt"}
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("buildMergeIndex paths = %v, want %v", paths, want)
	}
}

func TestResultOfPlanSortsAndDeduplicatesConflicts(t *testing.T) {
	plan := newMergePlan()
	plan.conflicts = []string{"z", "a", "z", "a"}
	result := resultOfPlan(&plan)
	want := []string{"a", "z"}
	if !reflect.DeepEqual(result.Conflicts, want) {
		t.Fatalf("resultOfPlan conflicts = %v, want %v", result.Conflicts, want)
	}
}

func TestApplyDirRemovalsOrdersDeepestThenReverseLexical(t *testing.T) {
	root := t.TempDir()
	makeMergeDir(t, root, "a/b", 0o755)
	makeMergeDir(t, root, "a", 0o755)
	makeMergeDir(t, root, "z", 0o755)
	plan := newMergePlan()
	plan.dirRemovals = []string{"a", "z", "a/b"}
	original := removePath
	var removed []string
	stubHomemanifestHook(t, &removePath, func(name string) error {
		relative, err := filepath.Rel(root, name)
		if err != nil {
			t.Fatalf("rel %s: %v", name, err)
		}
		removed = append(removed, relative)
		return original(name)
	})
	if err := applyDirRemovals(root, &plan); err != nil {
		t.Fatalf("applyDirRemovals: %v", err)
	}
	want := []string{"a/b", "z", "a"}
	if !reflect.DeepEqual(removed, want) {
		t.Fatalf("removal order = %v, want %v", removed, want)
	}
}

func TestHasAncestorInChecksEveryProperPrefix(t *testing.T) {
	cases := []struct {
		name        string
		relative    string
		directories []string
		want        bool
	}{
		{name: "deepest ancestor matches", relative: "a/b/c", directories: []string{"a/b"}, want: true},
		{name: "top ancestor matches", relative: "a/b/c", directories: []string{"a"}, want: true},
		{name: "full path is not an ancestor", relative: "a/b/c", directories: []string{"a/b/c"}, want: false},
		{name: "top level has no ancestor", relative: "a", directories: []string{"a"}, want: false},
		{name: "no ancestors match", relative: "a/b", directories: []string{"c"}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			directories := map[string]struct{}{}
			for _, directory := range tc.directories {
				directories[directory] = struct{}{}
			}
			if got := hasAncestorIn(tc.relative, directories); got != tc.want {
				t.Fatalf("hasAncestorIn(%q, %v) = %v, want %v", tc.relative, tc.directories, got, tc.want)
			}
		})
	}
}

func TestAncestorBlocksChecksOnlyProperAncestors(t *testing.T) {
	t.Run("top level skips stat", func(t *testing.T) {
		calls := 0
		stubHomemanifestHook(t, &lstatPath, func(string) (os.FileInfo, error) {
			calls++
			return nil, errors.New("unexpected stat")
		})
		blocked, err := ancestorBlocks(t.TempDir(), "leaf")
		if blocked || err != nil || calls != 0 {
			t.Fatalf("ancestorBlocks leaf = (%v, %v, calls=%d), want (false, nil, 0)", blocked, err, calls)
		}
	})

	t.Run("missing ancestor does not block", func(t *testing.T) {
		root := t.TempDir()
		blocked, err := ancestorBlocks(root, "a/b")
		if blocked || err != nil {
			t.Fatalf("ancestorBlocks missing ancestor = (%v, %v), want (false, nil)", blocked, err)
		}
	})

	t.Run("entry itself is not an ancestor", func(t *testing.T) {
		root := t.TempDir()
		makeMergeDir(t, root, "a", 0o755)
		writeMergeFile(t, root, "a/b", "file", 0o644)
		blocked, err := ancestorBlocks(root, "a/b")
		if blocked || err != nil {
			t.Fatalf("ancestorBlocks entry itself = (%v, %v), want (false, nil)", blocked, err)
		}
	})

	t.Run("later ancestor blocks", func(t *testing.T) {
		root := t.TempDir()
		makeMergeDir(t, root, "a", 0o755)
		writeMergeFile(t, root, "a/b", "file", 0o644)
		blocked, err := ancestorBlocks(root, "a/b/c")
		if !blocked || err != nil {
			t.Fatalf("ancestorBlocks later ancestor = (%v, %v), want (true, nil)", blocked, err)
		}
	})

	t.Run("stat failure is wrapped", func(t *testing.T) {
		root := t.TempDir()
		statErr := errors.New("stat boom")
		original := lstatPath
		stubHomemanifestHook(t, &lstatPath, func(name string) (os.FileInfo, error) {
			if name == filepath.Join(root, "a") {
				return nil, statErr
			}
			return original(name)
		})
		blocked, err := ancestorBlocks(root, "a/b")
		if blocked || !errors.Is(err, statErr) || !strings.Contains(err.Error(), "stat a") {
			t.Fatalf("ancestorBlocks stat failure = (%v, %v), want (false, wrapped stat a)", blocked, err)
		}
	})
}

func TestRemoveEmptyDirectory(t *testing.T) {
	t.Run("missing directory is success", func(t *testing.T) {
		root := t.TempDir()
		if err := removeEmptyDirectory(filepath.Join(root, "missing")); err != nil {
			t.Fatalf("removeEmptyDirectory missing = %v, want nil", err)
		}
	})

	t.Run("read failure is returned", func(t *testing.T) {
		root := t.TempDir()
		readErr := errors.New("readdir boom")
		stubHomemanifestHook(t, &readDirectory, func(string) ([]os.DirEntry, error) {
			return nil, readErr
		})
		err := removeEmptyDirectory(filepath.Join(root, "dir"))
		if !errors.Is(err, readErr) {
			t.Fatalf("removeEmptyDirectory read failure = %v, want readdir boom", err)
		}
	})
}
