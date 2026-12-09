package autogrow

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// recordingResizer records every modification and reports the memory operation
// it accepted as applied. The apply hook runs inside ModifyWithResizeTracking so
// a test can hold a step in flight.
type recordingResizer struct {
	mu           sync.Mutex
	calls        []msb.ModifyOptions
	apply        func(context.Context) error
	noOperations bool
	entered      chan struct{}
}

func newRecordingResizer() *recordingResizer {
	return &recordingResizer{entered: make(chan struct{}, 1)}
}

func (r *recordingResizer) ModifyWithResizeTracking(
	ctx context.Context,
	opts msb.ModifyOptions,
) (*msb.SandboxModificationResult, error) {
	r.mu.Lock()
	r.calls = append(r.calls, opts)
	r.mu.Unlock()
	select {
	case r.entered <- struct{}{}:
	default:
	}
	if r.noOperations {
		return &msb.SandboxModificationResult{}, nil
	}
	if r.apply != nil {
		if err := r.apply(ctx); err != nil {
			return nil, err
		}
	}
	return &msb.SandboxModificationResult{
		Operations: []msb.ResizeOperation{{
			Status: msb.ResizeStatus{Resource: msb.ResizeResourceMemory},
		}},
	}, nil
}

func (r *recordingResizer) WaitForResizeOperations(
	context.Context,
	[]msb.ResizeOperation,
	time.Duration,
) ([]msb.ResizeStatus, error) {
	return []msb.ResizeStatus{{
		Resource: msb.ResizeResourceMemory,
		State:    msb.ResizeConvergenceApplied,
	}}, nil
}

func (r *recordingResizer) recorded() []msb.ModifyOptions {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]msb.ModifyOptions(nil), r.calls...)
}

// stubHostAvailableMiB pins the host guard's read for one test.
func stubHostAvailableMiB(t *testing.T, availableMiB uint32) {
	t.Helper()
	previous := hostAvailableMiB
	hostAvailableMiB = func() (uint32, bool) { return availableMiB, true }
	t.Cleanup(func() { hostAvailableMiB = previous })
}

// tripMetrics is a sample whose usage trips the growth threshold against a 4 GiB
// limit.
func tripMetrics() *msb.Metrics {
	return &msb.Metrics{
		MemoryBytes:      uint64(3300) << 20,
		MemoryLimitBytes: uint64(4096) << 20,
	}
}

// awaitEvaluation blocks until the supervisor has finished one evaluation of the
// newest sample, so the assertions do not depend on timing.
func awaitEvaluation(t *testing.T, s *Supervisor) {
	t.Helper()
	select {
	case <-s.evaluated:
	case <-time.After(2 * time.Second):
		t.Fatal("supervisor did not evaluate the sample")
	}
}

// TestSupervisorGrowsOnTrip grows once by one 5 % step and reports the applied
// target.
func TestSupervisorGrowsOnTrip(t *testing.T) {
	stubHostAvailableMiB(t, 1<<16)
	resizer := newRecordingResizer()
	supervisor := Start(context.Background(), resizer, Config{CeilingMiB: 8192}, termio.DiscardLogger())

	supervisor.Observe(tripMetrics())
	awaitEvaluation(t, supervisor)
	outcome := supervisor.Stop()

	calls := resizer.recorded()
	if len(calls) != 1 {
		t.Fatalf("modify calls = %d; want 1", len(calls))
	}
	if calls[0].MemoryMiB != 4301 {
		t.Errorf("modify MemoryMiB = %d; want 4301", calls[0].MemoryMiB)
	}
	if calls[0].Policy != msb.ModificationPolicyNoRestart {
		t.Errorf("modify policy = %q; want %q", calls[0].Policy, msb.ModificationPolicyNoRestart)
	}
	if outcome.GrownToMiB != 4301 {
		t.Errorf("GrownToMiB = %d; want 4301", outcome.GrownToMiB)
	}
	if len(outcome.Steps) != 1 || outcome.Steps[0] != (Step{FromMiB: 4096, ToMiB: 4301}) {
		t.Errorf("Steps = %+v; want one 4096 -> 4301 step", outcome.Steps)
	}
	if outcome.AtCeiling || outcome.SkippedByHost || outcome.Unconfirmed || outcome.Err != nil {
		t.Errorf("unexpected stop state: %+v", outcome)
	}
}

// TestSupervisorStopsAtCeiling clamps the step to the ceiling and reports the
// ceiling as reached.
func TestSupervisorStopsAtCeiling(t *testing.T) {
	stubHostAvailableMiB(t, 1<<16)
	resizer := newRecordingResizer()
	supervisor := Start(context.Background(), resizer, Config{CeilingMiB: 4200}, termio.DiscardLogger())

	supervisor.Observe(tripMetrics())
	awaitEvaluation(t, supervisor)
	outcome := supervisor.Stop()

	calls := resizer.recorded()
	if len(calls) != 1 {
		t.Fatalf("modify calls = %d; want 1", len(calls))
	}
	if calls[0].MemoryMiB != 4200 {
		t.Errorf("modify MemoryMiB = %d; want the 4200 ceiling", calls[0].MemoryMiB)
	}
	if outcome.GrownToMiB != 4200 {
		t.Errorf("GrownToMiB = %d; want 4200", outcome.GrownToMiB)
	}
	if !outcome.AtCeiling {
		t.Errorf("AtCeiling = false; want true (%+v)", outcome)
	}
}

