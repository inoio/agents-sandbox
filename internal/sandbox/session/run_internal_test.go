package session

import (
	"errors"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/autogrow"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// TestLogSupervisorOutcomeReportsHostSkipAlongsideTheStopReason pins the
// non-terminal host skip: a session that skipped a step and later stopped at the
// ceiling reports both, because the skip is recorded and reported once after
// the session regardless of how supervision ended.
func TestLogSupervisorOutcomeReportsHostSkipAlongsideTheStopReason(t *testing.T) {
	ui := &termiotest.Mock{}

	logSupervisorOutcome(autogrow.Outcome{
		CeilingMiB: 6144, GrownToMiB: 6144, AtCeiling: true, SkippedByHost: true,
	}, ui)

	report := strings.Join(ui.VerboseCalls, "\n")
	if !strings.Contains(report, "skipped a step") {
		t.Errorf("verbose calls %q do not report the host skip", ui.VerboseCalls)
	}
	if !strings.Contains(report, "stopped at the ceiling") {
		t.Errorf("verbose calls %q do not report the ceiling stop", ui.VerboseCalls)
	}
}

// TestLogSupervisorOutcomeReportsEachRecordedEvent pins the verbose report's
// independent flags and stop-reason switch: every confirmed step, an unapplied
// host guard, a host skip, and each way supervision stopped are reported.
func TestLogSupervisorOutcomeReportsEachRecordedEvent(t *testing.T) {
	tests := []struct {
		name    string
		outcome autogrow.Outcome
		want    string
	}{
		{
			name:    "confirmed step",
			outcome: autogrow.Outcome{Steps: []autogrow.Step{{FromMiB: 4096, ToMiB: 4301}}},
			want:    "4096 MiB to 4301 MiB",
		},
		{
			name:    "unknown host figure",
			outcome: autogrow.Outcome{HostUnknown: true},
			want:    "host memory availability was unknown, so the host guard was not applied",
		},
		{
			name:    "host skip",
			outcome: autogrow.Outcome{SkippedByHost: true},
			want:    "the host had no room to grow",
		},
		{
			name:    "apply error",
			outcome: autogrow.Outcome{Err: errors.New("guest refused")},
			want:    "stopped on error: guest refused",
		},
		{
			name:    "unconfirmed step",
			outcome: autogrow.Outcome{Unconfirmed: true},
			want:    "stopped with an unconfirmed step",
		},
		{
			name:    "ceiling without growth",
			outcome: autogrow.Outcome{CeilingMiB: 6144, AtCeiling: true},
			want:    "already at or above the 6144 MiB ceiling",
		},
		{
			name:    "ceiling after growth",
			outcome: autogrow.Outcome{CeilingMiB: 6144, GrownToMiB: 6144, AtCeiling: true},
			want:    "grew to 6144 MiB of 6144 MiB",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ui := &termiotest.Mock{}
			logSupervisorOutcome(tc.outcome, ui)
			if report := strings.Join(ui.VerboseCalls, "\n"); !strings.Contains(report, tc.want) {
				t.Errorf("verbose calls %q do not report %q", ui.VerboseCalls, tc.want)
			}
		})
	}
}
