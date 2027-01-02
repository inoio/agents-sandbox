package volume

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func TestMarkRetainedReplacementRecordsTheKeptVolume(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	key := state.Key{Slug: "retained-aBc1234D", Agent: "opencode"}
	if err := seedHomeState(key, state.HomeState{
		HomeVolume:          "recorded-vol",
		ImageDigest:         "sha256:abc",
		RetainedHomeVolumes: []string{"previous-retained"},
	}); err != nil {
		t.Fatalf("seed home state: %v", err)
	}

	markRetainedReplacement(key, "new-retained", "", ui)

	st, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if diff := cmp.Diff([]string{"previous-retained", "new-retained"}, st.RetainedHomeVolumes); diff != "" {
		t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
	}
	if st.HomeVolume != "recorded-vol" {
		t.Errorf("HomeVolume = %q, want unchanged", st.HomeVolume)
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
	}
}

func TestMarkRetainedReplacementRecordsSeedManifest(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	key := state.Key{Slug: "retained-manifest-aBc1234D", Agent: "opencode"}
	if err := seedHomeState(key, state.HomeState{
		HomeVolume: "recorded-vol",
	}); err != nil {
		t.Fatalf("seed home state: %v", err)
	}

	markRetainedReplacement(key, "new-retained", "manifest-a", ui)

	st, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if diff := cmp.Diff(map[string]string{"new-retained": "manifest-a"}, st.RetainedHomeVolumeManifests); diff != "" {
		t.Errorf("RetainedHomeVolumeManifests differs (-want +got):\n%s", diff)
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
	}
}

func TestMarkRetainedReplacementUpdatesTheSeedManifest(t *testing.T) {
	cases := []struct {
		name      string
		volumes   []string
		manifests map[string]string
	}{
		{
			name:    "absent manifest for an already retained volume",
			volumes: []string{"new-retained"},
		},
		{
			name:      "changed manifest for an already retained volume",
			volumes:   []string{"new-retained"},
			manifests: map[string]string{"new-retained": "manifest-old"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			ui := &termiotest.Mock{}
			key := state.Key{Slug: "retained-update-aBc1234D", Agent: "opencode"}
			if err := seedHomeState(key, state.HomeState{
				HomeVolume:                  "recorded-vol",
				RetainedHomeVolumes:         tc.volumes,
				RetainedHomeVolumeManifests: tc.manifests,
			}); err != nil {
				t.Fatalf("seed home state: %v", err)
			}

			markRetainedReplacement(key, "new-retained", "manifest-a", ui)

			st, err := state.ReadState(key)
			if err != nil {
				t.Fatalf("ReadState: %v", err)
			}
			want := map[string]string{"new-retained": "manifest-a"}
			if diff := cmp.Diff(want, st.RetainedHomeVolumeManifests); diff != "" {
				t.Errorf("RetainedHomeVolumeManifests differs (-want +got):\n%s", diff)
			}
			if len(ui.WarnCalls) != 0 {
				t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
			}
		})
	}
}

func TestMarkRetainedReplacementSkipsAnAlreadyRecordedSeedManifestWithoutWriting(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	key := state.Key{Slug: "retained-same-manifest-aBc1234D", Agent: "opencode"}
	if err := seedHomeState(key, state.HomeState{
		HomeVolume:                  "recorded-vol",
		RetainedHomeVolumes:         []string{"kept-vol"},
		RetainedHomeVolumeManifests: map[string]string{"kept-vol": "manifest-a"},
	}); err != nil {
		t.Fatalf("seed home state: %v", err)
	}
	writes := 0
	restore := state.OverrideStateWriteForTest(func(string, []byte) error {
		writes++
		return nil
	})
	t.Cleanup(restore)

	markRetainedReplacement(key, "kept-vol", "manifest-a", ui)

	if writes != 0 {
		t.Errorf("state writes = %d, want none when the seed manifest is already recorded", writes)
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
	}
}

func TestMarkRetainedReplacementNeverRecordsTheHomeVolumeManifest(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	key := state.Key{Slug: "mark-home-manifest-aBc1234D", Agent: "opencode"}
	if err := seedHomeState(key, state.HomeState{
		HomeVolume: "home-vol",
	}); err != nil {
		t.Fatalf("seed home state: %v", err)
	}

	markRetainedReplacement(key, "home-vol", "manifest-home", ui)

	st, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if !cmp.Equal(map[string]string(nil), st.RetainedHomeVolumeManifests) {
		t.Errorf("RetainedHomeVolumeManifests = %v, want none for the recorded home", st.RetainedHomeVolumeManifests)
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
	}
}

