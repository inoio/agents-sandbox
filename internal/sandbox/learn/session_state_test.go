package learn

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

func TestLearnSessionRoundTrips(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	started := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	baseline := []state.LearnManifestEntry{
		{Key: ".config/opencode/opencode.jsonc", Size: 128, ModTime: started, Hash: "abc"},
		{Key: "opencode2:opencode2-sqlite", Hash: "def"},
	}
	if err := RecordSession(k, state.LearnSession{
		StartedAt:    started,
		HomeVolume:   "vol-1",
		ArtefactPath: "/state/learn/proj/1.json",
		Baseline:     baseline,
	}); err != nil {
		t.Fatalf("RecordSession: %v", err)
	}

	got, ok, err := ReadSession(k)
	if err != nil {
		t.Fatalf("ReadSession: %v", err)
	}
	if !ok {
		t.Fatal("ReadSession ok = false, want a recorded session")
	}
	if !got.StartedAt.Equal(started) {
		t.Errorf("StartedAt = %v, want %v", got.StartedAt, started)
	}
	if got.HomeVolume != "vol-1" {
		t.Errorf("HomeVolume = %q, want vol-1", got.HomeVolume)
	}
	if got.ArtefactPath != "/state/learn/proj/1.json" {
		t.Errorf("ArtefactPath = %q, want /state/learn/proj/1.json", got.ArtefactPath)
	}
	if len(got.Baseline) != len(baseline) {
		t.Fatalf("Baseline = %+v, want %+v", got.Baseline, baseline)
	}
	for i := range baseline {
		if got.Baseline[i].Key != baseline[i].Key ||
			got.Baseline[i].Size != baseline[i].Size ||
			got.Baseline[i].Hash != baseline[i].Hash ||
			!got.Baseline[i].ModTime.Equal(baseline[i].ModTime) {
			t.Errorf("Baseline[%d] = %+v, want %+v", i, got.Baseline[i], baseline[i])
		}
	}

	// A second record replaces the first.
	if err := RecordSession(k, state.LearnSession{StartedAt: started.Add(time.Hour), HomeVolume: "vol-2"}); err != nil {
		t.Fatalf("RecordSession (replace): %v", err)
	}
	got2, ok, err := ReadSession(k)
	if err != nil || !ok {
		t.Fatalf("ReadSession after replace: ok=%v err=%v", ok, err)
	}
	if got2.HomeVolume != "vol-2" || len(got2.Baseline) != 0 {
		t.Errorf("replacement = %+v, want HomeVolume vol-2 and no baseline", got2)
	}

	// Clearing removes the record.
	if err := ClearSession(k); err != nil {
		t.Fatalf("ClearSession: %v", err)
	}
	if _, ok, err = ReadSession(k); err != nil || ok {
		t.Fatalf("ReadSession after clear: ok=%v err=%v, want ok=false", ok, err)
	}
}

func TestLearnSessionAbsentIsFalse(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}

	if _, ok, err := ReadSession(k); err != nil || ok {
		t.Fatalf("ReadSession (no state): ok=%v err=%v, want ok=false", ok, err)
	}

	// A state that exists but records no session.
	if err := state.WithHomeState(k, func(cur *state.HomeState, _ bool) (bool, error) {
		cur.HomeVolume = "vol"
		return true, nil
	}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	if _, ok, err := ReadSession(k); err != nil || ok {
		t.Fatalf("ReadSession (no record): ok=%v err=%v, want ok=false", ok, err)
	}
}

func TestClearLearnSessionIsNoOpWhenAbsent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}

	if err := ClearSession(k); err != nil {
		t.Fatalf("ClearSession (no state): %v", err)
	}
	if _, err := state.ReadState(k); !errors.Is(err, state.ErrStateNotFound) {
		t.Errorf("ClearSession created state: err = %v, want ErrStateNotFound", err)
	}

	if err := state.WithHomeState(k, func(cur *state.HomeState, _ bool) (bool, error) {
		cur.HomeVolume = "vol"
		return true, nil
	}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	if err := ClearSession(k); err != nil {
		t.Fatalf("ClearSession (no record): %v", err)
	}
	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.HomeVolume != "vol" || got.Learn != nil {
		t.Errorf("state = %+v, want the home volume unchanged and no learn record", got)
	}
}

