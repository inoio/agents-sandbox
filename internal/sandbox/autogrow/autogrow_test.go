package autogrow

import (
	"context"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/pressure"
)

// recordingResizer records every modification and reports the memory operation
// it accepted as applied. The apply hook runs inside ModifyWithResizeTracking so
// a test can hold a step in flight.
type recordingResizer struct {
	mu           sync.Mutex
	calls        []msb.ModifyOptions
	apply        func(context.Context) error
	noOperations bool
	waitErr      error
	waitStatuses []msb.ResizeStatus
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
	r.mu.Lock()
	statuses := r.waitStatuses
	waitErr := r.waitErr
	r.mu.Unlock()
	if statuses == nil {
		statuses = []msb.ResizeStatus{{
			Resource: msb.ResizeResourceMemory,
			State:    msb.ResizeConvergenceApplied,
		}}
	}
	return statuses, waitErr
}

func (r *recordingResizer) recorded() []msb.ModifyOptions {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]msb.ModifyOptions(nil), r.calls...)
}

// hostPlenty reports a host with ample memory.
func hostPlenty() func() (uint32, bool) {
	return func() (uint32, bool) { return 1 << 16, true }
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
	resizer := newRecordingResizer()
	supervisor := Start(context.Background(), resizer, Config{CeilingMiB: 8192, HostAvailableMiB: hostPlenty()})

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
	resizer := newRecordingResizer()
	supervisor := Start(context.Background(), resizer, Config{CeilingMiB: 4200, HostAvailableMiB: hostPlenty()})

	supervisor.Observe(tripMetrics())
	awaitEvaluation(t, supervisor)
	// A ceiling stop ends the loop without waiting for Stop.
	select {
	case <-supervisor.done:
	case <-time.After(2 * time.Second):
		t.Fatal("the supervisor kept running after reaching the ceiling")
	}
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
	resizer := newRecordingResizer()
	supervisor := Start(context.Background(), resizer, Config{CeilingMiB: 8192, HostAvailableMiB: hostPlenty()})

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
	resizer := newRecordingResizer()
	resizer.apply = func(context.Context) error { return errors.New("guest refused") }
	supervisor := Start(context.Background(), resizer, Config{CeilingMiB: 8192, HostAvailableMiB: hostPlenty()})

	supervisor.Observe(tripMetrics())
	awaitEvaluation(t, supervisor)
	// An apply error is a stop, not a recoverable skip: the loop ends without Stop.
	select {
	case <-supervisor.done:
	case <-time.After(2 * time.Second):
		t.Fatal("the supervisor kept running after an apply error")
	}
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

// TestSupervisorHostReserveSkipsOneStepAndKeepsRunning pins the host budget as a
// per-step precondition: a skipped step is recorded but does not disable the
// supervisor, so growth resumes once the host frees memory.
func TestSupervisorHostReserveSkipsOneStepAndKeepsRunning(t *testing.T) {
	// The 4096 MiB step is 205 MiB, and the reserve is exactly 1024 MiB: 1228
	// leaves one MiB too little, 1229 admits it.
	availableMiB := uint32(1228)
	resizer := newRecordingResizer()
	supervisor := Start(context.Background(), resizer, Config{
		CeilingMiB:       8192,
		HostAvailableMiB: func() (uint32, bool) { return availableMiB, true },
	})

	supervisor.Observe(tripMetrics())
	awaitEvaluation(t, supervisor)
	if calls := resizer.recorded(); len(calls) != 0 {
		t.Fatalf("modify calls = %d; want 0 when the host reserve is not met", len(calls))
	}

	availableMiB = 1229
	supervisor.Observe(tripMetrics())
	awaitEvaluation(t, supervisor)
	outcome := supervisor.Stop()

	calls := resizer.recorded()
	if len(calls) != 1 || calls[0].MemoryMiB != 4301 {
		t.Fatalf("modify calls = %+v; want one 4301 MiB growth once the host freed memory", calls)
	}
	if !outcome.SkippedByHost {
		t.Errorf("SkippedByHost = false; want the earlier skip recorded (%+v)", outcome)
	}
	if outcome.HostUnknown {
		t.Errorf("HostUnknown = true; want the known host figure to apply the guard (%+v)", outcome)
	}
	if outcome.GrownToMiB != 4301 || len(outcome.Steps) != 1 {
		t.Errorf("outcome = %+v; want the growth after the skip", outcome)
	}
	if outcome.Err != nil || outcome.AtCeiling || outcome.Unconfirmed {
		t.Errorf("unexpected stop state: %+v", outcome)
	}
}

// TestSupervisorDisabled starts no work with a zero ceiling and reports nothing.
func TestSupervisorDisabled(t *testing.T) {
	resizer := newRecordingResizer()
	supervisor := Start(context.Background(), resizer, Config{})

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
	supervisor := Start(context.Background(), resizer, Config{CeilingMiB: 8192, HostAvailableMiB: hostPlenty()})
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
	supervisor := Start(context.Background(), nil, Config{CeilingMiB: 8192})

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
	if outcome.CeilingMiB != 8192 {
		t.Errorf("CeilingMiB = %d; want the configured 8192 even when disabled", outcome.CeilingMiB)
	}
}

// TestSupervisorUnknownHostAvailability grows without the host guard when the
// host figure is unknown and records the unguarded growth on the outcome.
func TestSupervisorUnknownHostAvailability(t *testing.T) {
	resizer := newRecordingResizer()
	supervisor := Start(context.Background(), resizer, Config{CeilingMiB: 8192})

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
}

// TestConcurrentGrowthAppliedWithoutASample reports no concurrent growth when
// there is no newest sample to compare against.
func TestConcurrentGrowthAppliedWithoutASample(t *testing.T) {
	supervisor := new(Supervisor)
	if limitMiB, observed := supervisor.concurrentGrowthApplied(4301); observed {
		t.Errorf("concurrentGrowthApplied = (%d, true) without a sample, want (0, false)", limitMiB)
	}
}

// TestSupervisorUnknownHostFigure grows without the host guard when the host
// reports its figure as unknown and records the unguarded growth.
func TestSupervisorUnknownHostFigure(t *testing.T) {
	resizer := newRecordingResizer()
	supervisor := Start(context.Background(), resizer, Config{
		CeilingMiB:       8192,
		HostAvailableMiB: func() (uint32, bool) { return 0, false },
	})

	supervisor.Observe(tripMetrics())
	awaitEvaluation(t, supervisor)
	outcome := supervisor.Stop()

	calls := resizer.recorded()
	if len(calls) != 1 || calls[0].MemoryMiB != 4301 {
		t.Fatalf("modify calls = %+v; want one 4301 MiB growth", calls)
	}
	if !outcome.HostUnknown || outcome.SkippedByHost || outcome.GrownToMiB != 4301 {
		t.Errorf("outcome = %+v; want growth with HostUnknown set", outcome)
	}
}

// TestSupervisorStaleTrackedLimitDoesNotTrip pins the trigger's free-space
// operand to the sample's live limit: a stale tracked 4096 must not read a 4516
// MiB VM's 1216 MiB free as 796 MiB and issue a step.
func TestSupervisorStaleTrackedLimitDoesNotTrip(t *testing.T) {
	resizer := newRecordingResizer()
	supervisor := Start(context.Background(), resizer, Config{CeilingMiB: 8192, HostAvailableMiB: hostPlenty()})

	supervisor.Observe(&msb.Metrics{
		MemoryBytes:      uint64(1000) << 20,
		MemoryLimitBytes: uint64(4096) << 20,
	})
	awaitEvaluation(t, supervisor)
	supervisor.Observe(&msb.Metrics{
		MemoryBytes:      uint64(3300) << 20,
		MemoryLimitBytes: uint64(4516) << 20,
	})
	awaitEvaluation(t, supervisor)
	outcome := supervisor.Stop()

	if calls := resizer.recorded(); len(calls) != 0 {
		t.Errorf("modify calls = %+v; want none for a live limit that does not trip", calls)
	}
	if outcome.GrownToMiB != 0 || len(outcome.Steps) != 0 {
		t.Errorf("outcome = %+v; want no growth", outcome)
	}
}

// TestEvaluateRejectsSampleOlderThanConfirmedGrowth pins the stale-sample guard:
// a 3300/4096 sample queued while 4096 -> 4301 confirms describes pressure
// against a limit that no longer exists, so it must not grow again. A fresh
// 3300/4301 sample is under the threshold, and a fresh pressured 3800/4301
// sample grows from the same limit the trigger used.
func TestEvaluateRejectsSampleOlderThanConfirmedGrowth(t *testing.T) {
	resizer := newRecordingResizer()
	supervisor := &Supervisor{
		resizer:    resizer,
		cfg:        Config{CeilingMiB: 8192, HostAvailableMiB: hostPlenty()},
		ctx:        context.Background(),
		latest:     tripMetrics(),
		currentMiB: 4301,
	}

	if stop := supervisor.evaluate(); stop {
		t.Errorf("evaluate stopped on a sample older than the confirmed basis")
	}
	if calls := resizer.recorded(); len(calls) != 0 {
		t.Fatalf("modify calls = %+v; want none for a sample older than the confirmed 4301 MiB", calls)
	}

	supervisor.latest = &msb.Metrics{
		MemoryBytes:      uint64(3300) << 20,
		MemoryLimitBytes: uint64(4301) << 20,
	}
	if stop := supervisor.evaluate(); stop {
		t.Errorf("evaluate stopped on a fresh sample below the threshold")
	}
	if calls := resizer.recorded(); len(calls) != 0 {
		t.Fatalf("modify calls = %+v; want none for a fresh 3300/4301 sample", calls)
	}

	supervisor.latest = &msb.Metrics{
		MemoryBytes:      uint64(3800) << 20,
		MemoryLimitBytes: uint64(4301) << 20,
	}
	if stop := supervisor.evaluate(); stop {
		t.Errorf("evaluate stopped on a fresh pressured sample")
	}
	calls := resizer.recorded()
	if len(calls) != 1 || calls[0].MemoryMiB != 4517 {
		t.Fatalf("modify calls = %+v; want one 4517 MiB growth from the fresh limit", calls)
	}
	if len(supervisor.outcome.Steps) != 1 ||
		supervisor.outcome.Steps[0] != (Step{FromMiB: 4301, ToMiB: 4517}) {
		t.Errorf("steps = %+v; want one 4301 -> 4517 step", supervisor.outcome.Steps)
	}
}

// TestEvaluateKeepsSupervisingWhenAnotherClientReachedTheTarget pins the
// non-terminal concurrent raise: when the apply fails but the newest sample
// already shows the attempted target live, another client grew the VM, so the
// basis advances and supervision continues without counting that change as this
// supervisor's growth.
func TestEvaluateKeepsSupervisingWhenAnotherClientReachedTheTarget(t *testing.T) {
	resizer := newRecordingResizer()
	supervisor := &Supervisor{
		resizer:    resizer,
		cfg:        Config{CeilingMiB: 8192, HostAvailableMiB: hostPlenty()},
		ctx:        context.Background(),
		latest:     tripMetrics(),
		currentMiB: 4096,
	}
	resizer.apply = func(context.Context) error {
		// Another client grows the VM to this step's target while it applies.
		supervisor.latest = &msb.Metrics{
			MemoryBytes:      uint64(3800) << 20,
			MemoryLimitBytes: uint64(4301) << 20,
		}
		return errors.New("guest refused the already-applied step")
	}

	if stop := supervisor.evaluate(); stop {
		t.Errorf("evaluate stopped although the newest sample shows the target already live")
	}
	if supervisor.outcome.Err != nil {
		t.Errorf("Err = %v; want nil when another client reached the target", supervisor.outcome.Err)
	}
	if len(supervisor.outcome.Steps) != 0 || supervisor.outcome.GrownToMiB != 0 {
		t.Errorf("outcome = %+v; want no step counted for another client's growth", supervisor.outcome)
	}
	if supervisor.currentMiB != 4301 {
		t.Errorf("currentMiB = %d; want the basis advanced to the live 4301 MiB", supervisor.currentMiB)
	}

	resizer.apply = nil
	if stop := supervisor.evaluate(); stop {
		t.Errorf("evaluate stopped on a fresh pressured sample")
	}
	if calls := resizer.recorded(); len(calls) != 2 || calls[1].MemoryMiB != 4517 {
		t.Fatalf("modify calls = %+v; want a later 4517 MiB growth after the concurrent raise", calls)
	}
	if len(supervisor.outcome.Steps) != 1 ||
		supervisor.outcome.Steps[0] != (Step{FromMiB: 4301, ToMiB: 4517}) {
		t.Errorf("steps = %+v; want the one 4301 -> 4517 step this supervisor applied", supervisor.outcome.Steps)
	}
}

// TestEvaluateStopsOnAConvergenceWaitFailureEvenWhenTheTargetIsLive pins that a
// failure after staging is not concurrent-growth recovery: a newer sample that
// already shows the target does not confirm the operation this call tracked, so
// the supervisor stops and reports the wait error.
func TestEvaluateStopsOnAConvergenceWaitFailureEvenWhenTheTargetIsLive(t *testing.T) {
	resizer := newRecordingResizer()
	waitErr := errors.New("wait transport boom")
	resizer.waitErr = waitErr
	supervisor := &Supervisor{
		resizer:    resizer,
		cfg:        Config{CeilingMiB: 8192, HostAvailableMiB: hostPlenty()},
		ctx:        context.Background(),
		latest:     tripMetrics(),
		currentMiB: 4096,
	}
	resizer.apply = func(context.Context) error {
		// The target is live by the time the wait fails, but the tracked
		// operation's convergence was never confirmed.
		supervisor.latest = &msb.Metrics{
			MemoryBytes:      uint64(3800) << 20,
			MemoryLimitBytes: uint64(4301) << 20,
		}
		return nil
	}

	if stop := supervisor.evaluate(); !stop {
		t.Error("evaluate did not stop on a convergence-wait failure")
	}
	if !errors.Is(supervisor.outcome.Err, waitErr) {
		t.Errorf("Err = %v; want the wait transport error", supervisor.outcome.Err)
	}
	if supervisor.outcome.Unconfirmed {
		t.Errorf("outcome = %+v; want a reported error rather than a teardown-unconfirmed step", supervisor.outcome)
	}
	if len(supervisor.outcome.Steps) != 0 || supervisor.outcome.GrownToMiB != 0 {
		t.Errorf("outcome = %+v; want no step counted for the unconfirmed wait", supervisor.outcome)
	}
}

// TestEvaluateRecoversTheBasisAfterARealShrink pins the stale-basis reset: one
// lower sample is stale (queued during a resize) and drives nothing, while
// consecutive lower samples mean another client reconciled the VM down, so the
// supervisor adopts the new basis and can grow again.
func TestEvaluateRecoversTheBasisAfterARealShrink(t *testing.T) {
	resizer := newRecordingResizer()
	supervisor := &Supervisor{
		resizer: resizer,
		cfg:     Config{CeilingMiB: 8192, HostAvailableMiB: hostPlenty()},
		ctx:     context.Background(),
		latest: &msb.Metrics{
			MemoryBytes:      uint64(3300) << 20,
			MemoryLimitBytes: uint64(4096) << 20,
		},
		currentMiB: 4301,
	}

	if stop := supervisor.evaluate(); stop {
		t.Errorf("evaluate stopped on the first stale sample")
	}
	if calls := resizer.recorded(); len(calls) != 0 {
		t.Fatalf("modify calls = %+v; want none while one stale sample is tolerated", calls)
	}
	if stop := supervisor.evaluate(); stop {
		t.Errorf("evaluate stopped on a confirmed shrink")
	}
	calls := resizer.recorded()
	if len(calls) != 1 || calls[0].MemoryMiB != 4301 {
		t.Fatalf("modify calls = %+v; want one 4301 MiB growth from the shrunk basis", calls)
	}
	if len(supervisor.outcome.Steps) != 1 ||
		supervisor.outcome.Steps[0] != (Step{FromMiB: 4096, ToMiB: 4301}) {
		t.Errorf("steps = %+v; want one 4096 -> 4301 step from the adopted basis", supervisor.outcome.Steps)
	}
}

// TestSupervisorTargetAtOrBelowLiveLimitDoesNotApply pins the pre-apply guard: a
// stale ceiling at or below the live limit is a ceiling stop, never a shrink.
func TestSupervisorTargetAtOrBelowLiveLimitDoesNotApply(t *testing.T) {
	resizer := newRecordingResizer()
	supervisor := Start(context.Background(), resizer, Config{CeilingMiB: 4200, HostAvailableMiB: hostPlenty()})

	supervisor.Observe(&msb.Metrics{
		MemoryBytes:      uint64(3700) << 20,
		MemoryLimitBytes: uint64(4516) << 20,
	})
	awaitEvaluation(t, supervisor)
	outcome := supervisor.Stop()

	if calls := resizer.recorded(); len(calls) != 0 {
		t.Errorf("modify calls = %+v; want none when the target is at or below the live limit", calls)
	}
	if outcome.GrownToMiB != 0 || len(outcome.Steps) != 0 {
		t.Errorf("outcome = %+v; want no growth claimed", outcome)
	}
	if !outcome.AtCeiling {
		t.Errorf("AtCeiling = false; want the ceiling reported (%+v)", outcome)
	}
}

// TestSupervisorTargetEqualToLiveLimitDoesNotApply pins the <= boundary: a
// ceiling exactly at the live limit is already reached, so it must stop without
// submitting a no-op modify.
func TestSupervisorTargetEqualToLiveLimitDoesNotApply(t *testing.T) {
	resizer := newRecordingResizer()
	supervisor := Start(context.Background(), resizer, Config{CeilingMiB: 4516, HostAvailableMiB: hostPlenty()})

	supervisor.Observe(&msb.Metrics{
		MemoryBytes:      uint64(3700) << 20,
		MemoryLimitBytes: uint64(4516) << 20,
	})
	awaitEvaluation(t, supervisor)
	select {
	case <-supervisor.done:
	case <-time.After(2 * time.Second):
		t.Fatal("the supervisor kept running at a ceiling equal to the live limit")
	}
	outcome := supervisor.Stop()

	if calls := resizer.recorded(); len(calls) != 0 {
		t.Errorf("modify calls = %+v; want none when the ceiling equals the live limit", calls)
	}
	if outcome.GrownToMiB != 0 || len(outcome.Steps) != 0 || !outcome.AtCeiling {
		t.Errorf("outcome = %+v; want an at-ceiling stop with no growth", outcome)
	}
}

// TestSupervisorNothingStagedKeepsRunning pins that a runtime that staged no
// operation (another client already staged the target) is not an error stop and
// grows nothing; the supervisor keeps supervising the next sample.
func TestSupervisorNothingStagedKeepsRunning(t *testing.T) {
	resizer := newRecordingResizer()
	resizer.noOperations = true
	supervisor := Start(context.Background(), resizer, Config{CeilingMiB: 8192, HostAvailableMiB: hostPlenty()})

	supervisor.Observe(tripMetrics())
	awaitEvaluation(t, supervisor)
	if calls := resizer.recorded(); len(calls) != 1 {
		t.Fatalf("modify calls = %d; want the one unapplied attempt", len(calls))
	}

	resizer.noOperations = false
	supervisor.Observe(tripMetrics())
	awaitEvaluation(t, supervisor)
	outcome := supervisor.Stop()

	if calls := resizer.recorded(); len(calls) != 2 {
		t.Errorf("modify calls = %d; want a second attempt after the unstaged one", len(calls))
	}
	if outcome.GrownToMiB != 4301 || len(outcome.Steps) != 1 {
		t.Errorf("outcome = %+v; want the later growth recorded", outcome)
	}
	if outcome.Err != nil || outcome.Unconfirmed || outcome.AtCeiling {
		t.Errorf("unexpected stop state: %+v", outcome)
	}
}

// TestSupervisorCanceledApplyIsUnconfirmed records an apply that fails because
// teardown canceled it as unconfirmed rather than as an apply error.
func TestSupervisorCanceledApplyIsUnconfirmed(t *testing.T) {
	entered := make(chan struct{})
	resizer := newRecordingResizer()
	resizer.apply = func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	}
	supervisor := Start(context.Background(), resizer, Config{CeilingMiB: 8192, HostAvailableMiB: hostPlenty()})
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

// TestObserveDoesNotBlockWhenAWakeIsPending pins the non-blocking wake: a sample
// observed while a wake is already queued replaces the pending sample without
// blocking the metrics path.
func TestObserveDoesNotBlockWhenAWakeIsPending(t *testing.T) {
	supervisor := &Supervisor{enabled: true, wake: make(chan struct{}, 1)}
	supervisor.wake <- struct{}{}

	supervisor.Observe(tripMetrics())
	supervisor.Observe(tripMetrics())

	if pending := len(supervisor.wake); pending != 1 {
		t.Errorf("pending wakes = %d; want the one already queued", pending)
	}
	if supervisor.latest == nil {
		t.Error("Observe did not record the newest sample")
	}
}

// TestSignalEvaluatedDoesNotBlockWhenAnEvaluationIsPending pins the non-blocking
// signal: a completed evaluation is dropped when one is already pending.
func TestSignalEvaluatedDoesNotBlockWhenAnEvaluationIsPending(t *testing.T) {
	supervisor := &Supervisor{evaluated: make(chan struct{}, 1)}
	supervisor.evaluated <- struct{}{}

	supervisor.signalEvaluated()

	if pending := len(supervisor.evaluated); pending != 1 {
		t.Errorf("pending evaluations = %d; want the one already queued", pending)
	}
}

// TestEvaluateStopsOnACanceledContext pins the teardown check: an evaluation
// with a canceled context stops the loop without reading the sample.
func TestEvaluateStopsOnACanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// A sample that would not otherwise stop (no pressure) isolates the
	// canceled-context guard from the later ceiling stop.
	supervisor := &Supervisor{ctx: ctx, latest: &msb.Metrics{
		MemoryBytes:      1 << 20,
		MemoryLimitBytes: 4096 << 20,
	}}

	if !supervisor.evaluate() {
		t.Error("evaluate = false on a canceled context; want a stop")
	}
}

