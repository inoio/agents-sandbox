package volume

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/image/guestcmd/homemanifest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

const (
	mergeTestOldVolume = "agents-sandbox-home-mergeproj-old"
	mergeTestOldDigest = "sha256:old"
	mergeTestNewDigest = "sha256:new"
)

func mergeTestKey() state.Key {
	return state.Key{Slug: "mergeproj", Agent: "opencode"}
}

func mergeTestImageInfo() image.ImageInfo {
	return image.ImageInfo{
		DockerTag: "merge-img:latest",
		Ref:       "merge-ref",
		Digest:    mergeTestNewDigest,
	}
}

func mergeManifest(t *testing.T, digestChar string) homemanifest.Manifest {
	t.Helper()
	return homemanifest.Manifest{
		Version: homemanifest.Version,
		Entries: []homemanifest.Entry{{
			Path:          "config/app.conf",
			Kind:          homemanifest.KindFile,
			Mode:          0o644,
			Size:          12,
			MtimeUnixNano: 42,
			Digest:        strings.Repeat(digestChar, 64),
		}},
	}
}

func encodedMergeManifest(t *testing.T, manifest homemanifest.Manifest) string {
	t.Helper()
	data, err := manifest.Encode()
	require.NoError(t, err)
	return string(data)
}

func useDockerManifest(t *testing.T, data []byte, readErr error) *[]string {
	t.Helper()
	var refs []string
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ReadImageFileFn: func(_ context.Context, imageRef, path string) ([]byte, error) {
			refs = append(refs, imageRef)
			if path != image.HomeManifestPath {
				t.Errorf("ReadImageFile path = %q, want %q", path, image.HomeManifestPath)
			}
			return data, readErr
		},
	})
	return &refs
}

func TestRecordHomeImageAndManifestRejectsConcurrentStateChange(t *testing.T) {
	for name, mutate := range map[string]func(*state.HomeState){
		"volume changed": func(hs *state.HomeState) {
			hs.HomeVolume = "agents-sandbox-home-mergeproj-other"
		},
		"base manifest changed": func(hs *state.HomeState) {
			hs.HomeManifest = encodedMergeManifest(t, mergeManifest(t, "c"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := mergeTestKey()
			baseManifest := encodedMergeManifest(t, mergeManifest(t, "a"))
			require.NoError(t, seedHomeState(k, state.HomeState{
				HomeVolume:   mergeTestOldVolume,
				ImageDigest:  mergeTestOldDigest,
				HomeManifest: baseManifest,
			}))
			require.NoError(t, state.WithHomeState(k, func(cur *state.HomeState, _ bool) (bool, error) {
				mutate(cur)
				return true, nil
			}))
			concurrent, err := state.ReadState(k)
			require.NoError(t, err)
			newManifest := encodedMergeManifest(t, mergeManifest(t, "b"))

			vm := NewManager(docker.Get())
			err = vm.recordHomeImageAndManifest(
				k, mergeTestNewDigest, newManifest, mergeTestOldVolume, baseManifest,
			)

			require.ErrorIs(t, err, errHomeStateChangedConcurrently)
			after, readErr := state.ReadState(k)
			require.NoError(t, readErr)
			require.Equal(t, *concurrent, *after)
		})
	}
}

func TestImageManifestForRecordUsesDockerTagFallback(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	encoded := encodedMergeManifest(t, mergeManifest(t, "a"))
	refs := useDockerManifest(t, []byte(encoded), nil)
	info := image.ImageInfo{DockerTag: "fallback-img:latest"}
	vm := NewManager(docker.Get())
	ui := &termiotest.Mock{}

	got := vm.imageManifestForRecord(context.Background(), info, ui)

	require.Equal(t, encoded, got)
	require.Equal(t, []string{"fallback-img:latest"}, *refs)
	require.Empty(t, ui.WarnCalls)
}

func TestRecordHomeImageAndManifestMissingStateIsNoOp(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := mergeTestKey()
	vm := NewManager(docker.Get())

	require.NoError(t, vm.recordHomeImageAndManifest(
		k, mergeTestNewDigest, "manifest", mergeTestOldVolume, "",
	))
	_, err := state.ReadState(k)
	require.ErrorIs(t, err, state.ErrStateNotFound)
}
