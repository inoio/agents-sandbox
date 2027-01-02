package volume

import (
	"reflect"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

func TestCommitNewHomeVolumePreservesUnrelatedFields(t *testing.T) {
	for _, clearRecoveredMarker := range []bool{false, true} {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "myproj", Agent: "opencode"}
		prior := priorHomeStateWithFingerprints("old-vol")
		prior.HomeManifest = "sha256:old-manifest"
		prior.PendingHomeSync = true
		seedHomeState(key, prior)

		if err := commitNewHomeVolume(
			key,
			"old-vol",
			"new-vol",
			"sha256:new",
			clearRecoveredMarker,
			originUnknown,
			nil,
			"sha256:new-manifest",
			false,
		); err != nil {
			t.Fatalf("commitNewHomeVolume: %v", err)
		}

		want := prior
		want.HomeVolume = "new-vol"
		want.ImageDigest = "sha256:new"
		want.HomeManifest = "sha256:new-manifest"
		want.PendingHomeSync = false
		if clearRecoveredMarker {
			want.RecoveredHomeVolume = ""
		}
		if got := readHomeStateForTest(t, key); !reflect.DeepEqual(got, want) {
			t.Errorf("clearRecoveredMarker=%v: state = %+v, want %+v", clearRecoveredMarker, got, want)
		}
	}
}

func TestCommitNewHomeVolumeAbortsWhenHomeVolumeChanged(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "myproj", Agent: "opencode"}
	prior := priorHomeStateWithFingerprints("other-vol")
	seedHomeState(key, prior)

	err := commitNewHomeVolume(key, "old-vol", "new-vol", "sha256:new", true, originUnknown, nil, "manifest", false)
	if err == nil || !strings.Contains(err.Error(), "home volume changed concurrently") {
		t.Fatalf("err = %v, want concurrent-change error", err)
	}
	if got := readHomeStateForTest(t, key); !reflect.DeepEqual(got, prior) {
		t.Errorf("state = %+v, want unchanged %+v", got, prior)
	}
}

func priorHomeStateWithFingerprints(homeVolume string) state.HomeState {
	return state.HomeState{
		HomeVolume:          homeVolume,
		ImageDigest:         "sha256:old",
		AgentVersion:        "1.2.3",
		OfferedVersions:     []string{"1.2.4"},
		EnvState:            state.EnvState{Hash: "env"},
		SecretState:         state.SecretState{Hash: "secret"},
		NetworkState:        state.NetworkState{Hash: "network"},
		MountState:          state.MountState{Hash: "mount"},
		RecoveredHomeVolume: homeVolume,
	}
}

func readHomeStateForTest(t *testing.T, k state.Key) state.HomeState {
	t.Helper()
	st, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	return *st
}

func TestCommitNewHomeVolumeClearsOnlyTheRecoveredRetainedRecord(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "retained", Agent: "opencode"}
	require.NoError(t, seedHomeState(key, state.HomeState{
		HomeVolume:                  "old",
		RetainedHomeVolumes:         []string{"other-retained", "new"},
		RetainedHomeVolumeManifests: map[string]string{"other-retained": "manifest-other", "new": "manifest-new"},
	}))

	require.NoError(t, commitNewHomeVolume(key, "old", "new", "sha256:new", false, originUnknown, nil, "", false))

	persisted, err := state.ReadState(key)
	require.NoError(t, err)
	if diff := cmp.Diff([]string{"other-retained"}, persisted.RetainedHomeVolumes); diff != "" {
		t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(
		map[string]string{"other-retained": "manifest-other"},
		persisted.RetainedHomeVolumeManifests,
	); diff != "" {
		t.Errorf("RetainedHomeVolumeManifests differs (-want +got):\n%s", diff)
	}
}

func TestCommitNewHomeVolumeKeepsOnlyAReviewOfTheNewVolume(t *testing.T) {
	for _, reviewHome := range []string{"new", "old"} {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "proj", Agent: "opencode"}
		require.NoError(t, seedHomeState(key, state.HomeState{
			HomeVolume: "old", Learn: &state.LearnSession{HomeVolume: reviewHome},
		}))

		require.NoError(
			t,
			commitNewHomeVolume(key, "old", "new", "sha256:new", false, originUnknown, nil, "manifest", false),
		)

		persisted, err := state.ReadState(key)
		require.NoError(t, err)
		require.Equal(t, reviewHome == "new", persisted.Learn != nil, "review of %q", reviewHome)
	}
}

func TestCommitNewHomeVolumeRecordsPendingHomeSync(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "pending", Agent: "opencode"}
	require.NoError(t, seedHomeState(key, state.HomeState{HomeVolume: "old"}))

	require.NoError(
		t,
		commitNewHomeVolume(key, "old", "new", "sha256:new", false, originUnknown, nil, "manifest", true),
	)

	st, err := state.ReadState(key)
	require.NoError(t, err)
	require.True(t, st.PendingHomeSync)
}

func TestCommitNewHomeVolumeCarriesTheHostCopyAnswerByOrigin(t *testing.T) {
	for _, tc := range []struct {
		name    string
		origin  volumeOrigin
		settled string
		want    string
	}{
		{"an image volume never had a copy", originImage, "", "new"},
		{"a copy of a settled volume stays settled", originCopy, "old", "new"},
		{"a copy of an unsettled volume stays unsettled", originCopy, "", ""},
		{"an interactive transfer is not settled", originUnknown, "old", "old"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			key := state.Key{Slug: "origin", Agent: "opencode"}
			require.NoError(
				t,
				seedHomeState(key, state.HomeState{HomeVolume: "old", HostCopySettledVolume: tc.settled}),
			)

			require.NoError(
				t,
				commitNewHomeVolume(key, "old", "new", "sha256:new", false, tc.origin, nil, "manifest", false),
			)

			st, err := state.ReadState(key)
			require.NoError(t, err)
			assert.Equal(t, tc.want, st.HostCopySettledVolume)
		})
	}
}
