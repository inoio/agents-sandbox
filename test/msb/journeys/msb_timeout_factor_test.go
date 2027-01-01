//go:build msb

package journeys

import (
	"os"
	"testing"
)

// applyHostTimeoutFactor is a no-op under the msb tag: the real VM journeys
// keep the smoke suite's host-supplied timeout factor.
func applyHostTimeoutFactor() {}

// TestApplyHostTimeoutFactorKeepsSmokeTimeoutFactor pins that the msb-tagged
// suite leaves the host-supplied timeout factor in place. Not parallel: it
// writes the process environment, which t.Setenv restores when the test
// finishes.
func TestApplyHostTimeoutFactorKeepsSmokeTimeoutFactor(t *testing.T) {
	t.Setenv("AGENTS_SANDBOX_MSB_TIMEOUT_FACTOR", "3")
	applyHostTimeoutFactor()
	if got := os.Getenv("AGENTS_SANDBOX_MSB_TIMEOUT_FACTOR"); got != "3" {
		t.Errorf("AGENTS_SANDBOX_MSB_TIMEOUT_FACTOR = %q, want %q", got, "3")
	}
}
