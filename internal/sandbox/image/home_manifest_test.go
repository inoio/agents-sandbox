package image

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/image/guestcmd/homemanifest"
)

func TestHomeManifestPath(t *testing.T) {
	if HomeManifestPath != "/etc/agents-sandbox/home-manifest.json" {
		t.Errorf("HomeManifestPath = %q, want /etc/agents-sandbox/home-manifest.json", HomeManifestPath)
	}
}

func TestReadHomeManifestReturnsParsedManifest(t *testing.T) {
	want := homemanifest.Manifest{
		Version: homemanifest.Version,
		Entries: []homemanifest.Entry{{
			Path:          "config/app.conf",
			Kind:          homemanifest.KindFile,
			Mode:          0o600,
			Size:          3,
			MtimeUnixNano: 123,
			Digest:        strings.Repeat("a", 64),
		}},
	}
	encoded, err := want.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}

	const imageRef = "agents-sandbox/example:latest"
	var gotRef, gotPath string
	client := &dockertest.MockDockerClient{
		ReadImageFileFn: func(_ context.Context, imageRef, path string) ([]byte, error) {
			gotRef, gotPath = imageRef, path
			return encoded, nil
		},
	}

	got, err := ReadHomeManifest(context.Background(), client, imageRef)
	if err != nil {
		t.Fatalf("ReadHomeManifest: %v", err)
	}
	if gotRef != imageRef {
		t.Errorf("ReadImageFile imageRef = %q, want %q", gotRef, imageRef)
	}
	if gotPath != HomeManifestPath {
		t.Errorf("ReadImageFile path = %q, want %q", gotPath, HomeManifestPath)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ReadHomeManifest = %+v, want %+v", got, want)
	}
}

func TestReadHomeManifestMissingFile(t *testing.T) {
	client := &dockertest.MockDockerClient{
		ReadImageFileFn: func(context.Context, string, string) ([]byte, error) {
			return nil, cerrdefs.ErrNotFound.WithMessage("no such file")
		},
	}

	_, err := ReadHomeManifest(context.Background(), client, "agents-sandbox/example:latest")
	if !errors.Is(err, ErrNoHomeManifest) {
		t.Fatalf("ReadHomeManifest error = %v, want ErrNoHomeManifest", err)
	}
}

func TestReadHomeManifestPropagatesReadError(t *testing.T) {
	wantErr := errors.New("daemon unavailable")
	client := &dockertest.MockDockerClient{
		ReadImageFileFn: func(context.Context, string, string) ([]byte, error) {
			return nil, wantErr
		},
	}

	_, err := ReadHomeManifest(context.Background(), client, "agents-sandbox/example:latest")
	if !errors.Is(err, wantErr) {
		t.Fatalf("ReadHomeManifest error = %v, want wrapped %v", err, wantErr)
	}
	if errors.Is(err, ErrNoHomeManifest) {
		t.Errorf("ReadHomeManifest error = %v, must not be ErrNoHomeManifest", err)
	}
}

func TestReadHomeManifestRejectsMalformedDocument(t *testing.T) {
	client := &dockertest.MockDockerClient{
		ReadImageFileFn: func(context.Context, string, string) ([]byte, error) {
			return []byte(`{"v":1,"e":[`), nil
		},
	}

	_, err := ReadHomeManifest(context.Background(), client, "agents-sandbox/example:latest")
	if err == nil {
		t.Fatal("ReadHomeManifest accepted malformed manifest bytes")
	}
	if errors.Is(err, ErrNoHomeManifest) {
		t.Errorf("malformed manifest error = %v, must not be ErrNoHomeManifest", err)
	}
}
