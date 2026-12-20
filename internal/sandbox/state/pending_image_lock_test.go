package state

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
)

func TestPendingImageJobLockIsPerKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := Key{Slug: "proj", Agent: "opencode"}
	otherKey := Key{Slug: "proj", Agent: "pi"}

	release, acquired, err := TryAcquirePendingImageJobLock(key)
	if err != nil || !acquired {
		t.Fatalf("TryAcquirePendingImageJobLock(key) = (acquired %v, %v), want acquired",
			acquired, err)
	}
	if secondRelease, acquired, err := TryAcquirePendingImageJobLock(key); err != nil || acquired {
		if secondRelease != nil {
			secondRelease()
		}
		t.Fatalf("TryAcquirePendingImageJobLock(second) = (acquired %v, %v), want contention",
			acquired, err)
	}
	otherRelease, acquired, err := TryAcquirePendingImageJobLock(otherKey)
	if err != nil || !acquired {
		t.Fatalf("TryAcquirePendingImageJobLock(otherKey) = (acquired %v, %v), want acquired",
			acquired, err)
	}
	otherRelease()

	release()
	deadRelease, acquired, err := TryAcquirePendingImageJobLock(key)
	if err != nil || !acquired {
		t.Fatalf("TryAcquirePendingImageJobLock after release = (acquired %v, %v), want acquired",
			acquired, err)
	}
	deadRelease()
}

func TestPendingImagePruneLockHonorsContextCancellation(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	release, err := AcquirePendingImagePruneLock(context.Background())
	if err != nil {
		t.Fatalf("AcquirePendingImagePruneLock: %v", err)
	}
	defer release()

	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	if secondRelease, err := AcquirePendingImagePruneLock(ctx); !errors.Is(err, context.DeadlineExceeded) {
		if secondRelease != nil {
			secondRelease()
		}
		t.Fatalf("AcquirePendingImagePruneLock(contended) error = %v, want DeadlineExceeded", err)
	}
}

func TestPendingImagePruneLockErrorPaths(t *testing.T) {
	t.Run("prune lock rejects relative root", func(t *testing.T) {
		withRelativeStateRoot(t)
		if _, err := AcquirePendingImagePruneLock(context.Background()); err == nil {
			t.Fatal("AcquirePendingImagePruneLock(relative root) error = nil, want rejection")
		}
	})

	t.Run("prune lock wraps cancellation before acquisition", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := AcquirePendingImagePruneLock(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("AcquirePendingImagePruneLock(canceled) error = %v, want context.Canceled", err)
		}
	})

	t.Run("mutation lock reports directory failure", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		dir := locksDir()
		if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
			t.Fatalf("mkdir locks parent: %v", err)
		}
		if err := os.WriteFile(dir, []byte("not a dir"), 0o600); err != nil {
			t.Fatalf("write locks path file: %v", err)
		}
		if err := WritePendingImage(Key{Slug: "proj", Agent: "opencode"}, PendingImage{}); err == nil {
			t.Fatal("WritePendingImage error = nil, want lock directory failure")
		}
	})
}

