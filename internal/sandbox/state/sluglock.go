package state

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/inoio/agents-sandbox/internal/hostlock"
)

var (
	mkdirSlugLock = os.MkdirAll
	openSlugLock  = os.OpenFile
)

// flockSlugLock takes the exclusive advisory lock on the slug lock file.
var flockSlugLock = hostlock.Exclusive

// flockSlugLockWaiting takes the lock without blocking first, and calls onWait
// before it blocks when another process holds it.
func flockSlugLockWaiting(f *os.File, onWait func()) error {
	if onWait == nil {
		return flockSlugLock(f)
	}
	err := hostlock.ExclusiveNonBlocking(f)
	if !hostlock.IsContention(err) {
		// gomutants:disable-next-line RETURN_ERROR_NIL reason="flock of a lock file the open just returned fails only by contention"
		return err
	}
	onWait()
	return flockSlugLock(f)
}

// slugLockPath returns the per-slug advisory lock file path for name, under the
// never-deleted locksDir so the lock outlives the removable key directory and is
// shared by every checkout and agent of the repo slug.
func slugLockPath(slug, name string) string {
	return filepath.Join(locksDir(), slug, name)
}

// AcquireSlugLock takes the blocking per-slug advisory lock named name and
// returns the function that releases it. It serializes cooperating launchers'
// mutations of one slug's shared per-slug state — the learn applier's secret and
// managed-config writes — across processes, including different checkouts and
// agents of the same remote. The lock file lives under locksDir, beside the
// other per-slug state locks, so the lock's home is not the config scope it
// protects. The flock auto-releases on process exit, so a crashed holder never
// pins it. It is not reentrant: a call path must never take the same (slug,
// name) twice, since flock locks a file description per open.
//
// It calls onWait, when set, once before it blocks on a lock another process
// holds, so a caller can say why it waits.
func AcquireSlugLock(slug, name string, onWait func()) (func(), error) {
	if slug == "" || name == "" {
		return nil, fmt.Errorf("a slug lock needs a slug and a name")
	}
	path := slugLockPath(slug, name)
	if err := requireAbsoluteStatePath(path); err != nil {
		return nil, err
	}
	if err := mkdirSlugLock(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create lock dir: %w", err)
	}
	if err := holdLockPath(path); err != nil {
		return nil, err
	}
	f, err := openSlugLock(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		releaseLockPath(path)
		return nil, fmt.Errorf("open slug lock: %w", err)
	}
	if err := flockSlugLockWaiting(f, onWait); err != nil {
		_ = f.Close()
		releaseLockPath(path)
		return nil, fmt.Errorf("flock slug lock: %w", err)
	}
	return func() {
		_ = f.Close()
		releaseLockPath(path)
	}, nil
}