func TestMarkRetainedReplacementKeepsEachKeptVolumeOnce(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	key := state.Key{Slug: "retained-many-aBc1234D", Agent: "opencode"}
	if err := seedHomeState(key, state.HomeState{HomeVolume: "recorded-vol"}); err != nil {
		t.Fatalf("seed home state: %v", err)
	}

	markRetainedReplacement(key, "edit-a-vol", "", ui)
	markRetainedReplacement(key, "edit-b-vol", "", ui)
	markRetainedReplacement(key, "edit-a-vol", "", ui)

	st, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if diff := cmp.Diff([]string{"edit-a-vol", "edit-b-vol"}, st.RetainedHomeVolumes); diff != "" {
		t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
	}
}

func TestMarkRetainedReplacementNeverRecordsTheHomeVolume(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	key := state.Key{Slug: "mark-home-aBc1234D", Agent: "opencode"}
	if err := seedHomeState(key, state.HomeState{
		HomeVolume:          "home-vol",
		RetainedHomeVolumes: []string{"other-retained"},
	}); err != nil {
		t.Fatalf("seed home state: %v", err)
	}

	markRetainedReplacement(key, "home-vol", "", ui)

	st, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if diff := cmp.Diff([]string{"other-retained"}, st.RetainedHomeVolumes); diff != "" {
		t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
	}
}

func TestMarkRetainedReplacementSkipsAlreadyRecordedAndHomeVolumesWithoutWriting(t *testing.T) {
	cases := []struct {
		name      string
		mark      string
		homeState state.HomeState
	}{
		{
			name: "already retained",
			mark: "already-retained",
			homeState: state.HomeState{
				HomeVolume:          "home-vol",
				RetainedHomeVolumes: []string{"already-retained"},
			},
		},
		{
			name: "the recorded home volume",
			mark: "home-vol",
			homeState: state.HomeState{
				HomeVolume:          "home-vol",
				RetainedHomeVolumes: []string{"other-retained"},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			key := state.Key{Slug: "mark-noop-aBc1234D", Agent: "opencode"}
			if err := seedHomeState(key, tc.homeState); err != nil {
				t.Fatalf("seed home state: %v", err)
			}
			writes := 0
			restore := state.OverrideStateWriteForTest(func(string, []byte) error {
				writes++
				return nil
			})
			t.Cleanup(restore)
			ui := &termiotest.Mock{}

			markRetainedReplacement(key, tc.mark, "", ui)

			if writes != 0 {
				t.Errorf("state writes = %d, want none for a no-op mark", writes)
			}
			if len(ui.WarnCalls) != 0 {
				t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
			}
		})
	}
}

func TestMarkRetainedReplacementSkipsAVanishedState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	key := state.Key{Slug: "vanish-aBc1234D", Agent: "opencode"}

	// No state exists: the mark must not create a home_volume-less document.
	markRetainedReplacement(key, "kept-vol", "", ui)

	if _, err := state.ReadState(key); !errors.Is(err, state.ErrStateNotFound) {
		t.Errorf("ReadState err = %v, want ErrStateNotFound (no document created)", err)
	}
	if want := "kept-vol"; !warnContains(ui.WarnCalls, fmt.Sprintf("%q", want)) {
		t.Errorf("WarnCalls = %v, want one naming the unretained kept volume %q", ui.WarnCalls, want)
	}
}

func TestMarkRetainedReplacementWarnsWhenTheRecordCannotBeWritten(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	key := state.Key{Slug: "unwritable-aBc1234D", Agent: "opencode"}
	// A directory at the state file's path makes every write fail.
	if err := os.MkdirAll(filepath.Join(state.KeyDir(key), "state.yaml"), 0o700); err != nil {
		t.Fatalf("make the state path unwritable: %v", err)
	}

	markRetainedReplacement(key, "kept-vol", "", ui)

	if !warnContains(ui.WarnCalls, "could not record volume") ||
		!warnContains(ui.WarnCalls, "volume prune may reclaim") {
		t.Errorf("WarnCalls = %v, want the write-failure prune-risk warning", ui.WarnCalls)
	}
	if len(ui.WarnCalls) != 1 {
		t.Errorf("WarnCalls = %v, want exactly the write-failure warning", ui.WarnCalls)
	}
}

