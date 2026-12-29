package state

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
)

func TestSortedUniqueKeysOrdersBySlugThenAgent(t *testing.T) {
	got := sortedUniqueKeys([]Key{
		{Slug: "b", Agent: "z"},
		{Slug: "a", Agent: "m"},
		{Slug: "b", Agent: "a"},
		{Slug: "a", Agent: "m"},
	})
	want := []Key{{Slug: "a", Agent: "m"}, {Slug: "b", Agent: "a"}, {Slug: "b", Agent: "z"}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("sortedUniqueKeys() = %v, want %v (-want +got):\n%s", got, want, diff)
	}
}

func TestSortedUniqueKeysDoesNotMutateInput(t *testing.T) {
	in := []Key{{Slug: "b", Agent: "x"}, {Slug: "a", Agent: "x"}}
	original := slices.Clone(in)
	_ = sortedUniqueKeys(in)
	if diff := cmp.Diff(original, in); diff != "" {
		t.Fatalf("sortedUniqueKeys mutated its input: %v, want %v (-want +got):\n%s", in, original, diff)
	}
}

func TestWithDestroyKeyLocksEmptyIsNoOp(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	called := false
	if err := WithDestroyKeyLocks(nil, func(Key) (func(), error) {
		t.Fatal("acquireVM must not run for an empty key set")
		return func() {}, nil
	}, func(*DestroyRegion) error { called = true; return nil }); err != nil {
		t.Fatalf("WithDestroyKeyLocks(nil): %v", err)
	}
	if !called {
		t.Fatal("WithDestroyKeyLocks must run fn for an empty key set")
	}
}

func TestWithDestroyKeyLocksHoldsHomeAndProjectVMLocks(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testKey()
	acquired := false

	if err := WithDestroyKeyLocks(
		[]Key{k},
		func(key Key) (func(), error) {
			acquired = true
			if key != k {
				t.Errorf("acquireVM called with key=%v, want %v", key, k)
			}
			return LockProjectVMForDestroy(key, key.Slug, true, true)
		},
		func(*DestroyRegion) error {
			if _, ok, err := lockHomeState(k, false); err != nil || ok {
				t.Errorf("home lock not held during fn: ok=%v err=%v", ok, err)
			}
			if _, ok, err := lockProjectVM(k, false); err != nil || ok {
				t.Errorf("project-VM lock not held during fn: ok=%v err=%v", ok, err)
			}
			return nil
		},
	); err != nil {
		t.Fatalf("WithDestroyKeyLocks: %v", err)
	}
	if !acquired {
		t.Fatal("acquireVM was not called")
	}

	releaseHome, _, err := lockHomeState(k, true)
	if err != nil {
		t.Fatalf("home lock leaked after WithDestroyKeyLocks: %v", err)
	}
	releaseHome()
	releaseVM, _, err := lockProjectVM(k, true)
	if err != nil {
		t.Fatalf("project-VM lock leaked after WithDestroyKeyLocks: %v", err)
	}
	releaseVM()
}

