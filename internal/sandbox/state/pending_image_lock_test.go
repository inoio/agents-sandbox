package state

import (
	"context"
	"errors"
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

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if secondRelease, err := AcquirePendingImagePruneLock(ctx); !errors.Is(err, context.DeadlineExceeded) {
		if secondRelease != nil {
			secondRelease()
		}
		t.Fatalf("AcquirePendingImagePruneLock(contended) error = %v, want DeadlineExceeded", err)
	}
}