func TestClearRetainedRecordClearsOnlyTheMatchingVolume(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	key := state.Key{Slug: "clear-aBc1234D", Agent: "opencode"}
	if err := seedHomeState(key, state.HomeState{
		HomeVolume:          "recorded-vol",
		RetainedHomeVolumes: []string{"other-retained", "third-retained"},
		RetainedHomeVolumeManifests: map[string]string{
			"other-retained": "manifest-other",
			"third-retained": "manifest-third",
		},
	}); err != nil {
		t.Fatalf("seed home state: %v", err)
	}

	clearRetainedRecord(key, "other-retained", ui)

	st, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if diff := cmp.Diff([]string{"third-retained"}, st.RetainedHomeVolumes); diff != "" {
		t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(
		map[string]string{"third-retained": "manifest-third"},
		st.RetainedHomeVolumeManifests,
	); diff != "" {
		t.Errorf("RetainedHomeVolumeManifests differs (-want +got):\n%s", diff)
	}
	if st.HomeVolume != "recorded-vol" {
		t.Errorf("HomeVolume = %q, want unchanged", st.HomeVolume)
	}

	// A different name records nothing to clear: the remaining record must survive.
	clearRetainedRecord(key, "other-retained", ui)
	st, err = state.ReadState(key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if diff := cmp.Diff([]string{"third-retained"}, st.RetainedHomeVolumes); diff != "" {
		t.Errorf("RetainedHomeVolumes differs after a repeated clear (-want +got):\n%s", diff)
	}
	clearRetainedRecord(key, "never-the-retained", ui)
	st, err = state.ReadState(key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if diff := cmp.Diff([]string{"third-retained"}, st.RetainedHomeVolumes); diff != "" {
		t.Errorf("RetainedHomeVolumes differs after a mismatched clear (-want +got):\n%s", diff)
	}
}

func TestClearRetainedRecordClearsManifestMapWhenLastEntryRemoved(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	key := state.Key{Slug: "clear-last-aBc1234D", Agent: "opencode"}
	if err := seedHomeState(key, state.HomeState{
		HomeVolume:                  "recorded-vol",
		RetainedHomeVolumes:         []string{"kept-vol"},
		RetainedHomeVolumeManifests: map[string]string{"kept-vol": "manifest"},
	}); err != nil {
		t.Fatalf("seed home state: %v", err)
	}

	clearRetainedRecord(key, "kept-vol", ui)

	st, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if len(st.RetainedHomeVolumes) != 0 || st.RetainedHomeVolumeManifests != nil {
		t.Errorf(
			"retained state = (%v, %v), want both cleared",
			st.RetainedHomeVolumes, st.RetainedHomeVolumeManifests,
		)
	}
}

func TestClearRetainedRecordClearsListOnlyAndManifestOnlyRecords(t *testing.T) {
	t.Run("list only", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ui := &termiotest.Mock{}
		key := state.Key{Slug: "clear-list-only-aBc1234D", Agent: "opencode"}
		if err := seedHomeState(key, state.HomeState{
			HomeVolume:          "recorded-vol",
			RetainedHomeVolumes: []string{"kept-vol", "other-vol"},
		}); err != nil {
			t.Fatalf("seed home state: %v", err)
		}

		clearRetainedRecord(key, "kept-vol", ui)

		st, err := state.ReadState(key)
		if err != nil {
			t.Fatalf("ReadState: %v", err)
		}
		if diff := cmp.Diff([]string{"other-vol"}, st.RetainedHomeVolumes); diff != "" {
			t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
		}
	})
	t.Run("manifest only", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ui := &termiotest.Mock{}
		key := state.Key{Slug: "clear-manifest-only-aBc1234D", Agent: "opencode"}
		if err := seedHomeState(key, state.HomeState{
			HomeVolume:                  "recorded-vol",
			RetainedHomeVolumes:         []string{"other-vol"},
			RetainedHomeVolumeManifests: map[string]string{"kept-vol": "manifest-kept"},
		}); err != nil {
			t.Fatalf("seed home state: %v", err)
		}

		clearRetainedRecord(key, "kept-vol", ui)

		st, err := state.ReadState(key)
		if err != nil {
			t.Fatalf("ReadState: %v", err)
		}
		if !cmp.Equal(map[string]string(nil), st.RetainedHomeVolumeManifests) {
			t.Errorf("RetainedHomeVolumeManifests = %v, want none", st.RetainedHomeVolumeManifests)
		}
		if diff := cmp.Diff([]string{"other-vol"}, st.RetainedHomeVolumes); diff != "" {
			t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
		}
	})
}

func TestClearRetainedReplacementClearsTheManifestMap(t *testing.T) {
	hs := &state.HomeState{
		RetainedHomeVolumes:         []string{"keep-vol", "target-vol"},
		RetainedHomeVolumeManifests: map[string]string{"target-vol": "manifest"},
	}

	clearRetainedReplacement(hs, "target-vol")

	if diff := cmp.Diff([]string{"keep-vol"}, hs.RetainedHomeVolumes); diff != "" {
		t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
	}
	if hs.RetainedHomeVolumeManifests != nil {
		t.Errorf(
			"RetainedHomeVolumeManifests = %v, want nil when the last entry is removed",
			hs.RetainedHomeVolumeManifests,
		)
	}

	withNilMap := &state.HomeState{RetainedHomeVolumes: []string{"target-vol"}}
	clearRetainedReplacement(withNilMap, "target-vol")
	if withNilMap.RetainedHomeVolumeManifests != nil {
		t.Errorf("RetainedHomeVolumeManifests = %v, want nil for a nil map", withNilMap.RetainedHomeVolumeManifests)
	}
}

func TestClearRetainedRecordWarnsOnWriteFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	key := state.Key{Slug: "clear-fail-aBc1234D", Agent: "opencode"}
	if err := os.MkdirAll(filepath.Join(state.KeyDir(key), "state.yaml"), 0o700); err != nil {
		t.Fatalf("make the state path unwritable: %v", err)
	}

	clearRetainedRecord(key, "kept-vol", ui)

	if !warnContains(ui.WarnCalls, "clear the retained-replacement record") {
		t.Errorf("WarnCalls = %v, want the failed-clear warning", ui.WarnCalls)
	}
}

