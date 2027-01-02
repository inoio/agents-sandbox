package hostlock

import (
	"context"
	"time"
)

const defaultPollInterval = 50 * time.Millisecond

// PollAcquire calls try until it acquires the lock, returns an error, or ctx
// ends. Between failed attempts it waits interval; a non-positive interval
// falls back to a minimal delay so a caller cannot busy-loop. A context end
// returns ctx.Err().
func PollAcquire(
	ctx context.Context,
	interval time.Duration,
	try func() (release func(), acquired bool, err error),
) (func(), bool, error) {
	if interval <= 0 {
		interval = time.Millisecond
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		release, acquired, err := try()
		if err != nil {
			return nil, false, err
		}
		if acquired {
			return release, true, nil
		}
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case <-time.After(interval):
		}
	}
}
