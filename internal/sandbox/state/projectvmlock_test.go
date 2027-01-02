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

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/hostlock"
)

// TestProjectVMLockDirLivesUnderLocksDir pins the project-VM creation lock to
// the never-deleted locks tree. It lived under KeyDir before #330, so prune's
// state removal unlinked the lock a concurrent VM creation held.
func TestProjectVMLockDirLivesUnderLocksDir(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testKey()

	want := filepath.Join(configpaths.Get().UserStateDir(), "locks", k.Slug, k.Agent)
	if got := ProjectVMLockDir(k); got != want {
		t.Fatalf("ProjectVMLockDir = %q, want %q", got, want)
	}
	if strings.HasPrefix(ProjectVMLockDir(k), KeyDir(k)) {
		t.Fatal("project-VM lock dir must not live in the removable key dir")
	}
}

// TestProjectVMLockDirIsAgentScoped pins the project-VM creation lock to the
// agent. Agents of one project use separate VMs (see vm.ProjectVMName), so sharing
// one creation lock would make an unrelated agent's creation wait (#330).
func TestProjectVMLockDirIsAgentScoped(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	opencode := Key{Slug: "proj", Agent: "opencode"}
	pi := Key{Slug: "proj", Agent: "pi"}

	if ProjectVMLockDir(opencode) == ProjectVMLockDir(pi) {
		t.Fatalf("different agents must not share a creation lock: both %q", ProjectVMLockDir(opencode))
	}
}

// TestLockProjectVMFailsFastWhileHeld pins the same-process guard: a second
// blocking acquire of a held project-VM lock errors instead of deadlocking.
func TestLockProjectVMFailsFastWhileHeld(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testKey()

	release, _, err := lockProjectVM(k, true)
	if err != nil {
		t.Fatalf("lockProjectVM: %v", err)
	}
	defer release()

	if _, ok, err := lockProjectVM(k, true); err == nil || !strings.Contains(err.Error(), "already held") {
		t.Fatalf("second blocking acquire = (%v, %v), want an already-held error", ok, err)
	} else if ok {
		t.Fatal("a failed acquire must report ok=false")
	}
}

// TestLockProjectVMFlockContention pins the non-blocking contract callers rely
// on: contention reports ok=false, not an error.
func TestLockProjectVMFlockContention(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testKey()

	release, _, err := lockProjectVM(k, true)
	if err != nil {
		t.Fatalf("lockProjectVM: %v", err)
	}
	defer release()

	_, ok, err := lockProjectVM(k, false)
	if err != nil {
		t.Fatalf("non-blocking acquire: %v", err)
	}
	if ok {
		t.Fatal("non-blocking acquire must report contention while the lock is held")
	}
}

// TestLockProjectVMNonBlockingSucceedsWhenFree pins the non-blocking success
// path (and its release).
func TestLockProjectVMNonBlockingSucceedsWhenFree(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testKey()

	release, ok, err := lockProjectVM(k, false)
	if err != nil {
		t.Fatalf("lockProjectVM: %v", err)
	}
	if !ok {
		t.Fatal("non-blocking acquire must succeed when the lock is free")
	}
	release()
}

// TestAcquireProjectVMLockTakesTheRawFlock pins the success path the VM caller
// depends on: the exported route acquires the lock file and actually holds the
// flock (a second open contends) until its release.
func TestAcquireProjectVMLockTakesTheRawFlock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testKey()

	release, err := AcquireProjectVMLock(k)
	if err != nil {
		t.Fatalf("AcquireProjectVMLock: %v", err)
	}
	defer release()

	probe, err := os.OpenFile(filepath.Join(ProjectVMLockDir(k), ProjectVMLockName), os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open lock for probe: %v", err)
	}
	defer probe.Close()
	contentionErr := hostlock.ExclusiveNonBlocking(probe)
	if contentionErr == nil {
		t.Fatal("AcquireProjectVMLock returned without holding the flock")
	}
	if !hostlock.IsContention(contentionErr) {
		t.Fatalf("probe must fail because the lock is held, got: %v", contentionErr)
	}
}

