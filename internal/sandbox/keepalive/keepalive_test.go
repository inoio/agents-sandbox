package keepalive

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/options"
)

// touchRecorder is a SandboxActivity double that counts touches. The count is
// atomic: the keeper touches from its own goroutine while the test reads it.
type touchRecorder struct {
	touches atomic.Int32
	err     error
}

func (r *touchRecorder) Touch(context.Context) error {
	r.touches.Add(1)
	return r.err
}

// TestKeeperIntervalClamps pins the keeper cadence: half the idle timeout,
// floored at 1s and capped at 2s so a stale run-level derivation cannot outrun
// a reused VM's live timer.
func TestKeeperIntervalClamps(t *testing.T) {
	for _, tc := range []struct {
		idle, want time.Duration
	}{
		{0, 1 * time.Second},
		{1 * time.Second, 1 * time.Second},
		{2 * time.Second, 1 * time.Second},
		{4 * time.Second, 2 * time.Second},
		{10 * time.Second, 2 * time.Second},
		{10 * time.Minute, 2 * time.Second},
	} {
		if got := keeperInterval(tc.idle); got != tc.want {
			t.Errorf("keeperInterval(%v) = %v, want %v", tc.idle, got, tc.want)
		}
	}
}

// TestKeepAliveTouchesUntilStopped pins that the real keeper touches the VM
// and stops touching once released.
func TestKeepAliveTouchesUntilStopped(t *testing.T) {
	restore := swapKeeperInterval(t, time.Millisecond)
	defer restore()

	sb := &touchRecorder{}
	stop := KeepAlive(context.Background(), sb, options.DefaultVMIdleTimeout)
	touched := false
	for range 50 {
		if sb.touches.Load() > 0 {
			touched = true
			break
		}
		time.Sleep(time.Millisecond) //testenv:allow poll until the keeper's first touch lands
	}
	if !touched {
		t.Fatal("KeepAlive never touched the VM")
	}
	if err := stop(); err != nil {
		t.Fatalf("stop() = %v, want nil after successful touches", err)
	}
	before := sb.touches.Load()
	time.Sleep(5 * time.Millisecond) //testenv:allow a negative assertion: the keeper must touch no more after stop()
	if got := sb.touches.Load(); got != before {
		t.Errorf("keeper touched %d more times after stop()", got-before)
	}
}

// TestKeepAliveWithCanceledContextDoesNotTouch pins that a keeper started with
// an already-canceled context exits without touching the VM and stops cleanly.
func TestKeepAliveWithCanceledContextDoesNotTouch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	sb := &touchRecorder{}
	stop := KeepAlive(ctx, sb, options.DefaultVMIdleTimeout)
	if err := stop(); err != nil {
		t.Fatalf("stop() = %v, want nil", err)
	}
	if got := sb.touches.Load(); got != 0 {
		t.Errorf("touches = %d, want no touch with a canceled context", got)
	}
}

// TestKeepAliveReturnsBeforeFirstTouchCompletes pins that KeepAlive is
// non-blocking: its immediate touch runs in the keeper goroutine, so KeepAlive
// returns its stop func while the first Touch is still in flight.
func TestKeepAliveReturnsBeforeFirstTouchCompletes(t *testing.T) {
	restore := swapKeeperInterval(t, time.Hour)
	defer restore()

	touchStarted := make(chan struct{})
	releaseTouch := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseTouch) }) }
	t.Cleanup(release)

	var firstTouch atomic.Bool
	sb := touchFunc(func() error {
		if firstTouch.CompareAndSwap(false, true) {
			close(touchStarted)
		}
		<-releaseTouch
		return nil
	})

	returned := make(chan func() error, 1)
	go func() { returned <- KeepAlive(context.Background(), sb, options.DefaultVMIdleTimeout) }()
	select {
	case <-touchStarted:
	case <-time.After(2 * time.Second): //testenv:allow liveness bound for a goroutine that should start immediately
		t.Fatal("KeepAlive did not start its background touch")
	}

	var stop func() error
	select {
	case stop = <-returned:
	case <-time.After(2 * time.Second): //testenv:allow liveness bound: an async KeepAlive must not wait for Touch
		t.Fatal("KeepAlive blocked on its first touch instead of returning a stop func")
	}

	release()
	if err := stop(); err != nil {
		t.Errorf("stop() = %v, want nil", err)
	}
}

