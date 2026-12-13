---
description: 'Design for reclaiming the msb suites'' standing reuse root: an ownership-based home-volume sweep (project state plus live mounts, unioned across the startup and journey state roots) and a reused-root budget that resets the msb home when `AGENTS_SANDBOX_SMOKE_ROOT` outgrows it.'
read_if: '`AGENTS_SANDBOX_SMOKE_ROOT`, `MSB_REUSE_ROOT`, `driver.SweepSandboxes`, a `test-msb`/`test-msb-journeys` run that leaves home volumes behind, `/opt/asb-reuse` growth, removing a suite volume (`volume remove --force`), or setting `AGENTS_SANDBOX_MSB_DISK_BUDGET`.'
---

# Reuse-root reclamation

Date: 2026-12-13

## Status

Design; not implemented. `driver.SweepSandboxes` still reclaims only sandboxes, and no budget key exists. The durable
clauses fold into `specs/testing/msb/harness-smoke-tests.md` and `specs/testing/msb/msb-journeys.md` when the work
lands.

## Problem

`make test-msb*` keeps a standing root (`AGENTS_SANDBOX_SMOKE_ROOT=$(MSB_REUSE_ROOT)/smoke`, defaulting to
`/opt/asb-reuse/smoke`) so the microsandbox home's image cache and the per-harness homes survive between runs. The suites
sweep sandboxes (`driver.SweepSandboxes`) at start and teardown, and a fresh root is removed whole at teardown. Nothing
reclaims the home volumes or the image data a reused root accumulates.

Measured on the development VM: `/opt/asb-reuse/smoke` held 1.8 GiB, of which 645 MiB was home volumes and 913 MiB the
msb image cache, for only three project keys - 13 volumes, 10 of them superseded. The rest of the root is the compiled
launcher (~100 MiB), state, and project dirs.

A home volume is named `<slug>-<agent>-<UTC timestamp>` (`volume.HomeVolumeName`). Normal use keeps one per project key:
the recorded volume is reused until image-change handling resets or migrates it. The leak comes from runs whose state
does not persist:

- A startup smoke subtest uses `<root>/runs/<agent>/state` as its `XDG_STATE_HOME`, so its state survives and its volume
  is reused on the next run.
- A journey cell uses `t.TempDir()` as its home (`journeyContext`), so its state - and its record of the volume - is
  discarded with the cell. The next journey run starts from empty state and creates a new volume for the same key.
- The two suites share project keys: the startup suite's project is `projects/<agent>`, and a journey without a
  project-selection step runs in `driver.ProjectDir(root, harness)`, the same directory, hence the same slug. A journey
  run therefore creates a newer volume for a key whose older volume is still referenced by the startup suite's
  persistent state.

## Contract

### The root

- The reusable root is the directory `driver.ResolveSuiteRoot` returns for `AGENTS_SANDBOX_SMOKE_ROOT`, held under
  `AcquireReuseLock` for the run. Its `data/agents-sandbox/msb` (`driver.MsbHomeUnderRoot`) is the shared microsandbox
  home: runtime, database, image cache, and `volumes/`.
- `AGENTS_SANDBOX_MSB_TEST_HOME=$(MSB_REUSE_ROOT)/msb` is the real-client SDK suite's separate microsandbox home, not
  under the smoke root. This contract does not sweep it; its own volume test removes the volume it creates.
- A fresh root needs none of this: it is removed at teardown, which deletes every volume and image inside it.

### The keep set is ownership, not age

A home volume is kept when either:

- a live sandbox mounts it - any `Named` mount in the sandbox's persisted config (`msb.SandboxHandle.ConfigMounts`),
  at any guest path: `/home/dev` for a project VM, `/mnt/home` for a volume prefill, `/src` and `/dst` for a copy or
  edit. After `SweepSandboxes` this normally holds nothing; it guards against a volume a failed sandbox removal still
  pins; or
- a persistent project state names it as `HomeVolume` or `RecoveredHomeVolume`, or an adoption claim owns it. Both
  fields count in every state, including a state that sets both: a home action keeps an adoption marker written
  concurrently with it beside the new `HomeVolume`, and home resolution prefers the recovered volume.
  `state.HomeVolumeReferences` returns only `HomeVolume` when both are set, so the sweep extracts the two fields
  itself rather than taking that map as its keep set.