// TestReadLearnSessionReportsAnUnreadableState pins that a state read failure
// other than "not found" is returned rather than reported as "no session", so a
// corrupt document is never mistaken for an empty one.
func TestReadLearnSessionReportsAnUnreadableState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	if err := os.MkdirAll(filepath.Join(state.KeyDir(k), "state.yaml"), 0o700); err != nil {
		t.Fatalf("mkdir state file: %v", err)
	}

	if _, _, err := ReadSession(k); err == nil {
		t.Fatal("ReadSession over an unreadable state = nil error, want the read failure")
	} else if errors.Is(err, state.ErrStateNotFound) {
		t.Errorf("ReadSession error = %v, want a read failure, not ErrStateNotFound", err)
	}
}

// TestClearSessionRetiresTheBaselineOnlyWithTheRecord pins the order: the
// baseline outlives a record that could not be cleared, and a baseline that
// cannot be removed does not keep the record.
func TestClearSessionRetiresTheBaselineOnlyWithTheRecord(t *testing.T) {
	t.Run("a record it cannot clear", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := state.Key{Slug: "proj", Agent: "opencode2"}
		require.NoError(t, recordBaseline(k, transfer.EffectFingerprint{}))
		require.NoError(t, os.WriteFile(filepath.Join(state.KeyDir(k), "state.yaml"), []byte("learn: [\n"), 0o600))

		require.Error(t, ClearSession(k))

		_, err := ReadManagedBaseline(k)
		require.NoError(t, err, "the baseline is kept with the record")
	})
	t.Run("a baseline it cannot remove", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := state.Key{Slug: "proj", Agent: "opencode2"}
		//exhaustruct:ignore // only the record's presence matters
		require.NoError(t, RecordSession(k, state.LearnSession{HomeVolume: "vol"}))
		blockPath(t, managedBaselinePath(k))

		require.NoError(t, ClearSession(k))

		_, ok, err := ReadSession(k)
		require.NoError(t, err)
		require.False(t, ok, "the record is cleared")
	})
}

func TestRetireSupersededSessionRetiresOnlyAReplacedReview(t *testing.T) {
	review := state.LearnSession{StartedAt: time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC), HomeVolume: "old"}
	later := review
	later.StartedAt = later.StartedAt.Add(time.Second)
	for name, testCase := range map[string]struct {
		home    state.HomeState
		mounted string
		retired bool
	}{
		"replaced home":      {home: state.HomeState{HomeVolume: "new", Learn: &review}, mounted: "new", retired: true},
		"another review":     {home: state.HomeState{HomeVolume: "new", Learn: &later}, mounted: "new"},
		"no review":          {home: state.HomeState{HomeVolume: "new"}, mounted: "new"},
		"pending recovery":   {home: state.HomeState{HomeVolume: "new", RecoveredHomeVolume: "old", Learn: &review}, mounted: "new"},
		"home moved on":      {home: state.HomeState{HomeVolume: "newer", Learn: &review}, mounted: "new"},
		"review's home kept": {home: state.HomeState{HomeVolume: "old", Learn: &review}, mounted: "old"},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			key := state.Key{Slug: "proj", Agent: "opencode"}
			require.NoError(t, state.WithHomeState(key, func(cur *state.HomeState, _ bool) (bool, error) {
				*cur = testCase.home
				return true, nil
			}))

			retired, err := RetireSupersededSession(key, testCase.mounted, review)

			require.NoError(t, err)
			require.Equal(t, testCase.retired, retired)
			persisted, err := state.ReadState(key)
			require.NoError(t, err)
			if testCase.retired {
				require.Nil(t, persisted.Learn)
			} else {
				require.Equal(t, testCase.home.Learn, persisted.Learn)
			}
		})
	}
}

func TestRetireSupersededSessionLeavesAnOwnedReviewAlone(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode"}
	review := state.LearnSession{HomeVolume: "old"}
	require.NoError(t, state.WithHomeState(key, func(cur *state.HomeState, _ bool) (bool, error) {
		cur.HomeVolume, cur.Learn = "new", &review
		return true, nil
	}))
	release, err := ClaimSession(key)
	require.NoError(t, err)
	t.Cleanup(release)

	retired, err := RetireSupersededSession(key, "new", review)

	require.NoError(t, err)
	require.False(t, retired)
}

