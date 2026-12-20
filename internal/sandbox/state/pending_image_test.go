package state

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"go.yaml.in/yaml/v4"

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
	if lockErr == nil {
		t.Error("UpdatePendingImage while home lock held error = nil, want a lock error")
	}
	if afterLockErr, readErr := ReadPendingImage(k); readErr != nil ||
		!pendingImagesEqual(afterLockErr, updated) {
		t.Errorf("UpdatePendingImage while home lock held changed marker: got %+v, err %v; want %+v",
			afterLockErr, readErr, updated)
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

func TestClearPendingImageReleasingOffered(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	k := Key{Slug: "proj-aBc1234D", Agent: "opencode"}
	if err := WithHomeState(k, func(hs *HomeState, _ bool) (bool, error) {
		hs.OfferedVersions = []string{"1.5.0", "2.0.0"}
		return true, nil
	}); err != nil {
		t.Fatalf("seed HomeState: %v", err)
	}
	pending := PendingImage{
		Status:       PendingImageStatusBuilding,
		Trigger:      PendingImageTriggerUpgrade,
		AgentVersion: "2.0.0",
		CreatedAt:    time.Date(2026, 12, 19, 10, 11, 12, 0, time.UTC),
	}
	if err := WritePendingImage(k, pending); err != nil {
		t.Fatalf("WritePendingImage: %v", err)
	}

	if err := ClearPendingImageReleasingOffered(k); err != nil {
		t.Fatalf("ClearPendingImageReleasingOffered: %v", err)
	}
	if _, err := ReadPendingImage(k); !errors.Is(err, ErrPendingImageNotFound) {
		t.Errorf("ReadPendingImage after clear error = %v, want ErrPendingImageNotFound", err)
	}
	hs, err := ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.Offered("2.0.0") {
		t.Errorf("OfferedVersions = %v, want the building upgrade claim released", hs.OfferedVersions)
	}
	if !hs.Offered("1.5.0") {
		t.Errorf("OfferedVersions = %v, want the unrelated 1.5.0 claim preserved", hs.OfferedVersions)
	}

	if err := ClearPendingImageReleasingOffered(k); err != nil {
		t.Errorf("ClearPendingImageReleasingOffered(missing) error = %v, want no-op", err)
	}
}

func TestClearPendingImageReleasingOfferedKeepsClaimForCompletedBuild(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	k := Key{Slug: "proj-aBc1234D", Agent: "opencode"}
	if err := WithHomeState(k, func(hs *HomeState, _ bool) (bool, error) {
		hs.OfferedVersions = []string{"2.0.0"}
		return true, nil
	}); err != nil {
		t.Fatalf("seed HomeState: %v", err)
	}
	if err := WritePendingImage(k, PendingImage{
		Status:       PendingImageStatusBuilt,
		Trigger:      PendingImageTriggerUpgrade,
		AgentVersion: "2.0.0",
		CreatedAt:    time.Date(2026, 12, 19, 10, 11, 12, 0, time.UTC),
	}); err != nil {
		t.Fatalf("WritePendingImage: %v", err)
	}

	if err := ClearPendingImageReleasingOffered(k); err != nil {
		t.Fatalf("ClearPendingImageReleasingOffered: %v", err)
	}
	hs, err := ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if !hs.Offered("2.0.0") {
		t.Errorf("OfferedVersions = %v, want completed build claim preserved", hs.OfferedVersions)
	}
}

func TestPendingImageWriteValidatesExistingMarker(t *testing.T) {
	t.Run("unsupported schema marker is not replaced", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := Key{Slug: "proj-aBc1234D", Agent: "opencode"}
		original := []byte("schema: 2\nstatus: building\n")
		seedFile(t, PendingImagePath(k), original)
		err := WritePendingImage(k, PendingImage{Status: PendingImageStatusBuilt})
		if !errors.Is(err, ErrStateSchemaUnsupported) {
			t.Fatalf("WritePendingImage error = %v, want ErrStateSchemaUnsupported", err)
		}
		got, readErr := os.ReadFile(PendingImagePath(k))
		if readErr != nil {
			t.Fatal(readErr)
		}
		if string(got) != string(original) {
			t.Errorf("marker = %q, want the unsupported marker preserved", got)
		}
	})

	t.Run("unparsable marker is not replaced", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := Key{Slug: "proj-aBc1234D", Agent: "opencode"}
		original := []byte("schema: 1\nstatus: [\n")
		seedFile(t, PendingImagePath(k), original)
		err := WritePendingImage(k, PendingImage{Status: PendingImageStatusBuilt})
		if !errors.Is(err, ErrStateUnparsable) {
			t.Fatalf("WritePendingImage error = %v, want ErrStateUnparsable", err)
		}
		got, readErr := os.ReadFile(PendingImagePath(k))
		if readErr != nil {
			t.Fatal(readErr)
		}
		if string(got) != string(original) {
			t.Errorf("marker = %q, want the unparsable marker preserved", got)
		}
	})
}

