package volume

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// rootStateFile is the launcher-global document clearAdoptedHomeVolume writes.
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
		putAdoptionClaim(txn.State(), "widget-aaa", "opencode", "checkout-a", "vol-a")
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
