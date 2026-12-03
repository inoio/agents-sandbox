package volume

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// rootStateFile is the launcher-global document ClearAdoptedHomeVolume writes.
func rootStateFile() string {
	return filepath.Join(configpaths.Get().UserStateDir(), "state.yaml")
}

// TestClearAdoptedHomeVolumeAbsentIsNoOp covers the write-skipping guard: clearing
// a claim that is not there must not create a root state file where none existed.
func TestClearAdoptedHomeVolumeAbsentIsNoOp(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	if err := clearAdoptedHomeVolume("checkout-a", "vol-a"); err != nil {
		t.Fatalf("clearAdoptedHomeVolume: %v", err)
	}
	if _, err := os.Stat(rootStateFile()); !os.IsNotExist(err) {
		t.Errorf("clearAdoptedHomeVolume created a root state file (stat err %v)", err)
	}
}

// TestClearAdoptedHomeVolumeEmptyVolumeIsNoOp covers the guard for a volume-less
// call: a recovered volume string that is empty has no claim to retire, so the
// transaction must not run at all.
func TestClearAdoptedHomeVolumeEmptyVolumeIsNoOp(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	if err := clearAdoptedHomeVolume("checkout-a", ""); err != nil {
		t.Fatalf("clearAdoptedHomeVolume: %v", err)
	}
	if _, err := os.Stat(rootStateFile()); !os.IsNotExist(err) {
		t.Errorf("clearAdoptedHomeVolume created a root state file (stat err %v)", err)
	}
}

// TestClearAdoptedHomeVolumeCommitError covers the persistence failure: a claim
// that is present is removed from the document, so the change is written and a
// write failure is returned rather than silently dropped.
func TestClearAdoptedHomeVolumeCommitError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	if _, err := state.WithRootState(true, func(txn *state.RootTxn) error {
		ClaimAdoptedHomeVolume(txn.State(), "widget-aaa", "opencode", "checkout-a", "vol-a")
		return txn.Commit()
	}); err != nil {
		t.Fatalf("seed claim: %v", err)
	}

	wantErr := errors.New("write boom")
	restore := state.OverrideStateWriteForTest(func(string, []byte) error { return wantErr })
	t.Cleanup(restore)

	if err := clearAdoptedHomeVolume("checkout-a", "vol-a"); !errors.Is(err, wantErr) {
		t.Fatalf("clearAdoptedHomeVolume() error = %v, want %v", err, wantErr)
	}
}

// TestClearAdoptedHomeVolumeEmptyVolumeSkipsLock pins that the empty-volume
// no-op returns before taking (and reading under) the root lock, so an unrelated
// corrupt root document does not turn the documented no-op into an error.
func TestClearAdoptedHomeVolumeEmptyVolumeSkipsLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if err := os.MkdirAll(configpaths.Get().UserStateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rootStateFile(), []byte("{ corrupt: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := clearAdoptedHomeVolume("checkout-a", ""); err != nil {
		t.Fatalf("clearAdoptedHomeVolume with an empty volume = %v, want nil (no-op)", err)
	}
}

// TestRecordRecoveredHomeVolumeWritesOnlyANonEmptyVolume pins the marker write:
// a VM with no home mount has nothing to preserve and stays state-less, while a
// real volume is recorded as the recovered reference without disturbing the
// document's own HomeVolume.
func TestRecordRecoveredHomeVolumeWritesOnlyANonEmptyVolume(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "checkout-a", Agent: "opencode"}

	if err := RecordRecoveredHomeVolume(k, ""); err != nil {
		t.Fatalf("RecordRecoveredHomeVolume with an empty volume: %v", err)
	}
	if _, err := state.ReadState(k); !errors.Is(err, state.ErrStateNotFound) {
		t.Fatalf("an empty recovered volume wrote state: err = %v", err)
	}

	if err := state.RecoverHomeState(k, func(cur *state.HomeState, _ bool) (bool, error) {
		cur.HomeVolume = "home-existing"
		return true, nil
	}); err != nil {
		t.Fatalf("seed home volume: %v", err)
	}

	if err := RecordRecoveredHomeVolume(k, "vol-1"); err != nil {
		t.Fatalf("RecordRecoveredHomeVolume: %v", err)
	}
	st, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if st.RecoveredHomeVolume != "vol-1" {
		t.Errorf("RecoveredHomeVolume = %q, want vol-1", st.RecoveredHomeVolume)
	}
	if st.HomeVolume != "home-existing" {
		t.Errorf("HomeVolume = %q, want the existing volume untouched", st.HomeVolume)
	}
}

// TestRecordRecoveredHomeVolumeReadError pins the write failure's wrapping: a
// directory at the state file path makes the recovery read fail with a
// non-not-found error, so the recorded volume is reported rather than lost.
func TestRecordRecoveredHomeVolumeReadError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	k := state.Key{Slug: "checkout-a", Agent: "opencode"}
	if err := os.MkdirAll(filepath.Join(state.KeyDir(k), "state.yaml"), 0o700); err != nil {
		t.Fatal(err)
	}

	err := RecordRecoveredHomeVolume(k, "vol-1")
	if err == nil {
		t.Fatal("expected a read error to fail the recovered-volume write")
	}
	if !strings.Contains(err.Error(), "record the recovered home volume") {
		t.Errorf("error = %v, want it to name the recovered-volume write", err)
	}
	if !errors.As(err, new(*os.PathError)) {
		t.Errorf("error = %v, want it to preserve the filesystem cause", err)
	}
}
