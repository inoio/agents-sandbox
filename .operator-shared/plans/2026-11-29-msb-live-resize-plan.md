---
description: TDD implementation plan for #917 - adopt the SDK's live-resize operation model in the msb seam so vm.reconcileResourceConfig waits (bounded) on the accepted CPU/memory operations and reports actual guest convergence, replacing the hand-rolled Metrics memory poll.
read_if: Executing #917; touching internal/sandbox/vm/vm_resources.go (reconcileResourceConfig, buildModifyOptions, the memory convergence wait), the msb.SandboxResourceControl resize surface, its translators/register, or the msbtest mock; or the plan-as-completion wording in specs/architecture/msb-seam.md, guides/msb-sdk-integration.md, or specs/resources/resource-limit-proposal.md.
---

# msb live resize operation model Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Wait on the live resize operations the runtime accepted and report each resource's actual guest convergence (`applied`/`guest-refused`/`failed`/not-converged) from `reconcileResourceConfig`, replacing the hand-rolled `Metrics` memory poll.

**Architecture:** The `msb` seam gains two methods over the SDK's operation model — `ModifyWithResizeTracking` (plan + accepted operations) and `WaitForResizeOperations` (per-resource convergence, bounded) — with launcher-owned resize value types and launcher typed errors. `reconcileResourceConfig` calls them, maps each resource's state to a message, and drops `waitForMemoryLimit`/`pollMemoryRaise` and the `errMemoryLimit*` sentinels. Root disk stays out of scope (not a tracked resource).

**Tech Stack:** Go 1.27, module `github.com/inoio/agents-sandbox`, microsandbox SDK v0.8.3 (`sdk/go`), golangci-lint.

**Spec:** `.operator-shared/plans/2026-11-29-msb-live-resize-design.md`

## Global Constraints

- Base is `main` after #906 (SDK v0.8), #924 (projection reduction, PR #925) and #923 (adapter decisions, PR #928). `realSandboxHandle` wraps `*msbSdk.Sandbox`; the projection layer is cut to behavior-bearing types.
- `phase4_boundary_test.go` must stay green: no production (non-`_test.go`) package outside `internal/sandbox/msb` may import `msbSdk`. Every SDK type stays inside the adapter; the `vm` consumer sees only launcher types.
- `roles_boundary_test.go` must stay green: adding methods to `SandboxResourceControl` updates the `SandboxHandle` composite automatically (it embeds the role). The test computes the union, so no edit should be needed — if it fails, the role/composite wiring is wrong.
- Unit tests must stay FFI-free: swap the package-level method-expression seams (`realSandboxHandleModifyWithResizeTracking`, `realSandboxHandleWaitForResizeOperations`) or use `msbtest` doubles; never load the native library.
- The wait is **bounded**: `resizeConvergeTimeout` defaults to `10 * time.Second` and stays a test variable. No unbounded wait.
- Report **per resource**: a timeout's partial reads must be honored (`cpus=applied`, `memory=converging` reports only memory not-converged). Never collapse a mixed result into one verdict.
- A returned plan is **not** completion: `Plan.Conflicts` still fails first, then the wait decides the resources.
- Root disk is **out of scope** (not a tracked resource): `buildModifyOptions` keeps staging a live grow; its evidence stays plan disposition + `SandboxConfig.RootDisk.SizeMiB`.
- On the local runtime only `accepted`/`converging`/`applied` occur; `guest-refused`/`failed` are handled defensively and a refused shrink arrives as a `Modify` error (`memory_pressure`), not a wait status.
- Format with `make fmt` (never `go fmt`); lint with `make lint` (never `go vet`); run `make check` before finalizing.
- A behavior change needs a `changelog.d/<PR-number>.<type>.md` fragment (use the literal `<PR-number>`).

## Review Focus

