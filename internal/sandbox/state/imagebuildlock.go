package state

import (
	"os"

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

// AcquireImageBuildLock takes the blocking per-(slug, agent) runner-image build
// lock and returns the function that releases it. It serializes runner-image
// builds and microsandbox image loads for one key across processes, so a
// foreground build waits for an in-progress background build and then rechecks
// instead of building twice. The lock lives in ProjectVMLockDir beside the
// project-VM lock, under the never-deleted locks tree, and the flock
// auto-releases on process exit. It is not reentrant within one call path: flock
// locks a file description per open.
func AcquireImageBuildLock(k Key) (func(), error) {
	release, _, err := lockImageBuild(k, true)
	return release, err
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
