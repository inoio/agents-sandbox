package image

import (
	"context"
	"errors"
	"fmt"

	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/image/guestcmd/homemanifest"
)

// HomeManifestPath is where the runner image records the manifest of its home
// directory.
const HomeManifestPath = "/etc/agents-sandbox/home-manifest.json"

// ErrNoHomeManifest reports an image that carries no home manifest, such as one
// built before the manifest existed.
var ErrNoHomeManifest = errors.New("image has no home manifest")

// ErrMalformedHomeManifest reports an image whose home manifest exists but
// cannot be parsed or validated; it fails closed instead of being treated as
// absent.
var ErrMalformedHomeManifest = errors.New("malformed home manifest")

// ReadHomeManifest reads and parses the home manifest from imageRef without
// starting a container. A missing manifest file reports ErrNoHomeManifest; a
// missing image surfaces the container-create failure distinctly; a malformed
// manifest fails closed with ErrMalformedHomeManifest.
func ReadHomeManifest(
	ctx context.Context,
	dclient docker.Client,
	imageRef string,
) (homemanifest.Manifest, error) {
	data, err := dclient.ReadImageFile(ctx, imageRef, HomeManifestPath)
	if err != nil {
		if errors.Is(err, docker.ErrImageNotFound) {
			return homemanifest.Manifest{}, fmt.Errorf("read home manifest from image %s: %w", imageRef, err)
		}
		if docker.IsNotFound(err) {
			return homemanifest.Manifest{}, fmt.Errorf("%w: %s", ErrNoHomeManifest, imageRef)
		}
		return homemanifest.Manifest{}, fmt.Errorf("read home manifest from image %s: %w", imageRef, err)
	}
	manifest, err := homemanifest.Parse(data)
	if err != nil {
		return homemanifest.Manifest{}, fmt.Errorf("%w in image %s: %w", ErrMalformedHomeManifest, imageRef, err)
	}
	return manifest, nil
}
