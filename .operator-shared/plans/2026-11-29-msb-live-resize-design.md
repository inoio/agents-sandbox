---
description: Design for issue #917 - adopt the microsandbox SDK's live-resize operation model in the msb seam so vm.reconcileResourceConfig waits (bounded) on the accepted CPU/memory operations and reports actual guest convergence (applied / guest-refused / failed / not-converged) instead of treating a returned plan as success.
read_if: Implementing #917; changing internal/sandbox/vm/vm_resources.go (reconcileResourceConfig / buildModifyOptions / the memory convergence wait), the msb.SandboxResourceControl resize surface or its mock, the resize drift register, or the "plan means applied" wording in specs/architecture/msb-seam.md, guides/msb-sdk-integration.md, or specs/resources/resource-limit-proposal.md.
---

# msb: live resize operation model (tracked outcomes)

Status: proposed. Issue #917. Base: `main` (SDK v0.8.3; #906 migration, #924 projection
reduction, #923 adapter decisions all landed). Source: `guides/msb-sdk-integration.md` §1.3.

## Intent

`reconcileResourceConfig` grows CPUs/memory/root disk through the plan-based `Modify` and then,
for memory only, hand-polls `Metrics.MemoryLimitBytes` for up to 10 s to guess whether the change
landed (`vm/vm_resources.go`). CPU and root-disk convergence are never observed. v0.8 adds an
operation model that reports this directly: `ModifyWithResizeTracking` returns exact per-resource
`ResizeOperation`s, and `WaitForResizeOperationsWithTimeout` returns each resource's
`ResourceConvergenceState`. The launcher should use them: wait on the operations it just accepted,
and report what the guest actually did — including `guest-refused`, `failed`, and superseded/timeout —
rather than assuming a returned plan is completion. This is the evidence half of #917; the
auto-resize policy half is filed separately as #965.

## What is true today

- `reconcileResourceConfig(ctx, handle, opts, ui)` (`internal/sandbox/vm/vm_resources.go`):
  1. reads `handle.Config()`, derives the change with `buildModifyOptions` → `(ModifyOptions, wantMiB)`;
  2. when the change is non-empty, sets `Policy = NoRestart` and calls `handle.Modify`, failing on
     `plan.Conflicts`;
  3. when `wantMiB != 0`, calls `waitForMemoryLimit(ctx, handle.Metrics, wantMiB)` — a hand-rolled
     `Metrics.MemoryLimitBytes` poll with its own direction logic (`errMemoryLimitNotApplied`,
     `errMemoryLimitUnknown`) and its own interpretation ("the runtime does not unplug memory").
- `buildModifyOptions` stages any memory difference in either direction — a raise **or** a decrease
  (`want != cfg.MemoryMiB`) — and a root-disk grow; a root-disk *decrease* is a recreate handled by
  `reconfig.PlanReconfig`, never staged here. `vm_resources_test.go` pins the staged-decrease path
  (`TestReconcileResourceConfigMemoryDecreaseNotApplied`, `...DecreaseAfterSavedDecrease`).
- Its one caller, `reconcileResources` (`vm/vm_lifecycle.go`), treats any error as a warning
  (`"could not reconcile VM resources: %v"`) and continues the run.
- The SDK surface (v0.8.3, `sdk/go/core`): `ModifyWithResizeTracking(ctx, ModifyOptions) →
  *SandboxModificationResult{Plan, ResizeOperations}` (operations nil for a dry run, a non-live
  change, or an older runtime); `WaitForResizeOperationsWithTimeout(ctx, ops, timeout) →
  ([]ResourceResizeStatus, error)` where a `*ResizeTimeoutError` carries the last `Status` and a
  `*ResizeWaitError{Reason}` reports `superseded`/`interrupted`/`history_unavailable`/
  `invalid_response`/`observation_unavailable`. `ResourceConvergenceState` is
  `accepted`/`converging`/`applied`/`guest-refused`/`failed`. A wait accepts one or two operations
  (this is `cpus` + `memory`). Root disk is **not** a tracked resource.