func TestClearRetainedRecordIsAWriteFreeNoOpWhenNothingMatches(t *testing.T) {
	t.Run("absent name", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "clear-noop-aBc1234D", Agent: "opencode"}
		if err := seedHomeState(key, state.HomeState{
			HomeVolume:          "recorded-vol",
			RetainedHomeVolumes: []string{"kept-vol"},
		}); err != nil {
			t.Fatalf("seed home state: %v", err)
		}
		writes := 0
		restore := state.OverrideStateWriteForTest(func(string, []byte) error {
			writes++
			return nil
		})
		t.Cleanup(restore)
		ui := &termiotest.Mock{}

		clearRetainedRecord(key, "absent-vol", ui)

		if writes != 0 {
			t.Errorf("state writes = %d, want none when the name is not recorded", writes)
		}
		if len(ui.WarnCalls) != 0 {
			t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
		}
	})

	t.Run("missing state", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "clear-missing-aBc1234D", Agent: "opencode"}
		ui := &termiotest.Mock{}

		clearRetainedRecord(key, "kept-vol", ui)

		if _, err := state.ReadState(key); !errors.Is(err, state.ErrStateNotFound) {
			t.Errorf("ReadState err = %v, want ErrStateNotFound (no document created)", err)
		}
		if len(ui.WarnCalls) != 0 {
			t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
		}
	})
}

