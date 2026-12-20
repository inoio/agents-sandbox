# Live-modify cleanup Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Execute the post-#1280 cleanup without changing live-modify behavior: delete the landed plans, deduplicate the flow-test fixtures, and fold the mechanical helpers in `vm/live_modify.go`.

**Architecture:** This is a behavior-preserving cleanup. The two flow-test files get local fixture builders that keep each test driving the package entry point; `vm/live_modify.go` gets two shared helpers that preserve existing warning and error strings. No pending-record, token, lock-order, or planning changes are in scope.

**Tech Stack:** Go 1.27, `testing`, `msbtest`/`termiotest` mocks, repo Makefile gates.

**Spec:** [2026-12-20-live-modify-cleanup.md](2026-12-20-live-modify-cleanup.md)

## Global Constraints

- Start only after PR #1280 is merged; this plan is written against the #1280 behavior (PR head `0beb99384` at time of writing) and any behavior fixes that landed with it.
- Behavior, warning text, error text, lock ordering, pending-record semantics, token ownership, fallback/defer decisions, and boot/restart paths stay byte-for-byte equivalent.
- Use `make fmt`/`make lint`; do not use `go fmt` or `go vet`.
- Tests keep driving `EnsureProjectVM` and `PrepareSandbox`; fixture extraction must not replace flow tests with internal helper-only tests.
- No arbitrary line-count target; every existing scenario stays covered.
- Unresolved correctness findings from #1280's review stay on #1280, not this cleanup.

## Review Focus

- **Warning and error text** — `liveFailure` and `deferLiveModify` emit distinct warning text, and `modifyEnv`/`modifyAndVerifyMounts` keep their `modify env` / `modify mounts` prefixes after helper extraction. Task 2/3 pin these with existing assertions.
- **Resolve error propagation** — keeping the current VM after a deferred or failed live action must still return an error when `resolveExistingVM` fails. Tasks 2/3 run the existing resolve-failure tests.
- **Scenario preservation** — deduplicating fixtures must not silently drop one of the env/mount, fallback/defer, client-guard, or pending-record scenarios. Tasks 4/5 compare the focused test inventory before and after.
- **Pending/token/state behavior** — cleanup must not alter state writes, ownership checks, completion callbacks, or lock ordering. Task 6 checks the final diff excludes those files/logic.
- **Plan deletion timing** — the three landed plan files are deleted only after #1280 is merged, with no dangling spec/catalog references. Task 1 checks PR state and runs `make check-docs`.

---

### Task 1: Delete the landed plans after #1280 merges

**Files:**
- Delete: `.operator-shared/plans/2026-12-19-live-env-and-mount-modify.md`
- Delete: `.operator-shared/plans/2026-12-19-live-env-and-mount-modify-plan.md`
- Delete: `.operator-shared/plans/2026-12-20-live-modify-pending-record.md`
- Modify: `.operator-shared/catalog.md`

**Interfaces:**
- Consumes: none.
- Produces: none.

- [ ] **Step 1: Confirm #1280 is merged**

Run: `gh pr view 1280 --json state --jq .state`
Expected: `MERGED`. If not, stop and do not delete the plans.

- [ ] **Step 2: Delete the three plans and their catalog entries**

Run:
```bash
git rm .operator-shared/plans/2026-12-19-live-env-and-mount-modify.md \
  .operator-shared/plans/2026-12-19-live-env-and-mount-modify-plan.md \
  .operator-shared/plans/2026-12-20-live-modify-pending-record.md
```
Remove their three `- \`plans/...\`` entries and Description/Read If blocks from `.operator-shared/catalog.md`. Keep the cleanup spec and this plan catalogued.

- [ ] **Step 3: Check for dangling references**

Run: `rg -n '2026-12-19-live-env-and-mount-modify|2026-12-20-live-modify-pending-record' .operator-shared docs || true`
Expected: no matches.

- [ ] **Step 4: Run the docs gate**

Run: `make check-docs`
Expected: `PASS brain-check` and `PASS docs-linkcheck`.

- [ ] **Step 5: Commit**

```bash
git add .operator-shared/plans .operator-shared/catalog.md
git commit -m "docs(brain): remove landed live-modify plans"
```

### Task 2: Extract the keep-existing-VM tail in `vm/live_modify.go`