// TestSnapshotIgnoresAStoppedSupervisorAndANilSample pins the snapshot guards: a
// supervisor already stopped, and one that never received a sample, report no
// sample to evaluate.
func TestSnapshotIgnoresAStoppedSupervisorAndANilSample(t *testing.T) {
	tests := []struct {
		name       string
		supervisor *Supervisor
	}{
		{name: "stopped", supervisor: &Supervisor{stopped: true, latest: tripMetrics()}},
		{name: "no sample", supervisor: &Supervisor{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, ok := tc.supervisor.snapshot(); ok {
				t.Error("snapshot reported a sample; want none")
			}
		})
	}
}

// TestRecordCallsAreNoOpsAfterStop pins the stopped guards: recording a host
// unknown, a ceiling, a host skip, or an apply error after the supervisor
// stopped must not change the reported outcome.
func TestRecordCallsAreNoOpsAfterStop(t *testing.T) {
	supervisor := &Supervisor{ctx: context.Background(), stopped: true}

	supervisor.recordHostUnknown()
	supervisor.recordCeiling()
	supervisor.recordHostSkip()
	supervisor.recordUnknownLimitSkip()
	supervisor.recordApplyError(errors.New("late failure"))

	outcome := supervisor.outcome
	if outcome.HostUnknown || outcome.AtCeiling || outcome.SkippedByHost ||
		outcome.SkippedUnknownLimit || outcome.Err != nil {
		t.Errorf("outcome = %+v; want no change after the supervisor stopped", outcome)
	}
}

