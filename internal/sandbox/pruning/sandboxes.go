package pruning

import (
	"context"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// tryProjectVMLock takes a project's VM lock exclusively without waiting. It is
// a variable so a test can make the acquire fail.
var tryProjectVMLock = state.TryProjectVMLock

// SandboxReport summarizes a PruneSandboxes run. LeftInPlace holds the stale
// project VMs that still exist after the run, by key, as the snapshot listed
// them: in use, or not removable. The later phases retain their artifacts
// (PruneState.keeping).
type SandboxReport struct {
	VMsPruned   int
	Details     []StaleEntry
	LeftInPlace map[state.Key]msb.SandboxHandle
}

// removalOutcome is what an attempt to remove a sandbox left behind. The zero
// value is removalLeftInPlace, the safe reading: an outcome nobody set keeps
// whatever the sandbox references.
type removalOutcome int

// gomutants:disable-regexp ^\s*return\sremovalLeftInPlace$ RETURN_ZERO reason="removalLeftInPlace is the zero value of removalOutcome, so RETURN_ZERO compiles to the identical constant"

const (
	// removalLeftInPlace: a sandbox still holds the name (in use, replaced by
	// another, or the removal failed), so whatever it references must stay.
	removalLeftInPlace removalOutcome = iota
	removalRemoved
	// removalGone: already removed; nothing is left to keep.
	removalGone
)

// PruneSandboxes prunes stale project VMs and stopped task sandboxes. Task
// sandboxes have no age gate (transient workers) but running ones are skipped. A
// stopped VM is pruned only when older than threshold (age 0 = no wait).
//
// A project VM is destroyed only under its project-VM lock, taken without
// waiting: a creation or a start holds it, so a VM in either is skipped and left
// for the next sweep. Under the lock its status is read again, because the
// snapshot may predate a start that has since finished. A dry run destroys
// nothing, so it counts from the snapshot without the lock.
func PruneSandboxes(
	ctx context.Context,
	pruneState PruneState,
	dryRun bool,
	ui termio.Reporter,
) (SandboxReport, error) {
	report := SandboxReport{VMsPruned: 0, Details: nil, LeftInPlace: map[state.Key]msb.SandboxHandle{}}
	for key, handle := range pruneState.ToPrune {
		if !msb.IsSandboxInactive(handle.Status()) {
			continue
		}
		if dryRun {
			report.record(handle)
			continue
		}
		switch removeProjectVM(ctx, key, handle, pruneState.Age, ui) {
		case removalRemoved:
			report.record(handle)
		case removalLeftInPlace:
			report.LeftInPlace[key] = handle
		case removalGone:
		}
	}
	for _, task := range pruneState.Tasks {
		if !msb.IsSandboxInactive(task.Status()) {
			continue
		}
		if dryRun || removeSandbox(ctx, task, ui) == removalRemoved {
			report.record(task)
		}
	}
	return report, nil
}

// removeProjectVM destroys a stale project VM under the exclusive project-VM
// lock and reports what it did. It judges the VM by its status read under
// the lock but destroys it through the snapshot's identity-bound handle, so a
// VM replaced under the same name is never adopted.
func removeProjectVM(
	ctx context.Context,
	key state.Key,
	snapshot msb.SandboxHandle,
	age time.Duration,
	ui termio.Reporter,
) removalOutcome {
	name := snapshot.Name()
	release, locked, err := tryProjectVMLock(key)
	if err != nil {
		warnPhaseFailuref(ctx, ui, "skipping sandbox %s: %v", name, err)
		return removalLeftInPlace
	}
	if !locked {
		ui.Verbosef("sandbox %s is in use (being created or started); skipping", name)
		return removalLeftInPlace
	}
	defer release()

	current, err := msb.Get().GetSandbox(ctx, name)
	if msb.IsNotFound(err) {
		ui.Verbosef("sandbox %s was already removed; skipping", name)
		return removalGone
	}
	if err != nil {
		warnPhaseFailuref(ctx, ui, "skipping sandbox %s: %v", name, err)
		return removalLeftInPlace
	}
	if !prunable(current, age) {
		ui.Verbosef("sandbox %s was used since the prune began; skipping", name)
		return removalLeftInPlace
	}
	return removeSandbox(ctx, snapshot, ui)
}

// removeSandbox removes a sandbox through its handle and reports what is left.
// A sandbox already removed, or replaced by another under its name, is skipped
// quietly; the replacement still exists, so it is left in place. Any other
// failure warns, leaves the sandbox in place, and the sweep moves on.
func removeSandbox(ctx context.Context, handle msb.SandboxHandle, ui termio.Reporter) removalOutcome {
	name := handle.Name()
	if err := handle.Remove(ctx); err != nil {
		if msb.IsNotFound(err) {
			ui.Verbosef("sandbox %s was already removed; skipping", name)
			return removalGone
		}
		if msb.IsReplaced(err) {
			ui.Verbosef("sandbox %s was replaced by another sandbox; skipping", name)
			return removalLeftInPlace
		}
		warnPhaseFailuref(ctx, ui, "failed to remove sandbox %s: %v", name, err)
		return removalLeftInPlace
	}
	return removalRemoved
}

// record counts a pruned sandbox and adds its detail line.
func (report *SandboxReport) record(handle msb.SandboxHandle) {
	report.VMsPruned++
	report.Details = append(report.Details, StaleEntry{
		Type:     StaleTypeVM,
		Name:     handle.Name(),
		Slug:     noteIdentity(handle).Slug,
		StaleFor: time.Since(handle.UpdatedAt()),
		Digest:   "",
	})
}

func RenderSandboxReport(ui termio.UI, r SandboxReport, dryRun bool) {
	ui.Outf("%s %d sandbox(es)", pruneReportPrefix(dryRun), r.VMsPruned)
	for _, d := range r.Details {
		ui.Verbosef("  %s (%s)", d.Name, d.Slug)
	}
}