func TestClearPendingImageReleasingOfferedSkipsNonUpgradeAndEmptyVersion(t *testing.T) {
	t.Run("building stale marker keeps offered claim", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := Key{Slug: "proj-aBc1234D", Agent: "opencode"}
		if err := WithHomeState(k, func(hs *HomeState, _ bool) (bool, error) {
			hs.OfferedVersions = []string{"2.0.0"}
			return true, nil
		}); err != nil {
			t.Fatalf("seed HomeState: %v", err)
		}
		if err := WritePendingImage(k, PendingImage{
			Status: PendingImageStatusBuilding, Trigger: PendingImageTriggerStale,
			AgentVersion: "2.0.0", CreatedAt: time.Now(),
		}); err != nil {
			t.Fatalf("WritePendingImage: %v", err)
		}
		if err := ClearPendingImageReleasingOffered(k); err != nil {
			t.Fatalf("ClearPendingImageReleasingOffered: %v", err)
		}
		hs, err := ReadState(k)
		if err != nil {
			t.Fatal(err)
		}
		if !hs.Offered("2.0.0") {
			t.Errorf("OfferedVersions = %v, want stale marker to leave the claim untouched", hs.OfferedVersions)
		}
		if _, err := ReadPendingImage(k); !errors.Is(err, ErrPendingImageNotFound) {
			t.Errorf("ReadPendingImage = %v, want marker cleared", err)
		}
	})

	t.Run("building upgrade marker without version clears without reading state", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := Key{Slug: "proj-aBc1234D", Agent: "opencode"}
		seedFile(t, stateFile(k), []byte("schema: 1\nhome_volume: [\n"))
		if err := WritePendingImage(k, PendingImage{
			Status: PendingImageStatusBuilding, Trigger: PendingImageTriggerUpgrade,
			CreatedAt: time.Now(),
		}); err != nil {
			t.Fatalf("WritePendingImage: %v", err)
		}
		if err := ClearPendingImageReleasingOffered(k); err != nil {
			t.Fatalf("ClearPendingImageReleasingOffered: %v, want marker cleared without touching state", err)
		}
		if _, err := ReadPendingImage(k); !errors.Is(err, ErrPendingImageNotFound) {
			t.Errorf("ReadPendingImage = %v, want marker cleared", err)
		}
	})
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

func TestPendingImageWriteUsesVersionedEnvelope(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "proj-aBc1234D", Agent: "opencode"}
	if err := WritePendingImage(k, PendingImage{Status: PendingImageStatusBuilding}); err != nil {
		t.Fatalf("WritePendingImage: %v", err)
	}
	data, err := os.ReadFile(PendingImagePath(k))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	var document struct {
		Schema int `yaml:"schema"`
	}
	if err := yaml.Unmarshal(data, &document); err != nil {
		t.Fatalf("yaml.Unmarshal: %v", err)
	}
	if document.Schema != 1 {
		t.Errorf("pending marker schema = %d, want 1", document.Schema)
	}
	if pendingImageSchema != 1 {
		t.Errorf("pendingImageSchema = %d, want 1", pendingImageSchema)
	}
}

