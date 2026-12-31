//go:build !msb

package journeys

import "os"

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