func TestClearReviewedSessionKeepsAReviewWhoseHomeIsUnsettled(t *testing.T) {
	review := state.LearnSession{HomeVolume: "home"}
	for recovered, cleared := range map[string]bool{"": true, "home": false} {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "proj", Agent: "opencode"}
		require.NoError(t, state.WithHomeState(key, func(cur *state.HomeState, _ bool) (bool, error) {
			recorded := review
			cur.HomeVolume, cur.RecoveredHomeVolume, cur.Learn = "home", recovered, &recorded
			return true, nil
		}))

		got, err := ClearReviewedSession(key, review)

		require.NoError(t, err)
		require.Equal(t, cleared, got, "recovered %q", recovered)
		persisted, err := state.ReadState(key)
		require.NoError(t, err)
		require.Equal(t, cleared, persisted.Learn == nil)
	}
}

func TestSessionIsCurrentNeedsTheRecordedSessionOnASettledHome(t *testing.T) {
	review := state.LearnSession{HomeVolume: "home"}
	other := state.LearnSession{HomeVolume: "home", ArtefactPath: "other.json"}

	require.True(t, SessionIsCurrent(&state.HomeState{HomeVolume: "home", Learn: &review}, review))
	require.False(t, SessionIsCurrent(&state.HomeState{HomeVolume: "home", Learn: &other}, review))
	require.False(t, SessionIsCurrent(&state.HomeState{Learn: &state.LearnSession{}}, state.LearnSession{}),
		"a home that is not recorded is not settled")
}

func TestClearingWithoutAStateFileCreatesNone(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode"}

	cleared, err := ClearReviewedSession(key, state.LearnSession{HomeVolume: "home"})
	require.NoError(t, err)
	require.False(t, cleared)
	retired, err := RetireSupersededSession(key, "home", state.LearnSession{HomeVolume: "old"})
	require.NoError(t, err)
	require.False(t, retired)

	_, err = state.ReadState(key)
	require.ErrorIs(t, err, state.ErrStateNotFound)
}

func TestClearReviewedSessionRemovesTheManagedBaseline(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode2"}
	review := state.LearnSession{HomeVolume: "home"}
	require.NoError(t, state.WithHomeState(key, func(cur *state.HomeState, _ bool) (bool, error) {
		recorded := review
		cur.HomeVolume, cur.Learn = "home", &recorded
		return true, nil
	}))
	require.NoError(t, recordBaseline(key, testBaseline(t, `{}`)))

	cleared, err := ClearReviewedSession(key, review)

	require.NoError(t, err)
	require.True(t, cleared)
	_, err = ReadManagedBaseline(key)
	require.ErrorIs(t, err, ErrManagedBaselineMissing)
}

func TestRetireSupersededSessionDistinguishesSessionsByHome(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode"}
	require.NoError(t, state.WithHomeState(key, func(cur *state.HomeState, _ bool) (bool, error) {
		cur.HomeVolume, cur.Learn = "new", &state.LearnSession{HomeVolume: "recorded"}
		return true, nil
	}))

	retired, err := RetireSupersededSession(key, "new", state.LearnSession{HomeVolume: "inspected"})

	require.NoError(t, err)
	require.False(t, retired)
}

func TestRetireSupersededSessionReportsAFailure(t *testing.T) {
	for name, block := range map[string]func(state.Key) string{
		"unreadable state": func(key state.Key) string { return filepath.Join(state.KeyDir(key), "state.yaml") },
		"unusable owner lock": func(key state.Key) string {
			return filepath.Join(state.ProjectVMLockDir(key), ownerLockName)
		},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			key := state.Key{Slug: "proj", Agent: "opencode"}
			require.NoError(t, os.MkdirAll(block(key), 0o700))

			retired, err := RetireSupersededSession(key, "new", state.LearnSession{HomeVolume: "old"})

			require.Error(t, err)
			require.False(t, retired)
		})
	}
}

// A write that never reached the state file records and clears nothing.
func TestSessionWritesThatFailAreReported(t *testing.T) {
	failed := errors.New("write state: disk full")
	session := state.LearnSession{StartedAt: time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC), HomeVolume: "home"}
	key := state.Key{Slug: "proj", Agent: "opencode"}
	configpathstest.WithMockConfigPaths(t)
	original := withSessionState
	t.Cleanup(func() { withSessionState = original })
	withSessionState = func(_ state.Key, update func(*state.HomeState, bool) (bool, error)) error {
		current := session
		if _, err := update(&state.HomeState{HomeVolume: "home", Learn: &current}, true); err != nil {
			return err
		}
		return failed
	}

	recorded, err := recordSessionCapture(key, session, "capture.json")
	require.ErrorIs(t, err, failed)
	require.False(t, recorded)

	cleared, err := clearInspectedSession(key, session, false)
	require.ErrorIs(t, err, failed)
	require.False(t, cleared)
}
