package rebase

import (
	"bufio"
	"bytes"
	"errors"
	"io"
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
			return nil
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
		file, err := fsys.Open(path)
		if err != nil {
			return nil
		}
		defer func() { _ = file.Close() }()
		if fileHasConflictMarker(file) {
			markers = append(markers, path)
		}
		return nil
	})
	slices.Sort(markers)
	return markers
}

func fileHasConflictMarker(file fs.File) bool {
	reader := bufio.NewReader(file)
	atLineStart := true
	found := false
	for {
		chunk, err := reader.ReadSlice('\n')
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) && !errors.Is(err, io.EOF) {
			return false
		}
		if !found && atLineStart && hasConflictMarkerPrefix(chunk) {
			found = true
		}
		atLineStart = len(chunk) > 0 && chunk[len(chunk)-1] == '\n'
		if errors.Is(err, io.EOF) {
			return found
		}
	}
}

func hasConflictMarkerPrefix(line []byte) bool {
	for _, prefix := range conflictMarkerPrefixes {
		if bytes.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}