func TestLockProjectVMMkdirError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	wantErr := errors.New("mkdir boom")
	orig := mkdirProjectVMLock
	mkdirProjectVMLock = func(string, os.FileMode) error { return wantErr }
	t.Cleanup(func() { mkdirProjectVMLock = orig })

	_, ok, err := lockProjectVM(testKey(), true)
	if !errors.Is(err, wantErr) || !strings.Contains(err.Error(), "create lock dir") {
		t.Fatalf("lockProjectVM() = %v, want a create-lock-dir error wrapping %v", err, wantErr)
	}
	if ok {
		t.Fatal("a failed acquire must report ok=false")
	}
}

func TestLockProjectVMOpenError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testKey()
	wantErr := errors.New("open boom")
	orig := openProjectVMLock
	openProjectVMLock = func(string, int, os.FileMode) (*os.File, error) { return nil, wantErr }
	t.Cleanup(func() { openProjectVMLock = orig })

	_, ok, err := lockProjectVM(k, true)
	if !errors.Is(err, wantErr) || !strings.Contains(err.Error(), "open project VM lock") {
		t.Fatalf("lockProjectVM() = %v, want an open error wrapping %v", err, wantErr)
	}
	if ok {
		t.Fatal("a failed acquire must report ok=false")
	}
	// The open failure released the registry entry the blocking acquire
	// registered, so a later acquire of the same path is not a false "already
	// held".
	path := filepath.Join(ProjectVMLockDir(k), ProjectVMLockName)
	if err := holdLockPath(path); err != nil {
		t.Fatalf("a failed open leaked its registry entry: %v", err)
	}
	releaseLockPath(path)
}

func TestLockProjectVMFlockErrorReleasesRegistry(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testKey()
	wantErr := errors.New("flock boom")
	orig := flockProjectVMLock
	flockProjectVMLock = func(*os.File, bool) error { return wantErr }
	t.Cleanup(func() { flockProjectVMLock = orig })

	if _, ok, err := lockProjectVM(k, true); !errors.Is(err, wantErr) {
		t.Fatalf("lockProjectVM() = %v, want %v", err, wantErr)
	} else if ok {
		t.Fatal("a failed acquire must report ok=false")
	}

	path := filepath.Join(ProjectVMLockDir(k), ProjectVMLockName)
	if err := holdLockPath(path); err != nil {
		t.Fatalf("a failed acquire leaked its registry entry: %v", err)
	}
	releaseLockPath(path)
}

// TestLockProjectVMUsesPrivateModes pins the lock dir and file modes at the
// seam, so the assertion does not depend on the test process's umask.
func TestLockProjectVMUsesPrivateModes(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	var dirMode, fileMode os.FileMode
	origMkdir, origOpen := mkdirProjectVMLock, openProjectVMLock
	mkdirProjectVMLock = func(dir string, mode os.FileMode) error {
		dirMode = mode
		return os.MkdirAll(dir, mode)
	}
	openProjectVMLock = func(path string, flag int, mode os.FileMode) (*os.File, error) {
		fileMode = mode
		return os.OpenFile(path, flag, mode)
	}
	t.Cleanup(func() { mkdirProjectVMLock, openProjectVMLock = origMkdir, origOpen })

	release, _, err := lockProjectVM(testKey(), false)
	if err != nil {
		t.Fatalf("lockProjectVM: %v", err)
	}
	release()

	if dirMode != 0o700 {
		t.Errorf("lock dir mode = %o, want 700", dirMode)
	}
	if fileMode != 0o600 {
		t.Errorf("lock file mode = %o, want 600", fileMode)
	}
}

