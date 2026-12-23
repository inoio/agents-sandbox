package guest

import (
	"slices"
	"testing"
)

func TestHelperContractConstants(t *testing.T) {
	if HelperPath != "/usr/libexec/agents-sandbox/agents-sandbox-guest" {
		t.Fatalf("HelperPath = %q, want /usr/libexec/agents-sandbox/agents-sandbox-guest", HelperPath)
	}
	want := []int{0, 1, 2, 3, 4, 5}
	got := []int{ExitOK, ExitFailure, ExitUsage, ExitConnect, ExitTimeout, ExitHTTPStatus}
	if !slices.Equal(got, want) {
		t.Fatalf("exit codes = %v, want %v", got, want)
	}
}