func TestPendingImageWriteAndClearFailurePaths(t *testing.T) {
	t.Run("write rejects relative state root", func(t *testing.T) {
		withRelativeStateRoot(t)
		if err := WritePendingImage(testKey(), PendingImage{}); err == nil {
			t.Error("WritePendingImage with relative root = nil, want rejection")
		}
	})
	t.Run("locked write rejects relative state root", func(t *testing.T) {
		withRelativeStateRoot(t)
		if err := writePendingImageLocked(testKey(), PendingImage{}); err == nil {
			t.Error("writePendingImageLocked with relative root = nil, want rejection")
		}
	})
	t.Run("write wraps marshal failure", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		marshalErr := errors.New("marshal boom")
		orig := marshalPendingImage
		marshalPendingImage = func(any) ([]byte, error) { return nil, marshalErr }
		t.Cleanup(func() { marshalPendingImage = orig })

		err := WritePendingImage(testKey(), PendingImage{})
		if !errors.Is(err, marshalErr) {
			t.Fatalf("WritePendingImage error = %v, want %v", err, marshalErr)
		}
	})
	t.Run("write wraps atomic write failure", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		writeErr := errors.New("write boom")
		restore := OverrideStateWriteForTest(func(string, []byte) error { return writeErr })
		defer restore()

		err := WritePendingImage(testKey(), PendingImage{})
		if !errors.Is(err, writeErr) {
			t.Fatalf("WritePendingImage error = %v, want %v", err, writeErr)
		}
	})
	t.Run("clear rejects relative state root", func(t *testing.T) {
		withRelativeStateRoot(t)
		if err := ClearPendingImage(testKey()); err == nil {
			t.Error("ClearPendingImage with relative root = nil, want rejection")
		}
	})
	t.Run("locked clear rejects relative state root", func(t *testing.T) {
		withRelativeStateRoot(t)
		if err := clearPendingImageLocked(testKey()); err == nil {
			t.Error("clearPendingImageLocked with relative root = nil, want rejection")
		}
	})
	t.Run("clear propagates unreadable marker", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := Key{Slug: "unreadable-aBc1234D", Agent: "opencode"}
		if err := os.MkdirAll(PendingImagePath(k), 0o700); err != nil {
			t.Fatalf("mkdir marker path: %v", err)
		}
		err := ClearPendingImage(k)
		if err == nil || !errors.Is(err, syscall.EISDIR) {
			t.Fatalf("ClearPendingImage error = %v, want EISDIR cause", err)
		}
	})
	t.Run("locked clear tolerates missing marker", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		if err := clearPendingImageLocked(testKey()); err != nil {
			t.Fatalf("clearPendingImageLocked(missing) error = %v, want no-op", err)
		}
	})
	t.Run("clear wraps non-not-found removal failure", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		if err := WritePendingImage(testKey(), PendingImage{}); err != nil {
			t.Fatalf("WritePendingImage: %v", err)
		}
		removeErr := errors.New("remove boom")
		restore := OverridePendingImageRemoveForTest(func(string) error { return removeErr })
		defer restore()

		err := ClearPendingImage(testKey())
		if !errors.Is(err, removeErr) {
			t.Fatalf("ClearPendingImage error = %v, want %v", err, removeErr)
		}
	})
}

func TestReadPendingImageFailurePaths(t *testing.T) {
	t.Run("unreadable path wraps cause", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := Key{Slug: "dir-aBc1234D", Agent: "opencode"}
		if err := os.MkdirAll(PendingImagePath(k), 0o700); err != nil {
			t.Fatalf("mkdir marker path: %v", err)
		}
		_, err := ReadPendingImage(k)
		if err == nil || !errors.Is(err, syscall.EISDIR) {
			t.Fatalf("ReadPendingImage error = %v, want EISDIR cause", err)
		}
	})
	t.Run("unsupported schema fails parse", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := Key{Slug: "schema-aBc1234D", Agent: "opencode"}
		seedFile(t, PendingImagePath(k), []byte("schema: 99\nstatus: building\n"))
		_, err := ReadPendingImage(k)
		if err == nil || !errors.Is(err, ErrStateSchemaUnsupported) {
			t.Fatalf("ReadPendingImage error = %v, want ErrStateSchemaUnsupported", err)
		}
	})
	t.Run("corrupt yaml wraps ErrStateUnparsable", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := Key{Slug: "corrupt-aBc1234D", Agent: "opencode"}
		seedFile(t, PendingImagePath(k), []byte("schema: 1\nstatus: [\n"))
		_, err := ReadPendingImage(k)
		if err == nil || !errors.Is(err, ErrStateUnparsable) {
			t.Fatalf("ReadPendingImage error = %v, want ErrStateUnparsable", err)
		}
	})
	t.Run("valid envelope with invalid field type wraps ErrStateUnparsable", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := Key{Slug: "badfield-aBc1234D", Agent: "opencode"}
		seedFile(t, PendingImagePath(k), []byte("schema: 1\ncreated_at: [1, 2]\n"))
		_, err := ReadPendingImage(k)
		if err == nil || !errors.Is(err, ErrStateUnparsable) {
			t.Fatalf("ReadPendingImage error = %v, want ErrStateUnparsable from field decode", err)
		}
		if _, ok := errors.AsType[*yaml.LoadErrors](err); !ok {
			t.Errorf("ReadPendingImage error = %v, want it to wrap the yaml decode error for errors.AsType", err)
		}
	})
}

