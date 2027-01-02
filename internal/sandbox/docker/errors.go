package docker

import (
	"errors"

	cerrdefs "github.com/containerd/errdefs"
)

// ErrImageNotFound marks a ReadImageFile failure caused by the image itself
// being absent when the inspection container is created, distinct from a
// missing file inside a present image.
var ErrImageNotFound = errors.New("image not found")

// IsNotFound reports whether err is a Docker "not found" error. The moby client
// wraps HTTP 404 responses with containerd's errdefs, so this is the only
// reliable not-found signal; every other error (daemon restarting, permission,
// cancellation) is a transient failure the caller must not treat as absence.
func IsNotFound(err error) bool {
	return cerrdefs.IsNotFound(err)
}

// IsConflict reports whether err is a Docker "conflict" error (HTTP 409), such
// as refusing to remove an image still used by a container.
func IsConflict(err error) bool {
	return cerrdefs.IsConflict(err)
}
