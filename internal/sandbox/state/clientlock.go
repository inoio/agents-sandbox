package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/inoio/agents-sandbox/internal/hostlock"
)

// clientLeaseGraceWindow is how long an unlocked client lease is still treated
// as live. AcquireClientLease creates the lock file and only then takes its
// flock, so a CountActiveClients landing in that window sees a file with no
// holder; treating it as garbage would leave the acquirer holding a flock on an
// anonymous inode that no later count can see, making the lease permanently
// invisible. The window
// only needs to exceed the create-to-flock gap (microseconds); a second is
// conservatively generous while still reaping a crashed client's abandoned
// lease promptly.
const clientLeaseGraceWindow = time.Second

// clientLeaseOpened is a test seam invoked right after a lease file is opened
// and before it is locked and verified. It lets a test force the open/lock race
// deterministically; production leaves it nil.
var clientLeaseOpened func(f *os.File, path string)

// clientLeaseDirReady is a test seam invoked after the clients dir is ensured
// and before the lease file is opened, on every attempt. It lets a test simulate
// a sweep reclaiming the empty dir in that window; production leaves it nil.
var clientLeaseDirReady func(dir string)

// clientLeaseBeforeLock is a test seam invoked immediately before the shared
// project-VM lock acquire, so a test can wait until acquisition is in flight
// before probing contention. Production leaves it nil.
var clientLeaseBeforeLock func()

// mkdirClientLeaseDir, openClientLeaseFile and probeClientLeaseLock are seams
// so a test can pin the lease dir and file modes without depending on the
// process umask or inject a failed flock probe.
var (
	mkdirClientLeaseDir  = os.MkdirAll
	openClientLeaseFile  = os.OpenFile
	probeClientLeaseLock = hostlock.ExclusiveNonBlocking
)

// AcquireClientLease creates a unique lock file for the current client under the
// project/agent key's client state dir and holds an exclusive flock on it. It
// returns a release function. The flock is auto-released if the process exits or
// crashes, so a dead client never pins the VM. CountActiveClients derives the
// live client count from held locks, avoiding stale persisted counters.
//
// Acquisition holds the project-VM lock shared until the lease is visible, so an
// exclusive holder that counts clients and then restarts or destroys the VM
// cannot race a new client attaching between its count and its mutation
// (specs/vm/reconfig-decision.md). Releasing the lease needs no lock: removal is
// safe against a concurrent count, which treats a vanished lease as released.
//
// CountActiveClients removes an unlocked lease, so the file can be unlinked
// between this caller's create and its lock (a client stalled longer than
// clientLeaseGraceWindow between the two). A caller that locked a file removed
// underneath it detects that via sameFile and retries on a fresh name, so a lease
// is never left locked on an anonymous inode no later count can see.
func AcquireClientLease(k Key) (func(), error) {
	if clientLeaseBeforeLock != nil {
		clientLeaseBeforeLock()
	}
	releaseProjectVM, err := AcquireProjectVMLockShared(k)
	if err != nil {
		return nil, fmt.Errorf("coordinate client lease with project VM lock: %w", err)
	}
	defer releaseProjectVM()

	dir := filepath.Join(KeyDir(k), "clients")
	if err := requireAbsoluteStatePath(dir); err != nil {
		return nil, err
	}
	if err := mkdirClientLeaseDir(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create client lock dir: %w", err)
	}
	return createClientLeaseFile(k, dir)
}

