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

func TestImageBuildLockSerializesSameKeyAndAllowsOtherKeys(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "proj", Agent: "opencode"}

	release, err := AcquireImageBuildLock(context.Background(), k)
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

	if secondRelease, secondErr := AcquireImageBuildLock(
		context.Background(), k,
	); secondErr == nil ||
		!strings.Contains(secondErr.Error(), "already held") {
		if secondRelease != nil {
			secondRelease()
		}
		t.Fatalf("same-process blocking acquire while held = %v, want already-held error", secondErr)
	}
}

func TestImageBuildLockRejectsARelativeStateRoot(t *testing.T) {
	withRelativeStateRoot(t)

	if release, err := AcquireImageBuildLock(context.Background(), testKey()); err == nil {
		release()
		t.Error("AcquireImageBuildLock with a relative state root = nil error, want a rejection")
	}
	if release, ok, err := lockImageBuild(testKey(), false); err == nil || ok || release != nil {
		t.Errorf("lockImageBuild with a relative state root = (ok %v, %v), want a rejection", ok, err)
	}
}

func TestImageBuildLockReleaseUnlocksAndUnregisters(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testKey()
	release, err := AcquireImageBuildLock(context.Background(), k)
	if err != nil {
		t.Fatalf("AcquireImageBuildLock: %v", err)
	}
	release()

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	reacquired, err := AcquireImageBuildLock(ctx, k)
	if err != nil {
		t.Fatalf("AcquireImageBuildLock after release: %v, want the release to drop flock and registry", err)
	}
	reacquired()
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

	release, err := AcquireImageBuildLock(context.Background(), k)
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

func TestImageBuildLockBlockingWaitsForFlock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "proj", Agent: "opencode"}
	dir := ProjectVMLockDir(k)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	holder, err := os.OpenFile(filepath.Join(dir, ImageBuildLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := hostlock.Exclusive(holder); err != nil {
		_ = holder.Close()
		t.Fatalf("hold raw flock: %v", err)
	}

	result := make(chan error, 1)
	go func() {
		release, _, lockErr := lockImageBuild(k, true)
		if lockErr == nil {
			release()
		}
		result <- lockErr
	}()
	select {
	case err := <-result:
		_ = holder.Close()
		t.Fatalf("blocking acquire returned while the lock was held: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	_ = holder.Close()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("blocking acquire after release: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("release did not admit the waiting acquire")
	}
}

func TestImageBuildLockFailurePaths(t *testing.T) {
	t.Run("mkdir failure wraps error and reports not ok", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		wantErr := errors.New("mkdir boom")
		orig := mkdirImageBuildLock
		mkdirImageBuildLock = func(string, os.FileMode) error { return wantErr }
		t.Cleanup(func() { mkdirImageBuildLock = orig })

		release, ok, err := lockImageBuild(testKey(), false)
		if !errors.Is(err, wantErr) || ok || release != nil {
			t.Fatalf(
				"lockImageBuild = (release set=%v, ok=%v, err=%v), want false, false, %v",
				release != nil,
				ok,
				err,
				wantErr,
			)
		}
	})

	t.Run("open failure releases blocking registry", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := testKey()
		wantErr := errors.New("open boom")
		orig := openImageBuildLock
		openImageBuildLock = func(string, int, os.FileMode) (*os.File, error) { return nil, wantErr }
		t.Cleanup(func() { openImageBuildLock = orig })

		release, ok, err := lockImageBuild(k, true)
		if !errors.Is(err, wantErr) || ok || release != nil {
			t.Fatalf(
				"lockImageBuild = (release set=%v, ok=%v, err=%v), want false, false, %v",
				release != nil,
				ok,
				err,
				wantErr,
			)
		}
		path := filepath.Join(ProjectVMLockDir(k), ImageBuildLockName)
		if holdErr := holdLockPath(path); holdErr != nil {
			t.Fatalf("open failure leaked registry entry: %v", holdErr)
		}
		releaseLockPath(path)
	})

	t.Run("blocking flock failure releases registry", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := testKey()
		wantErr := errors.New("flock boom")
		orig := flockImageBuildLock
		flockImageBuildLock = func(*os.File, bool) error { return wantErr }
		t.Cleanup(func() { flockImageBuildLock = orig })

		release, ok, err := lockImageBuild(k, true)
		if !errors.Is(err, wantErr) || ok || release != nil {
			t.Fatalf(
				"lockImageBuild = (release set=%v, ok=%v, err=%v), want false, false, %v",
				release != nil,
				ok,
				err,
				wantErr,
			)
		}
		path := filepath.Join(ProjectVMLockDir(k), ImageBuildLockName)
		if holdErr := holdLockPath(path); holdErr != nil {
			t.Fatalf("flock failure leaked registry entry: %v", holdErr)
		}
		releaseLockPath(path)
	})

	t.Run("blocking contention still wraps as error", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := testKey()
		contention := syscall.EWOULDBLOCK
		orig := flockImageBuildLock
		flockImageBuildLock = func(*os.File, bool) error { return contention }
		t.Cleanup(func() { flockImageBuildLock = orig })

		release, ok, err := lockImageBuild(k, true)
		if !errors.Is(err, contention) || ok || release != nil {
			t.Fatalf("blocking contention = (release set=%v, ok=%v, err=%v), want false, false, wrapped contention",
				release != nil, ok, err)
		}
	})

	t.Run("non-blocking contention is not an error", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := testKey()
		orig := flockImageBuildLock
		flockImageBuildLock = func(*os.File, bool) error { return syscall.EWOULDBLOCK }
		t.Cleanup(func() { flockImageBuildLock = orig })

		release, ok, err := lockImageBuild(k, false)
		if err != nil || ok || release != nil {
			t.Fatalf(
				"non-blocking contention = (release set=%v, ok=%v, err=%v), want nil, false, nil",
				release != nil,
				ok,
				err,
			)
		}
	})

	t.Run("non-blocking flock error wraps", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := testKey()
		wantErr := errors.New("flock boom")
		orig := flockImageBuildLock
		flockImageBuildLock = func(*os.File, bool) error { return wantErr }
		t.Cleanup(func() { flockImageBuildLock = orig })

		release, ok, err := lockImageBuild(k, false)
		if !errors.Is(err, wantErr) || ok || release != nil {
			t.Fatalf(
				"non-blocking flock error = (release set=%v, ok=%v, err=%v), want false, false, %v",
				release != nil,
				ok,
				err,
				wantErr,
			)
		}
	})
}

