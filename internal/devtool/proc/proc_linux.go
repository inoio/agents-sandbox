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

var (
	readProcessDirectory = os.ReadDir
	readProcessStatFile  = os.ReadFile
)

func processChildren() map[int][]processIdentity {
	children := make(map[int][]processIdentity)
	entries, err := readProcessDirectory("/proc")
	if err != nil {
		return children
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		data, err := readProcessStatFile("/proc/" + entry.Name() + "/stat")
		if err != nil {
			continue
		}
		parent, start, ok := parseProcStat(data)
		if !ok {
			continue
		}
		children[parent] = append(children[parent], processIdentity{pid: pid, token: start})
	}
	return children
}
