---
description: 'Approved simplification for #1109: replace the three per-path pending live-modify markers with one durable pre-mutation record and commit the verified fingerprint only after the owed follow-up completes.'
read_if: 'Implementing or reviewing the live env/mount pending-state simplification on PR #1280: state.HomeState pending fields, begin/complete live-modify writes, planning honors a pending record independent of fingerprint equality, setup boot/restart follow-up, and crash/revert recovery.'
---

# Single pending live-modify record (#1109)

Date: 2026-12-20
Status: approved simplification — replaces the per-path pending marker design in
`2026-12-19-live-env-and-mount-modify.md` for the branch before merge.

## Problem

Live env and mount modification currently spread durable obligations across three
HomeState fields (`PendingDaemonRestart` + token, `PendingBootSetup` + token,
`PendingEnvReconcile`) written by different per-path callbacks at different times:
env writes a reconcile marker before `Modify` and the fingerprint plus restart
marker after verification; mounts write a boot marker after `Modify` returns and
the fingerprint later in the pre-connect callback, with a best-effort retry if
that combined write fails.

That ordering leaves holes of one class: a mount mutation can be followed by a
failed state save while the configuration is reverted (the persisted fingerprint
matches the restored config, so planning skips the live comparison), a crash
between a mount-triggered restart and the boot-marker write skips boot hooks on
the next launch, and every additional path/ordering case has needed another marker
or retry branch. The separate daemon-restart retry path can also force a restart
for attached clients without going through the normal keep/quit decision.

## Decision

Use one durable pending live-modify record and make it the reconciliation
obligation:

1. **One record.** Replace the five HomeState fields above with a single
   `PendingLiveModify *PendingLiveModifyState` carrying a kind (`env` or `mount`)
   and an ownership `token`. Keep `HomeStateSchema` at 9 — this branch already
   introduced schemas 7–9; redefine schema 9's fields before release rather
   than keeping the three old markers. No migration from `main` is needed
   because schemas 7–9 have not shipped.

2. **Write it fail-closed before any mutation or follow-up.** Before any live
   `Modify` (env or mount) or owed follow-up runs, write the record with a fresh
   token under the home lock. A failed record write aborts the live action before
   it touches the VM, using the existing fallback/defer rule. Do not warn and
   continue after a failed obligation write.
   - The record may be written for a stale-fingerprint no-op that still owes a
     daemon restart or boot setup, so the obligation is durable before the
     follow-up runs too.
   - A later launch resuming an existing obligation of the same kind mints its
     own fresh token before acting; a clear/commit compares its token and leaves
     a newer record untouched. An unfinished record of the opposite kind is
     rejected fail-closed (record and fingerprints untouched), so the live
     action follows the fallback/defer path without mutating the VM.

3. **Fingerprints are the last fully completed state.** Do not write the new env
   or mount fingerprint when `Modify` returns or before the owed follow-up
   completes. After the live configuration is verified, run the follow-up
   (agent daemon restart for env; boot-scoped setup — startup hooks, dockerd,
   docker hooks, daemon, ready hooks — for mounts). Commit the verified
   fingerprint and clear the pending record in one token-checked HomeState
   transaction only after the follow-up succeeds and provisioning succeeded.
   - A daemonless env change has no daemon follow-up; commit the verified env
     fingerprint and clear the record once verification succeeds.
   - A fresh VM creation/recreate installs the desired fingerprints and clears
     any pending record through `ProjectVMCreation.OnVMCreated` while the
     exclusive project lock is still held, because the new VM boots and runs
     fresh setup instead of resuming a live mutation.
   - A failed `Modify`, verification failure, follow-up failure, or failed
     provisioning leaves the record and the previous verified fingerprints in
     place for the next launch.