func TestImageBuildLockUsesPrivateModes(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	var dirMode, fileMode os.FileMode
	origMkdir, origOpen := mkdirImageBuildLock, openImageBuildLock
	mkdirImageBuildLock = func(dir string, mode os.FileMode) error {
		dirMode = mode
		return os.MkdirAll(dir, mode)
	}
	openImageBuildLock = func(path string, flag int, mode os.FileMode) (*os.File, error) {
		fileMode = mode
		return os.OpenFile(path, flag, mode)
	}
	t.Cleanup(func() { mkdirImageBuildLock, openImageBuildLock = origMkdir, origOpen })

	release, _, err := lockImageBuild(testKey(), false)
	if err != nil {
		t.Fatalf("lockImageBuild: %v", err)
	}
	release()
	if dirMode != 0o700 {
		t.Errorf("lock dir mode = %o, want 700", dirMode)
	}
	if fileMode != 0o600 {
		t.Errorf("lock file mode = %o, want 600", fileMode)
	}
}

func TestImageBuildLockAcquisitionHonorsContextCancellation(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "proj", Agent: "opencode"}
	dir := ProjectVMLockDir(k)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	holder, err := os.OpenFile(filepath.Join(dir, ImageBuildLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := hostlock.Exclusive(holder); err != nil {
		_ = holder.Close()
		t.Fatalf("hold raw flock: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if release, err := AcquireImageBuildLock(ctx, k); !errors.Is(err, context.DeadlineExceeded) {
		if release != nil {
			release()
		}
		t.Fatalf("AcquireImageBuildLock(cancelled wait) error = %v, want DeadlineExceeded", err)
	}

	if err := holder.Close(); err != nil {
		t.Fatalf("close holder: %v", err)
	}
	release, err := AcquireImageBuildLock(context.Background(), k)
	if err != nil {
		t.Fatalf("AcquireImageBuildLock after release: %v", err)
	}
	release()
}

func TestImageBuildLockContextAndErrorPaths(t *testing.T) {
	t.Run("canceled context returns before acquiring", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if release, err := AcquireImageBuildLock(ctx, testKey()); !errors.Is(err, context.Canceled) {
			if release != nil {
				release()
			}
			t.Fatalf("AcquireImageBuildLock(canceled) error = %v, want context.Canceled", err)
		}
	})

	t.Run("lock open failure releases registry", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := testKey()
		wantErr := errors.New("open boom")
		orig := openImageBuildLock
		openImageBuildLock = func(string, int, os.FileMode) (*os.File, error) { return nil, wantErr }
		t.Cleanup(func() { openImageBuildLock = orig })

		if _, err := AcquireImageBuildLock(context.Background(), k); !errors.Is(err, wantErr) {
			t.Fatalf("AcquireImageBuildLock error = %v, want %v", err, wantErr)
		}
		path := filepath.Join(ProjectVMLockDir(k), ImageBuildLockName)
		if holdErr := holdLockPath(path); holdErr != nil {
			t.Fatalf("open failure leaked registry entry: %v", holdErr)
		}
		releaseLockPath(path)
	})

	t.Run("polling loop covers waited attempts", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := testKey()
		dir := ProjectVMLockDir(k)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		holder, err := os.OpenFile(filepath.Join(dir, ImageBuildLockName), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if err := hostlock.Exclusive(holder); err != nil {
			_ = holder.Close()
			t.Fatalf("hold raw flock: %v", err)
		}
		defer func() { _ = holder.Close() }()

		ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
		defer cancel()
		if release, err := AcquireImageBuildLock(ctx, k); !errors.Is(err, context.DeadlineExceeded) {
			if release != nil {
				release()
			}
			t.Fatalf("AcquireImageBuildLock error = %v, want DeadlineExceeded", err)
		}
	})
}
