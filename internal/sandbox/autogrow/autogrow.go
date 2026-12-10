package autogrow

import (
	"context"
	"math"
	"sync"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/pressure"
	"github.com/inoio/agents-sandbox/internal/sandbox/resize"
)

// hostReserveMiB is the host memory a growth step must leave untouched.
const hostReserveMiB uint32 = 1024

// Test seams. Production uses the stated timeouts.
var (
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="stopTimeout is a default test seam the tests override, so its exact value is not an asserted contract"
	stopTimeout = 2 * time.Second
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT,ARITHMETIC_BASE reason="convergeTimeout is a default test seam the tests override, so its exact value is not an asserted contract"
	convergeTimeout = 10 * time.Second
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="liveLimitTimeout bounds a wedged metrics read; no test asserts the bound and any positive value bounds the same call"
	liveLimitTimeout = 5 * time.Second
)

// Config carries the auto-grow ceiling, the host-availability read, and the
// live-limit read. A zero CeilingMiB disables supervision.
type Config struct {
	CeilingMiB uint32
	// HostAvailableMiB reports the memory the host can still hand out and whether
	// that figure is known. A nil read leaves the guard unapplied and the outcome
	// records HostUnknown.
	HostAvailableMiB func() (uint32, bool)
	// LiveLimitMiB reads the VM's current memory limit and whether it is known.
	// It is reread immediately before a live change so another client's growth
	// cannot turn this step into a shrink. The step is skipped when the reread is
	// unknown or no longer matches the sampled basis. A nil read leaves the check
	// unapplied and the supervisor relies on the sample it was given.
	LiveLimitMiB func(context.Context) (uint32, bool)
}

// Step is one applied growth from the memory target that was live to the one
// requested.
type Step struct {
	FromMiB uint32
	ToMiB   uint32
}

// Outcome is what a supervisor did before it stopped. GrownToMiB is the highest
// target it confirmed, so a shrink another client applied mid-session cannot
// move the permanence offer below this session's peak; Steps records each
// confirmed change. Exactly one of the stop reasons is set when growth ended
// early.
type Outcome struct {
	GrownToMiB uint32
	Steps      []Step
	// CeilingMiB is the ceiling the supervisor was configured with, so a caller
	// can tell a stop at the ceiling from growth that never reached it.
	CeilingMiB uint32
	AtCeiling  bool
	// SkippedByHost reports a growth step was skipped because the host had no
	// room. The supervisor keeps running: a later sample can grow once the host
	// frees memory.
	SkippedByHost bool
	// HostUnknown reports the host-availability guard was not applied because
	// the host figure was unknown. A step that was then skipped or failed still
	// sets it.
	HostUnknown bool
	// SkippedUnknownLimit reports a step was skipped because the live-limit
	// reread was unknown, so the supervisor could not prove the step was a
	// growth. The supervisor keeps running.
	SkippedUnknownLimit bool
	Unconfirmed         bool
	Err                 error
}

// GrowthThreshold is the memory pressure that triggers a growth step: 80 % used
// and at most 1 GiB free.
func GrowthThreshold() pressure.Threshold {
	return pressure.Threshold{Percent: 0.80, FloorMiB: 1024, ReArmPercent: 0}
}

// Supervisor watches metrics samples and grows the VM's memory target while
// they stay under pressure. Observe is safe to call from the metrics path and
// never blocks; the growth runs on its own goroutine.
type Supervisor struct {
	resizer msb.SandboxResizer
	cfg     Config
	ctx     context.Context
	cancel  context.CancelFunc

	wake      chan struct{}
	evaluated chan struct{}
	done      chan struct{}

	mu         sync.Mutex
	latest     *msb.Metrics
	currentMiB uint32
	// staleSamples counts consecutive samples below the confirmed basis. One is
	// queued during a resize; several mean the VM was really shrunk, so the
	// basis is adopted again instead of stalling the supervisor for the session.
	staleSamples int
	outcome      Outcome
	stopped      bool

	enabled  bool
	stopOnce sync.Once
}

