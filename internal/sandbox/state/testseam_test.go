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
	k := testKey()

	sentinel := errors.New("override boom")
	restore := OverrideStateWriteForTest(func(string, []byte) error { return sentinel })
	t.Cleanup(restore)

	_, err := WithRootState(true, func(txn *RootTxn) error { return txn.Commit() })
	if !errors.Is(err, sentinel) {
		t.Fatalf("WithRootState under the override = %v, want %v", err, sentinel)
	}
	if err := WithHomeState(k, func(*HomeState, bool) (bool, error) { return true, nil }); !errors.Is(err, sentinel) {
		t.Fatalf("WithHomeState under the override = %v, want %v", err, sentinel)
	}

	restore()

	if _, err := WithRootState(true, func(txn *RootTxn) error { return txn.Commit() }); err != nil {
		t.Fatalf("WithRootState after restore = %v, want nil", err)
	}
	if err := WithHomeState(k, func(*HomeState, bool) (bool, error) { return true, nil }); err != nil {
		t.Fatalf("WithHomeState after restore = %v, want nil", err)
	}
}
