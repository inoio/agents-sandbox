package state

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/hostlock"
)

// bootSetupLockTestTimeout bounds every test acquire so a mutated lock that
// never resolves fails the test instead of hanging the package.
const bootSetupLockTestTimeout = 2 * time.Second

func acquireBootSetupLockForTest(
	t *testing.T, k Key, onWait func(),
) (func(), error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), bootSetupLockTestTimeout)
	defer cancel()
	return AcquireBootSetupLock(ctx, k, onWait)
}

// holdBootSetupFile holds the boot-setup lock through an independent open file
// description, as another process would, without taking the same-process lock
// registry entry AcquireBootSetupLock uses.
func holdBootSetupFile(t *testing.T, k Key) *os.File {
	t.Helper()
	dir := ProjectVMLockDir(k)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir lock dir: %v", err)
	}
	path := filepath.Join(dir, BootSetupLockName)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open lock file: %v", err)
	}
	if err := hostlock.Exclusive(f); err != nil {
		_ = f.Close()
		t.Fatalf("flock lock file: %v", err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

// trackContendedBootSetupLockAttempts wraps flockBootSetupLock to count the
// waiter's contended (failed) lock attempts, sending the count once it reaches
// wantContended, so a test observes the waiter as blocked through the seam
// instead of a fixed sleep. It returns the signal channel.
func trackContendedBootSetupLockAttempts(t *testing.T, wantContended int) <-chan int {
	t.Helper()
	previous := flockBootSetupLock
	var attemptsMu sync.Mutex
	attempts := 0
	tracked := make(chan int, 1)
	flockBootSetupLock = func(f *os.File, wait bool) error {
		err := previous(f, wait)
		attemptsMu.Lock()
		if err != nil {
			attempts++
			if attempts == wantContended {
				tracked <- attempts
			}
		}
		attemptsMu.Unlock()
		return err
	}
	t.Cleanup(func() { flockBootSetupLock = previous })
	return tracked
}

func TestBootSetupLockLivesBesideProjectVMLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testKey()

	want := filepath.Join(ProjectVMLockDir(k), "boot-setup.lock")
	if got := filepath.Join(ProjectVMLockDir(k), BootSetupLockName); got != want {
		t.Fatalf("boot-setup lock path = %q, want %q", got, want)
	}
	if BootSetupLockName == ProjectVMLockName {
		t.Fatal("the boot-setup lock must not share the ensure-vm lock file")
	}
	if strings.HasPrefix(want, KeyDir(k)) {
		t.Fatal("the boot-setup lock must not live in the removable key dir")
	}
}

func TestAcquireBootSetupLockSerializesSameKeyAndAllowsOtherKeys(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "proj", Agent: "opencode"}

	release, err := acquireBootSetupLockForTest(t, k, nil)
	if err != nil {
		t.Fatalf("AcquireBootSetupLock: %v", err)
	}
	defer release()

	if otherRelease, ok, err := lockBootSetup(k); err != nil || ok || otherRelease != nil {
		t.Fatalf("lockBootSetup while held = (ok %v, %v), want contention", ok, err)
	}
	if secondRelease, err := acquireBootSetupLockForTest(t, k, nil); err == nil ||
		!strings.Contains(err.Error(), "already held") {
		if secondRelease != nil {
			secondRelease()
		}
		t.Fatalf("same-process acquire while held = %v, want already-held error", err)
	}

	otherAgent := Key{Slug: "proj", Agent: "pi"}
	releaseOtherAgent, err := acquireBootSetupLockForTest(t, otherAgent, nil)
	if err != nil {
		t.Fatalf("AcquireBootSetupLock(other agent): %v", err)
	}
	releaseOtherAgent()

	otherSlug := Key{Slug: "other", Agent: "opencode"}
	releaseOtherSlug, err := acquireBootSetupLockForTest(t, otherSlug, nil)
	if err != nil {
		t.Fatalf("AcquireBootSetupLock(other slug): %v", err)
	}
	releaseOtherSlug()

	release()
	reacquired, err := acquireBootSetupLockForTest(t, k, nil)
	if err != nil {
		t.Fatalf("reacquire after release: %v", err)
	}
	reacquired()
}

func TestAcquireBootSetupLockOnAFreeLockDoesNotCallOnWait(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	called := false
	release, err := acquireBootSetupLockForTest(t, testKey(), func() { called = true })
	if err != nil {
		t.Fatalf("AcquireBootSetupLock: %v", err)
	}
	defer release()
	if called {
		t.Error("onWait was called for a free boot-setup lock")
	}
}

func TestAcquireBootSetupLockRejectsARelativeStateRoot(t *testing.T) {
	withRelativeStateRoot(t)

	if release, err := acquireBootSetupLockForTest(t, testKey(), nil); err == nil {
		release()
		t.Error("AcquireBootSetupLock with a relative state root = nil error, want a rejection")
	}
}

