//go:build !msb

package journeys

import (
	"os"
	"testing"
)

// applyHostTimeoutFactor pins the untagged host-side tests to the production
// timeouts. AGENTS_SANDBOX_MSB_TIMEOUT_FACTOR stretches budgets for a real VM
// boot, which a local shell child never needs; inheriting it only multiplies
// the polls these tests wait through.
func applyHostTimeoutFactor() {
	if err := os.Setenv(
		"AGENTS_SANDBOX_MSB_TIMEOUT_FACTOR",
		"1",
	); err != nil { //testenv:allow TestMain pins the host-side suite's timeout factor
		panic(err)
	}
}

// TestApplyHostTimeoutFactorPinsProductionTimeouts pins the untagged host-side
// suite's reset: an inherited smoke timeout factor must not stretch local shell
// budgets. Not parallel: it writes the process environment, which t.Setenv
// restores when the test finishes.
func TestApplyHostTimeoutFactorPinsProductionTimeouts(t *testing.T) {
	t.Setenv("AGENTS_SANDBOX_MSB_TIMEOUT_FACTOR", "3")
	applyHostTimeoutFactor()
	if got := os.Getenv(
		"AGENTS_SANDBOX_MSB_TIMEOUT_FACTOR",
	); got != "1" { //testenv:allow asserts the host timeout factor reset
		t.Errorf("AGENTS_SANDBOX_MSB_TIMEOUT_FACTOR = %q, want %q", got, "1")
	}
}
