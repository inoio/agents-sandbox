package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
)

func TestPendingImageRoundTripsBuildingBuiltLoaded(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	k := Key{Slug: "proj-aBc1234D", Agent: "opencode"}
	wantPath := filepath.Join(KeyDir(k), "pending-image.yaml")
	if got := PendingImagePath(k); got != wantPath {
		t.Errorf("PendingImagePath() = %q, want %q", got, wantPath)
	}
	if dir := filepath.Dir(PendingImagePath(k)); dir != KeyDir(k) {
		t.Errorf("pending marker dir = %q, want KeyDir %q", dir, KeyDir(k))
	}

	createdAt := time.Date(2026, 12, 19, 10, 11, 12, 123456789, time.UTC)
	for i, status := range []string{
		PendingImageStatusBuilding,
		PendingImageStatusBuilt,
		PendingImageStatusLoaded,
	} {
		pending := PendingImage{
			Status:          status,
			SourceSignature: fmt.Sprintf("sha256:source-%d", i),
			Trigger:         "agent-version",
			AgentVersion:    fmt.Sprintf("1.2.%d", i),
			Digest:          fmt.Sprintf("sha256:digest-%d", i),
			Ref:             fmt.Sprintf("proj-aBc1234D:opencode.%d", i),
			CreatedAt:       createdAt.Add(time.Duration(i) * time.Minute),
		}
		if err := WritePendingImage(k, pending); err != nil {
			t.Fatalf("WritePendingImage(%s): %v", status, err)
		}
		got, err := ReadPendingImage(k)
		if err != nil {
			t.Fatalf("ReadPendingImage(%s): %v", status, err)
		}
		if got.Status != pending.Status ||
			got.SourceSignature != pending.SourceSignature ||
			got.Trigger != pending.Trigger ||
			got.AgentVersion != pending.AgentVersion ||
			got.Digest != pending.Digest ||
			got.Ref != pending.Ref ||
			!got.CreatedAt.Equal(pending.CreatedAt) {
			t.Errorf("ReadPendingImage(%s) = %+v, want %+v", status, got, pending)
		}
		if _, err := os.Stat(wantPath); err != nil {
			t.Errorf("pending marker file %s missing after write: %v", wantPath, err)
		}
	}

	if err := ClearPendingImage(k); err != nil {
		t.Fatalf("ClearPendingImage: %v", err)
	}
	if err := ClearPendingImage(k); err != nil {
		t.Fatalf("second ClearPendingImage: %v", err)
	}
	if _, err := ReadPendingImage(k); !errors.Is(err, ErrPendingImageNotFound) {
		t.Errorf("ReadPendingImage after clear error = %v, want ErrPendingImageNotFound", err)
	}
}