func TestPendingImagesRootErrorsAndLegacyKey(t *testing.T) {
	t.Run("relative root rejected", func(t *testing.T) {
		withRelativeStateRoot(t)
		if _, err := PendingImages(); err == nil {
			t.Fatal("PendingImages with relative root error = nil, want rejection")
		}
	})
	t.Run("missing root via stat returns empty map", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := Key{Slug: "hidden-aBc1234D", Agent: "opencode"}
		seedFile(t, PendingImagePath(key), []byte("schema: 1\nstatus: built\n"))
		orig := statPendingImageRoot
		statPendingImageRoot = func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
		t.Cleanup(func() { statPendingImageRoot = orig })

		got, err := PendingImages()
		if err != nil {
			t.Fatalf("PendingImages: %v", err)
		}
		if got == nil || len(got) != 0 {
			t.Errorf("PendingImages = %#v, want empty non-nil map for a missing root", got)
		}
	})
	t.Run("stat error other than not-exist is returned", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		statErr := errors.New("stat boom")
		orig := statPendingImageRoot
		statPendingImageRoot = func(string) (os.FileInfo, error) { return nil, statErr }
		t.Cleanup(func() { statPendingImageRoot = orig })

		if _, err := PendingImages(); !errors.Is(err, statErr) {
			t.Fatalf("PendingImages error = %v, want %v", err, statErr)
		}
	})
	t.Run("walk error is wrapped", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		walkErr := errors.New("walk boom")
		orig := walkPendingImageRoot
		walkPendingImageRoot = func(string, fs.WalkDirFunc) error { return walkErr }
		t.Cleanup(func() { walkPendingImageRoot = orig })

		if _, err := PendingImages(); !errors.Is(err, walkErr) {
			t.Fatalf("PendingImages error = %v, want %v", err, walkErr)
		}
	})
	t.Run("walk callback propagates walk error", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		root := t.TempDir()
		walkErr := errors.New("walk callback boom")
		origStat, origWalk := statPendingImageRoot, walkPendingImageRoot
		statPendingImageRoot = func(string) (os.FileInfo, error) { return os.Stat(root) }
		walkPendingImageRoot = func(root string, fn fs.WalkDirFunc) error {
			return fn(root, nil, walkErr)
		}
		t.Cleanup(func() { statPendingImageRoot, walkPendingImageRoot = origStat, origWalk })

		if _, err := PendingImages(); !errors.Is(err, walkErr) {
			t.Fatalf("PendingImages error = %v, want %v", err, walkErr)
		}
	})
	t.Run("marker without key or too deep fails closed", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		root := configpaths.Get().UserStateDir()
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatalf("mkdir root: %v", err)
		}
		seedFile(t, filepath.Join(root, "pending-image.yaml"), []byte("schema: 1\nstatus: building\n"))
		if _, err := PendingImages(); err == nil || !strings.Contains(err.Error(), "no project key") {
			t.Fatalf("PendingImages root marker error = %v, want no-project-key", err)
		}
		if err := os.Remove(filepath.Join(root, "pending-image.yaml")); err != nil {
			t.Fatal(err)
		}
		deep := filepath.Join(root, "a", "b", "c", "pending-image.yaml")
		seedFile(t, deep, []byte("schema: 1\nstatus: building\n"))
		if _, err := PendingImages(); err == nil || !strings.Contains(err.Error(), "not under a key directory") {
			t.Fatalf("PendingImages deep marker error = %v, want not-under-key", err)
		}
	})
	t.Run("legacy agentless marker maps to empty agent key", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		legacy := Key{Slug: "legacy-aBc1234D", Agent: ""}
		seedFile(t, PendingImagePath(legacy), []byte("schema: 1\nstatus: built\ncreated_at: 2026-12-19T09:00:00Z\n"))
		got, err := PendingImages()
		if err != nil {
			t.Fatalf("PendingImages: %v", err)
		}
		if _, ok := got[legacy]; !ok || len(got) != 1 {
			t.Fatalf("PendingImages = %+v, want legacy key %+v", got, legacy)
		}
	})
	t.Run("pendingImageKeyForPath direct errors", func(t *testing.T) {
		_, err := pendingImageKeyForPath("/abs/root", "relative/path/pending-image.yaml")
		if err == nil || !strings.Contains(err.Error(), "locate pending image marker") {
			t.Errorf("relative marker path error = %v, want locate error", err)
		}
	})
}