// TestKeepAliveReturnsLastTouchError pins the observability contract: a
// failing touch is tolerated (the loop keeps going) and the last error is
// returned by the stop func.
func TestKeepAliveReturnsLastTouchError(t *testing.T) {
	restore := swapKeeperInterval(t, time.Millisecond)
	defer restore()

	boom := errors.New("touch boom")
	sb := &touchRecorder{err: boom}
	stop := KeepAlive(context.Background(), sb, options.DefaultVMIdleTimeout)
	for range 50 {
		if sb.touches.Load() >= 2 {
			break
		}
		time.Sleep(time.Millisecond) //testenv:allow poll until the keeper's second touch lands
	}
	if sb.touches.Load() < 2 {
		t.Fatalf("keeper stopped after one touch (%d), want it to tolerate the error and keep going", sb.touches.Load())
	}
	if err := stop(); !errors.Is(err, boom) {
		t.Errorf("stop() = %v, want %v", err, boom)
	}
}

// TestKeepAliveImmediateTouch pins the pre-ticker touch's error surfacing:
// with a ticker that cannot fire during the test, the immediate touch's error
// is what the stop func reports. A STATEMENT_REMOVE of the assignment leaves
// the Touch call in place but drops lastErr, so the stop func would report nil.
func TestKeepAliveImmediateTouch(t *testing.T) {
	restore := swapKeeperInterval(t, time.Hour)
	defer restore()

	boom := errors.New("immediate touch boom")
	sb := &touchRecorder{err: boom}
	stop := KeepAlive(context.Background(), sb, options.DefaultVMIdleTimeout)
	touched := false
	for range 50 {
		if sb.touches.Load() > 0 {
			touched = true
			break
		}
		time.Sleep(time.Millisecond) //testenv:allow poll until the immediate touch lands
	}
	if !touched {
		t.Fatal("KeepAlive did not perform the immediate touch")
	}
	if got := sb.touches.Load(); got != 1 {
		t.Errorf("touches = %d, want exactly the immediate touch (1)", got)
	}
	if err := stop(); !errors.Is(err, boom) {
		t.Errorf("stop() = %v, want %v from the immediate touch", err, boom)
	}
}

// TestKeepAliveReturnsLaterTickerError pins that a ticker touch's error is
// what the stop func returns: a first success followed by a failing ticker
// touch must surface the later error, so the two touch assignments cannot be
// confused.
func TestKeepAliveReturnsLaterTickerError(t *testing.T) {
	restore := swapKeeperInterval(t, time.Millisecond)
	defer restore()

	boom := errors.New("later touch boom")
	var calls atomic.Int64
	failing := touchFunc(func() error {
		if calls.Add(1) == 1 {
			return nil
		}
		return boom
	})
	stop := KeepAlive(context.Background(), failing, options.DefaultVMIdleTimeout)
	for range 50 {
		if calls.Load() >= 2 {
			break
		}
		time.Sleep(time.Millisecond) //testenv:allow poll until a later ticker touch lands
	}
	if calls.Load() < 2 {
		t.Fatalf("keeper made %d touches, want a later ticker touch", calls.Load())
	}
	if err := stop(); !errors.Is(err, boom) {
		t.Errorf("stop() = %v, want %v from the later ticker touch", err, boom)
	}
}