func TestPendingImagesListsAllKeysAndFailsClosed(t *testing.T) {
	t.Run("lists all markers and ignores unrelated files", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)

		keyA := Key{Slug: "one-aBc1234D", Agent: "opencode"}
		keyB := Key{Slug: "two-XyZ9876Q", Agent: "pi"}
		pendingA := PendingImage{
			Status:          PendingImageStatusBuilding,
			SourceSignature: "sha256:a",
			Trigger:         "agent-version",
			CreatedAt:       time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC),
		}
		pendingB := PendingImage{
			Status:    PendingImageStatusBuilt,
			Ref:       "two-XyZ9876Q:pi.9f2c1a7b4d6e0f31",
			CreatedAt: time.Date(2026, 12, 19, 9, 5, 0, 0, time.UTC),
		}
		if err := WritePendingImage(keyA, pendingA); err != nil {
			t.Fatalf("WritePendingImage(keyA): %v", err)
		}
		if err := WritePendingImage(keyB, pendingB); err != nil {
			t.Fatalf("WritePendingImage(keyB): %v", err)
		}
		// Unrelated files in a key directory and an emptied slug dir must not be
		// mistaken for pending markers.
		seedFile(t, filepath.Join(KeyDir(keyA), "state.yaml"), []byte("home_volume: vol\n"))
		seedFile(t, filepath.Join(KeyDir(keyA), "other.yaml"), []byte("x: y\n"))
		emptiedSlugDir := filepath.Join(configpaths.Get().UserStateDir(), "emptied-aBc1234D")
		if err := os.MkdirAll(emptiedSlugDir, 0o700); err != nil {
			t.Fatalf("mkdir emptied slug dir: %v", err)
		}
		if err := os.RemoveAll(emptiedSlugDir); err != nil {
			t.Fatalf("remove emptied slug dir: %v", err)
		}

		got, err := PendingImages()
		if err != nil {
			t.Fatalf("PendingImages: %v", err)
		}
		if len(got) != 2 {
			t.Fatalf("PendingImages() returned %d markers, want 2: %+v", len(got), got)
		}
		gotA, ok := got[keyA]
		if !ok {
			t.Fatalf("PendingImages() missing key %+v", keyA)
		}
		if gotA.Status != pendingA.Status ||
			gotA.SourceSignature != pendingA.SourceSignature ||
			gotA.Trigger != pendingA.Trigger ||
			!gotA.CreatedAt.Equal(pendingA.CreatedAt) {
			t.Errorf("marker for %+v = %+v, want %+v", keyA, gotA, pendingA)
		}
		gotB, ok := got[keyB]
		if !ok {
			t.Fatalf("PendingImages() missing key %+v", keyB)
		}
		if gotB.Status != pendingB.Status ||
			gotB.Ref != pendingB.Ref ||
			!gotB.CreatedAt.Equal(pendingB.CreatedAt) {
			t.Errorf("marker for %+v = %+v, want %+v", keyB, gotB, pendingB)
		}
	})

	t.Run("fails closed on corrupt marker", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)

		k := Key{Slug: "corrupt-aBc1234D", Agent: "opencode"}
		seedFile(t, PendingImagePath(k), []byte("status: [\n"))
		if _, err := PendingImages(); err == nil {
			t.Fatal("PendingImages() error = nil, want a parse error for a corrupt marker")
		}
	})

	t.Run("fails closed on unreadable marker", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)

		k := Key{Slug: "unreadable-aBc1234D", Agent: "opencode"}
		if err := os.MkdirAll(PendingImagePath(k), 0o700); err != nil {
			t.Fatalf("mkdir marker path: %v", err)
		}
		if _, err := PendingImages(); err == nil {
			t.Fatal("PendingImages() error = nil, want an unreadable-marker error")
		}
	})

	t.Run("missing state root is an empty map", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)

		if err := os.RemoveAll(configpaths.Get().UserStateDir()); err != nil {
			t.Fatalf("remove state root: %v", err)
		}
		got, err := PendingImages()
		if err != nil {
			t.Fatalf("PendingImages: %v", err)
		}
		if got == nil {
			t.Error("PendingImages() = nil, want an empty map")
		}
		if len(got) != 0 {
			t.Errorf("PendingImages() = %+v, want empty", got)
		}
	})
}