// TestFreshLimitReachedRequiresAConfirmedReachingLimit pins the adopt guard
// after a refused modify: an unknown or still-lower reread does not adopt, so
// supervision continues instead of advancing the basis to an unproven limit.
func TestFreshLimitReachedRequiresAConfirmedReachingLimit(t *testing.T) {
	for name, tc := range map[string]struct {
		read func(context.Context) (uint32, bool)
		want bool
	}{
		"unknown": {read: func(context.Context) (uint32, bool) { return 0, false }},
		"zero":    {read: func(context.Context) (uint32, bool) { return 0, true }},
		"lower":   {read: func(context.Context) (uint32, bool) { return 4500, true }},
		"reached": {read: func(context.Context) (uint32, bool) { return 4608, true }, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			supervisor := &Supervisor{
				ctx:        context.Background(),
				cfg:        Config{CeilingMiB: 8192, LiveLimitMiB: tc.read},
				currentMiB: 4096,
			}

			if adopted := supervisor.freshLimitReached(4608); adopted != tc.want {
				t.Fatalf("freshLimitReached(4608) = %t; want %t", adopted, tc.want)
			}
			wantCurrentMiB := uint32(4096)
			if tc.want {
				wantCurrentMiB = 4608
			}
			if supervisor.currentMiB != wantCurrentMiB {
				t.Errorf("currentMiB = %d; want %d", supervisor.currentMiB, wantCurrentMiB)
			}
		})
	}
}

