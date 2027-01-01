//go:build linux

package main

import (
	"errors"
	"os"
	"sort"
	"strings"
	"syscall"
)

// Linux AT_* and O_* constants; the syscall package does not export them.
const (
	atFDCWD           = -100
	atSymlinkNofollow = 0x100
	oPath             = 0x200000
)

var (
	openAt     = syscall.Openat
	fchownAt   = syscall.Fchownat
	fchownFile = syscall.Fchown
	closeFD    = syscall.Close
)

// chownTreeRecursive walks real directories through pinned directory
// descriptors, changes each entry relative to its parent descriptor without
// following symlinks, and never rebuilds a pathname from child names.
func chownTreeRecursive(uid, gid int, path string) error {
	parentFD, name, err := openParentDir(path)
	if err != nil {
		return err
	}
	defer func() { _ = closeFD(parentFD) }()
	return chownEntry(parentFD, name, uid, gid)
}

func openParentDir(path string) (int, string, error) {
	absolute := strings.HasPrefix(path, "/")
	anchor := "."
	if absolute {
		anchor = "/"
	}
	// Ancestor descriptors only resolve child names, so O_PATH keeps them
	// usable when an ancestor grants search without read permission.
	dirFD, err := openAt(atFDCWD, anchor, oPath|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return -1, "", err
	}
	components := strings.Split(path, "/")
	cleaned := components[:0]
	for _, component := range components {
		if component == "" || component == "." {
			continue
		}
		cleaned = append(cleaned, component)
	}
	if len(cleaned) == 0 {
		return dirFD, ".", nil
	}
	for _, component := range cleaned[:len(cleaned)-1] {
		nextFD, openErr := openAt(
			dirFD,
			component,
			oPath|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC,
			0,
		)
		_ = closeFD(dirFD)
		if openErr != nil {
			return -1, "", openErr
		}
		dirFD = nextFD
	}
	return dirFD, cleaned[len(cleaned)-1], nil
}

func chownEntry(parentFD int, name string, uid, gid int) error {
	dirFD, err := openAt(
		parentFD,
		name,
		syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC,
		0,
	)
	if err == nil {
		return chownDirectory(dirFD, uid, gid)
	}
	if !errors.Is(err, syscall.ENOTDIR) && !errors.Is(err, syscall.ELOOP) {
		return err
	}
	return fchownAt(parentFD, name, uid, gid, atSymlinkNofollow)
}

func entryNameLess(left, right os.DirEntry) bool {
	return left.Name() < right.Name()
}

func sortEntriesByName(entries []os.DirEntry) {
	sort.Slice(entries, func(i, j int) bool { return entryNameLess(entries[i], entries[j]) })
}

func chownDirectory(dirFD int, uid, gid int) error {
	file := os.NewFile(uintptr(dirFD), "")
	defer func() { _ = file.Close() }()
	if err := fchownFile(dirFD, uid, gid); err != nil {
		return err
	}
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="ReadDir returns all entries for any n <= 0, so 0 and -2 behave like -1"
	entries, err := file.ReadDir(-1)
	if err != nil {
		return err
	}
	sortEntriesByName(entries)
	var firstErr error
	for _, entry := range entries {
		firstErr = keepFirstError(firstErr, chownEntry(dirFD, entry.Name(), uid, gid))
	}
	return firstErr
}
