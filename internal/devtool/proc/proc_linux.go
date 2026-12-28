package proc

import (
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// pinProcess keeps a duplicate of the child's pidfd open until group cleanup
// finishes, and also checks the recorded leader start time so a reused PID is
// never mistaken for the original process group.
func pinProcess(process *os.Process) (func(int) bool, func()) {
	token, hasToken := processToken(process.Pid)
	verify := func(pid int) bool {
		if !hasToken {
			return true
		}
		current, ok := processToken(pid)
		return !ok || current == token
	}
	duplicate := -1
	_ = process.WithHandle(func(handle uintptr) {
		if fd, err := unix.FcntlInt(handle, unix.F_DUPFD_CLOEXEC, 0); err == nil {
			duplicate = fd
		}
	})
	return verify, func() {
		if duplicate >= 0 {
			_ = unix.Close(duplicate)
		}
	}
}

func processToken(pid int) (string, bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", false
	}
	return parseProcStatStartTime(data)
}
