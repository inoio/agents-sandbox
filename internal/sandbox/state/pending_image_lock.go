package state

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
// prove no job is active before retiring its marker.
const pendingImageJobLockName = "image-rebuild-job.lock"

// ErrPendingImagePruneInProgress reports that a pending-image prune holds the
// coordination lock exclusively, so a background-job lock attempt was refused
// instead of waiting for the prune to finish.
var ErrPendingImagePruneInProgress = errors.New("pending image prune in progress")

// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT,ARITHMETIC_BASE reason="the interval only paces polling retries; any positive value retries until the lock is free or ctx ends"
const pendingImageLockPoll = 50 * time.Millisecond

// flockPendingImageJobLock takes the non-blocking flock for a background-job
// lock file; tests replace it to exercise the failure path.
var flockPendingImageJobLock = hostlock.ExclusiveNonBlocking

// readPendingImageLockDir and statPendingImageLockFile are the filesystem
// operations the lock-file enumeration uses; tests replace them to exercise
// failure paths.
var (
	readPendingImageLockDir  = os.ReadDir
	statPendingImageLockFile = os.Stat
)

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

// PendingImageJobLockKeys returns the keys that have a background-job lock file,
// whether or not the lock is currently held. Prune uses this to include a lock
// acquired at disposition before the task writes its marker in the liveness
// snapshot. A missing locks directory yields no keys.
func PendingImageJobLockKeys() ([]Key, error) {
	root := locksDir()
	if err := requireAbsoluteStatePath(root); err != nil {
		return nil, err
	}
	slugEntries, err := readPendingImageLockDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read locks dir %s: %w", root, err)
	}
	var keys []Key
	for _, slugEntry := range slugEntries {
		if !slugEntry.IsDir() {
			continue
		}
		slugKeys, slugErr := pendingImageJobLockKeysForSlug(root, slugEntry.Name())
		if slugErr != nil {
			return nil, slugErr
		}
		keys = append(keys, slugKeys...)
	}
	slices.SortFunc(keys, func(a, b Key) int {
		if bySlug := cmp.Compare(a.Slug, b.Slug); bySlug != 0 {
			return bySlug
		}
		return cmp.Compare(a.Agent, b.Agent)
	})
	return keys, nil
}

// pendingImageJobLockKeysForSlug returns the keys under one slug directory
// whose background-job lock file exists.
func pendingImageJobLockKeysForSlug(root, slug string) ([]Key, error) {
	slugDir := filepath.Join(root, slug)
	agentEntries, err := readPendingImageLockDir(slugDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read lock dir %s: %w", slugDir, err)
	}
	var keys []Key
	for _, agentEntry := range agentEntries {
		if !agentEntry.IsDir() {
			continue
		}
		lockPath := filepath.Join(slugDir, agentEntry.Name(), pendingImageJobLockName)
		if _, statErr := statPendingImageLockFile(lockPath); statErr != nil {
			if os.IsNotExist(statErr) {
				continue
			}
			return nil, fmt.Errorf("stat background job lock %s: %w", lockPath, statErr)
		}
		keys = append(keys, Key{Slug: slug, Agent: agentEntry.Name()})
	}
	return keys, nil
}

// TryAcquirePendingImageJobLock attempts to take the key's background-job lock
// without waiting. It takes the shared pending-image coordination lock
// non-blockingly first; when a destructive prune holds that lock exclusively,
// it returns an error wrapping ErrPendingImagePruneInProgress instead of
// waiting. acquired=false with a nil error means another background job is live
// for the key. The lock file is never removed on release; closing the descriptor
// drops the flock.
func TryAcquirePendingImageJobLock(k Key) (func(), bool, error) {
	dir := locksDir()
	if err := requireAbsoluteStatePath(dir); err != nil {
		return nil, false, err
	}
	releaseCoordination, err := hostlock.AcquireWith(
		dir, pendingImagePruneLockName, hostlock.SharedNonBlocking,
	)
	if err != nil {
		if hostlock.IsContention(err) {
			return nil, false, fmt.Errorf("%w: %w", ErrPendingImagePruneInProgress, err)
		}
		return nil, false, fmt.Errorf("acquire pending image lock: %w", err)
	}
	defer releaseCoordination()
	return tryAcquirePendingImageJobLock(k)
}

// tryAcquirePendingImageJobLock opens and flocks the key's background-job lock
// file; its caller holds the shared pending-image coordination lock so a prune
// snapshot cannot miss a newly created lock file.
func tryAcquirePendingImageJobLock(k Key) (func(), bool, error) {
	path := filepath.Join(ProjectVMLockDir(k), pendingImageJobLockName)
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
