package session

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper"
	"github.com/inoio/agents-sandbox/internal/sandbox/keepalive"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// reapOnLastClient runs after a client detaches. If this was not the last
// client it is a no-op; otherwise it warns (best-effort) when the VM still has
// running containers, which the idle stop will stop. The idle timeout then stops
// the VM.
func reapOnLastClient(ctx context.Context, k state.Key, sb msb.Sandbox, ui termio.Logger) {
	if state.CountActiveClients(k) > 0 {
		return
	}
	if sb != nil {
		warnRunningContainers(ctx, sb, ui)
	}
}

// runningContainersURL is the Docker API endpoint listing running containers.
// The host name is only the Host header; the helper dials the Unix socket, never
// the network.
const runningContainersURL = "http://localhost/containers/json?all=false"

// containerProbeTimeout bounds the best-effort container probe. The probe runs
// on the last-client detach, where the triggering context is often already
// canceled (serve-only exits by canceling it), so the probe needs its own
// deadline rather than the caller's.
const containerProbeTimeout = 5 * time.Second

// runningContainersRequest is the Docker API request the reaper makes through
// the guest helper. JSONArrayCount keeps the container summaries inside the VM
// and returns only the count.
func runningContainersRequest() guest.HTTPRequest {
	return guest.HTTPRequest{
		Method:         http.MethodGet,
		URL:            runningContainersURL,
		Header:         nil,
		Body:           nil,
		Timeout:        containerProbeTimeout,
		FailOnStatus:   true,
		Include:        false,
		JSONArrayCount: true,
		UnixSocket:     guest.DockerSocketPath,
	}
}

// parseRunningContainerCount parses the count the guest helper writes for a
// Docker /containers/json response. A response that is not a non-negative
// decimal integer yields zero so the probe stays silent.
func parseRunningContainerCount(body []byte) int {
	count, err := strconv.Atoi(strings.TrimSpace(string(body)))
	if err != nil || count < 0 {
		return 0
	}
	return count
}

// warnRunningContainers warns that the sandbox's idle stop will also stop any
// containers the user left running, so their fate is not a surprise.
//
// It runs on every last-client detach regardless of the docker setting: a
// project Dockerfile can enable docker in the image (a final-stage marker or a
// managed docker base) without any config, so the config value cannot decide
// whether the VM can hold containers. The probe self-guards instead — a VM
// without docker answers the Docker API request with a connection failure, and
// a Docker API error is equally silent, so either contributes nothing.
//
// The probe derives its own short-lived context from ctx instead of using ctx
// directly: on the serve-only exit path ctx is already canceled by the time the
// reaper runs, and the SDK aborts Exec on a canceled context, which would
// silently suppress the warning. WithoutCancel keeps ctx's values but drops its
// cancellation, and the timeout bounds the probe.
func warnRunningContainers(ctx context.Context, sb msb.Sandbox, ui termio.Logger) {
	probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), containerProbeTimeout)
	defer cancel()
	body, err := guesthelper.Do(probeCtx, sb, runningContainersRequest())
	if err == nil {
		if running := parseRunningContainerCount(body); running > 0 {
			ui.Warnf(
				"%d running container(s) will be stopped when the sandbox idles; "+
					"restart them with 'docker start' after the next connect",
				running,
			)
		}
	}
}

// keepVMAlive is the session keeper: it touches the VM at the shared keeper
// cadence and returns a stop func that reports the last touch error. It is a
// seam so release-logging tests can inject a failure.
var keepVMAlive = keepalive.KeepAlive
