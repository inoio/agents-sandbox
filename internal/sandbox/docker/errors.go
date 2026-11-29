package docker

import cerrdefs "github.com/containerd/errdefs"

// IsNotFound reports whether err is a Docker "not found" error. The moby client
// wraps HTTP 404 responses with containerd's errdefs, so this is the only
// reliable not-found signal; every other error (daemon restarting, permission,
// cancellation) is a transient failure the caller must not treat as absence.
func IsNotFound(err error) bool {
	return cerrdefs.IsNotFound(err)
}
