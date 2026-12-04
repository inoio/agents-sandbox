package state

import (
	"os"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
)

// TestRootStateOmitsEmptyLearnDeclines pins the omitempty contract: an empty
// registry is dropped from the document rather than written as an empty key.
func TestRootStateOmitsEmptyLearnDeclines(t *testing.T) {
	data, err := marshalRootState(RootState{})
	if err != nil {
		t.Fatalf("marshalRootState: %v", err)
	}
	if strings.Contains(string(data), "learn_declines:") {
		t.Fatalf("empty root state should omit learn_declines:\n%s", data)
	}
}

func TestLearnDeclineWireKeys(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if _, err := WithRootState(true, func(txn *RootTxn) error {
		txn.State().LearnDeclines = map[string][]LearnDecline{
			"widget-abc": {{EvidenceHash: "h1", At: now().UTC()}},
		}
		return txn.Commit()
	}); err != nil {
		t.Fatalf("seed root state: %v", err)
	}

	data, err := os.ReadFile(rootStateFile())
	if err != nil {
		t.Fatalf("read root state: %v", err)
	}
	var raw map[string]any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	declines, ok := raw["learn_declines"].(map[string]any)
	if !ok {
		t.Fatalf("learn_declines = %v, want a mapping:\n%s", raw["learn_declines"], data)
	}
	entries, ok := declines["widget-abc"].([]any)
	if !ok || len(entries) != 1 {
		t.Fatalf("learn_declines.widget-abc = %v, want one entry", declines["widget-abc"])
	}
	entry, ok := entries[0].(map[string]any)
	if !ok {
		t.Fatalf("entry = %v, want a mapping", entries[0])
	}
	if entry["evidence_hash"] != "h1" {
		t.Errorf("evidence_hash = %v, want h1", entry["evidence_hash"])
	}
	if _, ok := entry["at"]; !ok {
		t.Error("at key missing")
	}
}
