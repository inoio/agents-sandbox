package guest

import (
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestHelperContractConstants(t *testing.T) {
	if HelperPath != "/opt/agents-sandbox/libexec/agents-sandbox-guest" {
		t.Fatalf("HelperPath = %q, want /opt/agents-sandbox/libexec/agents-sandbox-guest", HelperPath)
	}
	want := []int{0, 1, 2, 3, 4, 5}
	got := []int{ExitOK, ExitFailure, ExitUsage, ExitConnect, ExitTimeout, ExitHTTPStatus}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("exit codes = %v, want %v (-want +got):\n%s", got, want, diff)
	}
	// Images already built carry these names in their hook files.
	events := []string{EventDone, EventInput, EventError}
	if diff := cmp.Diff([]string{"done", "input", "error"}, events); diff != "" {
		t.Fatalf("events = %v, want %v (-want +got):\n%s", events, []string{"done", "input", "error"}, diff)
	}
}
