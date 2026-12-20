package state

import (
	"time"

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
)

// writeStateFile is the durable writer the state funnels (per-key state, the
// launcher-global root state, and pending-image markers) use. Tests substitute
// it to force a write failure without permission bits, which an effective uid
// of 0 bypasses.
var writeStateFile = atomicwrite.WriteFile

// OverrideStateWriteForTest replaces the writer the state funnels use and
// returns a restore function. Tests use it to force a write failure
// deterministically, without permission bits an effective uid of 0 bypasses.
//
//deadcode:ignore reason="test seam: only tests set it"
func OverrideStateWriteForTest(write func(path string, data []byte) error) func() {
	previous := writeStateFile
	writeStateFile = write
	return func() { writeStateFile = previous }
}

// OverridePendingImageRemoveForTest replaces the remover used by
// ClearPendingImage and returns a restore function, so tests can force a
// clear failure without relying on permission bits that an effective uid of 0
// bypasses.
//
//deadcode:ignore reason="test seam: only tests set it"
func OverridePendingImageRemoveForTest(remove func(path string) error) func() {
	previous := removePendingImageFile
	removePendingImageFile = remove
	return func() { removePendingImageFile = previous }
}

// OverridePendingImageJobLockRetryForTest replaces the background-job lock
// retry window and interval and returns a restore function, so tests can
// exercise transient and persistent contention without waiting the production
// window.
//
//deadcode:ignore reason="test seam: only tests set it"
func OverridePendingImageJobLockRetryForTest(window, interval time.Duration) func() {
	previousWindow, previousInterval := pendingImageJobLockRetryWindow, pendingImageJobLockRetryInterval
	pendingImageJobLockRetryWindow, pendingImageJobLockRetryInterval = window, interval
	return func() {
		pendingImageJobLockRetryWindow, pendingImageJobLockRetryInterval = previousWindow, previousInterval
	}
}
