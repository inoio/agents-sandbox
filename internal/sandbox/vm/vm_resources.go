package vm

import (
	"context"
	"fmt"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/resize"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// resizeConvergeTimeout bounds the wait for an accepted CPU/memory resize to
// converge inside the guest. It is a variable so tests can shrink it.
var resizeConvergeTimeout = 10 * time.Second

// reconcileResourceConfig applies requested CPUs/memory/root-disk changes to an
// existing (reused) VM via the SDK's tracked modification, then waits (bounded)
// on the live resize operations it accepted and reports each resource's actual
// guest convergence. A returned plan is not completion: only the wait decides
// whether CPU and memory applied. A refused shrink fails the modify call before
// any operation, and is reported as such.
//
// A memory request equal to the saved config stages no change, so there is
// nothing to wait on. Because an earlier grow can be accepted into the saved
// config and still not have reached the guest, that case is confirmed by reading
// the runtime's latest recorded resize operation instead.
//
// Root disk is not a tracked resource; its growth is staged by
// buildModifyOptions and confirmed by the persisted config read-back, not by
// this wait.
//
//nolint:nilerr // Returning nil when config read fails is intentional — treat as no-op
func reconcileResourceConfig(
	ctx context.Context,
	handle msb.SandboxHandle,
	opts options.RunOptions,
	ui termio.Logger,
) error {
	cfg, err := handle.Config()
	if err != nil || cfg == nil {
		return nil
	}
	mo := buildModifyOptions(cfg, opts, ui)
	memoryRequested := opts.Memory != ""
	if stagedModification(mo) {
		if _, err := resize.ApplyLiveChange(ctx, handle, mo, resizeConvergeTimeout); err != nil {
			return err
		}
	}
	// A memory change is confirmed by the wait; only a request that staged none
	// (already matching the saved config) needs the recorded-operation read.
	if memoryRequested && mo.MemoryMiB == 0 {
		return confirmRecordedMemory(ctx, handle)
	}
	return nil
}

// stagedModification reports whether mo asks the runtime for any live change.
func stagedModification(mo msb.ModifyOptions) bool {
	return mo.CPUs != 0 || mo.MemoryMiB != 0 || mo.RootDiskSizeMiB != 0
}

// confirmRecordedMemory confirms a memory request that staged no change by
// reading the runtime's latest recorded resize operation for memory. A memory
// operation is identified by either its status resource or its requested target,
// so a record whose status resource is empty is not skipped. Any applied memory
// operation, or none at all, means the guest runs the requested config; a
// recorded but non-applied operation names the state rather than assuming
// success. A read error is reported, never treated as success.
//
// "No recorded memory operation ⇒ confirmed" relies on the SDK read contract
// ("empty means no recorded request"); if the runtime pruned an
// accepted-but-unconverged operation's history without a restart, the read would
// be empty and the request treated as confirmed — a narrow, accepted residual.
// Observation is deliberately not read here, consistent with the shared
// applier's unconfirmed-resize check: the wait path already surfaces
// unsupported observation as a ResizeWaitError.
// The read runs under the same convergence deadline as the wait, so a stalled
// read cannot block the launch past resizeConvergeTimeout.
func confirmRecordedMemory(ctx context.Context, handle msb.SandboxHandle) error {
	ctx, cancel := context.WithTimeout(ctx, resizeConvergeTimeout)
	defer cancel()
	operations, err := handle.ResizeOperations(ctx)
	if err != nil {
		return fmt.Errorf("read live resize operations: %w", err)
	}
	var nonAppliedState msb.ResizeConvergence
	var sawMemory bool
	for _, operation := range operations {
		isMemory := operation.Status.Resource == msb.ResizeResourceMemory ||
			operation.RequestedTarget.Resource == msb.ResizeResourceMemory
		if !isMemory {
			continue
		}
		if operation.Status.State == msb.ResizeConvergenceApplied {
			return nil
		}
		sawMemory = true
		nonAppliedState = operation.Status.State
	}
	if sawMemory {
		return fmt.Errorf("live resource change did not converge: memory is %s", nonAppliedState)
	}
	return nil
}

// buildModifyOptions derives the live resource change for opts against the boot
// config, clamping each requested value to its boot maximum with a warning. A
// zero CPUs means "all CPUs" (left unchanged); a zero MemoryMiB means
// "unchanged". A root disk grows to a larger requested size; a smaller one is a
// recreate (reconfig.PlanReconfig), never staged here.
func buildModifyOptions(cfg *msb.SandboxConfig, opts options.RunOptions, ui termio.Logger) msb.ModifyOptions {
	var mo msb.ModifyOptions
	if opts.CPUs != 0 {
		want := opts.CPUs
		if cfg.MaxCPUs > 0 && want > cfg.MaxCPUs {
			ui.Warnf("cpus limited to %d (boot maximum); requested %d", cfg.MaxCPUs, opts.CPUs)
			want = cfg.MaxCPUs
		}
		if want != cfg.CPUs {
			mo.CPUs = want
		}
	}
	if opts.Memory != "" {
		want := options.ParseMemory(opts.Memory)
		if cfg.MaxMemoryMiB > 0 && want > cfg.MaxMemoryMiB {
			ui.Warnf("memory limited to %d MiB (boot maximum); requested %d MiB", cfg.MaxMemoryMiB, want)
			want = cfg.MaxMemoryMiB
		}
		if want != cfg.MemoryMiB {
			mo.MemoryMiB = want
		}
	}
	// An unset or unparseable disk size reads as 0, which never grows the disk.
	if want, _ := options.ParseMemoryOK(opts.DiskSize); cfg.RootDisk != nil && want > cfg.RootDisk.SizeMiB {
		mo.RootDiskSizeMiB = want
	}
	return mo
}
