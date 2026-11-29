package image

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/hostlock"
)

const (
	// cacheMarkerName names the file recording which microsandbox runtime
	// version last refreshed the launcher-owned runner image cache. It lives
	// beside the runtime's own state under the private microsandbox home, so no
	// launcher state schema changes to carry it.
	cacheMarkerName = "image-cache.version"
	// cacheLockName names the advisory lock that serializes a cache refresh
	// across concurrent sessions.
	//
	//nolint:unused // consumed by the refresh walk landing in the next slice
	cacheLockName = "image-cache.lock"
)

// cacheStateDir returns the directory holding the launcher's bookkeeping about
// the microsandbox runtime home: the image-cache version marker and lock.
func cacheStateDir() string {
	return filepath.Join(configpaths.MSBHome(), ".agents-sandbox")
}

// cacheFresh reports whether the image cache was last refreshed by
// runtimeVersion. A missing marker, unreadable file, or content that does not
// name exactly runtimeVersion is stale, so refresh is the safe default: it
// never reports an error and never trusts what it cannot read.
func cacheFresh(runtimeVersion string) bool {
	data, err := os.ReadFile(markerPath())
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(data)) == runtimeVersion
}

// writeCacheMarker records runtimeVersion as the version that refreshed the
// cache, atomically so a concurrent reader sees either the previous marker or
// the new one.
func writeCacheMarker(runtimeVersion string) error {
	return atomicwrite.WriteFile(markerPath(), []byte(runtimeVersion+"\n"))
}

// acquireCacheLock takes the exclusive image-cache lock, blocking until it is
// held, and returns the function that releases it.
//
//nolint:unused // consumed by the refresh walk landing in the next slice
func acquireCacheLock() (func(), error) {
	return hostlock.AcquireExclusive(cacheStateDir(), cacheLockName)
}

// markerPath returns the path of the image-cache version marker.
func markerPath() string {
	return filepath.Join(cacheStateDir(), cacheMarkerName)
}
