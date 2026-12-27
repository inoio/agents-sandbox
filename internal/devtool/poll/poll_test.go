package poll

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"
)

type fakeClock struct {
	now time.Time
}

func (c *fakeClock) Now() time.Time { return c.now }

func (c *fakeClock) advance(d time.Duration) { c.now = c.now.Add(d) }

func TestDeadline(t *testing.T) {
	clock := &fakeClock{now: time.Unix(100, 0)}
	deadline := NewDeadline(clock, 10*time.Second)
	if got := deadline.Remaining(); got != 10*time.Second {
		t.Fatalf("Remaining = %s, want 10s", got)
	}
	if deadline.Expired() {
		t.Fatal("Expired = true before timeout")
	}
	if got := deadline.ChildBudget(); got != 10*time.Second {
		t.Fatalf("ChildBudget = %s, want 10s", got)
	}

	clock.advance(6 * time.Second)
	if got := deadline.Remaining(); got != 4*time.Second {
		t.Fatalf("Remaining = %s, want 4s", got)
	}
	if deadline.Expired() {
		t.Fatal("Expired = true before the deadline passed")
	}

	clock.advance(4*time.Second + 500*time.Millisecond)
	if got := deadline.Remaining(); got != 0 {
		t.Fatalf("Remaining = %s, want 0", got)
	}
	if !deadline.Expired() {
		t.Fatal("Expired = false after the deadline passed")
	}
	if got := deadline.ChildBudget(); got != time.Second {
		t.Fatalf("ChildBudget = %s, want one-second floor", got)
	}

	clock.advance(time.Minute)
	if got := deadline.Remaining(); got != 0 {
		t.Fatalf("Remaining after long overrun = %s, want 0", got)
	}

	short := NewDeadline(clock, 500*time.Millisecond)
	if got := short.ChildBudget(); got != time.Second {
		t.Fatalf("ChildBudget with 500ms left = %s, want one-second floor", got)
	}
	if got := NewDeadline(clock, 0).Remaining(); got != 0 {
		t.Fatalf("Remaining for zero timeout = %s, want 0", got)
	}
	if !NewDeadline(clock, 0).Expired() {
		t.Fatal("zero-timeout deadline is not expired")
	}
	boundaryClock := &fakeClock{now: time.Unix(300, 0)}
	if got := NewDeadline(boundaryClock, time.Nanosecond).Remaining(); got != time.Nanosecond {
		t.Fatalf("Remaining for one-nanosecond timeout = %s, want 1ns", got)
	}
}

func TestBackoff(t *testing.T) {
	backoff := NewBackoff(30*time.Second, 120*time.Second)
	for i, want := range []time.Duration{30 * time.Second, 60 * time.Second, 120 * time.Second, 120 * time.Second} {
		if got := backoff.Next(); got != want {
			t.Fatalf("Next #%d = %s, want %s", i+1, got, want)
		}
	}
	backoff.Reset()
	if got := backoff.Next(); got != 30*time.Second {
		t.Fatalf("Next after Reset = %s, want 30s", got)
	}

	t.Run("cap below initial is raised to initial", func(t *testing.T) {
		capped := NewBackoff(10*time.Second, 5*time.Second)
		if got := capped.Next(); got != 10*time.Second {
			t.Fatalf("Next = %s, want 10s", got)
		}
		if got := capped.Next(); got != 10*time.Second {
			t.Fatalf("Next = %s, want 10s", got)
		}
	})

	t.Run("half-cap boundary uses strict comparison", func(t *testing.T) {
		backoff := NewBackoff(2*time.Nanosecond, 5*time.Nanosecond)
		for i, want := range []time.Duration{2 * time.Nanosecond, 4 * time.Nanosecond, 5 * time.Nanosecond} {
			if got := backoff.Next(); got != want {
				t.Fatalf("Next #%d = %s, want %s", i+1, got, want)
			}
		}
	})

	t.Run("non-divisible max caps at the right step", func(t *testing.T) {
		backoff := NewBackoff(30*time.Second, 80*time.Second)
		for i, want := range []time.Duration{30 * time.Second, 60 * time.Second, 80 * time.Second} {
			if got := backoff.Next(); got != want {
				t.Fatalf("Next #%d = %s, want %s", i+1, got, want)
			}
		}
	})

	t.Run("doubling does not overflow", func(t *testing.T) {
		initial := time.Duration(math.MaxInt64/2 + 10)
		overflow := NewBackoff(initial, time.Duration(math.MaxInt64))
		if got := overflow.Next(); got != initial {
			t.Fatalf("Next = %s, want %s", got, initial)
		}
		if got := overflow.Next(); got != time.Duration(math.MaxInt64) {
			t.Fatalf("Next = %s, want max duration", got)
		}
	})
}