// TestLockProjectVMBlockingWaitsForFlock pins blocking=true to a blocking flock:
// while another open file description holds the lock, the acquire must wait, not
// report contention.
func TestLockProjectVMBlockingWaitsForFlock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testKey()
	dir := ProjectVMLockDir(k)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	holder, err := os.OpenFile(filepath.Join(dir, ProjectVMLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := hostlock.Exclusive(holder); err != nil {
		_ = holder.Close()
		t.Fatalf("hold raw flock: %v", err)
	}

	result := make(chan error, 1)
	go func() {
		release, _, lockErr := lockProjectVM(k, true)
		if lockErr == nil {
			release()
		}
		result <- lockErr
	}()

	// The lock is still held, so a blocking acquire must not return yet.
	select {
	case err := <-result:
		_ = holder.Close()
		t.Fatalf("blocking acquire returned while the lock was held: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	_ = holder.Close()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("blocking acquire after release: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("blocking acquire did not unblock after the lock was released")
	}
}

// TestLockProjectVMBlockingContentionErrorIsSurfaced pins that a contention error
// on a blocking acquire is a failure, not the non-blocking "lock is busy"
// signal. The injected flock stands in for a real flock that returned EWOULDBLOCK.
func TestLockProjectVMBlockingContentionErrorIsSurfaced(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	orig := flockProjectVMLock
	flockProjectVMLock = func(*os.File, bool) error { return syscall.EWOULDBLOCK }
	t.Cleanup(func() { flockProjectVMLock = orig })

	if _, ok, err := lockProjectVM(testKey(), true); err == nil {
		t.Fatalf("blocking acquire with a contention error = (ok=%v, err=nil), want an error", ok)
	} else if ok {
		t.Fatal("a failed acquire must report ok=false")
	}
}

// TestLockProjectVMNonBlockingRealErrorIsSurfaced pins that a non-contention
// flock failure on a non-blocking acquire is an error, not the "lock is busy"
// signal.
func TestLockProjectVMNonBlockingRealErrorIsSurfaced(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	wantErr := errors.New("flock boom")
	orig := flockProjectVMLock
	flockProjectVMLock = func(*os.File, bool) error { return wantErr }
	t.Cleanup(func() { flockProjectVMLock = orig })

	if _, ok, err := lockProjectVM(testKey(), false); !errors.Is(err, wantErr) {
		t.Fatalf("non-blocking acquire = (ok=%v, err=%v), want %v", ok, err, wantErr)
	} else if ok {
		t.Fatal("a failed acquire must report ok=false")
	}
}

// TestProjectVMLockSurvivesStateRemoval is the #330 regression: the project's
// VM-creation lock lives under state's never-deleted locks tree (not the
// removable key dir), so a prune's state removal cannot unlink the lock a
// concurrent creation holds and let a second invocation create a duplicate VM.
func TestProjectVMLockSurvivesStateRemoval(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "myproj", Agent: "opencode"}

	lockDir := ProjectVMLockDir(k)
	if strings.HasPrefix(lockDir, KeyDir(k)) {
		t.Fatal("project-VM lock must not live in the removable key dir")
	}

	release, err := hostlock.AcquireExclusive(lockDir, "ensure-vm.lock")
	if err != nil {
		t.Fatalf("acquire project VM lock: %v", err)
	}
	defer release()

	if err := RemoveHomeStateIf(k, func(*HomeState) bool { return true }); err != nil {
		t.Fatalf("RemoveHomeStateIf: %v", err)
	}

	lockPath := filepath.Join(lockDir, "ensure-vm.lock")
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("project-VM lock must survive state removal: %v", err)
	}

	probe, err := os.OpenFile(lockPath, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open lock for probe: %v", err)
	}
	defer probe.Close()
	contentionErr := hostlock.ExclusiveNonBlocking(probe)
	if contentionErr == nil {
		t.Fatal("held project-VM lock must still contend after state removal")
	}
	// Only a lock-held error proves contention; an unrelated flock failure would
	// let the regression pass without another invocation having to wait.
	if !hostlock.IsContention(contentionErr) {
		t.Fatalf("probe must fail because the lock is held, got: %v", contentionErr)
	}
}

