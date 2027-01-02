package deadcodecheck

import (
	"testing"

	mocks "github.com/inoio/agents-sandbox/internal/testutil/mocks"
)

// TestMain installs the fail-fast seam defaults. This package reaches no seam
// itself, but the test-isolation contract requires every test package to
// install the families its import graph allows.
func TestMain(m *testing.M) {
	mocks.InitFailFastMocks(m)
}

// TestCheckIgnoresFindingsUnderTest asserts the gate never reports an
// unreachable function under test/: non-test .go files there are test code, so
// nothing in a main package is meant to reach them.
func TestCheckIgnoresFindingsUnderTest(t *testing.T) {
	t.Parallel()
	findings := []Finding{
		{File: "test/msb/driver/spec.go", Function: "HarnessSpec", Line: 10},
		{File: "internal/sandbox/dead.go", Function: "Dead", Line: 20},
	}

	diagnosis := Check(findings, nil, false)

	if len(diagnosis.Unmarked) != 1 {
		t.Fatalf("unmarked findings = %d, want 1: %+v", len(diagnosis.Unmarked), diagnosis.Unmarked)
	}
	if got := diagnosis.Unmarked[0].File; got != "internal/sandbox/dead.go" {
		t.Errorf("reported file = %q, want the finding under internal/", got)
	}
}