**Files:**
- Modify: `internal/sandbox/vm/live_modify.go`
- Test: existing `internal/sandbox/vm/live_modify_flow_test.go`

**Interfaces:**
- Consumes: existing `ProjectVMCreation`, `liveModifyResult`, `resolveExistingVM`.
- Produces:
  ```go
  func keepExistingVMAfterLiveModify(
      ctx context.Context,
      creation ProjectVMCreation,
      name string,
      warning string,
  ) (liveModifyResult, error)
  ```

- [ ] **Step 1: Establish the baseline**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/vm -run 'TestEnsureProjectVMLive|TestDeferLiveModify'`
Expected: PASS. No new failing test; this is a behavior-preserving refactor covered by the existing tests.

- [ ] **Step 2: Add the shared helper**

In `internal/sandbox/vm/live_modify.go`, add `keepExistingVMAfterLiveModify` that:
1. calls `creation.UI.Warnf("%s", warning)`;
2. calls `creation.OnLiveModifyDeferred` when non-nil;
3. calls `resolveExistingVM(ctx, creation.Existing, creation.Options, name, creation.UI, nil)` and returns the error unchanged if non-nil;
4. returns `liveModifyResult{outcome: liveModifyDeferred, sb: sb, boot: boot}, nil`.

- [ ] **Step 3: Route both callers through it**

`deferLiveModify` builds its exact existing warning (`"live %s update deferred: %v; keeping the current VM and deferring the change"`) and delegates. `liveFailure`'s `!creation.FallbackRecreate` branch builds its exact existing warning (`"live %s update failed: %v; keeping the current VM and deferring the change"`) and delegates. Do not alter the `FallbackRecreate` branch.

- [ ] **Step 4: Run the focused tests**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/vm -run 'TestEnsureProjectVMLive|TestDeferLiveModify'`
Expected: PASS; warning and resolve-error tests still pass.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/vm/live_modify.go
git commit -m "refactor(vm): share live-modify keep-existing tail"
```

### Task 3: Extract the Modify conflict check in `vm/live_modify.go`

**Files:**
- Modify: `internal/sandbox/vm/live_modify.go`
- Test: existing `internal/sandbox/vm/live_modify_flow_test.go`

**Interfaces:**
- Consumes: existing `msb.SandboxHandle.Modify`, `msb.ModifyOptions`, `msb.SandboxModificationPlan`.
- Produces:
  ```go
  func modifyAndCheckConflicts(
      ctx context.Context,
      fresh msb.SandboxHandle,
      opts msb.ModifyOptions,
      operation string,
  ) error
  ```
  `operation` is `"env"` or `"mounts"`; errors are exactly `modify <operation>: <err>` or `modify <operation> conflicts: <conflicts>`.

- [ ] **Step 1: Establish the baseline**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/vm -run 'TestEnsureProjectVMLiveEnvModifyError|TestEnsureProjectVMLiveEnvPlanConflict|TestEnsureProjectVMLiveMountsModifyFailure'`
Expected: PASS.

- [ ] **Step 2: Add the shared helper and use it**

Implement `modifyAndCheckConflicts` with the current `Modify` call and conflict check. Replace the bodies of `modifyEnv` and `modifyAndVerifyMounts`'s Modify/conflict preamble with calls using `"env"` and `"mounts"` respectively. Leave `modifyAndVerifyMounts`'s fresh-handle re-read and strict mount verification unchanged.