func TestPendingImageJobLockErrorPaths(t *testing.T) {
	t.Run("job lock rejects relative root", func(t *testing.T) {
		withRelativeStateRoot(t)
		if _, _, err := TryAcquirePendingImageJobLock(Key{Slug: "proj", Agent: "opencode"}); err == nil {
			t.Fatal("TryAcquirePendingImageJobLock(relative root) error = nil, want rejection")
		}
	})

	t.Run("job lock reports mkdir failure", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := Key{Slug: "proj", Agent: "opencode"}
		lockDir := ProjectVMLockDir(k)
		if err := os.MkdirAll(filepath.Dir(lockDir), 0o700); err != nil {
			t.Fatalf("mkdir lock parent: %v", err)
		}
		if err := os.WriteFile(lockDir, []byte("not a dir"), 0o600); err != nil {
			t.Fatalf("write lock dir file: %v", err)
		}
		if _, _, err := TryAcquirePendingImageJobLock(k); err == nil {
			t.Fatal("TryAcquirePendingImageJobLock error = nil, want mkdir failure")
		}
	})

	t.Run("job lock reports open failure", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := Key{Slug: "proj", Agent: "opencode"}
		lockPath := filepath.Join(ProjectVMLockDir(k), pendingImageJobLockName)
		if err := os.MkdirAll(lockPath, 0o700); err != nil {
			t.Fatalf("mkdir lock path: %v", err)
		}
		if _, _, err := TryAcquirePendingImageJobLock(k); err == nil {
			t.Fatal("TryAcquirePendingImageJobLock error = nil, want open failure")
		}
	})

	t.Run("job lock reports flock failure", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		flockErr := errors.New("flock boom")
		orig := flockPendingImageJobLock
		flockPendingImageJobLock = func(*os.File) error { return flockErr }
		t.Cleanup(func() { flockPendingImageJobLock = orig })

		if _, _, err := TryAcquirePendingImageJobLock(Key{Slug: "proj", Agent: "opencode"}); !errors.Is(err, flockErr) {
			t.Fatalf("TryAcquirePendingImageJobLock error = %v, want %v", err, flockErr)
		}
	})
}

