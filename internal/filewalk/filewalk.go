// Package filewalk provides the best-effort recursive file walk shared by the
// agent provisioning and config-mirror code.
package filewalk

import (
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/inoio/agents-sandbox/internal/projectguard"
)

// Entry is a regular file visited during a walk. Data is nil for a file the
// walk recorded without reading it, which is a file larger than the walk's
// content cap; Size and ModTime still describe it.
type Entry struct {
	Path    string
	Rel     string
	Data    []byte
	Mode    fs.FileMode
	Size    int64
	ModTime time.Time
}

// Walk visits every readable regular file under root in lexical order. filter
// is consulted for each entry with its root-relative path and directory flag;
// returning false skips a file or prunes a directory. Unreadable entries and
// files whose metadata or contents cannot be read are skipped, so a single bad
// file never aborts the walk. An error returned by visit aborts the walk.
func Walk(root string, filter func(rel string, isDir bool) bool, visit func(Entry) error) error {
	// gomutants:disable-next-line INTEGER_DECREMENT reason="WalkCapped reads every file when maxReadBytes is zero or less, so a cap of 0 and -1 are the same"
	return WalkCapped(root, 0, filter, visit)
}

// WalkCapped is Walk with a content-read cap: a file larger than maxReadBytes is
// visited with a nil Data and its Size and ModTime set, so a caller that only
// needs a file's metadata never loads it into memory. A maxReadBytes of zero or
// less reads every file, exactly like Walk.
func WalkCapped(
	root string,
	maxReadBytes int64,
	filter func(rel string, isDir bool) bool,
	visit func(Entry) error,
) error {
	walkRoot := resolvedWalkRoot(root)
	var reached []string
	err := filepath.WalkDir(walkRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // best-effort: skip entries the walk cannot read
		}
		rel, _ := filepath.Rel(walkRoot, path)
		if rel == "." {
			return nil
		}
		if !filter(rel, d.IsDir()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() { // gomutants:disable BRANCH_IF reason="filter runs before the directory check and the directory branch above returns SkipDir, and WalkDir's root callback always yields isDir true, so the only directory reaching here is the pruned root"
			return nil
		}
		if isDirectorySymlink(path, d) {
			return nil
		}
		entryPath := spelledWalkPath(root, walkRoot, path)
		data, mode, size, modTime, ok := readFile(entryPath, maxReadBytes)
		if !ok {
			return nil
		}
		reached = append(reached, entryPath)
		return visit(Entry{Path: entryPath, Rel: rel, Data: data, Mode: mode, Size: size, ModTime: modTime})
	})
	if err != nil {
		return err
	}
	// An approved project file the walk would have taken but did not reach was
	// deleted since the approval: that stops the run rather than going missing.
	return projectguard.CheckListing(walkRoot, reached, func(rel string) bool { return selected(filter, rel) })
}

// resolvedWalkRoot resolves root when root itself is a symlink to a directory,
// so the walk mirrors the tree the snippet readers list. A missing root or a
// non-directory link stays as spelled.
func resolvedWalkRoot(root string) string {
	info, err := os.Lstat(root)
	if err != nil || info.Mode()&fs.ModeSymlink == 0 {
		return root
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return root
	}
	info, err = os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return root
	}
	return resolved
}

// spelledWalkPath maps a path visited under walkRoot back under the spelled
// root, so entries keep the path the readers name while following a root link.
func spelledWalkPath(root, walkRoot, path string) string {
	if root == walkRoot {
		return path
	}
	rel, _ := filepath.Rel(walkRoot, path)
	return filepath.Join(root, rel)
}

// isDirectorySymlink reports whether entry is a symlink to a directory. The
// walk skips it before reading, matching the projection, which omits it.
func isDirectorySymlink(path string, entry fs.DirEntry) bool {
	if entry.Type()&fs.ModeSymlink == 0 {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// selected reports whether filter takes the file at rel: every directory
// above it and the file itself pass.
func selected(filter func(rel string, isDir bool) bool, rel string) bool {
	for dir := filepath.Dir(rel); dir != "."; dir = filepath.Dir(dir) {
		if !filter(dir, true) {
			return false
		}
	}
	return filter(rel, false)
}

// readFile returns the contents and metadata of path. ok is false when the
// metadata or contents cannot be read, so a best-effort walk can skip it. A
// file larger than maxReadBytes (when maxReadBytes is positive) is returned with
// a nil data slice and ok true, so the walk records it without loading it.
func readFile(path string, maxReadBytes int64) ([]byte, fs.FileMode, int64, time.Time, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, 0, 0, time.Time{}, false
	}
	if maxReadBytes > 0 && info.Size() > maxReadBytes {
		return nil, info.Mode().Perm(), info.Size(), info.ModTime(), true
	}
	data, err := projectguard.ReadFile(path, os.ReadFile)
	if err != nil {
		return nil, 0, 0, time.Time{}, false
	}
	return data, info.Mode().Perm(), info.Size(), info.ModTime(), true
}
