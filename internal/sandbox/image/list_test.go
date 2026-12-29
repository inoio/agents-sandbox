package image

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
)

func TestListImagesIncludesBothSchemes(t *testing.T) {
	mockClient := &msbtest.MockMsbClient{
		Images: []msb.ImageHandle{
			msbtest.MockImageHandle{
				Reference_:      "agents-sandbox/runner-proj-1mjusbm3wikhb0:opencode-latest",
				ManifestDigest_: "sha256:abc123",
				SizeBytes_:      int64Ptr(1024 * 1024 * 1024),
				CreatedAt_:      time.Date(2026, 8, 17, 10, 42, 36, 0, time.UTC),
			},
			msbtest.MockImageHandle{
				Reference_:      "otherproj-1mjusbm3wikhb0:opencode-latest",
				ManifestDigest_: "sha256:def789",
			},
			msbtest.MockImageHandle{
				Reference_:      "docker.io/library/foo:1",
				ManifestDigest_: "sha256:foreign",
			},
		},
	}
	msbtest.WithMsbMock(t, mockClient)

	result, err := ListImages(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	created := time.Date(2026, 8, 17, 10, 42, 36, 0, time.UTC)
	expected := []Info{
		{
			Reference: "agents-sandbox/runner-proj-1mjusbm3wikhb0:opencode-latest",
			Digest:    "sha256:abc123",
			SizeBytes: int64Ptr(1024 * 1024 * 1024),
			CreatedAt: created,
		},
		{
			Reference: "otherproj-1mjusbm3wikhb0:opencode-latest",
			Digest:    "sha256:def789",
			SizeBytes: nil,
			CreatedAt: time.Time{},
		},
	}
	if len(result) != len(expected) {
		t.Fatalf("expected %d images, got %d (%+v)", len(expected), len(result), result)
	}
	if diff := cmp.Diff(expected, result); diff != "" {
		t.Errorf("ListImages() mismatch\n  got:  %+v\n  want: %+v (-want +got):\n%s", result, expected, diff)
	}
}

// TestListImagesPreservesRawSizes pins that nil, negative, and zero size
// pointers pass through unchanged.
func TestListImagesPreservesRawSizes(t *testing.T) {
	mockClient := &msbtest.MockMsbClient{
		Images: []msb.ImageHandle{
			msbtest.MockImageHandle{Reference_: "nil-1mjusbm3wikhb0:latest", SizeBytes_: nil},
			msbtest.MockImageHandle{Reference_: "negative-1mjusbm3wikhb0:latest", SizeBytes_: int64Ptr(-1)},
			msbtest.MockImageHandle{Reference_: "zero-1mjusbm3wikhb0:latest", SizeBytes_: int64Ptr(0)},
		},
	}
	msbtest.WithMsbMock(t, mockClient)

	result, err := ListImages(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []Info{
		{Reference: "nil-1mjusbm3wikhb0:latest", SizeBytes: nil},
		{Reference: "negative-1mjusbm3wikhb0:latest", SizeBytes: int64Ptr(-1)},
		{Reference: "zero-1mjusbm3wikhb0:latest", SizeBytes: int64Ptr(0)},
	}
	if diff := cmp.Diff(want, result); diff != "" {
		t.Errorf("ListImages() = %+v, want raw sizes preserved %+v (-want +got):\n%s", result, want, diff)
	}
}

func TestListImagesExcludesRepositoryRefs(t *testing.T) {
	mockClient := &msbtest.MockMsbClient{
		Images: []msb.ImageHandle{
			msbtest.MockImageHandle{Reference_: "docker.io/library/foo:1", ManifestDigest_: "sha256:foo"},
			msbtest.MockImageHandle{Reference_: "ghcr.io/acme/app:v2", ManifestDigest_: "sha256:app"},
		},
	}
	msbtest.WithMsbMock(t, mockClient)

	result, err := ListImages(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result) != 0 {
		t.Errorf("expected 0 images, got %+v", result)
	}
}

// TestListImagesOmitsSingleSegmentRefsWithoutHash pins the tightened ownership
// filter: a single-segment reference without the launcher's slug hash (a
// manually loaded image) is not reported, while a hash-bearing runner image is.
func TestListImagesOmitsSingleSegmentRefsWithoutHash(t *testing.T) {
	mockClient := &msbtest.MockMsbClient{
		Images: []msb.ImageHandle{
			msbtest.MockImageHandle{Reference_: "manualimage:opencode-latest", ManifestDigest_: "sha256:manual"},
			msbtest.MockImageHandle{
				Reference_:      "agents-sandbox/runner-manualimage:latest",
				ManifestDigest_: "sha256:legacy-manual",
			},
			msbtest.MockImageHandle{Reference_: "proj-1mjusbm3wikhb0:opencode-latest", ManifestDigest_: "sha256:owned"},
		},
	}
	msbtest.WithMsbMock(t, mockClient)

	result, err := ListImages(context.Background())
	if err != nil {
		t.Fatalf("ListImages() = %v", err)
	}
	want := []Info{{
		Reference: "proj-1mjusbm3wikhb0:opencode-latest",
		Digest:    "sha256:owned",
		SizeBytes: nil,
		CreatedAt: time.Time{},
	}}
	if diff := cmp.Diff(want, result); diff != "" {
		t.Errorf(
			"ListImages() = %+v, want only the hash-bearing runner image %+v (-want +got):\n%s",
			result,
			want,
			diff,
		)
	}
}

func TestListImagesReturnsErrorFromMsB(t *testing.T) {
	wantMsg := "connection refused"
	mockClient := &msbtest.MockMsbClient{
		ListImagesErr: errors.New(wantMsg),
	}
	msbtest.WithMsbMock(t, mockClient)

	_, err := ListImages(context.Background())
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "list images:") {
		t.Errorf("expected error to contain 'list images:', got %v", err)
	}
	if !strings.Contains(err.Error(), wantMsg) {
		t.Errorf("expected error to contain %q, got %v", wantMsg, err)
	}
}

func TestListImagesEmptyReturnsNil(t *testing.T) {
	mockClient := &msbtest.MockMsbClient{}
	msbtest.WithMsbMock(t, mockClient)

	result, err := ListImages(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result != nil {
		t.Errorf("expected nil for empty list, got %+v", result)
	}
}

func int64Ptr(n int64) *int64 { return new(n) }
