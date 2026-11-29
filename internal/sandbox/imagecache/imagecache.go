// Package imagecache owns the launcher's bookkeeping about the microsandbox
// runtime's image cache: the directory and version marker recording which
// runtime last refreshed the launcher-owned runner images. It is a leaf over
// configpaths so both the image builder and the doctor check can read the marker
// without an import cycle.
package imagecache

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configpaths"
)

// MarkerName names the file recording which microsandbox runtime version last
// refreshed the launcher-owned runner image cache.
const MarkerName = "image-cache.version"

// StateDir returns the directory holding the launcher's bookkeeping about the
// microsandbox runtime home, beside the runtime's own state.
func StateDir() string {
	return filepath.Join(configpaths.MSBHome(), ".agents-sandbox")
}

// MarkerPath returns the path of the image-cache version marker.
func MarkerPath() string {
	return filepath.Join(StateDir(), MarkerName)
}

// Version returns the runtime version recorded in the image-cache marker and
// whether the marker is present. A missing or unreadable marker reports
// ("", false) rather than an error, so a diagnostic caller can report an
// unknown cache without failing.
func Version() (string, bool) {
	data, err := os.ReadFile(MarkerPath())
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(data)), true
}
