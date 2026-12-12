package learn

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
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

// TestClearingTheRecordDeletesTheSnapshot pins that clearing a session deletes
// its recorded agent config snapshot with the record, so a consumed or declined
// session leaves no baseline behind.
func TestClearingTheRecordDeletesTheSnapshot(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	snapshotPath := filepath.Join(t.TempDir(), "1-snapshot.config.json")
	if err := os.WriteFile(
		snapshotPath,
		[]byte(`{"path":"/home/dev/.config/opencode2/opencode.json","content":"{}"}`),
		0o600,
	); err != nil {
		t.Fatalf("write snapshot: %v", err)
	}
	if err := RecordSession(k, state.LearnSession{
		HomeVolume:       "vol-1",
		AgentConfigPath:  snapshotPath,
		AgentConfigState: state.LearnBaselinePresent,
	}); err != nil {
		t.Fatalf("RecordSession: %v", err)
	}

	if err := ClearSession(k); err != nil {
		t.Fatalf("ClearSession: %v", err)
	}
	if _, err := os.Stat(snapshotPath); !os.IsNotExist(err) {
		t.Errorf("snapshot still present after clearing the record (err = %v)", err)
	}
	if _, ok, err := ReadSession(k); err != nil || ok {
		t.Errorf("ReadSession = ok=%v err=%v, want the record cleared", ok, err)
	}
}
