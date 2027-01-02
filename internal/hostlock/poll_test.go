package hostlock

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestDefaultPollIntervalIsFiftyMilliseconds(t *testing.T) {
	if defaultPollInterval != 50*time.Millisecond {
		t.Errorf("defaultPollInterval = %v, want 50ms", defaultPollInterval)
	}
}

func TestPollAcquireRetriesUntilAcquired(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	attempts := 0
	release, acquired, err := PollAcquire(ctx, time.Millisecond, func() (func(), bool, error) {
		attempts++
		if attempts < 3 {
			return nil, false, nil
		}
		return func() {}, true, nil
	})
	if err != nil || !acquired || release == nil || attempts != 3 {
		t.Fatalf(
			"PollAcquire = (release set=%v, acquired=%v, err=%v, attempts=%d), want acquired on attempt 3",
			release != nil,
			acquired,
			err,
			attempts,
		)
	}
}

func TestPollAcquireHonorsContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, acquired, err := PollAcquire(ctx, time.Millisecond, func() (func(), bool, error) {
		return nil, false, nil
	})
	if acquired || !errors.Is(err, context.Canceled) {
		t.Fatalf("PollAcquire = (acquired=%v, err=%v), want context.Canceled", acquired, err)
	}
}

func TestPollAcquireReturnsTryError(t *testing.T) {
	want := errors.New("try boom")
	_, acquired, err := PollAcquire(context.Background(), time.Millisecond, func() (func(), bool, error) {
		return nil, false, want
	})
	if acquired || !errors.Is(err, want) {
		t.Fatalf("PollAcquire = (acquired=%v, err=%v), want %v", acquired, err, want)
	}
}

func TestPollAcquireCancellationAfterContentionReturnsContextError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	attempts := 0
	release, acquired, err := PollAcquire(ctx, time.Hour, func() (func(), bool, error) {
		attempts++
		cancel()
		return nil, false, nil
	})
	if acquired || release != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("PollAcquire = (acquired=%v, err=%v), want context.Canceled", acquired, err)
	}
	if attempts != 1 {
		t.Errorf("attempts = %d, want 1", attempts)
	}
}

func TestPollAcquireNonPositiveIntervalDoesNotSpin(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	attempts := 0
	_, acquired, err := PollAcquire(ctx, 0, func() (func(), bool, error) {
		attempts++
		return nil, false, nil
	})
	if acquired || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("PollAcquire = (acquired=%v, err=%v), want context.DeadlineExceeded", acquired, err)
	}
	if attempts > 100 {
		t.Errorf("attempts = %d, want a non-positive interval to wait instead of spinning", attempts)
	}
}

func TestPollAcquireDoesNotCallTryAfterCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	attempts := 0
	_, acquired, err := PollAcquire(ctx, time.Millisecond, func() (func(), bool, error) {
		attempts++
		return func() {}, true, nil
	})
	if acquired || !errors.Is(err, context.Canceled) {
		t.Fatalf("PollAcquire = (acquired=%v, err=%v), want context.Canceled", acquired, err)
	}
	if attempts != 0 {
		t.Errorf("attempts = %d, want 0 after cancellation", attempts)
	}
}

func TestPollAcquireNanosecondIntervalIsNotRaised(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	attempts := 0
	_, acquired, err := PollAcquire(ctx, time.Nanosecond, func() (func(), bool, error) {
		attempts++
		return nil, false, nil
	})
	if acquired || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("PollAcquire = (acquired=%v, err=%v), want context.DeadlineExceeded", acquired, err)
	}
	if attempts < 100 {
		t.Errorf("attempts = %d, want a 1ns interval to retry far more often than a 1ms fallback", attempts)
	}
}
