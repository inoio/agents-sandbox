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

// ReadHomeManifest reads and parses the home manifest from imageRef without
// starting a container. A missing manifest reports ErrNoHomeManifest; a
// malformed manifest fails closed with a parse error.
func ReadHomeManifest(
	ctx context.Context,
	dclient docker.Client,
	imageRef string,
) (homemanifest.Manifest, error) {
	data, err := dclient.ReadImageFile(ctx, imageRef, HomeManifestPath)
	if err != nil {
		if docker.IsNotFound(err) {
			return homemanifest.Manifest{}, fmt.Errorf("%w: %s", ErrNoHomeManifest, imageRef)
		}
		return homemanifest.Manifest{}, fmt.Errorf("read home manifest from image %s: %w", imageRef, err)
	}
	manifest, err := homemanifest.Parse(data)
	if err != nil {
		return homemanifest.Manifest{}, fmt.Errorf("home manifest in image %s: %w", imageRef, err)
	}
	return manifest, nil
}