// TestWithDestroyKeyLocksAcquiresProjectVMBeforeHome pins the lock order: the
// project-VM lock is held before the home lock is taken, matching live modify
// (project-VM -> home) so a forced purge cannot invert and deadlock it.
func TestWithDestroyKeyLocksAcquiresProjectVMBeforeHome(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testKey()
	if err := WithDestroyKeyLocks([]Key{k}, func(key Key) (func(), error) {
		releaseHome, ok, err := lockHomeState(key, false)
		if err != nil {
			t.Fatalf("probe home lock: %v", err)
		}
		if !ok {
			t.Error("home lock was already held before the project-VM acquire")
		} else {
			releaseHome()
		}
		return LockProjectVMForDestroy(key, key.Slug, true, true)
	}, func(*DestroyRegion) error {
		if _, ok, err := lockHomeState(k, false); err != nil || ok {
			t.Errorf("home lock not held during fn: ok=%v err=%v", ok, err)
		}
		if _, ok, err := lockProjectVM(k, false); err != nil || ok {
			t.Errorf("project-VM lock not held during fn: ok=%v err=%v", ok, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("WithDestroyKeyLocks: %v", err)
	}
}

func TestWithDestroyKeyLocksReleasesOnHomeAcquireFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testKey()
	wantErr := errors.New("mkdir boom")
	orig := mkdirHomeLock
	mkdirHomeLock = func(string, os.FileMode) error { return wantErr }
	t.Cleanup(func() { mkdirHomeLock = orig })

	acquiredVM := false
	if err := WithDestroyKeyLocks([]Key{k}, func(key Key) (func(), error) {
		acquiredVM = true
		return LockProjectVMForDestroy(key, key.Slug, true, true)
	}, func(*DestroyRegion) error {
		t.Fatal("fn must not run when an acquire fails")
		return nil
	}); !errors.Is(err, wantErr) {
		t.Fatalf("WithDestroyKeyLocks() = %v, want %v", err, wantErr)
	}
	if !acquiredVM {
		t.Error("acquireVM must run before the home acquire")
	}
	mkdirHomeLock = orig
	releaseVM, ok, err := lockProjectVM(k, false)
	if err != nil || !ok {
		t.Fatalf("project-VM lock leaked after home acquire failure: ok=%v err=%v", ok, err)
	}
	releaseVM()
}

// TestWithDestroyKeyLocksReleasesHeldKeysOnLaterHomeFailure pins the release of
// locks taken before a later key's home acquisition fails: key A holds both its
// locks when key B's home lock cannot be taken, fn never runs, and key A's
// locks — and key B's unheld home lock — can be reacquired afterwards.
func TestWithDestroyKeyLocksReleasesHeldKeysOnLaterHomeFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	first := Key{Slug: "a", Agent: "opencode"}
	second := Key{Slug: "b", Agent: "opencode"}
	wantErr := errors.New("mkdir boom")
	orig := mkdirHomeLock
	mkdirHomeLock = func(dir string, mode os.FileMode) error {
		if dir == filepath.Dir(homeLockPath(second)) {
			return wantErr
		}
		return os.MkdirAll(dir, mode)
	}
	t.Cleanup(func() { mkdirHomeLock = orig })

	if err := WithDestroyKeyLocks([]Key{first, second}, func(key Key) (func(), error) {
		return LockProjectVMForDestroy(key, key.Slug, true, true)
	}, func(*DestroyRegion) error {
		t.Fatal("fn must not run when an acquire fails")
		return nil
	}); !errors.Is(err, wantErr) {
		t.Fatalf("WithDestroyKeyLocks() = %v, want %v", err, wantErr)
	}
	mkdirHomeLock = orig

	releaseHome, _, err := lockHomeState(first, true)
	if err != nil {
		t.Fatalf("first key's home lock leaked: %v", err)
	}
	releaseHome()
	releaseVM, _, err := lockProjectVM(first, true)
	if err != nil {
		t.Fatalf("first key's project-VM lock leaked: %v", err)
	}
	releaseVM()
	releaseHome, _, err = lockHomeState(second, true)
	if err != nil {
		t.Fatalf("second key's home lock leaked: %v", err)
	}
	releaseHome()
	releaseVM, _, err = lockProjectVM(second, false)
	if err != nil {
		t.Fatalf("second key's project-VM lock leaked: %v", err)
	}
	releaseVM()
}

func TestWithDestroyKeyLocksReleasesEarlierKeysOnLaterFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	first := Key{Slug: "a", Agent: "opencode"}
	second := Key{Slug: "b", Agent: "opencode"}
	wantErr := errors.New("acquire boom")

	if err := WithDestroyKeyLocks([]Key{first, second}, func(key Key) (func(), error) {
		if key == second {
			return nil, wantErr
		}
		return LockProjectVMForDestroy(key, key.Slug, true, true)
	}, func(*DestroyRegion) error {
		t.Fatal("fn must not run when an acquire fails")
		return nil
	}); !errors.Is(err, wantErr) {
		t.Fatalf("WithDestroyKeyLocks() = %v, want %v", err, wantErr)
	}

	releaseHome, _, err := lockHomeState(first, true)
	if err != nil {
		t.Fatalf("first key's home lock leaked: %v", err)
	}
	releaseHome()
	releaseVM, _, err := lockProjectVM(first, true)
	if err != nil {
		t.Fatalf("first key's project-VM lock leaked: %v", err)
	}
	releaseVM()
	releaseHome, _, err = lockHomeState(second, true)
	if err != nil {
		t.Fatalf("second key's home lock leaked: %v", err)
	}
	releaseHome()
}