func TestRealImplementations(t *testing.T) {
	var _ Clock = Real{}
	var _ Sleeper = Real{}
	if now := (Real{}).Now(); now.IsZero() {
		t.Fatal("Real.Now returned the zero time")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := (Real{}).Sleep(ctx, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("Sleep on canceled context = %v, want context.Canceled", err)
	}
	if err := (Real{}).Sleep(ctx, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("Sleep(0) on canceled context = %v, want context.Canceled", err)
	}
	if err := (Real{}).Sleep(context.Background(), 0); err != nil {
		t.Fatalf("Sleep(0) = %v, want nil", err)
	}
	if err := (Real{}).Sleep(context.Background(), time.Millisecond); err != nil {
		t.Fatalf("Sleep(1ms) = %v, want nil", err)
	}
}

func TestFuncAdapters(t *testing.T) {
	fixed := time.Unix(7, 0)
	var clock Clock = ClockFunc(func() time.Time { return fixed })
	if !clock.Now().Equal(fixed) {
		t.Fatalf("ClockFunc.Now = %s, want %s", clock.Now(), fixed)
	}

	var slept time.Duration
	var sleeper Sleeper = SleeperFunc(func(_ context.Context, delay time.Duration) error {
		slept = delay
		return nil
	})
	if err := sleeper.Sleep(context.Background(), 3*time.Second); err != nil {
		t.Fatalf("SleeperFunc.Sleep: %v", err)
	}
	if slept != 3*time.Second {
		t.Fatalf("slept = %s, want 3s", slept)
	}
}

func TestDeadlineNilClockAndBackwardsClock(t *testing.T) {
	defaulted := NewDeadline(nil, time.Second)
	if defaulted.Remaining() <= 0 {
		t.Fatalf("Remaining with nil clock = %s, want positive", defaulted.Remaining())
	}
	clock := &fakeClock{now: time.Unix(200, 0)}
	deadline := NewDeadline(clock, 10*time.Second)
	zeroBeforeBackwards := NewDeadline(clock, 0)
	negativeBeforeBackwards := NewDeadline(clock, -5*time.Second)
	clock.now = time.Unix(100, 0)
	if got := deadline.Remaining(); got != 10*time.Second {
		t.Fatalf("Remaining with backwards clock = %s, want 10s capped at timeout", got)
	}
	if got := zeroBeforeBackwards.Remaining(); got != 0 {
		t.Fatalf("Remaining for zero timeout with backwards clock = %s, want 0", got)
	}
	if got := negativeBeforeBackwards.Remaining(); got != 0 {
		t.Fatalf("Remaining for negative timeout with backwards clock = %s, want 0", got)
	}

	zero := NewDeadline(clock, 0)
	if got := zero.Remaining(); got != 0 {
		t.Fatalf("Remaining for zero timeout with backwards clock = %s, want 0", got)
	}
	negative := NewDeadline(clock, -5*time.Second)
	if got := negative.Remaining(); got != 0 {
		t.Fatalf("Remaining for negative timeout with backwards clock = %s, want 0", got)
	}
	forward := &fakeClock{now: time.Unix(100, 0)}
	negative = NewDeadline(forward, -5*time.Second)
	if got := negative.Remaining(); got != 0 {
		t.Fatalf("Remaining for negative timeout = %s, want 0", got)
	}
}
