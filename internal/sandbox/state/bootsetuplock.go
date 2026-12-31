package state

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/inoio/agents-sandbox/internal/hostlock"
)

// BootSetupLockName is the file name of the per-key boot-setup lock inside
// ProjectVMLockDir, beside the project-VM lock. A run that owes the boot setup
// holds it from before it forgets or rewrites the home files through its ready
// hooks, so a second boot-owing run waits instead of replacing the hook scripts
// before the first runs them.
const BootSetupLockName = "boot-setup.lock"

// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT,ARITHMETIC_BASE reason="the interval only paces retries; any positive value retries until the lock is free or ctx ends"
const bootSetupLockPoll = 50 * time.Millisecond

var (
	mkdirBootSetupLock = os.MkdirAll
	openBootSetupLock  = os.OpenFile
)

// flockBootSetupLock takes the exclusive advisory lock on the boot-setup lock
// file non-blockingly; the caller paces its waits through hostlock.PollAcquire.
var flockBootSetupLock = func(f *os.File, _ bool) error {
	return hostlock.ExclusiveNonBlocking(f)
}

// AcquireBootSetupLock takes the per-(slug, agent) boot-setup flock, waiting
// for its holder only while ctx lasts, and returns the function that releases
// it. onWait is called once before it waits when another holder has the lock,
// so the caller can say why it waits. The lock lives in ProjectVMLockDir beside
// the project-VM lock, under the never-deleted locks tree, and the flock
// auto-releases on process exit. It is not reentrant: a second blocking acquire
// of the same path in this process fails fast.
func AcquireBootSetupLock(ctx context.Context, k Key, onWait func()) (func(), error) {
	path := filepath.Join(ProjectVMLockDir(k), BootSetupLockName)
	if err := holdLockPath(path); err != nil {
		return nil, err
	}
	notified := false
	release, _, err := hostlock.PollAcquire(ctx, bootSetupLockPoll, func() (func(), bool, error) {
		lockRelease, acquired, lockErr := lockBootSetup(k)
		if lockErr != nil {
			// gomutants:disable-next-line RETURN_TRUE reason="PollAcquire returns lockErr before the acquired result, so the boolean is unobservable here"
			return nil, false, lockErr
		}
		if !acquired && !notified && onWait != nil {
			notified = true
			onWait()
		}
		return lockRelease, acquired, nil
	})
	if err != nil {
		releaseLockPath(path)
		return nil, err
	}
	return func() {
		release()
		releaseLockPath(path)
	}, nil
}

// lockBootSetup takes the boot-setup lock non-blockingly, reporting contention
// as acquired=false with a nil release.
func lockBootSetup(k Key) (func(), bool, error) {
	return lockProjectVMDir(k, false, sandboxDirLockSpec{
		name:       BootSetupLockName,
		openLabel:  "boot setup lock",
		flockLabel: "boot setup lock",
		mkdir:      mkdirBootSetupLock,
		open:       openBootSetupLock,
		flock:      flockBootSetupLock,
	})
}
