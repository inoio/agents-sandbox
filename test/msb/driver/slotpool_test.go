package driver

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// scriptedMemory is a memory source a test drives by hand: availableMiB is the
// figure the next grant reads, and set changes it without touching the pool.
type scriptedMemory struct {
	available atomic.Int64
}

func scriptedMemoryMiB(mib int) *scriptedMemory {
	m := &scriptedMemory{}
	m.available.Store(int64(mib))
	return m
}

func (m *scriptedMemory) source() int { return int(m.available.Load()) }

func (m *scriptedMemory) set(mib int) { m.available.Store(int64(mib)) }

// newTestSlotPool builds a pool over a scripted memory figure with a wait
// budget long enough that only an explicit release lets a wait end.
func newTestSlotPool(t *testing.T, limit int, memory *scriptedMemory) *SlotPool {
	t.Helper()
	return newSlotPool(limit, memory.source, time.Minute, t.Logf)
}

// slotAcquisition is one Acquire running on its own goroutine, so a test can
// observe a wait without blocking the assertions that must run meanwhile: the
// goroutine's completion is the channel the test reads, standing in for a wait.
type slotAcquisition struct {
	release chan func()
	err     chan error
	// finished closes once the goroutine has stopped touching the test, so a
	// deferred await does not leave it reporting after the test ended.
	finished chan struct{}
}

func startAcquire(t *testing.T, pool *SlotPool) *slotAcquisition {
	t.Helper()
	a := &slotAcquisition{
		release:  make(chan func(), 1),
		err:      make(chan error, 1),
		finished: make(chan struct{}),
	}
	go func() {
		defer close(a.finished)
		release, err := pool.Acquire()
		if err != nil {
			a.err <- err
			return
		}
		a.release <- release
	}()
	t.Cleanup(func() { <-a.finished })
	return a
}

