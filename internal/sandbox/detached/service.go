package detached

import (
	"context"
	"fmt"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// resolvedReadyTimeout returns override when it is positive, else fallback. The
// fallback is the package default (dockerdReadyTimeout / daemonReadyTimeout),
// which a test overrides; an unset or non-positive run-supplied override keeps
// it, so production without the config key is unchanged.
func resolvedReadyTimeout(override, fallback time.Duration) time.Duration {
	if override > 0 {
		return override
	}
	return fallback
}

// detachedService is the ingredient table for ensureDetachedService: the helper
// identity (kill rediscovery and the launch binary), the health probe, how the
// fresh launch is prepared, and the verbose notes each service words
// differently. A call site fills only the fields its service needs.
//
//exhaustruct:ignore
type detachedService struct {
	// helper identifies the service, for killing a stale instance and for the
	// launch binary.
	helper detachedHelper

	// probe reports the service's health; it drives the readiness polls and,
	// when preCheckProbe is nil, the idempotency pre-check.
	probe func(context.Context) (bool, string)

	// preCheckProbe reports the service's health for the idempotency pre-check;
	// nil uses probe. A service whose probe has a short per-request bound uses
	// it to retry a transient timeout before stopping a running instance. A
	// non-nil error refuses the pre-check without stopping or replacing the
	// running service.
	preCheckProbe func(context.Context) (bool, string, error)

	// onUnhealthy logs an unhealthy readiness poll; it may be nil.
	onUnhealthy func(detail string)

	// label names the service in a readiness failure.
	label string

	// launchArgs builds the fresh launch's arguments and the starting note. It
	// runs only after the pre-check has decided a restart is due, so a healthy
	// service pays for no launch preparation (dockerd's storage-driver probe).
	launchArgs func(context.Context) (args []string, startingNote string, err error)

	// startLabel names the service in a launch failure ("start <label>: …").
	startLabel string

	// execUser runs the detached job as that user; empty uses the sandbox
	// default user.
	execUser string

	// env adds environment variables to the detached job; nil keeps the
	// image's environment unchanged.
	env map[string]string

	// timeout and pollInterval bound the readiness await.
	timeout      time.Duration
	pollInterval time.Duration

	// skipPreCheck forces a restart even when the pre-check reports healthy
	// (the daemon's force path).
	skipPreCheck bool

	// cleanup, when non-nil, runs after a stale instance is killed and before
	// the launch (dockerd's containerd/pid/socket residue); its failure is
	// logged with cleanupNote and never fatal.
	cleanup func(context.Context) error

	// alreadyHealthyNote is logged when the pre-check reports healthy and the
	// service is left running.
	alreadyHealthyNote string
	// preCheckUnhealthyNote, when non-empty, is a printf template logged with
	// the pre-check's detail.
	preCheckUnhealthyNote string
	// readyNote is logged once the service reports ready.
	readyNote string
	// closeNote is a printf template logged with the error when releasing the
	// job handle fails.
	closeNote string
	// cleanupNote is a printf template logged with the error when cleanup fails.
	cleanupNote string
}

// ensureDetachedService guarantees a detached helper service is healthy in the
// VM. It probes the service and leaves it running when healthy (unless the
// caller forces a restart); otherwise it kills a stale instance, optionally
// clears its residue, launches a fresh one as a runtime-owned detached job, and
// waits until it reports ready. It is the one home of the launch/readiness
// recipe: EnsureDaemon and StartDockerdIfPresent supply only their ingredients.
func ensureDetachedService(
	ctx context.Context,
	sb msb.Sandbox,
	ui termio.Logger,
	service detachedService,
) error {
	if !service.skipPreCheck {
		preCheckProbe := func(ctx context.Context) (bool, string, error) {
			healthy, detail := service.probe(ctx)
			return healthy, detail, nil
		}
		if service.preCheckProbe != nil {
			preCheckProbe = service.preCheckProbe
		}
		healthy, detail, probeErr := preCheckProbe(ctx)
		if probeErr != nil {
			return probeErr
		}
		if healthy {
			ui.Verbose(service.alreadyHealthyNote)
			return nil
		}
		if detail != "" && service.preCheckUnhealthyNote != "" {
			ui.Verbosef(service.preCheckUnhealthyNote, detail)
		}
	}

	args, startingNote, err := service.launchArgs(ctx)
	if err != nil {
		return err
	}
	ui.Verbose(startingNote)

	killJobs(ctx, sb, service.helper, ui)
	if service.cleanup != nil {
		if cleanupErr := service.cleanup(ctx); cleanupErr != nil {
			ui.Verbosef(service.cleanupNote, cleanupErr)
		}
	}

	binary, commandArgs := service.helper.directCommand(args)
	job, startErr := sb.ExecDetached(
		ctx,
		binary,
		commandArgs,
		msb.JobSpec{User: service.execUser, Env: service.env},
	)
	if startErr != nil {
		return fmt.Errorf("start %s: %w", service.startLabel, startErr)
	}
	defer func() {
		if closeErr := job.Close(); closeErr != nil {
			ui.Verbosef(service.closeNote, closeErr)
		}
	}()

	if readyErr := awaitJobReady(
		ctx,
		job,
		service.label,
		service.probe,
		service.onUnhealthy,
		service.timeout,
		service.pollInterval,
	); readyErr != nil {
		return readyErr
	}
	ui.Verbose(service.readyNote)
	return nil
}