The sweep unions state references across every persistent state root under the suite root before it removes anything:
`<root>/runs/<agent>/state/agents-sandbox` (the startup smoke run homes), `<root>/state/agents-sandbox` (the root state
`driver.BoundedLauncher` runs the cleanup commands under), and any future persistent state root. A volume named by any
one of them is kept.

The volume name's timestamp and "keep the newest per key" are not the keep set. Because both suites share the project
key, a journey run's new volume for a key is newer than the volume the startup suite's state still references. Pruning by
age or recency would delete the startup suite's volume and keep the journey leftover, and the next startup run would
create yet another volume while its state named the deleted one. The same reasoning rejects the launcher's
`volume prune`: one invocation sees one `XDG_STATE_HOME`, so it treats a volume owned by another run's state as
unreferenced.

### Sweep

- The sweep runs at suite start and at teardown, after `SweepSandboxes` and before the root is removed or kept. It is
  best-effort: a failure is logged and never fails a suite. The start sweep also reports whether it listed the project
  and task sandboxes and left neither, which the budget reset below requires.
- It enumerates the msb home's volumes through the isolated launcher (`volume list --format json`), lists every
  remaining sandbox and reads each one's mounts (`sandbox inspect <name> --format json`, whose detail carries them),
  and removes each volume outside the keep set with `volume remove --force --yes` under a bounded context. `--force` is
  required because the child's state root is only one of the state roots; the sweep's union is the authority, not the
  CLI's own reference check.
- The sandbox listing is two calls, because `sandbox list` hides task sandboxes: `vm.ListSandboxes` drops every entry
  `naming.SandboxIdentity` classifies as a task. The sweep lists those separately with `sandbox list --label
  org.agents-sandbox.type=task`, which needs `sandbox list` to honour an explicit type filter instead of always
  suppressing tasks. A prefill, copy, or edit task sandbox mounts the volumes it touches, so leaving it out of the
  listing would let the sweep remove a live volume.
- The start sandbox sweep also destroys task leftovers (`sandbox remove --force --yes` by name), so a killed prefill
  does not keep pinning a volume across runs.
- A state root that cannot be read or parsed aborts the sweep with a log and no removal. An unreadable state cannot
  prove a volume unreferenced, so the sweep fails closed, the same posture as `state.HomeVolumeReferences`.
- A removal or listing failure is logged and retried by the next sweep. A volume a remaining sandbox mounts is in the
  keep set, so the sweep skips it; if a removal still fails because the volume is in use, the log names it and the next
  sweep retries.
- On a cold home the first start sweep may find no runtime and no-op; the prebuild installs the runtime, and the
  teardown sweep reclaims what the run created.

### The startup and journeys interaction

Both targets share the smoke root under the per-checkout run lock (`scripts/with-run-lock.sh`) and the root's own reuse
lock, so no other suite holds the root while one runs. A killed suite's VM can still be running against it; the reset
condition below is what guards that case.

- Startup: sweep sandboxes, budget check, sweep volumes, prebuild, run the subtests (each reuses the volume its run
  state names), sweep sandboxes, sweep volumes, keep the root. Its volumes are referenced by `runs/<agent>/state` and
  survive every sweep; only the budget reset below drops them.
- Journeys: sweep sandboxes, budget check, sweep volumes, prebuild, run the cells, sweep sandboxes, sweep volumes. A
  cell's state is gone with its `t.TempDir()` by teardown, so the volumes the run created - including the new volume
  it created for a shared project key - are unreferenced and removed. The startup suite's older volume for that key is
  referenced and kept.
- Journeys after startup: the start sweep removes older journey leftovers and keeps the startup volumes; the cells
  create new volumes for shared keys; teardown removes them; the startup state still names the kept volume, so the next
  startup run reuses it.
- Startup after journeys: its start sweep reclaims any journey volume a failed teardown left behind, and keeps its own.
- A cell that fails or panics before its `t.TempDir()` cleanup still loses the state when the cell ends; if the process
  itself is killed, the lock is released and the next run's sweep reclaims the leftovers.
