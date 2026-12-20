package learnapply

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// rootStateFileForTest returns the launcher-global root state file's path under
// the mocked config paths.
func rootStateFileForTest() string {
	return filepath.Join(configpaths.Get().UserStateDir(), "state.yaml")
}

func TestLearnDecline(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	if err := recordLearnDecline("widget-abc", "h1"); err != nil {
		t.Fatalf("recordLearnDecline: %v", err)
	}

	declined, err := learnDeclined("widget-abc", "h1")
	if err != nil {
		t.Fatalf("learnDeclined: %v", err)
	}
	if !declined {
		t.Error("the recorded evidence hash must be declined")
	}

	declined, err = learnDeclined("widget-abc", "h2")
	if err != nil {
		t.Fatalf("learnDeclined: %v", err)
	}
	if declined {
		t.Error("changed evidence must re-arm the finding")
	}

	declined, err = learnDeclined("widget-xyz", "h1")
	if err != nil {
		t.Fatalf("learnDeclined: %v", err)
	}
	if declined {
		t.Error("a decline must not leak across repo slugs")
	}
}

// TestRecordLearnDeclineIsIdempotent pins that recording an already-recorded
// hash appends nothing: the finding stays declined once and the entry keeps its
// original timestamp.
func TestRecordLearnDeclineIsIdempotent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	if err := recordLearnDecline("widget-abc", "h1"); err != nil {
		t.Fatalf("recordLearnDecline: %v", err)
	}
	before, err := state.ReadRootState()
	if err != nil {
		t.Fatalf("ReadRootState: %v", err)
	}
	recorded := before.LearnDeclines["widget-abc"][0]

	if err := recordLearnDecline("widget-abc", "h1"); err != nil {
		t.Fatalf("recordLearnDecline: %v", err)
	}
	after, err := state.ReadRootState()
	if err != nil {
		t.Fatalf("ReadRootState: %v", err)
	}
	declines := after.LearnDeclines["widget-abc"]
	if len(declines) != 1 {
		t.Fatalf("LearnDeclines[widget-abc] = %+v, want one entry", declines)
	}
	if !declines[0].At.Equal(recorded.At) {
		t.Errorf("the duplicate record rewrote At: %v → %v", recorded.At, declines[0].At)
	}
}

func TestRecordLearnDeclineDistinctHashesAccumulate(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	for _, hash := range []string{"h1", "h2"} {
		if err := recordLearnDecline("widget-abc", hash); err != nil {
			t.Fatalf("recordLearnDecline(%s): %v", hash, err)
		}
	}
	got, err := state.ReadRootState()
	if err != nil {
		t.Fatalf("ReadRootState: %v", err)
	}
	if len(got.LearnDeclines["widget-abc"]) != 2 {
		t.Fatalf("LearnDeclines[widget-abc] = %+v, want both hashes", got.LearnDeclines["widget-abc"])
	}
	for _, hash := range []string{"h1", "h2"} {
		declined, err := learnDeclined("widget-abc", hash)
		if err != nil {
			t.Fatalf("learnDeclined(%s): %v", hash, err)
		}
		if !declined {
			t.Errorf("%s must be declined", hash)
		}
	}
}

// TestLearnDeclineAbsentIsNotDeclined pins the missing-document and
// missing-slug read path: a finding is proposed until a decline is recorded.
func TestLearnDeclineAbsentIsNotDeclined(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	declined, err := learnDeclined("widget-abc", "h1")
	if err != nil {
		t.Fatalf("learnDeclined: %v", err)
	}
	if declined {
		t.Error("nothing recorded yet, so nothing can be declined")
	}
}

// TestLearnDeclinedSurfacesACorruptDocument pins that a root document that
// cannot be read is returned as an error rather than reported as "not declined":
// an unreadable decline memory must not silently re-propose a declined finding.
func TestLearnDeclinedSurfacesACorruptDocument(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if err := os.MkdirAll(configpaths.Get().UserStateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rootStateFileForTest(), []byte("{ corrupt: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	declined, err := learnDeclined("widget-abc", "h1")
	if err == nil {
		t.Fatal("learnDeclined over a corrupt document = nil error, want a read failure")
	}
	if declined {
		t.Error("a failed read reported the finding as declined; want false")
	}
}

// TestRecordLearnDeclineAbsentDocumentCreatesTheRegistry covers the write path
// when nothing was recorded before: the registry is initialized and persisted.
func TestRecordLearnDeclineAbsentDocumentCreatesTheRegistry(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	if err := recordLearnDecline("widget-abc", "h1"); err != nil {
		t.Fatalf("recordLearnDecline: %v", err)
	}
	got, err := state.ReadRootState()
	if err != nil {
		t.Fatalf("ReadRootState: %v", err)
	}
	if len(got.LearnDeclines) != 1 {
		t.Fatalf("LearnDeclines = %+v, want one slug", got.LearnDeclines)
	}
}
