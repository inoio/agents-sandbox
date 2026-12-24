package poll

import (
	"context"
	"time"
)

// Clock supplies the current time.
type Clock interface {
	Now() time.Time
}

// Sleeper waits for a duration and respects context cancellation.
type Sleeper interface {
	Sleep(ctx context.Context, delay time.Duration) error
}

// Real is the production wall clock and timer-backed sleeper.
type Real struct{}

// Now returns the current time.
func (Real) Now() time.Time { return time.Now() }

// Sleep waits delay or until ctx ends.
func (Real) Sleep(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
			return nil
		}
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// RealClock aliases Real for callers that name the clock role.
type RealClock = Real

// RealSleeper aliases Real for callers that name the sleeper role.
type RealSleeper = Real

// ClockFunc adapts a function to Clock.
type ClockFunc func() time.Time

// Now implements Clock.
func (f ClockFunc) Now() time.Time { return f() }

// SleeperFunc adapts a function to Sleeper.
type SleeperFunc func(context.Context, time.Duration) error

// Sleep implements Sleeper.
func (f SleeperFunc) Sleep(ctx context.Context, delay time.Duration) error { return f(ctx, delay) }

// Deadline is a single budget measured from its creation.
type Deadline struct {
	clock   Clock
	start   time.Time
	timeout time.Duration
}

// NewDeadline starts a deadline of timeout from clock's current time.
func NewDeadline(clock Clock, timeout time.Duration) Deadline {
	if clock == nil {
		clock = Real{}
	}
	return Deadline{clock: clock, start: clock.Now(), timeout: timeout}
}

// Elapsed returns time spent since the deadline started.
func (d Deadline) Elapsed() time.Duration { return d.clock.Now().Sub(d.start) }

// Timeout returns the configured budget.
func (d Deadline) Timeout() time.Duration { return d.timeout }

// Remaining returns time left, clamped to zero.
func (d Deadline) Remaining() time.Duration {
	if d.timeout <= 0 {
		return 0
	}
	remaining := d.timeout - d.Elapsed()
	if remaining <= 0 {
		return 0
	}
	if remaining > d.timeout {
		return d.timeout
	}
	return remaining
}

// Expired reports whether the budget is spent.
func (d Deadline) Expired() bool { return d.Elapsed() >= d.timeout }

// Clamp clamps delay to the time left, never below zero.
func (d Deadline) Clamp(delay time.Duration) time.Duration {
	if delay <= 0 {
		return 0
	}
	remaining := d.Remaining()
	if delay > remaining {
		return remaining
	}
	return delay
}

// ChildBudget returns the time left with a one-second floor.
func (d Deadline) ChildBudget() time.Duration {
	remaining := d.Remaining()
	if remaining < time.Second {
		return time.Second
	}
	return remaining
}

// Backoff doubles a delay until it reaches max.
type Backoff struct {
	initial time.Duration
	current time.Duration
	max     time.Duration
}

// NewBackoff constructs a backoff starting at initial, capped at max.
func NewBackoff(initial, maxDelay time.Duration) *Backoff {
	if maxDelay < initial {
		maxDelay = initial
	}
	return &Backoff{initial: initial, current: initial, max: maxDelay}
}

// Next returns the current delay and advances it toward the cap.
func (b *Backoff) Next() time.Duration {
	next := b.current
	switch {
	case b.current >= b.max:
		b.current = b.max
	case b.current > b.max/2:
		b.current = b.max
	default:
		b.current *= 2
	}
	return next
}

// Reset returns the delay to its initial value.
func (b *Backoff) Reset() { b.current = b.initial }
