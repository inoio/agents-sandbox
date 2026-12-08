package driver

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sysinfo"
)

// ErrMemoryGate is the error an Acquire returns when the host's memory cannot
// hold another smoke VM's working set.
var ErrMemoryGate = errors.New("memory gate")

// slotPoolWaitBudget bounds how long an Acquire waits for a release while
// memory does not fit another VM. It is far above a harness's lifetime, so a
// wedged harness — not the pool — is what ends a run.
const slotPoolWaitBudget = 30 * time.Minute

// slotPoolReclaimWindow bounds how long an Acquire keeps waiting for a released
// cell's VM memory to come back before refusing. A smoke VM is created detached
// and outlives its launcher, so a release frees the slot before the runtime's
// idle timer stops the VM and the host reclaims its memory: the sample right
// after a release still counts the released VM. Two idle timeouts cover the
// stop and its teardown; past them, a host that genuinely cannot fit a VM fails
// fast instead of waiting out the whole budget.
const slotPoolReclaimWindow = 2 * options.DefaultVMIdleTimeout

// slotPoolReclaimPoll is how often the pool re-reads the memory source while it
// waits for that reclaim.
const slotPoolReclaimPoll = 250 * time.Millisecond

// SlotPool admits a harness subtest only when the host's memory can still hold
// another smoke VM's working set, and never above its limit. The limit
// (HarnessConcurrency) says how many harnesses would be useful; the pool's
// memory check says how many are safe right now.
type SlotPool struct {
	limit  int
	memory func() int
	wait   time.Duration
	logf   func(format string, args ...any)
	now    func() time.Time
	// reclaim is how long after a release the pool keeps waiting for the
	// released VM's memory; poll is how often it re-reads the sample while it
	// waits. Both are fields so tests can shorten them.
	reclaim time.Duration
	poll    time.Duration

	mu          sync.Mutex
	granted     int
	lastRelease time.Time
	notify      chan struct{}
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
		limit:   max(limit, 1),
		memory:  memory,
		wait:    wait,
		logf:    logf,
		now:     time.Now,
		reclaim: slotPoolReclaimWindow,
		poll:    slotPoolReclaimPoll,
		notify:  make(chan struct{}),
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
// another VM and another harness holds one. With nothing held it still waits a
// bounded reclaim window after a release, because the released cell's VM keeps
// its memory until the runtime stops it; past that window it fails with
// ErrMemoryGate, as it also does once the wait budget expires. A grant returns a
// release the caller must call; a failed Acquire returns no release.
func (p *SlotPool) Acquire() (func(), error) {
	budget := time.After(p.wait)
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
			reclaim := p.reclaimRemaining()
			if reclaim <= 0 {
				// The retry may have lost the free slot to a peer: that slot's
				// release can still free memory, so only refuse an empty pool.
				if err := p.emptyPoolRefusal(); err != nil {
					return nil, err
				}
				continue
			}
			// A recent release's VM memory is still on its way back. Sample
			// again before the window ends, and let a concurrent grant-and-
			// release wake the wait early.
			select {
			case <-notify:
			case <-time.After(min(reclaim, p.poll)):
			case <-budget:
				return nil, p.gateError("waited the whole budget for memory to come back")
			}
			continue
		}
		if err := p.waitWhileHeld(notify, budget); err != nil {
			return nil, err
		}
	}
}

// waitWhileHeld blocks until a release wakes the pool or the budget expires,
// re-reading memory on the poll interval while the reclaim window is open. A
// recent release may already have freed the waiter's logical slot while its
// VM's pages are still coming back, so recovering headroom must grant without
// another release; with no recent release only the slot count blocks and a
// release is the one event that can grant.
func (p *SlotPool) waitWhileHeld(notify chan struct{}, budget <-chan time.Time) error {
	reclaim := p.reclaimRemaining()
	if reclaim <= 0 {
		select {
		case <-notify:
		case <-budget:
			return p.gateError("waited the whole budget for a release")
		}
		return nil
	}
	select {
	case <-notify:
	case <-time.After(min(reclaim, p.poll)):
	case <-budget:
		return p.gateError("waited the whole budget for a release")
	}
	return nil
}

// blockedState reports the held slot count and the channel the next release
// closes.
func (p *SlotPool) blockedState() (int, chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.granted, p.notify
}

// emptyPoolRefusal reports why an empty pool cannot admit a VM, or nil when a
// slot was granted, or a release landed, after the failed attempt: either can
// still free memory, so its waiter must go on waiting rather than fail.
func (p *SlotPool) emptyPoolRefusal() error {
	if p.reclaimRemaining() > 0 {
		return nil
	}
	if held, _ := p.blockedState(); held > 0 {
		return nil
	}
	return p.gateError("cannot fit one smoke VM")
}

// reclaimRemaining is how long the pool still waits for a released cell's VM
// memory: the reclaim window measured from the last release, or zero when no
// release is recent enough — including when there never was one.
func (p *SlotPool) reclaimRemaining() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lastRelease.IsZero() {
		return 0
	}
	return max(p.lastRelease.Add(p.reclaim).Sub(p.now()), 0)
}

// tryGrant takes a slot when the limit and the host's memory allow it. The check
// reserves a working set for every held slot and one for the candidate: the
// sample already counts each running VM's current use, but a held VM may still
// grow toward its working set, so reserving the full set for it is what keeps a
// later grant from starting a VM into an OOM. The cost is conservative: a host
// whose VMs sit well below their peak admits one fewer than current use alone
// would allow, which is the safe direction.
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
			p.lastRelease = p.now()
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