func TestPendingImagesFollowsSymlinkedStateRoot(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	root := configpaths.Get().UserStateDir()
	realRoot := filepath.Join(t.TempDir(), "real-state")
	if err := os.MkdirAll(realRoot, 0o700); err != nil {
		t.Fatalf("mkdir real state root: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(root), 0o700); err != nil {
		t.Fatalf("mkdir state parent: %v", err)
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatalf("remove state root: %v", err)
	}
	if err := os.Symlink(realRoot, root); err != nil {
		t.Fatalf("symlink state root: %v", err)
	}
	key := Key{Slug: "linked-aBc1234D", Agent: "opencode"}
	if err := WritePendingImage(key, PendingImage{
		Status: PendingImageStatusBuilt, Ref: "linked:ref", CreatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("WritePendingImage: %v", err)
	}
	got, err := PendingImages()
	if err != nil {
		t.Fatalf("PendingImages: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("PendingImages() = %+v, want the marker under the symlinked root", got)
	}
	if _, ok := got[key]; !ok {
		t.Errorf("PendingImages() keys = %v, want %+v", got, key)
	}
}

func TestPendingImagesSkipsMarkerRemovedDuringEnumeration(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := Key{Slug: "removed-aBc1234D", Agent: "opencode"}
	if err := WritePendingImage(key, PendingImage{
		Status: PendingImageStatusBuilt, CreatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("WritePendingImage: %v", err)
	}
	path := PendingImagePath(key)
	entryDir := filepath.Dir(path)
	orig := walkPendingImageRoot
	walkPendingImageRoot = func(root string, fn fs.WalkDirFunc) error {
		entries, err := os.ReadDir(entryDir)
		if err != nil {
			return err
		}
		var entry fs.DirEntry
		for _, candidate := range entries {
			if candidate.Name() == pendingImageFileName {
				entry = candidate
				break
			}
		}
		if entry == nil {
			return errors.New("marker entry not found")
		}
		if err := os.Remove(path); err != nil {
			return err
		}
		return fn(path, entry, nil)
	}
	t.Cleanup(func() { walkPendingImageRoot = orig })

	got, err := PendingImages()
	if err != nil {
		t.Fatalf("PendingImages: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("PendingImages() = %+v, want empty after marker removal", got)
	}
}

func TestClearPendingImageReleasingOfferedFailurePaths(t *testing.T) {
	t.Run("read error fails closed", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := Key{Slug: "proj-aBc1234D", Agent: "opencode"}
		if err := os.MkdirAll(PendingImagePath(k), 0o700); err != nil {
			t.Fatalf("mkdir marker path: %v", err)
		}
		err := ClearPendingImageReleasingOffered(k)
		if err == nil || !errors.Is(err, syscall.EISDIR) {
			t.Fatalf("ClearPendingImageReleasingOffered error = %v, want EISDIR cause", err)
		}
	})

	t.Run("offered release failure preserves marker", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := Key{Slug: "proj-aBc1234D", Agent: "opencode"}
		if err := WithHomeState(k, func(hs *HomeState, _ bool) (bool, error) {
			hs.OfferedVersions = []string{"2.0.0"}
			return true, nil
		}); err != nil {
			t.Fatalf("seed HomeState: %v", err)
		}
		if err := WritePendingImage(k, PendingImage{
			Status: PendingImageStatusBuilding, Trigger: PendingImageTriggerUpgrade,
			AgentVersion: "2.0.0", CreatedAt: time.Now(),
		}); err != nil {
			t.Fatalf("WritePendingImage: %v", err)
		}
		writeErr := errors.New("write boom")
		restore := OverrideStateWriteForTest(func(string, []byte) error { return writeErr })
		defer restore()

		if err := ClearPendingImageReleasingOffered(k); !errors.Is(err, writeErr) {
			t.Fatalf("ClearPendingImageReleasingOffered error = %v, want %v", err, writeErr)
		}
		if _, err := ReadPendingImage(k); err != nil {
			t.Errorf("ReadPendingImage error = %v, want marker preserved after failed claim release", err)
		}
	})
}

func TestPendingImagesSymlinkResolutionFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if err := os.MkdirAll(stateRoot(), 0o700); err != nil {
		t.Fatalf("mkdir state root: %v", err)
	}
	linkErr := errors.New("symlink boom")
	orig := evalPendingImageSymlink
	evalPendingImageSymlink = func(string) (string, error) { return "", linkErr }
	t.Cleanup(func() { evalPendingImageSymlink = orig })

	if _, err := PendingImages(); !errors.Is(err, linkErr) {
		t.Fatalf("PendingImages error = %v, want %v", err, linkErr)
	}
}

func TestPendingImageLiveAt(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name    string
		pending PendingImage
		age     time.Duration
		want    bool
	}{
		{name: "zero age is expired", pending: PendingImage{CreatedAt: now}, age: 0, want: false},
		{name: "negative age is expired", pending: PendingImage{CreatedAt: now}, age: -time.Second, want: false},
		{
			name:    "zero age with future timestamp is expired",
			pending: PendingImage{CreatedAt: now.Add(time.Hour)},
			age:     0,
			want:    false,
		},
		{
			name:    "one unit age with future timestamp is live",
			pending: PendingImage{CreatedAt: now.Add(time.Hour)},
			age:     time.Nanosecond,
			want:    true,
		},
		{name: "zero timestamp is expired", pending: PendingImage{}, age: time.Hour, want: false},
		{name: "fresh timestamp is live", pending: PendingImage{CreatedAt: now}, age: time.Hour, want: true},
		{
			name:    "timestamp exactly at age is expired",
			pending: PendingImage{CreatedAt: now.Add(-time.Hour)},
			age:     time.Hour,
			want:    false,
		},
		{
			name:    "old timestamp is expired",
			pending: PendingImage{CreatedAt: now.Add(-2 * time.Hour)},
			age:     time.Hour,
			want:    false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.pending.LiveAt(now, tc.age); got != tc.want {
				t.Errorf("LiveAt(%+v, %v, %v) = %v, want %v", tc.pending, now, tc.age, got, tc.want)
			}
		})
	}
}

