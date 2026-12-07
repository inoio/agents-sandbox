package driver

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/inoio/agents-sandbox/internal/sysinfo"
)

// ErrMemoryGate is the error an Acquire returns when the host's memory cannot
// hold another smoke VM's working set.
var ErrMemoryGate = errors.New("memory gate")

// slotPoolWaitBudget bounds how long an Acquire waits for a release while
// memory does not fit another VM. It is far above a harness's lifetime, so a
// wedged harness — not the pool — is what ends a run.
const slotPoolWaitBudget = 30 * time.Minute

// SlotPool admits a harness subtest only when the host's memory can still hold
// another smoke VM's working set, and never above its limit. The limit
// (HarnessConcurrency) says how many harnesses would be useful; the pool's
// memory check says how many are safe right now.
type SlotPool struct {
	limit  int
	memory func() int
	wait   time.Duration
	logf   func(format string, args ...any)

	mu      sync.Mutex
	granted int
	notify  chan struct{}
}

// NewSlotPool returns a pool that grants up to limit slots, re-reading the
// host's available memory at every grant.
func NewSlotPool(limit int, logf func(format string, args ...any)) *SlotPool {
	//testenv:allow the suite sizes its grants from the host's RAM
	return newSlotPool(limit, hostAvailableMemoryMiB, slotPoolWaitBudget, logf)
}

// newSlotPool builds a pool over an injected memory source and wait budget:
// memory reports the host's effective available MiB, and logf receives one line
// per grant.
func newSlotPool(
	limit int,
	memory func() int,
	wait time.Duration,
	logf func(format string, args ...any),
) *SlotPool {
	return &SlotPool{
		limit:  max(limit, 1),
		memory: memory,
		wait:   wait,
		logf:   logf,
		notify: make(chan struct{}),
	}
}

// hostAvailableMemoryMiB is the host memory the slot check is sized from: the
// available figure when the host reports it, else the total (macOS reports
// none), as HarnessConcurrency sizes its count.
func hostAvailableMemoryMiB() int {
	//testenv:allow the suite sizes its grants from the host's RAM
	totalGiB := sysinfo.TotalMemoryGiB()
	//testenv:allow the suite sizes its grants from the host's RAM
	available, known := sysinfo.AvailableMemoryMiB()
	return harnessMemoryMiB(int(available), known, totalGiB)
}

// Acquire grants a slot, waiting for a release while memory does not fit
// another VM and another harness holds one. It fails with ErrMemoryGate when no
// slot fits and none is held — a release could not change that — or once the
// wait budget expires. A grant returns a release the caller must call; a failed
// Acquire returns no release.
func (p *SlotPool) Acquire() (func(), error) {
	deadline := time.Now().Add(p.wait)
	for {
		if p.tryGrant() {
			return p.releaseFunc(), nil
		}
		held, notify := p.blockedState()
		if held == 0 {
			// Nothing is held, so no release can help. Re-check once anyway: a
			// concurrent grant-and-release may have freed the memory this pass
			// failed on, and refusing then would fail the suite spuriously.
			if p.tryGrant() {
				return p.releaseFunc(), nil
			}
			return nil, p.gateError("cannot fit one smoke VM")
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, p.gateError("waited the whole budget for a release")
		}
		timer := time.NewTimer(remaining)
		select {
		case <-notify:
			timer.Stop()
		case <-timer.C:
			return nil, p.gateError("waited the whole budget for a release")
		}
	}
}

// blockedState reports the held slot count and the channel the next release
// closes.
func (p *SlotPool) blockedState() (int, chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.granted, p.notify
}

// tryGrant takes a slot when the limit and the host's memory allow it.
func (p *SlotPool) tryGrant() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.granted >= p.limit || p.memory()-HarnessHostReserveMiB < SmokeWorkingSetMiB*(p.granted+1) {
		return false
	}
	p.granted++
	p.logf("memory gate: slot %d/%d (available %d MiB)", p.granted, p.limit, p.memory())
	return true
}

// releaseFunc returns the release for one grant: the first call frees the slot
// and wakes every waiting Acquire, later calls do nothing.
func (p *SlotPool) releaseFunc() func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.granted--
			close(p.notify)
			p.notify = make(chan struct{})
		})
	}
}

// Held is the number of slots granted and not yet released.
func (p *SlotPool) Held() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.granted
}

// gateError names the observed memory beside what one smoke VM needs.
func (p *SlotPool) gateError(reason string) error {
	needed := SmokeWorkingSetMiB + HarnessHostReserveMiB
	return fmt.Errorf(
		"%w: %s: %d MiB available, %d MiB needed for one smoke VM (%d MiB working set after the %d MiB host reserve), %d of %d slots held",
		ErrMemoryGate,
		reason,
		p.memory(),
		needed,
		SmokeWorkingSetMiB,
		HarnessHostReserveMiB,
		p.Held(),
		p.limit,
	)
}
