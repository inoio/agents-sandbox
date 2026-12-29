package termio_test

import (
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func TestBackgroundProgressMapsLevelsAndSuppressesSpinners(t *testing.T) {
	reporter := &termiotest.Mock{}
	progress := termio.BackgroundProgress(reporter)

	progress.Info("info msg")
	progress.Infof("info %d", 1)
	progress.Warn("warn msg")
	progress.Warnf("warn %d", 2)
	progress.Error("error msg", errors.New("boom"))
	progress.Errorf("error %d", 3)
	progress.Verbose("verbose msg")
	progress.Verbosef("verbose %d", 4)
	spin := progress.Spinner("spin")
	spinf := progress.Spinnerf("spin %d", 5)
	spin.Stop()
	spinf.StopError(errors.New("nope"))

	if diff := cmp.Diff([]string{"info msg", "info 1", "verbose msg", "verbose 4"}, reporter.VerboseCalls); diff != "" {
		t.Errorf(
			"VerboseCalls = %v, want %v (-want +got):\n%s",
			reporter.VerboseCalls,
			[]string{"info msg", "info 1", "verbose msg", "verbose 4"},
			diff,
		)
	}
	wantWarn := []string{"warn msg", "warn 2", "error msg: boom", "error 3"}
	if diff := cmp.Diff(wantWarn, reporter.WarnCalls); diff != "" {
		t.Errorf("WarnCalls = %v, want %v (-want +got):\n%s", reporter.WarnCalls, wantWarn, diff)
	}
	if len(reporter.InfoCalls) != 0 {
		t.Errorf("InfoCalls = %v, want none", reporter.InfoCalls)
	}
	if len(reporter.ErrorCalls) != 0 {
		t.Errorf("ErrorCalls = %v, want none", reporter.ErrorCalls)
	}
	if len(reporter.SpinnerCalls) != 0 || reporter.SpinnerStops != 0 || len(reporter.SpinnerStopErrors) != 0 {
		t.Errorf(
			"spinner activity = (calls %v, stops %d, errors %v), want none",
			reporter.SpinnerCalls,
			reporter.SpinnerStops,
			reporter.SpinnerStopErrors,
		)
	}
}