// TestGrowthTargetSaturatesNearTheUint32Maximum pins the overflow guard: a basis
// that cannot hold one more step returns the ceiling instead of wrapping below it.
func TestGrowthTargetSaturatesNearTheUint32Maximum(t *testing.T) {
	// 4090445043 MiB plus its 204522253 MiB step is 2^32, which wraps to 0; the
	// guard must return the ceiling instead.
	if got := growthTargetMiB(4_090_445_043, 4096); got != 4096 {
		t.Errorf("growthTargetMiB(4090445043, 4096) = %d; want the 4096 ceiling", got)
	}
}

// TestBytesToMiBSaturates pins the conversion guard: a byte count above the
// largest MiB count reports the maximum rather than wrapping.
func TestBytesToMiBSaturates(t *testing.T) {
	aboveMaxMiB := (uint64(math.MaxUint32) + 1) << 20
	if got := bytesToMiB(aboveMaxMiB); got != math.MaxUint32 {
		t.Errorf("bytesToMiB(%d) = %d; want the saturated %d", aboveMaxMiB, got, uint32(math.MaxUint32))
	}
}

// TestEvaluateSkipsAStepBelowAnotherClientsLiveLimit pins the grow-only guard:
// the supervisor rereads the live limit immediately before the change, so a
// target derived from a sample another client has already overtaken is skipped
// instead of submitted as an absolute shrink. The basis advances to the live
// limit and nothing is counted as this supervisor's growth.
func TestEvaluateSkipsAStepBelowAnotherClientsLiveLimit(t *testing.T) {
	resizer := newRecordingResizer()
	supervisor := &Supervisor{
		resizer:    resizer,
		cfg:        Config{CeilingMiB: 8192},
		ctx:        context.Background(),
		latest:     tripMetrics(),
		currentMiB: 4096,
	}
	supervisor.cfg.LiveLimitMiB = func(context.Context) (uint32, bool) { return 6000, true }

	if stop := supervisor.evaluate(); stop {
		t.Error("evaluate stopped although another client already raised the live limit")
	}
	if calls := resizer.recorded(); len(calls) != 0 {
		t.Fatalf("modify calls = %+v; want none when the target is below the live limit", calls)
	}
	if len(supervisor.outcome.Steps) != 0 || supervisor.outcome.GrownToMiB != 0 {
		t.Errorf("outcome = %+v; want no growth counted for the skipped step", supervisor.outcome)
	}
	if supervisor.currentMiB != 6000 {
		t.Errorf("currentMiB = %d; want the basis advanced to the fresh 6000 MiB limit", supervisor.currentMiB)
	}
}

