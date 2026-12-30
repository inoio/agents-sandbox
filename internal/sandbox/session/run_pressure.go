package session

import (
	"context"
	"math"
	"time"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/hostfigures"
	"github.com/inoio/agents-sandbox/internal/sandbox/autogrow"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/pressure"
	"github.com/inoio/agents-sandbox/internal/sandbox/resourceproposal"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	sandbox "github.com/inoio/agents-sandbox/internal/sandbox/vm"
)

// bootMaxMemoryMiB and hostAvailableMemoryMiB are the host-RAM reads the offer
// bounds come from. They are vars so a test can pin a host, rather than assert
// against the installed RAM and /proc/meminfo of the machine running the suite
// (the boot maximum is the host's whole-GiB RAM, so the raise the offer can
// suggest depends on it). Both read the shared host-figure seam.
var (
	bootMaxMemoryMiB       = sandbox.BootMaxMemoryMiB
	hostAvailableMemoryMiB = hostfigures.AvailableMemoryMiB
)

// offerMemoryRaiseAfterAttach detects a memory hit from the just-ended session
// and offers a raise. It runs inside the attach closure so the VM is still
// alive and the client lease not yet released/reaped. offerBootMaxMiB is the
// maximum the offer may suggest: the host's current RAM, which a next-launch
// recreate honours even when it exceeds the live VM's maximum. liveBootMaxMiB
// is the live VM's creation-time maximum, which the auto-grow ceiling is clamped
// to because no live resize can exceed it. It returns the shared outcome: the
// raise-persisted and ceiling-answered flags tell the caller whether the offer
// path persisted any raise — including a ceiling raise that writes
// memory-autogrow.max instead of memory — and whether an explicit-ceiling offer
// answered the hit. Best-effort: every error is swallowed by
// resourceproposal.DetectAndOfferMemoryRaise.
func offerMemoryRaiseAfterAttach(
	ctx context.Context,
	k state.Key,
	sb msb.SandboxObserver,
	summary pressureSummary,
	offerBootMaxMiB, liveBootMaxMiB uint32,
	oomOnly bool,
	opts options.RunOptions,
	ui promptUI,
) resourceproposal.MemoryRaiseOutcome {
	var marker *state.ResourcePressureState
	if hs, err := state.ReadState(k); err != nil {
		ui.Verbosef("reading home state for memory detection failed: %v (continuing)", err)
	} else {
		marker = hs.ResourcePressure
	}
	hostAvailableMiB, hostAvailableKnown := hostAvailableMemoryMiB()
	outcome := resourceproposal.DetectAndOfferMemoryRaise(resourceproposal.MemoryRaiseRequest{
		Context:  ctx,
		Key:      k,
		Observer: sb,
		Marker:   marker,
		Limits: resourceproposal.MemoryLimits{
			CurrentMiB: 0,
			// opts carries the limits the run applied: Run and Shell replace
			// the CLI-resolved values with prepare's applied limits.
			FallbackCurrentMiB: options.ParseMemory(opts.Memory),
			BootMaxMiB:         offerBootMaxMiB,
			AutogrowBootMaxMiB: liveBootMaxMiB,
			HostAvailableMiB:   hostAvailableMiB,
			HostAvailableKnown: hostAvailableKnown,
			AutogrowEnabled:    opts.MemoryAutogrowEnabled,
			AutogrowMaxMiB:     autogrowMaxMiB(opts),
		},
		WitnessedHeadroomTrip: summary.Tripped,
		OOMOnly:               oomOnly,
		Options:               opts,
		Paths:                 configpaths.Get(),
		UI:                    ui,
	})
	if outcome.PersistedMemorySetting != "" {
		ui.Infof("The raised memory limit applies on your next run.")
	}
	return outcome
}

// shouldOfferPermanentRaise reports whether a confirmed supervisor growth
// should be offered as a permanent memory setting: only when memory grew and
// the post-session repair offer neither persisted a raise nor already answered
// the session's explicit-ceiling question.
func shouldOfferPermanentRaise(
	outcome autogrow.Outcome,
	raiseOutcome resourceproposal.MemoryRaiseOutcome,
) bool {
	return outcome.GrownToMiB > 0 && !raiseOutcome.RaisePersisted && !raiseOutcome.CeilingAnswered
}

