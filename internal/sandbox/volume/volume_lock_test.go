package volume

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
)

func TestHomeVolumeWriteLockNameDependsOnVolume(t *testing.T) {
	if homeVolumeWriteLockName("vol-a") == homeVolumeWriteLockName("vol-b") {
		t.Fatal("different home volumes share one write lock name")
	}
}

func TestHomeVolumeWriteLockNamePinsTruncatedDigest(t *testing.T) {
	const want = "home-volume-write-7c263e8d0ffaac28b70dddd0f86c8335.lock"
	if got := homeVolumeWriteLockName("vol-a"); got != want {
		t.Errorf("homeVolumeWriteLockName(vol-a) = %q, want %q", got, want)
	}
}

func TestAcquireHomeVolumeWriteLockLivesAtGlobalPath(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	release, err := acquireHomeVolumeWriteLock(context.Background(), "vol-a", nil)
	require.NoError(t, err)
	defer release()

	path := filepath.Join(
		configpaths.Get().UserStateDir(),
		"locks",
		homeVolumeWriteLockName("vol-a"),
	)
	if _, statErr := os.Stat(path); statErr != nil {
		t.Fatalf("per-volume lock file %s: %v", path, statErr)
	}
}

func TestAcquireHomeVolumeWriteLockExcludesConcurrentWriter(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	release, err := acquireHomeVolumeWriteLock(context.Background(), "vol-a", nil)
	require.NoError(t, err)

	_, err = acquireHomeVolumeWriteLock(context.Background(), "vol-a", nil)
	require.ErrorContains(t, err, "already held")

	otherRelease, err := acquireHomeVolumeWriteLock(context.Background(), "vol-b", nil)
	require.NoError(t, err)
	otherRelease()

	release()
	again, err := acquireHomeVolumeWriteLock(context.Background(), "vol-a", nil)
	require.NoError(t, err)
	again()
}
