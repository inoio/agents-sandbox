package agent

import "testing"

// TestRegisteredAgentsHaveBinaryNames guards image provenance: every profile
// names its binary explicitly rather than deriving it from a version probe.
func TestRegisteredAgentsHaveBinaryNames(t *testing.T) {
	for _, name := range Names() {
		t.Run(name, func(t *testing.T) {
			a, _ := Lookup(name)
			if a.ImageSpec().BinaryName == "" {
				t.Errorf("agent %q has empty ImageSpec.BinaryName", name)
			}
		})
	}
}
