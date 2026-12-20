---
description: 'Follow-up cleanup after #1280: delete the landed live-modify plans, deduplicate the live-modify flow-test fixtures, and fold the mechanical helpers in vm/live_modify.go.'
read_if: 'Cleaning up the live env/mount modification change after #1280 merges; reducing live_modify_flow_test.go or prepare_sandbox_flow_test.go boilerplate; simplifying liveFailure, deferLiveModify, modifyEnv, or modifyAndVerifyMounts.'
---

# Live-modify cleanup after #1280

Follow-up to PR #1280 (`feat(vm): modify live env and extra mounts without
recreating the VM`). Behavior stays unchanged. The work removes the landed
planning documents after merge and trims duplicated fixture and helper code
without weakening coverage or the durable pending-record protocol.

## Scope

1. **Delete the landed plans after #1280 merges.** Remove the three planning
   documents and their catalog entries. The durable contracts already live in
   `specs/vm/reconfig-decision.md`, `specs/vm/lifecycle.md`,
   `specs/vm/live-mount-readback.md`, `specs/state/state-model.md`, and the
   msb seam/guide documents; git keeps the implementation history.
2. **Deduplicate the live-modify flow-test fixtures.** Replace repeated mock
   handle, state-seeding, and setup blocks in the two large flow-test files
   with focused builders and table-driven variants while preserving every
   scenario and assertion.
3. **Fold mechanical duplication in `vm/live_modify.go`.** Share the
   keep-existing-VM tail and the Modify-plus-conflict check without merging
   the env and mount flows themselves.

## Non-goals

- Do not change live-modify behavior, warning text, lock ordering, pending-record
  semantics, token ownership, fallback/defer decisions, or boot/restart paths.
- Do not absorb unresolved correctness findings from #1280's review (for
  example pending-ownership rechecks during setup or fresh-VM fingerprint
  persistence failures); those land on #1280 before this follow-up.
- Do not replace the parallel `ModifyEnv`/`ModifyMounts`/`Recreate` action
  booleans across `reconfig`, `prepare`, and `vm` with an enum in this cleanup.
- Do not remove or rewrite scenario coverage in order to hit a line-count target.
- Do not change `msb` translation, state schema, client lease locking, or prune
  lock ordering.

## Constraints

- Use the repository's unit/flow test boundaries: `live_modify_flow_test.go`
  and `prepare_sandbox_flow_test.go` keep driving the package entry points
  (`EnsureProjectVM`, `PrepareSandbox`); extraction is fixture-only.
- Warning strings and error text are asserted by tests and are part of the
  observable behavior; preserve them verbatim.
- Keep the pending-record/token protocol untouched. It is the correctness core
  of #1280, not cleanup material.
- Use `make fmt`/`make lint`; final verification is `make check` (at minimum
  `make check-docs` for the plan deletion plus the package tests for the code
  edits).

## Tasks

### 1. Delete the landed plans (after #1280 merges)

Delete:

- `.operator-shared/plans/2026-12-19-live-env-and-mount-modify.md`
- `.operator-shared/plans/2026-12-19-live-env-and-mount-modify-plan.md`
- `.operator-shared/plans/2026-12-20-live-modify-pending-record.md`

Remove their entries from `.operator-shared/catalog.md`. Confirm no spec links
to them (`make check-docs` / `make brain-check`): the durable clauses must
already be in the owning specs, never moved into a new plan or left dangling.
Keep only this cleanup spec and its implementation plan; do not add separate
planning documents per task.

### 2. Deduplicate live-modify flow tests

**`internal/sandbox/vm/live_modify_flow_test.go`** (about 42 tests, 2.3k lines):

- Add one fixture builder for the common existing/pre/post `MockSandboxHandle`
  trio, `MockMsbClient` lookup sequence, `ProjectVMCreation`, lock seam, and
  live-modify recorder. Make status (`running`/`stopped`/`starting`), env,
  mounts, modify error, verification mismatch, and callback error fields
  selectable without rebuilding the handles inline.
- Convert the near-identical success, conflict, verification-failure, and
  fallback/defer variants to table-driven subtests where the differences are
  only fixture fields and expected warnings/outcomes. Keep distinct test names
  or subtest names for each scenario.
- Preserve coverage of: env and mount patches, image-env precedence, secret
  placeholder removal, no-op/stale-fingerprint paths, running/stopped/starting
  boot outcomes, fallback recreate vs defer, client-attach/count-error guards,
  pending-record write failures, completion failures, stale token/ownership
  loss, and fresh-handle identity failures.
- Keep `live_modify_test.go` unit tests focused on pure builders/matchers; no
  fixture extraction is needed there unless a helper is shared naturally.

**`internal/sandbox/prepare/prepare_sandbox_flow_test.go`** (about 2.2k added
lines, ~15 new end-to-end tests):

- Extract a prepared-run fixture for the common setup: mock config paths,
  repo `chdir`, config/hook files, image stub, seeded `HomeState`, mock handle
  lookup sequence, options, `ui`, and the `PrepareSandbox` call plus session
  cleanup. Allow per-scenario overrides for env/mount options, pending record,
  handles, state-write failure hooks, and daemon/health seams.
- Parameterize the repeated env/mount/restart/pending-record flows where only
  the fixture inputs and expected state transition differ. Split helpers by
  responsibility rather than adding one large options struct with unrelated
  flags.
- Keep each scenario exercising `PrepareSandbox` and asserting the persisted
  state, modify calls, created/destroyed handles, daemon/hook behavior, and
  warnings it already checks. Preserve the reverted-config, failed-save,
  failed-provisioning, failed-daemon-restart, and opposite-kind-pending-record
  cases.
- The package-local `getSandboxSequence` helpers in `vm` and `prepare` stay
  separate unless they naturally move into an existing test mock package; do
  not add a new helper package solely for this duplication.

### 3. Fold mechanical helpers in `internal/sandbox/vm/live_modify.go`

- Extract the shared keep-existing-VM tail used by `deferLiveModify` and the
  non-fallback branch of `liveFailure`: warn, call `OnLiveModifyDeferred`, and
  resolve `creation.Existing` into a `liveModifyResult` with outcome
  `liveModifyDeferred`. Preserve both warning texts (`update deferred` versus
  `update failed`) and propagate resolve errors.
- Extract the shared Modify call plus `plan.Conflicts` check used by
  `modifyEnv` and `modifyAndVerifyMounts`, preserving the `modify env` /
  `modify mounts` error prefixes. Leave verification separate: env compares
  `ConfigEnv()` with `maps.Equal`, while mounts re-read strict `ConfigMounts`
  and recompute the desired delta.
- Do not collapse `applyLiveEnvModify` and `applyLiveMounts` into a generic
  callback framework. Their client guard, strict readback, boot-scoped restart,
  and daemonless immediate-completion differences are real behavior.

## Acceptance

- The three plan files and their catalog entries are gone; no spec references
  them; `make check-docs` passes.
- The flow-test suites retain every behavior listed above, with no skipped or
  deleted scenarios and no coverage regression in `internal/sandbox/vm` or
  `internal/sandbox/prepare`.
- `internal/sandbox/vm/live_modify.go` has the two shared helpers and no
  observable string, outcome, lock, or callback change.
- Focused package tests pass, then `make check` passes for the cleanup change.
