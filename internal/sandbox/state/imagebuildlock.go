package state

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/inoio/agents-sandbox/internal/hostlock"
)

// ImageBuildLockName is the file name of the per-key runner-image build lock
// inside ProjectVMLockDir.
const ImageBuildLockName = "image-build.lock"

var (
	mkdirImageBuildLock = os.MkdirAll
	openImageBuildLock  = os.OpenFile
)

// flockImageBuildLock takes an exclusive advisory lock on the image-build lock
// file, non-blocking when blocking is false.
var flockImageBuildLock = func(f *os.File, blocking bool) error {
	if blocking {
		return hostlock.Exclusive(f)
	}
	return hostlock.ExclusiveNonBlocking(f)
}

// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT,ARITHMETIC_BASE reason="the interval only paces retries; any positive value retries until the lock is free or ctx ends"
const imageBuildLockPoll = 50 * time.Millisecond

// AcquireImageBuildLock takes the per-(slug, agent) runner-image build lock,
// waiting for its holder only while ctx lasts, and returns the function that
// releases it. It serializes runner-image builds and microsandbox image loads
// for one key across processes, so a foreground build waits for an in-progress
// background build and then rechecks instead of building twice. A cancelled ctx
// settles the wait so the caller's failure cleanup can run. The lock lives in
// ProjectVMLockDir beside the project-VM lock, under the never-deleted locks
// tree, and the flock auto-releases on process exit. It is not reentrant: a
// second blocking acquire of the same path in this process fails fast.
func AcquireImageBuildLock(ctx context.Context, k Key) (func(), error) {
	dir := ProjectVMLockDir(k)
	// gomutants:disable-next-line BRANCH_IF reason="lockImageBuild repeats the absolute-path check and the error path unregisters the held path, so skipping this early return yields the same error and registry state"
	if err := requireAbsoluteStatePath(dir); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, ImageBuildLockName)
	if err := holdLockPath(path); err != nil {
		return nil, err
	}
	release, _, err := hostlock.PollAcquire(ctx, imageBuildLockPoll, func() (func(), bool, error) {
		return lockImageBuild(k, false)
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

// lockImageBuild takes the runner-image build lock, non-blocking when blocking
// is false; ok=false with a nil release means another holder has the lock.
func lockImageBuild(k Key, blocking bool) (func(), bool, error) {
	return lockProjectVMDir(k, blocking, sandboxDirLockSpec{
		name:       ImageBuildLockName,
		openLabel:  "image build lock",
		flockLabel: "image build lock",
		mkdir:      mkdirImageBuildLock,
		open:       openImageBuildLock,
		flock:      flockImageBuildLock,
	})
}