// TestEvaluateAdoptsAHigherFreshLimitBelowTheTarget pins the intermediate case:
// another client raised the limit above the sample but still below this step's
// target. The basis advances to that limit and the step waits for the next
// coherent sample, which recomputes a target above it.
func TestEvaluateAdoptsAHigherFreshLimitBelowTheTarget(t *testing.T) {
	resizer := newRecordingResizer()
	supervisor := &Supervisor{
		resizer:    resizer,
		cfg:        Config{CeilingMiB: 8192},
		ctx:        context.Background(),
		latest:     tripMetrics(),
		currentMiB: 4096,
	}
	supervisor.cfg.LiveLimitMiB = func(context.Context) (uint32, bool) { return 4200, true }

	if stop := supervisor.evaluate(); stop {
		t.Error("evaluate stopped on a limit that only moved away from the sampled basis")
	}
	if calls := resizer.recorded(); len(calls) != 0 {
		t.Fatalf("modify calls = %+v; want none when the fresh limit changed the basis", calls)
	}
	if supervisor.currentMiB != 4200 {
		t.Errorf("currentMiB = %d; want the basis advanced to the fresh 4200 MiB limit", supervisor.currentMiB)
	}
	if len(supervisor.outcome.Steps) != 0 || supervisor.outcome.GrownToMiB != 0 {
		t.Errorf("outcome = %+v; want no growth counted for the skipped step", supervisor.outcome)
	}
}

