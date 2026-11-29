package imagecache_test

import (
	"os"
	"path/filepath"
	"testing"

	configpathstest "github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/imagecache"
)

func TestMarkerPathLivesUnderStateDir(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	want := filepath.Join(imagecache.StateDir(), imagecache.MarkerName)
	if got := imagecache.MarkerPath(); got != want {
		t.Errorf("MarkerPath() = %q, want %q", got, want)
	}
}

func TestVersion(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	if _, ok := imagecache.Version(); ok {
		t.Error("an absent marker must report not-present")
	}

	if err := os.MkdirAll(imagecache.StateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(imagecache.MarkerPath(), []byte("0.8.3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if version, ok := imagecache.Version(); !ok || version != "0.8.3" {
		t.Errorf("Version() = (%q, %v), want (0.8.3, true)", version, ok)
	}
}

func TestVersionTrimsWhitespace(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	if err := os.MkdirAll(imagecache.StateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(imagecache.MarkerPath(), []byte("  0.8.3  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if version, ok := imagecache.Version(); !ok || version != "0.8.3" {
		t.Errorf("Version() = (%q, %v), want the trimmed version", version, ok)
	}
}
