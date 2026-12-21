package state

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/inoio/agents-sandbox/internal/hostlock"
)

// pendingImagePruneLockName is the global lock coordinating background marker
// publication/reservation with destructive image pruning. Marker mutations take
// it shared; a prune sweep takes it exclusively across its marker refresh and
// destructive image removals.
const pendingImagePruneLockName = "pending-image-prune.lock"

// pendingImageJobLockName is the per-key background-job lock under the key's
// lock directory. A background materialization holds it for its whole lifetime,
// so a second concurrent job for the key is rejected and recovery/prune can
// prove no job is active before retiring its marker or offered claim.
const pendingImageJobLockName = "image-rebuild-job.lock"

// ErrPendingImageJobRunning reports that a background image job already holds
// the key's background-job lock.
var ErrPendingImageJobRunning = errors.New("background image rebuild already running")

// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT,ARITHMETIC_BASE reason="the interval only paces polling retries; any positive value retries until the lock is free or ctx ends"
const pendingImageLockPoll = 50 * time.Millisecond

var (
	// pendingImageJobLockRetryWindow bounds how long background job acquisition
	// retries a contended job lock so a transient liveness probe does not look
	// like a live background job.
	// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT,ARITHMETIC_BASE reason="the retry window is a tuning bound; mutating its positive constant only changes how long contention is retried"
	pendingImageJobLockRetryWindow = 100 * time.Millisecond
	// pendingImageJobLockRetryInterval paces those retries.
	// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT,ARITHMETIC_BASE reason="the retry interval is a tuning bound; mutating its positive constant only changes retry pacing"
	pendingImageJobLockRetryInterval = 10 * time.Millisecond
)

// flockPendingImageJobLock takes the non-blocking flock for a background-job
// lock file; tests replace it to exercise the failure path.
var flockPendingImageJobLock = hostlock.ExclusiveNonBlocking

// AcquirePendingImagePruneLock takes the global pending-image coordination lock
// exclusively, waiting while ctx lasts. Holding it across a marker refresh and
// the destructive image sweeps excludes background reservations and marker
// updates, so a prune cannot act on a stale marker snapshot.
func AcquirePendingImagePruneLock(ctx context.Context) (func(), error) {
	dir := locksDir()
	if err := requireAbsoluteStatePath(dir); err != nil {
		return nil, err
	}
	release, _, err := hostlock.PollAcquire(ctx, pendingImageLockPoll, func() (func(), bool, error) {
		return hostlock.TryAcquireExclusive(dir, pendingImagePruneLockName)
	})
	if err != nil {
		return nil, fmt.Errorf("acquire pending image lock: %w", err)
	}
	return release, nil
}

// withPendingImageMutationLock runs a marker mutation under the shared
// pending-image coordination lock, excluding destructive prune sweeps while the
// marker is written or cleared.
func withPendingImageMutationLock(fn func() error) error {
	dir := locksDir()
	if err := requireAbsoluteStatePath(dir); err != nil {
		return err
	}
	release, err := hostlock.AcquireWith(dir, pendingImagePruneLockName, hostlock.Shared)
	if err != nil {
		return fmt.Errorf("acquire pending image lock: %w", err)
	}
	defer release()
	return fn()
}

// TryAcquirePendingImageJobLock attempts to take the key's background-job lock
// without waiting. acquired=false with a nil error means another background job
// is live for the key. The lock file is never removed on release; closing the
// descriptor drops the flock.
func TryAcquirePendingImageJobLock(k Key) (func(), bool, error) {
	path := filepath.Join(ProjectVMLockDir(k), pendingImageJobLockName)
	if err := requireAbsoluteStatePath(path); err != nil {
		return nil, false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, false, fmt.Errorf("create background job lock dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, fmt.Errorf("open background job lock %s: %w", path, err)
	}
	if err := flockPendingImageJobLock(f); err != nil {
		_ = f.Close()
		if hostlock.IsContention(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("flock background job lock %s: %w", path, err)
	}
	return func() { _ = f.Close() }, true, nil
}

// probePendingImageJobLock reports whether another holder has key's
// background-job lock without creating the lock directory or file. A missing
// lock file means no job holds it. The probe opens read-only so a read-only
// preview or prune dry-run never writes to the state root.
func probePendingImageJobLock(k Key) (bool, error) {
	path := filepath.Join(ProjectVMLockDir(k), pendingImageJobLockName)
	if err := requireAbsoluteStatePath(path); err != nil {
		return false, err
	}
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="O_RDONLY opens without creating the file, so the permission mode argument is ignored"
	f, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("open background job lock %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	if err := flockPendingImageJobLock(f); err != nil {
		if hostlock.IsContention(err) {
			return true, nil
		}
		return false, fmt.Errorf("flock background job lock %s: %w", path, err)
	}
	return false, nil
}

// AcquirePendingImageJobLock attempts to take the key's background-job lock,
// retrying briefly while it is contended so a transient probe by prune or
// recovery does not make a legitimate background job look like a duplicate.
// acquired=false with a nil error means the lock stayed held for the whole retry
// window. A non-contention lock error or context cancellation ends the retry
// immediately.
func AcquirePendingImageJobLock(ctx context.Context, k Key) (func(), bool, error) {
	pollCtx, cancel := context.WithTimeout(ctx, pendingImageJobLockRetryWindow)
	defer cancel()
	release, _, err := hostlock.PollAcquire(
		pollCtx,
		pendingImageJobLockRetryInterval,
		func() (func(), bool, error) {
			return TryAcquirePendingImageJobLock(k)
		},
	)
	if err != nil {
		if ctxErr := ctx.Err(); errors.Is(err, ctxErr) {
			return nil, false, ctxErr
		}
		if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return release, true, nil
}

// LivePendingImageJobKeys probes each key's background-job lock without waiting
// and returns the keys whose lock is held by a live job. A free lock is released
// immediately. A lock-check error fails the whole probe so callers can fail
// closed instead of treating a live job as dead.
func LivePendingImageJobKeys(keys []Key) (map[Key]struct{}, error) {
	live := map[Key]struct{}{}
	for _, k := range keys {
		held, err := probePendingImageJobLock(k)
		if err != nil {
			return nil, fmt.Errorf("check background image job lock for %s/%s: %w", k.Slug, k.Agent, err)
		}
		if held {
			live[k] = struct{}{}
		}
	}
	return live, nil
}
