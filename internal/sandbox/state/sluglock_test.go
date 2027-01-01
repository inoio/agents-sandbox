package state

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/hostlock"
)

// TestAcquireSlugLockSerializesOneSlug pins the per-slug lock: a second acquire
// of the same (slug, name) in this process is refused as already held, a
// different slug or name is independent, and the release makes the lock
// available again.
func TestAcquireSlugLockSerializesOneSlug(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	release, err := AcquireSlugLock("proj", "learn-apply.lock", nil)
	if err != nil {
		t.Fatalf("AcquireSlugLock: %v", err)
	}

	if _, err := AcquireSlugLock("proj", "learn-apply.lock", nil); err == nil {
		t.Fatal("second acquire of the same lock: err = nil, want already held")
	} else if !strings.Contains(err.Error(), "already held") {
		t.Fatalf("second acquire err = %v; want it to report the lock is already held", err)
	}

	otherSlug, err := AcquireSlugLock("other", "learn-apply.lock", nil)
	if err != nil {
		t.Fatalf("a different slug should lock independently: %v", err)
	}
	otherSlug()
	otherName, err := AcquireSlugLock("proj", "another.lock", nil)
	if err != nil {
		t.Fatalf("a different name should lock independently: %v", err)
	}
	otherName()

	release()
	again, err := AcquireSlugLock("proj", "learn-apply.lock", nil)
	if err != nil {
		t.Fatalf("reacquire after release: %v", err)
	}
	again()
}

// TestAcquireSlugLockNeedsASlugAndName pins that an empty slug or name is
// refused: a lock with no identity would serialize unrelated slugs.
func TestAcquireSlugLockNeedsASlugAndName(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if _, err := AcquireSlugLock("", "learn-apply.lock", nil); err == nil {
		t.Error("empty slug: err = nil, want an error")
	}
	if _, err := AcquireSlugLock("proj", "", nil); err == nil {
		t.Error("empty name: err = nil, want an error")
	}
}

// TestAcquireSlugLockContextNeedsASlugAndName pins that the context acquire
// refuses empty lock identities instead of opening an ambiguous lock file.
func TestAcquireSlugLockContextNeedsASlugAndName(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	for _, tc := range []struct {
		name string
		slug string
		lock string
	}{
		{name: "empty slug", slug: "", lock: "learn-apply.lock"},
		{name: "empty lock name", slug: "proj", lock: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			release, err := AcquireSlugLockContext(context.Background(), tc.slug, tc.lock, nil)
			if release != nil {
				release()
				t.Fatal("AcquireSlugLockContext returned a release for an invalid identity")
			}
			if err == nil {
				t.Fatal("AcquireSlugLockContext error = nil, want a rejected identity")
			}
			if !strings.Contains(err.Error(), "needs a slug and a name") {
				t.Fatalf("err = %v; want it to name the missing slug or lock name", err)
			}
		})
	}
}

// TestAcquireSlugLockContextRejectsARelativeStateRoot pins that the context
// acquire fails before touching the filesystem when the state root is not
// absolute.
func TestAcquireSlugLockContextRejectsARelativeStateRoot(t *testing.T) {
	withRelativeStateRoot(t)
	release, err := AcquireSlugLockContext(context.Background(), "proj", "learn-apply.lock", nil)
	if release != nil {
		release()
		t.Fatal("AcquireSlugLockContext returned a release for a relative state root")
	}
	if err == nil {
		t.Fatal("AcquireSlugLockContext error = nil, want a relative-root rejection")
	}
	if !strings.Contains(err.Error(), "is not absolute") {
		t.Fatalf("err = %v; want the absolute-path rejection, not a later flock failure", err)
	}
	if _, statErr := os.Stat("state"); !os.IsNotExist(statErr) {
		t.Fatalf("relative state tree was created despite the rejection (stat err = %v)", statErr)
	}
}

// TestAcquireSlugLockCreatesANarrowLockFile pins the lock file's mode and its
// directory's: a group- or world-accessible lock would let another user's process
// observe or interfere with a slug's lock.
func TestAcquireSlugLockCreatesANarrowLockFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	release, err := AcquireSlugLock("proj", "learn-apply.lock", nil)
	if err != nil {
		t.Fatalf("AcquireSlugLock: %v", err)
	}
	t.Cleanup(release)

	path := slugLockPath("proj", "learn-apply.lock")
	fileInfo, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if got := fileInfo.Mode().Perm(); got != 0o600 {
		t.Errorf("lock file mode = %#o; want 0o600", got)
	}
	dirInfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatalf("stat %s: %v", filepath.Dir(path), err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Errorf("lock dir mode = %#o; want 0o700", got)
	}
}

