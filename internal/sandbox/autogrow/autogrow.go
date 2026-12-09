package autogrow

import (
	"context"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/inoio/agents-sandbox/internal/hostfigures"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/pressure"
	"github.com/inoio/agents-sandbox/internal/sandbox/resize"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// hostReserveMiB is the host memory a growth step must leave untouched.
const hostReserveMiB uint32 = 1024

// Test seams. Production reads the host figure and uses the stated timeouts.
var (
	hostAvailableMiB = hostfigures.AvailableMemoryMiB
	stopTimeout      = 2 * time.Second
	convergeTimeout  = 10 * time.Second
)

// Config carries the auto-grow ceiling and its origin. A zero CeilingMiB
// disables supervision.
type Config struct {
	CeilingMiB    uint32
	CeilingSource CeilingSource
	BootMaxMiB    uint32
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
	// SkippedByHost reports growth stopped because the host had no room.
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
	ui      termio.Logger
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
func Start(ctx context.Context, r msb.SandboxResizer, cfg Config, ui termio.Logger) *Supervisor {
	s := new(Supervisor)
	s.resizer = r
	s.cfg = cfg
	s.ui = ui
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

// run evaluates the newest sample on each wake and keeps evaluating while a
// confirmed step leaves the sample under pressure. Each iteration re-checks the
// trip predicate against the new limit, so a 5 % step normally clears it; Observe
// refreshes the newest sample during convergence and the ceiling bounds the loop,
// so it must not be reduced to a single re-evaluation.
func (s *Supervisor) run() {
	defer close(s.done)
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.wake:
		}
		for {
			grown, done := s.evaluate()
			s.signalEvaluated()
			if done {
				return
			}
			if !grown {
				break
			}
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

// evaluate decides one growth step from the newest sample. It reports whether a
// step was confirmed and whether the supervisor should stop.
func (s *Supervisor) evaluate() (bool, bool) {
	if s.ctx.Err() != nil {
		return false, true
	}
	m, currentMiB, ok := s.snapshot()
	if !ok {
		return false, false
	}
	usedMiB := bytesToMiB(m.MemoryBytes)
	if !pressure.UnderPressureAll(usedMiB, currentMiB, GrowthThreshold()) {
		return false, false
	}
	targetMiB := growthTargetMiB(currentMiB, s.cfg.CeilingMiB)
	if targetMiB <= currentMiB {
		s.recordCeiling()
		return false, true
	}
	allowed, hostKnown := s.hostAllowsGrowth(targetMiB - currentMiB)
	if !hostKnown {
		s.recordHostUnknown()
	}
	if !allowed {
		s.recordHostReserve()
		return false, true
	}
	applied, err := resize.ApplyLiveChange(
		s.ctx,
		s.resizer,
		msb.ModifyOptions{MemoryMiB: targetMiB},
		convergeTimeout,
	)
	if err != nil {
		s.recordApplyError(err)
		return false, true
	}
	if !applied {
		s.recordApplyError(fmt.Errorf("live memory change to %d MiB staged no operation", targetMiB))
		return false, true
	}
	return s.recordStep(Step{FromMiB: currentMiB, ToMiB: targetMiB})
}

// snapshot returns the newest sample and the current memory target, seeding the
// target from the first known sample limit.
func (s *Supervisor) snapshot() (*msb.Metrics, uint32, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped || s.latest == nil {
		return nil, 0, false
	}
	if s.currentMiB == 0 {
		limitMiB := bytesToMiB(s.latest.MemoryLimitBytes)
		if limitMiB == 0 {
			return nil, 0, false
		}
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

func (s *Supervisor) recordStep(step Step) (bool, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return false, true
	}
	s.currentMiB = step.ToMiB
	s.outcome.GrownToMiB = step.ToMiB
	s.outcome.Steps = append(s.outcome.Steps, step)
	if step.ToMiB >= s.cfg.CeilingMiB {
		s.stopped = true
		s.outcome.AtCeiling = true
		return true, true
	}
	return true, false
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

func (s *Supervisor) recordHostReserve() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	s.stopped = true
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
