package autogrow

import (
	"context"
	"math"
	"sync"
	"time"

	"github.com/inoio/agents-sandbox/internal/hostfigures"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/pressure"
	"github.com/inoio/agents-sandbox/internal/sandbox/resize"
)

// hostReserveMiB is the host memory a growth step must leave untouched.
const hostReserveMiB uint32 = 1024

// Test seams. Production reads the host figure and uses the stated timeouts.
var (
	hostAvailableMiB = hostfigures.AvailableMemoryMiB
	stopTimeout      = 2 * time.Second
	convergeTimeout  = 10 * time.Second
)

// Config carries the auto-grow ceiling. A zero CeilingMiB disables supervision.
type Config struct {
	CeilingMiB uint32
}

// Step is one applied growth from the memory target that was live to the one
// requested.
type Step struct {
	FromMiB uint32
	ToMiB   uint32
}

// Outcome is what a supervisor did before it stopped. GrownToMiB is the last
// target it confirmed, and Steps records each confirmed change. Exactly one of
// the stop reasons is set when growth ended early.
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
	// HostUnknown reports growth proceeded without the host-availability guard
	// because the host figure was unknown.
	HostUnknown bool
	Unconfirmed bool
	Err         error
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
	outcome    Outcome
	stopped    bool

	enabled  bool
	stopOnce sync.Once
}

// Start creates a supervisor. A zero ceiling or a nil resizer makes it a no-op
// that observes nothing and stops immediately. The caller owns Stop.
func Start(ctx context.Context, r msb.SandboxResizer, cfg Config) *Supervisor {
	s := new(Supervisor)
	s.resizer = r
	s.cfg = cfg
	s.wake = make(chan struct{}, 1)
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
	m, currentMiB, ok := s.snapshot()
	if !ok {
		return false
	}
	liveMiB := bytesToMiB(m.MemoryLimitBytes)
	usedMiB := bytesToMiB(m.MemoryBytes)
	if !pressure.UnderPressureAll(usedMiB, liveMiB, GrowthThreshold()) {
		return false
	}
	targetMiB := growthTargetMiB(currentMiB, s.cfg.CeilingMiB)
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
	applied, err := resize.ApplyLiveChange(
		s.ctx,
		s.resizer,
		msb.ModifyOptions{MemoryMiB: targetMiB},
		convergeTimeout,
	)
	if err != nil {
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

// snapshot returns the newest sample and the growth basis, advancing the basis
// to the sample's live limit so a stale tracked value never drives a step. A
// sample with no known limit is ignored.
func (s *Supervisor) snapshot() (*msb.Metrics, uint32, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped || s.latest == nil {
		return nil, 0, false
	}
	limitMiB := bytesToMiB(s.latest.MemoryLimitBytes)
	if limitMiB == 0 {
		return nil, 0, false
	}
	if limitMiB > s.currentMiB {
		s.currentMiB = limitMiB
	}
	return s.latest, s.currentMiB, true
}

// hostAllowsGrowth reports whether the host can spare deltaMiB plus the reserve,
// and whether the host figure was known. An unknown figure leaves the guard
// unapplied (allowed) rather than reading the zero value as no free memory; the
// caller records that on the outcome instead of writing to the terminal.
func (s *Supervisor) hostAllowsGrowth(deltaMiB uint32) (bool, bool) {
	availableMiB, known := hostAvailableMiB()
	if !known {
		return true, false
	}
	return availableMiB >= deltaMiB+hostReserveMiB, true
}

// recordHostUnknown notes that a growth proceeded without the host guard. It
// never stops the supervisor: the growth is still applied.
func (s *Supervisor) recordHostUnknown() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	s.outcome.HostUnknown = true
}

func (s *Supervisor) recordStep(step Step) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return true
	}
	if step.ToMiB > s.currentMiB {
		s.currentMiB = step.ToMiB
	}
	s.outcome.GrownToMiB = step.ToMiB
	s.outcome.Steps = append(s.outcome.Steps, step)
	if step.ToMiB >= s.cfg.CeilingMiB {
		s.stopped = true
		s.outcome.AtCeiling = true
		return true
	}
	return false
}

func (s *Supervisor) recordCeiling() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	s.stopped = true
	s.outcome.AtCeiling = true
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
	if currentMiB > math.MaxUint32-stepMiB {
		return ceilingMiB
	}
	return min(currentMiB+stepMiB, ceilingMiB)
}

// bytesToMiB converts a byte count to MiB, saturating rather than overflowing.
func bytesToMiB(bytes uint64) uint32 {
	mib := bytes >> 20
	if mib > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(mib)
}
