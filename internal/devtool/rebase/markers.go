package rebase

import (
	"bytes"
	"io/fs"
	"slices"
)

var conflictMarkerPrefixes = [][]byte{
	[]byte("<<<<<<<"),
	[]byte("======="),
	[]byte(">>>>>>>"),
}

// scanConflictMarkers returns the sorted repo-relative paths of regular files
// containing a line that starts with a conflict marker. Hidden files are
// scanned; .git directories, symlinks, and unreadable entries are skipped.
func scanConflictMarkers(fsys fs.FS) []string {
	var markers []string
	_ = fs.WalkDir(fsys, ".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil //nolint:nilerr // unreadable entries are skipped
		}
		if entry.IsDir() {
			if entry.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		data, err := fs.ReadFile(fsys, path)
		if err != nil {
			return nil //nolint:nilerr // unreadable entries are skipped
		}
		if hasConflictMarkerLine(data) {
			markers = append(markers, path)
		}
		return nil
	})
	slices.Sort(markers)
	return markers
}

func hasConflictMarkerLine(data []byte) bool {
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		for _, prefix := range conflictMarkerPrefixes {
			if bytes.HasPrefix(line, prefix) {
				return true
			}
		}
	}
	return false
}
