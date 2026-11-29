package state

import (
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
)

// TestAcquireSlugLockSerializesOneSlug pins the per-slug lock: a second acquire
// of the same (slug, name) in this process is refused as already held, a
// different slug or name is independent, and the release makes the lock
// available again.
func TestAcquireSlugLockSerializesOneSlug(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	release, err := AcquireSlugLock("proj", "learn-apply.lock")
	if err != nil {
		t.Fatalf("AcquireSlugLock: %v", err)
	}

	if _, err := AcquireSlugLock("proj", "learn-apply.lock"); err == nil {
		t.Fatal("second acquire of the same lock: err = nil, want already held")
	} else if !strings.Contains(err.Error(), "already held") {
		t.Fatalf("second acquire err = %v; want it to report the lock is already held", err)
	}

	otherSlug, err := AcquireSlugLock("other", "learn-apply.lock")
	if err != nil {
		t.Fatalf("a different slug should lock independently: %v", err)
	}
	otherSlug()
	otherName, err := AcquireSlugLock("proj", "another.lock")
	if err != nil {
		t.Fatalf("a different name should lock independently: %v", err)
	}
	otherName()

	release()
	again, err := AcquireSlugLock("proj", "learn-apply.lock")
	if err != nil {
		t.Fatalf("reacquire after release: %v", err)
	}
	again()
}

// TestAcquireSlugLockNeedsASlugAndName pins that an empty slug or name is
// refused: a lock with no identity would serialize unrelated slugs.
func TestAcquireSlugLockNeedsASlugAndName(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if _, err := AcquireSlugLock("", "learn-apply.lock"); err == nil {
		t.Error("empty slug: err = nil, want an error")
	}
	if _, err := AcquireSlugLock("proj", ""); err == nil {
		t.Error("empty name: err = nil, want an error")
	}
}
