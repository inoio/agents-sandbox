---
description: 'Decision for #979: a parallel prefill failing with `database is locked` (517) is the runtime''s deferred write transaction, fixed in the pinned v0.8.5; no launcher retry, pacing retired.'
read_if: '`create prefill sandbox` failing with `database is locked`/517, `driver.LaunchSpacing`, a parallel `make test-msb`/`test-msb-journeys` start failure, or deciding whether the launcher retries a runtime error.'
---

# Prefill's `database is locked` (517) and the launcher retry decision

Date: 2026-12-14
Issue: #979 (refs #881)

## Status

Decided; the retirement of the pacing workaround is not implemented. The durable clauses fold into
`specs/volumes/home-volume-recovery.md` and `specs/testing/msb/harness-smoke-tests.md` when the work lands.

## Problem

A run failed while preparing a home volume, with several VMs starting at once:

```text
Error: volume setup failed: create prefill sandbox: failed to start "pi-core-…-pi-…": database error: Query Error: error returned from database: (code: 517) database is locked
```

It was seen once, on 2026-11-30, in a full `make test-msb-journeys` run (msb 0.8.3, parallel harnesses on one
`MSB_HOME`), in the `core-session/pi` cell. The failing frame is `volume.PrefillVolume` →
`withThrowawaySandbox` → `client.CreateSandbox` (`internal/sandbox/volume/throwaway.go`). Neither
`internal/sandbox/volume` nor `internal/sandbox/msb` retries anything today.

## Cause (verified upstream)

Code 517 is SQLite's `SQLITE_BUSY_SNAPSHOT`. In the runtime, `DbWriteConnection::transaction`
(`crates/db/lib/connection.rs`) began **deferred**; the sandbox-start path reads before it writes, and after a read
SQLite does not run the busy handler for the upgrade — it fails at once with `SQLITE_BUSY`/`SQLITE_BUSY_SNAPSHOT`,
leaving only the eight application retries (about 1.1 s in all).

That is [superradcompany/microsandbox#2212](https://github.com/superradcompany/microsandbox/issues/2212), reported
there with a parallel-start reproduction and closed 2026-12-02. [PR
#2213](https://github.com/superradcompany/microsandbox/pull/2213) fixed it the same day: the helper now begins with
`SqliteTransactionMode::Immediate`, so `busy_timeout` covers the wait from the start, and
`transaction_that_reads_first_can_still_write` pins the behaviour.

The fix is in the runtime this launcher pins:

- `go.mod` requires `microsandbox/sdk/go v0.8.5` (since `91ce55a6`, 2026-12-11). By the GitHub compare API the
  v0.8.5 tag is 225 commits ahead of #2213's merge commit; v0.8.4 is 23 commits behind it and does not contain the
  fix.
- `runtime.PrepareRuntime` runs from the root command's `PersistentPreRunE` before any command body, and repairs
  `RuntimeOlder`, `RuntimeNewer`, `RuntimeUnknown`, and `RuntimeIncomplete` to the SDK-pinned pair. A launcher build
  from this tree therefore never drives the broken runtime, so a prefill cannot see the defect.

## Decision

**No launcher retry.**

- The defect is in a runtime the launcher no longer runs (see above); a retry would only mask a future regression of
  the same kind, which the msb suites' parallel starts already surface as a failure.
- The issue requires that a retry leave no half-created prefill sandbox or volume behind. `CreateSandbox` reports a
  failure without a handle, so the launcher cannot know whether the runtime inserted the run record or the writeback
  allocation before it failed; a retry would re-enter that unknown state instead of resolving it. The existing
  failure path is the honest one: `ApplyHomeAction` and `volumeOp` remove the volume they created when the prefill
  fails, and there is no sandbox to destroy.
- Retrying would also contradict the pinned-runtime contract: a runtime error is a launcher bug or an upstream
  regression to fix, not a condition to absorb silently.

**Consequence: retire the suite's launch pacing.** `test/msb/driver/launch_pacer.go` spaces launcher starts by
`driver.LaunchSpacing` (500 ms) as a workaround for #2212, and says to drop it once a runtime with the fix is
pinned. That runtime is pinned now, and the spacing costs 500 ms per launcher start — measurable in the startup and
journeys suites, which start a launcher per harness and per journey cell.

## Work

1. Delete `test/msb/driver/launch_pacer.go` and `launch_pacer_test.go`; drop the `driver.SpaceLaunches` calls from
   `test/msb/startup/smoke_msb_test.go` and `test/msb/journeys/journeys_msb_test.go`.
2. Fold the decision into the specs: `specs/volumes/home-volume-recovery.md` (a failed prefill is not retried, and
   why), and remove the pacing bullet from `specs/testing/msb/harness-smoke-tests.md` plus its mention in
   `specs/testing/msb/msb-journeys.md`.
3. Close #979 with the upstream links and the pin evidence.

## Verification

- `make check` for the driver removal (the package must still compile and lint).
- Parallel starts on one `MSB_HOME` are covered by the msb suites themselves: the slot pool admits several harness
  VMs at once, so the PR's `msb` job (or a local `make test-msb`) exercises the contention the pacing avoided.
  Without the pacing it is a tighter test of the runtime, which is the point.

## Alternatives considered

- **Keep the pacing** (no code change). Rejected: 500 ms per launcher start, justified by a bug the pinned runtime
  already fixes.
- **Retry `SQLITE_BUSY`/517 around `CreateSandbox`.** Rejected above: it cannot prove the runtime left nothing
  behind, and it hides the regression the suites exist to catch.
