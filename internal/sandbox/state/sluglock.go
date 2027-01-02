package state

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/inoio/agents-sandbox/internal/hostlock"
)

var (
	mkdirSlugLock = os.MkdirAll
	openSlugLock  = os.OpenFile
)

// flockSlugLock takes the exclusive advisory lock on the slug lock file.
var flockSlugLock = hostlock.Exclusive

// flockSlugLockNonBlocking tries the slug lock once, returning a contention
// error while another process holds it.
var flockSlugLockNonBlocking = hostlock.ExclusiveNonBlocking

// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT,ARITHMETIC_BASE reason="the interval only paces retries; any positive value retries until the lock is free or ctx ends"
var slugLockPoll = 50 * time.Millisecond

// flockSlugLockWaiting takes the lock without blocking first, and calls onWait
// before it blocks when another process holds it.
func flockSlugLockWaiting(f *os.File, onWait func()) error {
	if onWait == nil {
		return flockSlugLock(f)
	}
	err := flockSlugLockNonBlocking(f)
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

// openLockFile validates the lock path, creates its directory, claims the path
// for this process, and opens the lock file.
func openLockFile(path, kind string) (*os.File, error) {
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
		return nil, fmt.Errorf("open %s lock: %w", kind, err)
	}
	return f, nil
}

// openSlugLockFile validates the lock identity, creates its directory, claims
// the path for this process, and opens the lock file.
func openSlugLockFile(slug, name string) (*os.File, string, error) {
	if slug == "" || name == "" {
		return nil, "", fmt.Errorf("a slug lock needs a slug and a name")
	}
	path := slugLockPath(slug, name)
	f, err := openLockFile(path, "slug")
	if err != nil {
		return nil, "", err
	}
	return f, path, nil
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
	f, path, err := openSlugLockFile(slug, name)
	if err != nil {
		return nil, err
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

// AcquireSlugLockContext takes the per-slug advisory lock named name, waiting
// for another holder only while ctx lasts, and returns the function that
// releases it. It has the same locking, path, reentrancy, and release contract
// as AcquireSlugLock; cancellation or a deadline ends the wait with ctx.Err().
// It calls onWait, when set, once before its first wait on a held lock, so a
// caller can say why it waits without repeating the notice on every poll.
func AcquireSlugLockContext(ctx context.Context, slug, name string, onWait func()) (func(), error) {
	f, path, err := openSlugLockFile(slug, name)
	if err != nil {
		return nil, err
	}
	return acquireOpenLockContext(ctx, f, path, "slug", onWait)
}

// AcquireGlobalLockContext takes a host-global advisory lock named name under
// the never-deleted locksDir, waiting for another holder only while ctx lasts.
// It has the same locking, reentrancy, release, and onWait contract as
// AcquireSlugLockContext, so it serializes writers across every project slug.
func AcquireGlobalLockContext(ctx context.Context, name string, onWait func()) (func(), error) {
	if name == "" {
		return nil, fmt.Errorf("a global lock needs a name")
	}
	path := filepath.Join(locksDir(), name)
	f, err := openLockFile(path, "global")
	if err != nil {
		return nil, err
	}
	return acquireOpenLockContext(ctx, f, path, "global", onWait)
}

// acquireOpenLockContext takes the context-aware non-blocking flock on an
// already-open and claimed lock file, releasing the file and claim on failure.
func acquireOpenLockContext(
	ctx context.Context,
	f *os.File,
	path, kind string,
	onWait func(),
) (func(), error) {
	release := func() {
		_ = f.Close()
		releaseLockPath(path)
	}
	notified := false
	acquiredRelease, _, err := hostlock.PollAcquire(ctx, slugLockPoll, func() (func(), bool, error) {
		flockErr := flockSlugLockNonBlocking(f)
		if flockErr == nil {
			return release, true, nil
		}
		if !hostlock.IsContention(flockErr) {
			// gomutants:disable-next-line RETURN_TRUE reason="hostlock.PollAcquire returns immediately on a non-nil try error without reading the acquired flag, so its value is unobservable"
			return nil, false, flockErr
		}
		if !notified {
			notified = true
			if onWait != nil {
				onWait()
			}
		}
		return nil, false, nil
	})
	if err != nil {
		release()
		return nil, fmt.Errorf("flock %s lock: %w", kind, err)
	}
	return acquiredRelease, nil
}