// expectWaiting asserts the acquisition has neither returned nor failed. The
// timer bounds the observation of the wait; it never decides a passing grant.
func (a *slotAcquisition) expectWaiting(t *testing.T) {
	t.Helper()
	select {
	case release := <-a.release:
		release()
		t.Fatal("the acquire returned while it should have waited")
	case err := <-a.err:
		t.Fatalf("the acquire failed while it should have waited: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
}

// await returns the acquisition's release, failing if it has not returned.
func (a *slotAcquisition) await(t *testing.T) func() {
	t.Helper()
	select {
	case release := <-a.release:
		return release
	case err := <-a.err:
		t.Fatalf("the waiting acquire failed: %v", err)
		return nil
	case <-time.After(10 * time.Second):
		t.Fatal("the waiting acquire never returned")
		return nil
	}
}

func mustAcquire(t *testing.T, pool *SlotPool) func() {
	t.Helper()
	release, err := pool.Acquire()
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	return release
}

// TestSlotPoolWaitBudgetPinsTheDefault pins the shipped budget as a concrete
// duration, not against the constant it is derived from: a shorter or longer
// literal would still equal itself.
func TestSlotPoolWaitBudgetPinsTheDefault(t *testing.T) {
	if got := slotPoolWaitBudget; got != 1800*time.Second {
		t.Errorf("slotPoolWaitBudget = %s, want 1800s (30m)", got)
	}
}

// TestSlotPoolRaisesTheLimitToAtLeastOne pins the floor on the limit: a
// non-positive limit must still admit exactly one harness. A second acquire
// waits, so the floor is one and not merely positive.
func TestSlotPoolRaisesTheLimitToAtLeastOne(t *testing.T) {
	for _, limit := range []int{0, -2} {
		t.Run(fmt.Sprintf("limit=%d", limit), func(t *testing.T) {
			pool := newTestSlotPool(t, limit, scriptedMemoryMiB(64*1024))
			first := mustAcquire(t, pool)
			if held := pool.Held(); held != 1 {
				t.Fatalf("held slots with limit %d = %d, want the one floor grant", limit, held)
			}

			second := startAcquire(t, pool)
			second.expectWaiting(t)

			first()
			second.await(t)()
		})
	}
}

// TestSlotPoolLogsEachGrant pins the per-grant line the suite log shows: the
// slot's ordinal, the limit, and the memory figure the grant was sized from.
func TestSlotPoolLogsEachGrant(t *testing.T) {
	var lines []string
	pool := newSlotPool(2, scriptedMemoryMiB(9*1024).source, time.Minute, func(format string, args ...any) {
		lines = append(lines, fmt.Sprintf(format, args...))
	})

	first := mustAcquire(t, pool)
	second := mustAcquire(t, pool)

	want := []string{
		"memory gate: slot 1/2 (available 9216 MiB)",
		"memory gate: slot 2/2 (available 9216 MiB)",
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Errorf("grant log = %q, want %q", lines, want)
	}
	first()
	second()
}

func TestSlotPoolGrantsTheCapAndBlocksTheNext(t *testing.T) {
	pool := newTestSlotPool(t, 2, scriptedMemoryMiB(64*1024))
	first := mustAcquire(t, pool)
	second := mustAcquire(t, pool)

	third := startAcquire(t, pool)
	third.expectWaiting(t)

	first()
	third.await(t)()
	second()
	if held := pool.Held(); held != 0 {
		t.Errorf("held slots after every release = %d, want 0", held)
	}
}

func TestSlotPoolFitsFewerGrantsThanTheCapWhenMemoryTightens(t *testing.T) {
	for _, tc := range []struct {
		name         string
		availableMiB int
		want         int
	}{
		{"plenty of headroom grants the cap", 9 * 1024, 4},
		{"a partial VM does not round up", 5 * 1024, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			memory := scriptedMemoryMiB(tc.availableMiB)
			pool := newTestSlotPool(t, 4, memory)
			var releases []func()
			for granted := range tc.want {
				releases = append(releases, mustAcquire(t, pool))
				if held := pool.Held(); held != granted+1 {
					t.Fatalf("held slots = %d, want %d", held, granted+1)
				}
			}
			waiting := startAcquire(t, pool)
			defer func() {
				// The waiting acquire only ends once the memory it lacked comes
				// back; the cleanup holds the goroutine's exit last, after this.
				memory.set(64 * 1024)
				for _, release := range releases {
					release()
				}
				<-waiting.finished
			}()
			waiting.expectWaiting(t)
		})
	}
}

// TestSlotPoolGatesOnAMemoryDecreaseAfterAGrant pins that every grant re-reads
// the memory source: a slot granted while the host had 9 GiB must not let a
// second one through after the host drops to 4 GiB, even though the limit still
// has room. Restoring the memory alone cannot wake the waiter (nothing is
// released yet), so the release is what ends the wait.
func TestSlotPoolGatesOnAMemoryDecreaseAfterAGrant(t *testing.T) {
	memory := scriptedMemoryMiB(9 * 1024)
	pool := newTestSlotPool(t, 4, memory)
	first := mustAcquire(t, pool)

	memory.set(4 * 1024)
	second := startAcquire(t, pool)
	second.expectWaiting(t)

	memory.set(9 * 1024)
	first()
	released := second.await(t)
	if held := pool.Held(); held != 1 {
		t.Errorf("held slots after the release and the waiting grant = %d, want 1", held)
	}
	released()
	if held := pool.Held(); held != 0 {
		t.Errorf("held slots after both releases = %d, want 0", held)
	}
}

// TestSlotPoolRefusesOnlyAnEmptyPool pins that the refusal consults the pool at
// the moment of the decision: a slot a peer took after the failed attempt can
// still be released, so its waiter must wait instead of failing.
func TestSlotPoolRefusesOnlyAnEmptyPool(t *testing.T) {
	memory := scriptedMemoryMiB(3 * 1024)
	pool := newTestSlotPool(t, 4, memory)

	if err := pool.emptyPoolRefusal(); !errors.Is(err, ErrMemoryGate) {
		t.Fatalf("empty pool refusal = %v, want ErrMemoryGate", err)
	}

	memory.set(9 * 1024)
	release := mustAcquire(t, pool)
	memory.set(3 * 1024)
	if err := pool.emptyPoolRefusal(); err != nil {
		t.Fatalf("refusal with a slot held = %v, want the wait to go on", err)
	}

	release()
	// A fresh release's VM memory is still on its way back, so refusing now
	// would fail a waiter the reclaim window can still serve.
	if err := pool.emptyPoolRefusal(); err != nil {
		t.Fatalf("refusal right after a release = %v, want the wait to go on", err)
	}
}

func TestSlotPoolRefusesImmediatelyWhenNothingFits(t *testing.T) {
	pool := newTestSlotPool(t, 4, scriptedMemoryMiB(3*1024))

	release, err := pool.Acquire()

	if !errors.Is(err, ErrMemoryGate) || release != nil {
		t.Fatalf("Acquire = (%v, %v), want ErrMemoryGate and no release", release != nil, err)
	}
	for _, want := range []string{"1536", "3072", "3584 MiB needed"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
	if held := pool.Held(); held != 0 {
		t.Errorf("a refused acquire holds %d slots, want 0", held)
	}
}

func TestSlotPoolWaitsForAReleaseRatherThanRefusing(t *testing.T) {
	pool := newTestSlotPool(t, 2, scriptedMemoryMiB(HarnessHostReserveMiB+SmokeWorkingSetMiB))
	first := mustAcquire(t, pool)

	second := startAcquire(t, pool)
	second.expectWaiting(t)
	if held := pool.Held(); held != 1 {
		t.Fatalf("held slots = %d while memory fits only one, want 1", held)
	}

	first()
	second.await(t)()
}

func TestSlotPoolWaitsForReclaimedMemoryRightAfterARelease(t *testing.T) {
	memory := scriptedMemoryMiB(9 * 1024)
	pool := newTestSlotPool(t, 4, memory)
	pool.reclaim = time.Minute
	pool.poll = 5 * time.Millisecond

	first := mustAcquire(t, pool)
	memory.set(3 * 1024)
	first()

	// The VM outlives the launcher and is only stopped by the runtime's idle
	// timer, so a fresh acquire right after the release still observes the old
	// VM's memory: it must wait for the reclaim, not refuse with nothing held.
	second := startAcquire(t, pool)
	second.expectWaiting(t)

	memory.set(9 * 1024)
	second.await(t)()
}

// TestSlotPoolResamplesMemoryWhileHeldAfterARelease pins that a waiter blocked
// by a held slot still re-reads memory during the reclaim window: the release
// that freed its logical slot leaves its VM's memory counted, and once that
// memory comes back the grant must happen without any further release.
func TestSlotPoolResamplesMemoryWhileHeldAfterARelease(t *testing.T) {
	memory := scriptedMemoryMiB(9 * 1024)
	pool := newTestSlotPool(t, 3, memory)
	pool.reclaim = time.Minute
	pool.poll = 5 * time.Millisecond

	first := mustAcquire(t, pool)
	second := mustAcquire(t, pool)

	// The first cell releases while its detached VM still holds its pages, so
	// the pool keeps its memory in the sample even though only one slot remains
	// held, and the third acquire cannot fit yet.
	memory.set(3 * 1024)
	first()
	third := startAcquire(t, pool)
	third.expectWaiting(t)

	// Headroom recovers without another release: the reclaim-window timer must
	// wake the waiter to resample and grant.
	memory.set(9 * 1024)
	released := third.await(t)
	if held := pool.Held(); held != 2 {
		t.Errorf("held slots after the reclaimed grant = %d, want 2", held)
	}
	released()
	second()
	if held := pool.Held(); held != 0 {
		t.Errorf("held slots after every release = %d, want 0", held)
	}
}

// TestSlotPoolRefusesAfterTheReclaimWindowWithSlotsHeld pins that the resample
// does not turn into an indefinite grant: memory that stays short past the
// reclaim window leaves the waiter waiting for a release and it still refuses
// when the budget expires.
func TestSlotPoolRefusesAfterTheReclaimWindowWithSlotsHeld(t *testing.T) {
	memory := scriptedMemoryMiB(9 * 1024)
	pool := newSlotPool(3, memory.source, 120*time.Millisecond, t.Logf)
	pool.reclaim = 20 * time.Millisecond
	pool.poll = 5 * time.Millisecond

	first := mustAcquire(t, pool)
	second := mustAcquire(t, pool)
	defer second()

	memory.set(3 * 1024)
	first()

	release, err := pool.Acquire()
	if !errors.Is(err, ErrMemoryGate) || release != nil {
		t.Fatalf("Acquire = (%v, %v), want ErrMemoryGate and no release", release != nil, err)
	}
	if !strings.Contains(err.Error(), "waited the whole budget for a release") {
		t.Errorf("error %q does not name the expired wait budget", err)
	}
	if held := pool.Held(); held != 1 {
		t.Errorf("held slots after the refusal = %d, want the remaining slot alone", held)
	}
}

// TestSlotPoolRefusesAfterTheReclaimWindow pins the bound on that wait: memory
// that never comes back must fail the acquire with the memory-gate error naming
// the sample, not burn the whole wait budget.
func TestSlotPoolRefusesAfterTheReclaimWindow(t *testing.T) {
	memory := scriptedMemoryMiB(9 * 1024)
	pool := newSlotPool(4, memory.source, 5*time.Second, t.Logf)
	pool.reclaim = 50 * time.Millisecond
	pool.poll = 5 * time.Millisecond

	first := mustAcquire(t, pool)
	memory.set(3 * 1024)
	first()

	release, err := pool.Acquire()
	if !errors.Is(err, ErrMemoryGate) || release != nil {
		t.Fatalf("Acquire = (%v, %v), want ErrMemoryGate and no release", release != nil, err)
	}
	if !strings.Contains(err.Error(), "cannot fit one smoke VM") {
		t.Errorf("error %q does not name the memory that never came back", err)
	}
	if held := pool.Held(); held != 0 {
		t.Errorf("a refused acquire holds %d slots, want 0", held)
	}
}

func TestSlotPoolGivesUpWaitingAfterTheBudget(t *testing.T) {
	const budget = 20 * time.Millisecond
	pool := newSlotPool(1, scriptedMemoryMiB(64*1024).source, budget, t.Logf)
	held := mustAcquire(t, pool)
	defer held()

	started := time.Now()
	waiting := startAcquire(t, pool)
	select {
	case err := <-waiting.err:
		if !errors.Is(err, ErrMemoryGate) {
			t.Fatalf("the blocked Acquire failed with %v, want ErrMemoryGate", err)
		}
		if !strings.Contains(err.Error(), "waited the whole budget for a release") {
			t.Errorf("error %q does not name the expired wait budget", err)
		}
		if elapsed := time.Since(started); elapsed < budget {
			t.Errorf("the acquire gave up after %s, before its %s budget", elapsed, budget)
		}
	case release := <-waiting.release:
		release()
		t.Fatal("the blocked Acquire was granted, want ErrMemoryGate after the budget")
	case <-time.After(5 * time.Second):
		// Without the budget branch the acquire keeps waiting for a release;
		// the deferred release below would then grant it after this failure.
		t.Fatal("the blocked Acquire never gave up waiting")
	}
	if held := pool.Held(); held != 1 {
		t.Errorf("held slots = %d after the timeout, want the first slot alone", held)
	}
}

func TestSlotPoolReleaseIsIdempotent(t *testing.T) {
	pool := newTestSlotPool(t, 2, scriptedMemoryMiB(64*1024))
	first := mustAcquire(t, pool)
	second := mustAcquire(t, pool)

	first()
	first()

	if held := pool.Held(); held != 1 {
		t.Fatalf("held slots after releasing one twice = %d, want 1 (the other)", held)
	}
	second()
	if held := pool.Held(); held != 0 {
		t.Errorf("held slots after both releases = %d, want 0", held)
	}
}

func TestSlotPoolNeverHoldsMoreThanTheCapConcurrently(t *testing.T) {
	const (
		limit      = 3
		goroutines = 12
	)
	pool := newTestSlotPool(t, limit, scriptedMemoryMiB(64*1024))
	var inFlight, peak, arrivals atomic.Int64
	var reached, done sync.WaitGroup
	reached.Add(limit)

	for range goroutines {
		done.Go(func() {
			release := mustAcquire(t, pool)
			defer release()
			now := inFlight.Add(1)
			for {
				seen := peak.Load()
				if seen >= now || peak.CompareAndSwap(seen, now) {
					break
				}
			}
			if now > limit {
				t.Errorf("grants in flight = %d, above the cap %d", now, limit)
				inFlight.Add(-1)
				return
			}
			// Every goroutine that holds a slot arrives here, so the peak is taken
			// under contention rather than one grant at a time: the first limit
			// goroutines to arrive hold their slots while the rest compete. Only
			// those limit arrivals open the gate, so it cannot wait forever.
			if arrived := arrivals.Add(1); arrived <= limit {
				reached.Done()
			}
			reached.Wait()
			inFlight.Add(-1)
		})
	}
	done.Wait()

	if peak := peak.Load(); peak != limit {
		t.Errorf("peak concurrent grants = %d, want exactly the cap %d", peak, limit)
	}
	if held := pool.Held(); held != 0 {
		t.Errorf("held slots after every release = %d, want 0", held)
	}
}

// TestSlotPoolRechecksBeforeRefusing pins the second look a failed grant takes
// when nothing is held: a concurrent grant-and-release can free the memory that
// failed the first check, and refusing then would fail a healthy run.
func TestSlotPoolRechecksBeforeRefusing(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	memory := func() int {
		// The first check sees a host too small for one VM; the re-check sees a
		// host that has just freed the memory.
		if calls.Add(1) == 1 {
			return 3 * 1024
		}
		return 16 * 1024
	}
	pool := newSlotPool(4, memory, time.Minute, t.Logf)
	release, err := pool.Acquire()
	if err != nil {
		t.Fatalf("Acquire after the memory freed up: %v", err)
	}
	release()
}