// errSlugLockBoom is the sentinel the failure-path tests inject, so each can
// assert the wrapped cause survives: an ERRORF_WRAP that drops %w would lose it.
var errSlugLockBoom = errors.New("slug lock boom")

// TestAcquireSlugLockReportsAMkdirFailure pins that a lock-directory failure is
// returned, wrapping its cause, rather than swallowed.
func TestAcquireSlugLockReportsAMkdirFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	restore := mkdirSlugLock
	mkdirSlugLock = func(string, os.FileMode) error { return errSlugLockBoom }
	t.Cleanup(func() { mkdirSlugLock = restore })

	_, err := AcquireSlugLock("proj", "learn-apply.lock", nil)
	if !errors.Is(err, errSlugLockBoom) {
		t.Fatalf("err = %v; want the mkdir failure wrapped", err)
	}
}

// TestAcquireSlugLockReleasesItsClaimAfterAFailedOpen pins that a failed open
// leaves no registry claim behind: a later acquire of the same lock succeeds
// rather than deadlocking on a lock this process never holds.
func TestAcquireSlugLockReleasesItsClaimAfterAFailedOpen(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	restore := openSlugLock
	openSlugLock = func(string, int, os.FileMode) (*os.File, error) { return nil, errSlugLockBoom }

	_, err := AcquireSlugLock("proj", "learn-apply.lock", nil)
	if !errors.Is(err, errSlugLockBoom) {
		t.Fatalf("err = %v; want the open failure wrapped", err)
	}

	openSlugLock = restore
	release, err := AcquireSlugLock("proj", "learn-apply.lock", nil)
	if err != nil {
		t.Fatalf("reacquire after a failed open: %v; want the failed attempt to release its claim", err)
	}
	release()
}

// TestAcquireSlugLockReleasesItsClaimAfterAFailedFlock pins the same for a failed
// flock.
func TestAcquireSlugLockReleasesItsClaimAfterAFailedFlock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	restore := flockSlugLock
	flockSlugLock = func(*os.File) error { return errSlugLockBoom }

	_, err := AcquireSlugLock("proj", "learn-apply.lock", nil)
	if !errors.Is(err, errSlugLockBoom) {
		t.Fatalf("err = %v; want the flock failure wrapped", err)
	}

	flockSlugLock = restore
	release, err := AcquireSlugLock("proj", "learn-apply.lock", nil)
	if err != nil {
		t.Fatalf("reacquire after a failed flock: %v; want the failed attempt to release its claim", err)
	}
	release()
}

// TestAcquireSlugLockSaysWhenItWaits pins that the waiting variant
// calls onWait once before it blocks on a lock another process holds, and not
// at all for a free lock.
func TestAcquireSlugLockSaysWhenItWaits(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	path := slugLockPath("proj", "learn-apply.lock")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	other, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := hostlock.Exclusive(other); err != nil {
		t.Fatal(err)
	}
	waits := 0

	release, err := AcquireSlugLock("proj", "learn-apply.lock", func() {
		waits++
		// The other process finishes while this one waits.
		_ = other.Close()
	})
	if err != nil {
		t.Fatalf("AcquireSlugLock: %v", err)
	}
	release()
	if waits != 1 {
		t.Fatalf("onWait calls on a held lock = %d, want 1", waits)
	}

	release, err = AcquireSlugLock("proj", "learn-apply.lock", func() { waits++ })
	if err != nil {
		t.Fatalf("AcquireSlugLock on a free lock: %v", err)
	}
	release()
	if waits != 1 {
		t.Fatalf("onWait was called for a free lock")
	}
}

// TestAcquireSlugLockReportsAFailedWait pins that a wait that ends in a
// flock failure fails the acquire instead of reporting a lock it does not hold.
func TestAcquireSlugLockReportsAFailedWait(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	path := slugLockPath("proj", "learn-apply.lock")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	other, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	if err := hostlock.Exclusive(other); err != nil {
		t.Fatal(err)
	}
	restore := flockSlugLock
	flockSlugLock = func(*os.File) error { return errSlugLockBoom }
	t.Cleanup(func() { flockSlugLock = restore })

	_, err = AcquireSlugLock("proj", "learn-apply.lock", func() {})

	if !errors.Is(err, errSlugLockBoom) {
		t.Fatalf("err = %v; want the failed wait reported", err)
	}
}