// TestKeepAliveDropsCancellation pins that a touch canceled by the stop is a
// normal release: the stop func reports no error, so the callers' release path
// does not log a false "vm keepalive touch failed".
func TestKeepAliveDropsCancellation(t *testing.T) {
	restore := swapKeeperInterval(t, time.Millisecond)
	defer restore()

	sb := &touchRecorder{err: context.Canceled}
	stop := KeepAlive(context.Background(), sb, options.DefaultVMIdleTimeout)
	// Wait for a touch to land before stopping: the canceled-touch path only
	// exercises the cancellation-drop guard once a Touch has been observed, so
	// stopping first would let the keeper see keeperCtx.Done() and return nil
	// without the guard.
	touched := false
	for range 50 {
		if sb.touches.Load() > 0 {
			touched = true
			break
		}
		time.Sleep(time.Millisecond) //testenv:allow poll until the keeper's first touch lands
	}
	if !touched {
		t.Fatal("KeepAlive never touched the VM")
	}
	if err := stop(); err != nil {
		t.Errorf("stop() = %v, want nil for a canceled touch", err)
	}
}

// TestStartTouchesBeforeReturningAndStopsCleanly pins the startup contract:
// Start performs its first touch synchronously before returning and stops
// touching cleanly on Stop. The interval is long enough that the background
// ticker cannot race the synchronous-touch assertion; later ticker touches are
// covered by TestStartReportsLaterTouchErrorFromStop.
func TestStartTouchesBeforeReturningAndStopsCleanly(t *testing.T) {
	restore := swapKeeperInterval(t, time.Hour)
	defer restore()

	sb := &touchRecorder{}
	stop, err := Start(context.Background(), sb, options.DefaultVMIdleTimeout)
	if err != nil {
		t.Fatalf("Start() = %v", err)
	}
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Errorf("cleanup stop() = %v, want nil", err)
		}
	})
	if got := sb.touches.Load(); got != 1 {
		t.Fatalf("touches after Start = %d, want the synchronous first touch (1)", got)
	}
	if err := stop(); err != nil {
		t.Fatalf("stop() = %v, want nil", err)
	}
	before := sb.touches.Load()
	time.Sleep(5 * time.Millisecond) //testenv:allow a negative assertion: the keeper must touch no more after Stop()
	if got := sb.touches.Load(); got != before {
		t.Errorf("keeper touched %d more times after Stop()", got-before)
	}
}

// touchContextRecorder is a SandboxActivity double that records the context of
// its Touch call and returns a configured error.
type touchContextRecorder struct {
	ctx context.Context
	err error
}

func (r *touchContextRecorder) Touch(ctx context.Context) error {
	r.ctx = ctx
	return r.err
}

// TestStartCancelsDerivedContextWhenFirstTouchFails pins that a failed Start
// releases the derived keeper context instead of leaving it live until the
// parent context is canceled.
func TestStartCancelsDerivedContextWhenFirstTouchFails(t *testing.T) {
	boom := errors.New("first touch boom")
	sb := &touchContextRecorder{err: boom}
	stop, err := Start(context.Background(), sb, options.DefaultVMIdleTimeout)
	if !errors.Is(err, boom) {
		t.Fatalf("Start() error = %v, want %v", err, boom)
	}
	if stop != nil {
		t.Fatal("Start() returned a stop func after an initial touch failure")
	}
	if sb.ctx == nil {
		t.Fatal("Touch did not receive a context")
	}
	if got := sb.ctx.Err(); got != context.Canceled {
		t.Errorf("touch context Err() = %v, want %v after failed Start", got, context.Canceled)
	}
}

