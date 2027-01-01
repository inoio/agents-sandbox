package volume

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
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

func TestAcquireHomeVolumeWriteLockExcludesConcurrentWriter(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "lockproj", Agent: "opencode"}
	release, err := acquireHomeVolumeWriteLock(context.Background(), k, "vol-a", nil)
	require.NoError(t, err)

	_, err = acquireHomeVolumeWriteLock(context.Background(), k, "vol-a", nil)
	require.ErrorContains(t, err, "already held")

	otherRelease, err := acquireHomeVolumeWriteLock(context.Background(), k, "vol-b", nil)
	require.NoError(t, err)
	otherRelease()

	release()
	again, err := acquireHomeVolumeWriteLock(context.Background(), k, "vol-a", nil)
	require.NoError(t, err)
	again()
}
