package session

import (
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