// TestStopWaitsForBlockedTouchToExit pins that Stop waits for the loop
// goroutine to exit: a ticker touch blocked in flight keeps Stop from returning
// until the touch completes and the loop sees the canceled context.
func TestStopWaitsForBlockedTouchToExit(t *testing.T) {
	restore := swapKeeperInterval(t, time.Millisecond)
	defer restore()

	touchStarted := make(chan struct{})
	releaseTouch := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseTouch) }) }

	var calls atomic.Int64
	var startedOnce sync.Once
	sb := touchFunc(func() error {
		if calls.Add(1) == 1 {
			return nil
		}
		startedOnce.Do(func() { close(touchStarted) })
		<-releaseTouch
		return nil
	})

	stop, err := Start(context.Background(), sb, options.DefaultVMIdleTimeout)
	if err != nil {
		t.Fatalf("Start() = %v", err)
	}
	t.Cleanup(func() {
		release()
		_ = stop()
	})

	select {
	case <-touchStarted:
	case <-time.After(2 * time.Second): //testenv:allow liveness bound for the keeper's ticker touch
		t.Fatal("keeper did not reach a ticker touch")
	}

	stopReturned := make(chan error, 1)
	go func() { stopReturned <- stop() }()

	select {
	case err := <-stopReturned:
		t.Fatalf("stop() returned %v while a touch was still blocked; it must wait for the loop to exit", err)
	case <-time.After(20 * time.Millisecond): //testenv:allow negative assertion: the correct stop cannot return while the loop's touch is blocked
	}

	release()
	select {
	case err := <-stopReturned:
		if err != nil {
			t.Fatalf("stop() = %v, want nil", err)
		}
	case <-time.After(2 * time.Second): //testenv:allow liveness bound after releasing the blocked touch
		t.Fatal("stop() did not return after the blocked touch was released")
	}
}

// TestStartReturnsFirstTouchErrorWithoutStartingLoop pins that an initial touch
// failure is reported to the caller (so startup can reconnect) and starts no
// background loop.
func TestStartReturnsFirstTouchErrorWithoutStartingLoop(t *testing.T) {
	restore := swapKeeperInterval(t, time.Millisecond)
	defer restore()

	boom := errors.New("first touch boom")
	sb := &touchRecorder{err: boom}
	stop, err := Start(context.Background(), sb, options.DefaultVMIdleTimeout)
	if !errors.Is(err, boom) {
		t.Fatalf("Start() error = %v, want %v", err, boom)
	}
	if stop != nil {
		t.Fatal("Start() returned a stop func after an initial touch failure")
	}
	if got := sb.touches.Load(); got != 1 {
		t.Errorf("touches = %d, want exactly the failed first touch (1)", got)
	}
	time.Sleep(5 * time.Millisecond) //testenv:allow a negative assertion: no loop may touch after Start failed
	if got := sb.touches.Load(); got != 1 {
		t.Errorf("touches after failed Start = %d, want no background touches", got)
	}
}

// TestStartReportsLaterTouchErrorFromStop pins that a later ticker failure is
// returned by Stop, matching the session keeper's observability contract.
func TestStartReportsLaterTouchErrorFromStop(t *testing.T) {
	restore := swapKeeperInterval(t, time.Millisecond)
	defer restore()

	boom := errors.New("later Start touch boom")
	var calls atomic.Int64
	sb := touchFunc(func() error {
		if calls.Add(1) == 1 {
			return nil
		}
		return boom
	})
	stop, err := Start(context.Background(), sb, options.DefaultVMIdleTimeout)
	if err != nil {
		t.Fatalf("Start() = %v", err)
	}
	for range 50 {
		if calls.Load() >= 2 {
			break
		}
		time.Sleep(time.Millisecond) //testenv:allow poll until a later ticker touch lands
	}
	if calls.Load() < 2 {
		t.Fatalf("keeper made %d touches, want a later ticker touch", calls.Load())
	}
	if err := stop(); !errors.Is(err, boom) {
		t.Errorf("stop() = %v, want %v from the later ticker touch", err, boom)
	}
}

// touchFunc adapts a function to the SandboxActivity interface.
type touchFunc func() error

func (f touchFunc) Touch(context.Context) error { return f() }

// swapKeeperInterval lowers the keeper cadence for a test and restores it.
func swapKeeperInterval(t *testing.T, d time.Duration) func() {
	t.Helper()
	orig := keeperInterval
	keeperInterval = func(time.Duration) time.Duration { return d }
	return func() { keeperInterval = orig }
}
