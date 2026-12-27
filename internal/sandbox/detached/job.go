package detached

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// detachedLogTail is the number of retained log bytes requested for a failed
// detached job.
const detachedLogTail = 100

// jobExitTimeout bounds the wait for a killed job's process to finish, polled
// every jobExitPollInterval.
const (
	jobExitTimeout      = 10 * time.Second
	jobExitPollInterval = 100 * time.Millisecond
)

// jobExited reports whether a detached job's process has finished, returning
// its exit code. A nil exit code means the process is still running or its
// result is not yet known.
func jobExited(info *msb.JobInfo) (int, bool) {
	if info == nil || info.ExitCode == nil {
		return 0, false
	}
	return *info.ExitCode, true
}

// jobTailLogs returns the retained log tail of a detached job for diagnostics,
// or an empty string when the logs are unavailable.
func jobTailLogs(ctx context.Context, job msb.Job) string {
	tail := uint(detachedLogTail)
	entries, err := job.Logs(ctx, msb.JobLogQuery{
		Tail:       &tail,
		Since:      nil,
		Until:      nil,
		Sources:    nil,
		FromCursor: "",
		Follow:     false,
	})
	if err != nil {
		return ""
	}
	var builder strings.Builder
	for _, entry := range entries {
		builder.Write(entry.Data)
	}
	return builder.String()
}

// jobMarkerEnv and jobMarkerBinary describe the launch shape older launchers
// used to label a detached job: `env <marker> <binary> <args…>`. microsandbox's
// jobs ABI exposes no labels, so a job is recognized by its recorded command;
// the marker was chosen to survive helper argument changes. New launches name
// the helper directly (no env(1)), but matches still recognizes the marker so a
// helper left by an older launcher is killed.
const (
	jobMarkerEnv    = "AGENTS_SANDBOX_DETACHED_JOB"
	jobMarkerBinary = "env"
)

// detachedHelper identifies one of the helper processes the launcher runs as a
// detached job. It is the launcher's stand-in for a job label.
type detachedHelper struct {
	// marker is the legacy identity value older launchers carried in the job's
	// command line. New launches do not set it; matching still reads it.
	marker string
	// launchBinary is the executable this release launches as argv[0].
	launchBinary string
	// legacyBinary is the argv[0] a marker-less helper left by an older
	// launcher ran as.
	legacyBinary string
}

// dockerdHelper is the identity of the Docker engine job. It launches the
// rootless entrypoint; a marker-less helper an older launcher left is a rootful
// dockerd, which is still matched so it is killed.
func dockerdHelper() detachedHelper {
	return detachedHelper{marker: "dockerd", launchBinary: dockerdRootlessBinary, legacyBinary: dockerdBinary}
}

// agentDaemonHelper is the identity of the agent serve daemon job; binary is
// the agent's own serve executable (opencode, opencode2, …), launched now and
// run by older launchers alike.
func agentDaemonHelper(binary string) detachedHelper {
	return detachedHelper{marker: "agent-daemon", launchBinary: binary, legacyBinary: binary}
}

// directCommand returns the command and arguments that launch the helper. The
// helper is launched directly so the guest needs no env(1).
func (h detachedHelper) directCommand(args []string) (string, []string) {
	return h.launchBinary, append([]string(nil), args...)
}

// matches reports whether a job's recorded command belongs to this helper.
//
// A helper launched by an older launcher is marked and names the helper after
// the marker, whatever arguments it was launched with. A direct launch names
// the helper outright: released launchers only ever ran these two helpers as
// detached jobs, so the binary identifies it. Its arguments could not — they are
// exactly what changes between releases.
func (h detachedHelper) matches(command []string) bool {
	if len(command) > 0 && (command[0] == h.launchBinary || command[0] == h.legacyBinary) {
		return true
	}
	return len(command) >= 2 && command[0] == jobMarkerBinary && command[1] == jobMarkerEnv+"="+h.marker
}

// jobAlreadyStopped reports whether an error means the job is not running — it
// already finished, or it was left behind by an earlier runtime generation whose
// runner is gone. The desired end state, the job not running, already holds, so
// the error is not a failure.
func jobAlreadyStopped(err error) bool {
	return msb.IsJobNotRunning(err)
}