func TestAcquireBootSetupLockWaitsWithOneNoteUntilReleased(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testKey()
	holder := holdBootSetupFile(t, k)
	// Three contended flock attempts, the initial one plus two paced retries,
	// leave room for the wait pacing to recur the once-guard's protectees.
	contended := trackContendedBootSetupLockAttempts(t, 3)

	var notesMu sync.Mutex
	notes := 0
	noted := make(chan struct{})
	onWait := func() {
		notesMu.Lock()
		notes++
		notesMu.Unlock()
		select {
		case <-noted:
		default:
			close(noted)
		}
	}

	acquired := make(chan error, 1)
	go func() {
		release, err := AcquireBootSetupLock(context.Background(), k, onWait)
		if release != nil {
			release()
		}
		acquired <- err
	}()

	select {
	case <-noted:
	case <-time.After(bootSetupLockTestTimeout):
		t.Fatal("the waiting acquire never called onWait")
	}
	// The contended attempts prove the waiter kept polling while the holder
	// kept the lock, so a missing once-guard would have called onWait again.
	select {
	case <-contended:
	case <-time.After(bootSetupLockTestTimeout):
		t.Fatal("the waiting acquire never made 3 contended lock attempts")
	}
	notesMu.Lock()
	noteCount := notes
	notesMu.Unlock()
	if noteCount != 1 {
		t.Errorf("onWait calls while waiting = %d, want 1", noteCount)
	}
	select {
	case err := <-acquired:
		t.Fatalf("AcquireBootSetupLock returned before the holder released it: err=%v", err)
	default:
	}

	if err := holder.Close(); err != nil {
		t.Fatalf("close holder: %v", err)
	}
	select {
	case err := <-acquired:
		if err != nil {
			t.Fatalf("AcquireBootSetupLock after release: %v", err)
		}
	case <-time.After(bootSetupLockTestTimeout):
		t.Fatal("AcquireBootSetupLock did not acquire after the holder released the lock")
	}
}

func TestAcquireBootSetupLockStopsWaitingWhenCanceled(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testKey()
	holder := holdBootSetupFile(t, k)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	noted := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		release, err := AcquireBootSetupLock(ctx, k, func() { close(noted) })
		if release != nil {
			release()
		}
		result <- err
	}()

	select {
	case <-noted:
	case <-time.After(bootSetupLockTestTimeout):
		t.Fatal("the waiting acquire never called onWait")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("AcquireBootSetupLock canceled wait = %v, want context.Canceled", err)
		}
	case <-time.After(bootSetupLockTestTimeout):
		t.Fatal("AcquireBootSetupLock did not return after the context was canceled")
	}

	if err := holder.Close(); err != nil {
		t.Fatalf("close holder: %v", err)
	}
	release, err := acquireBootSetupLockForTest(t, k, nil)
	if err != nil {
		t.Fatalf("AcquireBootSetupLock after a canceled wait: %v (the canceled wait leaked its registry entry)", err)
	}
	release()
}

func TestAcquireBootSetupLockWithoutOnWaitStillWaits(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testKey()
	holder := holdBootSetupFile(t, k)
	// The first contended flock attempt observes the waiter as blocked on the
	// holder before the test releases it.
	contended := trackContendedBootSetupLockAttempts(t, 1)

	result := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), bootSetupLockTestTimeout)
		defer cancel()
		release, err := AcquireBootSetupLock(ctx, k, nil)
		if release != nil {
			release()
		}
		result <- err
	}()
	select {
	case err := <-result:
		t.Fatalf("AcquireBootSetupLock returned before release: err=%v", err)
	case <-contended:
	}
	if err := holder.Close(); err != nil {
		t.Fatalf("close holder: %v", err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("AcquireBootSetupLock after release: %v", err)
		}
	case <-time.After(bootSetupLockTestTimeout):
		t.Fatal("AcquireBootSetupLock did not acquire after release")
	}
}

func TestAcquireBootSetupLockReportsErrorsAndReleasesItsRegistryEntry(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testKey()
	failure := errors.New("boot setup lock boom")

	t.Run("mkdir", func(t *testing.T) {
		orig := mkdirBootSetupLock
		mkdirBootSetupLock = func(string, os.FileMode) error { return failure }
		t.Cleanup(func() { mkdirBootSetupLock = orig })

		release, err := acquireBootSetupLockForTest(t, k, nil)
		if release != nil {
			release()
		}
		if !errors.Is(err, failure) {
			t.Fatalf("AcquireBootSetupLock mkdir failure = %v, want %v", err, failure)
		}
	})

	t.Run("open", func(t *testing.T) {
		orig := openBootSetupLock
		openBootSetupLock = func(string, int, os.FileMode) (*os.File, error) { return nil, failure }
		t.Cleanup(func() { openBootSetupLock = orig })

		release, err := acquireBootSetupLockForTest(t, k, nil)
		if release != nil {
			release()
		}
		if !errors.Is(err, failure) {
			t.Fatalf("AcquireBootSetupLock open failure = %v, want %v", err, failure)
		}
	})

	t.Run("flock", func(t *testing.T) {
		orig := flockBootSetupLock
		flockBootSetupLock = func(*os.File, bool) error { return failure }
		t.Cleanup(func() { flockBootSetupLock = orig })

		release, err := acquireBootSetupLockForTest(t, k, nil)
		if release != nil {
			release()
		}
		if !errors.Is(err, failure) {
			t.Fatalf("AcquireBootSetupLock flock failure = %v, want %v", err, failure)
		}
	})

	release, err := acquireBootSetupLockForTest(t, k, nil)
	if err != nil {
		t.Fatalf("AcquireBootSetupLock after failed attempts: %v (a failure leaked its registry entry)", err)
	}
	release()
}
