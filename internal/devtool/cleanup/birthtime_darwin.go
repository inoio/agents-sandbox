//go:build darwin

package cleanup

import "syscall"

// platformBirthTimeStat returns path's birth time when the filesystem reports
// it.
func platformBirthTimeStat(path string) birthTimeStat {
	var stat syscall.Stat_t
	err := syscall.Lstat(path, &stat)
	return birthTimeStat{
		valid:   err == nil,
		seconds: stat.Birthtimespec.Sec,
	}
}
