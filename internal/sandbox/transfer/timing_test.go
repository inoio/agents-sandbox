package transfer

import (
	"runtime"
	"runtime/debug"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// timingAttempts is the number of samples a timing check takes when one
// breaches its budget. A real scaling regression breaches every time; a
// scheduler or GC stall on a loaded runner usually clears on the next sample.
const timingAttempts = 3

// measureCPU runs run and returns its result and the process's user+system CPU
// time. Measuring CPU time instead of wall time keeps a runner that deschedules
// the process from inflating the sample. Callers must not use t.Parallel: the
// process-wide clock would include sibling tests' work.
//
// GC is disabled for the sample and collected afterwards, because the
// process-wide clock also counts the runtime's concurrent GC goroutines.
func measureCPU[R any](t *testing.T, run func() R) (R, time.Duration) {
	t.Helper()
	previous := debug.SetGCPercent(-1)
	defer func() {
		debug.SetGCPercent(previous)
		if previous >= 0 {
			runtime.GC()
		}
	}()
	start := processCPUTime(t)
	result := run()
	elapsed := processCPUTime(t) - start
	return result, elapsed
}

func processCPUTime(t *testing.T) time.Duration {
	t.Helper()
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		t.Fatalf("getrusage: %v", err)
	}
	return time.Duration(usage.Utime.Sec+usage.Stime.Sec)*time.Second +
		time.Duration(usage.Utime.Usec+usage.Stime.Usec)*time.Microsecond
}

// measureWithinBudget samples run up to timingAttempts times and returns the
// first sample whose CPU time fits the budget, or the last sample when none
// does.
func measureWithinBudget(t *testing.T, budget time.Duration, run func() TransferResult) cpuSample {
	t.Helper()
	return retryTiming(func() cpuSample {
		result, elapsed := measureCPU(t, run)
		return cpuSample{result: result, elapsed: elapsed}
	}, func(sample cpuSample) bool { return sample.elapsed < budget })
}

type cpuSample struct {
	result  TransferResult
	elapsed time.Duration
}

// retryTiming returns the first acceptable sample, or the last sample when
// timingAttempts samples are all unacceptable.
func retryTiming[S any](sample func() S, acceptable func(S) bool) S {
	var last S
	for range timingAttempts {
		last = sample()
		if acceptable(last) {
			return last
		}
	}
	return last
}

func TestRetryTimingStopsAtTheFirstAcceptableSample(t *testing.T) {
	t.Parallel()
	samples := []int{1, 2, 3, 4, 5}
	taken := 0
	got := retryTiming(func() int {
		value := samples[taken]
		taken++
		return value
	}, func(value int) bool { return value == 3 })
	require.Equal(t, 3, got)
	require.Equal(t, 3, taken)
}

func TestMeasureCPURestoresGCAfterAnEarlyExit(t *testing.T) {
	original := debug.SetGCPercent(100)
	t.Cleanup(func() { debug.SetGCPercent(original) })
	debug.SetGCPercent(100)

	func() {
		defer func() {
			require.Equal(t, "sample failed", recover())
		}()
		measureCPU(t, func() int {
			panic("sample failed")
		})
	}()

	restored := debug.SetGCPercent(100)
	require.Equal(t, 100, restored)
}

func TestRetryTimingReturnsTheLastSampleAfterExhaustingAttempts(t *testing.T) {
	t.Parallel()
	taken := 0
	got := retryTiming(func() int {
		taken++
		return taken
	}, func(int) bool { return false })
	require.Equal(t, timingAttempts, taken)
	require.Equal(t, timingAttempts, got)
}