// killJobs kills every detached job belonging to the helper and waits for each
// to exit, so a stale helper never keeps the socket, port, or pid file a fresh
// launch needs. Failures are reported as verbose diagnostics and never fatal:
// the readiness probe that follows decides.
func killJobs(ctx context.Context, sb msb.Sandbox, helper detachedHelper, ui termio.Logger) {
	// The default listing is scoped to the current runtime generation: it returns
	// the runtime's active jobs. WithAllJobs would also return retained terminal
	// records — jobs that already finished, including ones an earlier boot left
	// behind — whose runner is gone, so a kill can never succeed and every restart
	// is flooded with spurious failures.
	infos, err := sb.ListJobs(ctx, msb.JobQuery{})
	if err != nil {
		ui.Verbosef("listing jobs to stop %s failed: %v", helper.marker, err)
		return
	}
	for _, info := range infos {
		if !helper.matches(info.Command) {
			continue
		}
		job, getErr := sb.GetJob(ctx, info.ID)
		if getErr != nil {
			ui.Verbosef("resolving job %s failed: %v", info.ID, getErr)
			continue
		}
		// Close (handle-only) releases the native handle regardless of whether
		// the kill succeeded.
		killErr := job.Kill(ctx)
		if killErr == nil {
			awaitJobExit(ctx, job, info.ID, ui)
		}
		if closeErr := job.Close(); closeErr != nil {
			ui.Verbosef("closing job %s handle failed: %v", info.ID, closeErr)
		}
		switch {
		case killErr == nil:
			ui.Verbosef("killed stale job %s", info.ID)
		case jobAlreadyStopped(killErr):
			ui.Verbosef("job %s was already stopped", info.ID)
		default:
			ui.Verbosef("killing job %s failed: %v", info.ID, killErr)
		}
	}
}

// awaitJobExit waits, at most jobExitTimeout, until the job reports its exit.
// Kill only queues the signal, and a dying helper still holds its port or socket
// and answers health probes.
func awaitJobExit(ctx context.Context, job msb.Job, id string, ui termio.Logger) {
	waitCtx, cancel := context.WithTimeout(ctx, jobExitTimeout)
	defer cancel()
	for {
		if _, exited := jobExited(inspectJob(waitCtx, job)); exited {
			return
		}
		select {
		case <-waitCtx.Done():
			if ctx.Err() == nil {
				ui.Verbosef("job %s did not exit within %s", id, jobExitTimeout)
			}
			return
		case <-time.After(jobExitPollInterval):
		}
	}
}

// awaitJobReady polls probe until it reports healthy. It fails fast when the
// job's process exits (a structured failure) and times out with the probe's
// last diagnostic detail and the job's log tail when probe never succeeds.
// onUnhealthy, when non-nil, is called with each unhealthy probe's detail for
// progress logging.
func awaitJobReady(
	ctx context.Context,
	job msb.Job,
	label string,
	probe func(context.Context) (healthy bool, detail string),
	onUnhealthy func(detail string),
	timeout, pollInterval time.Duration,
) error {
	deadline := time.Now().Add(timeout)
	var lastDetail string
	for {
		if code, exited := jobExited(inspectJob(ctx, job)); exited {
			return fmt.Errorf(
				"%s exited before becoming ready (exit %d):\n%s",
				label,
				code,
				jobTailLogs(ctx, job),
			)
		}
		healthy, detail := probe(ctx)
		if healthy {
			return nil
		}
		lastDetail = detail
		if onUnhealthy != nil {
			onUnhealthy(detail)
		}
		if !time.Now().Before(deadline) {
			message := fmt.Sprintf("%s did not become ready within %s", label, timeout)
			if lastDetail != "" {
				message += ": " + lastDetail
			}
			return fmt.Errorf("%s:\n%s", message, jobTailLogs(ctx, job))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

// inspectJob reads a job's info, returning nil when inspection fails so the
// readiness loop keeps polling rather than treating a transient error as death.
func inspectJob(ctx context.Context, job msb.Job) *msb.JobInfo {
	info, err := job.Inspect(ctx)
	if err != nil {
		return nil
	}
	return info
}

// probeHealthy runs a health command inside the sandbox as the default user and
// reports whether it succeeded. When it fails it returns a diagnostic detail
// (the shell error, exit code, or output) so a readiness timeout is
// diagnosable instead of opaque.
func probeHealthy(ctx context.Context, sb msb.Sandbox, command string) (bool, string) {
	out, err := sb.Shell(ctx, command, msb.ExecRequest{User: guest.DefaultUser})
	if err != nil {
		return false, fmt.Sprintf("probe failed: %v", err)
	}
	if out == nil {
		return false, "probe returned no result"
	}
	if !out.Success() {
		body := strings.TrimSpace(out.Stderr())
		if body == "" {
			body = strings.TrimSpace(out.Stdout())
		}
		if body == "" {
			body = "(no output)"
		}
		return false, fmt.Sprintf("probe exit %d: %s", out.ExitCode(), body)
	}
	return true, ""
}