func TestUpdatePendingImagePreservesFieldsAndRejectsMissing(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	k := Key{Slug: "proj-aBc1234D", Agent: "opencode"}
	createdAt := time.Date(2026, 12, 19, 10, 11, 12, 0, time.UTC)
	original := PendingImage{
		Status:          PendingImageStatusBuilding,
		SourceSignature: "sha256:source",
		Trigger:         "agent-version",
		AgentVersion:    "1.2.3",
		CreatedAt:       createdAt,
	}
	if err := WritePendingImage(k, original); err != nil {
		t.Fatalf("WritePendingImage: %v", err)
	}

	if err := UpdatePendingImage(k, func(p *PendingImage) error {
		p.Status = PendingImageStatusBuilt
		p.Digest = "sha256:digest"
		p.Ref = "proj-aBc1234D:opencode.9f2c1a7b4d6e0f31"
		return nil
	}); err != nil {
		t.Fatalf("UpdatePendingImage: %v", err)
	}
	updated, err := ReadPendingImage(k)
	if err != nil {
		t.Fatalf("ReadPendingImage after update: %v", err)
	}
	if updated.Status != PendingImageStatusBuilt || updated.Digest != "sha256:digest" ||
		updated.Ref != "proj-aBc1234D:opencode.9f2c1a7b4d6e0f31" {
		t.Errorf("updated fields = %+v, want status/digest/ref changed", updated)
	}
	if updated.SourceSignature != original.SourceSignature ||
		updated.Trigger != original.Trigger ||
		updated.AgentVersion != original.AgentVersion ||
		!updated.CreatedAt.Equal(original.CreatedAt) {
		t.Errorf("UpdatePendingImage dropped fields: got %+v, want preserved %+v", updated, original)
	}

	mutateErr := errors.New("mutate boom")
	if err := UpdatePendingImage(k, func(p *PendingImage) error {
		p.Status = PendingImageStatusLoaded
		return mutateErr
	}); !errors.Is(err, mutateErr) {
		t.Errorf("UpdatePendingImage error = %v, want %v", err, mutateErr)
	}
	afterFailedUpdate, err := ReadPendingImage(k)
	if err != nil {
		t.Fatalf("ReadPendingImage after failed mutate: %v", err)
	}
	if !pendingImagesEqual(afterFailedUpdate, updated) {
		t.Errorf("failed mutate rewrote marker: got %+v, want %+v", afterFailedUpdate, updated)
	}

	release, _, err := lockHomeState(k, true)
	if err != nil {
		t.Fatalf("lockHomeState: %v", err)
	}
	lockErr := UpdatePendingImage(k, func(*PendingImage) error { return nil })
	release()
	if lockErr == nil || !strings.Contains(lockErr.Error(), "already held") {
		t.Errorf("UpdatePendingImage while home lock held error = %v, want already-held", lockErr)
	}

	missing := Key{Slug: "missing-aBc1234D", Agent: "opencode"}
	if err := UpdatePendingImage(missing, func(p *PendingImage) error {
		p.Status = PendingImageStatusBuilt
		return nil
	}); !errors.Is(err, ErrPendingImageNotFound) {
		t.Errorf("UpdatePendingImage(missing) error = %v, want ErrPendingImageNotFound", err)
	}
	if _, err := os.Stat(PendingImagePath(missing)); !os.IsNotExist(err) {
		t.Errorf("UpdatePendingImage(missing) created marker file: stat err = %v", err)
	}
}

func TestPendingImageDoesNotChangeHomeStateSchema(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	k := Key{Slug: "proj-aBc1234D", Agent: "opencode"}
	createdAt := time.Date(2026, 12, 19, 10, 11, 12, 0, time.UTC)
	pending := PendingImage{
		Status:          PendingImageStatusBuilt,
		SourceSignature: "sha256:source",
		Trigger:         "agent-version",
		AgentVersion:    "1.2.3",
		Digest:          "sha256:digest",
		Ref:             "proj-aBc1234D:opencode.9f2c1a7b4d6e0f31",
		CreatedAt:       createdAt,
	}
	if err := WritePendingImage(k, pending); err != nil {
		t.Fatalf("WritePendingImage: %v", err)
	}

	homeState := HomeState{
		HomeVolume:   "vol-1",
		ImageDigest:  "sha256:image",
		AgentVersion: "1.2.3",
	}
	if err := writeState(k, homeState); err != nil {
		t.Fatalf("writeState: %v", err)
	}
	gotState, err := ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if gotState.HomeVolume != homeState.HomeVolume ||
		gotState.ImageDigest != homeState.ImageDigest ||
		gotState.AgentVersion != homeState.AgentVersion {
		t.Errorf("ReadState = %+v, want %+v", gotState, homeState)
	}
	assertFileSchema(t, stateFile(k), HomeStateSchema)

	gotPending, err := ReadPendingImage(k)
	if err != nil {
		t.Fatalf("ReadPendingImage after state write: %v", err)
	}
	if !pendingImagesEqual(gotPending, pending) {
		t.Errorf("pending marker changed by HomeState write: got %+v, want %+v", gotPending, pending)
	}
}

func pendingImagesEqual(a, b PendingImage) bool {
	return a.Status == b.Status &&
		a.SourceSignature == b.SourceSignature &&
		a.Trigger == b.Trigger &&
		a.AgentVersion == b.AgentVersion &&
		a.Digest == b.Digest &&
		a.Ref == b.Ref &&
		a.CreatedAt.Equal(b.CreatedAt)
}