// TestEvaluateGrowsAboveTheFreshLiveLimit pins the other side of the guard: a
// target above the freshly read limit still applies, so the check only blocks a
// shrink.
func TestEvaluateGrowsAboveTheFreshLiveLimit(t *testing.T) {
	resizer := newRecordingResizer()
	supervisor := &Supervisor{
		resizer:    resizer,
		cfg:        Config{CeilingMiB: 8192},
		ctx:        context.Background(),
		latest:     tripMetrics(),
		currentMiB: 4096,
	}
	supervisor.cfg.LiveLimitMiB = func(context.Context) (uint32, bool) { return 4096, true }

	if stop := supervisor.evaluate(); stop {
		t.Error("evaluate stopped on a fresh pressured sample")
	}
	calls := resizer.recorded()
	if len(calls) != 1 || calls[0].MemoryMiB != 4301 {
		t.Fatalf("modify calls = %+v; want one 4301 MiB growth above the live limit", calls)
	}
}

// TestEvaluateSkipsWhenTheFreshLimitIsUnknown pins the grow-only guard: a
// configured live-limit read must confirm the sampled basis, so a failed or
// unknown read skips the step instead of submitting a target that could be a
// shrink.
func TestEvaluateSkipsWhenTheFreshLimitIsUnknown(t *testing.T) {
	for name, read := range map[string]func(context.Context) (uint32, bool){
		"unknown": func(context.Context) (uint32, bool) { return 0, false },
		"zero":    func(context.Context) (uint32, bool) { return 0, true },
	} {
		t.Run(name, func(t *testing.T) {
			resizer := newRecordingResizer()
			supervisor := &Supervisor{
				resizer:    resizer,
				cfg:        Config{CeilingMiB: 8192, LiveLimitMiB: read},
				ctx:        context.Background(),
				latest:     tripMetrics(),
				currentMiB: 4096,
			}

			if stop := supervisor.evaluate(); stop {
				t.Error("evaluate stopped although an unconfirmed limit only needs a new sample")
			}
			if calls := resizer.recorded(); len(calls) != 0 {
				t.Fatalf("modify calls = %+v; want none without a confirmed live limit", calls)
			}
			if supervisor.outcome.GrownToMiB != 0 || len(supervisor.outcome.Steps) != 0 {
				t.Errorf("outcome = %+v; want no growth without a confirmed live limit", supervisor.outcome)
			}
			if !supervisor.outcome.SkippedUnknownLimit {
				t.Errorf("outcome = %+v; want the unknown-limit skip recorded", supervisor.outcome)
			}
		})
	}
}

// TestEvaluateFreshLimitReadGetsAUsableContext pins that the live-limit reread
// runs under a live timeout: a read that honours its context must see a
// cancellable, non-expired context, so a zero bound cannot silently disable
// growth.
func TestEvaluateFreshLimitReadGetsAUsableContext(t *testing.T) {
	resizer := newRecordingResizer()
	supervisor := &Supervisor{
		resizer:    resizer,
		cfg:        Config{CeilingMiB: 8192},
		ctx:        context.Background(),
		latest:     tripMetrics(),
		currentMiB: 4096,
	}
	supervisor.cfg.LiveLimitMiB = func(ctx context.Context) (uint32, bool) {
		if err := ctx.Err(); err != nil {
			return 0, false
		}
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) <= 0 {
			return 0, false
		}
		return 4096, true
	}

	if stop := supervisor.evaluate(); stop {
		t.Error("evaluate stopped although the reread confirmed the sampled limit")
	}
	calls := resizer.recorded()
	if len(calls) != 1 || calls[0].MemoryMiB != 4301 {
		t.Fatalf("modify calls = %+v; want one 4301 MiB growth", calls)
	}
	if supervisor.outcome.SkippedUnknownLimit {
		t.Errorf("outcome = %+v; want no unconfirmed-limit skip", supervisor.outcome)
	}
}

// TestEvaluateKeepsSupervisingWhenTheRefusalPrecedesANewerSample pins the
// refusal-first ordering: another client's growth can make the modify fail
// before a sample shows the new limit, so the fresh reread after the failure
// adopts it instead of ending supervision.
func TestEvaluateKeepsSupervisingWhenTheRefusalPrecedesANewerSample(t *testing.T) {
	resizer := newRecordingResizer()
	resizer.apply = func(context.Context) error { return errors.New("shrink refused") }
	reads := 0
	supervisor := &Supervisor{
		resizer:    resizer,
		cfg:        Config{CeilingMiB: 8192},
		ctx:        context.Background(),
		latest:     tripMetrics(),
		currentMiB: 4096,
	}
	supervisor.cfg.LiveLimitMiB = func(context.Context) (uint32, bool) {
		reads++
		if reads == 1 {
			return 4096, true
		}
		return 4301, true
	}

	if stop := supervisor.evaluate(); stop {
		t.Error("evaluate stopped although the fresh reread shows the concurrent growth")
	}
	if supervisor.outcome.Err != nil || supervisor.outcome.Unconfirmed {
		t.Errorf("outcome = %+v; want supervision to continue without a stop reason", supervisor.outcome)
	}
	if supervisor.currentMiB != 4301 {
		t.Errorf("currentMiB = %d; want the basis advanced to the fresh 4301 MiB limit", supervisor.currentMiB)
	}
	if supervisor.outcome.GrownToMiB != 0 || len(supervisor.outcome.Steps) != 0 {
		t.Errorf("outcome = %+v; want no growth counted for the refused step", supervisor.outcome)
	}
}