- [ ] **Step 3: Run the focused tests**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/vm -run 'TestEnsureProjectVMLive'`
Expected: PASS; all modify/conflict/fallback warnings unchanged.

- [ ] **Step 4: Commit**

```bash
git add internal/sandbox/vm/live_modify.go
git commit -m "refactor(vm): share live-modify conflict check"
```

### Task 4: Deduplicate `vm/live_modify_flow_test.go` fixtures

**Files:**
- Modify: `internal/sandbox/vm/live_modify_flow_test.go`

**Interfaces:**
- Consumes: existing `liveEnvCreation`, `installLiveModifyRecorder`, `assertSingleLiveModify`, `getSandboxSequence`, `nonReentrantLock`.
- Produces a package-local fixture:
  ```go
  type liveFlowFixture struct {
      ui          *termiotest.Mock
      lock        *nonReentrantLock
      wantSandbox *msbtest.MockSandbox
      existing    *msbtest.MockSandboxHandle
      pre         *msbtest.MockSandboxHandle
      post        *msbtest.MockSandboxHandle
      client      *msbtest.MockMsbClient
      creation    ProjectVMCreation
      recorder    *liveModifyRecorder
  }

  func newLiveFlowFixture(
      t *testing.T,
      kind LiveModifyKind,
      status msb.SandboxStatus,
      fallbackRecreate bool,
  ) *liveFlowFixture
  ```
  The constructor sets matching name/ID/status on the three handles, env or mount defaults for `kind`, the client lookup sequence `pre, post`, the non-reentrant project lock, the recorder, and a `creation` wired the same way as the current inline setup. Tests may mutate fields or replace `client.GetSandboxFn` for special cases.

- [ ] **Step 1: Record the scenario inventory**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/vm -list 'TestEnsureProjectVMLive|TestApplyLiveModifyNone|TestDeferLiveModify' > /tmp/opencode/vm-live-tests.before`
Expected: the current list of live-modify tests.

- [ ] **Step 2: Add the fixture and convert the env flow tests**

Replace the repeated ui/lock/handle/client/creation/recorder setup in `TestEnsureProjectVMLiveEnv*` with `newLiveFlowFixture(t, LiveModifyEnv, status, fallback)` plus scenario-specific mutations (ModifyErr, Plan conflicts, Env/Config overrides, lookup errors, completion errors). Keep every existing top-level test and assertion.

- [ ] **Step 3: Convert the mount flow tests and keep special cases explicit**

Do the same for `TestEnsureProjectVMLiveMounts*`, including `TestApplyLiveModifyNoneKindDefers` and `TestDeferLiveModifyResolveFailureReturnsError`. Leave helper `TestBuild*`/`TestBind*` tests in `live_modify_test.go` untouched. Where an existing table already groups subtests, build each case from the fixture.

- [ ] **Step 4: Verify the scenario inventory and tests**

Run:
```bash
go test -tags microsandbox_ffi_path ./internal/sandbox/vm -list 'TestEnsureProjectVMLive|TestApplyLiveModifyNone|TestDeferLiveModify' > /tmp/opencode/vm-live-tests.after
diff -u /tmp/opencode/vm-live-tests.before /tmp/opencode/vm-live-tests.after
go test -tags microsandbox_ffi_path ./internal/sandbox/vm
```
Expected: the inventory diff is empty and the package tests pass.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/vm/live_modify_flow_test.go
git commit -m "test(vm): deduplicate live-modify flow fixtures"
```

### Task 5: Deduplicate `prepare/prepare_sandbox_flow_test.go` fixtures

**Files:**
- Modify: `internal/sandbox/prepare/prepare_sandbox_flow_test.go`

**Interfaces:**
- Consumes: existing `liveFlowFingerprints`, `liveFlowMounts`, `getSandboxSequence`, `seedHomeState`, `sandboxRunOptions`, `stubPrepareSandboxImage`, `stubPrepareSandboxImageWithEnv`.
- Produces package-local helpers:
  ```go
  type prepareLiveFixture struct {
      key          state.Key
      opts         options.RunOptions
      fingerprints state.Fingerprints
      seeded       state.HomeState
  }

  func newPrepareLiveFixture(
      t *testing.T,
      opts options.RunOptions,
      envFile string,
      imageEnv []string,
      startupHook bool,
      mutate func(*state.HomeState),
  ) *prepareLiveFixture

  func (f *prepareLiveFixture) client(handles ...msb.SandboxHandle) *msbtest.MockMsbClient
  func (f *prepareLiveFixture) prepare(t *testing.T, mock *msbtest.MockMsbClient) (*Session, *termiotest.Mock)
  ```
  `newPrepareLiveFixture` sets mock config paths, `t.Chdir(testutil.InitRepo(t))`, optional env file/hook/image stub, resolves `opts` through `sandboxRunOptions`, computes fingerprints, seeds the default live-flow `HomeState` (mount state included), then runs `mutate` before writing. `client` builds the standard mock with `ImageGetFn`, `GetSandboxFn: getSandboxSequence(handles...)`, and the `home-vol` volume. `prepare` installs the mock, calls `PrepareSandbox`, requires success/non-nil session, and registers cleanup.

- [ ] **Step 1: Record the scenario inventory**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/prepare -list 'TestPrepareSandboxLive|TestPrepareSandboxMixed|TestPrepareSandboxFailedLive|TestPrepareSandboxAttachedLive|TestPrepareSandboxStaleLive|TestPrepareSandboxPending|TestPrepareSandboxConnected|TestPrepareSandboxMount|TestPrepareSandboxEnvReverted|TestPrepareSandboxFailedProvisioning|TestPrepareSandboxFailedDaemon' > /tmp/opencode/prepare-live-tests.before`
Expected: the current list of live-modify flow tests.

