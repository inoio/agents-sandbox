//go:build !linux

package main

import (
	"os"
	"path/filepath"
)

var lchown = os.Lchown

// chownTreeRecursive is the host-test fallback; the guest helper builds only
// for Linux, where chownTreeRecursive uses descriptor-relative traversal.
func chownTreeRecursive(uid, gid int, path string) error {
	info, err := lstatPath(path)
	if err != nil {
		return err
	}
	if chownErr := lchown(path, uid, gid); chownErr != nil {
		return chownErr
	}
	if !info.IsDir() {
		return nil
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	var firstErr error
	for _, entry := range entries {
		firstErr = keepFirstError(firstErr, chownTreeRecursive(uid, gid, filepath.Join(path, entry.Name())))
	}
	return firstErr
}
