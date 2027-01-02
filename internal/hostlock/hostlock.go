// Package hostlock provides exclusive advisory flocks on host files. It is a
// dependency-free leaf so every sandbox package can share one lock primitive.
// A flock auto-releases on process exit, so a crashed holder never pins it.
package hostlock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// flock is indirect because a real, open lock file cannot make it fail, so only
// a substitute reaches the failure path.
var flock = syscall.Flock

// waitAttemptHook is a test seam invoked after a context-aware acquire finds
// the lock contended, before the poll waits. Production leaves it nil.
var waitAttemptHook func()

// AcquireExclusive creates dir (0700) if needed, opens dir/name (0600) and
// blocks until it holds an exclusive flock on it. The returned function
// releases the lock.
func AcquireExclusive(dir, name string) (func(), error) {
	return acquire(dir, name, Exclusive)
}

// AcquireExclusiveContext creates dir (0700) if needed, opens dir/name (0600)
// and waits for an exclusive flock on it until ctx ends. The returned function
// releases the lock; cancellation or a deadline ends the wait with ctx.Err()
// wrapped.
func AcquireExclusiveContext(ctx context.Context, dir, name string) (func(), error) {
	f, path, err := openLockFile(dir, name)
	if err != nil {
		return nil, err
	}
	release := func() { _ = f.Close() }
	acquiredRelease, _, err := PollAcquire(ctx, defaultPollInterval, func() (func(), bool, error) {
		lockErr := ExclusiveNonBlocking(f)
		if lockErr == nil {
			return release, true, nil
		}
		if IsContention(lockErr) {
			if waitAttemptHook != nil {
				waitAttemptHook()
			}
			return nil, false, nil
		}
		// gomutants:disable-next-line RETURN_TRUE reason="PollAcquire returns on err before reading acquired, so the acquired flag on the error return cannot change behaviour"
		return nil, false, lockErr
	})
	if err != nil {
		release()
		return nil, fmt.Errorf("flock %s: %w", path, err)
	}
	return acquiredRelease, nil
}

// AcquireShared is AcquireExclusive with a shared flock: any number of shared
// holders coexist, while an exclusive holder excludes them and they exclude it.
func AcquireShared(dir, name string) (func(), error) {
	return acquire(dir, name, Shared)
}

// AcquireWith is AcquireExclusive with the flock taken by lock, for a caller
// that must not wait without bound (a non-blocking attempt, or a wait it can
// cancel). An error lock returns is wrapped and the file closed.
func AcquireWith(dir, name string, lock func(*os.File) error) (func(), error) {
	return acquire(dir, name, lock)
}

// TryAcquireExclusive attempts an exclusive flock on dir/name without waiting.
// Contention returns acquired=false with a nil error; any other failure returns
// a wrapped error. On success the returned function releases the lock.
func TryAcquireExclusive(dir, name string) (func(), bool, error) {
	release, err := AcquireWith(dir, name, ExclusiveNonBlocking)
	if err != nil {
		if IsContention(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return release, true, nil
}

func acquire(dir, name string, lock func(*os.File) error) (func(), error) {
	f, path, err := openLockFile(dir, name)
	if err != nil {
		return nil, err
	}
	if err := lock(f); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("flock %s: %w", path, err)
	}
	return func() { _ = f.Close() }, nil
}

func openLockFile(dir, name string) (*os.File, string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", fmt.Errorf("create lock dir: %w", err)
	}
	path := filepath.Join(dir, name)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, "", fmt.Errorf("open lock %s: %w", path, err)
	}
	return f, path, nil
}

// Exclusive blocks until it holds an exclusive flock on f.
func Exclusive(f *os.File) error {
	return flock(int(f.Fd()), syscall.LOCK_EX)
}

// Shared blocks until it holds a shared flock on f.
func Shared(f *os.File) error {
	return flock(int(f.Fd()), syscall.LOCK_SH)
}

// ExclusiveNonBlocking takes an exclusive flock on f, failing with an error
// satisfying IsContention when another open file description holds it.
func ExclusiveNonBlocking(f *os.File) error {
	return flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

// SharedNonBlocking takes a shared flock on f, failing with an error
// satisfying IsContention when another open file description holds it
// exclusively.
func SharedNonBlocking(f *os.File) error {
	return flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
}

// IsContention reports whether a flock error means the lock is held elsewhere
// (as opposed to a real failure).
func IsContention(err error) bool {
	return errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN)
}