4. **Planning honors the record independent of fingerprint equality.** While a
   pending record exists, planning treats its kind as changed even when the
   persisted fingerprint already matches the desired setting. This covers a
   reverted config (mount/env changed to one value, state save failed, config
   reverted) and resumption after a crash.
   - The planner reads live env/mounts during the live apply anyway; if live
     config already matches desired while a pending record exists, it still
     performs the owed follow-up (daemon restart for env when an active daemon
     exists; boot-scoped setup for a pending mount record or a booted/restarted
     VM), then commits the fingerprint and clears the record. A connected
     daemonless env no-op or an already-connected mount no-op with no pending
     record has no follow-up and commits immediately.
   - Env live action schedules the daemon restart whenever an active daemon VM
     is modified or resumed, not only when the live delta was non-empty.
   - Mount live action chooses boot-scoped setup when the VM was active and the
     launch changed mounts or a pending mount record exists. A changed mount
     modify on a stopped VM keeps its persisted-for-next-start behavior.

5. **Consume the record in existing setup paths.**
   - `SetUpSandbox` takes the pending live record/kind, ownership check, and
     completion callback: env record with daemon restart uses the in-place
     restart path; mount record (or a booted/restarted VM) uses the boot
     pipeline. Before the in-place restart or boot-scoped live follow-up it
     verifies the persisted record still matches this launch's kind and token;
     lost ownership or a check error fails closed, skipping the forced restart,
     boot-scoped live follow-up, and completion. Completion commits the verified
     fingerprint and clears the record after provisioning + follow-up succeed;
     provisioning failure leaves it set.
   - The separate `PendingDaemonRestart` retry special-case in
     `resolveReconfigDecision` is deleted. An env record flows through normal
     `ModifyEnv` planning and prompts, which also keeps the attached-client
     keep/quit decision intact.
   - Remove `MarkPendingEnvReconcile`, `MarkPendingBootSetup`, `WriteLiveState`
     and the per-kind post-modify marker/retry branches (`recordLiveWrite`,
     `liveStateWrote`, `refreshPendingFollowUps`, and the failed mount-write
     retry in `prepare`). Keep ordinary restart/defer behavior callbacks such as
     `OnLiveModifyDeferred` where still needed.

## Acceptance and tests

Add focused tests that fail on the current implementation:

- A mount mutation followed by a failed state save and a reverted config is
  detected on the next launch because the pending record forces reconciliation
  although the persisted mount fingerprint matches desired; live mounts are
  restored/reconciled and boot setup runs.
- A launcher interrupted after a mount-triggered restart but before a fingerprint
  write runs boot setup on the next launch because the record existed before
  `Modify`.
- An env mutation followed by a failed verification/state save and a reverted
  config reconciles env and restarts the daemon on the next launch.
- A pending-record write failure aborts before `Modify`/follow-up and follows the
  fallback/defer path with no VM mutation.
- A failed provisioning/follow-up leaves the record and old fingerprint;
  success commits only the matching kind's verified fingerprint and clears the
  record in one transaction.
- A stale token cannot clear a newer record or overwrite its fingerprint.
- A fresh create/recreate clears any pending record and writes all desired
  fingerprints.
- Resuming a record whose live config already matches desired still runs the
  owed daemon restart or boot setup and then clears.
- The hidden CodeRabbit finding on `setup_sandbox.go` is covered: a connected VM
  with pending boot setup and a failed provisioning does not force a daemon
  restart, and the record remains set.

Update the owning contracts and docs alongside the code:

- `.operator-shared/specs/state/state-model.md` — one `pending_live_modify`
  record and schema-9 pinned fields.
- `.operator-shared/specs/vm/reconfig-decision.md` — pre-mutation record,
  reconciliation independent of fingerprints, env/mount follow-up and prompt
  behavior, commit/clear timing, and removal of the old markers/retry.
- `.operator-shared/specs/vm/lifecycle.md` — setup follow-up consuming the
  record; provisioning failure leaves it set; fresh boot clears it.
- Any docs or PR plan text that names the retired markers or describes their
  old ordering (`2026-12-19-live-env-and-mount-modify.md` design constraints may
  be superseded by a short pointer to this record, not left contradictory).