func TestClearExpiredPendingImage(t *testing.T) {
	t.Run("clears expired marker and preserves fresh replacement", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := Key{Slug: "proj-aBc1234D", Agent: "opencode"}
		now := time.Now()
		if err := WritePendingImage(k, PendingImage{
			Status: PendingImageStatusBuilt, CreatedAt: now.Add(-2 * time.Hour),
		}); err != nil {
			t.Fatalf("WritePendingImage: %v", err)
		}
		if err := ClearExpiredPendingImage(k, now, time.Hour); err != nil {
			t.Fatalf("ClearExpiredPendingImage: %v", err)
		}
		if _, err := ReadPendingImage(k); !errors.Is(err, ErrPendingImageNotFound) {
			t.Errorf("ReadPendingImage = %v, want expired marker cleared", err)
		}

		replacement := PendingImage{Status: PendingImageStatusBuilt, Ref: "fresh-ref", CreatedAt: now}
		if err := WritePendingImage(k, replacement); err != nil {
			t.Fatalf("WritePendingImage replacement: %v", err)
		}
		if err := ClearExpiredPendingImage(k, now, time.Hour); err != nil {
			t.Fatalf("ClearExpiredPendingImage(replacement): %v", err)
		}
		got, err := ReadPendingImage(k)
		if err != nil || got.Status != replacement.Status || got.Ref != replacement.Ref ||
			!got.CreatedAt.Equal(replacement.CreatedAt) {
			t.Errorf("ReadPendingImage = (%+v, %v), want fresh replacement preserved", got, err)
		}
	})

	t.Run("expired building upgrade releases only its own claim", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := Key{Slug: "proj-aBc1234D", Agent: "opencode"}
		now := time.Now()
		if err := WithHomeState(k, func(hs *HomeState, _ bool) (bool, error) {
			hs.OfferedVersions = []string{"1.5.0", "2.0.0"}
			return true, nil
		}); err != nil {
			t.Fatalf("seed HomeState: %v", err)
		}
		if err := WritePendingImage(k, PendingImage{
			Status: PendingImageStatusBuilding, Trigger: PendingImageTriggerUpgrade,
			AgentVersion: "2.0.0", CreatedAt: now.Add(-2 * time.Hour),
		}); err != nil {
			t.Fatalf("WritePendingImage: %v", err)
		}
		if err := ClearExpiredPendingImage(k, now, time.Hour); err != nil {
			t.Fatalf("ClearExpiredPendingImage: %v", err)
		}
		hs, err := ReadState(k)
		if err != nil {
			t.Fatalf("ReadState: %v", err)
		}
		if hs.Offered("2.0.0") || !hs.Offered("1.5.0") {
			t.Errorf("OfferedVersions = %v, want 2.0.0 released and 1.5.0 kept", hs.OfferedVersions)
		}
		if _, err := ReadPendingImage(k); !errors.Is(err, ErrPendingImageNotFound) {
			t.Errorf("ReadPendingImage = %v, want marker cleared", err)
		}
	})

	t.Run("unreadable marker fails closed", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := Key{Slug: "proj-aBc1234D", Agent: "opencode"}
		if err := os.MkdirAll(PendingImagePath(k), 0o700); err != nil {
			t.Fatalf("mkdir marker path: %v", err)
		}
		err := ClearExpiredPendingImage(k, time.Now(), time.Hour)
		if err == nil || !errors.Is(err, syscall.EISDIR) {
			t.Fatalf("ClearExpiredPendingImage error = %v, want EISDIR cause", err)
		}
	})

	t.Run("offered release failure preserves expired marker", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := Key{Slug: "proj-aBc1234D", Agent: "opencode"}
		now := time.Now()
		if err := WithHomeState(k, func(hs *HomeState, _ bool) (bool, error) {
			hs.OfferedVersions = []string{"2.0.0"}
			return true, nil
		}); err != nil {
			t.Fatalf("seed HomeState: %v", err)
		}
		if err := WritePendingImage(k, PendingImage{
			Status: PendingImageStatusBuilding, Trigger: PendingImageTriggerUpgrade,
			AgentVersion: "2.0.0", CreatedAt: now.Add(-2 * time.Hour),
		}); err != nil {
			t.Fatalf("WritePendingImage: %v", err)
		}
		writeErr := errors.New("write boom")
		restore := OverrideStateWriteForTest(func(string, []byte) error { return writeErr })
		defer restore()

		if err := ClearExpiredPendingImage(k, now, time.Hour); !errors.Is(err, writeErr) {
			t.Fatalf("ClearExpiredPendingImage error = %v, want %v", err, writeErr)
		}
		if _, err := ReadPendingImage(k); err != nil {
			t.Errorf("ReadPendingImage error = %v, want marker preserved after failed claim release", err)
		}
	})

	t.Run("missing marker and non-positive age are no-ops", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := Key{Slug: "proj-aBc1234D", Agent: "opencode"}
		if err := ClearExpiredPendingImage(k, time.Now(), time.Hour); err != nil {
			t.Fatalf("ClearExpiredPendingImage(missing): %v", err)
		}
		if err := WritePendingImage(k, PendingImage{
			Status: PendingImageStatusBuilt, CreatedAt: time.Now(),
		}); err != nil {
			t.Fatalf("WritePendingImage: %v", err)
		}
		if err := ClearExpiredPendingImage(k, time.Now(), 0); err != nil {
			t.Fatalf("ClearExpiredPendingImage(zero age): %v", err)
		}
		if _, err := ReadPendingImage(k); !errors.Is(err, ErrPendingImageNotFound) {
			t.Errorf("ReadPendingImage = %v, want zero-age marker cleared", err)
		}
	})
}
