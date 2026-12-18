package firstrun

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// rootStateFileForTest returns the launcher-global root state file's path under
// the mocked config paths.
func rootStateFileForTest() string {
	return filepath.Join(configpaths.Get().UserStateDir(), "state.yaml")
}

// TestFirstRunRoundTrips pins that a recorded first-run decision reads back
// unchanged, so the menu can skip the prompt on the next run.
func TestFirstRunRoundTrips(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	want := state.FirstRunRecord{Choice: state.FirstRunLearned, SourceHash: "hostconfig-abc123"}
	if err := recordFirstRun("widget-abc", "opencode2", want); err != nil {
		t.Fatalf("recordFirstRun: %v", err)
	}

	got, ok, err := ReadFirstRun("widget-abc", "opencode2")
	if err != nil {
		t.Fatalf("ReadFirstRun: %v", err)
	}
	if !ok {
		t.Fatal("the recorded first run must be present")
	}
	if got.Choice != want.Choice || got.SourceHash != want.SourceHash {
		t.Errorf("ReadFirstRun = %+v, want choice %q and source hash %q", got, want.Choice, want.SourceHash)
	}
	if got.At.IsZero() {
		t.Error("ReadFirstRun did not stamp At")
	}
}

// TestFirstRunSecondRecordReplaces pins that a changed source hash overwrites
// the stored record: the host config moved, so the menu re-arms and the new
// decision is the one remembered.
func TestFirstRunSecondRecordReplaces(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	first := state.FirstRunRecord{Choice: state.FirstRunDismissed, SourceHash: "hostconfig-abc123"}
	if err := recordFirstRun("widget-abc", "opencode2", first); err != nil {
		t.Fatalf("recordFirstRun: %v", err)
	}

	second := state.FirstRunRecord{Choice: state.FirstRunManual, SourceHash: "hostconfig-def456"}
	if err := recordFirstRun("widget-abc", "opencode2", second); err != nil {
		t.Fatalf("recordFirstRun: %v", err)
	}

	got, ok, err := ReadFirstRun("widget-abc", "opencode2")
	if err != nil {
		t.Fatalf("ReadFirstRun: %v", err)
	}
	if !ok {
		t.Fatal("the replaced record must be present")
	}
	if got.Choice != second.Choice || got.SourceHash != second.SourceHash {
		t.Errorf("ReadFirstRun = %+v, want the second record's choice %q and source hash %q",
			got, second.Choice, second.SourceHash)
	}

	root, err := state.ReadRootState()
	if err != nil {
		t.Fatalf("ReadRootState: %v", err)
	}
	if len(root.FirstRuns) != 1 {
		t.Errorf("FirstRuns = %+v, want one entry for the replaced key", root.FirstRuns)
	}
}

// TestFirstRunAbsentIsFalse pins the missing-document and missing-key read path:
// nothing recorded reports (zero, false, nil), so the menu offers the prompt.
func TestFirstRunAbsentIsFalse(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	got, ok, err := ReadFirstRun("widget-abc", "opencode2")
	if err != nil {
		t.Fatalf("ReadFirstRun: %v", err)
	}
	if ok {
		t.Error("nothing recorded yet, so no first run can be present")
	}
	if got != (state.FirstRunRecord{}) {
		t.Errorf("ReadFirstRun = %+v, want the zero record", got)
	}
}

// TestFirstRunKeyedBySlugAndAgent pins that the record is keyed by the pair: two
// agents under one repo slug, and one agent under two slugs, stay independent.
func TestFirstRunKeyedBySlugAndAgent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	records := []struct {
		slug, agent string
		choice      state.FirstRunChoice
	}{
		{"widget-abc", "opencode2", state.FirstRunLearned},
		{"widget-abc", "claudecode", state.FirstRunManual},
		{"widget-xyz", "opencode2", state.FirstRunDismissed},
	}
	for _, record := range records {
		if err := recordFirstRun(
			record.slug,
			record.agent,
			state.FirstRunRecord{Choice: record.choice, SourceHash: "h1"},
		); err != nil {
			t.Fatalf("recordFirstRun(%s, %s): %v", record.slug, record.agent, err)
		}
	}

	for _, want := range records {
		got, ok, err := ReadFirstRun(want.slug, want.agent)
		if err != nil {
			t.Fatalf("ReadFirstRun(%s, %s): %v", want.slug, want.agent, err)
		}
		if !ok || got.Choice != want.choice || got.SourceHash != "h1" {
			t.Errorf("ReadFirstRun(%s, %s) = %+v, %v, want choice %q and source hash h1",
				want.slug, want.agent, got, ok, want.choice)
		}
	}

	root, err := state.ReadRootState()
	if err != nil {
		t.Fatalf("ReadRootState: %v", err)
	}
	if len(root.FirstRuns) != len(records) {
		t.Errorf("FirstRuns has %d entries, want %d", len(root.FirstRuns), len(records))
	}
}

// TestFirstRunKeepsExplicitAtAndStampsZero pins the At contract: a caller that
// supplies a timestamp keeps it, and a zero one is stamped from the clock.
func TestFirstRunKeepsExplicitAtAndStampsZero(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	explicit := time.Date(2026, 11, 19, 10, 30, 0, 0, time.UTC)
	if err := recordFirstRun("widget-abc", "opencode2", state.FirstRunRecord{
		Choice: state.FirstRunLearned, SourceHash: "h1", At: explicit,
	}); err != nil {
		t.Fatalf("recordFirstRun: %v", err)
	}
	got, _, err := ReadFirstRun("widget-abc", "opencode2")
	if err != nil {
		t.Fatalf("ReadFirstRun: %v", err)
	}
	if !got.At.Equal(explicit) {
		t.Errorf("At = %v, want the supplied %v", got.At, explicit)
	}

	if err := recordFirstRun("widget-abc", "claudecode", state.FirstRunRecord{
		Choice: state.FirstRunLearned, SourceHash: "h1",
	}); err != nil {
		t.Fatalf("recordFirstRun: %v", err)
	}
	got, _, err = ReadFirstRun("widget-abc", "claudecode")
	if err != nil {
		t.Fatalf("ReadFirstRun: %v", err)
	}
	if got.At.IsZero() {
		t.Error("a zero At must be stamped, not stored zero")
	}
}

// TestReadFirstRunSurfacesACorruptDocument pins that a root document that cannot
// be read is returned as an error rather than reported as "not recorded": an
// unreadable record must not silently re-offer a decision already made.
func TestReadFirstRunSurfacesACorruptDocument(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if err := os.MkdirAll(configpaths.Get().UserStateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rootStateFileForTest(), []byte("{ corrupt: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, ok, err := ReadFirstRun("widget-abc", "opencode2")
	if err == nil {
		t.Fatal("ReadFirstRun over a corrupt document = nil error, want a read failure")
	}
	if ok {
		t.Error("a failed read reported a first run; want false")
	}
	if got != (state.FirstRunRecord{}) {
		t.Errorf("ReadFirstRun = %+v, want the zero record", got)
	}
}

// TestRecordFirstRunSurfacesACorruptDocument pins that a write onto an
// unreadable root document is returned as an error, not silently dropped: a
// failed record must reach the caller.
func TestRecordFirstRunSurfacesACorruptDocument(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if err := os.MkdirAll(configpaths.Get().UserStateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rootStateFileForTest(), []byte("{ corrupt: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := recordFirstRun("widget-abc", "opencode2", state.FirstRunRecord{Choice: state.FirstRunLearned})
	if err == nil {
		t.Fatal("recordFirstRun over a corrupt document = nil error, want a write failure")
	}
}