// TestEvaluateWaitsWhenTheFreshLimitDropped pins the stale-basis guard: a
// sample whose limit another client has since shrunk no longer supports the
// target or the host check computed from it, so the step waits for a coherent
// sample instead of submitting it.
func TestEvaluateWaitsWhenTheFreshLimitDropped(t *testing.T) {
	resizer := newRecordingResizer()
	supervisor := &Supervisor{
		resizer:    resizer,
		cfg:        Config{CeilingMiB: 8192, LiveLimitMiB: func(context.Context) (uint32, bool) { return 1024, true }},
		ctx:        context.Background(),
		latest:     tripMetrics(),
		currentMiB: 4096,
	}

	if stop := supervisor.evaluate(); stop {
		t.Error("evaluate stopped on a limit that only moved away from the sampled basis")
	}
	if calls := resizer.recorded(); len(calls) != 0 {
		t.Fatalf("modify calls = %+v; want none for a stale basis", calls)
	}
	if supervisor.currentMiB != 4096 {
		t.Errorf("currentMiB = %d; want the higher confirmed basis kept", supervisor.currentMiB)
	}
}

// TestAdoptLiveLimitIgnoresAnOlderLimitAndAStoppedSupervisor pins the no-op
// paths of the observed-basis update: a limit at or below the basis changes
// nothing, and a stopped supervisor never moves its recorded basis.
func TestAdoptLiveLimitIgnoresAnOlderLimitAndAStoppedSupervisor(t *testing.T) {
	supervisor := &Supervisor{currentMiB: 4301}
	supervisor.adoptLiveLimit(4096)
	if supervisor.currentMiB != 4301 {
		t.Errorf("currentMiB = %d; want the lower limit ignored", supervisor.currentMiB)
	}

	stopped := &Supervisor{currentMiB: 4096, stopped: true}
	stopped.adoptLiveLimit(6000)
	if stopped.currentMiB != 4096 {
		t.Errorf("currentMiB = %d; want no update after stop", stopped.currentMiB)
	}
}

// TestGrowthThresholdIsTheContractualEightyPercentAndOneGiB pins the growth
// trigger literal so the CLI's threshold cannot drift.
func TestGrowthThresholdIsTheContractualEightyPercentAndOneGiB(t *testing.T) {
	if got, want := GrowthThreshold(), (pressure.Threshold{Percent: 0.80, FloorMiB: 1024, ReArmPercent: 0}); got != want {
		t.Fatalf("GrowthThreshold() = %+v; want %+v", got, want)
	}
	if !pressure.UnderPressureAll(4096, 5120, GrowthThreshold()) {
		t.Error("exactly one GiB free at the 80% trigger must grow")
	}
	if pressure.UnderPressureAll(4096, 5121, GrowthThreshold()) {
		t.Error("1025 MiB free must not grow")
	}
}

// TestObserveIgnoresADisabledSupervisorAndANilSample pins the Observe guards: a
// disabled supervisor records nothing, and a nil sample never replaces the last
// real one.
func TestObserveIgnoresADisabledSupervisorAndANilSample(t *testing.T) {
	disabled := &Supervisor{wake: make(chan struct{}, 1)}
	disabled.Observe(tripMetrics())
	if disabled.latest != nil {
		t.Error("a disabled supervisor recorded a sample")
	}
	if pending := len(disabled.wake); pending != 0 {
		t.Errorf("pending wakes = %d; want none for a disabled supervisor", pending)
	}

	enabled := &Supervisor{enabled: true, wake: make(chan struct{}, 1), latest: tripMetrics()}
	enabled.Observe(nil)
	if enabled.latest == nil {
		t.Error("a nil sample replaced the last real sample")
	}
}

// TestSnapshotTreatsATinyLimitAsKnown pins the unknown-limit marker: only a zero
// limit is unknown, so a one-MiB limit is a real basis.
func TestSnapshotTreatsATinyLimitAsKnown(t *testing.T) {
	tiny := &Supervisor{latest: &msb.Metrics{MemoryLimitBytes: 1 << 20}}
	if _, limitMiB, ok := tiny.snapshot(); !ok || limitMiB != 1 {
		t.Errorf("snapshot of a 1 MiB limit = (%d, %v); want (1, true)", limitMiB, ok)
	}

	zero := &Supervisor{latest: &msb.Metrics{}}
	if _, _, ok := zero.snapshot(); ok {
		t.Error("a zero limit must be reported as unknown")
	}
}

// TestSnapshotResetsStaleSamplesAfterAdoptingABasis pins the stale-basis reset:
// once the basis is adopted, the next lower sample is tolerated again, and the
// adopted limit becomes the basis.
func TestSnapshotResetsStaleSamplesAfterAdoptingABasis(t *testing.T) {
	supervisor := &Supervisor{currentMiB: 4096, latest: &msb.Metrics{MemoryLimitBytes: 2048 << 20}}

	if _, _, ok := supervisor.snapshot(); ok {
		t.Fatal("the first lower sample must be tolerated")
	}
	if _, limitMiB, ok := supervisor.snapshot(); !ok || limitMiB != 2048 {
		t.Fatalf("the second lower sample = (%d, %v); want the adopted (2048, true)", limitMiB, ok)
	}
	if supervisor.currentMiB != 2048 {
		t.Errorf("currentMiB = %d; want the adopted 2048 basis", supervisor.currentMiB)
	}

	supervisor.latest = &msb.Metrics{MemoryLimitBytes: 1024 << 20}
	if _, _, ok := supervisor.snapshot(); ok {
		t.Error("a single lower sample after adoption must be tolerated")
	}
	if _, limitMiB, ok := supervisor.snapshot(); !ok || limitMiB != 1024 {
		t.Errorf("the second lower sample after adoption = (%d, %v); want (1024, true)", limitMiB, ok)
	}
}

