package state

import (
	"strings"
	"testing"
)

// TestFirstRunDroppedFromYAMLWhenAbsent pins the omitempty contract: an empty
// registry is dropped from the document rather than written as an empty key.
func TestFirstRunDroppedFromYAMLWhenAbsent(t *testing.T) {
	data, err := marshalRootState(RootState{})
	if err != nil {
		t.Fatalf("marshalRootState: %v", err)
	}
	if strings.Contains(string(data), "first_runs:") {
		t.Fatalf("empty root state should omit first_runs:\n%s", data)
	}
}
