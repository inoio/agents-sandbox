//go:build linux

package cleanup

import "golang.org/x/sys/unix"

// fileBirthTime returns path's birth time in Unix seconds when statx reports it.
func fileBirthTime(path string) (int64, bool) {
	var stat unix.Statx_t
	err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BTIME, &stat)
	if err != nil {
		return 0, false
	}
	if stat.Mask&unix.STATX_BTIME == 0 || stat.Btime.Sec <= 0 {
		return 0, false
	}
	return stat.Btime.Sec, true
}
