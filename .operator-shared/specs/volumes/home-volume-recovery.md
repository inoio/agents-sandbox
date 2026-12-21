---
description: 'Contract for recovering a project''s home volume when its state.yaml is lost — reuse the live VM''s mounted volume instead of minting a duplicate and orphaning the original.'
read_if: 'Changing home-volume resolution (volume.resolveHomeVolumePlan / Manager.ResolveHomeVolume / commitHomeVolumePlan / PreviewHomeVolume), liveHomeVolume in `internal/sandbox/prepare` (delegating to `vm.ProjectVMHomeVolume`), or diagnosing a duplicate/orphaned home volume after state loss; or a `create prefill sandbox` failing with `database is locked`/517 (`SQLITE_BUSY_SNAPSHOT`) or a parallel `make test-msb`/`test-msb-journeys` start failure, or whether the launcher retries a runtime error.'
---

# Home-volume recovery on lost state

A project's `state.yaml` is the record of which home volume its VM mounts. It can go missing without the VM or the
volume disappearing: deleted by hand, a partial/corrupt write, or a crash between volume creation and the state write
(`EnsureNewHome` creates the volume, then writes state). Previously `ResolveHomeVolume` treated absent state as
"create fresh" and `EnsureNewHome` always minted a new timestamped `HomeVolumeName`, so the next start created a
duplicate volume, orphaned the previous one (only reclaimable by a manual `volume remove`/`prune`), and forced a
rebuild via `homeVolumeChange` (#219).

## Invariant: reuse a surviving volume, never silently duplicate

Home-volume resolution reuses an existing volume when one can be found, and only creates a fresh prefill when it
cannot. One core makes the decision (`volume.resolveHomeVolumePlan`), which both the real path
(`Manager.ResolveHomeVolume`, which commits it) and the `--dry-run` preview (`PreviewHomeVolume`, which reports it)
call, so the two cannot drift apart (#527). Resolution order:

1. **Pending adoption** — resolve a `recovered_home_volume` marker before the regular state or VM lookup.
2. **State** — if `state.yaml` names a volume that still resolves, reuse it.
3. **Live VM** — when state is absent or its recorded volume is gone, adopt the home volume the project VM still
   mounts, if that volume still exists. The mount is read from the VM's persisted config JSON as the `Named` mount at
   `mounts.VMHomeDir` (`msb.SandboxHandle.ConfigMounts()`, `specs/vm/live-mount-readback.md`); the `prepare` package supplies it
   via `liveHomeVolume`, which delegates to `vm.ProjectVMHomeVolume` (whose `FindProjectVM` lookup also falls back to
   the legacy VM name), because the volume package cannot import vm.
4. **Fresh prefill** — otherwise `EnsureNewHome` creates a new volume.

A fresh prefill that fails removes the volume it just created before returning the error (the same cleanup
`ApplyHomeAction` performs), so a re-run does not accumulate one (#427). A fresh prefill whose final state write fails does the same — it surfaces the error and removes the
uncommitted volume — so a run never proceeds against a volume with no state record; the volume is kept when the
write error is an installed-but-not-durable document (`state.WriteInstalled`), because the state that already names
it must not point at a removed volume (#428).

The prefill is attempted once at each of its steps — loading the runner image into the microsandbox cache, the task
sandbox's start, the payload write, and the state write that follows — and none of them is retried: a retry could not
tell how far the runtime had got before the failure, and a start that fails after the runtime registered the sandbox
may leave a task sandbox the launcher holds no handle for. The prune sweep (`pruning.PruneSandboxes`) reclaims such a
stopped task sandbox, recognizing it by the `naming.TaskSandboxLabels` it carries, and `sandbox remove <name> --force`
removes it by name. The leftover belongs to the runtime, not the volume: a failing branch removes the new volume
before returning, except in the `state.WriteInstalled` case above, which keeps it by design and where the runtime may
hold a row for it. A failed volume removal is warned and skipped. The flow's one retry answers a name collision, not a
prefill failure: `createHomeVolume` generates a second-resolution name and, when `msb.IsVolumeAlreadyExists` reports it
taken, waits for the next second and tries again, bounded by `homeVolumeNameAttempts` (`specs/state/state-model.md`).

The parallel-start `database is locked` (SQLite 517) a prefill once failed with (#979) was the runtime's deferred
write transaction, fixed at `BEGIN IMMEDIATE` by superradcompany/microsandbox#2213 and present in the v0.8.5+ runtime
this launcher pins (`research/msb-0.8.5-release-review.md`); the `preflight` stage guarantees that runtime before a
command body runs (`specs/vm/lifecycle.md`), so a prefill cannot see the defect.

Volume absence is only the SDK's `ErrVolumeNotFound` kind (`msb.IsVolumeNotFound`). Any other lookup error — daemon,
timeout, permission, cancellation — **fails closed**: resolution returns an error and performs no create, prefill, or
state rewrite, so a transient error can never be mistaken for a gone volume and orphan the real one (#331). When live
VM recovery is needed and there's a pending learning review, a failed VM lookup or an unknown named home mount stops
resolution before replacement. Without a review, live VM lookup remains best-effort (including previews on a fresh host).
The fresh-volume commit rechecks under the home-state lock for a review saved or changed during prefill. If one appeared,
it discards the uncommitted volume and asks the user to retry resolution.

A state written by the 0.6–0.8 VM-only identity adoption records a pending `recovered_home_volume` and no
`home_volume` yet. That field is recovered before the live-VM branch: the volume is reused and the state is
rewritten with the current digest and seeded fingerprints. Unlike the live-VM branch it does not consult the
VM, because that adoption destroyed it; the durable field is what preserves the volume. Recovery also retires
the adoption's ownership claim under the legacy identity (`volume.clearAdoptedHomeVolume`), so a stale claim
does not outlive the recovered volume; see `specs/identity/checkout-identity.md`.

`liveHomeVolume` originally read `cfg.Volumes[mounts.VMHomeDir].Named`, which the SDK always leaves empty on a
read-back, so until #223 this branch never fired and recovery always fell through to a fresh prefill (a silent
duplicate volume, the very failure #219 was filed for).

The live VM config is authoritative for which volume is *current*, unlike probing the volume list: a project can
legitimately own several home volumes (migrate/reset keep the old one), so a name-prefix match is ambiguous. Adopting
the VM's mount is therefore preferred over any list-based probe.

Recovery rewrites `state.yaml` to the recovered volume (with the current image digest) and emits a warning naming the
recovered volume. It keeps a readable learning review when it names the recovered volume, and stops the run on a
failed state commit if a review is pending. A commit that recovers or installs a different volume retires the mismatched
review atomically, including reset and migrate. If the run merely reuses the recorded volume, it leaves the review alone
until a successful VM setup confirms that volume is mounted. Keeping a VM still mounted on the review's home preserves
the review. Retirement rechecks the home binding under the state lock; the capture is left to the artefact sweep.

## Fingerprints

A recovered `HomeState` is never fingerprint-less while the VM exists (the #183 invariant). Fingerprint handling depends
on which branch triggered recovery:

- **State lost entirely** — no prior fingerprints exist, so recovery seeds the desired fingerprints
  (`fingerprints.Apply`), exactly as `EnsureNewHome` does (#183). No spurious rebuild fires; as with the fresh-home
  seed, a live VM whose config differs from the desired one is masked (the trade-off #183 accepted).
- **State readable but its recorded volume gone** — a usable prior excludes a pending identity-adoption marker,
  which counts as no usable prior (`specs/state/state-model.md`, `specs/state/upgrade-state.md`). For a usable prior
  the state's fingerprints are still valid (they describe the live VM, not the home volume), so they are carried
  forward into the recovered state, matching `ApplyHomeAction`'s preservation invariant
  (`specs/vm/reconfig-decision.md`). A genuine config change is still detected against them. Recovery owns only
  `home_volume`, `image_digest`, and clearing `recovered_home_volume`; every other field of the usable prior is kept
  in place, so fields added to `HomeState` later survive by default. `learn` is the sole exception: it survives only
  when it names the recovered volume and is otherwise retired; see the review rule above. A rebuild from a pending
  adoption marker resets the whole struct to a fresh fingerprinted state (seed fingerprints, no in-place field
  survival); only a matching `learn` record is restored.
- **No recoverable volume** — falls back to `EnsureNewHome`, which seeds the desired fingerprints (#183).

## Non-interactive

Recovery emits a warning without prompting and applies whenever a mount is recoverable, including under `--dry-run-vm`.
Recovery never removes a home volume.