- The SDK notes a live memory resize is asynchronous (returns `accepted` before the guest converges)
  and that a returned plan is not guest completion. Memory shrink now exists in v0.8: the local
  runtime samples guest pressure before a shrink and fails the `Modify` request with a
  `memory_pressure` control error when the guest cannot release enough
  (`crates/runtime/lib/runner/control/resize_memory.rs` `unsafe_memory_shrink`, called before the
  executor records the configuration transition), so the launcher's old "the runtime never unplugs
  memory" assumption is stale. `guest-refused`/`failed` convergence states exist in the shared type
  but the local observer produces only `accepted`/`converging`/`applied`.

## Goals

- Confirm CPU and memory changes against the guest after `Modify`, with a bounded wait.
- Surface a non-applied change (`guest-refused`, `failed`, `superseded`, timeout, wait failure) to the
  user instead of the silent "assumed applied".
- Keep the run's latency class unchanged: the run already blocks up to ~10 s for the memory poll.
- Correct the docs that equate a returned plan with guest completion, and the stale no-shrink claim.

## Non-goals

- Any **policy** that acts on the convergence result (auto-grow/shrink, retries, re-proposals). The
  OOM/disk proposal path (`specs/resources/resource-limit-proposal.md`) keeps its own behavior; a
  supervisor is #965.
- Mid-session resize. `reconcileResourceConfig` runs in the prepare/reconfig stage only.
- Changing *when* a raise is proposed (that is #676's policy).

## Anti-goals

- Reporting a change as applied when the wait observed `converging`/`accepted` at the deadline.
- Blocking the launch on an unbounded wait, or on a sandbox whose status can never be read.
- Letting an SDK enum cross the seam (`msb-seam.md`).

## Approaches considered

### Blocking vs async

- **A (chosen): bounded blocking wait.** After `Modify`, wait on the returned operations with the
  existing ~10 s budget and map the per-resource state into the run's message. No new latency class —
  the memory poll already blocked up to 10 s — and the launch can tell the user whether the raise
  landed before the session starts.
- **B: async / next-launch reporting.** Record the operations and report later. Rejected: the first
  run cannot say whether the change applied, and it needs a new persisted surface and a reporting
  command; the SDK's bounded wait makes the answer available now.

### Seam shape

- **A (chosen): mirror the two-step SDK model.** `ModifyWithResizeTracking` followed by
  `WaitForResizeOperationsWithTimeout`, with launcher-owned resize value types. Honest to the SDK's
  operation model, trivially testable through the existing mock, and the launcher owns the timeout
  and the message.
- **B: one adapter-composed `ModifyAndWait` method.** The adapter would run both calls, keep the
  operations internal, and return only convergence verdicts. Simpler consumer surface, but it hides
  the operation identities, folds the error-class translation into the adapter's control flow, and
  departs from the "thin translation per family" shape. Rejected for now; revisit if the mirrored
  passthrough type proves pure overhead.

### The existing memory poll

- **A (chosen): remove it.** The runtime is SDK-pinned (`msb.PinnedRuntimeVersion`), so tracking is
  available; nil operations mean nothing was staged. Keeping a second, weaker confirmation path
  contradicts "one model".
- **B: keep it as a fallback** when the result carries no operations (an older runtime). Rejected:
  the runtime is pinned to the SDK line, and a nil result means a dry run or a non-live change — there
  is nothing to confirm. Keeping it would preserve the stale "never unplugs" logic.

## Design

### 1. Seam additions (`internal/sandbox/msb`)

Add to `SandboxResourceControl` (`sandbox.go`), beside the existing `Modify`:

```go
// SandboxModificationResult pairs the plan with the live resize operations the
// runtime accepted, for the caller to wait on. Operations is empty when the
// change was not a live one (a dry run, a non-live change, or older runtime).
type SandboxModificationResult struct {
    Plan       *SandboxModificationPlan
    Operations []ResizeOperation
}

ModifyWithResizeTracking(ctx context.Context, opts ModifyOptions) (*SandboxModificationResult, error)
WaitForResizeOperations(ctx context.Context, ops []ResizeOperation, timeout time.Duration) ([]ResizeStatus, error)
ResizeOperations(ctx context.Context) ([]ResizeOperation, error)
```

Per `msb-seam.md`'s "values out" rule, the resize value types are launcher-owned (the launcher
branches on `ResizeStatus.Resource` and `.State`, and SDK enums must not cross the seam):

