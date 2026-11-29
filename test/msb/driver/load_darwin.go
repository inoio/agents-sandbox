//go:build darwin

package driver

import "golang.org/x/sys/unix"

// hostLoadAverage1 returns the host's 1-minute load average from macOS's
// vm.loadavg, or ok=false when it cannot be read. The sysctl returns the native
// binary `struct loadavg`, not the brace-delimited text the `sysctl` command
// prints, so it is read raw and decoded (see decodeDarwinLoadAverage).
func hostLoadAverage1() (float64, bool) {
	//testenv:allow the suite sizes its parallelism from the host's load
	raw, err := unix.SysctlRaw("vm.loadavg")
	if err != nil {
		return 0, false
	}
	return decodeDarwinLoadAverage(raw)
}
