package session

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// reapOnLastClient runs after a client detaches. If this was not the last
// client it is a no-op; otherwise it warns (best-effort) when the VM still has
// running containers, which the idle stop will stop. The idle timeout then stops
// the VM.
func reapOnLastClient(ctx context.Context, k state.Key, sb msb.Sandbox, ui termio.UI) error {
	if state.CountActiveClients(k) > 0 {
		return nil
	}
	if sb != nil {
		warnRunningContainers(ctx, sb, ui)
	}
	return nil
}

// runningContainersProbeCmd lists the IDs of running containers, one per line.
// It is the probe for warnRunningContainers.
const runningContainersProbeCmd = "docker ps -q"

// containerProbeTimeout bounds the best-effort container probe. The probe runs
// on the last-client detach, where the triggering context is often already
// canceled (serve-only exits by canceling it), so the probe needs its own
// deadline rather than the caller's.
const containerProbeTimeout = 5 * time.Second

// warnRunningContainers warns that the sandbox's idle stop will also stop any
// containers the user left running, so their fate is not a surprise.
//
// It runs on every last-client detach regardless of the docker setting: a
// project Dockerfile can enable docker in the image (a final-stage marker or a
// managed docker base) without any config, so the config value cannot decide
// whether the VM can hold containers. The probe self-guards instead — a VM
// without docker answers the command with a failure, and a docker API error is
// equally silent, so either contributes nothing.
//
// The probe derives its own short-lived context from ctx instead of using ctx
// directly: on the serve-only exit path ctx is already canceled by the time the
// reaper runs, and the SDK aborts Shell on a canceled context, which would
// silently suppress the warning. WithoutCancel keeps ctx's values but drops its
// cancellation, and the timeout bounds the probe.
func warnRunningContainers(ctx context.Context, sb msb.SandboxExecutor, ui termio.Logger) {
	probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), containerProbeTimeout)
	defer cancel()
	out, err := sb.Shell(probeCtx, runningContainersProbeCmd, msb.ExecRequest{})
	if err != nil || out == nil || !out.Success() {
		return
	}
	running := 0
	for line := range strings.SplitSeq(out.Stdout(), "\n") {
		if strings.TrimSpace(line) != "" {
			running++
		}
	}
	if running > 0 {
		ui.Warnf(
			"%d running container(s) will be stopped when the sandbox idles; "+
				"restart them with 'docker start' after the next connect",
			running,
		)
	}
}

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
// capped at 2s. It is a seam so loop tests can lower the cadence and the
// timeout-threading tests can record the value it received.
var keeperInterval = func(idleTimeout time.Duration) time.Duration {
	return min(max(idleTimeout/2, keeperMinInterval), keeperMaxInterval)
}

// keepVMAlive touches the VM at the keeper interval so the runtime's idle
// monitor does not stop it while the caller holds it, and returns a stop func
// that returns the last touch error, so a keepalive that stopped working is
// observable. A touch canceled by the stop is a normal release, not a failure,
// so the stop func reports no error for it. It is a seam so the
// release-logging tests can inject a failure.
var keepVMAlive = func(ctx context.Context, sb msb.SandboxActivity, idleTimeout time.Duration) func() error {
	done := make(chan struct{})
	keeperCtx, keeperCancel := context.WithCancel(ctx)
	interval := keeperInterval(idleTimeout)
	var lastErr error
	go func() {
		defer close(done)
		select {
		case <-keeperCtx.Done():
			return
		default:
			lastErr = sb.Touch(keeperCtx)
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-keeperCtx.Done():
				return
			case <-ticker.C:
				lastErr = sb.Touch(keeperCtx)
			}
		}
	}()
	return func() error {
		keeperCancel()
		<-done
		if errors.Is(lastErr, context.Canceled) {
			return nil
		}
		return lastErr
	}
}