- `ResizeResource string` — mirrors `cpus`/`memory` verbatim.
- `ResizeConvergence string` — mirrors `accepted`/`converging`/`applied`/`guest-refused`/`failed`.
- `ResizeStatus struct { Resource ResizeResource; Requested, Actual, Enforced string; State ResizeConvergence }`
  — the wait result, the type the launcher reads.
- `ResizeOperation struct { ID, RuntimeBootID string; Generation uint64; RequestedTarget, AcceptedTarget ResizeTarget; Status ResizeStatus; Outcome, Observation string }`
  — a passthrough the launcher holds and hands back to the wait; the SDK re-reads every field, so it is
  mirrored whole. `Outcome`/`Observation` stay plain `string` because the launcher never branches on
  them (`JobInfo.State` precedent).
- `ResizeTarget struct { Resource ResizeResource; Online uint32; TotalMiB uint64 }`.

`translate.go` gains `modifyWithResizeTrackingOptions` (can reuse `modifyOptions`), a
`resizeOperationsFrom`/`resizeStatusFrom` projector, and drift-register entries for
`msbSdk.SandboxModificationResult`, `msbSdk.ResizeOperation`, `msbSdk.ResizeTarget`,
`msbSdk.ResourceResizeStatus` (with a reason-bearing `notModeled` for any field the launcher does not
model). `realSandboxHandle` implements both methods over `w.handle`; the `msbtest.MockSandboxHandle`
gains a `ResizeOperations`/`ResizeStatuses` (or func) field and records the wait timeout.

**Error mapping.** The adapter returns the SDK's `*ResizeTimeoutError`/`*ResizeWaitError` unchanged
(they are values the launcher inspects with `errors.As`), or folds them behind small launcher
predicates if the boundary test prefers — the launcher must distinguish "timed out (partial status)"
from "wait failed (reason)" from a transport error. This is the one seam detail left to the builder:
whether `ErrResizeTimeout`/`ErrResizeWait` surface as launcher predicates (`msb.IsResizeTimeout`) or
as typed errors the launcher unwraps. Recommendation: typed errors, since the payload (`Status`,
`Reason`) is part of the message and the adapter would otherwise re-encode it.

### 2. Launcher mapping (`vm/vm_resources.go`)

`reconcileResourceConfig` becomes:

1. `cfg := handle.Config()`; `mo, _ := buildModifyOptions(...)` (the `wantMiB` return is no longer
   needed by the caller — see §4).
2. When the change is non-empty: `Policy = NoRestart`; `result, err := handle.ModifyWithResizeTracking(ctx, mo)`;
   fail on `err`; fail on `result.Plan.Conflicts` (unchanged `summarizeConflicts`). A refused shrink
   arrives **here**, as this `err` (`memory_pressure`, before any config transition) — wrap it so the
   message names the shrink.
3. When `len(result.Operations) > 0`: `statuses, err := handle.WaitForResizeOperations(ctx, result.Operations, resizeConvergeTimeout)`.
   The wait returns terminal states on success (`applied`, or `guest-refused`/`failed` where the
   backend produces them) or a `*ResizeTimeoutError` carrying the last observed status. Translate
   **per resource**, never wholesale:
   - `applied` → success, whether reached on the success path or read from `ResizeTimeoutError.Status`
     (the error "preserves completed per-resource reads").
   - `guest-refused` / `failed` → an error naming the resource and value.
   - `accepted` / `converging` → not converged within the budget (reachable only via a timeout, since
     the wait does not return them on success); report as such, never as applied.
   - err is a `*ResizeWaitError` (no status) → report its `Reason`
     (`superseded`/`interrupted`/`observation_unavailable`/…).
   - other err → transport failure.
   On the local runtime only `accepted`/`converging`/`applied` occur, so the `guest-refused`/`failed`
   branches are defensive for the shared type; the local refusal is the step-2 Modify error.
4. Aggregate the non-applied resources into one returned error; `reconcileResources` keeps warning it
   and continuing. Ergo a failed raise is surfaced, never silent.

Timeout: rename `memoryConvergeTimeout` → `resizeConvergeTimeout` (same 10 s default, still a test
variable). Drop `memoryConvergeInterval` (no polling) and the `errMemoryLimitNotApplied`/
`errMemoryLimitUnknown` sentinels.

### 3. What is *not* confirmed

