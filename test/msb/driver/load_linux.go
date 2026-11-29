//go:build linux

package driver

import "os"

// procLoadavgPath and readProcLoadavg are seams so the reader is testable
// without the host's own load average.
var (
	procLoadavgPath = "/proc/loadavg"
	//testenv:allow the suite sizes its parallelism from the host's load
	readProcLoadavg = os.ReadFile
)

// hostLoadAverage1 returns the host's 1-minute load average from /proc/loadavg,
// or ok=false when it cannot be read.
func hostLoadAverage1() (float64, bool) {
	//testenv:allow the suite sizes its parallelism from the host's load
	data, err := readProcLoadavg(procLoadavgPath)
	if err != nil {
		return 0, false
	}
	return parseLoadAverage(string(data))
}