// TestSupervisorSkipsUnknownLimit never grows from a sample whose limit is
// unknown.
func TestSupervisorSkipsUnknownLimit(t *testing.T) {
	stubHostAvailableMiB(t, 1<<16)
	resizer := newRecordingResizer()
	supervisor := Start(context.Background(), resizer, Config{CeilingMiB: 8192}, termio.DiscardLogger())

	supervisor.Observe(&msb.Metrics{MemoryBytes: uint64(4000) << 20})
	awaitEvaluation(t, supervisor)
	outcome := supervisor.Stop()

	if calls := resizer.recorded(); len(calls) != 0 {
		t.Errorf("modify calls = %d; want 0 for an unknown limit", len(calls))
	}
	if outcome.GrownToMiB != 0 || outcome.AtCeiling || outcome.SkippedByHost || outcome.Err != nil {
		t.Errorf("unexpected outcome: %+v", outcome)
	}
}

// TestSupervisorStopsOnNonApplied stops after one failed modification and keeps
// the error.
func TestSupervisorStopsOnNonApplied(t *testing.T) {
	stubHostAvailableMiB(t, 1<<16)
	resizer := newRecordingResizer()
	resizer.apply = func(context.Context) error { return errors.New("guest refused") }
	supervisor := Start(context.Background(), resizer, Config{CeilingMiB: 8192}, termio.DiscardLogger())

	supervisor.Observe(tripMetrics())
	awaitEvaluation(t, supervisor)
	outcome := supervisor.Stop()

	if calls := resizer.recorded(); len(calls) != 1 {
		t.Errorf("modify calls = %d; want 1", len(calls))
	}
	if outcome.Err == nil {
		t.Errorf("Err = nil; want the modification error")
	}
	if len(outcome.Steps) != 0 || outcome.GrownToMiB != 0 {
		t.Errorf("steps recorded despite the error: %+v", outcome)
	}
}

// TestSupervisorHostReserve refuses to grow when the host cannot spare the step
// plus its reserve.
func TestSupervisorHostReserve(t *testing.T) {
	deltaMiB := StepMiB(4096)
	stubHostAvailableMiB(t, deltaMiB+hostReserveMiB-1)
	resizer := newRecordingResizer()
	supervisor := Start(context.Background(), resizer, Config{CeilingMiB: 8192}, termio.DiscardLogger())

	supervisor.Observe(tripMetrics())
	awaitEvaluation(t, supervisor)
	outcome := supervisor.Stop()

	if calls := resizer.recorded(); len(calls) != 0 {
		t.Errorf("modify calls = %d; want 0 when the host reserve is not met", len(calls))
	}
	if !outcome.SkippedByHost {
		t.Errorf("SkippedByHost = false; want true (%+v)", outcome)
	}
	if outcome.GrownToMiB != 0 || outcome.Err != nil {
		t.Errorf("unexpected outcome: %+v", outcome)
	}
}

// TestSupervisorDisabled starts no work with a zero ceiling and reports nothing.
func TestSupervisorDisabled(t *testing.T) {
	stubHostAvailableMiB(t, 1<<16)
	resizer := newRecordingResizer()
	supervisor := Start(context.Background(), resizer, Config{}, termio.DiscardLogger())

	select {
	case <-supervisor.done:
	default:
		t.Fatal("disabled supervisor started a goroutine")
	}
	supervisor.Observe(tripMetrics())
	outcome := supervisor.Stop()

	if calls := resizer.recorded(); len(calls) != 0 {
		t.Errorf("modify calls = %d; want 0 when disabled", len(calls))
	}
	if outcome.GrownToMiB != 0 || len(outcome.Steps) != 0 || outcome.AtCeiling ||
		outcome.SkippedByHost || outcome.Unconfirmed || outcome.Err != nil {
		t.Errorf("outcome = %+v; want the zero value", outcome)
	}
}

// TestSupervisorUnconfirmedAtStop marks a step that outlives the teardown grace
// period unconfirmed and never reports it as grown.
func TestSupervisorUnconfirmedAtStop(t *testing.T) {
	stubHostAvailableMiB(t, 1<<16)
	previousStopTimeout := stopTimeout
	stopTimeout = 10 * time.Millisecond
	t.Cleanup(func() { stopTimeout = previousStopTimeout })

	entered := make(chan struct{})
	release := make(chan struct{})
	resizer := newRecordingResizer()
	resizer.apply = func(context.Context) error {
		close(entered)
		<-release
		return nil
	}
	supervisor := Start(context.Background(), resizer, Config{CeilingMiB: 8192}, termio.DiscardLogger())
	supervisor.Observe(tripMetrics())

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("supervisor did not start the step")
	}
	outcome := supervisor.Stop()
	if !outcome.Unconfirmed {
		t.Errorf("Unconfirmed = false; want true (%+v)", outcome)
	}
	if outcome.GrownToMiB != 0 || len(outcome.Steps) != 0 {
		t.Errorf("unconfirmed step reported as grown: %+v", outcome)
	}

	close(release)
	select {
	case <-supervisor.done:
	case <-time.After(2 * time.Second):
		t.Fatal("supervisor goroutine did not exit after the step returned")
	}
	if again := supervisor.Stop(); again.Unconfirmed != outcome.Unconfirmed || again.GrownToMiB != 0 {
		t.Errorf("second Stop = %+v; want the same unconfirmed outcome", again)
	}
}