func TestReuseRetainedReplacement(t *testing.T) {
	const recorded = "agents-sandbox-home-reuse-aBc1234D-opencode-20260814T132349"
	const older = "agents-sandbox-home-reuse-aBc1234D-opencode-20260813T132349"
	key := state.Key{Slug: "reuse-aBc1234D", Agent: "opencode"}
	stateWithRecords := func(t *testing.T, records ...string) *state.HomeState {
		t.Helper()
		configpathstest.WithMockConfigPaths(t)
		if err := seedHomeState(key, state.HomeState{
			HomeVolume:          "recorded-vol",
			RetainedHomeVolumes: records,
		}); err != nil {
			t.Fatalf("seed home state: %v", err)
		}
		st, err := state.ReadState(key)
		if err != nil {
			t.Fatalf("ReadState: %v", err)
		}
		return st
	}

	t.Run("reuses a volume that still resolves", func(t *testing.T) {
		ui := &termiotest.Mock{}
		mock := &msbtest.MockMsbClient{
			Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: recorded}},
		}
		reused, _, err := reuseRetainedReplacement(
			context.Background(), mock, stateWithRecords(t, recorded), ui,
		)
		if err != nil {
			t.Fatalf("reuseRetainedReplacement: %v", err)
		}
		if reused != recorded {
			t.Errorf("reused = %q, want %q", reused, recorded)
		}
		st, readErr := state.ReadState(key)
		if readErr != nil {
			t.Fatalf("ReadState: %v", readErr)
		}
		if diff := cmp.Diff([]string{recorded}, st.RetainedHomeVolumes); diff != "" {
			t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
		}
	})

	t.Run("reuses the most recently retained of several records", func(t *testing.T) {
		ui := &termiotest.Mock{}
		mock := &msbtest.MockMsbClient{
			Volumes: []msb.VolumeHandle{
				&msbtest.MockVolumeHandle{Name_: older},
				&msbtest.MockVolumeHandle{Name_: recorded},
			},
		}
		reused, _, err := reuseRetainedReplacement(
			context.Background(), mock, stateWithRecords(t, older, recorded), ui,
		)
		if err != nil {
			t.Fatalf("reuseRetainedReplacement: %v", err)
		}
		if reused != recorded {
			t.Errorf("reused = %q, want the most recent %q", reused, recorded)
		}
		st, readErr := state.ReadState(key)
		if readErr != nil {
			t.Fatalf("ReadState: %v", readErr)
		}
		if diff := cmp.Diff([]string{older, recorded}, st.RetainedHomeVolumes); diff != "" {
			t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
		}
	})

	t.Run("reports a stale older record while reusing a present one", func(t *testing.T) {
		ui := &termiotest.Mock{}
		mock := &msbtest.MockMsbClient{
			Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: recorded}},
		}
		reused, stale, err := reuseRetainedReplacement(
			context.Background(), mock, stateWithRecords(t, older, recorded), ui,
		)
		if err != nil {
			t.Fatalf("reuseRetainedReplacement: %v", err)
		}
		if reused != recorded {
			t.Errorf("reused = %q, want %q", reused, recorded)
		}
		if diff := cmp.Diff([]string{older}, stale); diff != "" {
			t.Errorf("stale differs (-want +got):\n%s", diff)
		}
		st, readErr := state.ReadState(key)
		if readErr != nil {
			t.Fatalf("ReadState: %v", readErr)
		}
		if diff := cmp.Diff([]string{older, recorded}, st.RetainedHomeVolumes); diff != "" {
			t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
		}
		if !warnContains(ui.WarnCalls, fmt.Sprintf("the retained replacement volume %q no longer exists", older)) {
			t.Errorf("WarnCalls = %v, want the stale older record reported", ui.WarnCalls)
		}
	})

	t.Run("reports a stale record and yields no reuse", func(t *testing.T) {
		ui := &termiotest.Mock{}
		mock := &msbtest.MockMsbClient{}
		reused, stale, err := reuseRetainedReplacement(
			context.Background(), mock, stateWithRecords(t, recorded), ui,
		)
		if err != nil {
			t.Fatalf("reuseRetainedReplacement: %v", err)
		}
		if reused != "" {
			t.Errorf("reused = %q, want empty", reused)
		}
		if diff := cmp.Diff([]string{recorded}, stale); diff != "" {
			t.Errorf("stale differs (-want +got):\n%s", diff)
		}
		st, readErr := state.ReadState(key)
		if readErr != nil {
			t.Fatalf("ReadState: %v", readErr)
		}
		if diff := cmp.Diff([]string{recorded}, st.RetainedHomeVolumes); diff != "" {
			t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
		}
		if !warnContains(ui.WarnCalls, "no longer exists") {
			t.Errorf("WarnCalls = %v, want the stale-record warning", ui.WarnCalls)
		}
		if len(ui.InfoCalls) != 0 {
			t.Errorf("InfoCalls = %v, want none when no replacement is reusable", ui.InfoCalls)
		}
	})

	t.Run("fails closed on a transient lookup error", func(t *testing.T) {
		ui := &termiotest.Mock{}
		cause := errors.New("daemon unavailable")
		mock := &msbtest.MockMsbClient{
			GetVolumeFn: func(context.Context, string) (msb.VolumeHandle, error) {
				var handle msb.VolumeHandle
				return handle, cause
			},
		}
		_, _, err := reuseRetainedReplacement(
			context.Background(), mock, stateWithRecords(t, recorded), ui,
		)
		if !errors.Is(err, cause) {
			t.Fatalf("reuseRetainedReplacement error = %v, want it to wrap %v", err, cause)
		}
		st, readErr := state.ReadState(key)
		if readErr != nil {
			t.Fatalf("ReadState: %v", readErr)
		}
		if diff := cmp.Diff([]string{recorded}, st.RetainedHomeVolumes); diff != "" {
			t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
		}
	})
}