func TestWithDestroyKeyLocksPropagatesFnError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	wantErr := errors.New("boom")
	if err := WithDestroyKeyLocks([]Key{testKey()}, func(Key) (func(), error) {
		return func() {}, nil
	}, func(*DestroyRegion) error { return wantErr }); !errors.Is(err, wantErr) {
		t.Fatalf("WithDestroyKeyLocks() = %v, want %v", err, wantErr)
	}
}

func TestDestroyRegionRemoveHomeStateIfRemovesUnderHeldLocks(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testKey()
	if err := WithHomeState(k, func(cur *HomeState, exists bool) (bool, error) {
		cur.HomeVolume = "home-1"
		return true, nil
	}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	if err := WithDestroyKeyLocks([]Key{k}, func(Key) (func(), error) {
		return func() {}, nil
	}, func(region *DestroyRegion) error {
		if err := region.RemoveHomeStateIf(k, func(cur *HomeState) bool {
			return cur.HomeVolume == "home-1"
		}); err != nil {
			t.Fatalf("DestroyRegion.RemoveHomeStateIf: %v", err)
		}
		if _, err := ReadState(k); !errors.Is(err, ErrStateNotFound) {
			t.Fatalf("ReadState() = %v, want ErrStateNotFound after removal", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("WithDestroyKeyLocks: %v", err)
	}
}

func TestDestroyRegionRemoveHomeStateIfRejectsUnheldKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	held := testKey()
	other := Key{Slug: "other", Agent: "opencode"}
	if err := WithHomeState(other, func(cur *HomeState, exists bool) (bool, error) {
		cur.HomeVolume = "home-other"
		return true, nil
	}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	if err := WithDestroyKeyLocks([]Key{held}, func(Key) (func(), error) {
		return func() {}, nil
	}, func(region *DestroyRegion) error {
		if err := region.RemoveHomeStateIf(other, func(*HomeState) bool { return true }); err == nil {
			t.Fatal("DestroyRegion.RemoveHomeStateIf(unheld key) = nil, want an error")
		}
		return nil
	}); err != nil {
		t.Fatalf("WithDestroyKeyLocks: %v", err)
	}
	if cur, err := ReadState(other); err != nil || cur.HomeVolume != "home-other" {
		t.Fatalf("unheld key state changed: state=%v err=%v", cur, err)
	}
}

func TestDestroyRegionRemoveHomeStateIfSelfLockFailsFast(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testKey()
	if err := WithHomeState(k, func(cur *HomeState, exists bool) (bool, error) {
		cur.HomeVolume = "home-1"
		return true, nil
	}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		err := WithDestroyKeyLocks([]Key{k}, func(Key) (func(), error) {
			return func() {}, nil
		}, func(*DestroyRegion) error {
			return RemoveHomeStateIf(k, func(*HomeState) bool { return true })
		})
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("self-locking RemoveHomeStateIf inside its own destroy region = nil, want fail-fast error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("self-locking RemoveHomeStateIf inside its own destroy region deadlocked")
	}
}
