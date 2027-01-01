package volume

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// homeVolumeWriteLockName returns the host-global per-volume advisory lock name
// shared by a keep merge that writes the volume and a volume edit session that
// mounts the source volume writable, whichever project slug recorded it. The
// edit takes the project-VM lifecycle lock before this lock. The volume name
// is hashed so any name is a safe lock file name.
func homeVolumeWriteLockName(volume string) string {
	sum := sha256.Sum256([]byte(volume))
	return "home-volume-write-" + hex.EncodeToString(sum[:16]) + ".lock"
}

// acquireHomeVolumeWriteLock takes the host-global per-volume advisory lock
// protecting volume from concurrent writers across project slugs. onWait, if
// set, runs once before blocking when another process holds the lock. The lock
// auto-releases when the holder exits.
func acquireHomeVolumeWriteLock(
	ctx context.Context,
	volume string,
	onWait func(),
) (func(), error) {
	return state.AcquireGlobalLockContext(ctx, homeVolumeWriteLockName(volume), onWait)
}

// acquireVolumeWriteLock is the seam production paths call; tests replace it
// to simulate contention or acquisition failures.
var acquireVolumeWriteLock = acquireHomeVolumeWriteLock

// acquireProjectVMLock is the seam for the exclusive project-VM lifecycle lock
// a writable volume edit holds before its source-volume write lock; its wait
// ends when the operation's context does. Tests replace it to simulate
// acquisition failure.
var acquireProjectVMLock = state.AcquireProjectVMLockContext
