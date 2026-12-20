package image

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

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

	size := int64(1024 * 1024 * 1024)
	created := time.Date(2026, 8, 17, 10, 42, 36, 0, time.UTC)
	expected := []Info{
		{
			Reference: "agents-sandbox/runner-proj-1mjusbm3wikhb0:opencode-latest",
			Digest:    "sha256:abc123",
			SizeBytes: &size,
			CreatedAt: created,
		},
		{
			Reference: "otherproj-1mjusbm3wikhb0:opencode-latest",
			Digest:    "sha256:def789",
		},
	}
	if len(result) != len(expected) {
		t.Fatalf("expected %d images, got %d (%+v)", len(expected), len(result), result)
	}
	if !reflect.DeepEqual(result, expected) {
		t.Errorf("ListImages() mismatch\n  got:  %+v\n  want: %+v", result, expected)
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
	}}
	if !reflect.DeepEqual(result, want) {
		t.Errorf("ListImages() = %+v, want only the hash-bearing runner image %+v", result, want)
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

// TestListImagesPreservesRawSizes pins that negative and zero raw sizes pass
// through unchanged instead of being clamped or treated as unknown.
func TestListImagesPreservesRawSizes(t *testing.T) {
	for _, size := range []int64{-1, 0} {
		t.Run("size "+strconv.FormatInt(size, 10), func(t *testing.T) {
			rawSize := size
			mockClient := &msbtest.MockMsbClient{
				Images: []msb.ImageHandle{
					msbtest.MockImageHandle{
						Reference_: "agents-sandbox/runner-proj-1mjusbm3wikhb0:opencode-latest",
						SizeBytes_: &rawSize,
					},
				},
			}
			msbtest.WithMsbMock(t, mockClient)

			result, err := ListImages(context.Background())
			if err != nil {
				t.Fatalf("ListImages() = %v", err)
			}
			if len(result) != 1 || result[0].SizeBytes == nil || *result[0].SizeBytes != size {
				t.Errorf("ListImages() = %+v, want raw SizeBytes %d", result, size)
			}
		})
	}
}

func int64Ptr(n int64) *int64 { return new(n) }
