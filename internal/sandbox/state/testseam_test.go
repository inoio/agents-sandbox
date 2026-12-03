package state

import (
	"errors"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
)

// TestOverrideStateWriteForTestInstallsAndRestores pins the seam's contract: it
// replaces the state writer both funnels use so a caller can force a write
// failure, and the returned function restores the previous writer.
func TestOverrideStateWriteForTestInstallsAndRestores(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	sentinel := errors.New("override boom")
	restore := OverrideStateWriteForTest(func(string, []byte) error { return sentinel })
	record := FirstRunRecord{Choice: FirstRunManual}

	if err := RecordFirstRun("widget-abc", "opencode", record); !errors.Is(err, sentinel) {
		t.Fatalf("RecordFirstRun under the override = %v, want %v", err, sentinel)
	}

	restore()

	if err := RecordFirstRun("widget-abc", "opencode", record); err != nil {
		t.Fatalf("RecordFirstRun after restore = %v, want nil", err)
	}
}
