package session

import (
	"context"
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/inoio/agents-sandbox/internal/sandbox/autogrow"
	"github.com/inoio/agents-sandbox/internal/sandbox/prepare"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// TestLogSupervisorOutcomeReportsTheExactStopReason pins the verbose report's
// exact lines: each confirmed step and each way supervision stopped is its own
// message, and a ceiling reached without growth never reads as "grew to 0 MiB".
func TestLogSupervisorOutcomeReportsTheExactStopReason(t *testing.T) {
	tests := []struct {
		name    string
		outcome autogrow.Outcome
		want    []string
	}{
		{
			name: "each confirmed step",
			outcome: autogrow.Outcome{
				Steps: []autogrow.Step{{FromMiB: 4096, ToMiB: 4301}, {FromMiB: 4301, ToMiB: 4516}},
			},
			want: []string{
				"memory auto-grow: 4096 MiB to 4301 MiB",
				"memory auto-grow: 4301 MiB to 4516 MiB",
			},
		},
		{
			name:    "unknown host figure",
			outcome: autogrow.Outcome{HostUnknown: true},
			want: []string{
				"memory auto-grow: host memory availability was unknown, so the host guard was not applied",
			},
		},
		{
			name:    "host skip",
			outcome: autogrow.Outcome{SkippedByHost: true},
			want:    []string{"memory auto-grow skipped a step: the host had no room to grow"},
		},
		{
			name:    "unconfirmed live limit",
			outcome: autogrow.Outcome{SkippedUnknownLimit: true},
			want:    []string{"memory auto-grow skipped a step: the live memory limit could not be confirmed"},
		},
		{
			name:    "apply error",
			outcome: autogrow.Outcome{Err: errors.New("guest refused")},
			want:    []string{"memory auto-grow stopped on error: guest refused"},
		},
		{
			name:    "unconfirmed step",
			outcome: autogrow.Outcome{Unconfirmed: true},
			want:    []string{"memory auto-grow stopped with an unconfirmed step"},
		},
		{
			name:    "ceiling without growth",
			outcome: autogrow.Outcome{CeilingMiB: 6144, AtCeiling: true},
			want: []string{
				"memory auto-grow stopped at the ceiling: the memory limit is already at or above the 6144 MiB ceiling",
			},
		},
		{
			name:    "ceiling after growth",
			outcome: autogrow.Outcome{CeilingMiB: 6144, GrownToMiB: 6144, AtCeiling: true},
			want:    []string{"memory auto-grow stopped at the ceiling: grew to 6144 MiB of 6144 MiB"},
		},
		{
			name:    "host skip reported with the ceiling stop",
			outcome: autogrow.Outcome{CeilingMiB: 6144, GrownToMiB: 6144, AtCeiling: true, SkippedByHost: true},
			want: []string{
				"memory auto-grow skipped a step: the host had no room to grow",
				"memory auto-grow stopped at the ceiling: grew to 6144 MiB of 6144 MiB",
			},
		},
		{
			name:    "nothing to report",
			outcome: autogrow.Outcome{},
			want:    []string{},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ui := &termiotest.Mock{}

			logSupervisorOutcome(tc.outcome, ui)

			if diff := cmp.Diff(tc.want, ui.VerboseCalls, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("verbose calls = %q, want %q (-want +got):\n%s", ui.VerboseCalls, tc.want, diff)
			}
		})
	}
}

// TestOfferBootMaxMiBIsThePreparedSessionsOfferMaximum pins that the repair
// offer's cap is the prepared session's offer maximum, not the live VM's
// maximum: on a kept VM after a host RAM increase the two differ, and a
// recreate honours the higher one.
func TestOfferBootMaxMiBIsThePreparedSessionsOfferMaximum(t *testing.T) {
	ses := &prepare.Session{BootMaxMemoryMiB: 8192, OfferBootMaxMemoryMiB: 16384}

	if got := supervisionFor(ses).offerBootMaxMiB(); got != 16384 {
		t.Errorf("offerBootMaxMiB = %d MiB, want the prepared session's 16384", got)
	}
}

// TestWithServeOnlyTerminalHandoffLeavesNilUnregistered pins the nil contract: a
// run without the CLI (a test or an embedding) registers no handoff, so the
// context stays usable and the release is a no-op.
func TestWithServeOnlyTerminalHandoffLeavesNilUnregistered(t *testing.T) {
	ctx := WithServeOnlyTerminalHandoff(context.Background(), nil)

	if ctx == nil {
		t.Fatal("WithServeOnlyTerminalHandoff(nil) returned a nil context")
	}
	if value := ctx.Value(serveOnlyTerminalHandoffKey{}); value != nil {
		t.Errorf("context holds %v under the handoff key, want nothing for a nil release", value)
	}
	releaseServeOnlyTerminal(ctx)
}
