package state

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/hostlock"
)

func TestImageBuildLockSerializesSameKeyAndAllowsOtherKeys(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "proj", Agent: "opencode"}

	release, err := AcquireImageBuildLock(k)
	if err != nil {
		t.Fatalf("AcquireImageBuildLock: %v", err)
	}
	defer release()

	if otherRelease, ok, err := lockImageBuild(k, false); err != nil || ok || otherRelease != nil {
		t.Fatalf("lockImageBuild while held = (ok %v, %v), want contention", ok, err)
	}

	otherAgent := Key{Slug: "proj", Agent: "pi"}
	releaseOtherAgent, ok, err := lockImageBuild(otherAgent, false)
	if err != nil || !ok {
		t.Fatalf("lockImageBuild(other agent) = (ok %v, %v), want the free lock", ok, err)
	}
	releaseOtherAgent()

	otherSlug := Key{Slug: "other", Agent: "opencode"}
	releaseOtherSlug, ok, err := lockImageBuild(otherSlug, false)
	if err != nil || !ok {
		t.Fatalf("lockImageBuild(other slug) = (ok %v, %v), want the free lock", ok, err)
	}
	releaseOtherSlug()

	admitted := make(chan error, 1)
	go func() {
		waiterRelease, acquireErr := AcquireImageBuildLock(k)
		if acquireErr == nil {
			waiterRelease()
		}
		admitted <- acquireErr
	}()
	select {
	case err := <-admitted:
		t.Fatalf("blocking acquire returned while the lock was held: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	release()
	select {
	case err := <-admitted:
		if err != nil {
			t.Fatalf("waiter acquire after release: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("release did not admit the waiting acquire")
	}
}

func TestImageBuildLockRejectsARelativeStateRoot(t *testing.T) {
	withRelativeStateRoot(t)

	if release, err := AcquireImageBuildLock(testKey()); err == nil {
		release()
		t.Error("AcquireImageBuildLock with a relative state root = nil error, want a rejection")
	}
	if release, ok, err := lockImageBuild(testKey(), false); err == nil || ok || release != nil {
		t.Errorf("lockImageBuild with a relative state root = (ok %v, %v), want a rejection", ok, err)
	}
}

func TestImageBuildLockUsesNeverDeletedLocksTree(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "myproj", Agent: "opencode"}

	lockDir := ProjectVMLockDir(k)
	if strings.HasPrefix(lockDir, KeyDir(k)) {
		t.Fatal("image build lock must not live in the removable key dir")
	}
	if err := writeState(k, HomeState{HomeVolume: "vol-1"}); err != nil {
		t.Fatalf("writeState: %v", err)
	}

	release, err := AcquireImageBuildLock(k)
	if err != nil {
		t.Fatalf("AcquireImageBuildLock: %v", err)
	}
	defer release()

	lockPath := filepath.Join(lockDir, ImageBuildLockName)
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("image build lock file %s: %v", lockPath, err)
	}

	if err := RemoveHomeStateIf(k, func(*HomeState) bool { return true }); err != nil {
		t.Fatalf("RemoveHomeStateIf: %v", err)
	}
	if _, err := os.Stat(KeyDir(k)); !os.IsNotExist(err) {
		t.Fatalf("key dir still exists after state removal: %v", err)
	}
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("image build lock must survive state removal: %v", err)
	}

	probe, err := os.OpenFile(lockPath, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open lock for probe: %v", err)
	}
	defer probe.Close()
	contentionErr := hostlock.ExclusiveNonBlocking(probe)
	if contentionErr == nil {
		t.Fatal("held image build lock must still contend after state removal")
	}
	if !hostlock.IsContention(contentionErr) {
		t.Fatalf("probe must fail because the lock is held, got: %v", contentionErr)
	}
}