// Start creates a supervisor. A zero ceiling or a nil resizer makes it a no-op
// that observes nothing and stops immediately. The caller owns Stop.
func Start(ctx context.Context, r msb.SandboxResizer, cfg Config) *Supervisor {
	s := new(Supervisor)
	s.resizer = r
	s.cfg = cfg
	// gomutants:disable-next-line INTEGER_INCREMENT reason="the wake channel only needs one pending token; a larger buffer changes nothing observable because extra wakes re-evaluate an already-consumed sample"
	s.wake = make(chan struct{}, 1)
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="evaluated is a test signal channel; its capacity is never observable to production callers"
	s.evaluated = make(chan struct{}, 1)
	s.done = make(chan struct{})
	s.outcome.CeilingMiB = cfg.CeilingMiB
	if cfg.CeilingMiB == 0 || r == nil {
		close(s.done)
		return s
	}
	s.enabled = true
	s.ctx, s.cancel = context.WithCancel(ctx)
	go s.run()
	return s
}

// Observe records the newest sample and wakes the loop. A newer sample replaces
// an unprocessed one, and a full wake channel keeps the call non-blocking.
func (s *Supervisor) Observe(m *msb.Metrics) {
	if !s.enabled || m == nil {
		return
	}
	s.mu.Lock()
	s.latest = m
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Stop cancels the loop and returns its outcome. A step still in flight after
// stopTimeout is reported unconfirmed and is never counted as grown. Calling
// Stop again returns the same outcome.
func (s *Supervisor) Stop() Outcome {
	s.stopOnce.Do(s.stop)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.outcome
}

// stop cancels the loop and waits up to stopTimeout for it to finish. A loop
// still running at the bound is marked stopped and unconfirmed, so a caller
// that blocks a step in flight does not wait for the convergence timeout.
func (s *Supervisor) stop() {
	if !s.enabled {
		return
	}
	s.cancel()
	timer := time.NewTimer(stopTimeout)
	defer timer.Stop()
	select {
	case <-s.done:
	case <-timer.C:
		s.mu.Lock()
		s.stopped = true
		s.outcome.Unconfirmed = true
		s.mu.Unlock()
	}
}

// run evaluates each newest sample once and acts while it stays under pressure.
// A confirmed step normally lifts free memory above the trip; re-evaluating the
// same sample is wrong because its live limit predates the step, so the loop
// waits for the next sample. Observe publishes that as a wake, so a sample that
// arrived during the convergence wait is evaluated immediately.
func (s *Supervisor) run() {
	defer close(s.done)
	for {
		select {
		case <-s.ctx.Done():
			// gomutants:disable-next-line BRANCH_IF reason="evaluate reports a stop on a cancelled context, so falling through still ends the loop"
			return
		case <-s.wake:
		}
		stop := s.evaluate()
		s.signalEvaluated()
		if stop {
			return
		}
	}
}

// signalEvaluated publishes a completed evaluation without blocking when no test
// is waiting.
func (s *Supervisor) signalEvaluated() {
	select {
	case s.evaluated <- struct{}{}:
	default:
	}
}

// evaluate decides one growth step from the newest sample and reports whether
// the supervisor should stop. A host skip is recorded but is not a stop: the
// loop waits for the next sample.
func (s *Supervisor) evaluate() bool {
	if s.ctx.Err() != nil {
		return true
	}
	m, liveMiB, ok := s.snapshot()
	if !ok {
		return false
	}
	usedMiB := bytesToMiB(m.MemoryBytes)
	if !pressure.UnderPressureAll(usedMiB, liveMiB, GrowthThreshold()) {
		return false
	}
	targetMiB := growthTargetMiB(liveMiB, s.cfg.CeilingMiB)
	if targetMiB <= liveMiB {
		// The basis advanced to the live limit, so only the ceiling can hold the
		// target at or below it: the VM is already at the ceiling.
		s.recordCeiling()
		return true
	}
	allowed, hostKnown := s.hostAllowsGrowth(targetMiB - liveMiB)
	if !hostKnown {
		s.recordHostUnknown()
	}
	if !allowed {
		s.recordHostSkip()
		return false
	}
	// Reread the live limit immediately before the change: another client may
	// have raised it since this sample, and an absolute lower target would be a
	// shrink, which the runtime admits when the guest can release the memory.
	// The target and the host check were computed against the sampled limit, so
	// the step waits whenever the reread shows a different limit. A higher one
	// becomes the new basis, and the next coherent sample recomputes the target
	// and the host check; a lower one was shrunk by another client, which the
	// stale-sample path adopts once the samples agree.
	if s.cfg.LiveLimitMiB != nil {
		freshMiB, known := s.freshLiveLimitMiB()
		if !known {
			s.recordUnknownLimitSkip()
			return false
		}
		if freshMiB != liveMiB {
			s.adoptLiveLimit(freshMiB)
			return false
		}
	}
	applied, err := resize.ApplyLiveChange(
		s.ctx,
		s.resizer,
		msb.ModifyOptions{MemoryMiB: targetMiB},
		convergeTimeout,
	)
	if err != nil {
		// A cancel during the apply is a teardown, not a concurrent growth: it
		// must still be recorded as unconfirmed. A failure after the runtime
		// accepted an operation is not a staging failure either: a limit that
		// matches the target does not confirm the operation this call tracked.
		if s.ctx.Err() == nil && resize.IsStagingFailure(err) && s.growthAlreadyReached(targetMiB) {
			// Another client reached the target before this call staged
			// anything. Its limit becomes the basis and supervision continues,
			// but nothing is counted as growth: this client's change was never
			// applied.
			return false
		}
		s.recordApplyError(err)
		return true
	}
	if !applied {
		// Another client may already have staged the same target; nothing grew
		// here, so keep supervising from the newest sample and claim nothing.
		return false
	}
	return s.recordStep(Step{FromMiB: liveMiB, ToMiB: targetMiB})
}

// staleBasisSamplesBeforeReset is how many consecutive samples below the
// confirmed basis mean the VM was really shrunk rather than a sample queued
// during a resize. One sample can never drive a step; two are adopted.
const staleBasisSamplesBeforeReset = 2

// snapshot returns the newest sample and its live limit, which is also the
// growth basis. A single sample whose limit predates the confirmed basis was
// queued during a resize and describes pressure against a limit that no longer
// exists, so it is ignored until a sample reflects the grown limit. Consecutive
// lower samples mean another client reconciled the VM down, so the basis is
// adopted instead of stalling supervision for the rest of the session. A sample
// with no known limit is ignored too.
func (s *Supervisor) snapshot() (*msb.Metrics, uint32, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped || s.latest == nil {
		// gomutants:disable-next-line INTEGER_INCREMENT reason="the limit is ignored when ok is false"
		return nil, 0, false
	}
	limitMiB := bytesToMiB(s.latest.MemoryLimitBytes)
	if limitMiB == 0 {
		// gomutants:disable-next-line INTEGER_INCREMENT reason="the limit is ignored when ok is false"
		return nil, 0, false
	}
	if limitMiB < s.currentMiB {
		s.staleSamples++
		if s.staleSamples < staleBasisSamplesBeforeReset {
			// gomutants:disable-next-line INTEGER_INCREMENT reason="the limit is ignored when ok is false"
			return nil, 0, false
		}
	}
	s.staleSamples = 0
	s.currentMiB = limitMiB
	return s.latest, limitMiB, true
}

// growthAlreadyReached reports whether another client already reached
// targetMiB, in the newest sample or in a fresh reread after the failed modify.
// It adopts such a limit as the basis, so a refusal explained by concurrent
// growth keeps supervision alive even when its sample arrives later.
func (s *Supervisor) growthAlreadyReached(targetMiB uint32) bool {
	if limitMiB, observed := s.concurrentGrowthApplied(targetMiB); observed {
		s.adoptLiveLimit(limitMiB)
		return true
	}
	return s.freshLimitReached(targetMiB)
}

// concurrentGrowthApplied reports whether the newest sample already shows the
// live limit at or above targetMiB, and that limit, so a failed apply was
// matched by another client's growth rather than by a real failure.
func (s *Supervisor) concurrentGrowthApplied(targetMiB uint32) (uint32, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.latest == nil {
		// gomutants:disable-next-line INTEGER_INCREMENT reason="the limit is ignored when observed is false"
		return 0, false
	}
	limitMiB := bytesToMiB(s.latest.MemoryLimitBytes)
	if limitMiB < targetMiB {
		// gomutants:disable-next-line INTEGER_INCREMENT reason="the limit is ignored when observed is false"
		return 0, false
	}
	return limitMiB, true
}

// freshLiveLimitMiB rereads the VM's current limit through the configured read.
// An unknown figure or a failed read reports unknown so the caller skips the
// step rather than submit a target it cannot prove is a growth.
func (s *Supervisor) freshLiveLimitMiB() (uint32, bool) {
	ctx, cancel := context.WithTimeout(s.ctx, liveLimitTimeout)
	defer cancel()
	limitMiB, known := s.cfg.LiveLimitMiB(ctx)
	if !known || limitMiB == 0 {
		return 0, false
	}
	return limitMiB, true
}

// freshLimitReached rereads the live limit after a failed modify and adopts a
// limit that already reaches targetMiB, so a refusal caused by another client's
// concurrent growth does not end supervision before a newer sample arrives. It
// reports whether it adopted such a limit.
func (s *Supervisor) freshLimitReached(targetMiB uint32) bool {
	if s.cfg.LiveLimitMiB == nil {
		return false
	}
	freshMiB, known := s.freshLiveLimitMiB()
	if !known || freshMiB < targetMiB {
		return false
	}
	s.adoptLiveLimit(freshMiB)
	return true
}

// adoptLiveLimit advances the growth basis to a limit another client reached,
// without recording a step: only a change this supervisor confirmed applied
// counts as its own growth.
func (s *Supervisor) adoptLiveLimit(limitMiB uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped || limitMiB <= s.currentMiB {
		return
	}
	s.currentMiB = limitMiB
	s.staleSamples = 0
}

// hostAllowsGrowth reports whether the host can spare deltaMiB plus the reserve,
// and whether the host figure was known. An absent or unknown read leaves the
// guard unapplied (allowed) rather than reading the zero value as no free
// memory; the caller records that on the outcome instead of writing to the
// terminal.
func (s *Supervisor) hostAllowsGrowth(deltaMiB uint32) (bool, bool) {
	if s.cfg.HostAvailableMiB == nil {
		return true, false
	}
	availableMiB, known := s.cfg.HostAvailableMiB()
	if !known {
		return true, false
	}
	return availableMiB >= deltaMiB+hostReserveMiB, true
}

// recordHostUnknown notes that the host guard was not applied because the host
// figure was unknown. It never stops the supervisor, whatever the step does
// next.
func (s *Supervisor) recordHostUnknown() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	s.outcome.HostUnknown = true
}