func TestAcquirePendingImageJobLockRetriesContention(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	originalWindow, originalInterval := pendingImageJobLockRetryWindow, pendingImageJobLockRetryInterval
	pendingImageJobLockRetryWindow, pendingImageJobLockRetryInterval = time.Second, time.Millisecond
	t.Cleanup(func() {
		pendingImageJobLockRetryWindow, pendingImageJobLockRetryInterval = originalWindow, originalInterval
	})
	originalFlock := flockPendingImageJobLock
	attempts := 0
	flockPendingImageJobLock = func(f *os.File) error {
		attempts++
		if attempts <= 2 {
			return syscall.EWOULDBLOCK
		}
		return originalFlock(f)
	}
	t.Cleanup(func() { flockPendingImageJobLock = originalFlock })

	release, acquired, err := AcquirePendingImageJobLock(
		context.Background(), Key{Slug: "proj", Agent: "opencode"},
	)
	if err != nil || !acquired {
		t.Fatalf("AcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
	}
	release()
	if attempts != 3 {
		t.Errorf("flock attempts = %d, want 3 after two transient contentions", attempts)
	}
}

func TestAcquirePendingImageJobLockRejectsPersistentContention(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	originalWindow, originalInterval := pendingImageJobLockRetryWindow, pendingImageJobLockRetryInterval
	pendingImageJobLockRetryWindow, pendingImageJobLockRetryInterval = 40*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() {
		pendingImageJobLockRetryWindow, pendingImageJobLockRetryInterval = originalWindow, originalInterval
	})
	key := Key{Slug: "proj", Agent: "opencode"}
	holderRelease, acquired, err := TryAcquirePendingImageJobLock(key)
	if err != nil || !acquired {
		t.Fatalf("TryAcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
	}
	defer holderRelease()

	start := time.Now()
	release, acquired, err := AcquirePendingImageJobLock(context.Background(), key)
	if err != nil {
		t.Fatalf("AcquirePendingImageJobLock error = %v, want nil contention result", err)
	}
	if acquired {
		release()
		t.Fatal("AcquirePendingImageJobLock acquired a persistently held lock")
	}
	if elapsed := time.Since(start); elapsed < pendingImageJobLockRetryWindow/2 {
		t.Errorf("AcquirePendingImageJobLock returned after %s, want the retry window to elapse", elapsed)
	}
}

func TestAcquirePendingImageJobLockHonorsContextCancellation(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	originalWindow, originalInterval := pendingImageJobLockRetryWindow, pendingImageJobLockRetryInterval
	restore := OverridePendingImageJobLockRetryForTest(time.Second, time.Millisecond)
	t.Cleanup(restore)
	if pendingImageJobLockRetryWindow != time.Second || pendingImageJobLockRetryInterval != time.Millisecond {
		t.Fatalf("retry override = (%s, %s), want (1s, 1ms)",
			pendingImageJobLockRetryWindow, pendingImageJobLockRetryInterval)
	}

	key := Key{Slug: "proj", Agent: "opencode"}
	holderRelease, acquired, err := TryAcquirePendingImageJobLock(key)
	if err != nil || !acquired {
		t.Fatalf("TryAcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
	}
	defer holderRelease()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		time.Sleep(5 * time.Millisecond) //testenv:allow cancellation must fire while Acquire retries a held lock
		cancel()
	}()
	release, acquired, err := AcquirePendingImageJobLock(ctx, key)
	if release != nil {
		release()
	}
	if acquired || !errors.Is(err, context.Canceled) {
		t.Fatalf("AcquirePendingImageJobLock = (acquired %v, %v), want (false, context.Canceled)", acquired, err)
	}

	restore()
	if pendingImageJobLockRetryWindow != originalWindow || pendingImageJobLockRetryInterval != originalInterval {
		t.Errorf("restored retry = (%s, %s), want (%s, %s)",
			pendingImageJobLockRetryWindow, pendingImageJobLockRetryInterval, originalWindow, originalInterval)
	}
}

func TestAcquirePendingImageJobLockPropagatesTryErrorWhenContextCanceled(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	restoreRetry := OverridePendingImageJobLockRetryForTest(time.Second, time.Millisecond)
	t.Cleanup(restoreRetry)
	wantErr := errors.New("flock boom")
	originalFlock := flockPendingImageJobLock
	t.Cleanup(func() { flockPendingImageJobLock = originalFlock })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	flockPendingImageJobLock = func(*os.File) error {
		cancel()
		return wantErr
	}

	release, acquired, err := AcquirePendingImageJobLock(
		ctx, Key{Slug: "proj", Agent: "opencode"},
	)
	if release != nil {
		release()
	}
	if acquired || !errors.Is(err, wantErr) {
		t.Fatalf("AcquirePendingImageJobLock = (acquired %v, %v), want %v", acquired, err, wantErr)
	}
	if errors.Is(err, context.Canceled) {
		t.Errorf("AcquirePendingImageJobLock error = %v, must not be masked as context.Canceled", err)
	}
}

func TestAcquirePendingImageJobLockReturnsCanceledContext(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	release, acquired, err := AcquirePendingImageJobLock(
		ctx, Key{Slug: "proj", Agent: "opencode"},
	)
	if release != nil {
		release()
	}
	if acquired || !errors.Is(err, context.Canceled) {
		t.Fatalf("AcquirePendingImageJobLock = (acquired %v, %v), want context.Canceled", acquired, err)
	}
}

func TestLivePendingImageJobKeys(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	held := Key{Slug: "proj", Agent: "opencode"}
	free := Key{Slug: "proj", Agent: "pi"}
	release, acquired, err := TryAcquirePendingImageJobLock(held)
	if err != nil || !acquired {
		t.Fatalf("TryAcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
	}
	defer release()

	live, err := LivePendingImageJobKeys([]Key{held, free})
	if err != nil {
		t.Fatalf("LivePendingImageJobKeys: %v", err)
	}
	if _, ok := live[held]; !ok {
		t.Errorf("live keys = %v, want %v reported held", live, held)
	}
	if _, ok := live[free]; ok {
		t.Errorf("live keys = %v, want %v reported free", live, free)
	}

	lockDir := ProjectVMLockDir(Key{Slug: "broken", Agent: "opencode"})
	if err := os.MkdirAll(filepath.Dir(lockDir), 0o700); err != nil {
		t.Fatalf("mkdir lock parent: %v", err)
	}
	if err := os.WriteFile(lockDir, []byte("not a dir"), 0o600); err != nil {
		t.Fatalf("write lock dir file: %v", err)
	}
	if _, err := LivePendingImageJobKeys([]Key{{Slug: "broken", Agent: "opencode"}}); err == nil {
		t.Fatal("LivePendingImageJobKeys error = nil, want propagated lock error")
	}
}