// holdSlugLockFile holds a slug lock file directly, standing in for another
// process whose lock this process's registry knows nothing about.
func holdSlugLockFile(t *testing.T, slug, name string) *os.File {
	t.Helper()
	path := slugLockPath(slug, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	other, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := hostlock.Exclusive(other); err != nil {
		_ = other.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	return other
}

// TestAcquireSlugLockContextCancelsWhileAnotherHolderHoldsTheLock pins that a
// held lock wait ends when its context is canceled, announces the wait once,
// and releases its registry claim so a later acquire succeeds.
func TestAcquireSlugLockContextCancelsWhileAnotherHolderHoldsTheLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	other := holdSlugLockFile(t, "proj", "learn-apply.lock")
	ctx, cancel := context.WithCancel(context.Background())
	waits := 0

	release, err := AcquireSlugLockContext(ctx, "proj", "learn-apply.lock", func() {
		waits++
		cancel()
	})
	if release != nil {
		release()
		t.Fatal("AcquireSlugLockContext returned a release on cancellation")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v; want context.Canceled", err)
	}
	if !strings.Contains(err.Error(), "flock slug lock") {
		t.Fatalf("err = %v; want the flock step named", err)
	}
	if waits != 1 {
		t.Fatalf("onWait calls on a held lock = %d, want 1", waits)
	}

	_ = other.Close()
	release, err = AcquireSlugLockContext(context.Background(), "proj", "learn-apply.lock", nil)
	if err != nil {
		t.Fatalf("reacquire after cancellation: %v; want the canceled wait to release its claim", err)
	}
	release()
}

// TestAcquireSlugLockContextTimesOutWhileAnotherHolderHoldsTheLock pins that a
// held lock wait ends at its context deadline without inventing a release.
func TestAcquireSlugLockContextTimesOutWhileAnotherHolderHoldsTheLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	_ = holdSlugLockFile(t, "proj", "learn-apply.lock")
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	release, err := AcquireSlugLockContext(ctx, "proj", "learn-apply.lock", nil)
	if release != nil {
		release()
		t.Fatal("AcquireSlugLockContext returned a release on timeout")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v; want context.DeadlineExceeded", err)
	}
}

// TestAcquireSlugLockContextDoesNotAnnounceAFreeLock pins that onWait is not
// called when the lock is uncontended.
func TestAcquireSlugLockContextDoesNotAnnounceAFreeLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	waits := 0

	release, err := AcquireSlugLockContext(context.Background(), "proj", "learn-apply.lock", func() {
		waits++
	})
	if err != nil {
		t.Fatalf("AcquireSlugLockContext on a free lock: %v", err)
	}
	if release == nil {
		t.Fatal("AcquireSlugLockContext returned a nil release for an acquired lock")
	}
	release()
	if waits != 0 {
		t.Fatalf("onWait was called %d times for a free lock", waits)
	}
}

// TestAcquireSlugLockContextAnnouncesTheWaitOnceAcrossPolls pins that onWait
// fires only on the first contention, not again on every retry while another
// holder still has the lock.
func TestAcquireSlugLockContextAnnouncesTheWaitOnceAcrossPolls(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	restorePoll := slugLockPoll
	slugLockPoll = time.Millisecond
	t.Cleanup(func() { slugLockPoll = restorePoll })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	attempts := 0
	restoreFlock := flockSlugLockNonBlocking
	flockSlugLockNonBlocking = func(*os.File) error {
		attempts++
		if attempts == 3 {
			cancel()
		}
		return syscall.EWOULDBLOCK
	}
	t.Cleanup(func() { flockSlugLockNonBlocking = restoreFlock })

	waits := 0
	release, err := AcquireSlugLockContext(ctx, "proj", "learn-apply.lock", func() {
		waits++
	})
	if release != nil {
		release()
		t.Fatal("AcquireSlugLockContext returned a release on cancellation")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v; want context.Canceled", err)
	}
	if attempts < 3 {
		t.Fatalf("flock attempts = %d, want at least 3 to exercise repeated polling", attempts)
	}
	if waits != 1 {
		t.Fatalf("onWait calls across %d contended polls = %d, want 1", attempts, waits)
	}
}