- [ ] **Step 2: Add the fixtures and convert the single-launch flows**

Convert `TestPrepareSandboxLiveEnvModifyUpdatesRunningVM`, `TestPrepareSandboxLiveMountModifyRestartsRunningVM`, `TestPrepareSandboxMixedEnvAndMountChangesRecreateVM`, `TestPrepareSandboxFailedLiveEnvModifyFallsBackToRecreate`, `TestPrepareSandboxAttachedLiveEnvFailureDefersWithoutRestart`, and `TestPrepareSandboxStaleLiveFingerprintRepairedWithoutModify` to use `newPrepareLiveFixture`, `client`, and `prepare`. Keep scenario-specific handle construction, health seams, state-write overrides, and all existing assertions.

- [ ] **Step 3: Convert the pending-record and recovery flows**

Convert `TestPrepareSandboxPendingEnvRecordResumesLiveRestart`, `TestPrepareSandboxMountReconnectFailureLeavesPendingRecord`, `TestPrepareSandboxConnectedLaunchHonorsPendingMountRecord`, `TestPrepareSandboxMountRevertedConfigReconcilesDespiteMatchingFingerprint`, `TestPrepareSandboxEnvRevertedConfigReconcilesAndRestartsDaemon`, `TestPrepareSandboxFailedProvisioningLeavesPendingRecordAndOldFingerprint`, `TestPrepareSandboxFailedDaemonRestartLeavesPendingRecordAndOldFingerprint`, and `TestPrepareSandboxPendingRecordWriteFailureDefersWithoutMutation`. For two-launch tests, reuse the fixture setup/client/prepare pieces per launch and keep each launch's distinct handles/options explicit; do not force two-launch scenarios through one convenience call.

- [ ] **Step 4: Verify the scenario inventory and tests**

Run:
```bash
go test -tags microsandbox_ffi_path ./internal/sandbox/prepare -list 'TestPrepareSandboxLive|TestPrepareSandboxMixed|TestPrepareSandboxFailedLive|TestPrepareSandboxAttachedLive|TestPrepareSandboxStaleLive|TestPrepareSandboxPending|TestPrepareSandboxConnected|TestPrepareSandboxMount|TestPrepareSandboxEnvReverted|TestPrepareSandboxFailedProvisioning|TestPrepareSandboxFailedDaemon' > /tmp/opencode/prepare-live-tests.after
diff -u /tmp/opencode/prepare-live-tests.before /tmp/opencode/prepare-live-tests.after
go test -tags microsandbox_ffi_path ./internal/sandbox/prepare
```
Expected: the inventory diff is empty and the package tests pass.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/prepare/prepare_sandbox_flow_test.go
git commit -m "test(prepare): deduplicate live-modify flow fixtures"
```

### Task 6: Final validation

**Files:**
- Verify only; no intended edits.

**Interfaces:**
- Consumes: Tasks 1–5.
- Produces: none.

- [ ] **Step 1: Format and lint**

Run: `make fmt && make lint`
Expected: no formatting or lint changes/failures.

- [ ] **Step 2: Run the affected tests**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/vm ./internal/sandbox/prepare`
Expected: PASS.

- [ ] **Step 3: Run the full gate**

Run: `make check`
Expected: all targets PASS.

- [ ] **Step 4: Confirm scope stayed cleanup-only**

Run: `git diff --stat origin/main...HEAD` and inspect the diff.
Expected: only the three deleted plan files, catalog edits, `vm/live_modify.go`, and the two flow-test files changed; no changes to pending-record, token, lock, or setup behavior.