// supervisorConfig resolves the auto-grow policy for the attach. A disabled
// switch yields a zero config, which makes the supervisor a no-op. The applied
// memory is the plan's limit, so an unset memory resolves the launcher's
// default rather than zero (a zero basis would resolve a zero ceiling and
// silently disable growth).
func supervisorConfig(opts options.RunOptions, bootMaxMiB uint32, observer msb.SandboxObserver) autogrow.Config {
	if !opts.MemoryAutogrowEnabled {
		return autogrow.Config{}
	}
	appliedMiB := options.ParseMemory(opts.Memory)
	ceilingMiB, _ := autogrow.ResolveCeiling(bootMaxMiB, appliedMiB, autogrowMaxMiB(opts))
	return autogrow.Config{
		CeilingMiB:       ceilingMiB,
		HostAvailableMiB: hostAvailableMemoryMiB,
		LiveLimitMiB:     liveLimitMiBReader(observer),
	}
}

// liveLimitMiBReader reads the VM's current memory limit for the grow-only
// guard. The supervisor calls it immediately before a live change, so a limit
// another client raised cannot be overwritten with a lower absolute target.
func liveLimitMiBReader(observer msb.SandboxObserver) func(context.Context) (uint32, bool) {
	return func(ctx context.Context) (uint32, bool) {
		metrics, err := observer.Metrics(ctx)
		if err != nil || metrics == nil {
			return 0, false
		}
		limitMiB := metrics.MemoryLimitBytes >> 20
		if limitMiB > math.MaxUint32 {
			return math.MaxUint32, true
		}
		return uint32(limitMiB), true
	}
}

// autogrowMaxMiB is the configured explicit auto-grow ceiling, or zero when
// unset: unlike a memory size, an empty ceiling means "derive one".
func autogrowMaxMiB(opts options.RunOptions) uint32 {
	ceilingMiB, _ := options.ParseMemoryOK(opts.MemoryAutogrowMax)
	return ceilingMiB
}

// diskProbeTimeout bounds the in-guest disk probe, so a wedged guest cannot
// hang the end of a session.
const diskProbeTimeout = 10 * time.Second

// postSessionScanTimeout bounds the end-of-serve OOM/metrics scan, so a wedged
// log or metrics read cannot hang a process whose signal context is already
// cancelled.
const postSessionScanTimeout = 10 * time.Second

// offerDiskRaiseAfterAttach probes the VM's disk limits through the guest
// helper's disk verb and offers to raise any that ran short. It runs after every
// attach end except a signal, since disk pressure rarely ends a session.
// Best-effort: a failed probe or state read is logged at verbose and offers
// nothing. A pre-helper retained image has no disk probe and degrades here.
func offerDiskRaiseAfterAttach(
	ctx context.Context,
	k state.Key,
	sb msb.SandboxExecutor,
	opts options.RunOptions,
	ui promptUI,
) {
	probeCtx, cancel := context.WithTimeout(ctx, diskProbeTimeout)
	defer cancel()
	command, args := pressure.DiskProbeCommand()
	result, err := sb.Exec(probeCtx, command, args, msb.ExecRequest{})
	if err != nil {
		ui.Verbosef("disk probe failed: %v (continuing)", err)
		return
	}
	if !result.Success() {
		ui.Verbosef("disk probe failed: exit code %d (continuing)", result.ExitCode())
		return
	}
	var markers map[string]state.DiskPressureState
	if hs, readErr := state.ReadState(k); readErr != nil {
		ui.Verbosef("reading home state for disk detection failed: %v (continuing)", readErr)
	} else {
		markers = hs.DiskPressure
	}
	raised := resourceproposal.DetectAndOfferDiskRaise(
		k,
		pressure.ParseDiskUsage(result.Stdout()),
		markers,
		resourceproposal.WithHostFreeSpace(resourceproposal.RunDiskLimits(opts)),
		opts,
		configpaths.Get(),
		ui,
	)
	if len(raised) > 0 {
		ui.Infof("The raised disk limits apply on your next run.")
	}
}
