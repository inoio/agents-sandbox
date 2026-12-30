package proc

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// pinProcess records the child's start time so a reused PID cannot be mistaken
// for the original process-group leader during cleanup.
func pinProcess(process *os.Process) (func(int) bool, func()) {
	token, ok := processToken(process.Pid)
	if !ok {
		return func(int) bool { return true }, func() {}
	}
	return func(pid int) bool {
		current, ok := processToken(pid)
		return !ok || current == token
	}, func() {}
}

func processToken(pid int) (string, bool) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return "", false
	}
	start := info.Proc.P_starttime
	return fmt.Sprintf("%d.%d", start.Sec, start.Usec), true
}