// createClientLeaseFile creates and locks a unique lease file in dir, retrying
// when a concurrent count unlinked the path before the lock was taken.
func createClientLeaseFile(k Key, dir string) (func(), error) {
	for range 5 {
		path := filepath.Join(dir, fmt.Sprintf("%d-%d.lock", os.Getpid(), time.Now().UnixNano()))
		if clientLeaseDirReady != nil {
			clientLeaseDirReady(dir)
		}
		f, err := openClientLeaseFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			// RemoveSlugDirIfEmpty can reclaim this empty clients dir between our
			// MkdirAll and the open, so an ENOENT is retried after recreating it
			// rather than failing the session's lease (which would leave it out of
			// the active-client count).
			if os.IsNotExist(err) {
				if mkErr := mkdirClientLeaseDir(dir, 0o700); mkErr != nil {
					return nil, fmt.Errorf("create client lock dir: %w", mkErr)
				}
				continue
			}
			return nil, fmt.Errorf("open client lock %s: %w", path, err)
		}
		if clientLeaseOpened != nil {
			clientLeaseOpened(f, path)
		}
		if err := hostlock.Exclusive(f); err != nil {
			_ = f.Close()
			_ = os.Remove(path)
			return nil, fmt.Errorf("flock client lock %s: %w", path, err)
		}
		if !sameFile(f, path) {
			// CountActiveClients unlinked the file between our create and our lock;
			// we hold the flock on an inode with no directory entry, so retry.
			_ = f.Close()
			continue
		}
		return func() {
			// Remove while holding the flock, then release it.
			_ = os.Remove(path)
			_ = f.Close()
		}, nil
	}
	return nil, fmt.Errorf("acquire client lock for %s/%s: unlinked on every attempt", k.Slug, k.Agent)
}

// CountActiveClients returns the number of live client leases for a key. A lease
// whose lock is held by a live client is counted. A lease whose lock is free is
// either fresh — the client is between creating the file and taking its flock,
// so it is counted and kept — or old, a crashed client's leftover, and is
// removed. The grace window bounding "fresh" is clientLeaseGraceWindow.
//
// The freshness check and the removal happen while the probe lock is held, so an
// acquirer cannot take its flock between the "unlocked" decision and the unlink;
// AcquireClientLease detects a removal that did happen via sameFile and retries.
// The walk is shared with SweepClientLeases, so both apply the exact
// leaseIsFresh rule.
func CountActiveClients(k Key) int {
	active, _, _ := sweepClientLeases(k)
	return active
}

// CountActiveClientsChecked is CountActiveClients for callers that must fail
// closed when the count is incomplete: a clients directory that cannot be read,
// a lease file that cannot be opened, or a lease probe that fails with a real
// error is returned as an error. A missing clients directory is an empty count,
// and a lease that vanishes before it can be opened is a concurrent release and
// is skipped. Callers guarding a destructive action must defer when the error is
// non-nil, even if active is zero.
func CountActiveClientsChecked(k Key) (int, error) {
	active, _, err := sweepClientLeases(k)
	return active, err
}

// sweepClientLeases walks a key's clients dir once, counting live leases and
// unlinking free, non-fresh ones (a crashed client's leftover). CountActiveClients,
// CountActiveClientsChecked, and SweepClientLeases share it so the leaseIsFresh
// rule cannot drift between them. The walk keeps going after an unusable entry so
// the lenient callers still count the readable leases, and joins every such
// failure into err so a checked caller can fail closed.
func sweepClientLeases(k Key) (int, int, error) {
	dir := filepath.Join(KeyDir(k), "clients")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, 0, nil
		}
		return 0, 0, fmt.Errorf("read client leases %s: %w", dir, err)
	}
	active := 0
	removed := 0
	var errs []error
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		// No O_CREATE: the file already exists, so the mode argument is ignored.
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			if !os.IsNotExist(err) {
				errs = append(errs, fmt.Errorf("open client lease %s: %w", path, err))
			}
			continue
		}
		if err := probeClientLeaseLock(f); err != nil {
			_ = f.Close()
			if !hostlock.IsContention(err) {
				errs = append(errs, fmt.Errorf("probe client lease %s: %w", path, err))
			}
			// Held by a live client (or unprobeable, counted conservatively).
			active++
			continue
		}
		// Unlocked: "fresh" decides between a lease mid-create (keep and count)
		// and a crashed client's leftover (remove).
		if leaseIsFresh(e) {
			_ = f.Close()
			active++
			continue
		}
		_ = os.Remove(path)
		_ = f.Close()
		removed++
	}
	return active, removed, errors.Join(errs...)
}

// leaseIsFresh reports whether an unlocked lease file is young enough to be a
// client mid-create rather than an abandoned lease. A stat failure is treated as
// fresh so an entry is never unlinked on uncertainty.
func leaseIsFresh(e os.DirEntry) bool {
	info, err := e.Info()
	if err != nil {
		return true
	}
	return time.Since(info.ModTime()) <= clientLeaseGraceWindow
}
