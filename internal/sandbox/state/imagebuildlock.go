package state

import (
	"fmt"
	"os"
	"path/filepath"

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

// TryImageBuildLock takes the runner-image build lock exclusively without
// waiting. ok=false with a nil release means another holder has the lock.
//
//nolint:nonamedreturns // the documented (release, ok, err) signature is the contract
func TryImageBuildLock(k Key) (release func(), ok bool, err error) {
	return lockImageBuild(k, false)
}

//nolint:nonamedreturns // the documented (release, ok, err) signature is the contract
func lockImageBuild(k Key, blocking bool) (release func(), ok bool, err error) {
	dir := ProjectVMLockDir(k)
	if dirErr := requireAbsoluteStatePath(dir); dirErr != nil {
		return nil, false, dirErr
	}
	if mkdirErr := mkdirImageBuildLock(dir, 0o700); mkdirErr != nil {
		return nil, false, fmt.Errorf("create lock dir: %w", mkdirErr)
	}
	path := filepath.Join(dir, ImageBuildLockName)
	f, err := openImageBuildLock(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, fmt.Errorf("open image build lock: %w", err)
	}
	if err := flockImageBuildLock(f, blocking); err != nil {
		_ = f.Close()
		if !blocking && hostlock.IsContention(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("flock image build lock: %w", err)
	}
	release = func() {
		_ = f.Close()
	}
	return release, true, nil
}