- `test-msb-cold` uses a fresh root and needs neither sweep nor budget reset; both are no-ops there.

Image work does not churn between the suites. For a shared project key both derive the same slug and runner-image tag,
so the second prebuild's `buildDecision` finds the same dockerfile id and identity and skips the build, and
`EnsureLoaded` returns the existing content-addressed reference. A rebuild follows a real content change (agent release,
base image, host uid/gid, rendered Dockerfile); it leaves the superseded content reference and its data in the msb home
because a reused root never native-prunes. That is accumulation, not repeated rebuilding, and only the budget reset
reclaims it.

Volume work does churn: a journey cell's fresh state makes the launcher create and prefill a new volume for a shared key
each run, while the startup suite reuses the volume its persistent state names. The teardown sweep removes the journey
volume, but the prefill is repaid on every journeys run; avoiding it would give the cell a persistent HOME, which the
isolation rules reject.

### Image data and the budget

- Runner-image references are also owned by state (`state.ImageReferences`), but microsandbox's native image-data prune
  reclaims data "not used by sandboxes" (`ImageStore.ImagePrune`). After the sandbox sweep, that would discard the very
  image cache the reused root exists to keep, so the volume sweep does not touch image refs or data and the suites do
  not run the native prune on a reused root. A reused root's image cache is reclaimed only by the budget reset below, and
  only while the retained data leaves room under it.
- `AGENTS_SANDBOX_MSB_DISK_BUDGET` (a human size such as `20G`; unset disables the reset) caps a reused root's cache.
  The caching `make` targets set it; a bare `go test -tags msb` inherits whatever the environment carries. At suite
  start, after the start sandbox sweep has listed no sandbox of either kind, the suite measures the root's apparent
  size without following symlinks. Over budget, it removes the suite's msb home (`<root>/data/agents-sandbox/msb`) and
  every persistent state root (`<root>/runs/*/state` and `<root>/state`), logs the reclaimed size, and continues; the
  prebuild reinstalls the runtime and reloads the images, so the run is cold. The project dirs, the compiled launcher,
  `tmp/`, and each run's home tree under `runs/<agent>/` apart from its `state/` stay.
- The reset requires the sweep's confirmation, not just the lock. A start sweep that cannot list the project or task
  sandboxes, or that leaves one of either behind, skips the reset with a log: the reuse lock keeps other suites out,
  but a killed suite's VM can still be running against this home, and the reset would delete it underneath that VM.
- The budget bounds the cache, not the whole root. Project dirs are per-project checkouts, the run home trees hold each
  harness's HOME, and `tmp/` grows with what a run writes, so the retained data alone can exceed any budget. The check
  measures the retained size first (the root
  minus the msb home and the state roots) and skips the reset when that alone is at or over the budget, logging the
  overage. A reset therefore runs only when removing the cache can bring the root under the budget; a root whose
  retained data is too large is reported on every start and never reset in vain.
- The reset must remove the states in the same step as the msb home: a state naming a removed volume would otherwise
  fail the next run's home-volume resolution.
- Measuring and resetting apply only to a reused root. The check runs at start, so a run may leave the root over
  budget; the next start enforces it. That keeps the run that paid for a build from deleting what it just built.
- Set the budget above the startup suite's steady state - the runtime, the whole runner-image set in the msb cache, and
  the per-agent volumes. A budget tighter than that but above the retained data resets on every run; because the root
  is shared, both suites then pay a cold rebuild and image reload each time. A budget at or below the retained data
  never resets.
- The measurement and reset are best-effort: an unreadable path or a failed removal is logged, and the run proceeds
  rather than failing on housekeeping.

## Non-goals

- Docker. Images and build cache live in the daemon's storage (the dev VM's `/var/lib/agents-sandbox/docker`,
  `/var/lib/docker` on a host), not under the reuse root. A fresh root's `driver.CleanupRunnerImages` still untags the
  runner images it built; nothing here prunes the daemon.
- msb image refs or data beyond the budget reset, and the separate SDK home's leftovers.
- Live-VM handling beyond the sweep's skip and the reset's stand-down, fresh roots, or per-run state outside the root.
- Changing the suites' start and teardown semantics beyond the added sweep and budget check.