// TestAcquireProjectVMLockSharedAdmitsStartersAndExcludesPrune pins the start
// path's lock: concurrent starters share it, while prune's non-blocking
// exclusive acquire reports contention until every starter released it.
func TestAcquireProjectVMLockSharedAdmitsStartersAndExcludesPrune(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testKey()

	first, err := AcquireProjectVMLockShared(k)
	if err != nil {
		t.Fatalf("AcquireProjectVMLockShared: %v", err)
	}
	second, err := AcquireProjectVMLockShared(k)
	if err != nil {
		t.Fatalf("second AcquireProjectVMLockShared: %v", err)
	}

	if _, ok, err := TryProjectVMLock(k); err != nil || ok {
		t.Fatalf("TryProjectVMLock while starters hold the lock = (ok %v, %v), want contention", ok, err)
	}
	first()
	if _, ok, err := TryProjectVMLock(k); err != nil || ok {
		t.Fatalf("TryProjectVMLock while one starter holds the lock = (ok %v, %v), want contention", ok, err)
	}
	second()
	release, ok, err := TryProjectVMLock(k)
	if err != nil || !ok {
		t.Fatalf("TryProjectVMLock after the starters released = (ok %v, %v), want the lock", ok, err)
	}
	release()
}

// TestTryProjectVMLockContendsWithACreation pins prune against the creation
// lock vm.EnsureProjectVM holds: the non-blocking acquire reports ok=false, not
// an error, and does not wait.
func TestTryProjectVMLockContendsWithACreation(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testKey()

	release, err := AcquireProjectVMLock(k)
	if err != nil {
		t.Fatalf("AcquireProjectVMLock: %v", err)
	}
	defer release()

	pruneRelease, ok, err := TryProjectVMLock(k)
	if err != nil || ok || pruneRelease != nil {
		t.Fatalf("TryProjectVMLock while a creation holds the lock = (ok %v, %v), want contention", ok, err)
	}
}

// TestProjectVMLockEntryPointsRejectARelativeStateRoot pins the shared and the
// non-blocking acquire to the same absolute-root guard as the creation lock.
func TestProjectVMLockEntryPointsRejectARelativeStateRoot(t *testing.T) {
	withRelativeStateRoot(t)

	if release, err := AcquireProjectVMLockShared(testKey()); err == nil {
		release()
		t.Error("AcquireProjectVMLockShared with a relative state root = nil error, want a rejection")
	}
	if release, ok, err := TryProjectVMLock(testKey()); err == nil || ok || release != nil {
		t.Errorf("TryProjectVMLock with a relative state root = (ok %v, %v), want a rejection", ok, err)
	}
}

