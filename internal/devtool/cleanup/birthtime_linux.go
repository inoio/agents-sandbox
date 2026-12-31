//go:build linux

package cleanup

import "golang.org/x/sys/unix"

// platformBirthTimeStat returns path's birth time from statx when reported.
func platformBirthTimeStat(path string) birthTimeStat {
	var stat unix.Statx_t
	err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BTIME, &stat)
	return birthTimeStat{
		valid:   err == nil && stat.Mask&unix.STATX_BTIME != 0,
		seconds: stat.Btime.Sec,
	}
}