// recordStep records a confirmed growth step and reports whether the supervisor
// should stop because the step reached the ceiling. GrownToMiB keeps the highest
// confirmed target so a later step from a basis another client shrank cannot
// lower the reported peak. A step recorded after stop is dropped and reports
// stop.
func (s *Supervisor) recordStep(step Step) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return true
	}
	s.currentMiB = step.ToMiB
	s.outcome.GrownToMiB = max(s.outcome.GrownToMiB, step.ToMiB)
	s.outcome.Steps = append(s.outcome.Steps, step)
	if step.ToMiB >= s.cfg.CeilingMiB {
		s.stopped = true
		s.outcome.AtCeiling = true
		return true
	}
	return false
}

// recordCeiling notes that the live limit already sits at or above the ceiling,
// so no further step could grow it, and stops the supervisor. A record after
// stop is ignored.
func (s *Supervisor) recordCeiling() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	s.stopped = true
	s.outcome.AtCeiling = true
}

// recordUnknownLimitSkip notes a step skipped because the live-limit reread was
// unknown. It keeps the supervisor running and is reported after the session so
// a run that never grows does not look healthy.
func (s *Supervisor) recordUnknownLimitSkip() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	s.outcome.SkippedUnknownLimit = true
}

// recordHostSkip notes a step skipped because the host had no room. It never
// stops the supervisor: a later sample can grow once the host frees memory.
func (s *Supervisor) recordHostSkip() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	s.outcome.SkippedByHost = true
}

// recordApplyError keeps the error unless a teardown canceled the step, where the
// step is unconfirmed rather than failed on its own.
func (s *Supervisor) recordApplyError(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	s.stopped = true
	if s.ctx.Err() != nil {
		s.outcome.Unconfirmed = true
		return
	}
	s.outcome.Err = err
}

// growthTargetMiB is currentMiB plus one step, clamped to the ceiling.
func growthTargetMiB(currentMiB, ceilingMiB uint32) uint32 {
	stepMiB := StepMiB(currentMiB)
	// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="at the one equality point currentMiB+stepMiB is exactly MaxUint32, so the normal clamp already returns the ceiling; > and >= agree"
	if currentMiB > math.MaxUint32-stepMiB {
		return ceilingMiB
	}
	return min(currentMiB+stepMiB, ceilingMiB)
}

// bytesToMiB converts a byte count to MiB, saturating rather than overflowing.
func bytesToMiB(bytes uint64) uint32 {
	mib := bytes >> 20
	// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="at mib == MaxUint32 both branches return MaxUint32, so > and >= agree"
	if mib > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(mib)
}
