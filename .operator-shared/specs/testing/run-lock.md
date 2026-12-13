---
description: 'The per-checkout run lock (`scripts/with-run-lock.sh`) that serializes the resource-bound make targets - the msb suites, `mutation`, and `test-integration` - across a host and its sandboxes, and the targets deliberately left outside it.'
read_if: 'Changing `scripts/with-run-lock.sh`, the lock path or `RUN_LOCK*` variables, or which make targets take the lock; diagnosing a run refused with exit 75 or a stale lock; or deciding whether a new resource-heavy target should serialize with the msb suites, mutation, and integration.'
---

# Per-checkout run lock

`scripts/with-run-lock.sh` serializes the make targets whose work competes for one host's memory, CPUs, and daemons.
It is held by the msb suites (`test-msb`, `test-msb-startup`, `test-msb-sdk`, `test-msb-cold`,
`test-msb-startup-cold`, `test-msb-journeys`), `mutation`, and `test-integration`. A host run and the dev VM's run of
the same checkout name the same lock, so two of these cannot oversubscribe the host invisibly.

**Why these targets.** Each msb harness starts a microVM (2 GiB ceiling, ~1.5 GiB expected working set).
`mutation` runs gomutants workers that each cap at `MEMORY_CAP` (2 GiB) while its coverage and baseline runs are
uncapped, and it saturates the CPUs (a 24-worker sweep peaked at 7.9 GiB and OOMed an 8 GiB VM). `test-integration`
runs parallel real docker image builds, sharing the host daemon with the msb suite and consuming multi-GiB layers and
disk. The CPU-only targets (`test`, `test-race`, `coverage`, `fuzz`, `compile-all`, `test-scrubbed`,
`test-hermetic`, and the lint/doc gates) take no lock: they hold no VM, daemon, or multi-GiB process tree, and
`check`/`verify` already run their heavy targets one at a time within a single invocation. A direct `go test -tags
msb` (or any direct test command) bypasses the lock; only the make targets take it.

## Contract

- The lock is a directory at `<git-common-dir>/.run.lock` — the one path every worktree of a checkout shares. A plain
  checkout binds the checkout root (so the lock is `<repo>/.git/.run.lock`); a bare layout binds either the bare git
  dir itself (`<repo>.git/.run.lock`) or the checkout root holding its `.git` (`<root>/.git/.run.lock`), so every
  worktree of that bare checkout still names one lock; and an outside linked worktree mounts its shared git dir at its
  host path. A host run and the sandbox's `/workspace` run therefore contend on the same directory.
- When the common directory cannot be resolved (for example because the VM cannot resolve the gitdir mount), the
  script refuses to run (`exit 2`) instead of falling back to the current directory, where the two sides would take
  different locks. `RUN_LOCK` is the deliberate absolute-path override and then owns the sharing guarantee.
- The lock holds an `owner` line and a per-owner `heartbeat.<id>` file refreshed every `RUN_LOCK_HEARTBEAT_SECONDS`
  (30 s). A run that finds it held is refused with `exit 75` from the lock script (through `make`, `Error 75` and make
  exits `2`) and names the owner and lock path. With `RUN_LOCK_WAIT_SECONDS` set it reports the holder, polls once a
  second, and takes the lock when it frees, failing with `exit 75` and a timeout line if the wait expires; the default
  of 0 fails at once. A stale lock is still refused immediately, never waited out.
- A lock whose heartbeat is older than `RUN_LOCK_STALE_SECONDS` (600 s) is refused the same way with the manual
  recovery (`rm -rf <lock>`): it is never taken over automatically, because a crashed, suspended, or killed run may
  still have a VM or test process alive and a pathname lock cannot see the other environment's process table. Stale
  recovery therefore needs a human; a stale lock is still an existing lock.
- Release renames the lock directory to a unique aside name before judging it, so a run never deletes another run's
  lock. A former owner's heartbeat writes only its own token's file and stops once the directory no longer names it,
  and a run whose lock is replaced (for example by a manual recovery) terminates its own command tree rather than
  continuing unlocked, with detection bounded by one heartbeat interval.
- On INT/TERM/HUP the wrapper terminates the command's whole process group, waits for it, escalates to `SIGKILL`
  after `RUN_LOCK_TERM_GRACE_SECONDS` (10 s, at least 1; a zero grace is refused because it would kill the command
  before worker process groups such as gomutants' can drain, releasing the lock while those workers still run), and
  releases the lock only after the tree is gone, keeping its
  heartbeat alive until then. On a normal exit it likewise waits for the command's process group, escalating after the
  same grace, so a drain can take up to about twice the grace plus five seconds. PTY-launched harness sessions run in
  their own session, so the wrapper's process-group termination does not reach them; the smoke driver closes them in
  test cleanup and, on the test binary's INT/TERM/HUP, stops every live session's launcher and waits up to five seconds
  for it to be reaped before the binary exits, so a signal-terminated run does not leave a launcher alive behind the
  released lock; a SIGKILLed test binary can still leave one running. Killing a launcher does not stop its project VM:
  the VM runs as a detached job with an idle timeout, so it outlives the launcher until that timeout elapses, and the
  lock only ever covers the launcher and the sessions in it, never a VM's lifetime.
- A stale threshold at or below the heartbeat interval is warned about at startup, because a healthy run's lock would
  then be reported as stale.
- The `--print-lock` flag prints the resolved path and exits without acquiring it.
- The Makefile names the script `RUN_LOCK_SCRIPT`, not `RUN_LOCK`, so the make variable cannot shadow the wrapper's
  path override.

The lock serializes at a different level from the smoke suite's root lock: the root lock serializes runs that share
one `AGENTS_SANDBOX_SMOKE_ROOT`, while this per-checkout lock also stops a host run and an in-sandbox run from
starting VMs, sweeping mutants, or building images at the same time.

## Rollout and availability

- Before the wrapper was generalized, the lock path was `<git-common-dir>/.msb-run.lock`. The two paths do not refuse
  each other, so two worktrees of one checkout pinned on either side of the change can overlap a resource-bound run.
  Drain the in-flight run before switching, or keep every caller on the same side of the change.
- The lock directory is writable by the sandbox. A writer there can create a held or stale lock and make the host's
  `mutation` and `test-integration` targets refuse until an operator clears it; that refusal is deliberate, the lock
  has no automatic expiry, and recovery (`rm -rf <lock>`) stays an operator decision.