func TestReuseRetainedReplacementSkipsEmptyRecords(t *testing.T) {
	const recorded = "agents-sandbox-home-reuse-aBc1234D-opencode-20260814T132349"
	key := state.Key{Slug: "reuse-aBc1234D", Agent: "opencode"}
	cases := []struct {
		name    string
		records []string
	}{
		{name: "leading empty entry", records: []string{"", recorded}},
		{
			name:    "trailing empty entry before an earlier recorded volume",
			records: []string{recorded, ""},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			if err := seedHomeState(key, state.HomeState{
				HomeVolume:          "recorded-vol",
				RetainedHomeVolumes: tc.records,
			}); err != nil {
				t.Fatalf("seed home state: %v", err)
			}
			st, err := state.ReadState(key)
			if err != nil {
				t.Fatalf("ReadState: %v", err)
			}
			ui := &termiotest.Mock{}
			mock := &msbtest.MockMsbClient{
				Volumes: []msb.VolumeHandle{&msbtest.MockVolumeHandle{Name_: recorded}},
			}

			reused, stale, err := reuseRetainedReplacement(
				context.Background(), mock, st, ui,
			)
			if err != nil {
				t.Fatalf("reuseRetainedReplacement: %v", err)
			}
			if reused != recorded {
				t.Errorf("reused = %q, want %q", reused, recorded)
			}
			if diff := cmp.Diff([]string(nil), stale); diff != "" {
				t.Errorf("stale differs (-want +got):\n%s", diff)
			}
			if len(ui.WarnCalls) != 0 {
				t.Errorf("WarnCalls = %v, want none for an empty retained entry", ui.WarnCalls)
			}
		})
	}
}

func TestReleaseRetainedVolumeClearsEveryMatchingRecord(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	key := state.Key{Slug: "release-aBc1234D", Agent: "opencode"}
	otherKey := state.Key{Slug: "release-aBc1234D", Agent: "pi"}
	if err := seedHomeState(key, state.HomeState{
		HomeVolume:          "recorded-vol",
		RetainedHomeVolumes: []string{"kept-vol", "other-kept-vol"},
	}); err != nil {
		t.Fatalf("seed agent state: %v", err)
	}
	if err := seedHomeState(otherKey, state.HomeState{
		RetainedHomeVolumes: []string{"never-released"},
	}); err != nil {
		t.Fatalf("seed second state: %v", err)
	}

	releaseRetainedVolume("kept-vol", ui)

	st, err := state.ReadState(key)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if diff := cmp.Diff([]string{"other-kept-vol"}, st.RetainedHomeVolumes); diff != "" {
		t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
	}
	st, err = state.ReadState(otherKey)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if diff := cmp.Diff([]string{"never-released"}, st.RetainedHomeVolumes); diff != "" {
		t.Errorf("RetainedHomeVolumes differs (-want +got):\n%s", diff)
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
	}
}

func TestReleaseRetainedVolumeWarnsOnScanFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	key := state.Key{Slug: "release-fail-aBc1234D", Agent: "opencode"}
	if err := os.MkdirAll(state.KeyDir(key), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(
		filepath.Join(state.KeyDir(key), "state.yaml"),
		[]byte("home_volume: ["),
		0o600,
	); err != nil {
		t.Fatalf("write corrupt state: %v", err)
	}

	releaseRetainedVolume("kept-vol", ui)

	if !warnContains(ui.WarnCalls, "could not scan the project state for retained-volume records") {
		t.Errorf("WarnCalls = %v, want the scan warning", ui.WarnCalls)
	}
}

// warnContains reports whether any recorded warning carries want. The volume
// package has no shared helper for this, hence the local one.
func warnContains(warns []string, want string) bool {
	return containsSubstring(warns, want)
}
