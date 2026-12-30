package msb

import (
	"os"
	"path/filepath"
	"runtime"

	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/configpaths"
)

// loadFullNative loads an already-materialized SDK library. It is a seam so a
// test can assert the path without dlopening a fake library.
var loadFullNative = msbSdk.LoadFullNative

// libraryOS is runtime.GOOS as a seam so tests cover every filename branch.
var libraryOS = runtime.GOOS

// LoadCachedFFILibrary loads the FFI library already cached in the private
// microsandbox home for the linked SDK version, without extracting or writing
// one. It reports false when no cached library is present or it cannot be
// loaded, so a read-only caller such as shell completion can decline SDK work
// instead of materializing the embedded library.
func LoadCachedFFILibrary() bool {
	path, ok := cachedFFILibraryPath()
	if !ok {
		return false
	}
	return loadFullNative(path) == nil
}

func cachedFFILibraryPath() (string, bool) {
	path := filepath.Join(
		configpaths.MSBHome(),
		"lib",
		"v"+msbSdk.SDKVersion(),
		ffiLibraryFilename(),
	)
	info, err := os.Stat(path)
	if err != nil {
		return "", false
	}
	return path, info.Mode().IsRegular()
}

func ffiLibraryFilename() string {
	switch libraryOS {
	case "darwin":
		return "libmicrosandbox_go_ffi.dylib"
	case "windows":
		return "microsandbox_go_ffi.dll"
	default:
		return "libmicrosandbox_go_ffi.so"
	}
}