// TestRecordStepAfterStopReportsStop pins the stopped guard's return value.
func TestRecordStepAfterStopReportsStop(t *testing.T) {
	supervisor := &Supervisor{stopped: true}
	if !supervisor.recordStep(Step{FromMiB: 4096, ToMiB: 4301}) {
		t.Error("recordStep after stop = false; want a stop")
	}
	if len(supervisor.outcome.Steps) != 0 || supervisor.outcome.GrownToMiB != 0 {
		t.Errorf("outcome = %+v; want no step recorded after stop", supervisor.outcome)
	}
}

// TestRecordStepAtCeilingStops pins the ceiling side effects: the step is
// recorded, the basis advances, and the supervisor stops at the ceiling.
func TestRecordStepAtCeilingStops(t *testing.T) {
	supervisor := &Supervisor{cfg: Config{CeilingMiB: 4200}, currentMiB: 4096}
	if !supervisor.recordStep(Step{FromMiB: 4096, ToMiB: 4200}) {
		t.Error("recordStep at the ceiling = false; want a stop")
	}
	if !supervisor.stopped || !supervisor.outcome.AtCeiling {
		t.Errorf("stopped = %v, AtCeiling = %v; want both true", supervisor.stopped, supervisor.outcome.AtCeiling)
	}
	if supervisor.currentMiB != 4200 {
		t.Errorf("currentMiB = %d; want the 4200 basis", supervisor.currentMiB)
	}

	below := &Supervisor{cfg: Config{CeilingMiB: 8192}}
	if below.recordStep(Step{FromMiB: 4096, ToMiB: 4301}) {
		t.Error("recordStep below the ceiling = true; want supervision to continue")
	}
}

// TestEvaluateKeepsThePeakAfterAnotherClientShrinks pins the permanence basis:
// a growth this supervisor confirmed stays the reported peak even after another
// client shrinks the VM and this supervisor confirms a lower target from the
// adopted basis.
func TestEvaluateKeepsThePeakAfterAnotherClientShrinks(t *testing.T) {
	resizer := newRecordingResizer()
	supervisor := &Supervisor{
		resizer: resizer,
		cfg:     Config{CeilingMiB: 8192, HostAvailableMiB: hostPlenty()},
		ctx:     context.Background(),
		latest:  tripMetrics(),
	}

	if stop := supervisor.evaluate(); stop {
		t.Fatalf("evaluate stopped on the first growth")
	}
	if supervisor.outcome.GrownToMiB != 4301 {
		t.Fatalf("GrownToMiB = %d; want the first confirmed 4301 target", supervisor.outcome.GrownToMiB)
	}

	supervisor.latest = &msb.Metrics{
		MemoryBytes:      uint64(1700) << 20,
		MemoryLimitBytes: uint64(2048) << 20,
	}
	if stop := supervisor.evaluate(); stop {
		t.Fatalf("evaluate stopped on the first stale sample of the shrink")
	}
	if stop := supervisor.evaluate(); stop {
		t.Fatalf("evaluate stopped on the adopted shrink")
	}

	calls := resizer.recorded()
	if len(calls) != 2 || calls[1].MemoryMiB != 2151 {
		t.Fatalf("modify calls = %+v; want a second 2151 MiB growth from the 2048 MiB basis", calls)
	}
	if supervisor.currentMiB != 2151 {
		t.Errorf("currentMiB = %d; want the next decision to start from 2151", supervisor.currentMiB)
	}
	if got := supervisor.outcome.GrownToMiB; got != 4301 {
		t.Errorf("GrownToMiB = %d; want the 4301 session peak, not the post-shrink target", got)
	}
	if len(supervisor.outcome.Steps) != 2 ||
		supervisor.outcome.Steps[1] != (Step{FromMiB: 2048, ToMiB: 2151}) {
		t.Errorf("steps = %+v; want both confirmed steps", supervisor.outcome.Steps)
	}
}

// TestRecordStepReportsTheLatestHigherTarget pins consecutive growth: the
// reported peak advances with each higher confirmed target.
func TestRecordStepReportsTheLatestHigherTarget(t *testing.T) {
	supervisor := &Supervisor{cfg: Config{CeilingMiB: 8192}}
	supervisor.recordStep(Step{FromMiB: 4096, ToMiB: 4301})
	supervisor.recordStep(Step{FromMiB: 4301, ToMiB: 4517})

	if got := supervisor.outcome.GrownToMiB; got != 4517 {
		t.Errorf("GrownToMiB = %d; want the latest higher 4517 target", got)
	}
	if supervisor.currentMiB != 4517 {
		t.Errorf("currentMiB = %d; want the 4517 basis", supervisor.currentMiB)
	}
}

// TestRecordCeilingStops pins that recording a ceiling stop sets the stopped
// state, which makes later snapshots report no sample.
func TestRecordCeilingStops(t *testing.T) {
	supervisor := &Supervisor{latest: tripMetrics()}
	supervisor.recordCeiling()
	if !supervisor.stopped || !supervisor.outcome.AtCeiling {
		t.Errorf("stopped = %v, AtCeiling = %v; want both true", supervisor.stopped, supervisor.outcome.AtCeiling)
	}
	if _, _, ok := supervisor.snapshot(); ok {
		t.Error("snapshot after a ceiling stop reported a sample")
	}
}

// TestRecordApplyErrorStops pins that recording an apply error sets the stopped
// state, which makes later snapshots report no sample.
func TestRecordApplyErrorStops(t *testing.T) {
	supervisor := &Supervisor{ctx: context.Background(), latest: tripMetrics()}
	applyErr := errors.New("apply boom")
	supervisor.recordApplyError(applyErr)
	if !supervisor.stopped {
		t.Error("stopped = false; want the apply error to stop the supervisor")
	}
	if !errors.Is(supervisor.outcome.Err, applyErr) {
		t.Errorf("Err = %v; want the apply error", supervisor.outcome.Err)
	}
	if _, _, ok := supervisor.snapshot(); ok {
		t.Error("snapshot after an apply error reported a sample")
	}
}
