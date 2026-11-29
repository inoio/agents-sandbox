package image

import (
	"os"
	"path/filepath"
	"testing"

	configpathstest "github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
)

func TestCacheFresh(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if cacheFresh("0.8.3") {
		t.Error("an absent marker must be stale")
	}
	if err := writeCacheMarker("0.8.3"); err != nil {
		t.Fatalf("writeCacheMarker: %v", err)
	}
	if !cacheFresh("0.8.3") {
		t.Error("the recorded version must be fresh")
	}
	if cacheFresh("0.8.4") {
		t.Error("a different version must be stale")
	}
}

func TestCacheFreshTreatsGarbageAsStale(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if err := os.MkdirAll(cacheStateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cacheStateDir(), cacheMarkerName), []byte("  \n junk "), 0o600); err != nil {
		t.Fatal(err)
	}
	if cacheFresh("0.8.3") {
		t.Error("unparsable marker content must be refreshed, not trusted")
	}
}
