package state

import (
	"encoding/hex"
	"testing"
)

// TestNewPendingTokenMintsDistinctHexTokens pins the pending-record token
// format: random 16-byte hex strings that differ between calls.
func TestNewPendingTokenMintsDistinctHexTokens(t *testing.T) {
	first := NewPendingToken()
	second := NewPendingToken()
	for name, token := range map[string]string{"first": first, "second": second} {
		if len(token) != 32 {
			t.Fatalf("%s token length = %d, want 32 hex characters", name, len(token))
		}
		if _, err := hex.DecodeString(token); err != nil {
			t.Fatalf("%s token = %q, want hex: %v", name, token, err)
		}
	}
	if first == second {
		t.Fatalf("two tokens = %q, want distinct tokens", first)
	}
}