// TestSupervisorNilResizerDisabled starts no work when there is no resizer.
func TestSupervisorNilResizerDisabled(t *testing.T) {
	supervisor := Start(context.Background(), nil, Config{CeilingMiB: 8192}, termio.DiscardLogger())

	select {
	case <-supervisor.done:
	default:
		t.Fatal("supervisor with a nil resizer started a goroutine")
	}
	supervisor.Observe(tripMetrics())
	outcome := supervisor.Stop()

	if outcome.GrownToMiB != 0 || len(outcome.Steps) != 0 || outcome.AtCeiling ||
		outcome.SkippedByHost || outcome.Unconfirmed || outcome.Err != nil {
		t.Errorf("outcome = %+v; want the zero value", outcome)
	}
}

// TestSupervisorUnknownHostAvailability grows without the host guard when the
// host figure is unknown, records the unguarded growth on the outcome, and
// writes nothing to the terminal while the supervisor runs.
func TestSupervisorUnknownHostAvailability(t *testing.T) {
	previous := hostAvailableMiB
	hostAvailableMiB = func() (uint32, bool) { return 0, false }
	t.Cleanup(func() { hostAvailableMiB = previous })

	resizer := newRecordingResizer()
	ui := termiotest.NewTestMock(t)
	supervisor := Start(context.Background(), resizer, Config{CeilingMiB: 8192}, &ui)

	supervisor.Observe(tripMetrics())
	awaitEvaluation(t, supervisor)
	outcome := supervisor.Stop()

	calls := resizer.recorded()
	if len(calls) != 1 || calls[0].MemoryMiB != 4301 {
		t.Fatalf("modify calls = %+v; want one 4301 MiB growth", calls)
	}
	if !outcome.HostUnknown || outcome.SkippedByHost || outcome.GrownToMiB != 4301 {
		t.Errorf("outcome = %+v; want growth with the host guard unapplied and HostUnknown set", outcome)
	}
	if len(ui.VerboseCalls) != 0 || len(ui.InfoCalls) != 0 || len(ui.WarnCalls) != 0 {
		t.Errorf(
			"terminal writes during supervision: verbose %q info %q warn %q, want none",
			ui.VerboseCalls, ui.InfoCalls, ui.WarnCalls,
		)
	}
}

// TestSupervisorNothingStagedIsNotGrowth stops when the runtime accepted no live
// operation, so an unapplied change is never reported as grown.
func TestSupervisorNothingStagedIsNotGrowth(t *testing.T) {
	stubHostAvailableMiB(t, 1<<16)
	resizer := newRecordingResizer()
	resizer.noOperations = true
	supervisor := Start(context.Background(), resizer, Config{CeilingMiB: 8192}, termio.DiscardLogger())

	supervisor.Observe(tripMetrics())
	awaitEvaluation(t, supervisor)
	outcome := supervisor.Stop()

	if calls := resizer.recorded(); len(calls) != 1 {
		t.Errorf("modify calls = %d; want 1", len(calls))
	}
	if outcome.GrownToMiB != 0 || len(outcome.Steps) != 0 {
		t.Errorf("unstaged change reported as grown: %+v", outcome)
	}
	if outcome.Err == nil {
		t.Error("Err = nil; want the not-staged report")
	}
}

// TestSupervisorCanceledApplyIsUnconfirmed records an apply that fails because
// teardown canceled it as unconfirmed rather than as an apply error.
func TestSupervisorCanceledApplyIsUnconfirmed(t *testing.T) {
	stubHostAvailableMiB(t, 1<<16)
	entered := make(chan struct{})
	resizer := newRecordingResizer()
	resizer.apply = func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	}
	supervisor := Start(context.Background(), resizer, Config{CeilingMiB: 8192}, termio.DiscardLogger())
	supervisor.Observe(tripMetrics())

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("supervisor did not start the step")
	}
	outcome := supervisor.Stop()

	if !outcome.Unconfirmed {
		t.Errorf("Unconfirmed = false; want true (%+v)", outcome)
	}
	if outcome.Err != nil {
		t.Errorf("Err = %v; want nil for a teardown-canceled apply", outcome.Err)
	}
	if outcome.GrownToMiB != 0 || len(outcome.Steps) != 0 {
		t.Errorf("canceled apply reported as grown: %+v", outcome)
	}
}