- **A refused memory shrink** (the runtime's pre-dispatch `memory_pressure` admission) must surface, not be swallowed as "plan applied" when nothing is staged. Pinned by Task 3's `TestReconcileResourceConfigModifyErrorSurfaces`.
- **A per-resource timeout** where one resource applied before the deadline must report only the unfinished one. Pinned by Task 3's `TestReconcileResourceConfigTimeoutReportsOnlyUnfinished`.
- **A wait that returns `guest-refused`/`failed`** (shared/cloud type) must be an error, never success. Pinned by Task 3's `TestReconcileResourceConfigRefusedSurfaces`.
- **A result with no operations** (a dry run or a non-live change) must not wait and must not error. Pinned by Task 3's `TestReconcileResourceConfigNoOperationsDoesNotWait`.
- **A plan conflict** must still fail before any wait. Pinned by Task 3's `TestReconcileResourceConfigPlanConflictFailsBeforeWait`.

## Amendment — matching-config memory confirmation (2026-11-29)

The original plan retired the "request equal to the saved config" case as a no-op. It is not: an
earlier grow can be accepted into the saved config and time out with the guest still converging, so a
later identical request stages nothing yet must still confirm the guest. The consumer now confirms
that case by reading the runtime's recorded operation — `SandboxResourceControl.ResizeOperations`
(adapter over `(*msbSdk.Sandbox).ResizeOperations`, translating via `resizeOperationsFrom`) — and
reporting a recorded non-applied memory operation instead of assuming success. `reconcileResourceConfig`
tracks whether a nonzero memory value was requested (`opts.Memory != ""`); when a memory request
staged no change (`mo.MemoryMiB == 0`) it calls `confirmRecordedMemory`. Task 2's role surface and
mock gain `ResizeOperations`; Task 3 gains the confirmation path and its tests.

---

### Task 1: Launcher resize value types, projectors, and drift register

**Files:**
- Modify: `internal/sandbox/msb/config_values.go` (add the resize value types beside `SandboxModificationPlan`)
- Modify: `internal/sandbox/msb/translate.go` (projectors and four register pairs)
- Test: `internal/sandbox/msb/translate_test.go` (register entries + a value-translation test)

**Interfaces:**
- Consumes: `modificationPlanFrom(*msbSdk.SandboxModificationPlan) *SandboxModificationPlan` (existing).
- Produces:
  - `type ResizeResource string` (`cpus`/`memory`, values verbatim) with constants `ResizeResourceCPUs`, `ResizeResourceMemory`
  - `type ResizeConvergence string` (`accepted`/`converging`/`applied`/`guest-refused`/`failed`, values verbatim) with constants `ResizeConvergenceAccepted`, `ResizeConvergenceConverging`, `ResizeConvergenceApplied`, `ResizeConvergenceGuestRefused`, `ResizeConvergenceFailed`
  - `type ResizeTarget struct { Resource ResizeResource; Online uint32; TotalMiB uint64 }`
  - `type ResizeStatus struct { Resource ResizeResource; Requested, Actual, Enforced string; State ResizeConvergence }`
  - `type ResizeOperation struct { ID, RuntimeBootID string; Generation uint64; RequestedTarget, AcceptedTarget ResizeTarget; Status ResizeStatus; Outcome, Observation string }`
  - `type SandboxModificationResult struct { Plan *SandboxModificationPlan; Operations []ResizeOperation }`
  - `sandboxModificationResultFrom(*msbSdk.SandboxModificationResult) *SandboxModificationResult`, `resizeOperationsFrom([]msbSdk.ResizeOperation) []ResizeOperation`, `resizeOperationFrom`, `resizeTargetFrom`, `resizeStatusFrom`, `resizeStatusesFrom([]msbSdk.ResourceResizeStatus) []ResizeStatus`, `resizeResourceFrom`, `resizeConvergenceFrom`
  - `resizeOperationsTo([]ResizeOperation) []msbSdk.ResizeOperation` (round-trip for the wait request)

- [ ] **Step 1: Write the failing test**

Append to `internal/sandbox/msb/translate_test.go`:

```go
func TestSandboxModificationResultFromTranslatesResizeOperations(t *testing.T) {
	sdk := &msbSdk.SandboxModificationResult{
		Plan: msbSdk.SandboxModificationPlan{},
		ResizeOperations: []msbSdk.ResizeOperation{{
			ID:            "op-1",
			RuntimeBootID: "boot-1",
			Generation:    3,
			RequestedTarget: msbSdk.ResizeTarget{Resource: msbSdk.ResourceMemory, TotalMiB: 4096},
			AcceptedTarget:  msbSdk.ResizeTarget{Resource: msbSdk.ResourceMemory, TotalMiB: 4096},
			Status: msbSdk.ResourceResizeStatus{
				Resource: msbSdk.ResourceMemory, State: msbSdk.ResourceConvergenceStateAccepted,
			},
			Outcome:     msbSdk.ResizePending,
			Observation: msbSdk.ResizeObservationUnavailable,
		}},
	}
	got := sandboxModificationResultFrom(sdk)
	if len(got.Operations) != 1 {
		t.Fatalf("operations = %d, want 1", len(got.Operations))
	}
	op := got.Operations[0]
	if op.RequestedTarget.Resource != ResizeResourceMemory || op.RequestedTarget.TotalMiB != 4096 {
		t.Errorf("requested target = %+v", op.RequestedTarget)
	}
	if op.Status.State != ResizeConvergenceAccepted {
		t.Errorf("state = %q, want accepted", op.Status.State)
	}
	if op.Outcome != "pending" || op.Observation != "unavailable" {
		t.Errorf("outcome/observation = %q/%q", op.Outcome, op.Observation)
	}
}

func TestResizeOperationsToRoundTrips(t *testing.T) {
	in := []ResizeOperation{{
		ID: "op-1", RuntimeBootID: "boot-1", Generation: 3,
		RequestedTarget: ResizeTarget{Resource: ResizeResourceMemory, TotalMiB: 4096},
		AcceptedTarget:  ResizeTarget{Resource: ResizeResourceMemory, TotalMiB: 4096},
		Status:          ResizeStatus{Resource: ResizeResourceMemory, State: ResizeConvergenceAccepted},
		Outcome:         "pending", Observation: "unavailable",
	}}
	sdk, err := resizeOperationsTo(in)
	if err != nil {
		t.Fatalf("resizeOperationsTo: %v", err)
	}
	if len(sdk) != 1 || sdk[0].ID != "op-1" || sdk[0].Outcome != msbSdk.ResizePending {
		t.Fatalf("round trip = %+v", sdk)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/sandbox/msb/ -run 'TestSandboxModificationResultFrom|TestResizeOperationsTo'`
Expected: FAIL — `undefined: sandboxModificationResultFrom`, `undefined: ResizeOperation`.

- [ ] **Step 3: Add the value types in `internal/sandbox/msb/config_values.go`**

Add the `ResizeResource`, `ResizeConvergence`, `ResizeTarget`, `ResizeStatus`, `ResizeOperation`, `SandboxModificationResult` types from the Interfaces block with their constants, with doc comments in the file's existing style. `ResizeResource`/`ResizeConvergence` are string-backed mirrors of the SDK enums (values verbatim so `==` and `string(x)` keep working); `Outcome`/`Observation` are plain `string` (the launcher never branches on them — the `JobInfo.State` precedent).

- [ ] **Step 4: Add the projectors and register pairs in `internal/sandbox/msb/translate.go`**

Add the projector functions from Interfaces, following the existing `modificationPlanFrom`/`diskCompactionResultFrom` shape. `sandboxModificationResultFrom(nil)` returns nil; `ResizeOperations` is translated element-wise (a nil slice stays nil).

Add four register pairs beside `sandboxModificationPlanProjected`/`...NotModeled`:

```go
sandboxModificationResultProjected = map[string]struct{}{"Plan": {}, "ResizeOperations": {}}
sandboxModificationResultNotModeled = map[string]string{}

resizeOperationProjected = map[string]struct{}{
	"ID": {}, "RuntimeBootID": {}, "Generation": {},
	"RequestedTarget": {}, "AcceptedTarget": {}, "Status": {},
	"Outcome": {}, "Observation": {},
}
resizeOperationNotModeled = map[string]string{}

resizeTargetProjected = map[string]struct{}{"Resource": {}, "Online": {}, "TotalMiB": {}}
resizeTargetNotModeled = map[string]string{}

resourceResizeStatusProjected = map[string]struct{}{
	"Resource": {}, "Requested": {}, "Actual": {}, "Enforced": {}, "State": {},
}
resourceResizeStatusNotModeled = map[string]string{}
```

- [ ] **Step 5: Register the four SDK structs in the drift test**

In `internal/sandbox/msb/translate_test.go`, add to the `TestSDKStructFieldsAreClassified` table:

```go
{"SandboxModificationResult", reflect.TypeFor[msbSdk.SandboxModificationResult](), sandboxModificationResultProjected, sandboxModificationResultNotModeled},
{"ResizeOperation", reflect.TypeFor[msbSdk.ResizeOperation](), resizeOperationProjected, resizeOperationNotModeled},
{"ResizeTarget", reflect.TypeFor[msbSdk.ResizeTarget](), resizeTargetProjected, resizeTargetNotModeled},
{"ResourceResizeStatus", reflect.TypeFor[msbSdk.ResourceResizeStatus](), resourceResizeStatusProjected, resourceResizeStatusNotModeled},
```

If the drift test reports an unclassified field, add it to the matching `notModeled` with a reason — do not drop it.

- [ ] **Step 6: Run the tests to verify they pass**

Run: `go test ./internal/sandbox/msb/ -run 'TestSandboxModificationResultFrom|TestResizeOperationsTo|TestSDKStructFieldsAreClassified'`
Expected: PASS.

- [ ] **Step 7: Commit**

```bash
git add internal/sandbox/msb/config_values.go internal/sandbox/msb/translate.go internal/sandbox/msb/translate_test.go
git commit -m "feat(msb): add launcher resize value types and projectors"
```

---

### Task 2: The resize methods on `SandboxResourceControl` (adapter, seams, errors, mock)

**Files:**
- Modify: `internal/sandbox/msb/sandbox.go` (interface methods; `realSandboxHandle` implementation; two seam vars)
- Modify: `internal/sandbox/msb/config_values.go` or `internal/sandbox/msb/errors.go` (launcher `ErrResizeTimeout`, `ResizeWaitReason`, `ResizeWaitError`)
- Modify: `internal/sandbox/msb/msbtest/testmock.go` (`MockSandboxHandle` fields and methods)
- Test: `internal/sandbox/msb/msb_test.go` (seam-swap delegation + error folding)

**Interfaces:**
- Consumes: `ModifyOptions`, `SandboxModificationResult`, `ResizeOperation`, `ResizeStatus` (Task 1); `modifyOptions`, `sandboxModificationResultFrom`, `resizeOperationsTo`, `resizeStatusesFrom` (add `resizeStatusesFrom` in Task 1's translation set — a `[]msbSdk.ResourceResizeStatus → []ResizeStatus` loop).
- Produces:
  - `SandboxResourceControl` gains:
    - `ModifyWithResizeTracking(ctx context.Context, opts ModifyOptions) (*SandboxModificationResult, error)`
    - `WaitForResizeOperations(ctx context.Context, ops []ResizeOperation, timeout time.Duration) ([]ResizeStatus, error)`
  - `var realSandboxHandleModifyWithResizeTracking = (*msbSdk.Sandbox).ModifyWithResizeTracking`
  - `var realSandboxHandleWaitForResizeOperations = (*msbSdk.Sandbox).WaitForResizeOperationsWithTimeout`
  - `var ErrResizeTimeout = errors.New("the live resize did not converge before the deadline")`
  - `type ResizeWaitReason string`; `type ResizeWaitError struct { Reason ResizeWaitReason }` with `Error() string`
  - `msbtest.MockSandboxHandle`: `ModifyWithResizeTrackingResult *msb.SandboxModificationResult`, `ModifyWithResizeTrackingErr error`, `ResizeStatuses []msb.ResizeStatus`, `ResizeWaitErr error`, `ResizeWaitTimeouts []time.Duration`, `ResizeWaitOps [][]msb.ResizeOperation`

**Contract for the two methods:**
- `ModifyWithResizeTracking` delegates through the seam and translates the result; a nil SDK result stays nil; the error passes through unchanged (a refused shrink is this error).
- `WaitForResizeOperations` converts the operations back with `resizeOperationsTo`, calls the seam, and translates the returned statuses. On `msbSdk.ErrResizeTimeout` (`*msbSdk.ResizeTimeoutError`) it returns the **partial statuses** (`timeoutErr.Status`) with `ErrResizeTimeout`. On `msbSdk.ErrResizeWait` (`*msbSdk.ResizeWaitError`) it returns the partial statuses with `&ResizeWaitError{Reason: ResizeWaitReason(waitErr.Reason)}`. Any other error returns nil statuses and the error unchanged.

- [ ] **Step 1: Write the failing tests**

Append to `internal/sandbox/msb/msb_test.go`:

```go
func TestRealSandboxHandleWaitForResizeOperationsFoldsTimeout(t *testing.T) {
	swapSeam(t, &realSandboxHandleWaitForResizeOperations, func(
		_ *msbSdk.Sandbox, _ context.Context, _ []msbSdk.ResizeOperation, _ time.Duration,
	) ([]msbSdk.ResourceResizeStatus, error) {
		return []msbSdk.ResourceResizeStatus{{
			Resource: msbSdk.ResourceMemory, State: msbSdk.ResourceConvergenceStateConverging,
		}}, &msbSdk.ResizeTimeoutError{Status: []msbSdk.ResourceResizeStatus{{
			Resource: msbSdk.ResourceCPUs, State: msbSdk.ResourceConvergenceStateApplied,
		}}}
	})

	statuses, err := realSandboxHandle{}.WaitForResizeOperations(
		context.Background(), nil, time.Second,
	)
	if !errors.Is(err, ErrResizeTimeout) {
		t.Fatalf("err = %v, want ErrResizeTimeout", err)
	}
	if len(statuses) != 1 || statuses[0].Resource != ResizeResourceCPUs ||
		statuses[0].State != ResizeConvergenceApplied {
		t.Fatalf("statuses = %+v, want the timeout's partial cpus=applied", statuses)
	}
}

func TestRealSandboxHandleWaitForResizeOperationsFoldsWaitError(t *testing.T) {
	swapSeam(t, &realSandboxHandleWaitForResizeOperations, func(
		_ *msbSdk.Sandbox, _ context.Context, _ []msbSdk.ResizeOperation, _ time.Duration,
	) ([]msbSdk.ResourceResizeStatus, error) {
		return nil, &msbSdk.ResizeWaitError{Reason: msbSdk.ResizeWaitSuperseded}
	})

	_, err := realSandboxHandle{}.WaitForResizeOperations(context.Background(), nil, time.Second)
	var waitErr *ResizeWaitError
	if !errors.As(err, &waitErr) || waitErr.Reason != ResizeWaitReason("superseded") {
		t.Fatalf("err = %v, want ResizeWaitError{superseded}", err)
	}
}
```

`swapSeam` is the existing generic helper at `msb_test.go:2174` (`swapSeam(t, &seam, replacement)`) that installs the replacement and restores it on cleanup — call it directly, no `defer`. Check the `msbSdk.ResizeWaitError` field names before running; `Status` and `Reason` are exported and the embedded `*Error` is unexported, so a literal with only those fields compiles.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/sandbox/msb/ -run 'TestRealSandboxHandleWaitForResizeOperations'`
Expected: FAIL — `undefined: realSandboxHandleWaitForResizeOperations`, `undefined: ErrResizeTimeout`.

- [ ] **Step 3: Add the launcher resize errors**

In `internal/sandbox/msb/errors.go` (or beside the types in `config_values.go`):

```go
// ErrResizeTimeout reports a live resize wait that reached its deadline with
// some resource not converged. The caller receives the last observed statuses
// separately.
var ErrResizeTimeout = errors.New("the live resize did not converge before the deadline")

// ResizeWaitReason says why a resize wait ended without a convergence answer.
type ResizeWaitReason string

// ResizeWaitError reports a wait that failed (superseded, interrupted,
// observation unavailable, history unavailable, invalid response).
type ResizeWaitError struct{ Reason ResizeWaitReason }

func (e *ResizeWaitError) Error() string {
	return "the live resize wait failed: " + string(e.Reason)
}
```

- [ ] **Step 4: Add the interface methods and adapter implementation**

In `internal/sandbox/msb/sandbox.go`, add the two methods to `SandboxResourceControl` (with the doc comments from the design), then implement on `realSandboxHandle`:

```go
func (w realSandboxHandle) ModifyWithResizeTracking(
	ctx context.Context, opts ModifyOptions,
) (*SandboxModificationResult, error) {
	result, err := realSandboxHandleModifyWithResizeTracking(w.handle, ctx, modifyOptions(opts))
	if err != nil {
		return nil, err
	}
	return sandboxModificationResultFrom(result), nil
}

func (w realSandboxHandle) WaitForResizeOperations(
	ctx context.Context, ops []ResizeOperation, timeout time.Duration,
) ([]ResizeStatus, error) {
	statuses, err := realSandboxHandleWaitForResizeOperations(w.handle, ctx, resizeOperationsTo(ops), timeout)
	// The seam returns the concrete SDK error unwrapped, so a type switch is exact.
	switch typed := err.(type) {
	case nil:
		return resizeStatusesFrom(statuses), nil
	case *msbSdk.ResizeTimeoutError:
		return resizeStatusesFrom(typed.Status), fmt.Errorf("%w: %w", ErrResizeTimeout, typed)
	case *msbSdk.ResizeWaitError:
		return resizeStatusesFrom(typed.Status), &ResizeWaitError{Reason: ResizeWaitReason(typed.Reason)}
	default:
		return nil, err
	}
}
```

Add the two seam vars beside `realSandboxHandleModify` (around `sandbox.go:375`):

```go
realSandboxHandleModifyWithResizeTracking = (*msbSdk.Sandbox).ModifyWithResizeTracking
realSandboxHandleWaitForResizeOperations   = (*msbSdk.Sandbox).WaitForResizeOperationsWithTimeout
```

- [ ] **Step 5: Implement the two methods on `MockSandboxHandle`**

In `internal/sandbox/msb/msbtest/testmock.go`, add the fields from Interfaces and:

```go
func (m *MockSandboxHandle) ModifyWithResizeTracking(
	_ context.Context, _ msb.ModifyOptions,
) (*msb.SandboxModificationResult, error) {
	return m.ModifyWithResizeTrackingResult, m.ModifyWithResizeTrackingErr
}

func (m *MockSandboxHandle) WaitForResizeOperations(
	_ context.Context, ops []msb.ResizeOperation, timeout time.Duration,
) ([]msb.ResizeStatus, error) {
	m.ResizeWaitOps = append(m.ResizeWaitOps, ops)
	m.ResizeWaitTimeouts = append(m.ResizeWaitTimeouts, timeout)
	return m.ResizeStatuses, m.ResizeWaitErr
}
```

- [ ] **Step 6: Run the tests and the boundary guards**

Run: `go test ./internal/sandbox/msb/... -run 'TestRealSandboxHandleWaitForResizeOperations|TestCompositeMethodSetsEqualTheirRoleUnions'`
Expected: PASS.

- [ ] **Step 7: Commit**

```bash
git add internal/sandbox/msb/sandbox.go internal/sandbox/msb/errors.go internal/sandbox/msb/msbtest/testmock.go internal/sandbox/msb/msb_test.go
git commit -m "feat(msb): add tracked-modify and bounded resize wait"
```

---

### Task 3: `reconcileResourceConfig` reports guest convergence

**Files:**
- Modify: `internal/sandbox/vm/vm_resources.go` (rewrite `reconcileResourceConfig`; drop `waitForMemoryLimit`/`pollMemoryRaise`, the `errMemoryLimit*` sentinels, `memoryConvergeInterval`; rename `memoryConvergeTimeout` → `resizeConvergeTimeout`; simplify `buildModifyOptions` to one return)
- Test: `internal/sandbox/vm/vm_resources_test.go` (retire the poll tests; add the new ones)

**Interfaces:**
- Consumes: `msb.SandboxHandle` now carrying `ModifyWithResizeTracking` and `WaitForResizeOperations`; `msb.SandboxModificationResult`, `msb.ResizeStatus`, `msb.ResizeResource`, `msb.ResizeConvergence`, `msb.ErrResizeTimeout`, `msb.ResizeWaitError` (Tasks 1–2).
- Produces: `var resizeConvergeTimeout = 10 * time.Second` (test seam), consumed by `reconcileResourceConfig` and set in tests.

- [ ] **Step 1: Write the failing tests**

In `internal/sandbox/vm/vm_resources_test.go`:

Delete `TestWaitForMemoryLimitRaiseConvergesOnSequentialRead`, `TestReconcileResourceConfigMemoryConvergeFailure`, `TestReconcileResourceConfigMemoryDecreaseNotApplied`, `TestReconcileResourceConfigMemoryDecreaseAfterSavedDecrease`, `TestReconcileResourceConfigMemoryRepeatIsConfirmed`, `TestReconcileResourceConfigMemoryUnknownLimitUnconfirmed`, `TestReconcileResourceConfigMemoryReadErrorNeutral`, `TestMemoryConvergeSeamDefaults`, and the `setMemoryConvergeSeams` helper (its `memoryConvergeInterval` field is gone). Replace with:

```go
func setResizeConvergeSeam(t *testing.T, timeout time.Duration) {
	t.Helper()
	orig := resizeConvergeTimeout
	resizeConvergeTimeout = timeout
	t.Cleanup(func() { resizeConvergeTimeout = orig })
}

func TestReconcileResourceConfigAppliedReturnsNil(t *testing.T) {
	handle := reconcileHandle(8, 8192)
	handle.ModifyWithResizeTrackingResult = &msb.SandboxModificationResult{
		Plan:       &msb.SandboxModificationPlan{},
		Operations: []msb.ResizeOperation{{Status: msb.ResizeStatus{Resource: msb.ResizeResourceMemory}}},
	}
	handle.ResizeStatuses = []msb.ResizeStatus{{
		Resource: msb.ResizeResourceMemory, State: msb.ResizeConvergenceApplied,
	}}
	ui := termiotest.NewTestMock(t)
	if err := reconcileResourceConfig(context.Background(), handle, options.RunOptions{Memory: "4G"}, &ui); err != nil {
		t.Fatalf("reconcileResourceConfig() error = %v, want nil", err)
	}
}

func TestReconcileResourceConfigRefusedSurfaces(t *testing.T) {
	handle := reconcileHandle(8, 8192)
	handle.ModifyWithResizeTrackingResult = &msb.SandboxModificationResult{
		Plan:       &msb.SandboxModificationPlan{},
		Operations: []msb.ResizeOperation{{Status: msb.ResizeStatus{Resource: msb.ResizeResourceMemory}}},
	}
	handle.ResizeStatuses = []msb.ResizeStatus{{
		Resource: msb.ResizeResourceMemory, State: msb.ResizeConvergenceGuestRefused,
	}}
	ui := termiotest.NewTestMock(t)
	err := reconcileResourceConfig(context.Background(), handle, options.RunOptions{Memory: "4G"}, &ui)
	if err == nil || !strings.Contains(err.Error(), "memory") || !strings.Contains(err.Error(), "guest-refused") {
		t.Fatalf("error = %v, want a memory guest-refused error", err)
	}
}

func TestReconcileResourceConfigTimeoutReportsOnlyUnfinished(t *testing.T) {
	setResizeConvergeSeam(t, 5*time.Millisecond)
	handle := reconcileHandle(8, 8192)
	handle.ModifyWithResizeTrackingResult = &msb.SandboxModificationResult{
		Plan: &msb.SandboxModificationPlan{},
		Operations: []msb.ResizeOperation{
			{Status: msb.ResizeStatus{Resource: msb.ResizeResourceCpus}},
			{Status: msb.ResizeStatus{Resource: msb.ResizeResourceMemory}},
		},
	}
	handle.ResizeStatuses = []msb.ResizeStatus{
		{Resource: msb.ResizeResourceCpus, State: msb.ResizeConvergenceApplied},
		{Resource: msb.ResizeResourceMemory, State: msb.ResizeConvergenceConverging},
	}
	handle.ResizeWaitErr = msb.ErrResizeTimeout
	ui := termiotest.NewTestMock(t)
	err := reconcileResourceConfig(context.Background(), handle, options.RunOptions{CPUs: 4, Memory: "4G"}, &ui)
	if err == nil || !strings.Contains(err.Error(), "memory") {
		t.Fatalf("error = %v, want a memory not-converged error", err)
	}
	if strings.Contains(err.Error(), "cpus") {
		t.Errorf("error = %v, must not report applied cpus", err)
	}
}

func TestReconcileResourceConfigModifyErrorSurfaces(t *testing.T) {
	handle := reconcileHandle(8, 8192)
	handle.ModifyWithResizeTrackingErr = errors.New("memory_pressure: memory shrink to 1024 MiB refused before unplugging")
	ui := termiotest.NewTestMock(t)
	err := reconcileResourceConfig(context.Background(), handle, options.RunOptions{Memory: "1G"}, &ui)
	if err == nil || !strings.Contains(err.Error(), "memory_pressure") {
		t.Fatalf("error = %v, want the refused-shrink Modify error", err)
	}
	if len(handle.ResizeWaitOps) != 0 {
		t.Errorf("waited on %d operations after a Modify error, want none", len(handle.ResizeWaitOps))
	}
}

func TestReconcileResourceConfigNoOperationsDoesNotWait(t *testing.T) {
	handle := reconcileHandle(8, 8192)
	handle.ModifyWithResizeTrackingResult = &msb.SandboxModificationResult{Plan: &msb.SandboxModificationPlan{}}
	ui := termiotest.NewTestMock(t)
	if err := reconcileResourceConfig(context.Background(), handle, options.RunOptions{Memory: "4G"}, &ui); err != nil {
		t.Fatalf("reconcileResourceConfig() error = %v, want nil", err)
	}
	if len(handle.ResizeWaitTimeouts) != 0 {
		t.Errorf("waited despite no operations")
	}
}

func TestReconcileResourceConfigPlanConflictFailsBeforeWait(t *testing.T) {
	handle := reconcileHandle(8, 8192)
	handle.ModifyWithResizeTrackingResult = &msb.SandboxModificationResult{
		Plan:       &msb.SandboxModificationPlan{Conflicts: []msb.ModificationConflict{{Field: "memory", Message: "no"}}},
		Operations: []msb.ResizeOperation{{Status: msb.ResizeStatus{Resource: msb.ResizeResourceMemory}}},
	}
	ui := termiotest.NewTestMock(t)
	err := reconcileResourceConfig(context.Background(), handle, options.RunOptions{Memory: "4G"}, &ui)
	if err == nil || !strings.Contains(err.Error(), "memory: no") {
		t.Fatalf("error = %v, want the plan conflict", err)
	}
	if len(handle.ResizeWaitTimeouts) != 0 {
		t.Errorf("waited despite a plan conflict")
	}
}
```

Update `reconcileHandle` to leave `Plan` unset (it currently sets `Plan: &msb.SandboxModificationPlan{}` for the old `Modify`; the new tests set the whole result). Also adapt the `TestReconcileResourceConfig` table and `vm_lifecycle_test.go`: the mock records `ModifyWithResizeTracking` options into `ModifiedOptions`, the table's cases set `ModifyWithResizeTrackingErr`/`ModifyWithResizeTrackingResult` (the obsolete "a live limit above the request is not applied" case is removed), and `withFailingReconcile` sets `ModifyWithResizeTrackingErr`.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/sandbox/vm/ -run 'TestReconcileResourceConfig'`
Expected: FAIL to compile — `handle.ModifyWithResizeTrackingResult undefined`, `resizeConvergeTimeout undefined`.

- [ ] **Step 3: Rewrite `reconcileResourceConfig`**

Replace the body of `reconcileResourceConfig` (`vm_resources.go`) with:

```go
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
	if mo.CPUs == 0 && mo.MemoryMiB == 0 && mo.RootDiskSizeMiB == 0 {
		return nil
	}
	mo.Policy = msb.ModificationPolicyNoRestart
	result, err := handle.ModifyWithResizeTracking(ctx, mo)
	if err != nil {
		return fmt.Errorf("modify VM resources: %w", err)
	}
	if result != nil && result.Plan != nil && len(result.Plan.Conflicts) > 0 {
		return fmt.Errorf("resource change not applied: %s", summarizeConflicts(result.Plan.Conflicts))
	}
	if result == nil || len(result.Operations) == 0 {
		return nil
	}
	statuses, waitErr := handle.WaitForResizeOperations(ctx, result.Operations, resizeConvergeTimeout)
	if waitErr != nil {
		var waitFailure *msb.ResizeWaitError
		switch {
		case errors.As(waitErr, &waitFailure):
			return fmt.Errorf("could not confirm the live resource change: %s", waitFailure.Reason)
		case !errors.Is(waitErr, msb.ErrResizeTimeout):
			return fmt.Errorf("wait for the live resource change: %w", waitErr)
		}
	}
	if unconfirmed := unconfirmedResizes(result.Operations, statuses); len(unconfirmed) > 0 {
		return fmt.Errorf("live resource change did not converge: %s", strings.Join(unconfirmed, "; "))
	}
	return nil
}
```

Then delete `waitForMemoryLimit`, `pollMemoryRaise`, `errMemoryLimitNotApplied`, `errMemoryLimitUnknown`, and `memoryConvergeInterval`; rename `memoryConvergeTimeout` to `resizeConvergeTimeout` (update the doc comment); add:

```go
// unconfirmedResizes names each accepted operation whose observed state is not
// applied. It iterates the operations, not the statuses, so a resource the wait
// never read (a timeout before its first read) is reported rather than silently
// dropped.
func unconfirmedResizes(operations []msb.ResizeOperation, statuses []msb.ResizeStatus) []string {
	observed := make(map[msb.ResizeResource]msb.ResizeConvergence, len(statuses))
	for _, status := range statuses {
		observed[status.Resource] = status.State
	}
	var out []string
	for _, operation := range operations {
		resource := operation.Status.Resource
		state, read := observed[resource]
		if read && state == msb.ResizeConvergenceApplied {
			continue
		}
		if !read {
			state = "not reported"
		}
		out = append(out, fmt.Sprintf("%s is %s", resource, state))
	}
	return out
}
```

Change `buildModifyOptions` to `func buildModifyOptions(cfg *msb.SandboxConfig, opts options.RunOptions, ui termio.Logger) msb.ModifyOptions` (drop the `wantMiB` return; remove the `wantMiB` assignments). If the compiler flags an unused `want`, fold it into the assignment directly.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/sandbox/vm/ -run 'TestReconcileResourceConfig'`
Expected: PASS.

- [ ] **Step 5: Run the vm package and lint**

Run: `go test ./internal/sandbox/vm/ && make lint`
Expected: PASS, no lint findings (`errMemoryLimit*` references are gone).

- [ ] **Step 6: Commit**

```bash
git add internal/sandbox/vm/vm_resources.go internal/sandbox/vm/vm_resources_test.go
git commit -m "feat(vm): report live resize convergence from the tracked wait"
```

---

### Task 4: Correct the seam spec, guide, resource spec, and changelog

**Files:**
- Modify: `.operator-shared/specs/architecture/msb-seam.md`
- Modify: `.operator-shared/guides/msb-sdk-integration.md` (§1.3)
- Modify: `.operator-shared/specs/resources/resource-limit-proposal.md` (§5 and the Seams/Timing lines)
- Create: `changelog.d/<PR-number>.changed.md`
- Test: `make check` (the doc-link and brain gates)

**Interfaces:**
- Produces: no code. Docs only.

- [ ] **Step 1: Update `msb-seam.md`**

In "Launcher-owned types", add the resize types and the two methods under the values-out bullet, noting they are launcher-owned because the launcher branches on `ResizeStatus.Resource`/`.State` and no SDK enum crosses the seam. In the drift-register discussion, change the `SandboxModificationPlan` `Applied` notModeled reason from "the launcher treats a returned plan as applied" to state that the plan is not completion and the tracked wait decides the resources.

- [ ] **Step 2: Update `guides/msb-sdk-integration.md` §1.3**

Retitle/mark live resize settled: describe the adopted `ModifyWithResizeTracking` + bounded `WaitForResizeOperationsWithTimeout`, plus the `ResizeOperations` read (adopted for the matching-config memory confirmation — see the amendment above; supersedes the original "recorded non-adoption" for that read), the launcher-owned value types, and the remaining recorded non-adoptions (`WaitUntilResized` convenience, the plan's own `ResizeStatus`), each with a one-line reason. Keep the "a returned plan is not guest completion" note.

- [ ] **Step 3: Update `specs/resources/resource-limit-proposal.md`**

In §5 (Apply) and the Seams-changed summary, replace the hand-poll description with the tracked bounded wait and its per-resource states. Delete the "the runtime never unplugs memory" claim, which is stale against v0.8 (a shrink is pressure-admission-checked; a refused shrink fails `Modify` with `memory_pressure`). Keep the "a live memory resize is asynchronous" finding.

- [ ] **Step 4: Add the changelog fragment**

Create `changelog.d/<PR-number>.changed.md` (literal `<PR-number>`) describing that a live CPU/memory change is now confirmed against the guest and a refused or non-converged change is reported instead of assumed applied.

- [ ] **Step 5: Run the gate**

Run: `make check`
Expected: PASS (including `ci/check-docs.sh` and `make brain-check`). If `make check` reports unformatted files, run `make fmt`.

- [ ] **Step 6: Commit**

```bash
git add .operator-shared/specs/architecture/msb-seam.md .operator-shared/guides/msb-sdk-integration.md .operator-shared/specs/resources/resource-limit-proposal.md changelog.d/
git commit -m "docs(msb): record the live resize operation model as settled"
```

---

## Self-review notes

- Task 3's consumer relies on the mock's `ResizeStatuses` being returned regardless of `ResizeWaitErr`, so the timeout test can assert per-resource handling; Task 2's mock contract guarantees that.
- The `resizeOperationsTo` round-trip exists because the wait re-reads every operation field (the SDK validates identities); a launcher subset would fail deserialization. Task 1 pins it with `TestResizeOperationsToRoundTrips`.
- Root disk needs no task: `buildModifyOptions` keeps staging the grow and `handle.Config()` read-back remains the evidence; nothing in this plan touches it.
