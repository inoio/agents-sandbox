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

func processChildren() map[int][]processIdentity {
	children := make(map[int][]processIdentity)
	processes, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return children
	}
	for _, process := range processes {
		pid := int(process.Proc.P_pid)
		if pid <= 0 {
			continue
		}
		parent := int(process.Eproc.Ppid)
		start := process.Proc.P_starttime
		token := fmt.Sprintf("%d.%d", start.Sec, start.Usec)
		children[parent] = append(children[parent], processIdentity{pid: pid, token: token})
	}
	return children
}
