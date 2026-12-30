// Package keepalive holds a running sandbox against the runtime's idle timer
// with the SDK's Touch activity request.
package keepalive

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
)

// keeperMinInterval and keeperMaxInterval bound the Touch cadence. The cap is
// load-bearing: an existing VM keeps its creation-time idle timeout, which may
// differ from this run's, so deriving a large interval from the run's value
// could outrun the VM's live ~10s timer. Capped at 2s the keeper holds any live
// timeout comfortably above ~2s.
const (
	keeperMinInterval = 1 * time.Second
	keeperMaxInterval = 2 * time.Second
)

// keeperInterval is the Touch cadence: half the idle timeout, floored at 1s and
// capped at 2s. It is a seam so tests can lower the cadence.
var keeperInterval = func(idleTimeout time.Duration) time.Duration {
	return min(max(idleTimeout/2, keeperMinInterval), keeperMaxInterval)
}

// keeper is a running Touch loop. stop releases it and reports the last touch
// error; a touch canceled by the release is a normal release, not a failure.
type keeper struct {
	ctx      context.Context
	cancel   context.CancelFunc
	done     chan struct{}
	sb       msb.SandboxActivity
	interval time.Duration
	lastErr  error
	stopOnce sync.Once
}

// KeepAlive touches the VM at the keeper interval so the runtime's idle
// monitor does not stop it while the caller holds it, and returns a stop func
// that returns the last touch error, so a keepalive that stopped working is
// observable. The first touch is asynchronous; a failing touch is tolerated
// (the loop keeps going).
func KeepAlive(ctx context.Context, sb msb.SandboxActivity, idleTimeout time.Duration) func() error {
	keeper := newKeeper(ctx, sb, idleTimeout)
	go keeper.loop(true)
	return keeper.stop
}

// Start performs the first touch synchronously before returning, then keeps
// touching at the keeper interval. A caller that needs the VM held before it
// does any further work uses Start; a failed first touch returns an error and
// starts no loop.
func Start(ctx context.Context, sb msb.SandboxActivity, idleTimeout time.Duration) (func() error, error) {
	keeper := newKeeper(ctx, sb, idleTimeout)
	keeper.touch()
	if keeper.lastErr != nil {
		keeper.cancel()
		return nil, keeper.lastErr
	}
	go keeper.loop(false)
	return keeper.stop, nil
}

func newKeeper(ctx context.Context, sb msb.SandboxActivity, idleTimeout time.Duration) *keeper {
	keeperCtx, cancel := context.WithCancel(ctx)
	return &keeper{
		ctx:      keeperCtx,
		cancel:   cancel,
		done:     make(chan struct{}),
		sb:       sb,
		interval: keeperInterval(idleTimeout),
		lastErr:  nil,
		stopOnce: sync.Once{},
	}
}

func (k *keeper) touch() {
	k.lastErr = k.sb.Touch(k.ctx)
}

func (k *keeper) loop(immediate bool) {
	defer close(k.done)
	if immediate {
		select {
		case <-k.ctx.Done():
			return
		default:
			k.touch()
		}
	}
	ticker := time.NewTicker(k.interval)
	defer ticker.Stop()
	for {
		select {
		case <-k.ctx.Done():
			return
		case <-ticker.C:
			k.touch()
		}
	}
}

// Stop ends the loop and waits for it to exit. A touch canceled by the release
// is a normal release and reports no error.
func (k *keeper) stop() error {
	k.stopOnce.Do(func() {
		k.cancel()
		<-k.done
	})
	if errors.Is(k.lastErr, context.Canceled) {
		return nil
	}
	return k.lastErr
}