- **Root disk.** Not a tracked resource. `buildModifyOptions` still stages a live grow, and the plan's
  disposition plus the persisted `SandboxConfig.RootDisk.SizeMiB` read-back remain its evidence (the
  KVM findings in `specs/resources/resource-limit-proposal.md`). No change here.
- **Non-memory no-op requests.** When the desired CPU count or disk size already equals the resource's
  config, nothing is staged and there is nothing to wait on.
- **A memory request equal to the saved config.** Nothing is staged, but the saved config can be
  ahead of the guest after an earlier grow that was accepted and timed out. It is confirmed by
  reading the runtime's latest recorded operation for memory (`ResizeOperations`): an applied record,
  or none, passes; a recorded non-applied one is reported.

### 4. Dropping the divergence poll

Today the memory poll also runs when no change is staged, to catch a saved-config-vs-live divergence
("the saved config can diverge from the guest"). That divergence came from a memory decrease the
runtime accepted into the saved config but never applied to the guest, under the stale never-unplugs
model. In v0.8 the local runtime's `unsafe_memory_shrink` samples guest pressure *before* the
executor records the configuration transition, and a refused shrink fails the `Modify` request
(§steps above) — so the saved config is never advanced past a shrink the guest would refuse, and the
wait only ever sees a change the runtime intends to apply. The hand-poll's per-tick convergence
guessing is gone; the saved-config-ahead-of-guest case that remains (an accepted grow that timed out)
is read from the runtime's recorded operation instead (§3), not by polling `Metrics`.
`buildModifyOptions` no longer needs to return `wantMiB`; simplify
its signature to `(msb.ModifyOptions)` (verify no other caller).

### 5. Docs and spec corrections

- `msb-seam.md`: add the new resize types and methods to "Launcher-owned types"; the drift-register
  prose stays. Remove/repair the register reason for `SandboxModificationPlan`'s `Applied` field
  ("the launcher treats a returned plan as applied") once that is no longer true.
- `guides/msb-sdk-integration.md` §1.3: mark live resize settled, describing the adopted
  `ModifyWithResizeTracking` + bounded `WaitForResizeOperations`, the `ResizeOperations` read that
  confirms a matching-config memory request, and the recorded non-adoptions (`WaitUntilResized`
  convenience, the plan's own `ResizeStatus`).
- `specs/resources/resource-limit-proposal.md` §5 and the Seams/Timing lines: replace the
  hand-poll description with the tracked wait, and drop the "the runtime does not unplug memory"
  claim (stale; v0.8 shrinks with pressure admission). Keep the "a live resize is asynchronous"
  finding.
- `changelog.d/<PR>.changed.md`.

## Testing

- **vm unit** (`vm_resources_test.go` plus a focused file): `applied` returns nil; a `guest-refused`
  (and `failed`) status surfaces an error naming the resource; a `*ResizeTimeoutError` whose `Status`
  is mixed (`cpus=applied`, `memory=converging`) reports only memory not-converged; a
  `*ResizeWaitError{Reason: superseded}` reports the reason; a `Modify` error (a refused shrink,
  `memory_pressure`) surfaces with the shrink named; a plan with conflicts still fails before
  waiting; an empty `Operations` waits not at all; a combined CPU+memory change reports both.
- **msb unit**: `modifyWithResizeTrackingOptions` translation; the projectors; the drift register for
  the four new SDK structs; the mock records the timeout and returns the configured statuses.
- **Real VM (`msb` tag / KVM host, user-run)**: that a live memory growth returns `applied` within
  the budget, that a shrink the guest cannot meet surfaces the `memory_pressure` refusal from
  `Modify` (not a wait status), and that the plan is *not* treated as completion before the wait
  returns.

## Staging

1. Seam: the two methods, the value types, projectors, register, mock. (Compiler-green, unused.)
2. Consumer: `reconcileResourceConfig` uses them; remove the poll and its sentinels; the vm tests.
3. Docs/spec/changelog corrections.

## Builder calls (settled here, correctable)

- Two-step seam over an adapter-composed convenience (Approaches §Seam shape).
- Remove the metrics poll rather than keep it as a fallback (Approaches §poll).
- Root disk is out of scope: not a tracked resource.
- 10 s bounded wait, reusing the existing timeout value.