// TestAcquireSlugLockContextRefusesAReentrantAcquire pins that the context wait
// keeps the process-local fail-fast check instead of waiting on itself.
func TestAcquireSlugLockContextRefusesAReentrantAcquire(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	release, err := AcquireSlugLockContext(context.Background(), "proj", "learn-apply.lock", nil)
	if err != nil {
		t.Fatalf("AcquireSlugLockContext: %v", err)
	}
	defer release()

	_, err = AcquireSlugLockContext(context.Background(), "proj", "learn-apply.lock", nil)
	if err == nil {
		t.Fatal("reentrant AcquireSlugLockContext: err = nil, want already held")
	}
	if !strings.Contains(err.Error(), "already held") {
		t.Fatalf("reentrant acquire err = %v; want it to report the lock is already held", err)
	}
}

// TestAcquireSlugLockContextReportsAFailedWait pins that a non-contention
// flock failure fails the acquire and releases its claim.
func TestAcquireSlugLockContextReportsAFailedWait(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	restore := flockSlugLockNonBlocking
	flockSlugLockNonBlocking = func(*os.File) error { return errSlugLockBoom }

	_, err := AcquireSlugLockContext(context.Background(), "proj", "learn-apply.lock", nil)
	if !errors.Is(err, errSlugLockBoom) {
		t.Fatalf("err = %v; want the flock failure wrapped", err)
	}

	flockSlugLockNonBlocking = restore
	release, err := AcquireSlugLockContext(context.Background(), "proj", "learn-apply.lock", nil)
	if err != nil {
		t.Fatalf("reacquire after a failed flock: %v; want the failed attempt to release its claim", err)
	}
	release()
}

// TestAcquireGlobalLockContextSerializesOneName pins the host-global lock: a
// second acquire of the same name in this process is refused as already held,
// a different name is independent, the file lives directly under locksDir, and
// the release makes the lock available again.
func TestAcquireGlobalLockContextSerializesOneName(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	release, err := AcquireGlobalLockContext(context.Background(), "shared.lock", nil)
	if err != nil {
		t.Fatalf("AcquireGlobalLockContext: %v", err)
	}
	if _, err := os.Stat(filepath.Join(locksDir(), "shared.lock")); err != nil {
		t.Fatalf("global lock path: %v", err)
	}

	if _, err := AcquireGlobalLockContext(context.Background(), "shared.lock", nil); err == nil {
		t.Fatal("second acquire of the same global lock: err = nil, want already held")
	} else if !strings.Contains(err.Error(), "already held") {
		t.Fatalf("second acquire err = %v; want already held", err)
	}

	other, err := AcquireGlobalLockContext(context.Background(), "other.lock", nil)
	if err != nil {
		t.Fatalf("a different global lock name should be independent: %v", err)
	}
	other()

	release()
	again, err := AcquireGlobalLockContext(context.Background(), "shared.lock", nil)
	if err != nil {
		t.Fatalf("reacquire after release: %v", err)
	}
	again()
}

// TestAcquireGlobalLockContextNeedsAName pins that an empty lock name is
// refused instead of opening an ambiguous lock file.
func TestAcquireGlobalLockContextNeedsAName(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	release, err := AcquireGlobalLockContext(context.Background(), "", nil)
	if release != nil {
		release()
		t.Fatal("AcquireGlobalLockContext returned a release for an empty name")
	}
	if err == nil || !strings.Contains(err.Error(), "needs a name") {
		t.Fatalf("AcquireGlobalLockContext error = %v, want a rejected identity", err)
	}
}

// TestAcquireGlobalLockContextRejectsARelativeStateRoot pins that the global
// acquire fails before touching the filesystem when the state root is not
// absolute.
func TestAcquireGlobalLockContextRejectsARelativeStateRoot(t *testing.T) {
	withRelativeStateRoot(t)
	release, err := AcquireGlobalLockContext(context.Background(), "shared.lock", nil)
	if release != nil {
		release()
		t.Fatal("AcquireGlobalLockContext returned a release for a relative state root")
	}
	if err == nil || !strings.Contains(err.Error(), "is not absolute") {
		t.Fatalf("AcquireGlobalLockContext error = %v, want the absolute-path rejection", err)
	}
	if _, statErr := os.Stat("state"); !os.IsNotExist(statErr) {
		t.Fatalf("relative state tree was created despite the rejection (stat err = %v)", statErr)
	}
}
