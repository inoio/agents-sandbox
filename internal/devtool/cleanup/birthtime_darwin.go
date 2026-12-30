//go:build darwin

package cleanup

import "syscall"

// fileBirthTime returns path's birth time in Unix seconds when the filesystem
// reports it.
func fileBirthTime(path string) (int64, bool) {
	var stat syscall.Stat_t
	if err := syscall.Lstat(path, &stat); err != nil {
		return 0, false
	}
	if stat.Birthtimespec.Sec <= 0 {
		return 0, false
	}
	return stat.Birthtimespec.Sec, true
}
