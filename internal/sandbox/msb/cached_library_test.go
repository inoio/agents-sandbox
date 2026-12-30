package msb

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
)

func TestLoadCachedFFILibraryAbsentDoesNotCreateOrLoad(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	called := false
	swapSeam(t, &loadFullNative, func(string) error {
		called = true
		return nil
	})

	if LoadCachedFFILibrary() {
		t.Fatal("LoadCachedFFILibrary() = true, want false with no cached library")
	}
	if called {
		t.Error("loadFullNative was called without a cached library")
	}
	if _, err := os.Stat(filepath.Join(configpaths.MSBHome(), "lib")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("library directory stat error = %v, want not-exist", err)
	}
}

func TestLoadCachedFFILibraryLoadsPrivateHomeCache(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	path := filepath.Join(
		configpaths.MSBHome(),
		"lib",
		"v"+msbSdk.SDKVersion(),
		ffiLibraryFilename(),
	)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create cached library directory: %v", err)
	}
	if err := os.WriteFile(path, []byte("cached"), 0o700); err != nil {
		t.Fatalf("write cached library: %v", err)
	}
	var loaded string
	swapSeam(t, &loadFullNative, func(got string) error {
		loaded = got
		return nil
	})

	if !LoadCachedFFILibrary() {
		t.Fatal("LoadCachedFFILibrary() = false, want true")
	}
	if loaded != path {
		t.Errorf("loaded path = %q, want %q", loaded, path)
	}
}

func TestLoadCachedFFILibraryPropagatesLoadFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	path := filepath.Join(
		configpaths.MSBHome(),
		"lib",
		"v"+msbSdk.SDKVersion(),
		ffiLibraryFilename(),
	)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create cached library directory: %v", err)
	}
	if err := os.WriteFile(path, []byte("broken"), 0o700); err != nil {
		t.Fatalf("write cached library: %v", err)
	}
	swapSeam(t, &loadFullNative, func(string) error {
		return errors.New("load failed")
	})

	if LoadCachedFFILibrary() {
		t.Fatal("LoadCachedFFILibrary() = true, want false when loading fails")
	}
}

func TestLoadCachedFFILibraryRejectsNonRegularCachePath(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	path := filepath.Join(
		configpaths.MSBHome(),
		"lib",
		"v"+msbSdk.SDKVersion(),
		ffiLibraryFilename(),
	)
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatalf("create directory at cached library path: %v", err)
	}
	called := false
	swapSeam(t, &loadFullNative, func(string) error {
		called = true
		return nil
	})

	if LoadCachedFFILibrary() {
		t.Fatal("LoadCachedFFILibrary() = true, want false for a non-regular cache path")
	}
	if called {
		t.Error("loadFullNative was called for a non-regular cache path")
	}
}

func TestFFILibraryFilenamePerPlatform(t *testing.T) {
	tests := []struct {
		goos string
		want string
	}{
		{"linux", "libmicrosandbox_go_ffi.so"},
		{"darwin", "libmicrosandbox_go_ffi.dylib"},
		{"windows", "microsandbox_go_ffi.dll"},
	}
	for _, test := range tests {
		t.Run(test.goos, func(t *testing.T) {
			swapSeam(t, &libraryOS, test.goos)
			if got := ffiLibraryFilename(); got != test.want {
				t.Errorf("ffiLibraryFilename() = %q, want %q", got, test.want)
			}
		})
	}
}
