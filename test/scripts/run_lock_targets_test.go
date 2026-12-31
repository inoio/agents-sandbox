package scripts

import (
	"strings"
	"testing"
)

// TestRunLockTargets pins that the resource-bound targets take the shared
// per-checkout run lock: a mutation sweep and an integration run must not
// overlap an msb suite run or each other on one host.
func TestRunLockTargets(t *testing.T) {
	t.Parallel()
	const lock = "scripts/with-run-lock.sh"
	for _, target := range []string{"mutation", "test-integration"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			out := dryRunMake(t, target)
			if !strings.Contains(out, lock) {
				t.Errorf("make -n %s does not run under %s:\n%s", target, lock, out)
			}
		})
	}
}