// TestLockProjectVMForDestroy pins the shared destroyer route: it takes and
// releases the raw lock, waits under wait, refuses contention with the in-use
// refusal naming the VM and the --force hint, and wraps every acquire failure
// with the VM's name.
func TestLockProjectVMForDestroy(t *testing.T) {
	k := testKey()
	name := "proj-1mjusbm3wikhb0-opencode"

	t.Run("takes and releases the lock without waiting", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		release, err := LockProjectVMForDestroy(k, name, false, true)
		if err != nil {
			t.Fatalf("LockProjectVMForDestroy: %v", err)
		}
		release()

		probe, ok, err := TryProjectVMLock(k)
		if err != nil || !ok {
			t.Fatalf("lock after release = (ok %v, %v), want it free", ok, err)
		}
		probe()
	})

	t.Run("waits for the lock when wait is set", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		held, err := AcquireProjectVMLock(k)
		if err != nil {
			t.Fatalf("AcquireProjectVMLock: %v", err)
		}
		go func() {
			time.Sleep(50 * time.Millisecond) //testenv:allow the holder releases while the blocking acquire waits
			held()
		}()

		release, err := LockProjectVMForDestroy(k, name, true, true)
		if err != nil {
			t.Fatalf("LockProjectVMForDestroy(wait): %v", err)
		}
		release()
	})

	t.Run("refuses contention with the in-use refusal", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		held, err := AcquireProjectVMLock(k)
		if err != nil {
			t.Fatalf("AcquireProjectVMLock: %v", err)
		}
		defer held()

		_, err = LockProjectVMForDestroy(k, name, false, true)
		if err == nil || !strings.Contains(err.Error(), "in use") {
			t.Fatalf("LockProjectVMForDestroy = %v, want the in-use refusal", err)
		}
		if !strings.Contains(err.Error(), name) ||
			!strings.Contains(err.Error(), "retry when it is idle") ||
			!strings.Contains(err.Error(), "--force") {
			t.Errorf("refusal = %v, want the VM named, the retry instruction and the --force hint", err)
		}
	})

	t.Run("offers no --force hint to a caller that cannot wait", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		held, err := AcquireProjectVMLock(k)
		if err != nil {
			t.Fatalf("AcquireProjectVMLock: %v", err)
		}
		defer held()

		_, err = LockProjectVMForDestroy(k, name, false, false)
		if err == nil || !strings.Contains(err.Error(), "in use") {
			t.Fatalf("LockProjectVMForDestroy = %v, want the in-use refusal", err)
		}
		if !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "retry when it is idle") {
			t.Errorf("refusal = %v, want the VM named and the retry instruction", err)
		}
		if strings.Contains(err.Error(), "--force") {
			t.Errorf("refusal = %v, want no --force hint for a caller whose force never waits", err)
		}
	})

	t.Run("wraps an acquire failure with the VM's name", func(t *testing.T) {
		withRelativeStateRoot(t)

		for _, wait := range []bool{false, true} {
			release, err := LockProjectVMForDestroy(k, name, wait, true)
			if err == nil {
				release()
				t.Fatalf(
					"LockProjectVMForDestroy(wait %v) with a relative state root = nil error, want a rejection",
					wait,
				)
			}
			if !strings.Contains(err.Error(), name) {
				t.Errorf("LockProjectVMForDestroy(wait %v) = %v, want the VM named", wait, err)
			}
			if errors.Unwrap(err) == nil {
				t.Errorf("LockProjectVMForDestroy(wait %v) = %v, want the cause wrapped for classification", wait, err)
			}
		}
	})
}

func TestAcquireProjectVMLockContextCancelsWaitWithoutTakingTheLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testKey()

	held, err := AcquireProjectVMLock(k)
	if err != nil {
		t.Fatalf("AcquireProjectVMLock: %v", err)
	}
	heldReleased := false
	t.Cleanup(func() {
		if !heldReleased {
			held()
		}
	})

	contended := make(chan struct{}, 1)
	previousHook := hostlock.SetWaitAttemptHookForTest(func() {
		select {
		case contended <- struct{}{}:
		default:
		}
	})
	t.Cleanup(func() { hostlock.SetWaitAttemptHookForTest(previousHook) })

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		release, acquireErr := AcquireProjectVMLockContext(ctx, k)
		if acquireErr == nil {
			release()
		}
		result <- acquireErr
	}()
	select {
	case <-contended:
	case <-time.After(2 * time.Second):
		t.Fatal("the waiter never reached lock contention")
	}
	cancel()

	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("AcquireProjectVMLockContext error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelling the context did not stop AcquireProjectVMLockContext")
	}

	held()
	heldReleased = true
	release, ok, err := TryProjectVMLock(k)
	if err != nil || !ok {
		t.Fatalf("TryProjectVMLock after the cancelled wait = (ok %v, %v), want the free lock", ok, err)
	}
	release()
}

// TestAcquireProjectVMLockContextRejectsARelativeStateRoot keeps the context
// variant on the same absolute-root guard as the other project-VM lock routes.
func TestAcquireProjectVMLockContextRejectsARelativeStateRoot(t *testing.T) {
	withRelativeStateRoot(t)

	release, err := AcquireProjectVMLockContext(context.Background(), testKey())
	if err == nil {
		release()
		t.Fatal("AcquireProjectVMLockContext with a relative state root = nil error, want a rejection")
	}
	if release != nil {
		t.Fatal("a rejected AcquireProjectVMLockContext returned a release")
	}
}
